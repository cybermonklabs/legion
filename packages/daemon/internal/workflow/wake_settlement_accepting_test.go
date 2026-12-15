package workflow

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// wakeChild is an issue these tests record beneath the wake rig's root LEGION-208, at a generation
// of its own and with a pull request of its own at a head of its own, so a message to the wrong
// issue shows.
type wakeChild struct {
	key, parent string
	generation  uint64
	rank        string
	pr          int
	head        string
}

// acceptingChild is a child of the rig's root, and acceptingGrandchild a child of acceptingChild.
var (
	acceptingChild      = wakeChild{key: "LEGION-209", parent: "LEGION-208", generation: 3, rank: "V", pr: 43, head: "child1"}
	acceptingGrandchild = wakeChild{key: "LEGION-210", parent: "LEGION-209", generation: 5, rank: "W", pr: 44, head: "grandchild1"}
)

// seed records child in the rig's tree, standing in p (seedAt) with status, and its pull request
// open at its head.
func (child wakeChild) seed(t *testing.T, pool *pgxpool.Pool, p phase.Phase, status string) {
	t.Helper()
	seedAt(t, pool, record.Issue{Key: child.key, Parent: new(child.parent), Repo: "sjawhar/legion", DefaultBranch: "main",
		GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: child.key, Phase: p,
		Generation: child.generation, Status: status, Rank: child.rank, LastDispatchSeq: 1}, p)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: child.key, Repo: "sjawhar/legion",
		Number: child.pr, Branch: "legion/" + child.key, HeadSHA: child.head, Failing: []string{}})
}

// accepting records child standing in accepting, as the reviewer's approval leaves it.
func (child wakeChild) accepting(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	child.seed(t, pool, phase.Accepting, PhaseStatus(phase.Accepting))
}

// suspendedArchitect records child's own architect claim suspended by the daemon. It serves no run
// (serving_generation 0), as a child's own architect does: the daemon launches it with no task
// (childArchitectStart) and tells it its catch-up and its notices as notices, so it confirms no
// task of a run whose generation the claim would record.
func (child wakeChild) suspendedArchitect(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedWakeClaimOf(t, pool, child.key, claim.RoleArchitect, "session-architect-"+child.key, 0)
}

// settlement is a CI settlement of child's pull request at its head.
func (child wakeChild) settlement(failing ...string) intake.PullRequestChecks {
	fact := settlement(child.head, failing...)
	fact.Number = child.pr
	return fact
}

// architectLive records issue's architect claim as live between two turns (idle).
func architectLive(t *testing.T, pool *pgxpool.Pool, issue string) {
	t.Helper()
	tag, err := pool.Exec(context.Background(), `update claims set state = 'idle', suspended_by = '' where token = $1`,
		string(wakeTokenOf(t, issue, claim.RoleArchitect)))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make the architect of %s live: %d claims changed, %v", issue, tag.RowsAffected(), err)
	}
}

// A settlement of an accepting issue tells the issue's own architect, which owns its acceptance,
// and its implementer, whatever the settlement came to, and starts no role. The architect told is
// the accepting issue's own whether its claim is suspended or it has none: the message goes to
// that role, never to an ancestor's architect.
func TestAnAcceptingIssuesSettlementTellsTheArchitectThatOwnsIt(t *testing.T) {
	t.Parallel()
	for _, owner := range []struct {
		name string
		seed func(t *testing.T, pool *pgxpool.Pool)
		// issue is the issue in accepting, and pr and head its pull request and the head that
		// settles.
		issue string
		pr    int
		head  string
	}{
		{name: "the root's own acceptance", seed: func(t *testing.T, pool *pgxpool.Pool) { setWakeIssuePhase(t, pool, phase.Accepting) },
			issue: "LEGION-208", pr: 42, head: "head1"},
		{name: "a child's acceptance, owned by its own suspended architect", seed: func(t *testing.T, pool *pgxpool.Pool) {
			acceptingChild.accepting(t, pool)
			acceptingChild.suspendedArchitect(t, pool)
		}, issue: acceptingChild.key, pr: acceptingChild.pr, head: acceptingChild.head},
		{name: "a child without an architect claim", seed: acceptingChild.accepting,
			issue: acceptingChild.key, pr: acceptingChild.pr, head: acceptingChild.head},
		{name: "a grandchild without an architect claim", seed: func(t *testing.T, pool *pgxpool.Pool) {
			acceptingChild.seed(t, pool, phase.Implementing, PhaseStatus(phase.Implementing))
			acceptingChild.suspendedArchitect(t, pool)
			acceptingGrandchild.accepting(t, pool)
		}, issue: acceptingGrandchild.key, pr: acceptingGrandchild.pr, head: acceptingGrandchild.head},
	} {
		for _, verdict := range []struct {
			name string
			// failing and cancelled are the check runs the settlement names failed and cancelled,
			// and statuses the commit statuses it names.
			failing, cancelled []string
			statuses           []record.CommitStatus
		}{
			{name: "green"},
			{name: "red", failing: []string{`build "linux"`}, statuses: []record.CommitStatus{status(`ci "linux"`, "failure", 1)}},
			{name: "cancelled", cancelled: []string{`build "arm64"`}},
		} {
			t.Run(owner.name+", "+verdict.name, func(t *testing.T) {
				t.Parallel()
				rig := newWakeRig(t)
				owner.seed(t, rig.pool)
				fact := settlement(owner.head, verdict.failing...)
				fact.Number, fact.Cancelled, fact.Statuses = owner.pr, verdict.cancelled, verdict.statuses
				rig.apply("settled", fact)

				if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
					t.Fatalf("supervise start rows = %+v, want none", starts)
				}
				told := roleMessageTokens(t, rig.pool)
				want := []string{string(wakeTokenOf(t, owner.issue, claim.RoleImplementer)), string(wakeTokenOf(t, owner.issue, claim.RoleArchitect))}
				slices.Sort(told)
				slices.Sort(want)
				if !slices.Equal(told, want) {
					t.Fatalf("role messages = %v, want %v", told, want)
				}
			})
		}
	}
}

// An architect that owns an acceptance and is live reads the CI message, which tellChecks sends it
// once, beside the implementer's, and the settlement starts no role. The rows are the root's own
// acceptance and a child's acceptance owned by its own architect.
func TestAnAcceptingIssuesSettlementTellsTheLiveArchitectThatOwnsItAndStartsNobody(t *testing.T) {
	t.Parallel()
	for _, owner := range []struct {
		name string
		seed func(t *testing.T, pool *pgxpool.Pool)
		// issue is the issue in accepting, whose own architect owns its acceptance, and fact the
		// settlement of its pull request's head.
		issue string
		fact  intake.PullRequestChecks
	}{
		{name: "the root's own acceptance", seed: func(t *testing.T, pool *pgxpool.Pool) {
			setWakeIssuePhase(t, pool, phase.Accepting)
			architectLive(t, pool, "LEGION-208")
		}, issue: "LEGION-208", fact: settlement("head1", "build")},
		{name: "a child's acceptance, owned by its own architect", seed: func(t *testing.T, pool *pgxpool.Pool) {
			acceptingChild.accepting(t, pool)
			acceptingChild.suspendedArchitect(t, pool)
			architectLive(t, pool, acceptingChild.key)
		}, issue: acceptingChild.key, fact: acceptingChild.settlement("build")},
	} {
		t.Run(owner.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			owner.seed(t, rig.pool)
			rig.apply("settled", owner.fact)

			if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
				t.Fatalf("supervise start rows = %+v, want none", starts)
			}
			told := roleMessageTokens(t, rig.pool)
			want := []string{string(wakeTokenOf(t, owner.issue, claim.RoleArchitect)), string(wakeTokenOf(t, owner.issue, claim.RoleImplementer))}
			slices.Sort(told)
			slices.Sort(want)
			if !slices.Equal(told, want) {
				t.Fatalf("role messages = %v, want %v: the live architect and the implementer each told once", told, want)
			}
		})
	}
}
