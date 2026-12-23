package main

import (
	"bufio"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testkernel"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const sigtermStandIn = `#!/bin/sh
trap ': > "$STANDIN_TERMED"; exit 0' TERM
printf '%s' "$$" > "$STANDIN_PID.tmp" && mv "$STANDIN_PID.tmp" "$STANDIN_PID"
while :; do sleep 1; done
`

// `legion launcher` is the first process of an issue pod's container and of the controller's pod,
// and the pod's stop or eviction reaches it as SIGTERM. It catches that signal (main's
// signal.NotifyContext), so its /proc/<pid>/status holds SIGTERM's bit in SigCgt, and the signal
// starts the launcher's own stop: the end of its context, at which it sends each role's generation
// SIGTERM, gives it the stop grace and exits 0 once each has ended (launcher.Run,
// newLauncherCommand). Without that, the Go runtime ends the process at once on the signal, and no
// role is told to stop.
//
// The launcher runs as a process of its own, a copy of this test binary run as `legion`
// (legionCopy), in its single-role form: that form starts the shim as the launcher's own child in
// a process group of the shim's own (internal/launcher's manager.command), and needs no user
// namespace. A daemon this test serves on loopback acknowledges the launcher's hello and starts one
// generation, whose shim is a stand-in (sigtermStandIn). Once the stand-in runs:
//   - the launcher's /proc/<pid>/status holds SIGTERM's bit in SigCgt. A subtest reads it under
//     testkernel.RequireSignalMasks, since gVisor's status records no mask, so the row below still
//     runs there;
//   - a SIGTERM to the launcher's pid ends the launcher by its own exit, status 0, not by the
//     signal, and by then the stand-in has caught the SIGTERM the launcher's stop sent it and is
//     gone.
//
// The Go runtime holds a handler for SIGTERM whether or not main asks for the signal, so with
// main's signal.NotifyContext taken out the first row still holds, and the second fails: the
// signal ends the launcher, and the stand-in gets no SIGTERM and keeps running.
func TestTheLauncherCatchesSIGTERMAndRunsItsOwnStop(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	script, pidFile, termed := filepath.Join(dir, "shim"), filepath.Join(dir, "shim.pid"), filepath.Join(dir, "termed")
	if err := execfile.Write(script, []byte(sigtermStandIn), 0o700); err != nil {
		t.Fatal(err)
	}
	token := filepath.Join(dir, "LAUNCHER_TOKEN")
	if err := os.WriteFile(token, []byte("token-controller\n"), 0o400); err != nil {
		t.Fatal(err)
	}
	private := filepath.Join(dir, "private")
	if err := os.Mkdir(private, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if pid, ok := standInPID(pidFile); ok && standInRuns(pid, script) {
			_ = syscall.Kill(-pid, syscall.SIGKILL)
		}
	})

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	deadline := time.Now().Add(testwait.Remaining(t))
	if err := listener.(*net.TCPListener).SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	logFile, err := os.Create(filepath.Join(dir, "launcher.log"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = logFile.Close() })
	logged := func() string {
		written, _ := os.ReadFile(logFile.Name())
		return string(written)
	}
	cmd := exec.Command(legionCopy(t), "launcher", "--connect", "tcp://"+listener.Addr().String(), "--sandbox", "s", "--pod-uid", "p",
		"--token-file", token, "--role", "controller", "--private-dir", private, "--stop-grace", "10s")
	cmd.Env = append(os.Environ(), testMainEnv+"=1")
	cmd.Stdout, cmd.Stderr = logFile, logFile
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(exited)
		_ = listener.Close()
	}()
	t.Cleanup(func() {
		select {
		case <-exited:
		default:
			_ = cmd.Process.Kill()
			<-exited
		}
	})

	conn, err := listener.Accept()
	if err != nil {
		t.Fatalf("accept the launcher's connection: %v; the launcher wrote: %s", err, logged())
	}
	t.Cleanup(func() { _ = conn.Close() })
	if err := conn.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	reader, writer := bufio.NewReader(conn), shimwire.NewWriter(conn)
	next := func(what string) shimwire.Frame {
		t.Helper()
		line, err := reader.ReadBytes('\n')
		if err != nil {
			t.Fatalf("read %s: %v; the launcher wrote: %s", what, err, logged())
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		return frame
	}
	if frame := next("the launcher's hello"); !isHelloOf(frame, "controller", "token-controller") {
		t.Fatalf("the launcher's first frame = %#v, want the controller's hello with its token", frame)
	}
	if err := writer.WriteFrame(shimwire.LauncherHelloAck{}); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteFrame(shimwire.LauncherStart{
		ID: "start-1", Generation: 1, Argv: []string{script},
		Env: []string{"STANDIN_PID=" + pidFile, "STANDIN_TERMED=" + termed},
	}); err != nil {
		t.Fatal(err)
	}
	for {
		frame := next("the launcher's answer to its start")
		if _, ok := frame.(shimwire.LauncherState); ok {
			continue
		}
		if result, ok := frame.(shimwire.LauncherStartResult); !ok || !result.OK {
			t.Fatalf("the launcher answered its start with %#v, want it started; it wrote: %s", frame, logged())
		}
		break
	}
	testwait.Eventually(t, "the stand-in shim to write its pid, or the launcher to exit", func() bool {
		select {
		case <-exited:
			return true
		default:
		}
		_, err := os.Stat(pidFile)
		return err == nil
	})
	pid, ok := standInPID(pidFile)
	if !ok {
		t.Fatalf("the launcher exited before its stand-in shim wrote its pid: %v; it wrote: %s", cmd.ProcessState, logged())
	}

	t.Run("the launcher's SigCgt holds SIGTERM", func(t *testing.T) {
		testkernel.RequireSignalMasks(t, "SigCgt")
		status, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(cmd.Process.Pid), "status"))
		if err != nil {
			t.Fatalf("read the signal masks of the launcher (pid %d): %v", cmd.Process.Pid, err)
		}
		caught, ok := statusSignalMask(t, status, "SigCgt")
		switch {
		case !ok:
			t.Fatalf("the status of the launcher (pid %d) lacks SigCgt, which this kernel's probe found in a shell's:\n%s", cmd.Process.Pid, status)
		case caught&(uint64(1)<<(syscall.SIGTERM-1)) == 0:
			t.Fatalf("the launcher holds no handler for SIGTERM (SigCgt %#x)", caught)
		}
	})

	if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
		t.Fatalf("send SIGTERM to the launcher: %v", err)
	}
	testwait.Receive(t, "the launcher's exit after its SIGTERM", exited)
	if state := cmd.ProcessState; !state.Exited() || state.ExitCode() != 0 {
		t.Errorf("the launcher ended with %v after its SIGTERM, want its own exit, status 0, at the end of its stop; it wrote: %s", state, logged())
	}
	if _, err := os.Stat(termed); err != nil {
		t.Errorf("the stand-in shim had caught no SIGTERM by the launcher's exit (%v): the launcher did not ask its role to stop", err)
	}
	if standInRuns(pid, script) {
		t.Errorf("the stand-in shim (pid %d) still runs after the launcher exited: the launcher did not wait for its role to end", pid)
	}
}

func isHelloOf(frame shimwire.Frame, role, token string) bool {
	hello, ok := frame.(shimwire.LauncherHello)
	return ok && hello.Role == role && hello.Token == token
}

func standInPID(path string) (int, bool) {
	written, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(written)))
	return pid, err == nil && pid > 0
}

func standInRuns(pid int, script string) bool {
	cmdline, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "cmdline"))
	return err == nil && holdsArgument(cmdline, script)
}
