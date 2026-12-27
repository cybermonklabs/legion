package sim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

// machineOption changes a machine before its first executor starts.
type machineOption func(*machine)

// withoutToolwrap points the executor at a helper path that was never created. The generation
// opens and its reaper starts; the reaper's exec of the helper fails, so nothing is cloned and the
// call ends not_started (ImplA4, e5ddb7657ce8: startToolwrap returns ErrNoFork and Run writes the
// durable not_started; tool_started is written only after startToolwrap returns, so none exists).
func withoutToolwrap(m *machine) {
	m.toolwrap = filepath.Join(m.t.TempDir(), "no-such-helper")
}

// stopped says whether the session's stop has completed and no driver holds its lease.
func (w *simWorld) stopped() bool {
	evs, err := w.db.events(w.ctx, w.sid)
	if err != nil {
		return false
	}
	complete := false
	for _, ev := range evs {
		if ev.Kind == event.KindStopComplete {
			complete = true
		}
	}
	if !complete {
		return false
	}
	_, live, err := w.db.lease(w.ctx, w.sid)
	return err == nil && !live
}

// replayedReport sends the first drained processes_ended again under its own challenge, as an
// executor whose acknowledgement was lost would: once unchanged and once with another cutoff.
type replayedReport struct {
	mu        sync.Mutex
	done      bool
	original  int64 // the accepted row's seq
	drainID   uuid.UUID
	sameSeq   int64
	sameErr   error
	changeErr error
}

// resend acts on the first drained report only, and says whether it did.
func (r *replayedReport) resend(ctx context.Context, log *sessionlog.PG, sid uuid.UUID, reporter sessionlog.ExecutorCredential, ev event.Event, seq int64) bool {
	if ev.Kind != event.KindProcessesEnded {
		return false
	}
	body, err := event.Decode[event.ProcessesEnded](ev.Body)
	if err != nil || body.DrainID == nil {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.done {
		return false
	}
	r.done, r.original, r.drainID = true, seq, *body.DrainID
	r.sameSeq, r.sameErr = log.AppendEvidence(ctx, sid, reporter, ev)
	changed := body
	changed.Cutoff++
	again, err := event.New(event.KindProcessesEnded, ev.Author, changed)
	if err != nil {
		r.changeErr = err
		return true
	}
	_, r.changeErr = log.AppendEvidence(ctx, sid, reporter, again)
	return true
}

// checkStop holds a Stop schedule's log to what its plan asked: the stop completed, every
// aggregate is the executor's, the exact number of aggregates, and for a replay, what the log
// answered to each repeat.
func checkStop(t *testing.T, p plan, evs []event.Event, replay *replayedReport) {
	t.Helper()
	settled, completes := 0, 0
	for _, ev := range evs {
		switch ev.Kind {
		case event.KindEvidenceSettled:
			settled++
			if ev.Author != event.AuthorExecutor {
				t.Errorf("evidence_settled at seq %d is authored %s, want executor", ev.Seq, ev.Author)
			}
		case event.KindStopComplete:
			completes++
		}
	}
	if completes != 1 {
		t.Errorf("the log holds %d stop_complete rows, want 1", completes)
	}
	if p.settlements > 0 && settled != p.settlements {
		t.Errorf("the log holds %d evidence_settled rows, want %d", settled, p.settlements)
	}
	if p.noToolwrap {
		for _, ev := range evs {
			if ev.Kind == event.KindToolStarted {
				t.Errorf("a tool_started at seq %d, though the reaper could not exec the helper", ev.Seq)
			}
		}
		if cut, ok := drainedCutoff(evs); !ok || cut != 0 {
			t.Errorf("the drained processes_ended has cutoff %d (found %v), want 0: the reaper forked nothing", cut, ok)
		}
	}
	if !p.replayReport {
		return
	}
	replay.mu.Lock()
	defer replay.mu.Unlock()
	if !replay.done {
		t.Error("no drained processes_ended was accepted, so the report could not be replayed")
		return
	}
	reports := 0
	for _, ev := range evs {
		if body, err := event.Decode[event.ProcessesEnded](ev.Body); err == nil && ev.Kind == event.KindProcessesEnded &&
			body.DrainID != nil && *body.DrainID == replay.drainID {
			reports++
		}
	}
	if replay.sameErr != nil || reports != 1 {
		t.Errorf("the unchanged report sent again answered (%d, %v) and the log holds %d reports for drain %s; "+
			"want no error and exactly one report", replay.sameSeq, replay.sameErr, reports, replay.drainID)
	}
	if !errors.Is(replay.changeErr, sessionlog.ErrStaleReport) {
		t.Errorf("a changed report under drain %s answered %v, want ErrStaleReport", replay.drainID, replay.changeErr)
	}
}

// drainedCutoff is the cutoff of the first processes_ended that answers a drain challenge.
func drainedCutoff(evs []event.Event) (int64, bool) {
	for _, ev := range evs {
		if ev.Kind != event.KindProcessesEnded {
			continue
		}
		var b event.ProcessesEnded
		if json.Unmarshal(ev.Body, &b) == nil && b.DrainID != nil {
			return b.Cutoff, true
		}
	}
	return 0, false
}

// killReapers SIGKILLs every reaper the session's tickets recorded as handed off, as a machine
// loss would. The pid comes from the log's handoff tuple, never from ps, and the live process's
// start ticks and boot id must match it before the signal, so a recycled pid is never killed.
func killReapers(ctx context.Context, db *database, sid uuid.UUID) error {
	tickets, defects, err := handoffChildren(ctx, db, sid)
	if err != nil {
		return err
	}
	if len(defects) > 0 {
		return errors.New(strings.Join(defects, "; "))
	}
	killed := 0
	for gen, c := range tickets {
		live, err := identify(int(c.PID))
		if err != nil {
			return fmt.Errorf("the reaper of generation %s (%v) is not live to kill: %w", gen, c, err)
		}
		if int64(live.StartTime) != c.StartTicks || live.BootID != c.BootID {
			return fmt.Errorf("pid %d is %+v, not generation %s's reaper %v; refusing to signal it", c.PID, live, gen, c)
		}
		if err := syscall.Kill(int(c.PID), syscall.SIGKILL); err != nil {
			return fmt.Errorf("kill the reaper of generation %s: %w", gen, err)
		}
		killed++
	}
	if killed == 0 {
		return errors.New("the session's tickets record no handed-off reaper, so the loss would leave a live reaper to adopt")
	}
	return nil
}
