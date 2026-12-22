package workflowcore_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// A loaded task's branch stands ahead of its base (workflow.Task.BranchAhead) only where the head
// its last read found holding commits its base lacks is the last head the daemon heard for the
// branch (record.PlanTask.BranchAheadHead equal to BranchHead, not empty), and then BranchAhead
// names that head, the task's branch and its base: the core's premise that it tells the merger and
// the owner of an ahead branch, and asks no read of it, only while no later commit lapsed that read.
// A read clear and a read ahead each drop the other, so the two never stand together. Task m, the
// plan's task that merges, stands at its merge with no pull request of its own; each case writes the
// heads as the record's writers write them. The case "an ahead read, then a push heard" is the
// control the premise needs: a loader that read the read's head alone would load it ahead, and the
// core would tell of a head the branch no longer stands at and never read the new one.
func TestPremiseABranchReadAheadStandsOnlyAtTheLastHeadHeard(t *testing.T) {
	t.Parallel()
	pair := []string{"implementer", "reviewer"}
	records := record.NewStore()
	const h1, h2 = "1111111111111111111111111111111111111111", "2222222222222222222222222222222222222222"
	type write func(context.Context, pgx.Tx, uint64) error
	clear := func(head string) write {
		return func(ctx context.Context, tx pgx.Tx, generation uint64) error {
			return records.SetTaskBranchRead(ctx, tx, issueKey, generation, "m", head)
		}
	}
	ahead := func(head string) write {
		return func(ctx context.Context, tx pgx.Tx, generation uint64) error {
			return records.SetTaskBranchAhead(ctx, tx, issueKey, generation, "m", head)
		}
	}
	heard := func(head string) write {
		return func(ctx context.Context, tx pgx.Tx, generation uint64) error {
			return records.SetTaskBranchHead(ctx, tx, issueKey, generation, "m", head)
		}
	}
	for _, tc := range []struct {
		name   string
		writes []write
		// ahead is the head BranchAhead loads at, "" for none; clear is BranchClear.
		ahead string
		clear bool
	}{
		{name: "no read of the branch"},
		{name: "a push heard and no read", writes: []write{heard(h1)}},
		{name: "an ahead read at the head heard", writes: []write{ahead(h1)}, ahead: h1},
		{name: "an ahead read, then a push heard", writes: []write{ahead(h1), heard(h2)}},
		{name: "an ahead read, then a write that named no head", writes: []write{ahead(h1), heard("")}},
		{name: "an ahead read, then its own head heard again", writes: []write{ahead(h1), heard(h1)}, ahead: h1},
		{name: "an ahead read, a push heard, then an ahead read at that push", writes: []write{ahead(h1), heard(h2), ahead(h2)}, ahead: h2},
		{name: "an ahead read, then a clear read at the same head", writes: []write{ahead(h1), clear(h1)}, clear: true},
		{name: "a clear read, a push heard, then an ahead read at that push", writes: []write{clear(h1), heard(h2), ahead(h2)}, ahead: h2},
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
			var want workflow.BranchAhead
			r.write(func(ctx context.Context, tx pgx.Tx) error {
				issue, err := records.Issue(ctx, tx, issueKey)
				if err != nil || issue == nil {
					t.Fatalf("read %s: %v (%v); this case proves nothing", issueKey, issue, err)
				}
				for _, write := range tc.writes {
					if err := write(ctx, tx, issue.Generation); err != nil {
						return err
					}
				}
				if tc.ahead == "" {
					return nil
				}
				stored, err := records.Plan(ctx, tx, issueKey, issue.Generation)
				if err != nil || stored == nil {
					t.Fatalf("read the plan of %s: %v (%v); this case proves nothing", issueKey, stored, err)
				}
				m, ok := stored.TaskOf("m")
				if !ok {
					t.Fatalf("the plan of %s holds no task m; this case proves nothing", issueKey)
				}
				base, err := stored.BaseOf(*issue, "m")
				want = workflow.BranchAhead{Head: tc.ahead, Branch: m.BranchOf(issueKey), Base: base}
				return err
			})
			s := r.load(workflow.Event{})
			if len(s.Tasks) != 1 || s.Tasks[0].ID != "m" || s.Tasks[0].PullState != "" {
				t.Fatalf("the plan loads the tasks %+v, want task m alone with no pull request of its own: this case proves nothing", s.Tasks)
			}
			if tc.ahead != "" && (want.Branch == "" || want.Base == "") {
				t.Fatalf("task m's branch and base are %q and %q; this case proves nothing", want.Branch, want.Base)
			}
			if got := s.Tasks[0].BranchAhead; got != want {
				t.Errorf("task m's branch loads ahead as %+v, want %+v", got, want)
			}
			if got := s.Tasks[0].BranchClear; got != tc.clear {
				t.Errorf("task m's branch loads clear = %v, want %v", got, tc.clear)
			}
		})
	}
}
