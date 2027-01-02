package daemon

import (
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func staleIdleClaims(t *testing.T, n int) []supervise.Claim {
	t.Helper()
	project, _ := claim.ProjectToken("legion")
	var claims []supervise.Claim
	for i := range n {
		issue := fmt.Sprintf("LEGION-%d", i+1)
		token, err := claim.NewToken(project, issue, claim.RoleImplementer)
		if err != nil {
			t.Fatal(err)
		}
		claims = append(claims, supervise.Claim{
			Token: token, Project: project, Tree: issue, Issue: issue, Role: claim.RoleImplementer,
			Generation: 1, State: supervise.StateIdle, Session: "ses_" + issue, SessionFile: "/sessions/" + issue + ".jsonl",
			Locator: pluginTestLocator(token), Pending: owedTask(token),
		})
	}
	return claims
}

func grantedAfter(gate *supervise.RefreshGate, limit int) int {
	granted := 0
	for granted <= limit && gate.Admit() != nil {
		granted++
	}
	return granted
}
