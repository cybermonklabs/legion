package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// A zero task cannot borrow a role's generic or latest step row. Such a row
// could otherwise supply another task's entry and claim to a task-scoped read.
func TestAZeroTaskHasNoStepRowEvenWhenTheRoleHasRows(t *testing.T) {
	t.Parallel()
	rows := []PhaseRow{
		{Role: claim.RoleTester, Entry: 3},
		{Role: claim.RoleTester, StepTask: "a", StepPlace: 2, Entry: 7, Claim: "legion-legion-legion-208-reviewer"},
	}
	got, found := StepRowOf(rows, claim.RoleTester, TaskID{}, 2)
	if found != NoRowOfTheStep || got.Role != claim.RoleTester || got.StepPlace != 2 ||
		got.StepTask != "" || got.Entry != 0 || got.Claim != "" {
		t.Fatalf("a zero task borrowed a row: %+v, found %v", got, found)
	}
}

// A role's one claim compares entries across its tasks. Database ordering must
// not turn that maximum into the entry of the last row returned.
func TestARolesEntryIsItsMaximumRegardlessOfTaskRowOrder(t *testing.T) {
	t.Parallel()
	rows := []PhaseRow{
		{Role: claim.RoleTester, StepTask: "b", StepPlace: 2, Entry: 7},
		{Role: claim.RoleReviewer, StepTask: "b", StepPlace: 2, Entry: 19},
		{Role: claim.RoleTester, StepTask: "a", StepPlace: 1, Entry: 2},
	}
	if got := RoleEntryNow(rows, claim.RoleTester); got != 7 {
		t.Fatalf("the tester's entry = %d, want its maximum 7, not the last row's entry 2", got)
	}
}

// A role does not identify either of two different keyed claims. Neither row
// names the role's own token, so returning the last claim cannot pass by chance.
func TestARoleDoesNotChooseEitherOfTwoConflictingKeyedClaims(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	first, err := claim.AgentToken("legion", key, "first")
	if err != nil {
		t.Fatal(err)
	}
	second, err := claim.AgentToken("legion", key, "second")
	if err != nil {
		t.Fatal(err)
	}
	own, err := claim.NewToken("legion", key, claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	issue := Issue{Key: key, Running: []RunningStep{
		{Task: "a", Role: claim.RoleTester, Place: TaskPlace{Kind: PlaceStep, Position: 2}},
		{Task: "b", Role: claim.RoleTester, Place: TaskPlace{Kind: PlaceStep, Position: 2}},
	}}
	rows := []PhaseRow{
		{Role: claim.RoleTester, StepTask: "a", StepPlace: 2, Claim: first},
		{Role: claim.RoleTester, StepTask: "b", StepPlace: 2, Claim: second},
	}
	got, err := RoleStepsClaim("legion", issue, claim.RoleTester, rows)
	if err != nil || got != own {
		t.Fatalf("the role selected %q, %v, want its own claim %q because neither keyed claim identifies the role", got, err, own)
	}
}

type idleMergeTaskStore struct {
	phaseRowsStore
	pullRequest *PullRequest
}

func (s idleMergeTaskStore) MergePullRequestRow(context.Context, pgx.Tx, string) (*PullRequest, error) {
	return s.pullRequest, nil
}

// Idle-release holds must follow the merging pull request's deployment step,
// not the issue's first step or the no-plan reader, which has no step worker.
func TestTheIdleClaimsMergeHoldFollowsItsPullRequestsTaskAtStep(t *testing.T) {
	t.Parallel()
	issue := Issue{Key: "LEGION-208", Phase: phase.Step, Running: []RunningStep{
		{Task: "a", Role: "checker", Phase: phase.Step, Place: TaskPlace{Kind: PlaceStep, Position: 2}},
		{Task: "b", Role: "linter", Phase: phase.Step, Place: TaskPlace{Kind: PlaceStep, Position: 2}},
	}}
	pr := &PullRequest{Task: "b", State: PullRequestOpen, HeadSHA: "head", MergeForward: &MergeForward{
		Head: "head", Base: "main", Phase: phase.Step, Role: claim.RoleImplementer, Why: ConflictCheckNotGreen,
	}}
	store := idleMergeTaskStore{pullRequest: pr}
	claims := []pods.IdleClaim{{Role: "checker"}, {Role: "linter"}, {Role: claim.RoleImplementer}}
	if err := FillIdleClaims(t.Context(), store, nil, issue, claims); err != nil {
		t.Fatal(err)
	}
	if claims[0].MergeForwardHeld || !claims[1].MergeForwardHeld || claims[2].MergeForwardHeld {
		t.Fatalf("b's pull request must hold only its linter: %+v", claims)
	}
	pr.Task = "a"
	if err := FillIdleClaims(t.Context(), store, nil, issue, claims); err != nil {
		t.Fatal(err)
	}
	if !claims[0].MergeForwardHeld || claims[1].MergeForwardHeld || claims[2].MergeForwardHeld {
		t.Fatalf("a's pull request must hold only its checker: %+v", claims)
	}
}
