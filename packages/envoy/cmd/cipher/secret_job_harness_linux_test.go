//go:build linux && (amd64 || arm64)

package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/internal/testwait"
	"golang.org/x/sys/unix"
)

type promptShell struct {
	t              *testing.T
	controller     *os.File
	ctlFd          int
	terminal       int
	bash           *exec.Cmd
	out            bytes.Buffer
	from           int
	pid            int
	history        string
	typed          []string
	env            string
	wrapperIgnores string
}

func rawFd(f *os.File) (int, error) {
	raw, err := f.SyscallConn()
	if err != nil {
		return 0, err
	}
	var fd int
	if ctlErr := raw.Control(func(sysfd uintptr) { fd = int(sysfd) }); ctlErr != nil {
		return 0, ctlErr
	}
	return fd, nil
}

func newPromptShell(t *testing.T) *promptShell {
	t.Helper()
	controller, tty := openPTY(t)
	ctlFd, err := rawFd(controller)
	if err != nil {
		t.Fatal(err)
	}
	terminal, err := rawFd(tty)
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	cmd := exec.Command("env", "--default-signal=HUP,INT,QUIT,TERM", "bash", "--norc", "--noprofile", "-i")
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "HISTFILE=" + filepath.Join(home, "history"), "PS1=PROMPT$ ", "TERM=dumb"}
	cmd.Stdin, cmd.Stdout, cmd.Stderr = tty, tty, tty
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	s := &promptShell{t: t, controller: controller, ctlFd: ctlFd, terminal: terminal, bash: cmd, history: filepath.Join(home, "history")}
	t.Cleanup(func() {
		if s.pid != 0 {
			_ = syscall.Kill(s.pid, syscall.SIGKILL)
		}
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	s.wait("PROMPT$ ")
	return s
}

func TestManagedAirlockCommandKeepsTerminalJobControl(t *testing.T) {
	t.Parallel()
	requireForegroundRead(t)
	const origin = "origin.example.com"
	const proof = "live-terminal-fixture-proof"
	authority, err := proxyrulestest.NewAuthority("terminal fixture Airlock")
	if err != nil {
		t.Fatal(err)
	}
	proxy := newTLSAirlockWithPodProof(t, authority, authority, origin, proof)
	broker := newCipherStandIn(t)
	broker.answerReleaseThrough(t, "release-mixed.json", map[string]releaseEntry{
		"DEMO": {from: "AIRLOCK_DEMO_TOKEN", hosts: []string{origin}},
	}, proxy.url(), string(authority.CertificatePEM()))
	broker.requirePodProof(t)
	tokenFile := filepath.Join(t.TempDir(), "projected-token")
	if err := os.WriteFile(tokenFile, []byte(proof), 0o600); err != nil {
		t.Fatal(err)
	}
	binary, keyDir := buildAgentSecrets(t), newKeyDir(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	shell := newPromptShell(t)
	env := append(hostIsolation(t), "AGENT_SECRETS_URL="+broker.URL(), "AGENT_SECRETS_KEY_DIR="+keyDir,
		tlsURLVar+"="+proxy.url(), "AGENT_SECRETS_MACHINE_IDENTITY=kubernetes", "AGENT_SECRETS_MACHINE_TOKEN_FILE="+tokenFile)
	const announce = `printf 'WRAPPER_%s=%d\n' PID "$$"; exec "$@"`
	const child = `printf 'CHILD_%s=%d\n' PID "$$"; IFS= read -r line || exit 1; printf 'READ_%s\n' "$line"; "$@" && exit 37`
	words := []string{"sh", "-c", announce, "sh", "env"}
	words = append(words, env...)
	words = append(words, binary, "DEMO", "--", "sh", "-c", child, "sh", "env", tlsClientURLVar+"=https://"+origin+"/go",
		self, "-test.run=^TestAirlockTLSGoClientChild$", "-test.count=1")
	for i, word := range words {
		words[i] = shellword.Word(word)
	}
	shell.reset()
	shell.send(strings.Join(words, " ") + "\r")
	pid := func(marker string) int {
		_, start := shell.waitFrom(shell.from, "\r\n"+marker)
		_, end := shell.waitFrom(start, "\r\n")
		shell.from = end
		pid, err := strconv.Atoi(shell.out.String()[start : end-2])
		if err != nil {
			t.Fatal(err)
		}
		return pid
	}
	shell.pid = pid("WRAPPER_PID=")
	childPID := pid("CHILD_PID=")
	group, err := syscall.Getpgid(childPID)
	if err != nil {
		t.Fatal(err)
	}
	foreground, err := unix.IoctlGetInt(shell.ctlFd, unix.TIOCGPGRP)
	if err != nil || foreground != group {
		t.Fatalf("command group %d, terminal foreground group %d (%v)", group, foreground, err)
	}
	shell.send("\x1a")
	shell.next("PROMPT$ ")
	shell.send("fg\r")
	shell.waitForeground(group)
	shell.send("from-terminal\r")
	shell.next("READ_from-terminal\r\n")
	shell.next("reached-origin\r\n")
	shell.next("PROMPT$ ")
	shell.send("printf 'EXIT_%s=%d\\n' STATUS \"$?\"\r")
	shell.next("EXIT_STATUS=37\r\n")
	shell.pid = 0
	seen := proxy.take(t)
	if !slices.Equal(seen.podProofs, []string{proof}) || !slices.Equal(seen.calls, []string{"GET /go"}) {
		t.Fatal("the resumed command did not reach the origin through the managed relay")
	}
}

func (s *promptShell) send(text string) {
	s.t.Helper()
	if _, err := s.controller.Write([]byte(text)); err != nil {
		s.t.Fatal(err)
	}
}

func (s *promptShell) holdReads() (release func()) {
	s.t.Helper()
	file := filepath.Join(s.t.TempDir(), "release")
	s.env += "AGENT_SECRETS_JOB_HOLD_READS=" + shellword.Word(file) + " "
	return func() {
		s.t.Helper()
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			s.t.Fatal(err)
		}
	}
}

func (s *promptShell) nextReadWait(ms int64) {
	s.t.Helper()
	want := fmt.Sprintf("READ_WAIT=%d\r\n", ms)
	if s.next(want, "RETURNED ") != want {
		s.t.Fatalf("prompt returned before %q; terminal showed %q", want, s.out.String())
	}
}

const setupOutranDeadline = "SETUP_OUTRAN_DEADLINE"

const deadlineReached = "DEADLINE_REACHED"

func stallRetries(t *testing.T, scenario func(s *promptShell) bool) {
	t.Helper()
	for attempt := 1; !scenario(newPromptShell(t)); attempt++ {
		if attempt == 3 {
			t.Fatalf("setup missed the value deadline in %d runs", attempt)
		}
		t.Logf("run %d: setup missed the value deadline; running it again", attempt)
	}
}

func (s *promptShell) reset() {
	s.out.Reset()
	s.from = 0
}

func (s *promptShell) wait(want string) {
	s.t.Helper()
	s.waitFirst(want)
}

func (s *promptShell) waitFirst(wants ...string) string {
	s.t.Helper()
	first, _ := s.waitFrom(0, wants...)
	return first
}

func (s *promptShell) next(wants ...string) string {
	s.t.Helper()
	first, end := s.waitFrom(s.from, wants...)
	s.from = end
	return first
}

func (s *promptShell) waitFrom(from int, wants ...string) (string, int) {
	s.t.Helper()
	buf := make([]byte, 4096)
	for {
		first, at := "", -1
		for _, want := range wants {
			if i := strings.Index(s.out.String()[from:], want); i >= 0 && (at < 0 || i < at) {
				first, at = want, i
			}
		}
		if at >= 0 {
			return first, from + at + len(first)
		}
		if waitsGaveUp(s.t) {
			s.t.Fatalf("waiting for one of %q; terminal showed %q", wants, s.out.String())
		}
		_ = s.controller.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		n, _ := s.controller.Read(buf)
		s.out.Write(buf[:n])
	}
}

func helperTimeout(t *testing.T) string {
	deadline, ok := t.Deadline()
	if !ok {
		return ""
	}
	return " -test.timeout=" + max(time.Until(deadline)-waitMargin(), time.Millisecond).String()
}

func (s *promptShell) start(wrapper bool, background bool) bool {
	s.t.Helper()
	reference := ""
	if background {
		reference = "AGENT_SECRETS_JOB_REFERENCE=" + s.foregroundState() + " "
	}
	command := reference + s.env + "AGENT_SECRETS_JOB_HELPER=1 " + shellword.Word(os.Args[0]) + " -test.run='^TestPromptJobHelper$'" + helperTimeout(s.t)
	if wrapper {
		ignores := s.wrapperIgnores
		if ignores == "" {
			ignores = "TSTP"
		}
		command = "bash -c " + shellword.Word("trap '' "+ignores+"; "+command+"; echo WRAPPER_DONE")
	}
	if background {
		command += " &"
	}
	s.reset()
	s.typed = append(s.typed, command)
	s.send(command + "\r")
	s.wait("HELPER_PID=")
	s.wait("\r\nHELPER_READY\r\n")
	start := strings.Index(s.out.String(), "HELPER_PID=") + len("HELPER_PID=")
	pid, err := strconv.Atoi(strings.Fields(s.out.String()[start:])[0])
	if err != nil {
		s.t.Fatal(err)
	}
	s.pid = pid
	marker := "Value for DEMO_KEY: "
	if background {
		marker = "PROMPT_STARTING"
	}
	first, end := s.waitFrom(0, marker, setupOutranDeadline)
	if first == setupOutranDeadline {
		return false
	}
	shown := s.out.String()
	deadlineLine := deadlineReached + "\r\n"
	if at := strings.Index(shown[:end], deadlineLine); at >= 0 {
		end = at
	}
	s.reset()
	s.out.WriteString(shown[end:])
	return true
}

func (s *promptShell) foregroundState() string {
	s.t.Helper()
	s.reset()
	probe := "AGENT_SECRETS_JOB_HELPER=1 AGENT_SECRETS_JOB_PROBE=1 " + shellword.Word(os.Args[0]) + " -test.run='^TestPromptJobHelper$'"
	s.typed = append(s.typed, probe)
	s.send(probe + "\r")
	s.wait("FOREGROUND_STATE=")
	s.wait(" END")
	s.wait("PROMPT$ ")
	start := strings.Index(s.out.String(), "FOREGROUND_STATE=") + len("FOREGROUND_STATE=")
	return strings.Fields(s.out.String()[start:])[0]
}

func termiosKey(t *unix.Termios) string {
	return fmt.Sprintf("%x.%x.%x.%x.%x.%x.%x.%x", t.Iflag, t.Oflag, t.Cflag, t.Lflag, t.Line, t.Cc[:], t.Ispeed, t.Ospeed)
}

func (s *promptShell) waitForeground(pid int) {
	s.t.Helper()
	for ; ; time.Sleep(time.Millisecond) {
		foreground, err := unix.IoctlGetInt(s.ctlFd, unix.TIOCGPGRP)
		if err != nil {
			s.t.Fatal(err)
		}
		if foreground == pid {
			return
		}
		if waitsGaveUp(s.t) {
			s.t.Fatalf("terminal foreground group = %d, want %d", foreground, pid)
		}
	}
}

func requireForegroundRead(t *testing.T) {
	t.Helper()
	controller, _ := openPTY(t)
	fd, err := rawFd(controller)
	if err != nil {
		t.Fatal(err)
	}
	var group int
	for {
		group, err = unix.IoctlGetInt(fd, unix.TIOCGPGRP)
		if !errors.Is(err, unix.EINTR) {
			break
		}
	}
	if err != nil && !errors.Is(err, unix.ENOTTY) {
		t.Fatalf("TIOCGPGRP on a pseudo-terminal's controller: %v", err)
	}
	answered := fmt.Sprintf("group %d", group)
	if err != nil {
		answered = err.Error()
	}
	requireKernel(t, err == nil, "TIOCGPGRP on a pseudo-terminal's controller to name the process group that holds the terminal",
		"answered TIOCGPGRP on a fresh pair's controller with "+answered)
}

func (s *promptShell) noShellValue(markers ...string) {
	s.t.Helper()
	s.wait("PROMPT$ ")
	s.wait("RESTORED=true LABEL_HELD=true")
	s.send("history -w; printf 'HISTORY_%s\\n' SAVED\r")
	s.wait("HISTORY_SAVED")
	history, err := os.ReadFile(s.history)
	if err != nil {
		s.t.Fatal(err)
	}
	terminal := s.out.String()
	for _, command := range s.typed {
		for _, shown := range []string{command, strings.TrimSuffix(command, " &")} {
			history = bytes.ReplaceAll(history, []byte(shown), nil)
			terminal = strings.ReplaceAll(terminal, shown, "")
		}
	}
	for _, marker := range markers {
		if strings.Contains(terminal, marker) || bytes.Contains(history, []byte(marker)) {
			s.t.Fatalf("value reached the screen or shell history: terminal=%q history=%q", s.out.String(), history)
		}
	}
}

type labelCheck struct {
	shown, held bool
}

func (c *labelCheck) Write(p []byte) (int, error) {
	if bytes.HasPrefix(p, []byte("Value for ")) {
		foreground, fgErr := unix.IoctlGetInt(0, unix.TIOCGPGRP)
		tio, tioErr := unix.IoctlGetTermios(0, unix.TCGETS)
		c.held = (!c.shown || c.held) && fgErr == nil && tioErr == nil &&
			foreground == unix.Getpgrp() && tio.Lflag&unix.ECHO == 0
		c.shown = true
	}
	return os.Stderr.Write(p)
}

//nolint:paralleltest // it signals the test process or changes its signal handling (main.watchCreateSignals, signal.Notify); it sets a package variable the package's other tests read (maxPasteDrain set from AGENT_SECRETS_JOB_PASTE_BOUND).
func TestPromptJobHelper(t *testing.T) {
	if os.Getenv("AGENT_SECRETS_JOB_HELPER") == "" {
		t.Skip("subprocess helper")
	}
	if os.Getenv("AGENT_SECRETS_JOB_PROBE") != "" {
		tio, err := unix.IoctlGetTermios(0, unix.TCGETS)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("FOREGROUND_STATE=%s END\n", termiosKey(tio))
		return
	}
	fmt.Printf("HELPER_PID=%d\nHELPER_READY\n", os.Getpid())
	if bound := os.Getenv("AGENT_SECRETS_JOB_PASTE_BOUND"); bound != "" {
		d, err := time.ParseDuration(bound)
		if err != nil {
			t.Fatal(err)
		}
		maxPasteDrain = d
	}
	if os.Getenv("AGENT_SECRETS_JOB_FAIL_DISCARD") != "" {
		discardInput = func(int) error { return errors.New("TIOCFLUSH failed") }
	}
	if hook := os.Getenv("AGENT_SECRETS_JOB_DEATH_HOOK"); hook != "" {
		onSignalDeath = func() {
			fmt.Println("DEATH_HOOK_RAN")
			if hook == "hang" {
				time.Sleep(time.Hour)
			}
		}
		onSecondSignal = func(sig os.Signal) { fmt.Println("SECOND_SIGNAL_LINE", sig) }
		defer watchCreateSignals()()
	}
	reference := os.Getenv("AGENT_SECRETS_JOB_REFERENCE")
	if reference == "" {
		saved, err := unix.IoctlGetTermios(0, unix.TCGETS)
		if err != nil {
			t.Fatal(err)
		}
		reference = termiosKey(saved)
	} else {
		testwait.Eventually(t, "bash's line editor to take the terminal", func() bool {
			tio, err := unix.IoctlGetTermios(0, unix.TCGETS)
			if err != nil {
				t.Fatal(err)
			}
			return tio.Lflag&unix.ICANON == 0
		})
		fmt.Println("PROMPT_STARTING")
		if os.Getenv("AGENT_SECRETS_JOB_AFTER_SHELL_EXIT") != "" {
			shell, err := unix.Getsid(0)
			if err != nil || shell <= 0 {
				t.Fatalf("read the shell's session ID: %d, %v", shell, err)
			}
			testwait.Eventually(t, "the session-leader shell to exit", func() bool {
				leader, err := readProcStat(shell)
				if errors.Is(err, os.ErrNotExist) || errors.Is(err, unix.ESRCH) {
					return true
				}
				if err != nil {
					t.Fatal(err)
				}
				return leader.state == 'Z' || leader.state == 'X'
			})
			var group int
			for {
				group, err = unix.IoctlGetInt(0, unix.TIOCGPGRP)
				if !errors.Is(err, unix.EINTR) {
					break
				}
			}
			if err == nil {
				fmt.Printf("TERMINAL_AFTER_SHELL_EXIT=kept (TIOCGPGRP answered group %d)\n", group)
				return
			}
			if !errors.Is(err, unix.ENOTTY) {
				t.Fatalf("TIOCGPGRP after the session-leader shell exited: %v", err)
			}
			fmt.Println("TERMINAL_AFTER_SHELL_EXIT=gone")
		}
	}
	var window time.Duration
	if d := os.Getenv("AGENT_SECRETS_JOB_DEADLINE"); d != "" {
		var err error
		if window, err = time.ParseDuration(d); err != nil {
			t.Fatal(err)
		}
		valueReadWindow = window
	}
	var deadline time.Time
	midEntry, held, readOn := os.Getenv("AGENT_SECRETS_JOB_DEADLINE_MID_ENTRY") != "", false, false
	real := readTerminal
	quiet, readSome := false, false
	announceIgnoredStop := os.Getenv("AGENT_SECRETS_JOB_ANNOUNCE_IGNORED_STOP") != ""
	stopRead := false
	announceDeadline := os.Getenv("AGENT_SECRETS_JOB_ANNOUNCE_DEADLINE") != ""
	printDeadline := sync.OnceFunc(func() { fmt.Println(deadlineReached) })
	holdReads := os.Getenv("AGENT_SECRETS_JOB_HOLD_READS")
	read := func(fd, wake int, buf []byte, timeout int) (int, error) {
		if holdReads == "" || timeout == 0 {
			return real(fd, wake, buf, timeout)
		}
		if _, err := os.Stat(holdReads); err == nil {
			return real(fd, wake, buf, timeout)
		}
		if timeout < 0 {
			fmt.Println("READ_WAIT=-1")
			return real(fd, wake, buf, timeout)
		}
		fmt.Printf("READ_WAIT=%d\n", timeout)
		for {
			n, err := real(fd, wake, buf, 20)
			if errors.Is(err, unix.EINTR) {
				continue
			}
			if n != 0 || err != nil {
				return n, err
			}
			if _, err := os.Stat(holdReads); err == nil {
				return real(fd, wake, buf, timeout)
			}
		}
	}
	reads := 0
	readTerminal = func(fd, wake int, buf []byte, timeout int) (int, error) {
		reads++
		if stopRead {
			fmt.Println("IGNORED_STOP_HANDLED")
			stopRead = false
		}
		if midEntry && !readSome {
			timeout, wake = -1, -1
		}
		if timeout >= 0 && !quiet {
			quiet = true
			fmt.Println("QUIET_READY")
			if os.Getenv("AGENT_SECRETS_JOB_HOLD_QUIET") != "" {
				timeout = -1
			}
		}
		if held && !readOn {
			readOn = true
			fmt.Println("READING_ON")
		}
		if midEntry && readSome && !held {
			held = true
			if time.Until(deadline) > 0 {
				time.Sleep(time.Until(deadline))
				timeout = 0
				fmt.Println("DEADLINE_PASSED")
			} else {
				readOn = true
				fmt.Println("DEADLINE_PASSED")
				fmt.Println("READING_ON")
			}
		}
		n, err := read(fd, wake, buf, timeout)
		if announceIgnoredStop && n > 0 && bytes.IndexByte(buf[:n], '\x1a') >= 0 {
			stopRead = true
		}
		if n > 0 && !readSome {
			readSome = true
			if announceDeadline && !deadline.IsZero() && !time.Now().Before(deadline) {
				printDeadline()
			}
			fmt.Println("READ_SOME")
		}
		return n, err
	}
	label := &labelCheck{}
	if window != 0 {
		deadline = time.Now().Add(window)
		if announceDeadline {
			timer := time.AfterFunc(time.Until(deadline), printDeadline)
			defer timer.Stop()
		}
	}
	value, err := readSecretValue("DEMO_KEY", "agent-secrets secret set DEMO_KEY", deadline, label)
	if midEntry && reads == 0 && errors.Is(err, errValueTimedOut) {
		fmt.Println(setupOutranDeadline)
	}
	restored, restoreErr := unix.IoctlGetTermios(0, unix.TCGETS)
	fmt.Printf("RETURNED %v MATCH=%t EMPTY=%t RESTORED=%t LABEL_HELD=%t\n", err, value == "headtail", value == "",
		restoreErr == nil && termiosKey(restored) == reference, label.shown && label.held)
}

func (s *promptShell) jobStopped() {
	s.t.Helper()
	for ; ; time.Sleep(10 * time.Millisecond) {
		s.reset()
		s.send("jobs %1\r")
		s.wait("PROMPT$ ")
		if strings.Contains(s.out.String(), "Stopped") {
			return
		}
		if waitsGaveUp(s.t) {
			s.t.Fatalf("bash never saw the job stop: %q", s.out.String())
		}
	}
}

func (s *promptShell) allInputRead() {
	s.t.Helper()
	for ; ; time.Sleep(time.Millisecond) {
		queued, err := unix.IoctlGetInt(s.terminal, unix.TIOCINQ)
		if err != nil {
			s.t.Fatal(err)
		}
		if queued == 0 {
			return
		}
		if waitsGaveUp(s.t) {
			s.t.Fatalf("the prompt left %d bytes unread", queued)
		}
	}
}

func catches(t *testing.T, pid int, sig syscall.Signal) bool {
	t.Helper()
	return signalMaskHas(t, pid, "SigCgt", sig)
}

func ignores(t *testing.T, pid int, sig syscall.Signal) bool {
	t.Helper()
	return signalMaskHas(t, pid, "SigIgn", sig)
}

func signalMaskHas(t *testing.T, pid int, field string, sig syscall.Signal) bool {
	t.Helper()
	status, err := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	if err != nil {
		t.Fatal(err)
	}
	for _, line := range strings.Split(string(status), "\n") {
		if mask, ok := strings.CutPrefix(line, field+":"); ok {
			bits, err := strconv.ParseUint(strings.TrimSpace(mask), 16, 64)
			if err != nil {
				t.Fatal(err)
			}
			return bits&(1<<(uint(sig)-1)) != 0
		}
	}
	t.Fatalf("no %s line in /proc/%d/status", field, pid)
	return false
}

func requireSignalDispositions(t *testing.T) {
	t.Helper()
	status, err := os.ReadFile("/proc/self/status")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for _, field := range []string{"SigCgt:", "SigIgn:"} {
		if strings.Contains(string(status), "\n"+field) {
			lines = append(lines, field)
		}
	}
	requireKernel(t, len(lines) == 2, "/proc/<pid>/status to show how the process handles each signal (its SigCgt and SigIgn lines)",
		fmt.Sprintf("showed %d of those two lines in /proc/self/status %q", len(lines), lines))
}
