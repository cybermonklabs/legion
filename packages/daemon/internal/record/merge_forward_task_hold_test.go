package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// twoTasksAtStep is LEGION-208 at step with two tasks of a plan of several running at once, each at
// its step 2 of a role the deployment defines: task a's checker, whose agent is check-a, and task
// b's critic, whose agent is crit-b. a's step comes first in task id order.
func twoTasksAtStep() Issue {
	at := TaskPlace{Kind: PlaceStep, Position: 2}
	return Issue{Key: "LEGION-208", Phase: phase.Step, Generation: 1, ClaimsByTask: true, Running: []RunningStep{
		{Task: "a", Place: at, Role: "checker", Phase: phase.Step, Agent: "check-a", RunsAsAgent: "check-a"},
		{Task: "b", Place: at, Role: "critic", Phase: phase.Step, Agent: "crit-b", RunsAsAgent: "crit-b"},
	}}
}

// askOfB is task b's pull request #45, open at head-b, holding the implementer's ask of the merge
// forward of that head, made at step and not landed; merges says whether b is the task that merges.
func askOfB(merges bool) PullRequest {
	return PullRequest{Task: "b", merges: merges, State: PullRequestOpen, Number: 45, HeadSHA: "head-b",
		MergeForward: &MergeForward{Head: "head-b", Base: "main", Phase: phase.Step, Role: claim.RoleImplementer, Why: ConflictCheckNotGreen}}
}

// viewedFor is issue as the copy read for task (Issue.ViewTask), which keeps every task's running
// steps, as the workflow's scope and the owed route's position read it.
func viewedFor(issue Issue, task string) Issue {
	issue.ViewTask = task
	return issue
}

// A merge forward of one task's pull request holds that task's worker alone, though another task
// stands at step at the same time: on the copy of LEGION-208 read for task b, the ask on b's #45
// holds b's critic and not a's checker, whose step runs first in task id order, and its landed
// message goes to b's critic; on the copy read for a, where no step is the critic's, it holds no
// critic. The issue itself, read for no task, keeps its issue-wide reading: its worker at step is
// the first running step's role. A copy read for a task that runs no step at step names no role.
//
// The fault it catches is the worker read from the first running step at the phase whatever task
// the copy is read for (its control: Issue.WorkerAt's `(i.ViewTask == "" || step.Task ==
// i.ViewTask)` read as `true`, under which the ask of b's #45 holds a's checker and not b's critic).
func TestAMergeForwardHoldOfOneTaskAtStepReachesThatTasksRoleAlone(t *testing.T) {
	t.Parallel()
	issue := twoTasksAtStep()
	pr := askOfB(false)
	for _, tc := range []struct {
		name  string
		of    Issue
		role  claim.Role
		holds bool
	}{
		{name: "b's critic on b's copy", of: viewedFor(issue, "b"), role: "critic", holds: true},
		{name: "a's checker on b's copy", of: viewedFor(issue, "b"), role: "checker"},
		{name: "b's critic on a's copy", of: viewedFor(issue, "a"), role: "critic"},
		{name: "a's checker on the issue read for no task", of: issue, role: "checker", holds: true},
	} {
		if got := MergeForwardHolds(&pr, tc.of, phase.Step, tc.role); got != tc.holds {
			t.Errorf("%s: the ask of #45 holds = %t, want %t", tc.name, got, tc.holds)
		}
	}
	if worker, told := MergeForwardWorker(MergeForwardLanded, viewedFor(issue, "b"), phase.Step); !told || worker != "critic" {
		t.Errorf("the landed message on b's copy goes to %q (told %t), want b's critic", worker, told)
	}
	if worker := issue.WorkerAt(phase.Step); worker != "checker" {
		t.Errorf("the issue itself works step as %q, want the checker of its first running step", worker)
	}
	if worker := viewedFor(issue, "c").WorkerAt(phase.Step); worker != "" {
		t.Errorf("the copy read for c, which runs no step, works step as %q, want no role", worker)
	}
}

// taskRowsStore is a Store whose Phases answers no row and whose TaskPullRequestRows answers prs,
// the rows of each task's pull request. Every other method is the embedded store's, nil here: a
// reader that calls one fails the test.
type taskRowsStore struct {
	Store
	prs []PullRequest
}

func (taskRowsStore) Phases(context.Context, pgx.Tx, string) ([]PhaseRow, error) { return nil, nil }

func (s taskRowsStore) TaskPullRequestRows(context.Context, pgx.Tx, string) ([]PullRequest, error) {
	return s.prs, nil
}

// The idle view reads the hold of a merge forward for each claim on its own task: of the pod of
// LEGION-208, where a's checker agent check-a and b's critic agent crit-b each run a step at step,
// the claim of crit-b is held by the ask on b's #45 and the claim of check-a is not, whether b's
// #45 is the pull request of the task that merges or not. Once the ask lands, crit-b is held no
// more. The reminder hold and the backstop of a released or pause-stopped worker read these facts
// (workflow's IdleRelease, internal/daemon's getsBackstop).
//
// The fault it catches is one hold read for the whole pod (its control: FillIdleClaimsFrom reading
// every claim on issue itself and the pull request of the task that merges, under which, where b
// does not merge, crit-b is held by nothing, and, where b merges, check-a is held in crit-b's
// place, a's step running first at step).
func TestTheIdleHoldOfAMergeForwardReadsEachClaimsOwnTask(t *testing.T) {
	t.Parallel()
	checkA, err := claim.AgentToken("legion", "LEGION-208", "check-a")
	if err != nil {
		t.Fatal(err)
	}
	critB, err := claim.AgentToken("legion", "LEGION-208", "crit-b")
	if err != nil {
		t.Fatal(err)
	}
	for _, merges := range []bool{false, true} {
		a := PullRequest{Task: "a", State: PullRequestOpen, Number: 42, HeadSHA: "head-a"}
		b := askOfB(merges)
		claims := []pods.IdleClaim{{Token: checkA, Role: "checker"}, {Token: critB, Role: "critic"}}
		if err := FillIdleClaims(context.Background(), taskRowsStore{prs: []PullRequest{a, b}}, nil, twoTasksAtStep(), claims); err != nil {
			t.Fatalf("FillIdleClaims (b merges %t): %v", merges, err)
		}
		if claims[0].MergeForwardHeld || !claims[1].MergeForwardHeld {
			t.Errorf("b merges %t: check-a held %t and crit-b held %t, want only b's critic crit-b held by the ask on b's #45",
				merges, claims[0].MergeForwardHeld, claims[1].MergeForwardHeld)
		}

		landed := askOfB(merges)
		landed.HeadSHA, landed.MergeForward.Landed = "head-b2", "head-b2"
		claims = []pods.IdleClaim{{Token: checkA, Role: "checker"}, {Token: critB, Role: "critic"}}
		if err := FillIdleClaims(context.Background(), taskRowsStore{prs: []PullRequest{a, landed}}, nil, twoTasksAtStep(), claims); err != nil {
			t.Fatalf("FillIdleClaims after the landing (b merges %t): %v", merges, err)
		}
		if claims[0].MergeForwardHeld || claims[1].MergeForwardHeld {
			t.Errorf("b merges %t: after the landing check-a held %t and crit-b held %t, want neither held",
				merges, claims[0].MergeForwardHeld, claims[1].MergeForwardHeld)
		}
	}
}
