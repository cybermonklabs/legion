package admit

import (
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// useDefaultPlanSource marks a custom test line as the default task's integration work.
func useDefaultPlanSource(t *testing.T, pool *pgxpool.Pool, key string, generation uint64) {
	t.Helper()
	updated, err := pool.Exec(t.Context(), "update issue_plans set source = $1 where issue = $2 and generation = $3",
		record.PlanSourceDefault, key, int64(generation))
	if err != nil || updated.RowsAffected() != 1 {
		t.Fatalf("set the default plan source on %s at generation %d: %d rows, %v", key, generation, updated.RowsAffected(), err)
	}
}

func terminalWaitStarts(t *testing.T, pool *pgxpool.Pool, key string) []convergeStart {
	t.Helper()
	return slices.DeleteFunc(convergeStarts(t, pool, key), func(start convergeStart) bool { return start.role == claim.RoleArchitect })
}

func assertTerminalWait(t *testing.T, pool *pgxpool.Pool, key string, owner record.TaskID, since time.Time, children ...string) {
	t.Helper()
	got := issue(t, pool, key)
	if w := got.ChildrenWait; got.Phase != phase.AwaitingChildren || got.Hold != nil || w == nil ||
		w.Start != phase.Retro || w.Owner != owner || !w.Since.Equal(since) || !slices.Equal(w.Children, children) {
		t.Fatalf("%s: phase %s, hold %+v, wait %+v; want task %s of generation %d waiting at its retro since %s for %v",
			key, got.Phase, got.Hold, w, owner, owner.Generation(), since, children)
	}
	if starts := terminalWaitStarts(t, pool, key); len(starts) != 0 {
		t.Fatalf("%s queued worker starts while it waits: %+v", key, starts)
	}
}

func seedTerminalRetroWait(t *testing.T, pool *pgxpool.Pool, key string, children ...string) time.Time {
	t.Helper()
	since := fixedNow.Add(-2 * time.Hour)
	spSeedParent(t, pool, key, phase.AwaitingChildren, false, func(parent *record.Issue) {
		// A terminal wait does not mark an issue-wide rewind.
		parent.ChildrenWait = &record.ChildrenWait{Start: phase.Retro, Since: since, Children: children}
	})
	return since
}

// A child outside the daemon's issue records can still hold the default task's
// integration start. Closing it changes only the Dispatch mirror.
func TestAParentHeldForAChildNeverReleasedStartsItsRetroWhenDispatchClosesIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	since := seedTerminalRetroWait(t, pool, spParent, spChild)
	seedPullRequest(t, pool, spParent, 43, record.PullRequestOpen)
	seedMirrorChild(t, pool, spChild, "backlog", spParent)
	owner := assertDefaultTerminalOwner(t, pool, spParent)

	spPass(t, pool, admission)
	spPass(t, pool, admission)
	assertTerminalWait(t, pool, spParent, owner, since, spChild)
	spMirror(t, pool, spChild, "done", spParent, 2)
	assertTerminalActivationOnce(t, pool, admission, spParent)
}

func TestAdmissionRefreshesTheChildrenOfTheSameTerminalWait(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 2)
	const second = "LEGION-302"
	since := seedTerminalRetroWait(t, pool, spParent, spChild)
	seedPullRequest(t, pool, spParent, 43, record.PullRequestOpen)
	seedMirrorChild(t, pool, spChild, "backlog", spParent)
	owner := assertDefaultTerminalOwner(t, pool, spParent)
	spPass(t, pool, admission)
	assertTerminalWait(t, pool, spParent, owner, since, spChild)

	seedMirrorChild(t, pool, second, "todo", spParent)
	spPass(t, pool, admission)
	assertTerminalWait(t, pool, spParent, owner, since, spChild, second)
	spMirror(t, pool, spChild, "done", spParent, 2)
	spPass(t, pool, admission)
	assertTerminalWait(t, pool, spParent, owner, since, spChild, second)
	spMirror(t, pool, second, "done", spParent, 2)
	assertTerminalActivationOnce(t, pool, admission, spParent)
}

func assertDefaultTerminalOwner(t *testing.T, pool *pgxpool.Pool, key string) record.TaskID {
	t.Helper()
	got := issue(t, pool, key)
	if w := got.ChildrenWait; w == nil || w.Owner.String() != "default" || w.Owner.Generation() != got.Generation {
		t.Fatalf("%s has wait %+v; want the default task of generation %d", key, w, got.Generation)
	}
	return got.ChildrenWait.Owner
}

func assertTerminalActivationOnce(t *testing.T, pool *pgxpool.Pool, admission *Admission, key string) {
	t.Helper()
	spPass(t, pool, admission)
	if got := issue(t, pool, key); got.Phase != phase.Retro || got.ChildrenWait != nil || got.Hold != nil || got.Generation != 1 {
		t.Fatalf("%s after the child closed: phase %s, hold %+v, wait %+v, generation %d; want the original task in retro",
			key, got.Phase, got.Hold, got.ChildrenWait, got.Generation)
	}
	starts := terminalWaitStarts(t, pool, key)
	run := entryRun(t, pool, key, claim.RoleImplementer)
	if len(starts) != 1 || starts[0].role != claim.RoleImplementer || starts[0].task == "" || starts[0].entry <= 0 ||
		starts[0].entry != run.Entry.Entry || run.Ref.Kind() != record.PlaceRetro || run.Ref.Task().String() != "default" {
		t.Fatalf("worker starts %+v and run %+v; want the one rendered start of the default task's retro", starts, run)
	}
	spPass(t, pool, admission)
	if again := terminalWaitStarts(t, pool, key); !slices.Equal(starts, again) {
		t.Fatalf("second pass changed worker starts: before %+v, after %+v", starts, again)
	}
}
