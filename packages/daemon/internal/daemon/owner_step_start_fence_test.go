package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A start that carries an owner step's text names that step's exact run
// (record.SuperviseRequest.OwnerStep, the boot's start for an architect on an older plugin), and
// the outbox fences it on that run as it fences an owner-step notice (ownerStepRuns). Acceptance
// run 1 of LEGION-208 has ended and run 2 of the same generation is open: a start naming run 1 is
// finished without acting, although a run of the architect still stands at accepting, which is all
// the phase fence asks; the reader answers run 2 as running and run 1 as not.
func TestAnOwnerStepStartOfAnEndedAcceptanceIsFinishedUnsent(t *testing.T) {
	t.Parallel()
	c := newEndCase(t, endAtOwn, "", 2)
	runner := ownerRunner(c.pool, c.records, nil, c.sup, c.clock.Now)
	for starts, want := range map[int64]bool{1: false, 2: true} {
		runs, err := runner.ownerStepRuns(context.Background(), c.key, record.NoticeStep{Task: "default", Kind: "step", Place: 5, Starts: starts})
		if err != nil || runs != want {
			t.Fatalf("ownerStepRuns of run %d = %t, %v; want %t", starts, runs, err, want)
		}
	}

	ended := record.NoticeStep{Task: "default", Kind: "step", Place: 5, Starts: 1}
	enqueueOutbox(t, c.pool, c.records, mustOutboxRow(t, c.key, record.SuperviseRequest{Op: "start", Tree: c.key, Role: claim.RoleArchitect,
		Generation: 1, Phase: phase.Accepting, Task: "Accept the widget.", OwnerStep: &ended}, c.at.Add(-time.Minute)))
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}

	if rows := outboxRowsOfKind(t, c.pool, c.key, record.OutboxKindSupervise); rows != 0 {
		t.Fatalf("the outbox holds %d supervise rows after the start of an ended acceptance; want it finished", rows)
	}
	if _, supervised := c.sup.Machine(c.architect); supervised {
		t.Fatalf("the start of an ended acceptance reached the architect's claim; want it finished without acting")
	}
}

// The task the boot's owner-step start leaves on the architect's claim keeps the run it was
// queued for (supervise.Delivery.OwnerStep), and the send judges it by that run as the start and an
// owner-step notice are judged (workflowRuntime.stepStands, ownerStepRunsIn). Acceptance run 1 of
// LEGION-208 has ended and run 2 of the same generation is open, both under the issue's own
// architect: a held task of run 1 does not stand, though the architect's step stands at accepting,
// which is all the phase fence asks; one of run 2 stands; and a task of accepting that names no run
// stands as the phase fence alone judges it.
//
// Its control (prs2-plant-held-run-dropped.patch): the run check of stepStands taken out, under
// which the held task of run 1 stands too.
func TestAHeldOwnerStepTaskStandsOnlyWhileItsRunIsOpen(t *testing.T) {
	t.Parallel()
	c := newEndCase(t, endAtOwn, "", 2)
	w := &workflowRuntime{pool: c.pool, records: c.records}
	architect := supervise.Claim{Token: c.architect, Project: "legion", Tree: c.key, Issue: c.key, Role: claim.RoleArchitect, Generation: 1}
	run := func(starts int64) *supervise.OwnerStepRun {
		return &supervise.OwnerStepRun{Task: "default", Kind: "step", Place: 5, Starts: starts}
	}
	for _, tc := range []struct {
		name  string
		step  *supervise.OwnerStepRun
		wants bool
	}{
		{"a task of run 1, which has ended", run(1), false},
		{"a task of run 2, which is open", run(2), true},
		{"a task of accepting that names no run", nil, true},
	} {
		d := supervise.Delivery{ID: "outbox:9", Task: "Accept the widget.", Phase: phase.Accepting, Generation: 1, OwnerStep: tc.step}
		stands, err := w.stepStands(context.Background(), architect, d)
		if err != nil || stands != tc.wants {
			t.Fatalf("stepStands of %s = %t, %v; want %t", tc.name, stands, err, tc.wants)
		}
	}
	missing := architect
	missing.Issue = "LEGION-999999"
	stands, err := w.stepStands(t.Context(), missing, supervise.Delivery{Phase: phase.Accepting, Generation: 1, OwnerStep: run(2)})
	if err != nil || stands {
		t.Fatalf("an owner step without an issue record stands = %t, %v; want false and no error", stands, err)
	}
}
