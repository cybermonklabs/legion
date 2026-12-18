package api

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A caller at the daemon's own contract reads LEGION-220's `startWaitsForPod` as an object of the
// start's role and the token of the claim it acts on; a caller below startWaitTokenContract, at
// startWaitsForPodContract, reads it as the role alone (withoutStartWaitTokens); and a caller below
// startWaitsForPodContract reads it on neither route (withoutStartWaitsForPod), since a reader of an
// older contract parses the issue with a strict schema and refuses the whole body for a key it does
// not name. Each contract's exact value is asserted, so a band that served the wrong shape, or kept
// the key where it drops it, fails.
func TestACallerBelowTheStartWaitsForPodEntryIsServedNoIssueWithTheKey(t *testing.T) {
	t.Parallel()
	state := populatedState(t)
	if waiting := state.Issues["LEGION-220"].StartWaitsForPod; len(waiting) != 1 || waiting[0].Role != "checker" {
		t.Fatalf("the populated state's LEGION-220 names %v as waiting for its pod, want the checker's start: this test proves nothing", waiting)
	}
	handler := stateServer(t, state, podClaims(0))
	object := []any{map[string]any{"role": "checker", "token": "legion-legion-legion-220-checker"}}
	roleOnly := []any{"checker"}
	for _, tc := range []struct {
		name     string
		remote   string
		contract int
		want     any // the exact `startWaitsForPod` served, or nil where the key is absent
	}{
		{name: "a caller in no pod stating no contract, served this daemon's own body", remote: "192.0.2.1:41000", want: object},
		{name: "a caller at startWaitTokenContract", remote: "192.0.2.1:41000", contract: entryNumber(startWaitTokenContract), want: object},
		{name: "a caller just below startWaitTokenContract", remote: "192.0.2.1:41000", contract: entryNumber(startWaitTokenContract) - 1, want: roleOnly},
		{name: "a pod at startWaitsForPodContract, below the start-wait token entry", remote: statePodAddr + ":41000", contract: entryNumber(startWaitsForPodContract), want: roleOnly},
		{name: "a pod below startWaitsForPodContract", remote: statePodAddr + ":41000", contract: entryNumber(startWaitsForPodContract) - 1, want: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inState, listed := issueViews(t, stateStating(t, handler, tc.remote, tc.contract))["LEGION-220"]
			if !listed {
				t.Fatalf("the state at contract %d serves no LEGION-220", tc.contract)
			}
			var inRecord map[string]any
			if err := json.Unmarshal(recordOf(t, handler, tc.remote, "LEGION-220", tc.contract), &inRecord); err != nil {
				t.Fatalf("decode the record of LEGION-220 at contract %d: %v", tc.contract, err)
			}
			for route, issue := range map[string]map[string]any{"state": inState, "record": inRecord} {
				waiting, carried := issue["startWaitsForPod"]
				if carried != (tc.want != nil) {
					t.Errorf("the %s at contract %d carries LEGION-220's startWaitsForPod: %v, want %v", route, tc.contract, carried, tc.want != nil)
					continue
				}
				if tc.want != nil && !reflect.DeepEqual(waiting, tc.want) {
					t.Errorf("the %s at contract %d serves LEGION-220's startWaitsForPod %#v, want %#v", route, tc.contract, waiting, tc.want)
				}
			}
		})
	}
}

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
