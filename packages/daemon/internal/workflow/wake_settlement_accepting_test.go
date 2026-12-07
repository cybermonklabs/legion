package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// wakeChild is an issue these tests record beneath the wake rig's root LEGION-208, at a generation
// of its own and with a pull request of its own at a head of its own, so a wake at the wrong issue
// or the wrong generation shows.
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

// seed records child in the rig's tree, standing in p with status, and its pull request open at
// its head.
func (child wakeChild) seed(t *testing.T, pool *pgxpool.Pool, p phase.Phase, status string) {
	t.Helper()
	seedIssue(t, pool, record.Issue{Key: child.key, Parent: new(child.parent), Repo: "sjawhar/legion", DefaultBranch: "main",
		GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: child.key, Phase: p,
		Generation: child.generation, Status: status, Rank: child.rank, LastDispatchSeq: 1})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: child.key, Repo: "sjawhar/legion",
		Number: child.pr, Branch: "legion/" + child.key, HeadSHA: child.head, Failing: []string{}})
}

// accepting records child standing in accepting, as the reviewer's approval leaves it.
func (child wakeChild) accepting(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	child.seed(t, pool, phase.Accepting, PhaseStatus(phase.Accepting))
}

// releasedArchitect records child's own architect claim as an idle release leaves it. It serves no
// run (serving_generation 0), as a child's own architect does: the daemon launches it with no task
// (childArchitectStart) and tells it its catch-up and its notices as notices, so it confirms no
// task of a run whose generation the claim would record.
func (child wakeChild) releasedArchitect(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedReleasedClaimOf(t, pool, child.key, claim.RoleArchitect, "session-architect-"+child.key, 0)
}

// settlement is a CI settlement of child's pull request at its head.
func (child wakeChild) settlement(failing ...string) intake.PullRequestChecks {
	fact := settlement(child.head, failing...)
	fact.Number = child.pr
	return fact
}

// architectLive records issue's architect claim as live between two turns (idle), as a claim is
// whose pod no release took.
func architectLive(t *testing.T, pool *pgxpool.Pool, issue string) {
	t.Helper()
	tag, err := pool.Exec(context.Background(), `update claims set state = 'idle', suspended_by = '' where token = $1`,
		string(wakeTokenOf(t, issue, claim.RoleArchitect)))
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("make the architect of %s live: %d claims changed, %v", issue, tag.RowsAffected(), err)
	}
}

// A settlement wakes an accepting issue's own architect if its claim was released.
// If the issue has no architect claim, the settlement queues a message for that
// role without waking an ancestor. The implementer receives the settlement in both cases.
func TestAnAcceptingIssuesSettlementWakesTheReleasedArchitectThatOwnsIt(t *testing.T) {
	t.Parallel()
	for _, owner := range []struct {
		name string
		seed func(t *testing.T, pool *pgxpool.Pool)
		// issue is the issue in accepting, and pr and head its pull request and the head that
		// settles.
		issue string
		pr    int
		head  string
		// woken is the issue whose architect the settlement wakes, at generation.
		woken      string
		generation uint64
	}{
		{name: "the root's own acceptance", seed: func(t *testing.T, pool *pgxpool.Pool) { setWakeIssuePhase(t, pool, phase.Accepting) },
			issue: "LEGION-208", pr: 42, head: "head1", woken: "LEGION-208", generation: wakeIssueGeneration},
		{name: "a child's acceptance, owned by its own released architect", seed: func(t *testing.T, pool *pgxpool.Pool) {
			acceptingChild.accepting(t, pool)
			acceptingChild.releasedArchitect(t, pool)
		}, issue: acceptingChild.key, pr: acceptingChild.pr, head: acceptingChild.head,
			woken: acceptingChild.key, generation: acceptingChild.generation},
		{name: "a child without an architect claim", seed: acceptingChild.accepting,
			issue: acceptingChild.key, pr: acceptingChild.pr, head: acceptingChild.head},
		{name: "a grandchild without an architect claim", seed: func(t *testing.T, pool *pgxpool.Pool) {
			acceptingChild.seed(t, pool, phase.Implementing, PhaseStatus(phase.Implementing))
			acceptingChild.releasedArchitect(t, pool)
			acceptingGrandchild.accepting(t, pool)
		}, issue: acceptingGrandchild.key, pr: acceptingGrandchild.pr, head: acceptingGrandchild.head},
	} {
		for _, verdict := range []struct {
			name string
			// failing and cancelled are the check runs the settlement names failed and cancelled,
			// and statuses the commit statuses it names.
			failing, cancelled []string
			statuses           []record.CommitStatus
			quotedNames        []string
		}{
			{name: "green"},
			{
				name: "red", failing: []string{`build "linux"`},
				statuses:    []record.CommitStatus{status(`ci "linux"`, "failure", 1)},
				quotedNames: []string{`"build \"linux\""`, `"ci \"linux\""`},
			},
			{name: "cancelled", cancelled: []string{`build "arm64"`}, quotedNames: []string{`"build \"arm64\""`}},
		} {
			t.Run(owner.name+", "+verdict.name, func(t *testing.T) {
				t.Parallel()
				rig := newWakeRig(t)
				owner.seed(t, rig.pool)
				fact := settlement(owner.head, verdict.failing...)
				fact.Number, fact.Cancelled, fact.Statuses = owner.pr, verdict.cancelled, verdict.statuses
				rig.apply("settled", fact)

				want := []string{string(wakeTokenOf(t, owner.issue, claim.RoleImplementer))}
				if owner.woken == "" {
					noWake(t, rig, "a settlement with no acceptance owner claim")
					want = append(want, string(wakeTokenOf(t, owner.issue, claim.RoleArchitect)))
				} else {
					start := oneWakeOf(t, rig.pool, owner.woken, claim.RoleArchitect, pods.WakeChecks)
					if start.Generation != owner.generation {
						t.Fatalf("the wake starts the architect of %s at generation %d, want %d", owner.woken, start.Generation, owner.generation)
					}
					for _, name := range verdict.quotedNames {
						if !strings.Contains(start.Task, name) {
							t.Errorf("architect wake task does not carry %s as a quoted name; task = %q", name, start.Task)
						}
					}
				}
				told := roleMessageTokens(t, rig.pool)
				slices.Sort(told)
				slices.Sort(want)
				if !slices.Equal(told, want) {
					t.Fatalf("role messages = %v, want %v", told, want)
				}
			})
		}
	}
}

// An architect that owns an acceptance and is live, its pod never released, is not woken by a
// settlement of the issue's pull request: a settlement wakes only a released claim
// (Pods.ReleasedClaimOfToken), and a live architect reads the CI message, which tellChecks sends it
// once, beside the implementer's. The rows are the root's own acceptance and a child's acceptance
// owned by its own architect.
//
// Negative control: with wakeOnSettlement queueing the owner's start whatever its claim's state,
// both rows fail on the start row.
func TestAnAcceptingIssuesSettlementTellsTheLiveArchitectThatOwnsItAndWakesNobody(t *testing.T) {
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
			acceptingChild.releasedArchitect(t, pool)
			architectLive(t, pool, acceptingChild.key)
		}, issue: acceptingChild.key, fact: acceptingChild.settlement("build")},
	} {
		t.Run(owner.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			owner.seed(t, rig.pool)
			rig.apply("settled", owner.fact)

			noWake(t, rig, "a settlement of an issue in accepting whose architect is live")
			if resumes := podResumesOf(t, rig.pool, owner.issue); len(resumes) != 0 {
				t.Fatalf("pod resumes of %s = %v, want none", owner.issue, resumes)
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

// An issue in accepting that has left the workflow (record.InWorkflow: it stands in triage,
// icebox, backlog or done) has no acceptance an architect owes, so a settlement of its pull
// request wakes no architect. The child has its own released architect, so a missing claim cannot
// mask the rule. The settlement still applies, but queues no wake and records no resume.
//
// wakeReleased independently refuses out-of-workflow wakes. The direct settlementWakesOwners
// assertions therefore isolate its InWorkflow guard: backlog acceptance wakes no owner, while the
// same acceptance in the workflow wakes its owner, with no worker's role beside it
// (settlementWakeRoles). Removing that guard fails the first assertion; never waking an owner fails
// the positive control.
func TestASettlementOfAnAcceptingIssueOutOfTheWorkflowWakesNoArchitect(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	acceptingChild.seed(t, rig.pool, phase.Accepting, "backlog")
	acceptingChild.releasedArchitect(t, rig.pool)
	rig.apply("settled", acceptingChild.settlement())

	if pr := recordedPR(t, rig.pool, acceptingChild.key); pr.CheckedHead != acceptingChild.head {
		t.Fatalf("after the settlement the pull request of %s is settled at %q, want %s: the settlement must apply", acceptingChild.key, pr.CheckedHead, acceptingChild.head)
	}
	noWake(t, rig, "a settlement of an issue in accepting that stands in backlog")
	if resumes := podResumesOf(t, rig.pool, acceptingChild.key); len(resumes) != 0 {
		t.Fatalf("pod resumes of %s = %v, want none", acceptingChild.key, resumes)
	}
	child := issueOf(t, rig.pool, rig.engine, acceptingChild.key)
	if settlementWakesOwners(child, child, "") {
		t.Fatal("the settlement of a backlog acceptance wakes its owner, want none")
	}
	child.Status = PhaseStatus(phase.Accepting)
	if !settlementWakesOwners(child, child, "") {
		t.Fatal("the settlement of an accepting issue in the workflow wakes no owner, want the owner of its acceptance")
	}
	if got := settlementWakeRoles(child, ""); len(got) != 0 {
		t.Fatalf("the settlement wake roles of an accepting issue = %v, want none: its acceptance is no step that takes work", got)
	}
}

// A settlement of an issue one of whose tasks stands at the owner's acceptance wakes the architect
// that owns that acceptance and the worker of each step of another task that takes work, whatever
// the other tasks do: task a stands at its step `acceptance:owner`, task b at its implementer's
// step, and c, which needs both, waits, so the issue stands in implementing. A CI settlement of the
// issue's pull request wakes b's released implementer and the root's released architect, which
// owns a's acceptance, each once, and each wake starts its role. An issue of one task in accepting
// has no worker's step beside its acceptance, so it wakes its owner alone, as
// TestAnAcceptingIssuesSettlementWakesTheReleasedArchitectThatOwnsIt holds.
//
// The fault it catches is a settlement that wakes the owner of an acceptance only while no step
// takes work (its control: wakeOnSettlement waking the owners only where settlementWakeRoles
// answers no role, under which only b's implementer wakes).
func TestASettlementWakesTheOwnerOfATasksAcceptanceAndTheOtherTasksWorker(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	seedTasks(t, rig.pool, "LEGION-208", wakeIssueGeneration,
		planTask{id: "a", steps: []string{"implementer", "acceptance:owner"}, agents: []claim.Agent{"implementer-2", ""}, state: record.TaskRunning, place: stepPlace(2)},
		planTask{id: "b", steps: []string{"implementer"}, agents: []claim.Agent{"implementer"}, state: record.TaskRunning, place: stepPlace(1)},
		planTask{id: "c", steps: []string{"tester"}, agents: []claim.Agent{"tester"}, needs: []string{"a", "b"}, state: record.TaskWaiting})

	var woke []claim.Token
	if err := store.Transact(t.Context(), rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		woke, err = rig.engine.wakeOnSettlement(ctx, tx, settlement("head1", "build"))
		return err
	}); err != nil {
		t.Fatalf("wake on the settlement: %v", err)
	}

	if want := []claim.Token{wakeToken(t, claim.RoleImplementer), wakeToken(t, claim.RoleArchitect)}; !slices.Equal(woke, want) {
		t.Fatalf("the settlement woke %v, want %v: b's implementer, and the architect that owns a's acceptance", woke, want)
	}
	var started []claim.Role
	for _, start := range wakeStarts(t, rig.pool) {
		started = append(started, start.Role)
	}
	if want := []claim.Role{claim.RoleImplementer, claim.RoleArchitect}; !slices.Equal(started, want) {
		t.Fatalf("the settlement's wakes started %v, want %v", started, want)
	}
}
