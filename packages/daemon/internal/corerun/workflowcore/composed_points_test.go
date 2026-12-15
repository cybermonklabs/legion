package workflowcore_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// An owed task's obligation deadline is a persisted point, not an in-memory timer: a sweep
// delivers its work point once, at the delivery bound and not before, and finds it again after a
// runner restart. This is the composed runner's project-wide point store; the old per-issue
// deadline left no row for a restarted sweep to find, so the work point never fired.
func TestTheOwedTasksWorkPointSurvivesRunnerRestart(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.apply(report.Key, workflow.NewReport(0, report))

	if n := r.count(`select count(*) from core_obligation_points where core = 'workflow' and project = 'LEGION' and point = 'work'`); n != 1 {
		t.Fatalf("persisted work points after the report = %d, want the owed task's one", n)
	}

	// The deliver bound is 120s (daemon.DefaultLimits.WorkDeliver); the report applied at the epoch.
	r.clock.Advance(119 * time.Second)
	if n, err := r.runner().Sweep(t.Context()); err != nil || n != 0 {
		t.Fatalf("before the delivery bound, Sweep = %d, %v; want 0, nil", n, err)
	}
	r.clock.Advance(time.Second)
	if n, err := r.runner().Sweep(t.Context()); err != nil || n != 1 {
		t.Fatalf("at the delivery bound, after a restart, Sweep = %d, %v; want 1, nil", n, err)
	}
	if n, err := r.runner().Sweep(t.Context()); err != nil || n != 0 {
		t.Fatalf("after the work point was delivered, Sweep = %d, %v; want 0, nil", n, err)
	}
	if n := r.count(`select count(*) from core_obligation_points where core = 'workflow' and project = 'LEGION' and point = 'work'`); n != 0 {
		t.Fatalf("persisted work points after delivery = %d, want none", n)
	}
}

// Closing an obligation before its work point cancels its deadlines, including
// after the runner is reconstructed.
func TestDeliveryBeforeTheWorkPointCancelsEveryPoint(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	first := r.apply(report.Key, workflow.NewReport(0, report))
	var owed core.EffectID
	for _, effect := range workflowEffects(first.Effects) {
		if effect.Kind == workflow.EffectOweTask {
			owed = effect.ID
		}
	}
	if owed == 0 {
		t.Fatal("the report did not owe a task")
	}
	if n := r.count(`select count(*) from core_obligation_points where core = $1 and issue = $2`, "workflow", issueKey); n != 3 {
		t.Fatalf("the owed task has %d persisted points before delivery, want 3", n)
	}
	r.apply("delivered", workflow.NewDelivered(0, owed))
	if n := r.count(`select count(*) from core_obligation_points where core = $1 and issue = $2`, "workflow", issueKey); n != 0 {
		t.Fatalf("the delivered task has %d persisted points, want none", n)
	}
	r.clock.Advance(2 * time.Hour)
	if n, err := r.runner().Sweep(t.Context()); err != nil || n != 0 {
		t.Fatalf("after delivery and restart, Sweep = %d, %v; want 0, nil", n, err)
	}
}

// An episode's actual start error survives until that exact obligation ends.
// Ending it must not erase another generation, issue or episode's evidence.
func TestEndingAnObligationClearsOnlyItsOwnStartFailure(t *testing.T) {
	t.Parallel()
	r, report := planned(t)
	r.apply(report.Key, workflow.NewReport(0, report))
	r.write(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into core_start_errors (project, issue, generation, owed_effect, last_error)
			values ('LEGION',$1,7,1,'this failure'), ('LEGION',$1,6,1,'older generation'),
			       ('LEGION',$1,7,2,'another episode'), ('LEGION','LEGION-209',7,1,'another issue')`, issueKey)
		return err
	})
	r.apply("delivered", workflow.NewDelivered(0, 1))
	if n := r.count(`select count(*) from core_start_errors where project = 'LEGION' and issue = $1 and generation = 7 and owed_effect = 1`, issueKey); n != 0 {
		t.Errorf("ended obligation's start failures = %d, want 0", n)
	}
	if n := r.count(`select count(*) from core_start_errors`); n != 3 {
		t.Errorf("other obligations' start failures = %d, want 3", n)
	}
}
