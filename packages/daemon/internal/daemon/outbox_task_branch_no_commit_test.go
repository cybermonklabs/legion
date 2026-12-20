package daemon

import (
	"context"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// On a plan that attests, a need that passed at no commit finished with no work to join
// (record.StoredPlan.JoinInputs gives it no head), so d's join leaves it out. a implements nothing
// and passed at no commit; c implements and passed at its branch's head.
//
//   - a is d's only need: d's branch stands at main's head.
//   - d needs a and c: d's branch stands at c's head.
//   - The control: a passed at its branch's head, so d's branch is the merge of a's head and c's,
//     as the join of two needs with heads is made today.
//
// In each the row applies the end of the join as a fact naming every need of d, d's branch's head
// and the inputs it joined, each need with a head and no other.
func TestAJoinLeavesOutANeedThatPassedAtNoCommit(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		withC bool
		aHead bool
	}{
		{name: "a is d's only need"},
		{name: "d needs a and c", withC: true},
		{name: "control: a passed at its branch's head", withC: true, aHead: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tasks := []plannedTask{{id: "a", stepType: stepplan.TypeReview}}
			needs := []string{"a"}
			if tc.withC {
				tasks = append(tasks, plannedTask{id: "c"})
				needs = append(needs, "c")
			}
			tasks = append(tasks, plannedTask{id: "d", needs: needs})
			rig := newTaskBranchRig(t, tasks...)
			handler := &outboxFactHandler{}
			rig.runner.handlers = []intake.Handler{handler}
			main := rig.github.Head(t, "main")
			heads := map[string]string{}
			if tc.aHead {
				heads["a"] = rig.github.Commit(t, rig.branch(t, "a"), map[string]string{"a.txt": "a\n"}, "a")
			}
			if tc.withC {
				heads["c"] = rig.github.Commit(t, rig.branch(t, "c"), map[string]string{"c.txt": "c\n"}, "c")
			}
			issue := taskBranchIssue
			if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := rig.records.MarkRunStarted(ctx, tx, issue.Key, issue.Generation, issue.Tree, time.Now(), true); err != nil {
					return err
				}
				if _, err := tx.Exec(ctx, `update run_retros set task_attestations = true where issue = $1 and generation = $2`, issue.Key, int64(issue.Generation)); err != nil {
					return err
				}
				for _, id := range needs {
					if err := rig.records.MoveTask(ctx, tx, storedTaskID(t, tx, rig.records, issue.Key, issue.Generation, id),
						record.TaskPlace{Kind: record.PlaceStep, Position: 1}, record.TaskPassed); err != nil {
						return err
					}
					if head := heads[id]; head != "" {
						if err := rig.records.SetPassedHead(ctx, tx, issue.Key, issue.Generation, id, head); err != nil {
							return err
						}
					}
				}
				return nil
			}); err != nil {
				t.Fatalf("pass d's needs on a plan that attests: %v", err)
			}
			var stored *record.StoredPlan
			if err := store.Transact(context.Background(), rig.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
				stored, err = rig.records.Plan(ctx, tx, issue.Key, issue.Generation)
				return err
			}); err != nil || stored == nil || !stored.TaskAttestations {
				t.Fatalf("setup: the plan of %s = %+v, %v; want a plan that attests", issue.Key, stored, err)
			}

			err := rig.attempt("d")
			head, _ := rig.github.TryHead(rig.branch(t, "d"))
			facts := handler.facts()
			t.Logf("d's row: error %v; d's branch at %q (main %s, a's head %q, c's head %q); facts %+v", err, head, main, heads["a"], heads["c"], facts)
			if err != nil {
				t.Fatalf("d's join row answered %v; want its join made of each need with a head", err)
			}
			switch {
			case !tc.withC:
				if head != main {
					t.Errorf("d's branch stands at %q, want main's head %s", head, main)
				}
			case !tc.aHead:
				if head != heads["c"] {
					t.Errorf("d's branch stands at %q, want c's head %s", head, heads["c"])
				}
			default:
				if parents := rig.parents(t, head); !slices.Equal(parents, []string{heads["a"], heads["c"]}) {
					t.Errorf("the parents of d's head %s = %v, want a's head %s and c's head %s", head, parents, heads["a"], heads["c"])
				}
			}
			if len(facts) != 1 {
				t.Fatalf("the row applied %d facts, want the end of d's join alone: %+v", len(facts), facts)
			}
			joined, ok := facts[0].(intake.TaskJoined)
			if !ok || joined.Task != "d" || !slices.Equal(joined.Needs, needs) || joined.Head != head ||
				!maps.Equal(joined.SourceHeads, heads) || !maps.Equal(joined.Inputs, heads) {
				t.Errorf("the end of d's join = %+v, want task d, needs %v, head %s, source heads and inputs %v", facts[0], needs, head, heads)
			}
		})
	}
}
