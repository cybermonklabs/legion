package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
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
	seedAt(t, pool, stepRoot(t, pool, phase.Implementing), phase.Implementing)
	child := stepChildOn(t, pool, "LEGION-209", phase.Merging, func() {
		seedTasks(t, pool, "LEGION-209", 3,
			planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskDone, place: stepPlace(1)},
			planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, needs: []string{"a"}, state: record.TaskRunning,
				place: record.TaskPlace{Kind: record.PlaceMerge}})
	})
	branches := map[string]string{}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		for _, task := range []string{"b", "a"} {
			branch, err := record.NewStore().AssignTaskBranch(t.Context(), tx, storedTaskID(t, tx, record.NewStore(), child.Key, child.Generation, task))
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
		HeadSHA: "head-b", Failing: []string{}}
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

// assertVerifyingOnB fails unless LEGION-209 took b's merge as its own: it stands in verifying, b
// is done at its merge, and its merge snapshot and open production check name #45 at merge-45.
func (m mergingIssue) assertVerifyingOnB(t *testing.T) {
	t.Helper()
	if got := issueAt(t, m.pool, "LEGION-209"); got != phase.Verifying {
		t.Fatalf("LEGION-209 stands in %s once #45 merged, want verifying", got)
	}
	assertTask(t, tasksOf(t, m.pool, m.engine, "LEGION-209"), "b", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
	if merge := storedIssue(t, m.pool, "LEGION-209").Merge; merge.Number != 45 || merge.SHA != "merge-45" {
		t.Fatalf("the merge snapshot of LEGION-209 = %+v, want #45 at merge-45, the merging task's pull request", merge)
	}
	check := checkOfEachMerge(t, m.pool, "LEGION-209", "taking task b's merge",
		record.Merge{Repo: "sjawhar/legion", Number: 45, SHA: "merge-45"})[0]
	if check.Task != "b" || !check.LookOpen || check.Looks != 1 {
		t.Fatalf("the production check at the take = %+v, want task b's first open look", check)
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
//     #45 and its merge commit.
//   - cutoverStoppedMerger: the released merger of the issue, whose row holds a READY head, is one
//     the cutover left stopped on its open pull request, and is not once #45 merges.
//   - leave: a person's done closes the issue with no production check, and the architect is told
//     its pull request #45 is open.
//   - openChecksIfMerged, on the merges a leave reads for it (openCheckOfMerge): no production
//     check opens, and once #45 merges one opens on #45.
//   - recheckMerges, the workflow core's recheck of a merge in hand whose wait on the issue's set
//     is judged again (judgeMergeWait): it takes no merge while #45 is open, and once #45 merges it
//     takes b's merge as the issue's, as the boot's sweep does.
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
				m.assertVerifyingOnB(t)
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
					return m.engine.leave(ctx, tx, child, record.DoneStatus, "a test")
				})
				if check := productionCheck(t, m.pool, "LEGION-209"); check != nil {
					t.Fatalf("a done of LEGION-209 while #45 is open opened the production check %+v, want none", check)
				}
				if closed := noticesOfKind(t, m.pool, "LEGION-209", "child-closed"); len(closed) != 1 || !strings.Contains(closed[0].Reason, "sjawhar/legion#45") {
					t.Fatalf("the child-closed notices of LEGION-209 are %+v, want one naming its open pull request sjawhar/legion#45", closed)
				}
			},
		},
		{
			reader: "openChecksIfMerged",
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
			reader: "recheckMerges",
			open: func(t *testing.T, m mergingIssue) {
				m.on(t, func(ctx context.Context, tx pgx.Tx, _, child record.Issue) error {
					_, err := m.engine.recheckMerges(ctx, tx, child, nil, "the test's judge of its merge")
					return err
				})
				m.assertMerging(t)
			},
			merged: func(t *testing.T, m mergingIssue) {
				m.on(t, func(ctx context.Context, tx pgx.Tx, _, child record.Issue) error {
					_, err := m.engine.recheckMerges(ctx, tx, child, nil, "the test's judge of its merge")
					return err
				})
				m.assertVerifyingOnB(t)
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

func TestMergingFinishesOnlyWhenBothMergingTasksHaveMerged(t *testing.T) {
	t.Parallel()
	m := twoMergeReaderTasks(t)
	if mergingFinished(t, m) {
		t.Fatal("merging finished while task b's pull request was open")
	}
	m.merge(t)
	if !mergingFinished(t, m) {
		t.Fatal("merging stayed unfinished after both tasks' pull requests merged")
	}
}

func TestAParkedRootHandsOverAChildWithAnOpenMergeOfEitherTask(t *testing.T) {
	t.Parallel()
	m := twoMergeReaderTasks(t)
	if got := handedOver(t, m); !slices.Equal(got, []string{"LEGION-209"}) {
		t.Fatalf("handed-over children with b's pull request open = %v, want [LEGION-209]", got)
	}
	m.merge(t)
	if got := handedOver(t, m); len(got) != 0 {
		t.Fatalf("handed-over children after both merges = %v, want none", got)
	}
}

func TestTheBootRecordsTheMergeOfItsOwnTaskWithoutStartingAMerger(t *testing.T) {
	t.Parallel()
	m := twoMergeReaderTasks(t)
	m.merge(t)
	onTask(t, m.pool, m.engine, "LEGION-209", "b", func(ctx context.Context, tx pgx.Tx, s TaskScope) error {
		step, ok := standingStep(s)
		if !ok || step.at != phase.Merging {
			t.Fatalf("task b stands at %+v (found %t), want merging", step, ok)
		}
		agent, err := m.engine.startAgent(ctx, tx, s, step.at)
		if err != nil {
			return err
		}
		if agent != "" {
			t.Errorf("start agent for b's merged pull request = %s, want none", agent)
		}
		return m.engine.recordUpgradedMerge(ctx, tx, s.issue, s.taskID, step)
	})
	writes := stepWrites(t, m.pool, "LEGION-209")
	if !slices.ContainsFunc(writes, func(w record.StepRecord) bool {
		return w.Task == "b" && w.Kind == record.PlaceMerge && w.EndedAt != nil &&
			w.StepPullRequest != nil && w.StepPullRequest.Number == 45
	}) {
		t.Fatalf("step writes = %+v, want the completed merge of task b at pull request #45", writes)
	}
}

func twoMergeReaderTasks(t *testing.T) mergingIssue {
	t.Helper()
	m := mergingTasks(t)
	if _, err := m.pool.Exec(t.Context(), `update plan_tasks set merges = true where issue = 'LEGION-209' and task = 'a'`); err != nil {
		t.Fatal(err)
	}
	return m
}

// openCheckOfMerge opens the child's production checks as the leave of a child does (Engine.leave).
func openCheckOfMerge(ctx context.Context, tx pgx.Tx, e *Engine, child record.Issue) error {
	merges, _, err := e.mergesOfRun(ctx, tx, child, "the leave")
	if err != nil {
		return err
	}
	paths, err := e.checkPathsAtClose(ctx, tx, merges)
	if err != nil {
		return err
	}
	return e.openChecksIfMerged(ctx, tx, child, merges, paths, false)
}

// mergingFinished is whether LEGION-209's merging is finished (PhaseFinished).
func mergingFinished(t *testing.T, m mergingIssue) bool {
	t.Helper()
	var finished bool
	m.on(t, func(ctx context.Context, tx pgx.Tx, _, child record.Issue) (err error) {
		finished, err = PhaseFinished(ctx, m.engine.store, m.engine.RepositoryRenames(), tx, child)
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
		s, err := m.engine.scopeOf(ctx, tx, child, "b")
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
	at := mergingAtOf(t, m, 45, "head-b")
	return at.PullRequest, at.Left
}

// mergingAtOf is what MergingAt reads for LEGION-209's pull request number at head, repositories
// compared without case.
func mergingAtOf(t *testing.T, m mergingIssue, number int, head string) MergeAt {
	t.Helper()
	var at MergeAt
	m.on(t, func(ctx context.Context, tx pgx.Tx, _, _ record.Issue) (err error) {
		at, err = MergingAt(ctx, m.engine.store, tx, "LEGION-209", func(repo string) string { return repo }, strings.EqualFold, number, head)
		return err
	})
	return at
}

// The merge queue's removal of the pull request of a run with no plan rows is left, with its
// reason, and never waited for: such a run stands where its issue's own states put it, never at its
// merge (noPlanScope), whatever phase its record's copy names, so no merger start is owed for it
// to wait on. LEGION-209's record names merging, its run holds no plan rows, and its own pull
// request #43 is open at head-43. The fault it catches is a read that took such a run as merging,
// under which the removal finds no merge run (scopeWithRun attaches none to a scope with no task
// row) and waits, answering no merger and no reason, for good.
func TestAMergeQueueRemovalOfARunWithNoPlanRowsIsLeftNotWaitedFor(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, stepRoot(t, pool, phase.Implementing), phase.Implementing)
	child := stepChildOn(t, pool, "LEGION-209", phase.Merging, func() {})
	seedChildPR(t, pool, record.PullRequestOpen)
	m := mergingIssue{pool: pool, engine: returnEngine()}
	if at := mergingAtOf(t, m, 43, "head-43"); !strings.Contains(at.Left, "not merging") || at.Merger != "" {
		t.Fatalf("the removal of #43 of %s, a run with no plan rows, reads left %q and merger %q; want it left as not merging, with no merger",
			child.Key, at.Left, at.Merger)
	}
}

// Under an owner's plan a linked pull request is the issue's only where a run of that plan names
// it (record.Store.PlanRunPullRequests), as for the holds of its close (setHolds): a linked pull
// request that no run names leaving the merge queue reaches no merger. LEGION-209's owner's plan
// merges task b (mergingTasks), and the issue links #47, open at head-47 on a branch no task holds,
// which no run names. The fault it catches is a read that took any linked pull request as the
// merging task's, under which #47's removal reaches b's merger.
func TestALinkedPullRequestNoRunNamesLeavingTheQueueReachesNoMerger(t *testing.T) {
	t.Parallel()
	m := mergingTasks(t)
	seedPR(t, m.pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-209", Repo: "sjawhar/legion", Number: 47,
		Branch: "feature/elsewhere", HeadSHA: "head-47", Failing: []string{}})
	seedRecord(t, m.pool, func(tx pgx.Tx) error {
		return record.NewStore().ReplacePullRequestLinks(t.Context(), tx, "LEGION-209", []record.PullRequestLink{{Repo: "sjawhar/legion", Number: 47}})
	})
	at := mergingAtOf(t, m, 47, "head-47")
	if at.PullRequest == nil || !at.PullRequest.Linked {
		t.Fatalf("#47 reads %+v, want the issue's linked pull request: the case is not reached", at.PullRequest)
	}
	if !strings.Contains(at.Left, "no run of its owner's plan names") || at.Merger != "" {
		t.Fatalf("the removal of linked #47, which no run names, reads left %q and merger %q; want it left for no run naming it, and no merger",
			at.Left, at.Merger)
	}
}
