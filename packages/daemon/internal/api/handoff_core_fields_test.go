package api

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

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
