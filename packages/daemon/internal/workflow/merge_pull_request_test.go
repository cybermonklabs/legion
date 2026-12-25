package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

type mergingIssue struct {
	pool   *pgxpool.Pool
	engine *Engine
	b      record.PullRequest
}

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

func (m *mergingIssue) merge(t *testing.T) {
	t.Helper()
	m.b.State, m.b.MergeSHA = record.PullRequestMerged, "merge-45"
	seedPR(t, m.pool, m.b)
}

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

func (m mergingIssue) assertVerifyingOnB(t *testing.T) {
	t.Helper()
	if got := issueAt(t, m.pool, "LEGION-209"); got != phase.Verifying {
		t.Fatalf("LEGION-209 stands in %s once #45 merged, want verifying", got)
	}
	assertTask(t, tasksOf(t, m.pool, m.engine, "LEGION-209"), "b", record.TaskDone, record.TaskPlace{Kind: record.PlaceMerge})
	if merge := storedIssue(t, m.pool, "LEGION-209").Merge; merge.Number != 45 || merge.SHA != "merge-45" {
		t.Fatalf("the merge snapshot of LEGION-209 = %+v, want #45 at merge-45, the merging task's pull request", merge)
	}
	if check := productionCheck(t, m.pool, "LEGION-209"); check != nil {
		t.Fatalf("LEGION-209 has the production check %+v at its entry into verifying, want none before a read", check)
	}
}

func TestSeveralMergesKeepAVerifyingTaskWhenTheNewestMergeIsLinked(t *testing.T) {
	t.Parallel()
	m := mergingTasks(t)
	m.merge(t)
	m.on(t, func(ctx context.Context, tx pgx.Tx, _, child record.Issue) error {
		if _, err := tx.Exec(ctx, `update plan_tasks set merges = true, state = 'done', running_kind = 'merge', position = 0
			where issue = $1 and generation = $2`, child.Key, int64(child.Generation)); err != nil {
			return err
		}
		child.Phase, child.OwnState = phase.Verifying, record.IssueVerifying
		child.Merge = record.Merge{Repo: "acme/deploy", Number: 6691, SHA: "merge-deploy"}
		scope, err := m.engine.verifyingScope(ctx, tx, child)
		if err != nil {
			return err
		}
		if scope.at() != phase.Verifying || scope.walk.Place.Kind != record.PlaceMerge {
			t.Fatalf("the linked snapshot left no task at verifying: %s at %+v", scope.at(), scope.walk.Place)
		}
		return nil
	})
}

func TestAnEarlyPullRequestMergeFinishesOnlyItsTask(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	root := stepRoot(t, pool, phase.Merging)
	merge := record.TaskPlace{Kind: record.PlaceMerge}
	seedTasks(t, pool, root.Key, root.Generation,
		planTask{id: "a", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: merge},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer-2"}, state: record.TaskRunning, place: stepPlace(1)})
	branch := claim.IssueBranch(root.Key)
	seedTaskBranch(t, pool, root.Key, "a", branch)
	seedTaskBranch(t, pool, root.Key, "b", branch+".b")
	seedPR(t, pool, record.PullRequest{Issue: root.Key, Repo: root.GitHubRepo, Branch: branch + ".b", Base: root.DefaultBranch,
		State: record.PullRequestOpen, Number: 45, HeadSHA: "head-b", Failing: []string{}})
	if _, err := pool.Exec(t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
		values ($1, $2, $3, 'admission')`, root.Project, root.Key, stepClock.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	engine := noCheckEngine()
	merged := ownMergedFact()
	merged.MergedAt = stepClock
	result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "api", "merged-a", merged, engine, admissionStub{})
	if err != nil {
		t.Fatal(err)
	}
	mustTake(t, "early merge", result)
	tasks := tasksOf(t, pool, engine, root.Key)
	assertTask(t, tasks, "a", record.TaskDone, merge)
	assertTask(t, tasks, "b", record.TaskRunning, stepPlace(1))
	if got := storedIssue(t, pool, root.Key); got.Phase == phase.Verifying || got.Status == record.DoneStatus {
		t.Fatalf("the issue moved to %s (%s) while task b still ran", got.Phase, got.Status)
	}
	if reads := issueOutboxOf(t, pool, root.Key, string(record.OutboxKindCloseRead)); len(reads) != 0 {
		t.Fatalf("the early merge requested issue close reads while task b still ran: %v", reads)
	}
	var delivered *time.Time
	var number *int
	if err := pool.QueryRow(t.Context(), `select delivered_at, delivery_pr_number from flow_runs where project = $1 and issue = $2`,
		root.Project, root.Key).Scan(&delivered, &number); err != nil {
		t.Fatal(err)
	}
	if delivered == nil || delivered.IsZero() || number == nil || *number != merged.Number {
		t.Fatalf("delivery time = %v, pull request = %v; want task a's merge #%d", delivered, number, merged.Number)
	}
}

func TestTheMergeOfAnIssueIsItsMergingTasksPullRequest(t *testing.T) {
	t.Parallel()

	for _, row := range []struct {
		reader       string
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
			reader: "closeAwaitingMerge",
			open: func(t *testing.T, m mergingIssue) {
				m.on(t, func(ctx context.Context, tx pgx.Tx, _, child record.Issue) error {
					_, err := m.engine.closeAwaitingMerge(ctx, tx, child, nil, "the test's judge of its merge")
					return err
				})
				m.assertMerging(t)
			},
			merged: func(t *testing.T, m mergingIssue) {
				m.on(t, func(ctx context.Context, tx pgx.Tx, _, child record.Issue) error {
					_, err := m.engine.closeAwaitingMerge(ctx, tx, child, nil, "the test's judge of its merge")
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

func TestAParkedRootHandsOverAChildWithAWorkingMergerBesideAnImplementer(t *testing.T) {
	t.Parallel()
	m := mergingTasks(t)
	child := storedIssue(t, m.pool, "LEGION-209")
	seedRecord(t, m.pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, child.Key, child.Generation, "a"), stepPlace(1), record.TaskRunning)
	})
	standAsRows(t, m.pool, child.Key)
	if got := issueAt(t, m.pool, child.Key); got != phase.Implementing {
		t.Fatalf("premise: the child stands in %s, want implementing while b merges", got)
	}
	if handed := handedOver(t, m); !slices.Equal(handed, []string{child.Key}) {
		t.Fatalf("a parked root hands over %v while b's #45 is open, want %s", handed, child.Key)
	}
	m.merge(t)
	if handed := handedOver(t, m); len(handed) != 0 {
		t.Fatalf("a parked root hands over %v after #45 merged with no close hold, want none", handed)
	}
}

func openCheckOfMerge(ctx context.Context, tx pgx.Tx, e *Engine, child record.Issue) error {
	merges, _, err := e.mergesOfRun(ctx, tx, child, "the leave")
	if err != nil {
		return err
	}
	return e.openChecksIfMerged(ctx, tx, child, merges, false)
}

func mergingFinished(t *testing.T, m mergingIssue) bool {
	t.Helper()
	var finished bool
	m.on(t, func(ctx context.Context, tx pgx.Tx, _, child record.Issue) (err error) {
		finished, err = PhaseFinished(ctx, m.engine.store, m.engine.RepositoryRenames(), tx, child)
		return err
	})
	return finished
}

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

func mergeLands(t *testing.T, m mergingIssue) bool {
	t.Helper()
	var lands bool
	m.on(t, func(ctx context.Context, tx pgx.Tx, root, child record.Issue) (err error) {
		lands, err = m.engine.mergeCanLand(ctx, tx, &factRuns{closed: map[string]bool{root.Tree: true}}, child, root)
		return err
	})
	return lands
}

func mergingAt(t *testing.T, m mergingIssue) (*record.PullRequest, string) {
	t.Helper()
	var at MergeAt
	m.on(t, func(ctx context.Context, tx pgx.Tx, _, _ record.Issue) (err error) {
		at, err = MergingAt(ctx, m.engine.store, tx, "LEGION-209", func(repo string) string { return repo }, 45, "head-b")
		return err
	})
	return at.PullRequest, at.Left
}
