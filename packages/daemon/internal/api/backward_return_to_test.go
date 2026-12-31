package api

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func TestTheBackwardRouteTakesAPlanRoleAndReturnTo(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	one, two, zero := 1, 2, 0
	t.Run("the checker's move", func(t *testing.T) {
		h, facts, _ := newArchitectHarness(t, nil, nil)
		seedCheckerStep(t, h, key)
		seedIssueAt(t, h, key, phase.Step)
		checker := newLiveClaim(t, h, key, "checker")

		answer := h.request(http.MethodPost, "/legion/v1/phase/backward", PhaseBackwardRequest{GrantID: checker.grant(t), To: phase.Implementing,
			Reason: "the build is broken", ReturnTo: &one}, nil)

		if answer.Code != http.StatusOK {
			t.Fatalf("the checker's move = %d %s, want 200", answer.Code, answer.Body)
		}
		want := []intake.Fact{intake.BackwardMove{Issue: key, Requester: "checker", To: phase.Implementing, Reason: "the build is broken", ReturnTo: 1, By: checker.token, Generation: 1, Task: "a"}}
		if got := facts.recorded(); !reflect.DeepEqual(got, want) {
			t.Fatalf("facts = %#v, want %#v", got, want)
		}
	})
	t.Run("the checker's move names the entry its claim serves", func(t *testing.T) {
		h, facts, _ := newArchitectHarness(t, nil, nil)
		seedCheckerStep(t, h, key)
		seedIssueAt(t, h, key, phase.Step)
		checker := newLiveClaim(t, h, key, "checker")
		takeTask(t, h, checker.token, "outbox:77", "check "+key, 2, 1)

		answer := h.request(http.MethodPost, "/legion/v1/phase/backward", PhaseBackwardRequest{GrantID: checker.grant(t), To: phase.Implementing,
			Reason: "the build is broken"}, nil)

		if answer.Code != http.StatusOK {
			t.Fatalf("the checker's move = %d %s, want 200", answer.Code, answer.Body)
		}
		want := []intake.Fact{intake.BackwardMove{Issue: key, Requester: "checker", To: phase.Implementing, Reason: "the build is broken", By: checker.token, Generation: 1, PhaseEntry: 2, Task: "a"}}
		if got := facts.recorded(); !reflect.DeepEqual(got, want) {
			t.Fatalf("facts = %#v, want %#v", got, want)
		}
	})
	t.Run("the owner's move", func(t *testing.T) {
		h, facts, _ := newArchitectHarness(t, nil, nil)
		seedIssueAt(t, h, key, phase.Accepting)
		architect := newLiveClaim(t, h, key, claim.RoleArchitect)

		answer := h.request(http.MethodPost, "/legion/v1/phase/backward", PhaseBackwardRequest{GrantID: architect.grant(t), Issue: key, To: phase.Step,
			Reason: "the check missed a case", ReturnTo: &two}, nil)

		if answer.Code != http.StatusOK {
			t.Fatalf("the owner's move = %d %s, want 200", answer.Code, answer.Body)
		}
		want := []intake.Fact{intake.BackwardMove{Issue: key, Requester: claim.RoleArchitect, To: phase.Step, Reason: "the check missed a case", ReturnTo: 2,
			By: architect.token, Generation: 1, Entry: openStepOf(t.Context(), t, h, key)}}
		if got := facts.recorded(); !reflect.DeepEqual(got, want) {
			t.Fatalf("facts = %#v, want %#v", got, want)
		}
	})
	t.Run("returnTo 0", func(t *testing.T) {
		h, facts, _ := newArchitectHarness(t, nil, nil)
		seedCheckerStep(t, h, key)
		seedIssueAt(t, h, key, phase.Step)
		checker := newLiveClaim(t, h, key, "checker")

		answer := h.request(http.MethodPost, "/legion/v1/phase/backward", PhaseBackwardRequest{GrantID: checker.grant(t), To: phase.Implementing,
			Reason: "the build is broken", ReturnTo: &zero}, nil)

		assertFailureText(t, answer, http.StatusBadRequest, "INVALID_RETURN_TO",
			"returnTo is 0, and it names a step of the task by its place, 1 for its first; nothing was recorded")
		if got := facts.recorded(); len(got) != 0 {
			t.Fatalf("a refused move recorded %#v, want nothing", got)
		}
	})
}
