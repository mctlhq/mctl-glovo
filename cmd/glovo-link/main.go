// Command glovo-link links a Glovo account to an MCTL account (slice C2-1b,
// docs/design/token-store.md 4.1 steps 2-6).
//
// It first opens Google Chrome on Glovo's login page and takes the session of
// that sign-in, held in memory only (capture.go, chrome.go). Then it runs one
// fresh MCTL login in the browser (OAuth authorization code with PKCE S256 and
// a loopback redirect, resource <server>/link, see login.go) and sends the
// resulting token, held in memory only, as a Bearer token to the link server
// and nowhere else. With that one token it requests its own one-time link
// code (POST /link/code), previews the masked MCTL identity the code belongs
// to, asks, and only then uploads the Glovo session. The code is held in
// memory only: it is not read from stdin, an argument or the environment, and
// it is never printed, so there is nothing to paste and nothing for shell
// history or a process listing to keep. It uploads over https only and prints
// "linked" or one fixed refusal; it never prints the session. The OAuth client
// ID is supplied by the caller; there is no default.
//
// The order is fixed by lifetimes and attempts. The Glovo sign-in comes
// first: it can take minutes, while the server accepts an MCTL login only for
// a few minutes, and the Glovo access token lives longer (about 20 minutes)
// than the rest of the run needs. A Glovo sign-in that fails therefore costs
// no MCTL login and no link attempt.
//
// Instead of signing in, an existing session file (the one glovo-skill and the
// remote-login prototype of PR #4 write) can be named with -session. No file
// is read unless it is named.
//
// Usage:
//
//	glovo-link -client-id ID [-server https://glovo.mctl.ai] [-no-browser] [-chrome PATH | -session PATH | -session -]
//	glovo-link -unlink -client-id ID [-server https://glovo.mctl.ai] [-no-browser]
//
// -unlink shows the masked MCTL account of the login before it asks, and
// removes nothing when the login names none.
//
// -no-browser concerns the MCTL login only: the Glovo sign-in always needs
// Chrome. With -session -, stdin carries the y/N answer line, then the
// session JSON.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unicode"
)

const (
	defaultServer = "https://glovo.mctl.ai"
	uploadSchema  = "glovo-link-upload/v1"
	previewSchema = "glovo-link-preview/v1"
	unlinkSchema  = "glovo-link-unlink/v1"
	maxSession    = 16 << 10
	maxAnswer     = 4 << 10
)

const usage = "usage: glovo-link -client-id ID [-server https://glovo.mctl.ai] [-no-browser] [-chrome PATH | -session PATH | -session -]\n       glovo-link -unlink -client-id ID [-server https://glovo.mctl.ai] [-no-browser]\nOne MCTL login; the helper requests its own link code. No code is read or accepted."

// Fixed texts. stdout only ever carries msgLinked, msgUnlinked, msgNotUnlinked
// or one refusal.
const (
	msgLinked        = "linked"
	msgUnlinked      = "unlinked"
	msgNotUnlinked   = "not unlinked: you declined"
	msgNoAccount     = "refused: the MCTL login does not say which account it is for; nothing was removed"
	msgArgs          = "refused: glovo-link takes no arguments (-unlink takes no -session or -chrome, -session takes no -chrome and must name a file or -); it requests its own link code"
	msgServer        = "refused: -server must be an https:// origin"
	msgDeclined      = "not linked: you declined"
	msgSessionRead   = "refused: the Glovo session could not be read"
	msgSessionMode   = "refused: the session file must be a regular file readable only by you (chmod 600)"
	msgSessionShape  = "refused: the Glovo session has no access token, refresh token or device id"
	msgUnreachable   = "refused: the link server could not be reached"
	msgServerUnknown = "refused: the link server refused the request"
)

// refusals maps the server's stable error codes to this helper's own
// texts: the server's message is never printed.
var refusals = map[string]string{
	"code_refused":      "refused: the link code is invalid, used or expired; request a new code",
	"session_refused":   "refused: Glovo did not accept the session; sign in to Glovo again and request a new code",
	"rate_limited":      "refused: too many link attempts; try again later",
	"linking_disabled":  "refused: linking is switched off",
	"unavailable":       "refused: linking is unavailable right now; request a new code and try again later",
	"request_too_large": "refused: the session is larger than 16 KiB",
	"malformed_request": "refused: the link server did not understand the request",
	// Token refusals from the link routes (the server is the authority).
	"invalid_token":           "refused: the link server did not accept the MCTL login token; run glovo-link again",
	"fresh_login_required":    "refused: the MCTL login is too old; run glovo-link again",
	"access_denied":           "refused: this MCTL account is not allowed to link",
	"consent_required":        "refused: record your consent to the current link terms first",
	"temporarily_unavailable": "refused: the link server cannot verify logins right now; try again later",
}

// env is everything run takes from outside, so tests can fake it.
type env struct {
	hc           *http.Client
	home         string
	issuer       string
	open         func(string) error
	now          func() time.Time
	loginTimeout time.Duration
	getenv       func(string) string
	capture      captureConfig
}

func main() {
	home, _ := os.UserHomeDir()
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr, env{
		hc:     newHTTPClient(nil),
		home:   home,
		issuer: defaultIssuer,
		open:   openBrowser,
		getenv: os.Getenv,
	}))
}

// openBrowser starts the system browser with the address as one argument:
// no shell is involved.
func openBrowser(u string) error {
	var name string
	switch runtime.GOOS {
	case "darwin":
		name = "open"
	case "linux":
		name = "xdg-open"
	default:
		return errors.New("no browser opener")
	}
	cmd := exec.Command(name, u) // #nosec G204 -- fixed binary, the address is one argument
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }() // reap the opener so it never lingers as a zombie
	return nil
}

func newHTTPClient(roots *tls.Config) *http.Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	if roots != nil {
		tr.TLSClientConfig = roots
	}
	return &http.Client{
		Transport: tr,
		Timeout:   60 * time.Second,
		// A redirect could carry the session somewhere else.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer, e env) int {
	hc := e.hc
	fs := flag.NewFlagSet("glovo-link", flag.ContinueOnError)
	// The flag package's own messages echo the offending argument, and a
	// code may start with "-": nothing it writes is shown.
	fs.SetOutput(io.Discard)
	server := fs.String("server", defaultServer, "link server origin (https only)")
	clientID := fs.String("client-id", "", "OAuth client ID registered for this helper (required, no default)")
	noBrowser := fs.Bool("no-browser", false, "print the login address instead of opening a browser")
	unlink := fs.Bool("unlink", false, "remove your Glovo session from the service (no code is requested)")
	sessionPath := fs.String("session", "", "upload an existing Glovo session file, or - for stdin, instead of signing in")
	chromePath := fs.String("chrome", "", "Google Chrome binary for the Glovo sign-in (or "+chromeEnv+")")
	if err := fs.Parse(args); err != nil {
		_, _ = fmt.Fprintln(stderr, usage)
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		_, _ = fmt.Fprintln(stdout, msgArgs)
		return 2
	}
	if fs.NArg() > 0 {
		// Whatever it is, it may be the code: never echo it.
		_, _ = fmt.Fprintln(stdout, msgArgs)
		return 2
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	// -unlink reads no session and opens no Chrome, and -session replaces the
	// sign-in: refuse a combination rather than ignore a part of it. An empty
	// value (an unset shell variable) must not turn into another action.
	if (*unlink && (set["session"] || set["chrome"])) || (set["session"] && (set["chrome"] || *sessionPath == "")) || (set["chrome"] && *chromePath == "") {
		_, _ = fmt.Fprintln(stdout, msgArgs)
		return 2
	}
	base, ok := checkServer(*server)
	if !ok {
		_, _ = fmt.Fprintln(stdout, msgServer)
		return 2
	}
	if *clientID == "" {
		_, _ = fmt.Fprintln(stdout, msgClientID)
		return 2
	}
	in := bufio.NewReader(stdin)
	if *unlink {
		return runUnlink(in, stdout, stderr, e, base, *clientID, *noBrowser)
	}
	// The session is obtained before the MCTL login: a bad file or a Glovo
	// sign-in that fails must not cost a browser login or burn a link attempt
	// (the server counts the code request, the preview and the upload each
	// against its rate limits). With -session - the JSON follows the y/N
	// answer on stdin.
	var sess map[string]any
	var msg string
	switch {
	case !set["session"]:
		sess, msg = signInToGlovo(e, *chromePath, stderr)
	case *sessionPath != "-":
		sess, msg = readSessionFile(*sessionPath)
	}
	if msg != "" {
		_, _ = fmt.Fprintln(stdout, msg)
		return 1
	}

	ctx := context.Background()
	now := e.now
	if now == nil {
		now = time.Now
	}
	open := e.open
	if *noBrowser {
		open = nil
	}
	// The token stays in this variable: never printed, logged or stored.
	token, msg := login(ctx, hc, loginParams{
		Issuer:   e.issuer,
		ClientID: *clientID,
		Resource: base + "/link",
		Timeout:  e.loginTimeout,
		Open:     open,
		Now:      now,
	}, stderr)
	if msg != "" {
		_, _ = fmt.Fprintln(stdout, msg)
		return 1
	}
	link := target{base: base, token: token}

	// One code request, never retried: a refusal (rate_limited included) is
	// printed and ends the run. The code stays in this variable: never
	// printed, logged or stored, and not an argument or an environment value.
	_, _ = fmt.Fprintln(stderr, "Requesting a one-time link code for the account you just signed in to.")
	var issued struct {
		Code string `json:"code"`
	}
	if msg := post(ctx, hc, link, base+"/link/code", nil, &issued); msg != "" {
		_, _ = fmt.Fprintln(stdout, msg)
		return 1
	}
	code := issued.Code
	if !looksLikeCode(code) {
		_, _ = fmt.Fprintln(stdout, msgServerUnknown)
		return 1
	}

	var preview struct {
		Identity string `json:"identity"`
	}
	if msg := post(ctx, hc, link, base+"/link/preview", map[string]any{"schema": previewSchema, "code": code}, &preview); msg != "" {
		_, _ = fmt.Fprintln(stdout, msg)
		return 1
	}
	_, _ = fmt.Fprintf(stderr, "\nThis code belongs to the MCTL account %s.\n", printable(preview.Identity))
	_, _ = fmt.Fprint(stderr, "Link your Glovo account to this MCTL account? [y/N] ")
	answer, _ := readLine(in)
	if a := strings.ToLower(answer); a != "y" && a != "yes" {
		_, _ = fmt.Fprintln(stdout, msgDeclined)
		return 1
	}

	// The confirmation may have taken a while: do not send a token that has
	// aged out meanwhile. The server decides either way.
	if m := prefilter(token, e.issuer, base+"/link", now()); m != "" {
		_, _ = fmt.Fprintln(stdout, m)
		return 1
	}

	if *sessionPath == "-" {
		sess, msg = parseSession(io.LimitReader(in, maxSession+1))
		if msg != "" {
			_, _ = fmt.Fprintln(stdout, msg)
			return 1
		}
	}
	var out struct {
		Result string `json:"result"`
	}
	if msg := post(ctx, hc, link, base+"/link/upload", map[string]any{"schema": uploadSchema, "code": code, "session": sess}, &out); msg != "" {
		_, _ = fmt.Fprintln(stdout, msg)
		return 1
	}
	if out.Result != "linked" {
		_, _ = fmt.Fprintln(stdout, msgServerUnknown)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, msgLinked)
	return 0
}

// signInToGlovo captures a fresh Glovo session. SIGINT, SIGTERM, SIGHUP and
// SIGQUIT end the capture instead of the process, so that Chrome and its
// profile are removed first; afterwards the signals act as usual again.
func signInToGlovo(e env, chromeFlag string, stderr io.Writer) (map[string]any, string) {
	cfg := e.capture
	if e.getenv != nil {
		if v := e.getenv(chromeEnv); v != "" {
			cfg.chrome = v
		}
	}
	if chromeFlag != "" {
		cfg.chrome = chromeFlag
	}
	now := e.now
	if now == nil {
		now = time.Now
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT)
	defer stop()
	sess, msg := captureGlovo(ctx, cfg, e.home, now, stderr)
	// A signal that arrived while Chrome was being closed ends the run too.
	if msg == "" && ctx.Err() != nil {
		return nil, msgGlovoInterrupted
	}
	if msg == "" {
		_, _ = io.WriteString(stderr, "Glovo sign-in received. It is kept in memory only.\n")
	}
	return sess, msg
}

// runUnlink removes the caller's stored Glovo session: the same fresh MCTL
// login as linking, the masked account that login is for, one y/N
// confirmation, then POST /link/unlink. It reads no code and no session.
//
// The account comes from the login token and not from a preview: unlinking
// needs no consent, no approved access and no link code, and a preview needs
// all three.
func runUnlink(in *bufio.Reader, stdout, stderr io.Writer, e env, base, clientID string, noBrowser bool) int {
	ctx := context.Background()
	now := e.now
	if now == nil {
		now = time.Now
	}
	open := e.open
	if noBrowser {
		open = nil
	}
	token, msg := login(ctx, e.hc, loginParams{
		Issuer:   e.issuer,
		ClientID: clientID,
		Resource: base + "/link",
		Timeout:  e.loginTimeout,
		Open:     open,
		Now:      now,
	}, stderr)
	if msg != "" {
		_, _ = fmt.Fprintln(stdout, msg)
		return 1
	}
	if m := prefilter(token, e.issuer, base+"/link", now()); m != "" {
		_, _ = fmt.Fprintln(stdout, m)
		return 1
	}
	account, ok := tokenAccount(token)
	if !ok {
		_, _ = fmt.Fprintln(stdout, msgNoAccount)
		return 1
	}
	_, _ = fmt.Fprintf(stderr, "\nYou signed in to the MCTL account %s.\n", account)
	_, _ = fmt.Fprint(stderr, "Remove this account's Glovo session from this service? Linking again needs a new session. [y/N] ")
	answer, _ := readLine(in)
	if a := strings.ToLower(answer); a != "y" && a != "yes" {
		_, _ = fmt.Fprintln(stdout, msgNotUnlinked)
		return 1
	}
	if m := prefilter(token, e.issuer, base+"/link", now()); m != "" {
		_, _ = fmt.Fprintln(stdout, m)
		return 1
	}
	var out struct {
		Result string `json:"result"`
	}
	if msg := post(ctx, e.hc, target{base: base, token: token}, base+"/link/unlink", map[string]any{"schema": unlinkSchema}, &out); msg != "" {
		_, _ = fmt.Fprintln(stdout, msg)
		return 1
	}
	if out.Result != "unlinked" {
		_, _ = fmt.Fprintln(stdout, msgServerUnknown)
		return 1
	}
	_, _ = fmt.Fprintln(stdout, msgUnlinked)
	return 0
}

// linkRoute admits only the two routes the token is for, without a query.
func linkRoute(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.RawQuery == "" && u.Fragment == "" && (u.Path == "/link/code" || u.Path == "/link/preview" || u.Path == "/link/upload" || u.Path == "/link/unlink")
}

func sameOrigin(raw, base string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme+"://"+u.Host == base && u.User == nil
}

// checkServer accepts https://host[:port] and nothing else.
func checkServer(s string) (string, bool) {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", false
	}
	return "https://" + u.Host, true
}

func readLine(r *bufio.Reader) (string, bool) {
	line, err := r.ReadString('\n')
	if err != nil && (line == "" || !errors.Is(err, io.EOF)) {
		return "", false
	}
	return strings.TrimSpace(line), true
}

// looksLikeCode is 32 bytes of base64url without padding: 43 characters.
func looksLikeCode(s string) bool {
	if len(s) != 43 {
		return false
	}
	for _, c := range s {
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-', c == '_':
		default:
			return false
		}
	}
	return true
}

// printable bounds what the server can make the terminal show.
func printable(s string) string {
	var b strings.Builder
	for _, r := range s {
		if b.Len() >= 128 {
			break
		}
		if unicode.IsPrint(r) {
			b.WriteRune(r)
		}
	}
	if b.Len() == 0 {
		return "(unknown)"
	}
	return b.String()
}

// readSessionFile opens the file without following a symlink and refuses
// one that others can read. It never changes the file.
func readSessionFile(path string) (map[string]any, string) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW, 0) // #nosec G304 -- the user's own session path
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, msgSessionMode
		}
		return nil, msgSessionRead
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return nil, msgSessionRead
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0o077 != 0 {
		return nil, msgSessionMode
	}
	return parseSession(io.LimitReader(f, maxSession+1))
}

func parseSession(r io.Reader) (map[string]any, string) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, msgSessionRead
	}
	if len(raw) > maxSession {
		return nil, refusals["request_too_large"]
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var sess map[string]any
	if err := dec.Decode(&sess); err != nil || sess == nil {
		return nil, msgSessionRead
	}
	for _, k := range []string{"accessToken", "refreshToken", "deviceUrn"} {
		if v, ok := sess[k].(string); !ok || v == "" {
			return nil, msgSessionShape
		}
	}
	return sess, ""
}

// target is the one origin the token may be sent to, and the token.
type target struct {
	base  string
	token string
}

// post sends body (none when nil) with the Bearer token and decodes a 200
// answer into out. It returns "" on success or the fixed refusal to print.
// The token goes only to base's origin; redirects are never followed.
func post(ctx context.Context, hc *http.Client, t target, u string, body any, out any) string {
	if t.token == "" || !sameOrigin(u, t.base) || !linkRoute(u) {
		return msgForwardOrigin
	}
	var raw []byte
	if body != nil {
		var err error
		if raw, err = json.Marshal(body); err != nil {
			return msgSessionRead
		}
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(raw))
	if err != nil {
		return msgUnreachable
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+t.token)
	resp, err := hc.Do(req)
	if err != nil {
		return msgUnreachable
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer))
	if err != nil {
		return msgUnreachable
	}
	if resp.StatusCode != http.StatusOK {
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(data, &e) == nil {
			if m, ok := refusals[e.Error]; ok {
				return m
			}
		}
		return msgServerUnknown
	}
	if err := json.Unmarshal(data, out); err != nil {
		return msgServerUnknown
	}
	return ""
}
