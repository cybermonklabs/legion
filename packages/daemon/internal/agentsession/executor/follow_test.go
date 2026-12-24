package executor

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// panickingResult plants failures after a tool has run, in its watcher rather than in the tool or
// in the caller's request goroutine: the first panics appends that carry a result, which may
// follow the call's last output chunks, panic.
type panickingResult struct {
	Log
	session uuid.UUID
	panics  atomic.Int32
}

func (l *panickingResult) AppendResult(ctx context.Context, sid uuid.UUID, evs ...event.Event) ([]int64, error) {
	if sid == l.session && slices.ContainsFunc(evs, func(ev event.Event) bool { return ev.Kind == event.KindToolResult }) &&
		l.panics.Add(-1) >= 0 {
		panic("injected executor watch panic")
	}
	return l.Log.AppendResult(ctx, sid, evs...)
}

// panicOnResults replaces the rig's executor with one whose first panics result appends for the
// rig's session panic.
func (r *rig) panicOnResults(panics int32) {
	r.t.Helper()
	_ = r.e.Close()
	r.logs = make(chan string, 256)
	cfg := r.e.cfg
	log := &panickingResult{Log: r.log, session: r.sid}
	log.panics.Store(panics)
	cfg.Log = log
	e, err := New(cfg)
	if err != nil {
		r.t.Fatal(err)
	}
	r.t.Cleanup(func() { _ = e.Close() })
	inc, err := r.log.RegisterExecutor(testwait.Context(r.t), sessionlog.Executor{
		ID: cfg.ID, URL: "http://127.0.0.1:1", Token: "test",
	})
	if err != nil {
		r.t.Fatal(err)
	}
	e.BindRegistration(inc)
	r.e = e
}

func TestAFollowerPanicDoesNotStopAnotherSessionsTool(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.panicOnResults(1)
	r.run("poison", "printf original")
	r.awaitLog("after panic")
	other := *r
	other.work = t.TempDir()
	other.sid = r.log.session(t, other.work)
	other.run("healthy", "printf healthy")
	if got := text(other.result("healthy")); got != "healthy" {
		t.Fatalf("other session's result: %q", got)
	}
	if got := text(r.result("poison")); got != "original" {
		t.Fatalf("retried watcher output: %q", got)
	}
}

// A follower that panicked three times records the call's result from its exit alone, as an error
// whose output it did not read; a fourth panic, while doing that, loses the executor, whose restart
// has the driver reconcile the call.
func TestAFollowerThatKeepsPanickingEndsTheCallThenLosesTheExecutor(t *testing.T) {
	t.Parallel()
	t.Run("three panics", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.panicOnResults(3)
		r.run("poison", "printf original")
		res := r.result("poison")
		if res.Status != event.StatusError || text(res) != "" || len(res.Result.Content) == 0 ||
			!strings.Contains(res.Result.Content[len(res.Result.Content)-1].Text, errFollowerPanic.Error()) {
			t.Fatalf("result %+v, want an error that says the output reader panicked", res)
		}
		if err := r.e.Err(); err != nil {
			t.Fatalf("three follower panics lost the executor: %v", err)
		}
	})
	t.Run("four panics", func(t *testing.T) {
		t.Parallel()
		r := newRig(t)
		r.panicOnResults(4)
		r.run("poison", "printf original")
		select {
		case <-r.e.Lost():
		case <-time.After(10 * time.Second):
			t.Fatal("the executor is not lost 10 s after its follower's fourth panic")
		}
		if err := r.e.Err(); err == nil || !strings.Contains(err.Error(), "panicked again") {
			t.Fatalf("Err() = %v, want the follower's repeated panic", err)
		}
	})
}

// reopenLogging closes the rig's executor and opens another whose log lines reach r.logs and whose
// followers give up after giveUp (0 for the default).
func (r *rig) reopenLogging(giveUp time.Duration) {
	r.t.Helper()
	_ = r.e.Close()
	r.logs = make(chan string, 256)
	r.followGiveUp = giveUp
	r.e = r.open()
}

// replaceRecord puts data in the place of the call's record at once, as toolwrap writes one, and
// answers the bytes it held.
func (r *rig) replaceRecord(call string, data []byte) []byte {
	r.t.Helper()
	path := recordPath(r.dir, r.sid, call)
	old, err := os.ReadFile(path)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(path+".test", data, 0o600); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Rename(path+".test", path); err != nil {
		r.t.Fatal(err)
	}
	return old
}

// awaitLog waits up to 10 s for a line the executor logs that holds part.
func (r *rig) awaitLog(part string) string {
	r.t.Helper()
	deadline := time.After(10 * time.Second)
	for {
		select {
		case line := <-r.logs:
			if strings.Contains(line, part) {
				return line
			}
		case <-deadline:
			r.t.Fatalf("the executor logged no line holding %q within 10 s", part)
		}
	}
}

// A follower that cannot read its call's record logs the failure and reads it again, so a record
// that reads again yields the call's result, and the executor goes on. Control: a follower that
// stops at its first failed read logs once and leaves the call with no result.
func TestAFollowerReadsAgainARecordItCouldNotRead(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.reopenLogging(0)
	r.run("held", waitForGo)
	good := r.replaceRecord("held", []byte("{not a record"))
	r.awaitLog("again in")
	r.replaceRecord("held", good)
	if err := os.WriteFile(r.file("go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if res := r.result("held"); text(res) != "done\n" || res.Status != event.StatusOK {
		t.Fatalf("result %+v, want the call's own output and exit", res)
	}
	if err := r.e.Err(); err != nil {
		t.Fatalf("a record that read again lost the executor: %v", err)
	}
}

// A record that stays unreadable for FollowGiveUp loses the executor, which names the call and
// the failure, as a missing record does: its restart registers a new incarnation, and the driver
// reconciles the call. Control: a follower that stops at its first failed read leaves the
// executor serving and the call with no result.
func TestARecordThatStaysUnreadableLosesTheExecutor(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.reopenLogging(200 * time.Millisecond)
	r.run("held", waitForGo)
	r.stopRunningToolAtCleanup(r.record("held"))
	r.replaceRecord("held", []byte("{not a record"))
	select {
	case <-r.e.Lost():
	case <-time.After(10 * time.Second):
		t.Fatal("the executor is not lost 10 s after the call's record stopped reading")
	}
	if err := r.e.Err(); !errors.Is(err, ErrRecordDirLost) || !strings.Contains(err.Error(), "held") ||
		!strings.Contains(err.Error(), "invalid character") {
		t.Fatalf("Err() = %v, want ErrRecordDirLost naming the call and the read's failure", err)
	}
}

// Output that stays unreadable for FollowGiveUp is read no more: the follower goes on following the
// record, and the call's result, once it ends, says the output could not be read. The executor
// goes on. Control: a follower that stops at its first failed read leaves the call with no result.
func TestOutputThatStaysUnreadableEndsTheCallSayingSo(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	r.run("held", `echo before; `+waitForGo)
	rec := r.record("held")
	_ = r.e.Close()
	// The tool goes on writing the file it opened, now elsewhere; the follower finds a directory.
	if err := os.Rename(rec.Output, filepath.Join(t.TempDir(), "moved.out")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(rec.Output, 0o700); err != nil {
		t.Fatal(err)
	}
	r.reopenLogging(200 * time.Millisecond)
	r.awaitLog("gave up reading the output")
	if err := os.WriteFile(r.file("go"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	res := r.result("held")
	if res.Status != event.StatusOK || text(res) != "" || res.OutputRef != nil || len(res.Result.Content) != 2 ||
		!strings.Contains(res.Result.Content[1].Text, "could not read the rest of the output") ||
		!strings.Contains(res.Result.Content[1].Text, "none of it is in the log") {
		t.Fatalf("result %+v, want the call's exit with a line that says its output could not be read", res)
	}
	if err := r.e.Err(); err != nil {
		t.Fatalf("unreadable output lost the executor: %v", err)
	}
}
