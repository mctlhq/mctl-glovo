package main

// The Chrome process of the Glovo sign-in (see capture.go).
//
// Chrome is controlled over the DevTools protocol on a pipe
// (--remote-debugging-pipe): it reads commands from file descriptor 3 and
// writes to file descriptor 4, both inherited from this process only. No
// debugging port is opened, so no other local process can attach to the
// window in which the user signs in. The protocol on the pipe is one JSON
// message followed by a NUL byte, which the standard library covers; the
// usual Go DevTools clients connect through a localhost port instead.
//
// Chrome runs on a fresh temporary profile. It holds the Glovo cookies and
// web storage of the sign-in, so it is removed on every way out of the
// capture.

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"time"
)

const (
	// chromeEnv overrides the browser binary; the -chrome flag wins over it.
	chromeEnv     = "GLOVO_LINK_CHROME"
	profilePrefix = "glovo-link-chrome-"
	// maxMessage bounds one DevTools message.
	maxMessage = 32 << 20
)

// findChrome returns the browser binary: the one the caller named, else the
// installed Google Chrome (or Chromium on Linux). Nothing is downloaded.
func findChrome(explicit, home string) (string, bool) {
	if explicit != "" {
		return explicit, isExecutable(explicit)
	}
	switch runtime.GOOS {
	case "darwin":
		const app = "Google Chrome.app/Contents/MacOS/Google Chrome"
		candidates := []string{"/Applications/" + app}
		if home != "" {
			candidates = append(candidates, filepath.Join(home, "Applications", app))
		}
		for _, c := range candidates {
			if isExecutable(c) {
				return c, true
			}
		}
	case "linux":
		for _, name := range []string{"google-chrome", "google-chrome-stable", "chromium", "chromium-browser"} {
			if p, err := exec.LookPath(name); err == nil {
				return p, true
			}
		}
	}
	return "", false
}

func isExecutable(path string) bool {
	st, err := os.Stat(path) // #nosec G703 -- the user's own browser path
	return err == nil && st.Mode().IsRegular() && st.Mode().Perm()&0o111 != 0
}

// chromeArgs are all the switches the browser is started with: the pipe, the
// throwaway profile and no first-run screens. On Linux the profile does not
// use the desktop keyring, so no unlock prompt appears for a profile that is
// deleted minutes later. There is no automation or anti-detection switch.
func chromeArgs(profile string, extra []string) []string {
	args := []string{
		"--remote-debugging-pipe",
		"--user-data-dir=" + profile,
		"--no-first-run",
		"--no-default-browser-check",
	}
	if runtime.GOOS == "linux" {
		args = append(args, "--password-store=basic")
	}
	args = append(args, extra...)
	return append(args, "about:blank")
}

type cdpMessage struct {
	ID        int             `json:"id"`
	Method    string          `json:"method"`
	SessionID string          `json:"sessionId"`
	Params    json.RawMessage `json:"params"`
	Result    json.RawMessage `json:"result"`
	Error     json.RawMessage `json:"error"`
}

type cdpCommand struct {
	ID        int            `json:"id"`
	Method    string         `json:"method"`
	SessionID string         `json:"sessionId,omitempty"`
	Params    map[string]any `json:"params,omitempty"`
}

// chrome is one running browser and its DevTools pipe.
type chrome struct {
	cmd      *exec.Cmd
	profile  string
	toChrome *os.File
	fromIt   *os.File
	messages chan cdpMessage // closed when the pipe ends
	outgoing chan []byte
	exited   chan struct{} // closed when the process has been reaped
	quit     chan struct{}
	nextID   int
}

var errProfileLeft = errors.New("the temporary profile is still there")

// startChrome creates the temporary profile and starts the browser. On an
// error nothing is left behind, or errProfileLeft says that something is.
func startChrome(path, tempDir string, extraArgs, extraEnv []string) (*chrome, error) {
	profile, err := os.MkdirTemp(tempDir, profilePrefix+"*")
	if err != nil {
		return nil, err
	}
	fail := func(cause error, files ...*os.File) (*chrome, error) {
		for _, f := range files {
			_ = f.Close()
		}
		if removeProfile(profile) != nil {
			return nil, errProfileLeft
		}
		return nil, cause
	}
	cmdR, cmdW, err := os.Pipe()
	if err != nil {
		return fail(err)
	}
	evR, evW, err := os.Pipe()
	if err != nil {
		return fail(err, cmdR, cmdW)
	}
	cmd := exec.Command(path, chromeArgs(profile, extraArgs)...) // #nosec G204 -- the user's own browser binary, no shell
	cmd.ExtraFiles = []*os.File{cmdR, evW}                       // descriptors 3 and 4
	if len(extraEnv) > 0 {
		cmd.Env = append(os.Environ(), extraEnv...)
	}
	// Chrome's own output is discarded (a nil Stdout is /dev/null): it can
	// name URLs. Its own process group keeps a terminal Ctrl-C away from it,
	// so this process decides when it ends, and lets close() end its helpers.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return fail(err, cmdR, cmdW, evR, evW)
	}
	_ = cmdR.Close()
	_ = evW.Close()
	c := &chrome{
		cmd:      cmd,
		profile:  profile,
		toChrome: cmdW,
		fromIt:   evR,
		messages: make(chan cdpMessage, 1024),
		outgoing: make(chan []byte, 4096),
		exited:   make(chan struct{}),
		quit:     make(chan struct{}),
	}
	go func() { _ = cmd.Wait(); close(c.exited) }()
	go c.read()
	go c.write()
	return c, nil
}

func (c *chrome) read() {
	defer close(c.messages)
	r := bufio.NewReaderSize(c.fromIt, 64<<10)
	for {
		raw, err := readMessage(r)
		if err != nil {
			return
		}
		var m cdpMessage
		if json.Unmarshal(raw, &m) != nil {
			return
		}
		select {
		case c.messages <- m:
		case <-c.quit:
			return
		}
	}
}

// readMessage reads up to the next NUL byte, bounded by maxMessage.
func readMessage(r *bufio.Reader) ([]byte, error) {
	var buf []byte
	for {
		part, err := r.ReadSlice(0)
		if len(buf)+len(part) > maxMessage {
			return nil, io.ErrShortBuffer
		}
		buf = append(buf, part...)
		switch {
		case err == nil:
			return buf[:len(buf)-1], nil
		case !errors.Is(err, bufio.ErrBufferFull):
			return nil, err
		}
	}
}

func (c *chrome) write() {
	for {
		select {
		case b := <-c.outgoing:
			if _, err := c.toChrome.Write(b); err != nil {
				return
			}
		case <-c.quit:
			return
		}
	}
}

// send queues one command and returns its id. A command that cannot be sent
// is dropped: a browser that is gone shows up on the messages channel.
func (c *chrome) send(session, method string, params map[string]any) int {
	c.nextID++
	b, err := json.Marshal(cdpCommand{ID: c.nextID, Method: method, SessionID: session, Params: params})
	if err != nil {
		return c.nextID
	}
	// Never blocks: the queue is far larger than one sign-in needs, and a
	// stuck browser must not keep this process from closing it.
	select {
	case c.outgoing <- append(b, 0):
	default:
	}
	return c.nextID
}

// close asks the browser to exit, kills its process group if it has not
// done so within wait, and removes the profile.
func (c *chrome) close(wait time.Duration) error {
	c.send("", "Browser.close", nil)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	// The pipe is drained while waiting, so that a browser busy writing to it
	// can get to the command.
	messages := c.messages
wait:
	for {
		select {
		case <-c.exited:
			break wait
		case _, ok := <-messages:
			if !ok {
				messages = nil
			}
		case <-timer.C:
			break wait
		}
	}
	// Only the group this process created is signalled: what is left of the
	// browser and its helpers. "No such process" is the usual answer.
	_ = syscall.Kill(-c.cmd.Process.Pid, syscall.SIGKILL)
	<-c.exited
	close(c.quit)
	_ = c.toChrome.Close()
	_ = c.fromIt.Close()
	return removeProfile(c.profile)
}

// removeProfile deletes the profile and checks that it is gone. A helper
// process on its way out may still be writing, so it tries for a while.
func removeProfile(dir string) error {
	for attempt := 0; ; attempt++ {
		err := os.RemoveAll(dir)
		if err == nil {
			if _, serr := os.Lstat(dir); errors.Is(serr, os.ErrNotExist) {
				return nil
			}
		}
		if attempt >= 20 {
			return errProfileLeft
		}
		time.Sleep(100 * time.Millisecond)
	}
}
