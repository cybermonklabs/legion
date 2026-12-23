package api

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// withoutStartWaitTokens serves each waiting start as its role alone, each role once and in the order
// of its first start, whatever claim it acts on: an issue whose starts are the tester's own claim, the
// implementer's own, then a second agent of the tester (`tester-2`) is served `tester`, `implementer`,
// in that order. The repeated role sits around the other, so first-start order (`tester`,
// `implementer`) differs from both last-start order and alphabetical order (`implementer`, `tester`).
// The controls are the band keeping an entry per claim, which serves `tester` twice, and a band that
// orders by last start or by name, which serves `implementer` first.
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

// StartWaitView.UnmarshalJSON reads the role alone a daemon below startWaitTokenContract serves, as
// the start of that role with no token, so `legion state` reads such a daemon's whole state. The
// control is the reader taking only the object form, which would fail the role-alone decode.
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
