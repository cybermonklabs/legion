package api

import (
	"encoding/json"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func TestWithoutStartWaitTokensServesEachRoleOnce(t *testing.T) {
	t.Parallel()
	own, err := claim.NewToken("legion", "LEGION-208", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	tester, err := claim.NewToken("legion", "LEGION-208", claim.RoleTester)
	if err != nil {
		t.Fatal(err)
	}
	secondTester, err := claim.AgentToken("legion", "LEGION-208", "tester-2")
	if err != nil {
		t.Fatal(err)
	}
	issue := Issue{StartWaitsForPod: []StartWaitView{
		{Role: claim.RoleTester, Token: tester},
		{Role: claim.RoleImplementer, Token: own},
		{Role: claim.RoleTester, Token: secondTester},
	}}
	served, moved := withoutStartWaitTokens(issue)
	if !moved {
		t.Fatal("withoutStartWaitTokens reported no move for an issue whose starts hold tokens")
	}
	body, err := json.Marshal(served.StartWaitsForPod)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `["tester","implementer"]` {
		t.Errorf("withoutStartWaitTokens serves %s, want [\"tester\",\"implementer\"]: each role once, in first-start order, not alphabetical", body)
	}
}

func TestStartWaitViewUnmarshalsABareRole(t *testing.T) {
	t.Parallel()
	var v StartWaitView
	if err := json.Unmarshal([]byte(`"implementer"`), &v); err != nil {
		t.Fatalf("decode a bare role: %v", err)
	}
	if v.Role != claim.RoleImplementer || v.Token != "" {
		t.Errorf("a bare role decodes to %+v, want the implementer with no token", v)
	}
}
