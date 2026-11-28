package main

// The capture against the installed Chrome and a local stand-in for Glovo:
// the login page, the API and another origin are three loopback servers, and
// Chrome is told to resolve no other host. Skipped without Chrome.

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

func realChrome(t *testing.T) captureConfig {
	t.Helper()
	path, ok := findChrome(os.Getenv(chromeEnv), os.Getenv("HOME"))
	if !ok {
		t.Skip("Google Chrome is not installed")
	}
	extra := []string{
		"--headless=new",
		"--disable-gpu",
		"--use-mock-keychain",
		"--disable-background-networking",
		"--disable-component-update",
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE 127.0.0.1, EXCLUDE localhost",
		"--no-proxy-server",
	}
	if runtime.GOOS == "linux" {
		// CI runners restrict the user namespaces the sandbox needs; the pages
		// here are the test's own.
		extra = append(extra, "--no-sandbox")
	}
	return captureConfig{chrome: path, tempDir: t.TempDir(), extraArgs: extra, timeout: 40 * time.Second, startup: 30 * time.Second}
}

// fakeGlovo is the login page's script run against the two API servers.
func fakeGlovo(t *testing.T, script func(apiURL, otherURL string) string) (cfg captureConfig) {
	t.Helper()
	cfg = realChrome(t)
	cors := func(w http.ResponseWriter, r *http.Request) bool {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "*")
		w.Header().Set("Content-Type", "application/json")
		return r.Method == http.MethodOptions
	}
	apiSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cors(w, r) {
			return
		}
		switch r.URL.Path {
		case "/oauth/token":
			_, _ = io.WriteString(w, tokenBody)
		case "/oauth/2fa/start":
			_, _ = io.WriteString(w, `{"accessToken":"MARKER-PARTIAL"}`)
		case "/v3/me":
			_, _ = io.WriteString(w, meBody)
		default:
			w.WriteHeader(404)
		}
	}))
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if cors(w, r) {
			return
		}
		_, _ = io.WriteString(w, strings.ReplaceAll(tokenBody, "MARKER", "EVIL"))
	}))
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		switch r.URL.Path {
		case "/login":
			_, _ = io.WriteString(w, "<!doctype html><title>login</title><script>"+script(apiSrv.URL, other.URL)+"</script>")
		case "/frame":
			// Another site than the page, so Chrome gives it its own target.
			_, _ = io.WriteString(w, "<!doctype html><script>"+r.URL.Query().Get("js")+"</script>") // #nosec G705 -- the test's own loopback page and script
		default:
			_, _ = io.WriteString(w, "<!doctype html><title>other page</title>")
		}
	}))
	t.Cleanup(func() { page.Close(); apiSrv.Close(); other.Close() })
	cfg.loginURL, cfg.profileURL, cfg.apiOrigin = page.URL+"/login", page.URL+"/profile", apiSrv.URL
	return cfg
}

func signInScript(apiURL, otherURL string) string {
	return `(async () => {
  const h = {"Glovo-Device-Urn": "MARKER-DEVICE", "Glovo-Location-City-Code": "BCN", "Content-Type": "application/json"};
  await (await fetch("` + otherURL + `/oauth/token", {method: "POST", headers: {"Glovo-Device-Urn": "EVIL-DEVICE"}})).text();
  await (await fetch("` + apiURL + `/oauth/token", {method: "POST", headers: h, body: "{}"})).text();
  await (await fetch("` + apiURL + `/v3/me", {headers: h})).text();
})();`
}

func runRealCapture(t *testing.T, cfg captureConfig) (map[string]any, string, string) {
	t.Helper()
	var stderr strings.Builder
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	sess, msg := captureGlovo(ctx, cfg, os.Getenv("HOME"), time.Now, &stderr)
	if strings.Contains(stderr.String()+msg, "MARKER") {
		t.Fatalf("output carries session data: %q %q", stderr.String(), msg)
	}
	noProfileLeft(t, cfg.tempDir)
	return sess, msg, stderr.String()
}

func TestRealChromeCapture(t *testing.T) {
	cfg := fakeGlovo(t, signInScript)
	sess, msg, _ := runRealCapture(t, cfg)
	if msg != "" {
		t.Fatal(msg)
	}
	if sess["accessToken"] != "MARKER-ACCESS" || sess["refreshToken"] != "MARKER-REFRESH" || sess["deviceUrn"] != "MARKER-DEVICE" {
		t.Fatalf("session %v", sess)
	}
	if id, _ := numericID(sess["customerId"]); id != "4242" {
		t.Fatalf("customer id %v", sess["customerId"])
	}
	if loc, _ := sess["location"].(map[string]string); loc["cityCode"] != "BCN" {
		t.Fatalf("location %v", sess["location"])
	}
}

// A sign-in inside a frame of another site is seen too.
func TestRealChromeCaptureInAFrame(t *testing.T) {
	cfg := fakeGlovo(t, func(apiURL, otherURL string) string {
		return `const f = document.createElement("iframe");
f.src = location.origin.replace("127.0.0.1", "localhost") + "/frame?js=" + encodeURIComponent(` + "`" + signInScript(apiURL, otherURL) + "`" + `);
addEventListener("DOMContentLoaded", () => document.body.appendChild(f));`
	})
	sess, msg, _ := runRealCapture(t, cfg)
	if msg != "" || sess["refreshToken"] != "MARKER-REFRESH" {
		t.Fatalf("%q", msg)
	}
}

func TestRealChromeTimeoutWithoutARefreshToken(t *testing.T) {
	cfg := fakeGlovo(t, func(apiURL, otherURL string) string {
		return `fetch("` + otherURL + `/oauth/token", {method: "POST"});
fetch("` + apiURL + `/oauth/2fa/start", {method: "POST"});`
	})
	// The wait covers the page load and the requests too, which took more than
	// five seconds on a CI runner.
	cfg.timeout = 30 * time.Second
	if _, msg, _ := runRealCapture(t, cfg); msg != msgGlovoNoRefresh {
		t.Fatalf("%q", msg)
	}
}

// The user closes the window: the page does it here.
func TestRealChromeWindowClosed(t *testing.T) {
	cfg := fakeGlovo(t, func(string, string) string {
		return `setTimeout(() => window.close(), 1000);`
	})
	cfg.extraArgs = append(cfg.extraArgs, "--blink-settings=allowScriptsToCloseWindows=true")
	start := time.Now()
	if _, msg, _ := runRealCapture(t, cfg); msg != msgGlovoClosed {
		t.Fatalf("%q", msg)
	}
	if time.Since(start) > 30*time.Second {
		t.Fatal("only the timeout noticed")
	}
}
