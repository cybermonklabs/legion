package record

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// placedIssue is LEGION-208 standing in at, its task at a step of the role step (or none) whose
// claim's role is place (PlaceRole: the architect where the owner works the place).
func placedIssue(at phase.Phase, step, place claim.Role) Issue {
	return Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Phase: at, StepRole: step, PlaceRole: place}
}

// The owner's own place (Issue.OwnersPlace): a step the owner does, the owner's retro, and, on an
// issue with no plan rows, accepting, which today's line gives the architect. Admitted is none,
// though the architect works it: it works it as itself, and no step of the owner's stands there.
// Nor is a step another agent does, a held issue, the merge or a done issue.
//
// The control: an OwnersPlace with no guard of its own for admitted reads admitted as the owner's
// place.
func TestTheOwnersPlaceIsAPlaceTheOwnerWorksAndNeverAdmitted(t *testing.T) {
	t.Parallel()
	held := placedIssue(phase.Held, claim.RoleTester, claim.RoleArchitect)
	held.Hold = &Hold{From: phase.Testing, Reason: HoldTaskStopped}
	for _, tc := range []struct {
		name  string
		issue Issue
		want  bool
	}{
		{"admitted, which the architect works as itself", placedIssue(phase.Admitted, "", ""), false},
		{"the default acceptance of an issue with no plan rows", placedIssue(phase.Accepting, "", ""), true},
		{"the owner's step tester:owner", placedIssue(phase.Testing, claim.RoleTester, claim.RoleArchitect), true},
		{"the owner's retro", placedIssue(phase.Retro, "", claim.RoleArchitect), true},
		{"a step another agent does", placedIssue(phase.Testing, claim.RoleTester, claim.RoleTester), false},
		{"the owner's step tester:owner, held", held, false},
		{"the merge", placedIssue(phase.Merging, "", ""), false},
		{"a done issue", placedIssue(phase.Done, "", ""), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tc.issue.OwnersPlace(); got != tc.want {
				t.Fatalf("OwnersPlace() of %s at %s (step %q, place %q) = %t, want %t", tc.issue.Key, tc.issue.Phase, tc.issue.StepRole,
					tc.issue.PlaceRole, got, tc.want)
			}
		})
	}
}

// The worker of the step an issue's task stands at, as a message to it is addressed
// (Issue.StepWorker): at a place the owner works, the step's own role, on whose phases row the
// owner's run raises its entry, and the owner's claim (OwnerClaim); everywhere else the role RoleAt
// answers and no claim, for that role's phases row to name. At admitted, which the architect works
// as itself and where no step of the owner's stands, it is the architect with no claim, as RoleAt
// answers there. So is the default acceptance of an issue with no plan rows, which the architect
// works on its own row. An owner's step read at another phase is that phase's role.
//
// The control: a StepWorker that reads every place whose role is the architect as the owner's
// addresses the owner's claim at admitted.
func TestTheStepWorkerIsTheOwnerAtItsOwnPlaceAndTheRolesRowElsewhere(t *testing.T) {
	t.Parallel()
	owner, err := OwnerClaim(placedIssue(phase.Admitted, "", ""))
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		issue Issue
		at    phase.Phase
		role  claim.Role
		claim claim.Token
	}{
		{"admitted, which the architect works as itself", placedIssue(phase.Admitted, "", ""), phase.Admitted, claim.RoleArchitect, ""},
		{"the default acceptance of an issue with no plan rows", placedIssue(phase.Accepting, "", ""), phase.Accepting, claim.RoleArchitect, ""},
		{"the owner's step tester:owner", placedIssue(phase.Testing, claim.RoleTester, claim.RoleArchitect), phase.Testing, claim.RoleTester, owner},
		{"the owner's acceptance acceptance:owner", placedIssue(phase.Accepting, claim.RoleAcceptance, claim.RoleArchitect), phase.Accepting,
			claim.RoleAcceptance, owner},
		{"the owner's retro", placedIssue(phase.Retro, "", claim.RoleArchitect), phase.Retro, claim.RoleImplementer, owner},
		{"a step another agent does", placedIssue(phase.Testing, claim.RoleTester, claim.RoleTester), phase.Testing, claim.RoleTester, ""},
		{"a step of a role of the deployment", placedIssue(phase.Step, "checker", "checker"), phase.Step, "checker", ""},
		{"the owner's step read at another phase", placedIssue(phase.Testing, claim.RoleTester, claim.RoleArchitect), phase.Implementing,
			claim.RoleImplementer, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			role, token, err := tc.issue.StepWorker(tc.at)
			if err != nil || role != tc.role || token != tc.claim {
				t.Fatalf("StepWorker(%s) = %s, %q, %v; want %s, %q", tc.at, role, token, err, tc.role, tc.claim)
			}
		})
	}
}
