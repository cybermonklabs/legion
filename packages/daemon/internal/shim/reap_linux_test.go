package shim_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/shim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type reapHelperPlan struct {
	Address       string
	Env           []string
	Reap          bool
	TaskScope     bool
	FreezeWriters bool
}

func TestReapingShimHelper(t *testing.T) {
	encoded := os.Getenv(reapHelperEnv)
	if encoded == "" {
		return
	}
	var plan reapHelperPlan
	if err := json.Unmarshal([]byte(encoded), &plan); err != nil {
		fmt.Printf("reap-helper error=%v\n", err)
		os.Exit(0)
	}
	code, err := shim.Run(context.Background(), shim.Config{
		Network: "unix", Address: plan.Address, BootToken: bootToken, Argv: []string{fakeOMPCopy(t)},
		Env: plan.Env, Grace: grace, ReapOrphans: plan.Reap, TaskScope: plan.TaskScope,
		FreezeWriters: plan.FreezeWriters, Log: os.Stdout,
	})
	fmt.Printf("reap-helper code=%d error=%v\n", code, err)
	os.Exit(0)
}

func TestAReapingShimTakesInItsAgentsOrphansAndKeepsTheAgentsStatus(t *testing.T) {
	t.Parallel()
	for _, ending := range []struct {
		name, frame string
		want        int
	}{
		{"an exit", `{"type":"fake_exit","message":"3"}`, 3},
		{"a signal's death", `{"type":"fake_die"}`, 128 + int(syscall.SIGKILL)},
	} {
		for _, reap := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, reaping orphans %t", ending.name, reap), func(t *testing.T) {
				t.Parallel()
				path := socketPath(t)
				daemon := listen(t, path)
				child := newOMP(t)
				helper := startReapHelper(t, reapHelperPlan{Address: path, Env: child.env, Reap: reap})
				p := daemon.accept(t)
				p.open(t)

				p.sendLine(t, `{"type":"fake_orphan","message":"60"}`)
				orphan := readyPID(t, p.expectRaw(t, "fake_orphan"))
				parent, err := parentOf(orphan)
				if err != nil {
					t.Fatalf("read the orphan %d: %v", orphan, err)
				}
				switch {
				case reap && parent != helper.cmd.Process.Pid:
					t.Errorf("the orphan's parent is %d, want the shim %d", parent, helper.cmd.Process.Pid)
				case !reap && parent == helper.cmd.Process.Pid:
					t.Errorf("without ReapOrphans the orphan's parent is still the shim %d, so the case above shows nothing of the flag's", parent)
				}
				if err := syscall.Kill(orphan, syscall.SIGKILL); err != nil {
					t.Fatalf("end the orphan %d: %v", orphan, err)
				}
				if reap {
					awaitOrphanReaped(t, orphan)
				}

				p.sendLine(t, ending.frame)
				if code := helper.wait(t); code != ending.want {
					t.Errorf("the shim reported %d, want the agent's own %d", code, ending.want)
				}
			})
		}
	}
}

func TestTaskScopeEndSurvivesDaemonRestartWithDetachedWriter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		taskScope     bool
		freezeWriters bool
	}{
		{name: "task_scope", taskScope: true},
		{name: "plain_tmux", freezeWriters: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			taskScopeEndSurvivesDaemonRestart(t, tc.taskScope, tc.freezeWriters)
		})
	}
}

func taskScopeEndSurvivesDaemonRestart(t *testing.T, taskScope, freezeWriters bool) {
	t.Helper()
	path := socketPath(t)
	first := listen(t, path)
	child := newOMP(t)
	shimProcess := startReapHelper(t, reapHelperPlan{Address: path, Env: child.env, TaskScope: taskScope, FreezeWriters: freezeWriters})
	begin := first.accept(t)
	const capableHello = `{"type":"hello_ack","recordTaskScopeEnd":true,"recordWriterScopeEnd":true}`
	begin.expectHello(t)
	begin.sendLine(t, capableHello)
	workerPID := readyPID(t, begin.expectRaw(t, "fake_ready"))

	unrelated := exec.Command("/bin/sleep", "600")
	if err := unrelated.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = unrelated.Process.Kill()
		_ = unrelated.Wait()
	})

	marker := filepath.Join(t.TempDir(), "detached-writer")
	begin.sendLine(t, fmt.Sprintf(`{"type":"fake_detached_writer","message":%q}`, marker))
	writerPID := readyPID(t, begin.expectRaw(t, "fake_detached_writer"))
	writer, err := os.FindProcess(writerPID)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = writer.Kill()
		_ = writer.Release()
	})
	testwait.Until(t, "the detached writer's first write", func() (string, bool) {
		raw, err := os.ReadFile(marker)
		return fmt.Sprintf("%q, %v", raw, err), bytes.HasPrefix(raw, []byte("writing\n"))
	})
	if parent, err := parentOf(writerPID); err != nil || parent != workerPID {
		t.Fatalf("detached writer %d parent = %d, %v, want worker %d", writerPID, parent, err, workerPID)
	}
	if err := first.ln.Close(); err != nil {
		t.Fatal(err)
	}
	if err := begin.conn.Close(); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(workerPID, syscall.SIGKILL); err != nil {
		t.Fatalf("end the worker while its daemon is down: %v", err)
	}
	var atWitness []byte
	checkWrites := func() {
		t.Helper()
		writes, err := os.ReadFile(marker)
		if err != nil || !bytes.HasPrefix(writes, []byte("writing\n")) {
			t.Fatalf("read the detached writer at its scope witness: %q (%v)", writes, err)
		}
		if atWitness == nil {
			atWitness = writes
		} else if !bytes.Equal(atWitness, writes) {
			t.Fatalf("the detached writer wrote between scope witnesses: before %q, after %q", atWitness, writes)
		}
	}
	assertRunningHelper(t, unrelated.Process.Pid)

	for range 2 {
		restarted := listen(t, path)
		next := restarted.accept(t)
		next.expectHello(t)
		next.sendLine(t, capableHello)
		for {
			frame := next.next(t)
			if frame.FrameType() == shimwire.TaskScopeEndedFrame {
				break
			}
		}
		checkWrites()
		if err := restarted.ln.Close(); err != nil {
			t.Fatal(err)
		}
		if err := next.conn.Close(); err != nil {
			t.Fatal(err)
		}
	}
	last := listen(t, path).accept(t)
	last.expectHello(t)
	last.sendLine(t, capableHello)
	last.expectRaw(t, shimwire.TaskScopeEndedFrame)
	checkWrites()
	awaitOrphanReaped(t, writerPID)
	last.sendLine(t, `{"type":"task_process_scope_recorded"}`)
	if code := shimProcess.wait(t); code != 128+int(syscall.SIGKILL) {
		t.Fatalf("shim exited with %d after release, want the wrapped worker's signal status", code)
	}
	if after, err := os.ReadFile(marker); err != nil || !bytes.Equal(atWitness, after) {
		t.Fatalf("the detached writer wrote after its first scope witness: before %q, after %q (%v)", atWitness, after, err)
	}
	assertRunningHelper(t, unrelated.Process.Pid)
}

func assertRunningHelper(t *testing.T, pid int) {
	t.Helper()
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		t.Fatalf("read the unrelated helper: %v", err)
	}
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(fields) == 0 || fields[0] == "Z" || fields[0] == "X" {
		t.Fatalf("the unrelated helper %d is no longer running: %q", pid, stat)
	}
}

func TestTaskScopeWithLegacyHelloExitsWithoutReceipt(t *testing.T) {
	t.Parallel()
	path := socketPath(t)
	daemon := listen(t, path)
	child := newOMP(t)
	helper := startReapHelper(t, reapHelperPlan{Address: path, Env: child.env, TaskScope: true})
	peer := daemon.accept(t)
	peer.open(t)
	peer.sendLine(t, `{"type":"fake_exit","message":"0"}`)
	for {
		if frame := peer.next(t); frame.FrameType() == shimwire.TaskScopeEndedFrame {
			break
		}
	}
	if code := helper.wait(t); code != 0 {
		t.Fatalf("shim exited with %d under an older daemon, want 0", code)
	}
}

type reapHelper struct {
	cmd    *exec.Cmd
	out    *syncBuffer
	done   chan struct{}
	waited error
}

func startReapHelper(t *testing.T, plan reapHelperPlan) *reapHelper {
	t.Helper()
	self := fakeOMPCopy(t)
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	h := &reapHelper{cmd: exec.Command(self, "-test.run=^TestReapingShimHelper$"), out: newSyncBuffer(), done: make(chan struct{})}
	h.cmd.Env = append(os.Environ(), reapHelperEnv+"="+string(encoded))
	h.cmd.Stdout, h.cmd.Stderr = h.out, h.out
	if err := h.cmd.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		h.waited = h.cmd.Wait()
		close(h.done)
	}()
	t.Cleanup(func() {
		select {
		case <-h.done:
		default:
			_ = h.cmd.Process.Kill()
			testwait.Receive(t, "the killed reap helper to end", h.done)
		}
	})
	return h
}

func (h *reapHelper) wait(t *testing.T) int {
	t.Helper()
	testwait.Receive(t, "the helper's shim to end", h.done)
	if h.waited != nil {
		t.Fatalf("the helper: %v\n%s", h.waited, h.out)
	}
	_, rest, ok := strings.Cut(h.out.String(), "reap-helper code=")
	if !ok {
		t.Fatalf("the helper reported no status\n%s", h.out)
	}
	spelled, failure, _ := strings.Cut(rest, " error=")
	if !strings.HasPrefix(failure, "<nil>") {
		t.Fatalf("shim.Run failed: %s\n%s", failure, h.out)
	}
	code, err := strconv.Atoi(spelled)
	if err != nil {
		t.Fatalf("the helper reported %q, not a status\n%s", spelled, h.out)
	}
	return code
}

func parentOf(pid int) (int, error) {
	stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, err
	}
	fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:]))
	if len(fields) < 2 {
		return 0, fmt.Errorf("an unreadable stat %q", stat)
	}
	return strconv.Atoi(fields[1])
}

func awaitOrphanReaped(t *testing.T, pid int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the orphan %d to be reaped by the shim", pid), func() (string, bool) {
		stat, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
		switch {
		case errors.Is(err, os.ErrNotExist):
			return "reaped", true
		case err != nil:
			return err.Error(), false
		}
		if fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:])); len(fields) > 0 && fields[0] == "Z" {
			return "a zombie: exited, and not reaped", false
		}
		return "running", false
	})
}
