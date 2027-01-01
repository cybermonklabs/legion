//go:build linux

package executor

import (
	"encoding/json"
	"errors"
	"os"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/executor/command"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A Run under an epoch that is not the session's live lease is refused before anything forks,
// and it ends nothing. The call is not that Run's to end: the live holder may still run it, and
// a result written here would close the call under that holder. The reservation checks the
// lease before it checks whether the call started, so a result written on this refusal could
// even close a call that is running. The model's refused Run writes no row either, and the
// Quint replay compares the log row for row.
//
// The Run still answers ErrNotStarted, since nothing forked, and ErrFenced, which a driver reads
// as its lease lost: it then writes nothing of its own for the call either. The lease here moves
// to a successor, a real epoch the log issued, so the refused Run teaches this executor no epoch
// the log never had, and the successor then runs the call.
func TestARunUnderALeaseThatIsNotLiveEndsNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "refused"

	r.log.lease(t, r.sid, r.epoch+1)
	run := r.command(call, shellArgs{Command: `echo ran >> ran`})
	err := r.e.Run(ctx, run)
	if err == nil {
		t.Fatal("a Run under a lease the successor took started a tool")
	}
	if !errors.Is(err, command.ErrNotStarted) || !errors.Is(err, sessionlog.ErrFenced) {
		t.Fatalf("the refusal answered %v; want ErrNotStarted, since nothing forked, and ErrFenced", err)
	}
	refusedEndedNothing(t, r, call)

	liveHolderRuns(t, r, run)
}

// A lease that moves after the call was admitted, while its tool is held at the gate, ends the
// same way. The fenced tool_started is refused and the tool never runs, but the call is the live
// holder's now, so the refused Run writes nothing. It keeps the proof that its gate stayed shut.
//
// The call's fork right was consumed and its helper was cloned, so the log holds the right as
// taken, and no second attempt of the call may pass it. The live holder's Run names the same
// attempt, finds the kept proof, and ends the call once, under its own live lease, as not
// started. A repeat writes no second result. The control is the log's count: a retry that
// started a second attempt or wrote again would leave two results or a run tool.
func TestALeaseThatMovesAtTheFencedStartEndsNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "handed-off"

	run := r.command(call, shellArgs{Command: `echo ran >> ran`})
	moved := false
	r.log.mu.Lock()
	r.log.beforeStarted = func(sid uuid.UUID) {
		if sid == r.sid && !moved {
			moved = true
			r.log.lease(t, r.sid, r.epoch+1)
		}
	}
	r.log.mu.Unlock()
	err := r.e.Run(ctx, run)
	r.log.mu.Lock()
	r.log.beforeStarted = nil
	r.log.mu.Unlock()
	if !moved {
		t.Fatalf("the Run answered %v before it wrote tool_started; the lease never moved at the start", err)
	}
	if err == nil {
		t.Fatal("a Run whose lease moved before its tool_started released the tool")
	}
	if !errors.Is(err, command.ErrNotStarted) || !errors.Is(err, sessionlog.ErrFenced) {
		t.Fatalf("the refusal answered %v; want ErrNotStarted, since the tool stayed at its gate, and ErrFenced", err)
	}
	if started, ok := r.log.started(t, r.sid, call); ok {
		t.Fatalf("the log holds the refused start %+v", started)
	}
	refusedEndedNothing(t, r, call)

	live := run
	live.Epoch = r.epoch + 1
	for i := range 2 {
		err = r.e.Run(ctx, live)
		if i == 0 && (!errors.Is(err, command.ErrNotStarted) || errors.Is(err, sessionlog.ErrFenced)) {
			t.Fatalf("the live holder's Run of the held call answered %v; want ErrNotStarted under its own lease", err)
		}
	}
	if fileExists(r.file("ran")) {
		t.Fatal("the tool of the held call ran")
	}
	res, n, _ := r.log.result(t, r.sid, call)
	if n != 1 || res.Status != event.StatusNotStarted {
		t.Fatalf("the log holds %d results for the call (%+v); want the live holder's one not_started", n, res)
	}
	if started, ok := r.log.started(t, r.sid, call); ok {
		t.Fatalf("the log holds a start %+v for a call whose tool never ran", started)
	}
}

// A Run under a lease that moved, whose workspace directory is gone, is refused before anything
// is reserved or cloned. This executor has not seen the new lease, so its own epoch check admits
// the Run; the not_started goes through the log's fenced door, which refuses it under the lease
// that moved. The Run writes nothing, and the live holder runs the call once its directory is
// back. Without the fence, the refusal would close the live holder's planned call.
func TestAMissingWorkspaceUnderAMovedLeaseEndsNothing(t *testing.T) {
	t.Parallel()
	r := newRig(t)
	ctx := testwait.Context(t)
	const call = "no-directory"
	run := r.command(call, shellArgs{Command: `echo ran >> ran`})
	r.log.lease(t, r.sid, r.epoch+1)
	away := r.work + ".away"
	if err := os.Rename(r.work, away); err != nil {
		t.Fatal(err)
	}
	runErr := r.e.Run(ctx, run)
	if err := os.Rename(away, r.work); err != nil {
		t.Fatal(err)
	}
	if !errors.Is(runErr, command.ErrNotStarted) || !errors.Is(runErr, sessionlog.ErrFenced) {
		t.Fatalf("the refusal answered %v; want ErrNotStarted, since nothing forked, and ErrFenced", runErr)
	}
	refusedEndedNothing(t, r, call)
	liveHolderRuns(t, r, run)
}

// refusedEndedNothing checks that a call refused under a lease that is not live left no trace of
// its own: no tool ran, the log holds no result for it, and no record is left behind.
func refusedEndedNothing(t *testing.T, r *rig, call string) {
	t.Helper()
	if fileExists(r.file("ran")) {
		t.Fatal("the tool of a refused start ran")
	}
	if res, n, _ := r.log.result(t, r.sid, call); n != 0 {
		t.Fatalf("the log holds %d results for the refused call (%+v); a lease refusal ends nothing", n, res)
	}
	if rec := r.record(call); rec != nil {
		t.Fatalf("the refused call left the record %+v", rec)
	}
}

// liveHolderRuns runs the refused call again under the live lease, which the refusal left to
// the successor. The refused Run taught this executor no epoch beyond the live one, so the
// executor admits the successor, and the call runs once and ends with one result.
func liveHolderRuns(t *testing.T, r *rig, refused command.Run) {
	t.Helper()
	live := refused
	live.Epoch = r.epoch + 1
	live.Args = json.RawMessage(`{"command":"echo ran >> ran; echo done"}`)
	if err := r.e.Run(testwait.Context(t), live); err != nil {
		t.Fatalf("the live holder's Run of the refused call answered %v", err)
	}
	if res := r.result(live.Call); res.Status != event.StatusOK || text(res) != "done\n" {
		t.Fatalf("the live holder's call ended %+v; want its own output and exit", res)
	}
	if _, n, _ := r.log.result(t, r.sid, live.Call); n != 1 {
		t.Fatalf("the log holds %d results for the call; want the live holder's one", n)
	}
	if got, err := os.ReadFile(r.file("ran")); err != nil || string(got) != "ran\n" {
		t.Fatalf("the tool ran %q (%v); want once, for the live holder", got, err)
	}
}
