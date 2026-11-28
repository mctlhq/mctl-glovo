package main

// A stand-in for Chrome and for Glovo's origin: the test binary, started as
// the "browser" with the DevTools pipe on descriptors 3 and 4, plays the
// network events of a scenario. No network is used. Like Chrome, it reports a
// target's traffic only after the helper enabled the network domain on it,
// and a new popup stays still until the helper resumes it.

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	fakeScenarioEnv = "GLOVO_LINK_FAKE_CHROME"
	fakeChildEnv    = "GLOVO_LINK_FAKE_CHILD"
)

func TestMain(m *testing.M) {
	switch {
	case os.Getenv(fakeChildEnv) != "":
		time.Sleep(60 * time.Second) // a helper process of the browser
		os.Exit(0)
	case os.Getenv(helperRunEnv) != "":
		runSignalHelper()
	case os.Getenv(fakeScenarioEnv) != "":
		runFakeChrome(os.Getenv(fakeScenarioEnv))
	}
	os.Exit(m.Run())
}

// exchangeEvent is one request and its answer.
type exchangeEvent struct {
	URL     string
	Method  string
	Status  int
	Headers map[string]string
	Body    string
	Base64  bool
	Type    string
	NoSend  bool // no requestWillBeSent
	// ExitAfter ends the browser right after this event.
	ExitAfter bool
}

type scenario struct {
	Dir string // where the fake records what it saw

	Login   []exchangeEvent // on the navigation to the login page
	Popup   []exchangeEvent // in a popup opened by the login page
	Profile []exchangeEvent // on the second navigation

	CloseWindow  bool // the user closes the window after the events
	Exit         bool // the process ends after the events
	AfterBodies  int  // but only once the helper was given this many bodies
	Quick        bool // the sign-in timeout is short: the test waits for it
	ExitAtStart  bool
	Mute         bool // never answers
	RefuseAttach bool
	NoEnable     bool // never answers Network.enable
	RefuseEnable bool
	Hang         bool // ignores Browser.close and the end of the pipe
	SpawnChild   bool
	LockProfile  bool // leaves a directory in the profile that cannot be removed
}

type fakeChrome struct {
	s        scenario
	out      *os.File
	enabled  map[string]bool
	resumed  map[string]bool
	bodies   map[string]exchangeEvent
	navs     int
	requests int
	served   int // response bodies given to the helper
	played   bool
	done     bool
}

func record(dir, name, line string) {
	f, err := os.OpenFile(filepath.Join(dir, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600) // #nosec G304 -- the test's own directory
	if err != nil {
		os.Exit(70)
	}
	_, _ = f.WriteString(line + "\n")
	_ = f.Close()
}

func runFakeChrome(path string) {
	time.AfterFunc(60*time.Second, func() { os.Exit(71) })
	raw, err := os.ReadFile(path) // #nosec G304 G703 -- the test's own file
	if err != nil {
		os.Exit(70)
	}
	f := &fakeChrome{out: os.NewFile(4, "events"), enabled: map[string]bool{}, resumed: map[string]bool{}, bodies: map[string]exchangeEvent{}}
	if json.Unmarshal(raw, &f.s) != nil {
		os.Exit(70)
	}
	record(f.s.Dir, "argv", strings.Join(os.Args[1:], "\n"))
	record(f.s.Dir, "pid", strconv.Itoa(os.Getpid()))
	var profile string
	for _, a := range os.Args[1:] {
		if v, ok := strings.CutPrefix(a, "--user-data-dir="); ok {
			profile = v
		}
	}
	// What a real profile holds after a sign-in.
	if os.MkdirAll(filepath.Join(profile, "Default"), 0o700) != nil || // #nosec G703 -- the profile the helper made
		os.WriteFile(filepath.Join(profile, "Default", "Cookies"), []byte("MARKER-COOKIE"), 0o600) != nil { // #nosec G703 -- the profile the helper made
		os.Exit(70)
	}
	if f.s.LockProfile {
		locked := filepath.Join(profile, "locked")
		if os.Mkdir(locked, 0o700) != nil || os.WriteFile(filepath.Join(locked, "f"), nil, 0o600) != nil || os.Chmod(locked, 0o500) != nil { // #nosec G302 G703 -- a directory in the test profile that cannot be removed
			os.Exit(70)
		}
	}
	if f.s.SpawnChild {
		child := exec.Command(os.Args[0]) // #nosec G204 G702 -- the test binary
		child.Env = append(os.Environ(), fakeChildEnv+"=1")
		if child.Start() != nil {
			os.Exit(70)
		}
		record(f.s.Dir, "child", strconv.Itoa(child.Process.Pid))
	}
	if f.s.ExitAtStart {
		os.Exit(1)
	}
	in := bufio.NewReader(os.NewFile(3, "commands"))
	for {
		msg, err := readMessage(in)
		if err != nil {
			break
		}
		var c cdpCommand
		if json.Unmarshal(msg, &c) != nil {
			os.Exit(70)
		}
		record(f.s.Dir, "commands", c.SessionID+" "+c.Method)
		if !f.s.Mute {
			f.command(c)
		}
	}
	if f.s.Hang {
		time.Sleep(60 * time.Second)
	}
	os.Exit(0)
}

func (f *fakeChrome) write(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		os.Exit(70)
	}
	_, _ = f.out.Write(append(b, 0))
}

func (f *fakeChrome) event(session, method string, params any) {
	f.write(map[string]any{"method": method, "sessionId": session, "params": params})
}

func (f *fakeChrome) reply(c cdpCommand, result any) {
	f.write(map[string]any{"id": c.ID, "sessionId": c.SessionID, "result": result})
}

func (f *fakeChrome) command(c cdpCommand) {
	switch c.Method {
	case "Browser.close":
		if !f.s.Hang {
			record(f.s.Dir, "closed", "asked")
			os.Exit(0)
		}
	case "Target.setAutoAttach":
		if c.SessionID == "" {
			if f.s.RefuseAttach {
				f.write(map[string]any{"id": c.ID, "error": map[string]any{"code": -1, "message": "MARKER-refused"}})
				return
			}
			f.reply(c, map[string]any{})
			f.event("", "Target.attachedToTarget", map[string]any{"sessionId": "PAGE", "targetInfo": map[string]any{"type": "page"}, "waitingForDebugger": false})
			return
		}
		f.reply(c, map[string]any{})
	case "Network.enable":
		if f.s.NoEnable {
			return
		}
		if f.s.RefuseEnable {
			f.write(map[string]any{"id": c.ID, "sessionId": c.SessionID, "error": map[string]any{"code": -1, "message": "MARKER-refused"}})
			return
		}
		f.enabled[c.SessionID] = true
		f.reply(c, map[string]any{})
	case "Runtime.runIfWaitingForDebugger":
		f.reply(c, map[string]any{})
		if c.SessionID == "POPUP" && !f.resumed["POPUP"] {
			f.resumed["POPUP"] = true
			f.play("POPUP", f.s.Popup)
			f.played = true
			f.after()
		}
	case "Page.navigate":
		f.reply(c, map[string]any{})
		url, _ := c.Params["url"].(string)
		record(f.s.Dir, "navigations", url)
		f.navs++
		if f.navs > 1 {
			f.play(c.SessionID, f.s.Profile)
			return
		}
		f.play(c.SessionID, f.s.Login)
		if len(f.s.Popup) > 0 {
			f.event(c.SessionID, "Target.attachedToTarget", map[string]any{"sessionId": "POPUP", "targetInfo": map[string]any{"type": "page"}, "waitingForDebugger": true})
			return
		}
		f.played = true
		f.after()
	case "Network.getResponseBody":
		id, _ := c.Params["requestId"].(string)
		e, ok := f.bodies[c.SessionID+"/"+id]
		if !ok {
			f.write(map[string]any{"id": c.ID, "sessionId": c.SessionID, "error": map[string]any{"code": -1, "message": "no body"}})
			return
		}
		f.reply(c, map[string]any{"body": e.Body, "base64Encoded": e.Base64})
		f.served++
		f.after()
	default:
		f.reply(c, map[string]any{})
	}
}

// after ends the window or the process, once the events are out and the
// helper has the bodies the scenario waits for. Everything goes down one pipe,
// so the helper reads those bodies first.
func (f *fakeChrome) after() {
	if !f.played || f.done || f.served < f.s.AfterBodies {
		return
	}
	switch {
	case f.s.Exit:
		os.Exit(0)
	case f.s.CloseWindow:
		f.done = true
		f.event("", "Target.detachedFromTarget", map[string]any{"sessionId": "PAGE"})
	}
}

func (f *fakeChrome) play(session string, events []exchangeEvent) {
	if !f.enabled[session] {
		return
	}
	for _, e := range events {
		f.requests++
		id := fmt.Sprintf("r%d", f.requests)
		if !e.NoSend {
			f.event(session, "Network.requestWillBeSent", map[string]any{"requestId": id, "request": map[string]any{"url": e.URL, "method": e.Method, "headers": e.Headers}})
		}
		f.bodies[session+"/"+id] = e
		f.event(session, "Network.responseReceived", map[string]any{"requestId": id, "type": e.Type, "response": map[string]any{"url": e.URL, "status": e.Status}})
		f.event(session, "Network.loadingFinished", map[string]any{"requestId": id})
		if e.ExitAfter {
			os.Exit(0)
		}
	}
}

// --- helpers for the tests -----------------------------------------------

func alive(pid int) bool { return syscall.Kill(pid, 0) == nil }

func recorded(t *testing.T, dir, name string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(dir, name)) // #nosec G304 -- the test's own directory
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
}

func recordedPID(t *testing.T, dir, name string) int {
	t.Helper()
	l := recorded(t, dir, name)
	if len(l) != 1 {
		t.Fatalf("%s: %v", name, l)
	}
	pid, err := strconv.Atoi(l[0])
	if err != nil || pid <= 1 {
		t.Fatalf("%s: %q", name, l[0])
	}
	return pid
}
