package workflow

import (
	"context"
	"fmt"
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

// No phase worker holds accepting: the issue waits on the acceptance of the architect that owns
// it (owningArchitect), its own architect while that claim holds its role, else the nearest one
// above it whose claim does, else the tree root's. So a CI settlement of the head of its pull
// request, green, red or cancelled, wakes that architect where its claim is released, at the
// generation of the owner's own issue. The wake's task names the head of the pull request the
// settlement is of, by number and issue rather than as "your pull request", since the owner can be
// an architect above the issue; then what the settlement came to, with each check name and commit
// status context quoted, since a check's name is whoever wrote the workflow's text; and the
// acceptance the architect owes. The settlement's role messages (tellChecks) go to the implementer
// whose code the checks ran on and not to the architect it woke: the outbox ends a message to a
// released role undelivered (outbox.roleMessage), which is how INFRA-5570 waited in accepting on
// 2026-11-28 from 21:22Z, its checks green at 22:07Z, until another agent woke its released
// sub-architect at 23:05Z.
//
// Each owner is its own row: the root's own acceptance; a child's acceptance owned by its own
// released architect, whose claim serves no run (wakeChild.releasedArchitect), so a wake gated on
// the generation a claim serves wakes it never; a child with no architect of its own, owned by the
// root's architect at the root's generation, not the child's; and a grandchild with no architect
// of its own, owned by its parent's released architect at the parent's generation, an owner above
// the issue that is not the tree root.
//
// Negative controls: at main 89873dee, where wakeOnSettlement wakes only OpenPhaseRole's worker,
// every row fails at its first check, since the settlement queues no start row at all. With
// settlementWaker waking the tree root's architect rather than the walked owner above the issue,
// the grandchild's rows fail, its start row being at LEGION-208. With tellChecks telling no
// implementer where it woke the architect, every row fails on its role messages. With the
// architect's task opening on "your pull request's head", every row fails on its task's text, and
// with its check names and status contexts unquoted, the red and cancelled rows do.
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
		{name: "a child's acceptance with no architect of its own, owned by the root's", seed: acceptingChild.accepting,
			issue: acceptingChild.key, pr: acceptingChild.pr, head: acceptingChild.head,
			woken: "LEGION-208", generation: wakeIssueGeneration},
		{name: "a grandchild's acceptance with no architect of its own, owned by its parent's released architect", seed: func(t *testing.T, pool *pgxpool.Pool) {
			acceptingChild.seed(t, pool, phase.Implementing, PhaseStatus(phase.Implementing))
			acceptingChild.releasedArchitect(t, pool)
			acceptingGrandchild.accepting(t, pool)
		}, issue: acceptingGrandchild.key, pr: acceptingGrandchild.pr, head: acceptingGrandchild.head,
			woken: acceptingChild.key, generation: acceptingChild.generation},
	} {
		for _, verdict := range []struct {
			name string
			// failing and cancelled are the check runs the settlement names failed and cancelled,
			// and statuses the commit statuses it names.
			failing, cancelled []string
			statuses           []record.CommitStatus
			says               string
		}{
			{name: "green", says: "passed every check"},
			{name: "red", failing: []string{"build"}, statuses: []record.CommitStatus{status("ci", "failure", 1)},
				says: `failed "build"; failed commit status "ci"`},
			{name: "cancelled", cancelled: []string{"build"}, says: `had "build" cancelled`},
		} {
			t.Run(owner.name+", "+verdict.name, func(t *testing.T) {
				t.Parallel()
				rig := newWakeRig(t)
				owner.seed(t, rig.pool)
				fact := settlement(owner.head, verdict.failing...)
				fact.Number, fact.Cancelled, fact.Statuses = owner.pr, verdict.cancelled, verdict.statuses
				rig.apply("settled", fact)

				start := oneWakeOf(t, rig.pool, owner.woken, claim.RoleArchitect, pods.WakeChecks,
					fmt.Sprintf("The wake is a CI settlement on the head of pull request #%d of %s: %s %s; ", owner.pr, owner.issue, owner.head, verdict.says),
					owner.issue+" waits in accepting for your acceptance", "sign_off or request_backward_move")
				if start.Generation != owner.generation {
					t.Fatalf("the wake starts the architect of %s at generation %d, want %d", owner.woken, start.Generation, owner.generation)
				}
				if strings.Contains(start.Task, "your pull request") {
					t.Fatalf("the woken architect's task = %q, want it to name the pull request, which can be another issue's, rather than call it the architect's own", start.Task)
				}
				if told, want := roleMessageTokens(t, rig.pool), []string{string(wakeTokenOf(t, owner.issue, claim.RoleImplementer))}; !slices.Equal(told, want) {
					t.Fatalf("role messages = %v, want %v: the implementer whose code the checks ran on is told, and the architect the settlement woke is told by its wake task alone", told, want)
				}
			})
		}
	}
}

// An architect that owns an acceptance and is live, its pod never released, is not woken by a
// settlement of the issue's pull request: a settlement wakes only a released claim
// (Pods.ReleasedClaimOfRole), and a live architect reads the CI message, which tellChecks sends it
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
// request wakes no architect. The row is a child in backlog with no architect of its own, whose
// acceptance the root's released architect would own: wakeReleased reads only the standing of the
// owner and of the tree root, both in the workflow, so settlementWaker's own check is what keeps
// the wake away. The settlement still applies, so the row's empty outbox is the wake rule's.
//
// Negative control: without the InWorkflow check in settlementWaker, the settlement wakes the
// root's architect.
func TestASettlementOfAnAcceptingIssueOutOfTheWorkflowWakesNoArchitect(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	acceptingChild.seed(t, rig.pool, phase.Accepting, "backlog")
	rig.apply("settled", acceptingChild.settlement())

	if pr := recordedPR(t, rig.pool, acceptingChild.key); pr.CheckedHead != acceptingChild.head {
		t.Fatalf("after the settlement the pull request of %s is settled at %q, want %s: the settlement must apply", acceptingChild.key, pr.CheckedHead, acceptingChild.head)
	}
	noWake(t, rig, "a settlement of an issue in accepting that stands in backlog")
	if resumes := podResumesOf(t, rig.pool, acceptingChild.key); len(resumes) != 0 {
		t.Fatalf("pod resumes of %s = %v, want none", acceptingChild.key, resumes)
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
// takes work (its control: settlementWaker answering the workers of the steps that take work alone
// wherever one does, under which only b's implementer wakes).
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
