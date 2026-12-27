package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghroute/ghroutetest"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func recordsChild(pidFile, seconds string) string {
	return "sleep " + seconds + " & echo $! >" + shellprefix.Literal(pidFile+".new") + "; mv " + shellprefix.Literal(pidFile+".new") + " " + shellprefix.Literal(pidFile)
}

func signalWhileHeld(t *testing.T, command *exec.Cmd, name, pidFile, seconds, what string, sig syscall.Signal) {
	t.Helper()
	ghroutetest.KillRecordedHelper(t, pidFile, seconds)
	command.Env = append(command.Env, testDeadlineEnv+"="+time.Now().Add(48*time.Hour).Format(time.RFC3339Nano),
		testSpanEnv+"="+(48*time.Hour).String(), testReserveEnv+"="+testwait.Margin().String())
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	printed, err := os.Create(filepath.Join(t.TempDir(), "printed"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { printed.Close() })
	command.Stdout, command.Stderr = printed, printed
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	var waited error
	go func() {
		waited = command.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		select {
		case <-exited:
		default:
			_ = command.Process.Kill()
			<-exited
			t.Logf("%s still ran when the test ended, having printed: %s", name, readRecord(t, printed.Name()))
		}
	})
	var pid int
	testwait.WithinPolling(t, testwait.Remaining(t), testwait.Poll, "the stand-in to hold "+what, func() bool {
		var running bool
		pid, running = ghroutetest.RecordedHelper(pidFile, seconds)
		return running
	})
	if pid <= 0 || !ghroutetest.HelperRunning(pid, seconds) {
		t.Fatalf("the stand-in holding %s had recorded no running pid (%d) in %s when the signal was to be sent: want the signal while %s is held", what, pid, pidFile, what)
	}
	if err := syscall.Kill(-command.Process.Pid, sig); err != nil {
		t.Fatal(err)
	}
	want := 128 + int(sig)
	testwait.Receive(t, fmt.Sprintf("%s to end after signal %d (%v) to its group while %s was held", name, int(sig), sig, what), exited)
	if exit, ok := waited.(*exec.ExitError); !ok || exit.ExitCode() != want {
		t.Errorf("%s after signal %d (%v) to its group while %s was held = %v; want exit %d: %s", name, int(sig), sig, what, waited, want, readRecord(t, printed.Name()))
	}
	if out := readRecord(t, printed.Name()); out != "" {
		t.Errorf("%s after signal %d (%v) to its group while %s was held printed %q; want nothing", name, int(sig), sig, what, out)
	}
	testwait.WithinPolling(t, testwait.Remaining(t), testwait.Poll,
		fmt.Sprintf("the stand-in (pid %d) holding %s to end after signal %d (%v) to %s's group: want its process group stopped", pid, what, int(sig), sig, name),
		func() bool { return !ghroutetest.HelperRunning(pid, seconds) })
}
