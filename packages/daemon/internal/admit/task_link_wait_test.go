package admit

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestAStartedIssueOfATaskPlanGivesBackItsSlotWhileDispatchShowsItBlocked(t *testing.T) {
	t.Parallel()
	const started, blocker = "LEGION-900", "OTHER-7"
	pool := migratedPool(t)
	seedSlottedInPhase(t, pool, testProject, started, "A", phase.Implementing, nil)
	seedNoRankRoute(t, pool)
	admission := quiet(t, 2)
	var eligible bool
	var shown []string
	admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		return dispatch.WorkflowSnapshot{Issue: key, Project: testProject, Revision: 1, Status: "in_progress", Open: true, Labeled: true,
			Admission: dispatch.WorkflowAdmission{Eligible: eligible, BlockedBy: slices.Clone(shown)}}, nil
	}, func(string) {})
	pass := func(stage string) {
		t.Helper()
		ctx := admission.ReadTaskAdmission(t.Context(), []string{started})
		ctx = blockers.WithNativeAdmission(ctx, admission.UsesTypedAdmission)
		if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := admission.Recover(ctx, tx, nil, 0, intake.DispatchConsumerPosition{})
			return err
		}); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
	}
	want := func(stage string, holds bool) {
		t.Helper()
		got := issue(t, pool, started)
		if slices.Contains(slottedKeys(t, pool), started) != holds || (got.ReleasedForWaitAt == nil) != holds {
			t.Fatalf("%s: %s holds a slot = %t with its slot released for a wait at %v; want a slot = %t",
				stage, started, slices.Contains(slottedKeys(t, pool), started), got.ReleasedForWaitAt, holds)
		}
	}

	eligible, shown = true, []string{blocker}
	pass("Dispatch admits the issue beside a blocker it shows")
	want("Dispatch admits the issue beside a blocker it shows", true)

	eligible, shown = false, []string{blocker}
	pass("Dispatch refuses the issue and shows it blocked")
	want("Dispatch refuses the issue and shows it blocked", false)
	pass("the same answer again")
	want("the same answer again", false)

	eligible, shown = true, nil
	pass("the blocker is done")
	want("the blocker is done", true)
}
