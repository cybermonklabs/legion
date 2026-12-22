//go:build linux && e2e

// The pseudo-terminal the role-prompt proof (role_prompt_rule_live_test.go) runs `legion
// controller start` at, as an operator's terminal runs it. It is Linux's: it unlocks and names the
// terminal /dev/ptmx opens with Linux's own ioctls (TIOCSPTLCK, TIOCGPTN) and opens it under
// /dev/pts. Every live proof that drives real panes runs on Linux alone, and the counterpart on any
// other platform fails the test that calls it (role_prompt_rule_terminal_other_test.go), so this
// package still builds where the proofs cannot run.
package daemon

import (
	"io"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

// startInTerminal starts argv with env in dir at a pseudo-terminal of its own, as an operator's
// terminal runs a command: its standard streams the terminal's, in a session of its own whose
// controlling terminal that is. What it writes to the terminal goes to log. The test's end kills
// its process group. It answers the command and a channel closed once the command has exited.
func startInTerminal(t *testing.T, argv, env []string, dir, log string) (*exec.Cmd, <-chan struct{}) {
	t.Helper()
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open a pseudo-terminal: %v", err)
	}
	fd := int(master.Fd())
	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		t.Fatalf("unlock the pseudo-terminal: %v", err)
	}
	n, err := unix.IoctlGetInt(fd, unix.TIOCGPTN)
	if err != nil {
		t.Fatalf("name the pseudo-terminal: %v", err)
	}
	if err := unix.IoctlSetWinsize(fd, unix.TIOCSWINSZ, &unix.Winsize{Row: 50, Col: 160}); err != nil {
		t.Fatalf("size the pseudo-terminal: %v", err)
	}
	terminal, err := os.OpenFile("/dev/pts/"+strconv.Itoa(n), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatalf("open the pseudo-terminal's /dev/pts/%d: %v", n, err)
	}
	out, err := os.Create(log)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, env
	cmd.Stdin, cmd.Stdout, cmd.Stderr = terminal, terminal, terminal
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true, Setctty: true, Ctty: 0}
	if err := cmd.Start(); err != nil {
		t.Fatalf("start %s at a pseudo-terminal: %v", strings.Join(argv, " "), err)
	}
	_ = terminal.Close()
	copied := make(chan struct{})
	go func() {
		_, _ = io.Copy(out, master)
		_ = out.Close()
		close(copied)
	}()
	waited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(waited)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-waited
		_ = master.Close()
		select {
		case <-copied:
		case <-time.After(5 * time.Second):
		}
	})
	return cmd, waited
}
