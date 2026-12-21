package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A loaded task's branch stands clear (workflow.Task.BranchClear) only where the head its last read
// found holding nothing its base lacks is the last head the daemon heard for the branch
// (record.PlanTask.BranchReadHead equal to BranchHead, not empty): the core's premise that a merge
// with no pull request of its own finishes only on a read no later commit lapsed. Task m, the
// plan's task that merges, stands at its merge with no pull request of its own; each case writes
// the heads as the record's writers write them. The case "a read, then a push heard" is the
// control the premise needs: a loader that read the read's head alone would load it clear.
func TestPremiseABranchReadStandsOnlyAtTheLastHeadHeard(t *testing.T) {
	t.Parallel()
	pair := []string{"implementer", "reviewer"}
	records := record.NewStore()
	const h1, h2 = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	read := func(head string) func(context.Context, pgx.Tx, uint64) error {
		return func(ctx context.Context, tx pgx.Tx, generation uint64) error {
			return records.SetTaskBranchRead(ctx, tx, issueKey, generation, "m", head)
		}
	}
	heard := func(head string) func(context.Context, pgx.Tx, uint64) error {
		return func(ctx context.Context, tx pgx.Tx, generation uint64) error {
			return records.SetTaskBranchHead(ctx, tx, issueKey, generation, "m", head)
		}
	}
	for _, tc := range []struct {
		name   string
		writes []func(context.Context, pgx.Tx, uint64) error
		want   bool
	}{
		{name: "no read of the branch", want: false},
		{name: "a push heard and no read", writes: []func(context.Context, pgx.Tx, uint64) error{heard(h1)}, want: false},
		{name: "a read at the head heard", writes: []func(context.Context, pgx.Tx, uint64) error{read(h1)}, want: true},
		{name: "a read, then a push heard", writes: []func(context.Context, pgx.Tx, uint64) error{read(h1), heard(h2)}, want: false},
		{name: "a read, then a write that named no head", writes: []func(context.Context, pgx.Tx, uint64) error{read(h1), heard("")}, want: false},
		{name: "a read, then its own head heard again", writes: []func(context.Context, pgx.Tx, uint64) error{read(h1), heard(h1)}, want: true},
		{name: "a read, a push heard, then a read at that push", writes: []func(context.Context, pgx.Tx, uint64) error{read(h1), heard(h2), read(h2)}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newRig(t, phase.Admitted, nil)
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return putContractPlan(ctx, tx, false, contractTask{id: "m", roles: pair})
			})
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				return standTask(ctx, tx, "m", contractMerge, record.TaskRunning)
			})
			for _, write := range tc.writes {
				r.write(func(ctx context.Context, tx pgx.Tx) error {
					issue, err := records.Issue(ctx, tx, issueKey)
					if err != nil || issue == nil {
						t.Fatalf("read %s: %v (%v); this case proves nothing", issueKey, issue, err)
					}
					return write(ctx, tx, issue.Generation)
				})
			}
			s := r.load(workflow.Event{})
			if len(s.Tasks) != 1 || s.Tasks[0].ID != "m" || s.Tasks[0].PullState != "" {
				t.Fatalf("the plan loads the tasks %+v, want task m alone with no pull request of its own: this case proves nothing", s.Tasks)
			}
			if got := s.Tasks[0].BranchClear; got != tc.want {
				t.Fatalf("task m's branch loads clear = %v, want %v", got, tc.want)
			}
		})
	}
}
