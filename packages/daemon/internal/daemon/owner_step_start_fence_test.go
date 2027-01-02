package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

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
}
