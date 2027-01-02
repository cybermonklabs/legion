//go:build linux

package executor

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestQuarantineReconciliationEndsARetainedNamespace(t *testing.T) {
	ctx := testwait.Context(t)
	init := exec.CommandContext(ctx, "/bin/sh", "-ec", `
		trap 'exit 0' TERM
		setsid /bin/sh -ec 'IFS=" " read -r pid rest </proc/self/stat; echo "$pid"; exec /bin/sleep 30' &
		wait`)
	init.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWPID,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}},
	}
	out, err := init.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := init.Start(); err != nil {
		if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOSYS) {
			t.Skipf("cannot create a private PID namespace: %v", err)
		}
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = init.Process.Kill(); _ = init.Wait() })
	line, err := bufio.NewReader(out).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	child, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(err)
	}
	fd, err := unix.PidfdOpen(child, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	poll := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	if ready, err := unix.Poll(poll, 0); err != nil || ready != 0 {
		t.Fatalf("the detached child was not alive before quarantine: %d, %v", ready, err)
	}
	r := newRig(t)
	const call = "retained"
	r.log.plan(t, r.sid, call)
	gen := r.generation()
	start, err := event.New(event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{
		CallID: call, ExecutorID: r.e.cfg.ID, ExecutorIncarnation: r.e.incarnation, WorkspaceDir: r.work,
		PID: init.Process.Pid, PGID: init.Process.Pid, Namespace: true,
		Generation: gen.number, CgroupID: gen.cgroupID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.log.Write(ctx, r.sid, r.epoch, start); err != nil {
		t.Fatal(err)
	}
	result, err := event.New(event.KindToolResult, event.AuthorExecutor, event.ToolResult{CallID: call, Status: event.StatusOK, Result: event.TextResult("retained one process", false)})
	if err != nil {
		t.Fatal(err)
	}
	result.Epoch = r.epoch
	if _, err := r.log.AppendResult(ctx, r.sid, result); err != nil {
		t.Fatal(err)
	}
	birth, ok := toolwrap.StartTime(init.Process.Pid)
	if !ok {
		t.Fatal("namespace init exited before writing its recovery record")
	}
	file := recordPath(r.dir, r.sid, call)
	if err := os.MkdirAll(sessionDir(r.dir, r.sid), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := toolwrap.WriteRecord(file, &toolwrap.Record{Session: r.sid, Call: call, Epoch: r.epoch,
		State: toolwrap.StateExited, Namespace: true, Published: true, Supervisor: init.Process.Pid, SupervisorStart: birth}); err != nil {
		t.Fatal(err)
	}
	h, err := r.log.Head(ctx, r.sid)
	if err != nil {
		t.Fatal(err)
	}
	r.log.mu.Lock()
	r.log.expiryHold = r.sid
	r.log.mu.Unlock()
	if _, err := r.e.Reconcile(ctx, command.Reconcile{Session: r.sid, Epoch: h.Epoch}); err != nil {
		t.Fatal(err)
	}
	if ready, err := unix.Poll(poll, 0); err != nil || ready != 0 {
		t.Fatalf("expiry killed retained child: %d, %v", ready, err)
	}
	r.log.mu.Lock()
	r.log.expiryHold = uuid.Nil
	r.log.mu.Unlock()
	for epoch := int64(1); epoch <= 3; epoch++ {
		r.log.lease(t, r.sid, epoch)
		if err := r.log.RecordSessionFault(ctx, r.sid, epoch, h.HeadSeq, h.HeadSeq, false, "test set-aside"); err != nil {
			t.Fatal(err)
		}
	}
	h, err = r.log.Head(ctx, r.sid)
	if err != nil || h.QuarantineReason == "" {
		t.Fatalf("session was not set aside: %+v, %v", h, err)
	}
	stops, err := r.log.ExecutorStops(ctx, r.e.cfg.ID, uuid.MustParse(r.e.incarnation))
	// The stop carries Namespace now that the log records it, and this call is a namespaced one,
	// so the expectation names it rather than comparing against a zero value the log never writes.
	want := sessionlog.ExecutorStop{Session: r.sid, Call: call, Epoch: h.Epoch, Namespace: true}
	if err != nil || len(stops) != 1 || stops[0] != want {
		t.Fatalf("quarantine did not persist the stop of a completed call: %+v, %v", stops, err)
	}
	if _, err := r.e.Reconcile(ctx, command.Reconcile{Session: r.sid, Epoch: h.Epoch}); err != nil {
		t.Fatal(err)
	}
	if ready, err := unix.Poll(poll, 2000); err != nil || ready != 1 {
		t.Fatalf("detached child remained after reconciliation: ready=%d, error=%v", ready, err)
	}
}

const namespaceServerFixture = "LEGION_TEST_RETAINED_NAMESPACE_SERVER"

func TestRetainedNamespaceServerFixture(t *testing.T) {
	if os.Getenv(namespaceServerFixture) != "1" {
		return
	}
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	stat, err := os.ReadFile("/proc/self/stat")
	if err != nil {
		t.Fatal(err)
	}
	outerPID, _, _ := strings.Cut(string(stat), " ")
	fmt.Println(outerPID, listener.Addr())
	for {
		conn, err := listener.Accept()
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(conn, "alive\n")
		_ = conn.Close()
	}
}

func TestRetainedServerSurvivesTurnCancelUntilSessionClose(t *testing.T) {
	testRetainedNamespaceLifecycle(t, false)
}

func TestExecutorRestartTransfersRunningAndRetainedCalls(t *testing.T) {
	testRetainedNamespaceLifecycle(t, true)
}

func testRetainedNamespaceLifecycle(t *testing.T, restart bool) {
	t.Helper()
	ctx := testwait.Context(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// A session close is now the log's own sequence — a stop requested, the executor's evidence
	// appended, the driver's completion — and the executor can only give that evidence from a
	// delegated subtree. So this case needs one, as the hosted Stop leg provides.
	r := newRigWithCgroup(t, delegatedCgroupRoot(t))
	write := func(kind event.Kind, author event.Author, body any) {
		t.Helper()
		ev, err := event.New(kind, author, body)
		if err == nil {
			ev.Epoch = r.epoch
			_, err = r.log.Write(ctx, r.sid, r.epoch, ev)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	write(event.KindTurnStarted, event.AuthorDriver, event.TurnStarted{Turn: 1})
	start := func(call string, finished bool) (string, []unix.PollFd) {
		t.Helper()
		r.log.plan(t, r.sid, call)
		init := exec.CommandContext(ctx, "/bin/sh", "-ec", `trap 'exit 0' TERM; setsid "$1" -test.run=^TestRetainedNamespaceServerFixture$ & wait`, "fixture", self)
		// The fixture is this test binary again, so its TestMain resolves the same helper
		// binaries. Without the reaper's path it would try to build one, with no `go` on this
		// PATH, and die before printing — which arrives here only as an EOF on its stdout.
		init.Env = []string{
			"PATH=/bin:/usr/bin", namespaceServerFixture + "=1",
			toolwrapBinEnv + "=" + toolwrapBin, reaperBinEnv + "=" + reaperBin,
		}
		init.SysProcAttr = &syscall.SysProcAttr{
			Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWPID,
			UidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}},
			GidMappings: []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}},
		}
		out, err := init.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := init.Start(); err != nil {
			if errors.Is(err, syscall.EPERM) || errors.Is(err, syscall.ENOSYS) {
				t.Skipf("cannot create a private PID namespace: %v", err)
			}
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = init.Process.Kill(); _ = init.Wait() })
		var pid int
		var addr string
		if _, err := fmt.Fscan(bufio.NewReader(out), &pid, &addr); err != nil {
			t.Fatal(err)
		}
		fd, err := unix.PidfdOpen(pid, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = unix.Close(fd) })
		gen := r.generation()
		write(event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{
			CallID: call, ExecutorID: r.e.cfg.ID, ExecutorIncarnation: r.e.incarnation, WorkspaceDir: r.work,
			PID: init.Process.Pid, PGID: init.Process.Pid, Namespace: true,
			Generation: gen.number, CgroupID: gen.cgroupID,
		})
		rec := toolwrap.Record{Session: r.sid, Call: call, Epoch: r.epoch, Namespace: true,
			State: toolwrap.StateRunning, Supervisor: init.Process.Pid, Output: outputPath(r.dir, r.sid, call)}
		rec.SupervisorStart, _ = toolwrap.StartTime(rec.Supervisor)
		if finished {
			result, err := event.New(event.KindToolResult, event.AuthorExecutor, event.ToolResult{
				CallID: call, Status: event.StatusOK, Result: event.TextResult("retained server", false),
			})
			if err != nil {
				t.Fatal(err)
			}
			result.Epoch = r.epoch
			if _, err := r.log.AppendResult(ctx, r.sid, result); err != nil {
				t.Fatal(err)
			}
			rec.State, rec.Published = toolwrap.StateExited, true
		}
		if err := os.MkdirAll(sessionDir(r.dir, r.sid), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := toolwrap.WriteRecord(recordPath(r.dir, r.sid, call), &rec); err != nil {
			t.Fatal(err)
		}
		return addr, []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
	}
	replies := func(addr string) error {
		conn, err := net.DialTimeout("tcp4", addr, time.Second)
		if err != nil {
			return err
		}
		defer conn.Close()
		_ = conn.SetReadDeadline(time.Now().Add(time.Second))
		b, err := io.ReadAll(conn)
		if err == nil && string(b) != "alive\n" {
			return fmt.Errorf("unexpected reply %q", b)
		}
		return err
	}
	drainStops := func() {
		t.Helper()
		inc := uuid.MustParse(r.e.incarnation)
		stops, err := r.log.ExecutorStops(ctx, r.e.cfg.ID, inc)
		if err != nil || len(stops) == 0 {
			t.Fatalf("no durable stop to deliver: %v, %v", stops, err)
		}
		for _, stop := range stops {
			if err := r.e.Kill(ctx, command.Kill{Session: stop.Session, Call: stop.Call, Epoch: stop.Epoch}); err != nil {
				t.Fatal(err)
			}
			credential := sessionlog.ExecutorCredential{ExecutorID: r.e.cfg.ID, Incarnation: inc, Token: "test"}
			if err := r.log.FinishExecutorStop(ctx, credential, stop); err != nil {
				t.Fatal(err)
			}
		}
	}
	retainedAddr, retained := start("server", true)
	runningAddr, running := start("running", false)
	if err := errors.Join(replies(retainedAddr), replies(runningAddr)); err != nil {
		t.Fatalf("both namespaces must answer before the cancel: %v", err)
	}
	if restart {
		if err := r.e.Close(); err != nil {
			t.Fatal(err)
		}
		if err := errors.Join(replies(retainedAddr), replies(runningAddr)); err != nil {
			t.Fatalf("executor shutdown stopped a tool boundary: %v", err)
		}
		r.e = r.open()
		got, err := r.e.Reconcile(ctx, command.Reconcile{Session: r.sid, Epoch: r.epoch, Calls: []string{"running", "server"}})
		if err != nil || !slices.Equal(got.Live, []string{"running"}) || !slices.Equal(got.Exited, []string{"server"}) {
			t.Fatalf("restart did not recover both records: %+v, %v", got, err)
		}
		if err := errors.Join(replies(retainedAddr), replies(runningAddr)); err != nil {
			t.Fatalf("an open session lost a namespace on restart: %v", err)
		}
		if err := r.e.Close(); err != nil {
			t.Fatal(err)
		}
		write(event.KindCancelApplied, event.AuthorDriver, event.CancelApplied{
			Turn: 1, Killed: []string{"running"}, Code: event.CodeCancelled,
		})
		write(event.KindToolResult, event.AuthorDriver, event.ToolResult{
			CallID: "running", Status: event.StatusMayHaveRun, Result: event.TextResult("executor unavailable", true),
		})
		write(event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{Turn: 1, Code: event.CodeCancelled})
		// The driver requests the stop while no executor holds the session. A request needs no
		// evidence, so this is what a close looks like from the driver's side when the machine
		// is down; what it cannot do is complete the stop, because the incarnation below still
		// owes its evidence and the log refuses a completion until it is in.
		request := r.requestStop(t)
		if err := errors.Join(replies(retainedAddr), replies(runningAddr)); err != nil {
			t.Fatalf("the witness lost a namespace before the closed session was recovered: %v", err)
		}
		r.e = r.open()
		// The restarted executor is what ends them, and it adopts the incarnation that owes the
		// evidence rather than declaring it lost.
		outcomes, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: request})
		if err != nil {
			t.Fatalf("the restarted executor could not end the closed session: %v", err)
		}
		if len(outcomes) == 0 {
			t.Fatal("the restarted executor answered no outcome for a session that owed evidence")
		}
		for _, poll := range [][]unix.PollFd{retained, running} {
			if ready, err := unix.Poll(poll, 2000); err != nil || ready != 1 {
				t.Fatalf("restart left a closed session's namespace alive: %d, %v", ready, err)
			}
		}
		if err := r.completeStop(t, request); err != nil {
			t.Fatalf("the stop did not complete on the restarted executor's evidence: %v", err)
		}
		return
	}
	oldEpoch := r.epoch
	r.epoch++
	r.log.lease(t, r.sid, r.epoch)
	if err := r.e.Kill(ctx, command.Kill{Session: r.sid, Epoch: oldEpoch, All: true}); !errors.Is(err, command.ErrStale) {
		t.Fatalf("the old driver obtained a session-wide stop after losing its lease: %v", err)
	}
	if err := errors.Join(replies(retainedAddr), replies(runningAddr)); err != nil {
		t.Fatalf("a rejected stale stop changed a namespace: %v", err)
	}
	write(event.KindCancelApplied, event.AuthorDriver, event.CancelApplied{
		Turn: 1, Killed: []string{"running"}, Code: event.CodeCancelled,
	})
	drainStops()
	if ready, err := unix.Poll(running, 2000); err != nil || ready != 1 {
		t.Fatalf("the running call left a descendant after cancellation: %d, %v", ready, err)
	}
	if err := replies(retainedAddr); err != nil {
		t.Fatalf("the normally finished call's server stopped on turn cancellation: %v", err)
	}
	r.result("running")
	write(event.KindTurnEnded, event.AuthorDriver, event.TurnEnded{Turn: 1, Code: event.CodeCancelled})
	// The close itself: the owner requests the stop, this executor ends the session's processes
	// and appends the evidence, and only then may the driver complete it. Writing the completion
	// directly, as this case used to, says a session closed without anything having ended.
	request := r.requestStop(t)
	if _, err := r.e.EndProcesses(ctx, command.EndProcesses{Session: r.sid, RequestSeq: request}); err != nil {
		t.Fatalf("the executor could not end the closed session: %v", err)
	}
	drainStops()
	if ready, err := unix.Poll(retained, 2000); err != nil || ready != 1 {
		t.Fatalf("session close left the retained server running: %d, %v", ready, err)
	}
	if err := replies(retainedAddr); err == nil {
		t.Fatal("the retained server still answered after session close")
	}
	if err := r.completeStop(t, request); err != nil {
		t.Fatalf("the stop did not complete on the executor's evidence: %v", err)
	}
}
