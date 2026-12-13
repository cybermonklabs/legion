package daemon

import (
	"context"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// censusLines collects the census line of each fact the process commits (store.UseCensusLines)
// until the test ends.
func censusLines(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var lines []string
	t.Cleanup(store.UseCensusLines(func(line string) {
		mu.Lock()
		defer mu.Unlock()
		lines = append(lines, line)
	}))
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(lines)
	}
}

// An approving review owes its issue's slot where its issue stands in reviewing: the move out of
// reviewing binds the slot past the review (record.SlotRule.BindsPastReview, the daemon's own
// rule), and admission restores it in the same fact (admit's SettleFact, restoreOwedSlots), an
// admission grant that reads the project's live issues and writes its slots, which R2 runs
// exclusive. So the approval reads, before it takes any lock, whether its issue stands in
// reviewing (treelock.ForApproval). Where it does, it begins exclusive, its census line naming why
// (treelock.SlotOwed), as Verification v34 lets a PullRequestReview begin exclusive for that
// reason alone; where it does not, it begins shared on its pull request's tree with no such reason
// (Verification v35). So the approval of a pull request whose issue stands in reviewing takes the
// exclusive barrier on its only take, falls back nowhere, and its census line says slot_owed; the
// approval of one whose issue stands in implementing takes that issue's tree, falls back nowhere,
// and its census line names no reason. The controls: the pull request's tree for every approval
// fails the first case's takes; the owed-slot reason for every approval fails the second's takes
// and census line.
func TestAnApprovalThatOwesASlotRunsExclusiveFromItsFirstTake(t *testing.T) {
	// Not parallel: treelock.UseHooks and the default logger are the process's.
	const reviewing, implementing = "CAPTURE-1", "CAPTURE-2"
	pool := isolatedOutboxPool(t)
	w := guardRuntime(t, pool)
	for _, tree := range []string{reviewing, implementing} {
		seedLiveTree(t, pool, tree)
		seedTickMirror(t, pool, tree, "in_progress", 1)
	}
	seedMergeTreePullRequest(t, pool, reviewing, 1, "main", "open", "")
	seedMergeTreePullRequest(t, pool, implementing, 2, "main", "open", "")
	for key, at := range map[string]string{reviewing: "reviewing", implementing: "implementing"} {
		if _, err := pool.Exec(context.Background(), `update issues set phase = $2 where key = $1`, key, at); err != nil {
			t.Fatalf("move %s to %s: %v", key, at, err)
		}
	}
	takes := &takeRecord{}
	useTakeHolds(t, takes.hook)
	fallbacks := fallbackLines(t)
	lines := censusLines(t)
	approve := func(name string, number int, issue string) []string {
		t.Helper()
		before := len(fallbacks())
		review := intake.PullRequestReview{Repo: "acme/widgets", Number: number, ID: int64(number), SubmittedAt: time.Now().UTC(),
			State: "approved", CommitID: "aaaa" + issue, HeadSHA: "aaaa" + issue, Author: "legion-reviewer[bot]"}
		if _, err := intake.ApplyFact(markHold(context.Background(), name), w.pool, "github", name, review, w.handlers...); err != nil {
			// The handlers' answer to this fixture is not judged: the test judges the scope.
			t.Logf("%s: the handlers answered %v (not judged)", name, err)
		}
		return fallbacks()[before:]
	}
	if got := approve("approval-reviewing", 1, reviewing); len(got) != 0 {
		t.Errorf("the approval of %s's pull request, its issue in reviewing, fell back %v, want none: it begins exclusive", reviewing, got)
	}
	if got := takes.of("approval-reviewing"); !slices.Equal(got, []string{"exclusive []"}) {
		t.Errorf("the approval of %s's pull request, its issue in reviewing, took %v, want the exclusive barrier alone", reviewing, got)
	}
	if got := approve("approval-implementing", 2, implementing); len(got) != 0 {
		t.Errorf("the approval of %s's pull request, its issue in implementing, fell back %v, want none", implementing, got)
	}
	if got := takes.of("approval-implementing"); !slices.Equal(got, []string{"trees [" + implementing + "]"}) {
		t.Errorf("the approval of %s's pull request, its issue in implementing, took %v, want its tree's key alone", implementing, got)
	}
	want := []string{"PullRequestReview\texclusive\t-\tslot_owed", "PullRequestReview\tshared\t-\t-"}
	if got := lines(); !slices.Equal(got, want) {
		t.Errorf("the approvals' census lines are %q, want %q: the reviewing approval begins exclusive for its owed slot, the other shared with no reason", got, want)
	}
}

// The read before the take is a hint (INFRA-6726's architect,
// dispatch://INFRA-9065/comment/7942f69a-04c3-4723-ae43-64c0efc56337): once the approval holds its
// pull request's tree, it reads again whether the issue stands in reviewing, and where a fact that
// committed between the two reads moved it there, it ends its shared attempt with no write
// (treelock.ErrConditionFailed) and runs again exclusive. The interleaving is forced: a write of
// the issue's tree, on a pool of its own, moves the issue to reviewing and is held after its take;
// the approval reads the issue in implementing and waits on the tree's key (pg_locks); the held
// write commits; the approval then takes the key, finds the issue in reviewing, and runs again
// exclusive. Its takes are the tree's key and then the exclusive barrier, with one condition
// fallback. The control drops the read under the key: the approval goes on under its tree with its
// issue in reviewing, and the test fails on its fallback and its takes.
func TestAnApprovalReadsItsConditionAgainUnderItsTreesKey(t *testing.T) {
	// Not parallel: treelock.UseHooks and the default logger are the process's.
	const tree = "CAPTURE-1"
	pool := isolatedOutboxPool(t)
	w := guardRuntime(t, pool)
	seedLiveTree(t, pool, tree)
	seedTickMirror(t, pool, tree, "in_progress", 1)
	seedMergeTreePullRequest(t, pool, tree, 1, "main", "open", "")
	if _, err := pool.Exec(context.Background(), `update issues set phase = 'implementing' where key = $1`, tree); err != nil {
		t.Fatalf("move %s to implementing: %v", tree, err)
	}
	takes := &takeRecord{}
	moving := newTreesTakeHold(marked("mover"))
	useTakeHolds(t, takes.hook, moving)
	fallbacks := fallbackLines(t)
	lines := censusLines(t)
	moved := make(chan error, 1)
	go func() {
		moved <- store.TransactScoped(markHold(context.Background(), "mover"), secondPool(t, pool, w.pool.Project()), "move to reviewing",
			treelock.ForIssues(tree), func(ctx context.Context, tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `update issues set phase = 'reviewing' where key = $1`, tree)
				return err
			})
	}()
	moving.await(t, "the move to reviewing")
	approved := make(chan error, 1)
	go func() {
		review := intake.PullRequestReview{Repo: "acme/widgets", Number: 1, ID: 1, SubmittedAt: time.Now().UTC(),
			State: "approved", CommitID: "aaaa" + tree, HeadSHA: "aaaa" + tree, Author: "legion-reviewer[bot]"}
		_, err := intake.ApplyFact(markHold(context.Background(), "approval"), w.pool, "github", "approval-stale", review, w.handlers...)
		approved <- err
	}()
	testwait.Eventually(t, "the approval to wait on the tree's key", func() bool {
		var waits bool
		if err := pool.QueryRow(context.Background(), `select exists (select 1 from pg_locks where not granted and locktype = 'advisory'
			and classid = 1208003)`).Scan(&waits); err != nil {
			t.Fatalf("read the tree keys' waiters: %v", err)
		}
		return waits
	})
	moving.let()
	if err := receive(t, "the move to reviewing", moved); err != nil {
		t.Fatalf("the move to reviewing: %v", err)
	}
	if err := receive(t, "the approval", approved); err != nil {
		t.Logf("the approval: the handlers answered %v (not judged)", err)
	}
	if got := fallbacks(); !slices.Equal(got, []string{"intake.PullRequestReview (condition)"}) {
		t.Errorf("the approval fell back %v, want one condition fallback: its issue entered reviewing before its take", got)
	}
	if got := takes.of("approval"); !slices.Equal(got, []string{"trees [" + tree + "]", "exclusive []"}) {
		t.Errorf("the approval took %v, want its tree's key, then the exclusive barrier", got)
	}
	want := []string{"PullRequestReview\tshared\tcondition\t-"}
	if got := lines(); !slices.Equal(got, want) {
		t.Errorf("the approval's census line is %q, want %q: it began shared and fell back on its read under the key", got, want)
	}
}
