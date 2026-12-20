package workflow

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// legacyMergeHeld leaves key as an earlier release held a parent for its children at its merge,
// on the line of the retro beside the merge: its task at its merge, held for its children, the
// issue held from merging, and the run's retro not opened yet, since that release's hold held the
// merge and the retro beside it together. Store migration 20261219223719_children_holds leaves such
// rows as they stand for the boot. It answers the outbox mark taken then.
func legacyMergeHeld(t *testing.T, r *retroRig, key string) int64 {
	t.Helper()
	r.root(t, phase.Admitted)
	r.runTo(t, key, phase.Accepting)
	if w := walkOf(t, r.pool, r.engine, key); !w.RetroBesideMerge {
		t.Fatalf("the walk of %s = %v, want the retro beside the merge, which the legacy row stood on", key, w.Line)
	}
	return heldForChildrenAtMerge(t, r.pool, r.engine, key)
}

// legacyMergeHeldOnTodaysLine is legacyMergeHeld on today's line, where the retro runs before the
// merge and has ended: key seeded at merging on its open pull request (seedAt), then held for its
// children there. It answers the outbox mark taken then.
func legacyMergeHeldOnTodaysLine(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) int64 {
	t.Helper()
	root := stepRoot(t, pool, phase.Admitted)
	seedAt(t, pool, root, phase.Merging)
	return heldForChildrenAtMerge(t, pool, engine, key)
}

// heldForChildrenAtMerge writes key's task held for its children at its merge, and the issue held
// from merging, as the release before this one wrote such a hold, and answers the outbox mark. That
// release held the task when its last step passed, which ended that step's run, and before any
// merger started, so every run the seed left open is ended, as the workflow core's own conversion rig
// ends the merger's.
func heldForChildrenAtMerge(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) int64 {
	t.Helper()
	exec := func(query string) {
		t.Helper()
		if _, err := pool.Exec(t.Context(), query, key); err != nil {
			t.Fatalf("leave %s as the release before held it: %v", key, err)
		}
	}
	exec(`update plan_tasks set state = 'held', hold_reason = 'children', running_kind = 'merge', position = 0,
		step_wait = '', step_wait_since = null, agent_wait_effect = 0
		where issue = $1 and generation = (select generation from issues where key = $1)`)
	exec(`update issues set phase = 'held', held_from = 'merging', hold_reason = 'children' where key = $1`)
	exec(`update step_starts set run = 'ended' where issue = $1 and run = 'open'`)
	if task := taskOf(t, pool, engine, key); task.State != record.TaskHeld || task.Place.Kind != record.PlaceMerge {
		t.Fatalf("premise: the task of %s = %s at %+v, want held at its merge", key, task.State, task.Place)
	}
	releasedLoadsConvertible(t, pool, engine, key)
	return lastOutboxID(t, pool)
}

// releasedLoadsConvertible fails the test unless key's legacy task, released running in a
// transaction rolled back after, loads in the workflow core running at its merge, waiting for
// nothing, with nothing owed and no run open there, and its merger's agent free: the state the
// core's conversion enters the merge from (workflow's convertsLegacyMerge, enter). Without it a
// declined conversion would read as a fence.
func releasedLoadsConvertible(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) {
	t.Helper()
	errRolledBack := errors.New("rolled back")
	err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), `update plan_tasks set state = 'running', hold_reason = ''
			where issue = $1 and state = 'held' and hold_reason = 'children'`, key); err != nil {
			return err
		}
		s, err := loadCoreState(t.Context(), tx, engine, key)
		if err != nil {
			return err
		}
		if len(s.Tasks) != 1 {
			t.Fatalf("premise: the released %s loads tasks %+v, want one", key, s.Tasks)
		}
		task := s.Tasks[0]
		if task.State != coreworkflow.TaskRunning || task.Wait != "" || task.At < 1 || task.At > int64(len(task.Line)) ||
			task.Line[task.At-1].Phase != coreworkflow.Merging {
			t.Fatalf("premise: the released %s loads task %+v, want it running at its merge, waiting for nothing", key, task)
		}
		for _, o := range s.Owed {
			if o.Task == task.ID && o.Place == task.At {
				t.Fatalf("premise: the released %s owes %+v at its merge already", key, o)
			}
		}
		for _, run := range s.OpenRuns {
			if run.Task == task.ID && run.Place == task.At && run.Generation == s.Generation {
				t.Fatalf("premise: the released %s holds the merge's run %+v open already; its runs: %s", key, run, runsOf(t, tx, key))
			}
		}
		for _, occupant := range s.RunningAgents {
			if occupant.Task != task.ID && occupant.Agent == task.Line[task.At-1].Agent {
				t.Fatalf("premise: the merger's agent of %s is busy with %+v", key, occupant)
			}
		}
		return errRolledBack
	})
	if !errors.Is(err, errRolledBack) {
		t.Fatalf("premise: load the released %s: %v", key, err)
	}
}

// runsOf is every run of key's places in tx, one line each, for a premise's failure.
func runsOf(t *testing.T, tx pgx.Tx, key string) string {
	t.Helper()
	rows, err := tx.Query(t.Context(), `select format('%s/%s/%s/%s starts %s run %s role %s claim %s entry %s',
		generation, task, kind, place, starts, run, role, claim, entry) from step_starts where issue = $1 order by generation, task, kind, place, starts`, key)
	if err != nil {
		return err.Error()
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return err.Error()
	}
	return strings.Join(lines, "; ")
}

// mergersAndRetros is how many merger starts of key's merge and retro starts of its run the outbox
// holds since mark.
func mergersAndRetros(t *testing.T, pool *pgxpool.Pool, key string, mark int64) (mergers, retros int) {
	t.Helper()
	for _, start := range supervisesSince(t, pool, key, mark) {
		switch {
		case start.Op != "start":
		case start.Role == claim.RoleMerger && start.Phase == phase.Merging:
			mergers++
		case start.Role == claim.RoleImplementer && start.RetroRun != 0:
			retros++
		}
	}
	return mergers, retros
}

// The boot converts a parent an earlier release held for its children at its merge: the task runs
// at its merge again, the issue stands in merging, the merger starts once and the retro beside the
// merge opens once, as the live move into the merge starts both (startMove). A second boot changes
// nothing: the row is no longer held, and the merger's start is owed.
//
// The fault it catches is a boot that leaves the row as it stands: no merger and no retro ever start
// (its control: the boot of a release without the conversion, the seeded deploy's red baseline).
func TestTheBootConvertsAMergeHeldForChildrenOnce(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	mark := legacyMergeHeld(t, r, key)

	applyRefusingNothing(t, r.pool, r.engine, intake.DaemonBooted{Boot: 1})

	assertWalksAt(t, r.pool, r.engine, key, phase.Merging, record.TaskPlace{Kind: record.PlaceMerge})
	if issue := issueOf(t, r.pool, r.engine, key); issue.Phase != phase.Merging || issue.Hold != nil {
		t.Fatalf("%s after the boot stands in %s with hold %+v, want merging with no hold", key, issue.Phase, issue.Hold)
	}
	if mergers, retros := mergersAndRetros(t, r.pool, key, mark); mergers != 1 || retros != 1 {
		t.Fatalf("the boot started %d mergers and %d retros of %s, want one of each", mergers, retros, key)
	}

	applyRefusingNothing(t, r.pool, r.engine, intake.DaemonBooted{Boot: 2})
	if mergers, retros := mergersAndRetros(t, r.pool, key, mark); mergers != 1 || retros != 1 {
		t.Fatalf("after a second boot %s holds %d merger and %d retro starts, want still one of each", key, mergers, retros)
	}
}

// On today's line, whose retro ran before the merge and ended, the boot converts a merge held for
// children: the task runs at its merge again, the merger starts once and no retro opens; a second
// boot starts nothing more. It is also the control for TestTheBootLeavesALegacyMergeItMustNotConvert,
// whose rows are this seed fenced.
func TestTheBootConvertsAMergeHeldForChildrenOnTodaysLine(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := migratedPool(t)
	engine := returnEngine()
	mark := legacyMergeHeldOnTodaysLine(t, pool, engine, key)

	applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})

	if issue := issueOf(t, pool, engine, key); issue.Phase != phase.Merging || issue.Hold != nil {
		t.Fatalf("%s after the boot stands in %s with hold %+v, want merging with no hold", key, issue.Phase, issue.Hold)
	}
	if mergers, retros := mergersAndRetros(t, pool, key, mark); mergers != 1 || retros != 0 {
		t.Fatalf("the boot started %d mergers and %d retros of %s, want one merger and no retro", mergers, retros, key)
	}
	applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 2})
	if mergers, retros := mergersAndRetros(t, pool, key, mark); mergers != 1 || retros != 0 {
		t.Fatalf("after a second boot %s holds %d merger and %d retro starts, want one merger still", key, mergers, retros)
	}
}

// errCrash is the failure a crashing handler answers, after the boot's own writes and before the
// fact commits: the daemon died there.
var errCrash = errors.New("the daemon died before the boot committed")

type crashAfter struct{}

func (crashAfter) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, errCrash
}

// A boot that dies before it commits leaves the legacy row held, with nothing started: the release,
// the merger's owe and the retro are one transaction. The next boot converts it once.
func TestABootThatDiesBeforeItCommitsConvertsNothingAndTheNextConvertsOnce(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	r := newRetroRig(t)
	mark := legacyMergeHeld(t, r, key)

	bootBefore(t, r.pool, r.engine)
	if _, err := intake.ApplyFact(context.Background(), countedFixturePool(r.pool), "api", "boot-dies", intake.DaemonBooted{Boot: 1},
		r.engine, crashAfter{}); !errors.Is(err, errCrash) {
		t.Fatalf("the dying boot answered %v, want %v", err, errCrash)
	}
	if task := taskOf(t, r.pool, r.engine, key); task.State != record.TaskHeld || task.HoldReason != record.HoldReason("children") {
		t.Fatalf("after the boot that died the task of %s = %s (%q), want still held for its children", key, task.State, task.HoldReason)
	}
	if mergers, retros := mergersAndRetros(t, r.pool, key, mark); mergers != 0 || retros != 0 {
		t.Fatalf("the boot that died left %d merger and %d retro starts of %s, want none", mergers, retros, key)
	}

	applyRefusingNothing(t, r.pool, r.engine, intake.DaemonBooted{Boot: 2})
	if mergers, retros := mergersAndRetros(t, r.pool, key, mark); mergers != 1 || retros != 1 {
		t.Fatalf("the next boot started %d mergers and %d retros of %s, want one of each", mergers, retros, key)
	}
}

// A legacy row the boot must not convert stays held as it stood, and the boot goes on: the row of a
// generation the issue has left (a stale generation), and the row of a tree that lingers, as a tree
// whose root a person parked does. Each stays held, read as a stop of unknown cause, and a
// re-admission of the tree releases it (ReleaseHeldTasks). Its control is the same seed unfenced,
// which the boot converts (TestTheBootConvertsAMergeHeldForChildrenOnTodaysLine).
func TestTheBootLeavesALegacyMergeItMustNotConvert(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, fence string
	}{
		{name: "a generation the issue left", fence: `update issues set generation = generation + 1 where key = $1`},
		{name: "a tree that lingers", fence: `update issues set linger_until = now() + interval '1 hour' where key = $1`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const key = "LEGION-208"
			pool := migratedPool(t)
			engine := returnEngine()
			mark := legacyMergeHeldOnTodaysLine(t, pool, engine, key)
			if _, err := pool.Exec(t.Context(), tc.fence, key); err != nil {
				t.Fatalf("fence the row of %s: %v", key, err)
			}

			applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: 1})

			held := 0
			if err := pool.QueryRow(t.Context(), `select count(*) from plan_tasks where issue = $1
				and state = 'held' and hold_reason = 'children' and running_kind = 'merge'`, key).Scan(&held); err != nil {
				t.Fatal(err)
			}
			if held != 1 {
				t.Fatalf("the legacy rows of %s after the boot = %d, want the one it must not convert, still held", key, held)
			}
			if mergers, retros := mergersAndRetros(t, pool, key, mark); mergers != 0 || retros != 0 {
				t.Fatalf("the boot started %d mergers and %d retros of %s, want none", mergers, retros, key)
			}
		})
	}
}

// legacyRowsHeld is how many of key's tasks stand held for their children at their merge.
func legacyRowsHeld(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	held := 0
	if err := pool.QueryRow(t.Context(), `select count(*) from plan_tasks where issue = $1
		and state = 'held' and hold_reason = 'children' and running_kind = 'merge'`, key).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

// A boot that meets a legacy row the workflow core declines to convert goes on: that row is rolled
// back to its savepoint and stays held, and a good row of another tree beside it converts in the same
// boot, its merger started once. A second boot leaves both as they stand. The bad row is a merge held
// for children whose merger's run is still open, which the core does not enter again
// (convertsLegacyMerge).
//
// The fault it catches is a decline or a failure that ends the boot, or rolls back the good row's
// conversion with it.
func TestABootConvertsTheGoodLegacyMergeBesideOneTheCoreDeclines(t *testing.T) {
	t.Parallel()
	const good, bad = "LEGION-208", "LEGION-209"
	pool := migratedPool(t)
	engine := returnEngine()
	mark := legacyMergeHeldOnTodaysLine(t, pool, engine, good)

	root := record.Issue{Key: bad, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: bad,
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 1}
	seedIssue(t, pool, root)
	seedTreeLifecycle(t, pool, bad)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: bad, Repo: "sjawhar/legion", Number: 43,
		Branch: claim.IssueBranch(bad), HeadSHA: "head", Failing: []string{}})
	seedAt(t, pool, root, phase.Merging)
	for _, query := range []string{
		`update plan_tasks set state = 'held', hold_reason = 'children', running_kind = 'merge', position = 0,
			step_wait = '', step_wait_since = null, agent_wait_effect = 0 where issue = $1`,
		`update issues set phase = 'held', held_from = 'merging', hold_reason = 'children' where key = $1`,
	} {
		if _, err := pool.Exec(t.Context(), query, bad); err != nil {
			t.Fatalf("leave %s held for its children at its merge: %v", bad, err)
		}
	}
	var open int
	if err := pool.QueryRow(t.Context(), `select count(*) from step_starts where issue = $1 and run = 'open' and kind = 'merge'`, bad).Scan(&open); err != nil || open == 0 {
		t.Fatalf("premise: %s holds %d open merge runs (%v), want its merger's run open, which the core declines", bad, open, err)
	}
	badMark := lastOutboxID(t, pool)

	for boot := int64(1); boot <= 2; boot++ {
		applyRefusingNothing(t, pool, engine, intake.DaemonBooted{Boot: boot})
		if held := legacyRowsHeld(t, pool, good); held != 0 {
			t.Fatalf("after boot %d %s holds %d legacy rows, want its one converted", boot, good, held)
		}
		if mergers, _ := mergersAndRetros(t, pool, good, mark); mergers != 1 {
			t.Fatalf("after boot %d %s holds %d merger starts, want one", boot, good, mergers)
		}
		if held := legacyRowsHeld(t, pool, bad); held != 1 {
			t.Fatalf("after boot %d %s holds %d legacy rows, want its one, declined, still held", boot, bad, held)
		}
		if mergers, retros := mergersAndRetros(t, pool, bad, badMark); mergers != 0 || retros != 0 {
			t.Fatalf("after boot %d %s holds %d merger and %d retro starts, want none", boot, bad, mergers, retros)
		}
	}
}

// A retry of a merge an earlier release held for its children, before a boot converts it, is
// refused TASK_STOPPED naming the boot that starts its merger again, and changes nothing: the row
// stays held for the conversion and no merger starts. The plan's way of starting a stopped task
// again, a later version of the plan, is no way of starting this one.
func TestARetryOfAnUnconvertedLegacyMergeIsRefusedNamingTheBoot(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := returnEngine()
	const key = "LEGION-208"
	mark := legacyMergeHeldOnTodaysLine(t, pool, engine, key)

	result := applyFacts(t, pool, engine)("retry-legacy-merge", intake.RetryOrEscalate{Issue: key, Decision: intake.RetryDecision, Reason: "try again"})

	want := "task default of LEGION-208 is a merge an earlier release held for its children; the daemon's next boot starts its merger again. This retry changed nothing."
	if result.Refusal == nil || result.Refusal.Code != "TASK_STOPPED" || result.Refusal.Message != want {
		t.Fatalf("the retry of the unconverted legacy merge = %+v, want TASK_STOPPED %q", result.Refusal, want)
	}
	if held := legacyRowsHeld(t, pool, key); held != 1 {
		t.Fatalf("after the refused retry %s holds %d legacy rows, want its one, held for the boot", key, held)
	}
	if mergers, retros := mergersAndRetros(t, pool, key, mark); mergers != 0 || retros != 0 {
		t.Fatalf("the refused retry started %d mergers and %d retros of %s, want none", mergers, retros, key)
	}
}
