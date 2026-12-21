package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestApprovalWakeMakesOnlyTheQueuedImplementationDue(t *testing.T) {
	t.Parallel()
	r := newStartsRig(t, nil, nil)
	coder := implementationStart(startsRoot, "code", "coder", phase.Step)
	planner := implementationStart(startsRoot, "plan", claim.RolePlanner, phase.Planning)
	other := implementationStart(startsRoot, "other-code", "coder", phase.Step)
	ownScope := implementationStart(startsRoot, "child-code", "builder", phase.Step)
	leased := implementationStart(startsRoot, "leased-code", "developer", phase.Step)
	otherPlanner := implementationStart(startsRoot, "other-plan", claim.RolePlanner, phase.Planning)
	const foreignIssue = "OTHER-722"
	foreign := implementationStart(startsRoot, "foreign-code", "coder", phase.Step)
	putOutboxIssue(t, r.pool, r.records, record.Issue{Key: foreignIssue, Project: "OTHER", Parent: new(startsRoot), Tree: startsRoot,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: "Other project", Rank: "V",
		Phase: phase.Admitted, Generation: 1, Status: "in_progress"})
	const otherTree = "LEGION-723"
	citedOutsideTree := implementationStart(otherTree, "cited", "coder", phase.Step)
	unrelated := implementationStart(otherTree, "unrelated", "builder", phase.Step)
	putOutboxIssue(t, r.pool, r.records, record.Issue{Key: otherTree, Project: "LEGION", Tree: otherTree,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: "Other tree", Rank: "W",
		Phase: phase.Admitted, Generation: 1, Status: "in_progress"})
	seedImplementationStarts(t, r, startsRoot, coder, planner)
	seedImplementationStarts(t, r, startsChild, other, ownScope, leased, otherPlanner)
	seedImplementationStarts(t, r, foreignIssue, foreign)
	seedImplementationStarts(t, r, otherTree, citedOutsideTree, unrelated)
	later := r.clock.Add(time.Hour)
	cases := []struct {
		issue  string
		start  record.SuperviseRequest
		cited  bool
		leased bool
		want   time.Time
	}{
		{startsRoot, coder, false, false, r.clock},
		{startsRoot, planner, false, false, later},
		{startsChild, other, true, false, r.clock},
		{startsChild, ownScope, false, false, r.clock},
		{startsChild, leased, true, true, later},
		{startsChild, otherPlanner, true, false, later},
		{otherTree, citedOutsideTree, true, false, r.clock},
		{otherTree, unrelated, false, false, later},
		{foreignIssue, foreign, true, false, later},
	}
	for _, row := range cases {
		enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, row.issue, row.start, later))
	}
	if err := store.Transact(t.Context(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, row := range cases {
			if row.cited {
				if _, err := tx.Exec(ctx, `update plan_tasks set requirements =
					jsonb_build_array(jsonb_build_object('issue', $1::text, 'block', 'r1', 'version', 3))
					where issue = $2 and generation = 1 and task = $3`, startsRoot, row.issue, row.start.PlanTask); err != nil {
					return err
				}
			}
			if row.leased {
				if _, err := tx.Exec(ctx, `update outbox set lease_token = 'approval-wake-control', lease_until = $1
					where issue = $2 and kind = 'supervise' and payload->>'planTask' = $3`, later.Add(time.Hour), row.issue, row.start.PlanTask); err != nil {
					return err
				}
			}
		}
		return record.WakeImplementationStarts(ctx, r.records, tx, startsRoot, r.clock)
	}); err != nil {
		t.Fatal(err)
	}
	for _, row := range cases {
		var got time.Time
		if err := r.pool.QueryRow(t.Context(), `select next_at from outbox where issue = $1 and kind = 'supervise' and payload->>'planTask' = $2`, row.issue, row.start.PlanTask).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if !got.Equal(row.want.Truncate(time.Microsecond)) {
			t.Errorf("start of %s/%s due at %s, want %s", row.issue, row.start.PlanTask, got, row.want)
		}
	}
}
