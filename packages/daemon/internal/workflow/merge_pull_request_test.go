package workflow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// mergingIssue is the record mergingTasks seeds and the engine a test drives over it.
type mergingIssue struct {
	pool   *pgxpool.Pool
	engine *Engine
	// b is task b's pull request #45 as seeded.
	b record.PullRequest
}

// mergingTasks seeds LEGION-208 at implementing and its child LEGION-209 in merging at generation
// 3, whose plan holds task a, done at its one step, and task b, which needs a and so is the task
// that merges, at its merge. b took legion/LEGION-209.b at its start and a, which started after it
// in this record, the child's own branch legion/LEGION-209 (record.Store.AssignTaskBranch). a's
// pull request #43 is merged, with its merge commit, and b's own pull request #45 is open. b's step
// names its own agent, implementer-2, and the engine is returnEngine.
func mergingTasks(t *testing.T) mergingIssue {
	t.Helper()
	pool := migratedPool(t)
	stepRoot(t, pool, phase.Implementing)
	child := stepChild(t, pool, "LEGION-209", phase.Merging, nil)
	seedTasks(t, pool, child.Key, child.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, needs: []string{"a"}, state: record.TaskRunning,
			place: record.TaskPlace{Kind: record.PlaceMerge}})
	branches := map[string]string{}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, task := range []string{"b", "a"} {
			branch, err := record.NewStore().AssignTaskBranch(t.Context(), tx, child.Key, child.Generation, task)
			if err != nil {
				return err
			}
			branches[task] = branch
		}
		return nil
	})
	if branches["a"] != "legion/LEGION-209" || branches["b"] != "legion/LEGION-209.b" {
		t.Fatalf("the tasks of LEGION-209 took the branches %v, want a on legion/LEGION-209 and b on legion/LEGION-209.b", branches)
	}
	seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: child.Key, Repo: "sjawhar/legion", Number: 43, Branch: "legion/LEGION-209",
		HeadSHA: "head-a", MergeSHA: "merge-43", Failing: []string{}})
	b := record.PullRequest{State: record.PullRequestOpen, Issue: child.Key, Repo: "sjawhar/legion", Number: 45, Branch: "legion/LEGION-209.b",
		Base: child.DefaultBranch, HeadSHA: "head-b", Failing: []string{}}
	seedPR(t, pool, b)
	return mergingIssue{pool: pool, engine: returnEngine(), b: b}
}

// merge records b's pull request #45 merged, at merge-45.
func (m *mergingIssue) merge(t *testing.T) {
	t.Helper()
	m.b.State, m.b.MergeSHA = record.PullRequestMerged, "merge-45"
	seedPR(t, m.pool, m.b)
}

// on runs act in one transaction, as a fact applies it (applyInTx), on LEGION-208 and LEGION-209
// as the store holds them.
func (m mergingIssue) on(t *testing.T, act func(ctx context.Context, tx pgx.Tx, root, child record.Issue) error) {
	t.Helper()
	applyInTx(t, m.pool, m.engine, func(ctx context.Context, tx pgx.Tx) error {
		root, err := m.engine.store.Issue(ctx, tx, "LEGION-208")
		if err != nil {
			return err
		}
		child, err := m.engine.store.Issue(ctx, tx, "LEGION-209")
		if err != nil {
			return err
		}
		return act(ctx, tx, *root, *child)
	})
}

// assertMerging fails unless LEGION-209 still stands in merging, b at its merge, with no production
// check.
func (m mergingIssue) assertMerging(t *testing.T) {
	t.Helper()
	if got := issueAt(t, m.pool, "LEGION-209"); got != phase.Merging {
		t.Fatalf("LEGION-209 stands in %s while #45 is open, want merging", got)
	}
	assertTask(t, tasksOf(t, m.pool, m.engine, "LEGION-209"), "b", record.TaskRunning, record.TaskPlace{Kind: record.PlaceMerge})
	if check := productionCheck(t, m.pool, "LEGION-209"); check != nil {
		t.Fatalf("LEGION-209 has the production check %+v while #45 is open, want none", check)
	}
}

// assertClosedOnB fails unless LEGION-209 took b's merge as its own and closes only on its checks:
// it stands in verifying, b is done at its merge, its merge snapshot names #45 at merge-45, and no
// production check is open yet, since the check opens at a read of the checks after the entry
// (openCheckAtRead); a read of the checks opens it on #45 at merge-45, and once it passes, the next
// read closes the issue.
func (m mergingIssue) assertClosedOnB(t *testing.T) {
	t.Helper()
	const key = "LEGION-209"
	if got := issueAt(t, m.pool, key); got != phase.Verifying {
		t.Fatalf("%s stands in %s once #45 merged, want verifying", key, got)
	}
	issue := issueOf(t, m.pool, m.engine, key)
	if issue.Merge.Number != 45 || issue.Merge.SHA != "merge-45" {
		t.Fatalf("merge snapshot = %+v, want #45 at merge-45", issue.Merge)
	}
	assertTask(t, tasksOf(t, m.pool, m.engine, "LEGION-209"), "b", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
	if check := productionCheck(t, m.pool, key); check != nil {
		t.Fatalf("%s has the production check %+v at its entry into verifying, want none before a read", key, check)
	}
	apply := applyFacts(t, m.pool, m.engine)
	answer := answerOf(key, nil, passing("c-after", "merge-45"))
	mustTake(t, "read checks of b's merge", apply("checks-of-b", intake.CloseChecksRead{Issue: key,
		Generation: issue.Generation, ReadAt: stepClock.Add(time.Minute), Answer: &answer}))
	check := productionCheck(t, m.pool, key)
	if check == nil || check.Number != 45 || check.MergeSHA != "merge-45" {
		t.Fatalf("the production check of LEGION-209 = %+v, want one on #45 at merge-45, the merging task's pull request", check)
	}
	mustTake(t, "pass b's production check", apply("b-check-passed",
		intake.CheckReport{Issue: key, Look: check.Looks, OpenedAt: check.OpenedAt, Verdict: "pass"}))
	mustTake(t, "read after b's production check passes", apply("read-after-b", intake.CloseChecksRead{Issue: key,
		Generation: issue.Generation, ReadAt: stepClock.Add(2 * time.Minute), Answer: &answer}))
	if got := issueAt(t, m.pool, key); got != phase.Done {
		t.Fatalf("%s stands in %s once #45's checks pass, want done", key, got)
	}
}

// The merge of an issue is the pull request of the task that merges, the one task of its plan that
// no task needs (record.Store.MergePullRequestRow), and no other task's. LEGION-209 stands in
// merging with task a done on the issue's branch, where its pull request #43 merged, and task b,
// which needs a, at its merge, with its own pull request #45 still open (mergingTasks). Each row
// reads the issue's merge through one reader, while #45 is open and, where the first read leaves
// the record as it was, again once #45 merges:
//   - PhaseFinished: the phase is not finished, and is once #45 merges.
//   - sweepMerged, the boot's sweep of merged issues: it takes no merge, and the issue stands in
//     merging, b at its merge, with no production check; once #45 merges it takes b's merge as the
//     issue's: the issue waits in verifying, b is done at its merge, and the merge snapshot names
//     #45 and its merge commit; a read of the checks opens the production check on #45 and its
//     merge commit, and once that check passes the issue closes and its leave retires its claims.
//   - cutoverStoppedMerger: the released merger of the issue, whose row holds a READY head, is one
//     the cutover left stopped on its open pull request, and is not once #45 merges.
//   - leave: a person's done closes the issue with no production check, and the architect is told
//     its pull request #45 is open.
//   - openCheckIfMerged, on the pull request a leave reads for it (openCheckOfMerge): no
//     production check opens, and once #45 merges one opens on #45.
//   - unfinishedHandOvers: under a root a person parked, the issue is handed over as one holding an
//     open pull request, and is not once #45 merges.
//   - mergeCanLand: after its tree's linger closed, the merge can still land, and cannot once #45
//     merges.
//   - MergingAt: the workflow works merging at #45's head, and does not once #45 merges.
//   - closeCheckOfARunThatLeft: a done with no merge closes the open check of an earlier run as not
//     run.
//
// The fault it catches is the work of a task that does not merge read as the issue's merge, which
// ends the issue before its merge (its control: each reader reads the issue's first pull request
// in task order, a's merged #43, so the phase reads finished while #45 is open, and each other row
// answers as for a's merge).
func TestTheMergeOfAnIssueIsItsMergingTasksPullRequest(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		reader string
		// open holds the reader's answer while #45 is open, and merged its answer once #45 merged:
		// nil where the read while #45 is open moves the issue out of merging.
		open, merged func(t *testing.T, m mergingIssue)
	}{
		{
			reader: "PhaseFinished",
			open: func(t *testing.T, m mergingIssue) {
				if mergingFinished(t, m) {
					t.Fatal("LEGION-209's merging is finished while b's pull request #45 is open, want it not: a's #43 is the work of a task that does not merge")
				}
			},
			merged: func(t *testing.T, m mergingIssue) {
				if !mergingFinished(t, m) {
					t.Fatal("LEGION-209's merging is not finished once b's pull request #45 merged, want it finished")
				}
			},
		},
		{
			reader: "sweepMerged",
			open: func(t *testing.T, m mergingIssue) {
				m.on(t, func(ctx context.Context, tx pgx.Tx, _, _ record.Issue) error { return m.engine.sweepMerged(ctx, tx) })
				m.assertMerging(t)
			},
			merged: func(t *testing.T, m mergingIssue) {
				m.on(t, func(ctx context.Context, tx pgx.Tx, _, _ record.Issue) error { return m.engine.sweepMerged(ctx, tx) })
				m.assertClosedOnB(t)
				if closed := superviseRequests(t, m.pool, "issue_close"); closed["LEGION-209/implementer"] != 1 || closed["LEGION-209/tester"] != 1 {
					t.Fatalf("issue_close rows %v, want implementer and tester retired after the checks pass", closed)
				}
			},
		},
		{
			reader: "cutoverStoppedMerger",
			open: func(t *testing.T, m mergingIssue) {
				m.engine.cfg.Pods = wakePods(t, m.pool)
				seedPhase(t, m.pool, record.PhaseRow{Issue: "LEGION-209", Role: claim.RoleMerger, Claim: "child-merger", HandoffCommit: "head-b"})
				if !cutoverStopped(t, m) {
					t.Fatal("LEGION-209's released merger is not one the cutover left stopped while #45 is open, want it one")
				}
			},
			merged: func(t *testing.T, m mergingIssue) {
				if cutoverStopped(t, m) {
					t.Fatal("LEGION-209's released merger is one the cutover left stopped once #45 merged, want it not")
				}
			},
		},
		{
			reader: "leave",
			open: func(t *testing.T, m mergingIssue) {
				m.on(t, func(ctx context.Context, tx pgx.Tx, _, child record.Issue) error {
					return m.engine.leave(ctx, tx, child, record.DoneStatus)
				})
				if check := productionCheck(t, m.pool, "LEGION-209"); check != nil {
					t.Fatalf("a done of LEGION-209 while #45 is open opened the production check %+v, want none", check)
				}
				want := "LEGION-209 is done. Its pull request #45 is open"
				if closed := noticesOfKind(t, m.pool, "LEGION-209", "child-closed"); len(closed) != 1 || closed[0].Reason != want {
					t.Fatalf("the child-closed notices of LEGION-209 are %+v, want one reading %q", closed, want)
				}
			},
		},
		{
			reader: "openCheckIfMerged",
			open: func(t *testing.T, m mergingIssue) {
				m.on(t, func(ctx context.Context, tx pgx.Tx, _, child record.Issue) error {
					return openCheckOfMerge(ctx, tx, m.engine, child)
				})
				if check := productionCheck(t, m.pool, "LEGION-209"); check != nil {
					t.Fatalf("LEGION-209 has the production check %+v while #45 is open, want none", check)
				}
			},
			merged: func(t *testing.T, m mergingIssue) {
				m.on(t, func(ctx context.Context, tx pgx.Tx, _, child record.Issue) error {
					return openCheckOfMerge(ctx, tx, m.engine, child)
				})
				if check := productionCheck(t, m.pool, "LEGION-209"); check == nil || check.Number != 45 || check.MergeSHA != "merge-45" {
					t.Fatalf("the production check of LEGION-209 = %+v, want one on #45 at merge-45", check)
				}
			},
		},
		{
			reader: "unfinishedHandOvers",
			open: func(t *testing.T, m mergingIssue) {
				if handed := handedOver(t, m); !slices.Equal(handed, []string{"LEGION-209"}) {
					t.Fatalf("a parked LEGION-208 hands over %v while #45 is open, want LEGION-209, whose open pull request nothing would merge", handed)
				}
			},
			merged: func(t *testing.T, m mergingIssue) {
				if handed := handedOver(t, m); len(handed) != 0 {
					t.Fatalf("a parked LEGION-208 hands over %v once #45 merged, want none", handed)
				}
			},
		},
		{
			reader: "mergeCanLand",
			open: func(t *testing.T, m mergingIssue) {
				if !mergeLands(t, m) {
					t.Fatal("LEGION-209's merge cannot land after its tree's linger closed while #45 is open, want it can")
				}
			},
			merged: func(t *testing.T, m mergingIssue) {
				if mergeLands(t, m) {
					t.Fatal("LEGION-209's merge can still land after its tree's linger closed once #45 merged, want it cannot")
				}
			},
		},
		{
			reader: "MergingAt",
			open: func(t *testing.T, m mergingIssue) {
				if pr, why := mergingAt(t, m); pr == nil || pr.Number != 45 || why != "" {
					t.Fatalf("MergingAt of LEGION-209 at #45's head reads %+v and %q, want #45 and no reason: the workflow works its merging", pr, why)
				}
			},
			merged: func(t *testing.T, m mergingIssue) {
				if pr, why := mergingAt(t, m); pr == nil || pr.Number != 45 || why != "the pull request is merged" {
					t.Fatalf("MergingAt of LEGION-209 at #45's head reads %+v and %q once #45 merged, want #45, merged", pr, why)
				}
			},
		},
		{
			reader: "closeCheckOfARunThatLeft",
			open: func(t *testing.T, m mergingIssue) {
				putProductionCheck(t, m.pool, record.ProductionCheck{
					Issue: "LEGION-209", Project: "LEGION", Tree: "LEGION-208", Repo: "sjawhar/legion", Number: 41, MergeSHA: "merge-41", Role: claim.RoleTester,
					OpenedAt: checkOpened, BoundAt: checkOpened.Add(checkBound), Looks: 1, LookOpen: true, LookWakeAt: &checkOpened,
					LastWakeKind: wakeMerge, LastWakeDetail: "merge-41", LastWakeAt: &checkOpened,
					LookID: "LOOKIDOFANEARLIERRUN000001", LookIDLook: 1, LookIDOpenedAt: checkOpened, OpenedGeneration: 2,
				})
				m.on(t, func(ctx context.Context, tx pgx.Tx, _, child record.Issue) error {
					return m.engine.closeCheckOfARunThatLeft(ctx, tx, child, record.DoneStatus)
				})
				if check := productionCheck(t, m.pool, "LEGION-209"); check == nil || check.Open() || check.Outcome != record.CheckNotRun {
					t.Fatalf("the check of an earlier run after a done of LEGION-209 while #45 is open = %+v, want it closed as not run", check)
				}
			},
		},
	} {
		t.Run(row.reader, func(t *testing.T) {
			t.Parallel()
			m := mergingTasks(t)
			row.open(t, m)
			if row.merged == nil {
				return
			}
			m.merge(t)
			row.merged(t, m)
		})
	}
}

// openCheckOfMerge opens child's production check as the leave of a child does (Engine.leave): on
// the pull request of its task that merges, read as its row alone
// (record.Store.MergePullRequestRow), and the path that merge takes to the default branch
// (checkPathAtClose).
func openCheckOfMerge(ctx context.Context, tx pgx.Tx, e *Engine, child record.Issue) error {
	pr, err := e.store.MergePullRequestRow(ctx, tx, child.Key)
	if err != nil {
		return err
	}
	path, err := e.checkPathAtClose(ctx, tx, pr)
	if err != nil {
		return err
	}
	return e.openCheckIfMerged(ctx, tx, child, pr, path, false)
}

// mergingFinished is whether LEGION-209's merging is finished (PhaseFinished).
func mergingFinished(t *testing.T, m mergingIssue) bool {
	t.Helper()
	var finished bool
	m.on(t, func(ctx context.Context, tx pgx.Tx, _, child record.Issue) (err error) {
		finished, err = PhaseFinished(ctx, m.engine.store, tx, child)
		return err
	})
	return finished
}

// cutoverStopped is whether LEGION-209's merger, the claim of b's merge suspended by the idle
// release, is one the cutover left stopped (cutoverStoppedMerger).
func cutoverStopped(t *testing.T, m mergingIssue) bool {
	t.Helper()
	var stopped bool
	m.on(t, func(ctx context.Context, tx pgx.Tx, root, child record.Issue) error {
		task, _ := record.TaskOf("b")
		s, err := m.engine.scopeOf(ctx, tx, child, task)
		if err != nil {
			return err
		}
		owner := suspendedOwner{scope: s, root: root, role: claim.RoleMerger, token: wakeTokenOf(t, "LEGION-209", claim.RoleMerger),
			run: record.RoleRun{Claim: &record.RoleClaim{State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased, Tree: root.Key}}}
		stopped, err = m.engine.cutoverStoppedMerger(ctx, tx, owner)
		return err
	})
	return stopped
}

// handedOver is the keys of the members of LEGION-208's tree that the close of its linger hands
// over (unfinishedHandOvers) under the root parked in the backlog.
func handedOver(t *testing.T, m mergingIssue) []string {
	t.Helper()
	var keys []string
	m.on(t, func(ctx context.Context, tx pgx.Tx, root, child record.Issue) error {
		root.Status = "backlog"
		handed, err := m.engine.unfinishedHandOvers(ctx, tx, root, []record.Issue{root, child})
		for _, member := range handed {
			keys = append(keys, member.Key)
		}
		return err
	})
	return keys
}

// mergeLands is whether LEGION-209's merge can still land in LEGION-208's tree once a fact closed
// its linger (mergeCanLand).
func mergeLands(t *testing.T, m mergingIssue) bool {
	t.Helper()
	var lands bool
	m.on(t, func(ctx context.Context, tx pgx.Tx, root, child record.Issue) (err error) {
		lands, err = m.engine.mergeCanLand(ctx, tx, &factRuns{closed: map[string]bool{root.Tree: true}}, child, root)
		return err
	})
	return lands
}

// mergingAt is the pull request MergingAt reads for LEGION-209 at #45's head, and why the workflow
// no longer works its merging there.
func mergingAt(t *testing.T, m mergingIssue) (*record.PullRequest, string) {
	t.Helper()
	var pr *record.PullRequest
	var why string
	m.on(t, func(ctx context.Context, tx pgx.Tx, _, _ record.Issue) (err error) {
		_, pr, why, err = MergingAt(ctx, m.engine.store, tx, "LEGION-209", 45, "head-b")
		return err
	})
	return pr, why
}
