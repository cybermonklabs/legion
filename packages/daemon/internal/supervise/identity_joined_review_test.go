package supervise

// identity_joined_review_test.go holds the test that a review role takes its phase task with no
// adoption while the tester is in a turn, and that every other role still adopts and holds other
// adoptions, beside the adoption tests of identity_test.go.

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A review role takes its phase task without adoption beside the tester's turn. It works in the
// issue's one workspace, as every role does, so its own turn holds the adoption a writer's phase
// task makes, as the daemon's claimInTurn reads every non-architect turn and every send in flight.
// Every other role still adopts and holds other adoptions while working. The test's issueInTurn
// copies that rule of the daemon's, since supervise cannot import the daemon package; the daemon's
// own rule is held by internal/daemon's TestReviewProcessesProtectTheSharedCheckout.
func TestAJoinedReviewerTakesItsTaskWhileTheTesterIsInATurn(t *testing.T) {
	deployment := plan.Deployment{Roles: plan.BuiltinRoles()}
	deployment.Roles["security-reviewer"] = plan.RoleDef{Name: "security-reviewer", Type: plan.TypeReview}
	deployment.Roles["checker"] = plan.RoleDef{Name: "checker", Type: plan.TypeTesting}
	commits := deployment.CommitsOf(nil)

	const (
		issue          = "LEGION-209"
		reviewerToken  = claim.Token("legion-LEGION-209-reviewer")
		deployRevToken = claim.Token("legion-LEGION-209-security-reviewer")
		plannerToken   = claim.Token("legion-LEGION-209-planner")
		mergerToken    = claim.Token("legion-LEGION-209-merger")
		checkerToken   = claim.Token("legion-LEGION-209-checker")
	)

	var machines []*Machine
	issueInTurn := func(of string, except claim.Token) (claim.Token, bool) {
		for _, m := range machines {
			view := m.View()
			if view.Token == except || view.Issue != of {
				continue
			}
			if view.SendInFlight || (view.Role != claim.RoleArchitect && view.State == StateWorking) {
				return view.Token, true
			}
		}
		return "", false
	}

	readyClaim := func(token claim.Token, role claim.Role) *harness {
		t.Helper()
		h := newHarnessOf(t, Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: issue, Role: role, State: StateQueued})
		h.deps.Identity = func(_ context.Context, r claim.Role, _ string) (runtime.GitIdentity, error) {
			return runtime.GitIdentity{Name: "legion-" + string(r) + "[bot]", Email: string(r) + "@example.invalid"}, nil
		}
		h.deps.RoleCommits = commits
		h.deps.IssueInTurn = issueInTurn
		h.restart()
		h.reach(StateReady)
		machines = append(machines, h.m)
		return h
	}

	implementer := readyClaim(testToken, claim.RoleImplementer)
	tester := readyClaim(testerToken, claim.RoleTester)
	reviewer := readyClaim(reviewerToken, claim.RoleReviewer)
	deployRev := readyClaim(deployRevToken, "security-reviewer")
	planner := readyClaim(plannerToken, claim.RolePlanner)
	merger := readyClaim(mergerToken, claim.RoleMerger)
	checker := readyClaim(checkerToken, "checker")

	// 1. While the implementer is in a turn, the tester's phase task is held with no adoption.
	implementer.must(RequestDeliver{Claim: testToken, Task: "implement the plan", Phase: phase.Implementing, Generation: 5})
	implementer.wantPrompts(1)
	implementer.wantCalls("AdoptWorkingCopy", 1)
	implementer.must(StreamTurnStart{Claim: testToken})
	implementer.wantState(StateWorking)

	tester.must(RequestDeliver{Claim: testerToken, Task: "test the branch", Phase: phase.Testing, Generation: 5})
	tester.wantPrompts(0)
	tester.wantCalls("AdoptWorkingCopy", 0)

	// The implementer's turn ends; the tester takes its phase task with one adoption and starts its turn.
	implementer.must(StreamTurnEnd{Claim: testToken})
	tester.must(IssueTurnEnded{Claim: testerToken})
	tester.wantPrompts(1)
	tester.wantCalls("AdoptWorkingCopy", 1)
	tester.must(StreamTurnStart{Claim: testerToken})
	tester.wantState(StateWorking)

	// 2. While the tester is in its turn, the joined reviewer takes its phase task at once with no
	// adoption, and so does a deployment review role.
	reviewer.must(RequestDeliver{Claim: reviewerToken, Task: "review the head", Phase: phase.Testing, Generation: 5})
	if prompts := reviewer.wantPrompts(1); !strings.Contains(prompts[0].Message, "review the head") {
		t.Fatalf("the reviewer was prompted %+v while the tester was in a turn, want its phase task", prompts)
	}
	reviewer.wantCalls("AdoptWorkingCopy", 0)
	reviewer.must(StreamTurnStart{Claim: reviewerToken})
	reviewer.wantState(StateWorking)

	deployRev.must(RequestDeliver{Claim: deployRevToken, Task: "security review", Phase: phase.Step, Generation: 5})
	if prompts := deployRev.wantPrompts(1); prompts[0].Message != "security review" {
		t.Fatalf("the deployment review role was prompted %+v while the tester was in a turn, want its phase task", prompts)
	}
	deployRev.wantCalls("AdoptWorkingCopy", 0)
	deployRev.must(StreamTurnStart{Claim: deployRevToken})
	deployRev.wantState(StateWorking)

	// 3. The tester's turn ends while the reviewer and the deployment review role remain in their
	// turns. Their turns hold the shared checkout: the tester's next phase task waits with no
	// adoption until both turns end, and is then adopted and sent once. Once that turn ends, the
	// implementer's next phase task is adopted and sent at once.
	tester.must(StreamTurnEnd{Claim: testerToken})

	tester.must(RequestDeliver{Claim: testerToken, Task: "test the head again", Phase: phase.Testing, Generation: 5})
	tester.wantPrompts(1)
	tester.wantCalls("AdoptWorkingCopy", 1)

	reviewer.must(StreamTurnEnd{Claim: reviewerToken})
	tester.must(IssueTurnEnded{Claim: testerToken})
	tester.wantPrompts(1)
	tester.wantCalls("AdoptWorkingCopy", 1)

	deployRev.must(StreamTurnEnd{Claim: deployRevToken})
	tester.must(IssueTurnEnded{Claim: testerToken})
	if prompts := tester.wantPrompts(2); prompts[1].Message != "test the head again" {
		t.Fatalf("the tester was prompted %+v once the review roles' turns ended, want its phase task", prompts)
	}
	tester.wantCalls("AdoptWorkingCopy", 2)
	tester.must(StreamTurnStart{Claim: testerToken})
	tester.wantState(StateWorking)
	tester.must(StreamTurnEnd{Claim: testerToken})

	implementer.must(RequestDeliver{Claim: testToken, Task: "address findings", Phase: phase.Implementing, Generation: 5})
	if prompts := implementer.wantPrompts(2); prompts[1].Message != "address findings" {
		t.Fatalf("the implementer was prompted %+v while no role was in a turn, want its phase task at once", prompts)
	}
	implementer.wantCalls("AdoptWorkingCopy", 2)
	implementer.must(StreamTurnStart{Claim: testToken})
	implementer.wantState(StateWorking)

	// End the implementer's turn so planner, merger and a non-review deployment role can be checked.
	implementer.must(StreamTurnEnd{Claim: testToken})

	// 4. Planner, merger and a non-review deployment role still adopt and hold other adoptions.
	testerPrompts, testerAdoptions := 2, 2
	for _, tc := range []struct {
		name   string
		holder *harness
		phase  phase.Phase
	}{
		{"planner", planner, phase.Planning},
		{"merger", merger, phase.Merging},
		{"deployment testing role", checker, phase.Step},
	} {
		tc.holder.must(RequestDeliver{Claim: tc.holder.token, Task: tc.name + " work", Phase: tc.phase, Generation: 5})
		tc.holder.wantPrompts(1)
		tc.holder.wantCalls("AdoptWorkingCopy", 1)
		tc.holder.must(StreamTurnStart{Claim: tc.holder.token})
		tc.holder.wantState(StateWorking)

		tester.must(RequestDeliver{Claim: testerToken, Task: "test after " + tc.name, Phase: phase.Testing, Generation: 5})
		tester.wantPrompts(testerPrompts)
		tester.wantCalls("AdoptWorkingCopy", testerAdoptions)

		tc.holder.must(StreamTurnEnd{Claim: tc.holder.token})
		tester.must(IssueTurnEnded{Claim: testerToken})
		testerPrompts++
		testerAdoptions++
		tester.wantPrompts(testerPrompts)
		tester.wantCalls("AdoptWorkingCopy", testerAdoptions)
		tester.must(StreamTurnStart{Claim: testerToken})
		tester.must(StreamTurnEnd{Claim: testerToken})
	}
}
