//go:build linux

package executor

import (
	"bufio"
	"errors"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestQuarantineReconciliationEndsARetainedNamespace(t *testing.T) {
	ctx := testwait.Context(t)
	// Use the real kernel namespace without remounting proc. The executor below
	// does not launch a new call; it adopts a record left by the old executor.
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
	start, err := event.New(event.KindToolStarted, event.AuthorExecutor, event.ToolStarted{
		CallID: call, ExecutorID: r.e.cfg.ID, ExecutorIncarnation: r.e.incarnation, WorkspaceDir: r.work,
		PID: init.Process.Pid, PGID: init.Process.Pid, Namespace: true,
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
	for epoch := int64(1); epoch <= 3; epoch++ {
		r.log.lease(t, r.sid, epoch)
		if err := r.log.RecordSessionFault(ctx, r.sid, epoch, h.HeadSeq, "test set-aside"); err != nil {
			t.Fatal(err)
		}
	}
	h, err = r.log.Head(ctx, r.sid)
	if err != nil || h.QuarantineReason == "" {
		t.Fatalf("session was not set aside: %+v, %v", h, err)
	}
	stops, err := r.log.ExecutorStops(ctx, r.e.cfg.ID, uuid.MustParse(r.e.incarnation))
	if err != nil || len(stops) != 1 || stops[0] != (sessionlog.ExecutorStop{Session: r.sid, Call: call, Epoch: h.Epoch}) {
		t.Fatalf("quarantine did not persist the stop of a completed call: %+v, %v", stops, err)
	}
	// Do not deliver the driver's immediate stop message. A driver may have
	// crashed just after committing the set-aside; reconciliation must suffice.
	if _, err := r.e.Reconcile(ctx, Reconcile{Session: r.sid, Epoch: h.Epoch}); err != nil {
		t.Fatal(err)
	}
	if ready, err := unix.Poll(poll, 2000); err != nil || ready != 1 {
		t.Fatalf("detached child remained after reconciliation: ready=%d, error=%v", ready, err)
	}
}
