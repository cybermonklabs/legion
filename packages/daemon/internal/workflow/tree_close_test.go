package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// treeClosesSince is the close of key's part of its tree in the rows newer than mark: its tree_close
// rows, one for each claim of the issue (closeTreeRows), and its workspace removals.
func treeClosesSince(t *testing.T, pool *pgxpool.Pool, key string, mark int64) (closes, removals int) {
	t.Helper()
	for _, request := range supervisesSince(t, pool, key, mark) {
		if request.Op == "tree_close" {
			closes++
		}
	}
	return closes, len(rowsSince(t, pool, key, string(record.OutboxKindWorkspaceRemove), mark))
}

// assertTreeClosed fails unless the rows newer than mark close each of keys as the tree's close
// does: a tree_close of its claims and one removal of its workspace.
func assertTreeClosed(t *testing.T, pool *pgxpool.Pool, mark int64, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if closes, removals := treeClosesSince(t, pool, key, mark); closes == 0 || removals != 1 {
			t.Errorf("the tree's close wrote %d tree_close rows and %d workspace removals of %s, want its claims closed and one removal", closes, removals, key)
		}
	}
}

// assertTreeOpen fails unless the rows newer than mark close none of keys.
func assertTreeOpen(t *testing.T, pool *pgxpool.Pool, mark int64, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if closes, removals := treeClosesSince(t, pool, key, mark); closes != 0 || removals != 0 {
			t.Errorf("rows close %s before its tree's retros ended: %d tree_close rows, %d workspace removals; want none", key, closes, removals)
		}
	}
}

// lingerDeadlines is the number of linger_close rows the outbox holds without a retro's end: the
// deadline of a linger, which no close arms any more.
func lingerDeadlines(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'linger_close' and not payload ? 'retrosEnded'`).Scan(&n); err != nil {
		t.Fatalf("count the linger deadlines: %v", err)
	}
	return n
}

// dueTreeClose is the row the end of root's tree's last retro after its close queued newer than
// mark, as the outbox runs it: the event it applies under, its fact, and when it is due.
func dueTreeClose(t *testing.T, pool *pgxpool.Pool, root string, mark int64) (string, intake.Fact, time.Time) {
	t.Helper()
	rows := rowsSince(t, pool, root, string(record.OutboxKindTreeClose), mark)
	if len(rows) != 1 {
		t.Fatalf("the close rows of %s queued at the end of its tree's last retro = %+v, want one", root, rows)
	}
	var payload record.TreeClose
	if err := json.Unmarshal(rows[0].payload, &payload); err != nil || payload.RetrosEnded == nil {
		t.Fatalf("the close row of %s = %s (%v), want it naming the end of the retros", root, rows[0].payload, err)
	}
	return TreeCloseEventID(root, payload.Generation, rows[0].id),
		intake.TreeCloseDue{Issue: root, Generation: payload.Generation, RetrosEnded: payload.RetrosEnded}, rows[0].nextAt
}

// A root's close closes its tree in the fact where the tree's retros have ended, and arms no
// linger. A root that never ran owes no retro, so its tree closes in the fact of its close: a
// tree_close of every claim of the root and of its member, and the removal of each one's workspace.
// A root that ran owes the retro after its close, so its tree stays open while that retro runs; the
// retro's end queues the close for the hour Envoy keeps a finding's message, and the fact of that row
// closes the tree.
func TestARootsCloseClosesItsTreeOnceItsRetrosHaveEnded(t *testing.T) {
	t.Parallel()
	t.Run("a root with no retro to run closes its tree in the fact of its close", func(t *testing.T) {
		pool := migratedPool(t)
		engine := stepEngine(nil)
		stepRoot(t, pool, phase.Admitted)
		stepChild(t, pool, "LEGION-209", phase.Admitted, nil)
		mark := lastOutboxID(t, pool)
		applyFacts(t, pool, engine)("root-done", intake.DispatchIssue{Key: "LEGION-208", ResolvedRepo: "sjawhar/legion", Seq: 2, Type: "issue.updated",
			Status: "done", Title: "root", Rank: "U"})
		if got := issueAt(t, pool, "LEGION-208"); got != phase.Done {
			t.Fatalf("LEGION-208 stands in %s after a person's done, want done", got)
		}
		assertTreeClosed(t, pool, mark, "LEGION-208", "LEGION-209")
		if n := lingerDeadlines(t, pool); n != 0 {
			t.Errorf("the close queued %d linger deadlines, want none", n)
		}
	})
	t.Run("a root whose retro runs after its close closes its tree in the fact where that retro ended", func(t *testing.T) {
		r := newRetroRig(t)
		r.root(t, phase.Implementing)
		r.member(t, "LEGION-209", "LEGION-208", phase.Admitted, 43)
		r.runTo(t, "LEGION-209", phase.Implementing)
		mark := r.mark(t)
		r.person(t, "LEGION-208", "done")
		assertTreeOpen(t, r.pool, mark, "LEGION-208", "LEGION-209")
		if n := lingerDeadlines(t, r.pool); n != 0 {
			t.Errorf("the close queued %d linger deadlines, want none", n)
		}
		r.at(10 * time.Minute)
		mark = r.mark(t)
		if result := r.report(t, "LEGION-208", 1); result.Refusal != nil {
			t.Fatalf("the report of the root's retro was refused: %+v", result.Refusal)
		}
		ended, ok := runRetroOf(t, r.pool, "LEGION-208", 1)
		if !ok || ended.ended == nil {
			t.Fatalf("the root's retro after its close = %+v (found %t), want it ended", ended, ok)
		}
		assertTreeOpen(t, r.pool, mark, "LEGION-208", "LEGION-209")
		id, fact, due := dueTreeClose(t, r.pool, "LEGION-208", mark)
		if want := ended.ended.Add(pods.RetroWakeWindow); !due.Equal(want) {
			t.Fatalf("the close row is due at %s, want the hour after the retro's end, %s", due, want)
		}
		r.clock.now = due.Add(time.Minute)
		mark = r.mark(t)
		if _, err := intake.ApplyFact(context.Background(), countedFixturePool(r.pool), "outbox", id, fact, r.engine, admissionStub{}); err != nil {
			t.Fatalf("apply the close row: %v", err)
		}
		assertTreeClosed(t, r.pool, mark, "LEGION-208", "LEGION-209")
	})
}

// No move of a member of a tree whose root has closed is refused TREE_LINGERING: the closed root
// holds none of its members where it stood. Each row seeds the member under the root LEGION-208,
// standing in implementing, closes the root as done (leave), and applies one move of the member the
// linger refused before: a worker's backward move, the owner's plan, the owner's stop of a task, the
// operator's restart and a role's report of a defect. Each acts: nothing refuses it, but a report
// of a defect, which only the reporter's rule may refuse.
func TestNoMoveOfAMemberOfAClosedTreeIsRefusedTreeLingering(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		member func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue
		fact   func(t *testing.T, member record.Issue) intake.Fact
		acts   bool
	}{
		{"a worker's backward move",
			func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				return stepChild(t, pool, "LEGION-209", phase.Testing, nil)
			},
			func(t *testing.T, member record.Issue) intake.Fact {
				return intake.BackwardMove{Issue: member.Key, Requester: claim.RoleTester, To: phase.Implementing, Reason: "the change misses a case"}
			}, true},
		{"the owner's plan",
			func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				return stepChild(t, pool, "LEGION-209", phase.Admitted, nil)
			},
			func(t *testing.T, member record.Issue) intake.Fact {
				return ownersPlan(t, member.Key, member.Generation, 1, givenTask(t, "Build the widget.", "implementer", "reviewer"))
			}, true},
		{"the owner's stop of a task",
			func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				member := stepChild(t, pool, "LEGION-209", phase.Admitted, nil)
				seedStepsPlan(t, pool, member.Key, member.Generation, "implementer", "tester")
				firstStep(t, pool, engine, member.Key)
				return member
			},
			func(t *testing.T, member record.Issue) intake.Fact { return ownersStop(t, member, "a") }, true},
		{"the operator's restart",
			func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				return stepChild(t, pool, "LEGION-209", phase.Implementing, nil)
			},
			func(t *testing.T, member record.Issue) intake.Fact {
				return intake.RestartPhase{Issue: member.Key, Role: claim.RoleImplementer}
			}, true},
		{"a role's report of a defect",
			func(t *testing.T, pool *pgxpool.Pool, engine *Engine) record.Issue {
				return stepChild(t, pool, "LEGION-209", phase.Merging, nil)
			},
			func(t *testing.T, member record.Issue) intake.Fact {
				return intake.DefectReport{Issue: member.Key, Role: claim.RoleArchitect, By: claim.Token(treeRoleToken(t, "LEGION-208", claim.RoleArchitect)),
					Text: "The page is blank after a save.", Head: "4343434343434343434343434343434343434343"}
			}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			engine := returnEngine()
			root := stepRoot(t, pool, phase.Implementing)
			seedAt(t, pool, root, phase.Implementing)
			member := tc.member(t, pool, engine)
			leaveAs(t, pool, engine, root.Key, "done")
			result := applyFacts(t, pool, engine)(fmt.Sprintf("member-%s", tc.name), tc.fact(t, member))
			if result.Refusal != nil && result.Refusal.Code == "TREE_LINGERING" {
				t.Fatalf("%s of %s under its closed root = %+v, want no TREE_LINGERING", tc.name, member.Key, result.Refusal)
			}
			if tc.acts && result.Refusal != nil {
				t.Fatalf("%s of %s under its closed root was refused: %+v", tc.name, member.Key, result.Refusal)
			}
		})
	}
}

// A member of a tree whose root has closed moves on its trigger as any member does: the gate's
// opening of LEGION-209, at admitted on the plan `implementer tester`, moves it into implementing and
// starts the implementer, after its root LEGION-208 closed as done.
func TestAMemberOfAClosedTreeMovesOnItsTrigger(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	root := stepRoot(t, pool, phase.Implementing)
	seedAt(t, pool, root, phase.Implementing)
	member := stepChild(t, pool, "LEGION-209", phase.Admitted, nil)
	seedStepsPlan(t, pool, member.Key, member.Generation, "implementer", "tester")
	leaveAs(t, pool, engine, root.Key, "done")
	mark := lastOutboxID(t, pool)
	move(t, pool, engine, member.Key, TriggerGateOpened, record.TaskPlace{}, record.PhaseRow{})
	if got := issueAt(t, pool, member.Key); got != phase.Implementing {
		t.Fatalf("%s stands in %s after its gate opened under its closed root, want implementing", member.Key, got)
	}
	if starts := phaseStartsOf(supervisesSince(t, pool, member.Key, mark), phase.Implementing); len(starts) != 1 || starts[0].Role != claim.RoleImplementer {
		t.Fatalf("starts of %s's implementing = %+v, want one start of the implementer", member.Key, starts)
	}
}
