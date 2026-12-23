package api

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The completion the route applies names the run its claim serves beside the issue's generation,
// and the workflow core takes it on that run: the implementer's completion moves its issue on to
// testing. A completion that named no run would be the core's completion of no run, refused.
func TestACompletionNamesTheRunItsClaimServesAndTheCoreTakesIt(t *testing.T) {
	t.Parallel()
	h, _, facts := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	seedPullRequest(t, h, "LEGION-208", headSHA)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)

	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA,
		Report: implementer.report("implement", 1)}))
	if fact := lastCompletion(t, facts); fact.Generation != 1 || fact.Serving != 1 || fact.ClaimHolds != "" {
		t.Fatalf("the completion applied names generation %d, serving %d, the claim holding %q; want generation 1 and run 1 served, holding nothing to say",
			fact.Generation, fact.Serving, fact.ClaimHolds)
	}
	assertIssuePhase(t, h, phase.Testing)
}

// The completion of the role's own claim says so, which the workflow core reads where a completion
// names no task; a claim of another role, or a numbered agent of the role, is not the role's own.
func TestACompletionSaysWhetherItsClaimIsTheRolesOwn(t *testing.T) {
	t.Parallel()
	h, _, facts := newEntryHarness(t)
	seedIssueAt(t, h, "LEGION-208", phase.Implementing)
	seedPullRequest(t, h, "LEGION-208", headSHA)
	implementer := newLiveClaim(t, h, "LEGION-208", claim.RoleImplementer)

	completion(t, h.complete(HandoffCompleteRequest{GrantID: implementer.grant(t), Summary: "implemented", Commit: headSHA,
		Report: implementer.report("implement", 1)}))
	if fact := lastCompletion(t, facts); !fact.OwnClaim {
		t.Fatalf("the completion of the implementer's own claim %s applied with OwnClaim false", implementer.token)
	}

	issue := record.Issue{Key: "LEGION-208", Project: testProject}
	numbered, err := claim.AgentToken(testProject, issue.Key, claim.Agent("implementer-2"))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name  string
		role  claim.Role
		token claim.Token
	}{
		{"a numbered agent of the role", claim.RoleImplementer, numbered},
		{"another role's own claim working the step", claim.RoleTester, implementer.token},
	} {
		if ownClaim(issue, c.role, c.token) {
			t.Errorf("%s (%s as %s) reads as the role's own claim", c.name, c.token, c.role)
		}
	}
}
