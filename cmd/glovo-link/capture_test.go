package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	api          = "https://api.glovoapp.com"
	helperRunEnv = "GLOVO_LINK_SIGNAL_HELPER"
)

func jwtWith(claims string) string {
	enc := base64.RawURLEncoding.EncodeToString
	return enc([]byte(`{"alg":"none"}`)) + "." + enc([]byte(claims)) + ".MARKER-SIG"
}

var deviceHdr = map[string]string{
	"Glovo-Device-Urn":                  "MARKER-DEVICE",
	"glovo-perseus-client-id":           "MARKER-PCID",
	"Glovo-Perseus-Session-Id":          "MARKER-PSID",
	"Glovo-Perseus-Session-Timestamp":   "1700000000000",
	"Glovo-Location-Country-Code":       "ES",
	"Glovo-Location-City-Code":          "BCN",
	"Glovo-Delivery-Location-Latitude":  "41.1",
	"Glovo-Delivery-Location-Longitude": "2.1",
	"Glovo-Delivery-Location-Accuracy":  "",
	"Glovo-Language-Code":               "en",
	"Glovo-App-Version":                 "v9",
	"Glovo-Client-Info":                 "web/v9",
	"Glovo-Perseus-Consent":             "essential",
	"Authorization":                     "MARKER-AUTHZ-HEADER",
	"Cookie":                            "MARKER-COOKIE-HEADER",
}

const tokenBody = `{"accessToken":"MARKER-ACCESS","refreshToken":"MARKER-REFRESH","expiresIn":1200,"tokenType":"bearer","scope":"MARKER-SCOPE","extra":"MARKER-EXTRA"}`

const meBody = `{"id":4242,"name":"MARKER-NAME","email":"MARKER-EMAIL"}`

func tokenEvent() exchangeEvent {
	return exchangeEvent{URL: api + "/oauth/token", Method: "POST", Status: 200, Headers: deviceHdr, Body: tokenBody}
}

func meEvent() exchangeEvent {
	return exchangeEvent{URL: api + "/v3/me", Method: "GET", Status: 200, Headers: deviceHdr, Body: meBody}
}

func signIn() scenario { return scenario{Login: []exchangeEvent{tokenEvent(), meEvent()}} }

// fakeBrowser is a capture configuration that starts the test binary as
// Chrome, playing s.
type fakeBrowser struct {
	cfg     captureConfig
	dir     string // what the fake recorded
	tempDir string // where the profile is made
}

func newFakeBrowser(t *testing.T, s scenario) fakeBrowser {
	t.Helper()
	dir, tmp := t.TempDir(), t.TempDir()
	s.Dir = dir
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "scenario.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	// Generous where a test does not wait for them: a loaded machine must not
	// turn a sign-in into a timeout.
	timeout, startup := 30*time.Second, 30*time.Second
	if s.Quick {
		timeout = 3 * time.Second
	}
	if s.Mute || s.NoEnable {
		startup = 3 * time.Second
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return fakeBrowser{dir: dir, tempDir: tmp, cfg: captureConfig{
		chrome:    exe,
		timeout:   timeout,
		startup:   startup,
		nudge:     100 * time.Millisecond,
		settle:    2 * time.Second,
		closeWait: time.Second,
		tempDir:   tmp,
		extraEnv:  []string{fakeScenarioEnv + "=" + path},
	}}
}

func noProfileLeft(t *testing.T, dir string) {
	t.Helper()
	left, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("the temporary directory still holds %v", left)
	}
}

func gone(t *testing.T, pid int) {
	t.Helper()
	for i := 0; i < 100; i++ {
		if !alive(pid) {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	_ = syscall.Kill(pid, syscall.SIGKILL) // a process this test started
	t.Fatalf("process %d is still running", pid)
}

func runCapture(t *testing.T, s scenario) (*fakeServer, fakeBrowser, result) {
	t.Helper()
	b := newFakeBrowser(t, s)
	f := newFakeServer(t)
	e := f.env(t)
	e.capture = b.cfg
	r := runEnv(t, f, e, []string{"-server", f.srv.URL, "-client-id", testClient}, "y\n")
	noMarkers(t, r)
	noProfileLeft(t, b.tempDir)
	return f, b, r
}

func uploaded(t *testing.T, f *fakeServer) map[string]any {
	t.Helper()
	f.mu.Lock()
	defer f.mu.Unlock()
	s, ok := f.lastBody["session"].(map[string]any)
	if !ok || f.uploads != 1 {
		t.Fatalf("no upload: %d uploads", f.uploads)
	}
	return s
}

// A refused sign-in costs nothing: no MCTL login and no link route.
func refusedFreely(t *testing.T, f *fakeServer, r result, want string) {
	t.Helper()
	if r.code != 1 || r.stdout != want+"\n" {
		t.Fatalf("%d %q, want %q (stderr %q)", r.code, r.stdout, want, r.stderr)
	}
	if a, _ := f.idp.counts(); a != 0 || f.totalCalls() != 0 {
		t.Fatalf("a refused sign-in cost %d MCTL logins and %d link calls", a, f.totalCalls())
	}
}

func TestCaptureAndLink(t *testing.T) {
	b := newFakeBrowser(t, signIn())
	f := newFakeServer(t)
	e := f.env(t)
	e.capture = b.cfg
	// A session file in the old default place must not be touched or used.
	old := filepath.Join(e.home, ".glovo")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(old, "session.json"), []byte(`{"accessToken":"OLD","refreshToken":"OLD","deviceUrn":"OLD"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// The order: when the MCTL login opens, Chrome and its profile are gone
	// and no link route has been called.
	browser := e.open
	opened := false
	e.open = func(u string) error {
		opened = true
		if left, _ := os.ReadDir(b.tempDir); len(left) != 0 {
			t.Error("the MCTL login opened while the Chrome profile existed")
		}
		if alive(recordedPID(t, b.dir, "pid")) {
			t.Error("the MCTL login opened while Chrome was running")
		}
		if f.totalCalls() != 0 {
			t.Error("a link route was called before the MCTL login")
		}
		return browser(u)
	}
	before := time.Now().UnixMilli()
	r := runEnv(t, f, e, []string{"-server", f.srv.URL, "-client-id", testClient}, "y\n")
	if r.code != 0 || r.stdout != "linked\n" || !opened {
		t.Fatalf("%d %q %q", r.code, r.stdout, r.stderr)
	}
	noMarkers(t, r)
	noProfileLeft(t, b.tempDir)
	gone(t, recordedPID(t, b.dir, "pid"))

	s := uploaded(t, f)
	created, _ := s["createdAt"].(float64)
	if int64(created) < before || int64(created) > time.Now().UnixMilli() {
		t.Fatalf("createdAt %v", s["createdAt"])
	}
	delete(s, "createdAt")
	got, _ := json.Marshal(s)
	want := `{"accessToken":"MARKER-ACCESS","customerId":4242,"deviceUrn":"MARKER-DEVICE","expiresIn":1200,` +
		`"location":{"appVersion":"v9","cityCode":"BCN","clientInfo":"web/v9","countryCode":"ES","languageCode":"en","latitude":"41.1","longitude":"2.1","perseusConsent":"essential"},` +
		`"perseusClientId":"MARKER-PCID","perseusSessionId":"MARKER-PSID","perseusSessionTimestamp":"1700000000000","refreshToken":"MARKER-REFRESH","scope":"MARKER-SCOPE","tokenType":"bearer"}`
	if string(got) != want {
		t.Fatalf("session\n%s\nwant\n%s", got, want)
	}

	// Nothing of the session is on disk.
	for _, root := range []string{e.home, b.tempDir} {
		_ = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			data, _ := os.ReadFile(p) // #nosec G304 G122 -- the test's own directories
			if bytes.Contains(data, []byte("MARKER")) {
				t.Errorf("session data in %s", p)
			}
			return nil
		})
	}
	argv := recorded(t, b.dir, "argv")
	joined := strings.Join(argv, " ")
	if argv[0] != "--remote-debugging-pipe" || !strings.Contains(joined, "--user-data-dir="+filepath.Join(b.tempDir, profilePrefix)) {
		t.Fatalf("argv %v", argv)
	}
	for _, bad := range []string{"remote-debugging-port", "enable-automation", "headless", "AutomationControlled", "user-agent", "no-sandbox", "ignore-certificate"} {
		if strings.Contains(joined, bad) {
			t.Fatalf("argv carries %q: %v", bad, argv)
		}
	}
	if nav := recorded(t, b.dir, "navigations"); len(nav) != 1 || nav[0] != glovoLoginURL {
		t.Fatalf("navigations %v", nav)
	}
	if recorded(t, b.dir, "closed") == nil {
		t.Fatal("Chrome was not asked to close")
	}
}

func withBody(e exchangeEvent, url, body string) exchangeEvent {
	e.URL, e.Body = url, body
	return e
}

var spoofed = []string{
	"https://evil.example/oauth/token",
	"https://evil.example/?next=" + api + "/oauth/token",
	"https://evil.example/" + api + "/oauth/token",
	"https://api.glovoapp.com.evil.example/oauth/token",
	"https://api.glovoapp.com@evil.example/oauth/token",
	"https://user@api.glovoapp.com/oauth/token",
	"https://evil.api.glovoapp.com/oauth/token",
	"https://glovoapp.com/oauth/token",
	"http://api.glovoapp.com/oauth/token",
	"https://api.glovoapp.com:8443/oauth/token",
	"blob:https://api.glovoapp.com/oauth/token",
	api + "/x/oauth/token",
	api + "/oauth/tokenx",
	api + "/oauth/token/x",
	api + "/oauth/2fa",
	api + "/v3/oauth/refresh",
}

func TestSpoofedAnswersDoNotCount(t *testing.T) {
	for _, u := range spoofed {
		if apiURL(u, glovoAPIOrigin, authPath) {
			t.Errorf("%s counts as an auth answer", u)
		}
	}
	for _, u := range []string{api + "/oauth/token", api + "/oauth/refresh", api + "/oauth/2fa/verify", api + "/oauth/token?grant=x"} {
		if !apiURL(u, glovoAPIOrigin, authPath) {
			t.Errorf("%s does not count", u)
		}
	}
	// End to end: nothing but spoofed answers is a sign-in that never ends.
	s := scenario{Quick: true}
	for _, u := range spoofed {
		s.Login = append(s.Login, withBody(tokenEvent(), u, strings.ReplaceAll(tokenBody, "MARKER", "EVIL")))
	}
	f, _, r := runCapture(t, s)
	refusedFreely(t, f, r, msgGlovoTimeout)
}

// Neither the tokens, the headers nor the profile of another origin reach the
// session, whether they come before or after the real ones.
func TestOtherOriginsAddNothing(t *testing.T) {
	// The accuracy is empty in the real headers, so a value from elsewhere
	// would not be overwritten by a later real one.
	evilHdr := map[string]string{"Glovo-Device-Urn": "EVIL-DEVICE", "Glovo-Location-City-Code": "EVIL", "Glovo-Delivery-Location-Accuracy": "EVIL"}
	evil := []exchangeEvent{
		{URL: "https://evil.example/oauth/token", Method: "POST", Status: 200, Headers: evilHdr, Body: strings.ReplaceAll(tokenBody, "MARKER", "EVIL")},
		{URL: "https://evil.example/v3/me", Method: "GET", Status: 200, Headers: evilHdr, Body: `{"id":666}`},
		{URL: api + "/v3/me/x", Method: "GET", Status: 200, Body: `{"id":667}`},
	}
	events := append([]exchangeEvent{}, evil...)
	events = append(events, tokenEvent())
	events = append(events, evil...)
	events = append(events, meEvent())
	f, _, r := runCapture(t, scenario{Login: events})
	if r.stdout != "linked\n" {
		t.Fatalf("%q", r.stdout)
	}
	got, _ := json.Marshal(uploaded(t, f))
	for _, bad := range []string{"EVIL", "666", "667"} {
		if strings.Contains(string(got), bad) {
			t.Fatalf("the session carries %s: %s", bad, got)
		}
	}
}

func TestMissingRefreshTokenIsRefused(t *testing.T) {
	for _, body := range []string{
		`{"accessToken":"MARKER-ACCESS"}`,
		`{"accessToken":"MARKER-ACCESS","refreshToken":""}`,
		`{"accessToken":"MARKER-ACCESS","refreshToken":7}`,
		`{"access":{"accessToken":"MARKER-ACCESS"}}`,
	} {
		f, _, r := runCapture(t, scenario{Login: []exchangeEvent{withBody(tokenEvent(), api+"/oauth/token", body), meEvent()}, CloseWindow: true, AfterBodies: 2})
		refusedFreely(t, f, r, msgGlovoNoRefresh)
	}
}

func TestAnswersThatAreNoSignIn(t *testing.T) {
	failed, preflight, optionsOnly := tokenEvent(), tokenEvent(), tokenEvent()
	failed.Status = 401
	preflight.Type = "Preflight"
	preflight.NoSend = true
	optionsOnly.Method = "OPTIONS"
	redirect := tokenEvent()
	redirect.Status = 302
	events := []exchangeEvent{
		failed, preflight, optionsOnly, redirect,
		withBody(tokenEvent(), api+"/oauth/token", `MARKER-not-json`),
		withBody(tokenEvent(), api+"/oauth/token", `{"refreshToken":"MARKER-R"}`),
		withBody(tokenEvent(), api+"/oauth/token", `{"twoFactor":"MARKER"}`),
	}
	f, _, r := runCapture(t, scenario{Login: events, Quick: true})
	refusedFreely(t, f, r, msgGlovoTimeout)
}

// The 2FA shape, a base64 body, a popup and a rotation: the latest complete
// answer wins.
func TestTwoFactorShapePopupAndLatestTokens(t *testing.T) {
	twoFA := withBody(tokenEvent(), api+"/oauth/2fa/verify", base64.StdEncoding.EncodeToString([]byte(`{"access":{"accessToken":"MARKER-A2","refreshToken":"MARKER-R2"}}`)))
	twoFA.Base64 = true
	partial := withBody(tokenEvent(), api+"/oauth/refresh", `{"accessToken":"MARKER-A3"}`)
	f, _, r := runCapture(t, scenario{Popup: []exchangeEvent{tokenEvent(), twoFA, partial, meEvent()}})
	if r.stdout != "linked\n" {
		t.Fatalf("%q %q", r.stdout, r.stderr)
	}
	s := uploaded(t, f)
	if s["accessToken"] != "MARKER-A2" || s["refreshToken"] != "MARKER-R2" || s["tokenType"] != "bearer" {
		t.Fatal("not the latest complete answer")
	}
}

// Without /v3/me on the way, the profile page is opened for it.
func TestProfilePageIsOpenedForTheCustomerID(t *testing.T) {
	f, b, r := runCapture(t, scenario{Login: []exchangeEvent{tokenEvent()}, Profile: []exchangeEvent{meEvent()}})
	if r.stdout != "linked\n" {
		t.Fatalf("%q", r.stdout)
	}
	if uploaded(t, f)["customerId"] != float64(4242) {
		t.Fatal("no customer id")
	}
	if nav := recorded(t, b.dir, "navigations"); len(nav) != 2 || nav[1] != glovoProfileURL {
		t.Fatalf("navigations %v", nav)
	}
}

func TestCustomerIDFromTheTokenOrNone(t *testing.T) {
	event := func(claims string) exchangeEvent {
		return withBody(tokenEvent(), api+"/oauth/token", `{"accessToken":"`+jwtWith(claims)+`","refreshToken":"MARKER-R"}`)
	}
	for _, claims := range []string{`{"customerId":77}`, `{"customer_id":"77"}`, `{"sub":"77"}`} {
		f, _, r := runCapture(t, scenario{Login: []exchangeEvent{event(claims)}})
		if r.stdout != "linked\n" || uploaded(t, f)["customerId"] != float64(77) {
			t.Fatalf("%s: %q", claims, r.stdout)
		}
	}
	for _, claims := range []string{`{}`, `{"sub":"MARKER-user"}`, `{"sub":-1}`, `{"customerId":1.5}`} {
		f, _, r := runCapture(t, scenario{Login: []exchangeEvent{event(claims)}})
		refusedFreely(t, f, r, msgGlovoIncomplete)
	}
}

func TestNoDeviceIDIsRefused(t *testing.T) {
	tok, me := tokenEvent(), meEvent()
	tok.Headers, me.Headers = nil, map[string]string{"Glovo-Device-Urn": strings.Repeat("d", maxHeaderValue+1)}
	f, _, r := runCapture(t, scenario{Login: []exchangeEvent{tok, me}})
	refusedFreely(t, f, r, msgGlovoIncomplete)
}

func TestOversizedSessionIsRefusedBeforeTheLogin(t *testing.T) {
	big := withBody(tokenEvent(), api+"/oauth/token", `{"accessToken":"`+strings.Repeat("a", maxCaptured)+`","refreshToken":"MARKER-R"}`)
	f, _, r := runCapture(t, scenario{Login: []exchangeEvent{big, meEvent()}})
	refusedFreely(t, f, r, refusals["request_too_large"])
}

func TestTimeout(t *testing.T) {
	f, b, r := runCapture(t, scenario{Quick: true})
	refusedFreely(t, f, r, msgGlovoTimeout)
	gone(t, recordedPID(t, b.dir, "pid"))
}

func TestBrowserClosedByTheUser(t *testing.T) {
	for name, s := range map[string]scenario{"window": {CloseWindow: true}, "process": {Exit: true}} {
		t.Run(name, func(t *testing.T) {
			b := newFakeBrowser(t, s)
			f := newFakeServer(t)
			e := f.env(t)
			e.capture = b.cfg
			start := time.Now()
			r := runEnv(t, f, e, []string{"-server", f.srv.URL, "-client-id", testClient}, "y\n")
			refusedFreely(t, f, r, msgGlovoClosed)
			if time.Since(start) > 10*time.Second {
				t.Fatal("a closed browser was only noticed by the timeout")
			}
			noProfileLeft(t, b.tempDir)
		})
	}
}

// A user who closes the window right after signing in has signed in.
func TestClosedAfterTheSignIn(t *testing.T) {
	b := newFakeBrowser(t, scenario{Login: []exchangeEvent{tokenEvent()}, CloseWindow: true, AfterBodies: 1})
	b.cfg.nudge, b.cfg.settle, b.cfg.timeout = time.Minute, time.Minute, time.Minute
	f := newFakeServer(t)
	e := f.env(t)
	e.capture = b.cfg
	r := runEnv(t, f, e, []string{"-server", f.srv.URL, "-client-id", testClient}, "y\n")
	// No /v3/me and an opaque token: the sign-in counts, but it is incomplete.
	refusedFreely(t, f, r, msgGlovoIncomplete)
}

func TestChromeThatCannotBeUsed(t *testing.T) {
	for name, s := range map[string]scenario{"exits": {ExitAtStart: true}, "mute": {Mute: true}, "refuses": {RefuseAttach: true}} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			f, b, r := runCapture(t, s)
			refusedFreely(t, f, r, msgChromeStart)
			// A refusal is acted on at once, not at the startup timeout.
			if s.RefuseAttach && time.Since(start) > 15*time.Second {
				t.Fatal("a refused command was only noticed by the timeout")
			}
			gone(t, recordedPID(t, b.dir, "pid"))
		})
	}
}

// A navigation sent before Chrome reports the page's traffic can overtake the
// command, so the login page is not opened until Network.enable is answered.
func TestLoginPageWaitsForNetworkEvents(t *testing.T) {
	for name, s := range map[string]scenario{"no answer": {NoEnable: true}, "refused": {RefuseEnable: true}} {
		t.Run(name, func(t *testing.T) {
			f, b, r := runCapture(t, s)
			refusedFreely(t, f, r, msgChromeStart)
			raw, err := os.ReadFile(filepath.Join(b.dir, "commands")) // #nosec G304 -- the test's own file
			if err != nil || !strings.Contains(string(raw), "PAGE Network.enable") {
				t.Fatalf("the page was not enabled: %v %q", err, raw)
			}
			if strings.Contains(string(raw), "Page.navigate") {
				t.Fatalf("navigated without network events: %q", raw)
			}
		})
	}
}

func TestChromeNotFound(t *testing.T) {
	notExec := filepath.Join(t.TempDir(), "chrome")
	if err := os.WriteFile(notExec, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(t.TempDir(), "MARKER-missing"), t.TempDir(), notExec} {
		f := newFakeServer(t)
		e := f.env(t)
		tmp := t.TempDir()
		e.capture = captureConfig{tempDir: tmp}
		r := runEnv(t, f, e, []string{"-server", f.srv.URL, "-client-id", testClient, "-chrome", path}, "y\n")
		refusedFreely(t, f, r, msgChromeMissing)
		noMarkers(t, r)
		noProfileLeft(t, tmp)
	}
	// A file that is executable but not a program: nothing is left behind.
	junk := filepath.Join(t.TempDir(), "chrome")
	if err := os.WriteFile(junk, []byte("junk"), 0o700); err != nil { // #nosec G306 -- must be executable
		t.Fatal(err)
	}
	f := newFakeServer(t)
	e := f.env(t)
	tmp := t.TempDir()
	e.capture = captureConfig{tempDir: tmp, chrome: junk}
	r := runEnv(t, f, e, []string{"-server", f.srv.URL, "-client-id", testClient}, "y\n")
	refusedFreely(t, f, r, msgChromeStart)
	noProfileLeft(t, tmp)
}

// A browser that ignores the close request is killed, with its helpers.
func TestHungChromeAndItsHelpersAreKilled(t *testing.T) {
	s := signIn()
	s.Hang, s.SpawnChild = true, true
	start := time.Now()
	_, b, r := runCapture(t, s)
	// The fake would end by itself only after a minute.
	if time.Since(start) > 20*time.Second {
		t.Fatal("the browser was not killed")
	}
	if r.stdout != "linked\n" {
		t.Fatalf("%q", r.stdout)
	}
	gone(t, recordedPID(t, b.dir, "pid"))
	gone(t, recordedPID(t, b.dir, "child"))
}

// A profile that cannot be removed is a refusal, not a success.
func TestProfileThatCannotBeRemoved(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root removes anything")
	}
	s := signIn()
	s.LockProfile = true
	b := newFakeBrowser(t, s)
	t.Cleanup(func() {
		m, _ := filepath.Glob(filepath.Join(b.tempDir, profilePrefix+"*", "locked"))
		for _, d := range m {
			_ = os.Chmod(d, 0o700) // #nosec G302 -- so the test directory can be removed
		}
	})
	f := newFakeServer(t)
	e := f.env(t)
	e.capture = b.cfg
	r := runEnv(t, f, e, []string{"-server", f.srv.URL, "-client-id", testClient}, "y\n")
	refusedFreely(t, f, r, msgGlovoProfile)
	noMarkers(t, r)
}

func TestChromeFromFlagOrEnvironment(t *testing.T) {
	b := newFakeBrowser(t, signIn())
	exe := b.cfg.chrome
	missing := filepath.Join(t.TempDir(), "missing")
	for _, tc := range []struct {
		env, flag, want string
	}{
		{exe, "", "linked"},
		{missing, "", msgChromeMissing},
		{missing, exe, "linked"},
		{exe, missing, msgChromeMissing},
	} {
		f := newFakeServer(t)
		e := f.env(t)
		e.capture = b.cfg
		e.capture.chrome = ""
		e.getenv = func(k string) string {
			if k == "GLOVO_LINK_CHROME" {
				return tc.env
			}
			return ""
		}
		args := []string{"-server", f.srv.URL, "-client-id", testClient}
		if tc.flag != "" {
			args = append(args, "-chrome", tc.flag)
		}
		if r := runEnv(t, f, e, args, "y\n"); r.stdout != tc.want+"\n" {
			t.Fatalf("env %q flag %q: %q", tc.env, tc.flag, r.stdout)
		}
	}
}

// Only a run without -session and -unlink opens Chrome.
func TestWhenChromeIsNotOpened(t *testing.T) {
	b := newFakeBrowser(t, signIn())
	p := writeSession(t, sessionJSON, 0o600)
	for _, tc := range []struct {
		args  []string
		stdin string
		want  string
	}{
		{[]string{"-session", p}, "y\n", "linked"},
		{[]string{"-session", "-"}, "y\n" + sessionJSON, "linked"},
		{[]string{"-session", filepath.Join(t.TempDir(), "missing")}, "y\n", msgSessionRead},
		{[]string{"-unlink"}, "y\n", msgUnlinked},
		{[]string{"-session", ""}, "y\n", msgArgs},
		{[]string{"-session="}, "y\n", msgArgs},
		{[]string{"-chrome", ""}, "y\n", msgArgs},
		{[]string{"-chrome", b.cfg.chrome, "-session", p}, "y\n", msgArgs},
		{[]string{"-chrome", b.cfg.chrome, "-unlink"}, "y\n", msgArgs},
		{[]string{"-unlink", "-session="}, "y\n", msgArgs},
	} {
		f := newFakeServer(t)
		e := f.env(t)
		e.capture = b.cfg
		r := runEnv(t, f, e, append([]string{"-server", f.srv.URL, "-client-id", testClient}, tc.args...), tc.stdin)
		if r.stdout != tc.want+"\n" {
			t.Fatalf("%v: %q, want %q", tc.args, r.stdout, tc.want)
		}
	}
	// A run that is refused for its arguments opens nothing either.
	for _, args := range [][]string{{}, {"-server", "http://glovo.mctl.ai", "-client-id", testClient}} {
		f := newFakeServer(t)
		e := f.env(t)
		e.capture = b.cfg
		if r := runEnv(t, f, e, args, ""); r.code != 2 {
			t.Fatalf("%v: %d", args, r.code)
		}
	}
	if started := recorded(t, b.dir, "pid"); started != nil {
		t.Fatalf("Chrome was started: %v", started)
	}
}

// runSignalHelper is the helper as its own process, so that a real signal can
// be sent to it. It captures with the fake browser; nothing else is reached.
func runSignalHelper() {
	var cfg struct{ Chrome, TempDir, Scenario string }
	if json.Unmarshal([]byte(os.Getenv(helperRunEnv)), &cfg) != nil {
		os.Exit(70)
	}
	_ = os.Unsetenv(helperRunEnv)
	time.AfterFunc(60*time.Second, func() { os.Exit(71) })
	os.Exit(run([]string{"-client-id", testClient}, strings.NewReader(""), os.Stdout, os.Stderr, env{
		capture: captureConfig{
			chrome: cfg.Chrome, tempDir: cfg.TempDir, closeWait: time.Second,
			extraEnv: []string{fakeScenarioEnv + "=" + cfg.Scenario},
		},
	}))
}

func TestSignalsRemoveChromeAndProfile(t *testing.T) {
	for _, sig := range []syscall.Signal{syscall.SIGINT, syscall.SIGTERM, syscall.SIGHUP, syscall.SIGQUIT} {
		t.Run(sig.String(), func(t *testing.T) {
			// Signed in, waiting for the rest, with a browser that does not
			// close by itself.
			b := newFakeBrowser(t, scenario{Login: []exchangeEvent{{URL: api + "/oauth/token", Method: "POST", Status: 200, Body: tokenBody}}, Hang: true, SpawnChild: true})
			raw, _ := json.Marshal(map[string]string{"Chrome": b.cfg.chrome, "TempDir": b.tempDir, "Scenario": filepath.Join(b.dir, "scenario.json")})
			cmd := exec.Command(b.cfg.chrome) // #nosec G204 -- the test binary
			cmd.Env = append(os.Environ(), helperRunEnv+"="+string(raw))
			var out, errb bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &errb
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() { done <- cmd.Wait() }()
			ready := func() bool {
				return strings.Contains(strings.Join(recorded(t, b.dir, "commands"), "\n"), "Network.getResponseBody")
			}
			for i := 0; !ready(); i++ {
				if i > 200 {
					_ = cmd.Process.Kill()
					<-done
					t.Fatalf("the capture did not start: %q %q", out.String(), errb.String())
				}
				time.Sleep(50 * time.Millisecond)
			}
			if left, _ := os.ReadDir(b.tempDir); len(left) != 1 {
				t.Fatalf("no profile while capturing: %v", left)
			}
			if err := cmd.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}
			select {
			case err := <-done:
				if cmd.ProcessState.ExitCode() != 1 {
					t.Errorf("exit %v", err)
				}
			case <-time.After(20 * time.Second):
				_ = cmd.Process.Kill()
				<-done
				t.Fatal("the helper did not end on the signal")
			}
			if out.String() != msgGlovoInterrupted+"\n" || strings.Contains(out.String()+errb.String(), "MARKER") {
				t.Errorf("%q %q", out.String(), errb.String())
			}
			noProfileLeft(t, b.tempDir)
			gone(t, recordedPID(t, b.dir, "pid"))
			gone(t, recordedPID(t, b.dir, "child"))
		})
	}
}
