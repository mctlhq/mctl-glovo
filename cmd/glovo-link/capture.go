package main

// Glovo sign-in capture.
//
// The helper opens Google Chrome on Glovo's login page and the user signs in
// there. Over the DevTools pipe (chrome.go) it watches the responses of
// Glovo's API origin and takes the tokens from Glovo's own auth answers, and
// the device and location headers the web app sends to that origin. It is a
// reimplementation of the capture of glovo-skill (src/auth/login.mjs, MIT),
// tightened: only the exact API origin counts, and both tokens are required.
//
// The captured session lives in this process's memory only: it is never
// written to a file, printed or logged. It carries what the link server and
// its Glovo client use, and no name or e-mail address.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	glovoLoginURL   = "https://glovoapp.com/en/login?returnPath=%2Fen%2Fprofile"
	glovoProfileURL = "https://glovoapp.com/en/profile"
	glovoAPIOrigin  = "https://api.glovoapp.com"

	captureTimeout = 5 * time.Minute
	// maxHeaderValue bounds one captured header; the server allows 512 bytes
	// for the device id.
	maxHeaderValue = 512
	// maxCaptured leaves room in the server's 16 KiB request limit for the
	// upload body around the session.
	maxCaptured = maxSession - 256
)

// Fixed capture texts. None carries a URL, a token or browser output.
const (
	msgChromeMissing    = "refused: Google Chrome was not found; install it or name it with -chrome PATH or " + chromeEnv
	msgChromeStart      = "refused: Google Chrome could not be started or controlled"
	msgGlovoClosed      = "refused: the Chrome window was closed before the Glovo sign-in finished"
	msgGlovoTimeout     = "refused: the Glovo sign-in did not finish in time"
	msgGlovoNoRefresh   = "refused: Glovo sent no refresh token, so the sign-in cannot be linked"
	msgGlovoIncomplete  = "refused: the Glovo sign-in gave no device id or customer id; run glovo-link again"
	msgGlovoInterrupted = "refused: interrupted before the Glovo sign-in finished"
	msgGlovoProfile     = "refused: the temporary Chrome profile could not be removed; delete the " + profilePrefix + "* folder in your temporary directory"
)

var (
	authPath = regexp.MustCompile(`^/oauth/(token|refresh|2fa/.*)$`)
	mePath   = regexp.MustCompile(`^/v3/me$`)
	anyPath  = regexp.MustCompile(``)
	digits   = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)
)

// locationHeaders maps the headers the web app sends to the API to the
// session's location fields, as glovo-skill does.
var locationHeaders = map[string]string{
	"glovo-location-country-code":       "countryCode",
	"glovo-location-city-code":          "cityCode",
	"glovo-delivery-location-latitude":  "latitude",
	"glovo-delivery-location-longitude": "longitude",
	"glovo-delivery-location-accuracy":  "accuracy",
	"glovo-language-code":               "languageCode",
	"glovo-app-version":                 "appVersion",
	"glovo-client-info":                 "clientInfo",
	"glovo-perseus-consent":             "perseusConsent",
}

// deviceHeaders are kept at the top level of the session, where the client
// looks for them.
var deviceHeaders = map[string]string{
	"glovo-device-urn":                "deviceUrn",
	"glovo-perseus-client-id":         "perseusClientId",
	"glovo-perseus-session-id":        "perseusSessionId",
	"glovo-perseus-session-timestamp": "perseusSessionTimestamp",
}

// captureConfig is what one capture needs. Zero fields take the production
// values; only tests set anything but chrome, so no flag or environment
// value can point the capture at another origin.
type captureConfig struct {
	chrome     string // browser binary; "" looks for the installed one
	loginURL   string
	profileURL string
	apiOrigin  string
	timeout    time.Duration // for the user to sign in
	startup    time.Duration // for Chrome to answer
	nudge      time.Duration // after the tokens, before opening the profile page
	settle     time.Duration // after the tokens, for the rest to arrive
	closeWait  time.Duration
	tempDir    string
	extraArgs  []string
	extraEnv   []string
}

func (c captureConfig) withDefaults() captureConfig {
	str := func(v *string, d string) {
		if *v == "" {
			*v = d
		}
	}
	dur := func(v *time.Duration, d time.Duration) {
		if *v <= 0 {
			*v = d
		}
	}
	str(&c.loginURL, glovoLoginURL)
	str(&c.profileURL, glovoProfileURL)
	str(&c.apiOrigin, glovoAPIOrigin)
	dur(&c.timeout, captureTimeout)
	dur(&c.startup, 30*time.Second)
	dur(&c.nudge, 3*time.Second)
	dur(&c.settle, 15*time.Second)
	dur(&c.closeWait, 5*time.Second)
	return c
}

// apiURL reports whether raw is a URL on exactly origin whose path matches.
// A URL that only contains the path, on any other scheme, host or port, does
// not count.
func apiURL(raw, origin string, path *regexp.Regexp) bool {
	u, err := url.Parse(raw)
	return err == nil && u.User == nil && u.Scheme+"://"+u.Host == origin && path.MatchString(u.EscapedPath())
}

type credentials struct {
	access, refresh, tokenType, scope string
	expiresIn                         json.Number
	createdAt                         time.Time
}

func decodeJSONObject(raw []byte) map[string]any {
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	dec.UseNumber()
	var m map[string]any
	if dec.Decode(&m) != nil {
		return nil
	}
	return m
}

// captured collects what the sign-in showed.
type captured struct {
	creds      *credentials
	accessOnly bool // an auth answer had an access token and no refresh token
	customerID json.Number
	device     map[string]string
	location   map[string]string
}

// authAnswer takes Glovo's two shapes, flat and {"access":{...}} (2FA). Only
// an answer with both tokens counts: without a refresh token the session
// would stop working within minutes. A later answer replaces an earlier one,
// because a refresh rotates the tokens.
func (c *captured) authAnswer(body []byte, now time.Time) {
	m := decodeJSONObject(body)
	if inner, ok := m["access"].(map[string]any); ok {
		if s, _ := inner["accessToken"].(string); s != "" {
			m = inner
		}
	}
	access, _ := m["accessToken"].(string)
	refresh, _ := m["refreshToken"].(string)
	if access == "" {
		return
	}
	if refresh == "" {
		c.accessOnly = true
		return
	}
	cr := &credentials{access: access, refresh: refresh, tokenType: "bearer", createdAt: now}
	if s, _ := m["tokenType"].(string); s != "" {
		cr.tokenType = s
	}
	cr.scope, _ = m["scope"].(string)
	cr.expiresIn, _ = m["expiresIn"].(json.Number)
	c.creds = cr
}

// profileAnswer takes the customer id of /v3/me and nothing else of it.
func (c *captured) profileAnswer(body []byte) {
	if id, ok := numericID(decodeJSONObject(body)["id"]); ok {
		c.customerID = id
	}
}

func numericID(v any) (json.Number, bool) {
	var s string
	switch x := v.(type) {
	case json.Number:
		s = x.String()
	case string:
		s = x
	}
	if !digits.MatchString(s) {
		return "", false
	}
	return json.Number(s), true
}

// requestHeaders keeps the device and location headers of a request to the
// API origin. A later value replaces an earlier one; an empty one does not.
func (c *captured) requestHeaders(headers map[string]string) {
	for name, value := range headers {
		if value == "" || len(value) > maxHeaderValue {
			continue
		}
		name = strings.ToLower(name)
		if field, ok := deviceHeaders[name]; ok {
			if c.device == nil {
				c.device = map[string]string{}
			}
			c.device[field] = value
		}
		if field, ok := locationHeaders[name]; ok {
			if c.location == nil {
				c.location = map[string]string{}
			}
			c.location[field] = value
		}
	}
}

// idFromToken is glovo-skill's fallback when /v3/me did not answer: a
// numeric customer id among the access token's claims.
func idFromToken(token string) (json.Number, bool) {
	parts := strings.Split(token, ".")
	if len(parts) < 2 {
		return "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return "", false
	}
	claims := decodeJSONObject(raw)
	for _, k := range []string{"customerId", "customer_id", "sub"} {
		if id, ok := numericID(claims[k]); ok {
			return id, true
		}
	}
	return "", false
}

// session builds the upload's session object: the tokens and their metadata,
// the customer id the basket routes need, the device ids and the location.
// The tokens must have been seen.
func (c *captured) session() (map[string]any, string) {
	id := c.customerID
	if id == "" {
		id, _ = idFromToken(c.creds.access)
	}
	if id == "" || c.device["deviceUrn"] == "" {
		return nil, msgGlovoIncomplete
	}
	s := map[string]any{
		"accessToken":  c.creds.access,
		"refreshToken": c.creds.refresh,
		"tokenType":    c.creds.tokenType,
		"createdAt":    c.creds.createdAt.UnixMilli(),
		"customerId":   id,
	}
	if c.creds.expiresIn != "" {
		s["expiresIn"] = c.creds.expiresIn
	}
	if c.creds.scope != "" {
		s["scope"] = c.creds.scope
	}
	for k, v := range c.device {
		s[k] = v
	}
	if len(c.location) > 0 {
		s["location"] = c.location
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return nil, msgGlovoIncomplete
	}
	if len(raw) > maxCaptured {
		return nil, refusals["request_too_large"]
	}
	return s, ""
}

type answerKind int

const (
	answerAuth answerKind = iota + 1
	answerProfile
)

// requestKey names a request: request ids are per DevTools session.
type requestKey struct{ session, request string }

// watcher is the DevTools side of one capture.
type watcher struct {
	cfg    captureConfig
	br     *chrome
	now    func() time.Time
	got    captured
	root   int             // id of the first command
	pages  map[string]bool // open page sessions
	first  string          // the page that is sent to the login page
	enable int             // id of its pending Network.enable
	opened bool
	method map[requestKey]string
	wanted map[requestKey]answerKind
	bodies map[int]answerKind // pending getResponseBody commands
}

// attach turns on network events for a new target (a page, a popup, a frame
// or a worker) before it runs, and has its own children attached too.
func (w *watcher) attach(session, kind string) {
	enable := w.br.send(session, "Network.enable", nil)
	w.br.send(session, "Target.setAutoAttach", autoAttach())
	w.br.send(session, "Runtime.runIfWaitingForDebugger", nil)
	if kind != "page" {
		return
	}
	w.pages[session] = true
	// The login page is opened only once Chrome has answered that it reports
	// this page's traffic (see handle): a navigation sent right behind the
	// command can overtake it, and the first requests are then not seen.
	if w.first == "" {
		w.first, w.enable = session, enable
	}
}

func autoAttach() map[string]any {
	return map[string]any{"autoAttach": true, "waitForDebuggerOnStart": true, "flatten": true}
}

// handle processes one message. It returns false when the browser cannot be
// controlled.
func (w *watcher) handle(m cdpMessage) bool {
	if m.Method == "" {
		if m.ID == w.root && m.Error != nil {
			return false
		}
		if w.enable != 0 && m.ID == w.enable {
			w.enable = 0
			if m.Error != nil {
				return false
			}
			w.opened = true
			w.br.send(w.first, "Page.navigate", map[string]any{"url": w.cfg.loginURL})
			return true
		}
		if kind, ok := w.bodies[m.ID]; ok {
			delete(w.bodies, m.ID)
			w.body(kind, m)
		}
		return true
	}
	var p struct {
		SessionID  string `json:"sessionId"`
		TargetInfo struct {
			Type string `json:"type"`
		} `json:"targetInfo"`
		RequestID string `json:"requestId"`
		Type      string `json:"type"`
		Request   struct {
			URL     string            `json:"url"`
			Method  string            `json:"method"`
			Headers map[string]string `json:"headers"`
		} `json:"request"`
		Response struct {
			URL    string `json:"url"`
			Status int    `json:"status"`
		} `json:"response"`
	}
	if json.Unmarshal(m.Params, &p) != nil {
		return true
	}
	key := requestKey{m.SessionID, p.RequestID}
	switch m.Method {
	case "Target.attachedToTarget":
		w.attach(p.SessionID, p.TargetInfo.Type)
	case "Target.detachedFromTarget":
		delete(w.pages, p.SessionID)
	case "Network.requestWillBeSent":
		w.method[key] = p.Request.Method
		if apiURL(p.Request.URL, w.cfg.apiOrigin, anyPath) {
			w.got.requestHeaders(p.Request.Headers)
		}
	case "Network.responseReceived":
		// A CORS preflight is not an answer of the API.
		if p.Type == "Preflight" || w.method[key] == "OPTIONS" || p.Response.Status < 200 || p.Response.Status > 299 {
			return true
		}
		switch {
		case apiURL(p.Response.URL, w.cfg.apiOrigin, authPath):
			w.wanted[key] = answerAuth
		case apiURL(p.Response.URL, w.cfg.apiOrigin, mePath):
			w.wanted[key] = answerProfile
		}
	case "Network.loadingFinished":
		if kind, ok := w.wanted[key]; ok {
			delete(w.wanted, key)
			id := w.br.send(m.SessionID, "Network.getResponseBody", map[string]any{"requestId": p.RequestID})
			w.bodies[id] = kind
		}
	}
	return true
}

// body reads a getResponseBody answer. One that failed or is not JSON is not
// a token answer.
func (w *watcher) body(kind answerKind, m cdpMessage) {
	var r struct {
		Body          string `json:"body"`
		Base64Encoded bool   `json:"base64Encoded"`
	}
	if m.Error != nil || json.Unmarshal(m.Result, &r) != nil {
		return
	}
	data := []byte(r.Body)
	if r.Base64Encoded {
		var err error
		if data, err = base64.StdEncoding.DecodeString(r.Body); err != nil {
			return
		}
	}
	switch kind {
	case answerAuth:
		w.got.authAnswer(data, w.now())
	case answerProfile:
		w.got.profileAnswer(data)
	}
}

// outcome is the result when the capture ends for another reason than being
// complete: whatever was seen counts, else reason says why there is nothing.
func (w *watcher) outcome(reason string) (map[string]any, string) {
	switch {
	case w.got.creds != nil:
		return w.got.session()
	case w.got.accessOnly:
		return nil, msgGlovoNoRefresh
	default:
		return nil, reason
	}
}

func (w *watcher) watch(ctx context.Context) (map[string]any, string) {
	w.root = w.br.send("", "Target.setAutoAttach", autoAttach())
	startup := time.NewTimer(w.cfg.startup)
	defer startup.Stop()
	deadline := time.NewTimer(w.cfg.timeout)
	defer deadline.Stop()
	var nudge, settle <-chan time.Time
	for {
		select {
		case <-ctx.Done():
			return nil, msgGlovoInterrupted
		case <-startup.C:
			if !w.opened {
				return nil, msgChromeStart
			}
		case <-deadline.C:
			return w.outcome(msgGlovoTimeout)
		case <-nudge:
			// The profile page makes the web app read /v3/me.
			if w.got.customerID == "" && w.pages[w.first] {
				w.br.send(w.first, "Page.navigate", map[string]any{"url": w.cfg.profileURL})
			}
		case <-settle:
			return w.outcome(msgGlovoTimeout)
		case m, ok := <-w.br.messages:
			if ok && !w.handle(m) {
				return nil, msgChromeStart
			}
			// The pipe ended, or the last window was closed (on macOS Chrome
			// keeps running without one).
			if !ok || (w.opened && len(w.pages) == 0) {
				if ctx.Err() != nil {
					return nil, msgGlovoInterrupted
				}
				if !w.opened {
					return nil, msgChromeStart
				}
				return w.outcome(msgGlovoClosed)
			}
			if w.got.creds == nil {
				continue
			}
			if w.got.customerID != "" && w.got.device["deviceUrn"] != "" {
				return w.got.session()
			}
			if settle == nil {
				nudge, settle = time.After(w.cfg.nudge), time.After(w.cfg.settle)
			}
		}
	}
}

// captureGlovo runs one sign-in and returns the session, or one fixed
// refusal. When it returns, Chrome is gone and so is its profile, or the
// refusal says that the profile is not.
func captureGlovo(ctx context.Context, cfg captureConfig, home string, now func() time.Time, stderr io.Writer) (sess map[string]any, msg string) {
	cfg = cfg.withDefaults()
	path, ok := findChrome(cfg.chrome, home)
	if !ok {
		return nil, msgChromeMissing
	}
	if ctx.Err() != nil {
		return nil, msgGlovoInterrupted
	}
	_, _ = io.WriteString(stderr, "Opening Google Chrome with a temporary profile.\n"+
		"Sign in to Glovo there with your password or an email code, not with the Google button.\n"+
		"The window closes by itself when the sign-in is done.\n")
	br, err := startChrome(path, cfg.tempDir, cfg.extraArgs, cfg.extraEnv)
	if errors.Is(err, errProfileLeft) {
		return nil, msgGlovoProfile
	}
	if err != nil {
		return nil, msgChromeStart
	}
	defer func() {
		if br.close(cfg.closeWait) != nil {
			sess, msg = nil, msgGlovoProfile
		}
	}()
	w := &watcher{
		cfg: cfg, br: br, now: now,
		pages:  map[string]bool{},
		method: map[requestKey]string{},
		wanted: map[requestKey]answerKind{},
		bodies: map[int]answerKind{},
	}
	// Nothing is written between here and the cleanup: a write to a closed
	// pipe would end the process with Chrome's profile still on disk.
	return w.watch(ctx)
}
