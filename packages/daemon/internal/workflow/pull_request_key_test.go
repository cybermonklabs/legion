package workflow

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// sharedBranch is LEGION-208's own branch, from which the tests of two pull requests of one branch
// open both, and secondBase is the base the second of them is opened onto.
const (
	sharedBranch = "legion/LEGION-208"
	secondBase   = "legion/LEGION-208-ci-base"
)

// rowStands is what a test holds of one pull request's row: its state, the base it merges into,
// its head, and the merge commit of a merged one.
type rowStands struct {
	state             record.PullRequestState
	base, head, merge string
}

func (s rowStands) String() string {
	if s.merge != "" {
		return fmt.Sprintf("%s onto %s at %s, merged as %s", s.state, s.base, s.head, s.merge)
	}
	return fmt.Sprintf("%s onto %s at %s", s.state, s.base, s.head)
}

func rowStandsOf(pr record.PullRequest) rowStands {
	return rowStands{state: pr.State, base: pr.Base, head: pr.HeadSHA, merge: pr.MergeSHA}
}

func assertRowsStand(t *testing.T, pool *pgxpool.Pool, after string, want map[int]rowStands) {
	t.Helper()
	for _, number := range slices.Sorted(maps.Keys(want)) {
		pr := storedPullRequest(t, pool, "sjawhar/legion", number)
		if pr == nil {
			t.Errorf("after %s the record holds no row of #%d; want #%d %s: each pull request of %s is a row of its own, which no other pull request's write replaces",
				after, number, number, want[number], sharedBranch)
			continue
		}
		if got := rowStandsOf(*pr); got != want[number] {
			t.Errorf("after %s #%d is %s; want %s", after, number, got, want[number])
		}
	}
}

func holdsPush(pr record.PullRequest, before, after string) bool {
	return slices.ContainsFunc(pr.Pushes, func(push record.ClassifiedPush) bool { return push.Before == before && push.SHA == after }) ||
		slices.ContainsFunc(pr.Moves, func(move record.Move) bool { return move.Before == before && move.SHA == after })
}

func assertPushReached(t *testing.T, pool *pgxpool.Pool, after string, before, to string, numbers ...int) {
	t.Helper()
	for _, number := range numbers {
		pr := storedPullRequest(t, pool, "sjawhar/legion", number)
		switch {
		case pr == nil:
			t.Errorf("after %s the record holds no row of #%d to hold the push %s..%s; want it held by each open pull request on %s", after, number, before, to, sharedBranch)
		case !holdsPush(*pr, before, to):
			t.Errorf("after %s #%d holds the pushes %+v and the moves %+v; want the push %s..%s among them: a push names a branch and no number, so it reaches each open pull request on %s",
				after, number, pr.Pushes, pr.Moves, before, to, sharedBranch)
		}
	}
}

// seedTestingRoot seeds LEGION-208 in testing (seedAt) with no pull request: on the default plan,
// or on the plan of its own its caller wrote first, which the seed places it in (planRoot).
func seedTestingRoot(t *testing.T, pool *pgxpool.Pool) record.Issue {
	t.Helper()
	root := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208",
		Project: "LEGION", Title: "root", Phase: phase.Testing, Generation: 1, Status: "in_progress", Rank: "U", LastDispatchSeq: 1}
	seedIssue(t, pool, root)
	seedTreeLifecycle(t, pool, root.Key)
	seedAt(t, pool, root, phase.Testing)
	return root
}

// mustSpend fails the test if result carries a refusal.
func mustSpend(t *testing.T, what string, result intake.Result) {
	t.Helper()
	if result.Refusal != nil {
		t.Fatalf("%s was refused: %+v", what, result.Refusal)
	}
}

// A pull request is one row of the record, keyed by its repository and its number, with its issue
// a column of the row (dispatch://INFRA-5910/spec#b-d1): two pull requests of one branch are two
// rows, and a fact that names a number changes that number's row alone.
func TestAPullRequestIsKeyedByRepositoryAndNumber(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := stepEngine(nil)
	seedTestingRoot(t, pool)
	apply := applyFacts(t, pool, engine)
	at := func(minute int) time.Time { return time.Date(2026, 11, 17, 9, minute, 0, 0, time.UTC) }
	opened := func(number int, base string, minute int) intake.PullRequestOpened {
		return intake.PullRequestOpened{Repo: "sjawhar/legion", Number: number, Branch: sharedBranch, Base: base, HeadSHA: headOne,
			UpdatedAt: at(minute)}
	}
	for _, row := range []struct {
		name   string
		facts  []intake.Fact
		want   map[int]rowStands
		pushed []int
	}{
		{
			name:  "the opens of #42 onto main and of #43 onto another base",
			facts: []intake.Fact{opened(42, "main", 0), opened(43, secondBase, 5)},
			want: map[int]rowStands{
				42: {state: record.PullRequestOpen, base: "main", head: headOne},
				43: {state: record.PullRequestOpen, base: secondBase, head: headOne},
			},
		},
		{
			name:  "a push of the branch",
			facts: []intake.Fact{intake.Push{Repo: "sjawhar/legion", Branch: sharedBranch, Before: headOne, After: headTwo, Pusher: "a-writer", Sender: "a-writer"}},
			want: map[int]rowStands{
				42: {state: record.PullRequestOpen, base: "main", head: headOne},
				43: {state: record.PullRequestOpen, base: secondBase, head: headOne},
			},
			pushed: []int{42, 43},
		},
		{
			name: "the synchronize of #42",
			facts: []intake.Fact{intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: sharedBranch, Base: "main",
				Before: headOne, HeadSHA: headTwo, Sender: "a-writer", UpdatedAt: at(10)}},
			want: map[int]rowStands{
				42: {state: record.PullRequestOpen, base: "main", head: headTwo},
				43: {state: record.PullRequestOpen, base: secondBase, head: headOne},
			},
		},
		{
			name:  "the close of #43",
			facts: []intake.Fact{intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 43, HeadSHA: headTwo, UpdatedAt: at(15)}},
			want: map[int]rowStands{
				42: {state: record.PullRequestOpen, base: "main", head: headTwo},
				43: {state: record.PullRequestClosed, base: secondBase, head: headTwo},
			},
		},
		{
			name:  "the merge of #42",
			facts: []intake.Fact{intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-42", HeadSHA: headTwo}},
			want: map[int]rowStands{
				42: {state: record.PullRequestMerged, base: "main", head: headTwo, merge: "merge-42"},
				43: {state: record.PullRequestClosed, base: secondBase, head: headTwo},
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			for i, fact := range row.facts {
				mustSpend(t, row.name, apply(fmt.Sprintf("%s-%d", row.name, i), fact))
			}
			assertRowsStand(t, pool, row.name, row.want)
			assertPushReached(t, pool, row.name, headOne, headTwo, row.pushed...)
		})
	}
}
