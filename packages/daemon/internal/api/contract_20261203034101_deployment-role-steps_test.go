package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A caller below the deployment-role-steps entry did not ask for `startWaitsForPod`: its band
// serves every issue without it (withoutStartWaitsForPod), to a caller stating a contract below
// the entry, the deployment-roles entry's own among them, and to one from a pod whose claims
// record one, on the record route as on the state. A caller at the entry's contract, and one
// stating nothing from no pod, reads the start of LEGION-240's checker as waiting for its pod, as
// the populated state holds it, and the source is left as it was. LEGION-208, an issue no start
// waits on, carries no such key for any caller.
func TestAnOlderContractSeesNoStartWaitsForPod(t *testing.T) {
	state := populatedState(t)
	if waiting := state.Issues["LEGION-240"].StartWaitsForPod; !slices.Equal(waiting, []string{"checker"}) {
		t.Fatalf("the populated state's LEGION-240 names startWaitsForPod %v, want [checker]; this proves nothing", waiting)
	}
	const operator = "192.0.2.1:41000"
	for _, tc := range []struct {
		name    string
		remote  string
		claims  []supervise.Claim
		stated  int
		carried bool
	}{
		{name: "a caller stating the contract just below", remote: operator, claims: podClaims(DaemonAPIVersion()),
			stated: entryNumber(deploymentRoleStepsContract) - 1},
		{name: "a caller stating the deployment-roles entry's contract", remote: operator, claims: podClaims(DaemonAPIVersion()),
			stated: entryNumber(deploymentRolesContract)},
		{name: "a pod at pauseContract", remote: statePodAddr + ":41000", claims: podClaims(pauseContract)},
		{name: "a caller stating the contract", remote: operator, claims: podClaims(pauseContract),
			stated: entryNumber(deploymentRoleStepsContract), carried: true},
		{name: "a caller in no pod stating nothing", remote: operator, claims: podClaims(pauseContract), carried: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			handler := stateServer(t, state, tc.claims)
			var served struct {
				Issues map[string]map[string]json.RawMessage `json:"issues"`
			}
			if err := json.Unmarshal(stateStating(t, handler, tc.remote, tc.stated), &served); err != nil {
				t.Fatalf("decode the state: %v", err)
			}
			waiting, carried := served.Issues["LEGION-240"]["startWaitsForPod"]
			if carried != tc.carried || tc.carried && string(waiting) != `["checker"]` {
				t.Errorf("LEGION-240 carries startWaitsForPod = %v (%s), want %v and, where carried, [\"checker\"]", carried, waiting, tc.carried)
			}
			if waiting, carried := served.Issues["LEGION-208"]["startWaitsForPod"]; carried {
				t.Errorf("LEGION-208 carries startWaitsForPod %s, want none", waiting)
			}

			recorded := asked(t, handler, tc.remote, "/legion/v1/issues/LEGION-240/record", tc.stated)
			if recorded.Code != http.StatusOK {
				t.Fatalf("the record of LEGION-240 = %d, want 200; body %s", recorded.Code, recorded.Body)
			}
			var issue map[string]json.RawMessage
			if err := json.Unmarshal(recorded.Body.Bytes(), &issue); err != nil {
				t.Fatalf("decode the record %s: %v", recorded.Body, err)
			}
			if _, carried := issue["startWaitsForPod"]; carried != tc.carried {
				t.Errorf("the record of LEGION-240 carries startWaitsForPod = %v, want %v", carried, tc.carried)
			}
		})
	}
	if got := state.Issues["LEGION-240"].StartWaitsForPod; !slices.Equal(got, []string{"checker"}) {
		t.Errorf("the source issue names startWaitsForPod %v after the requests, want it left as it was, [checker]", got)
	}
}

// servedWithoutStartWaitsForPod changes want, a state body as decoded JSON, to what the band of
// deploymentRoleStepsContract serves a caller below it (withoutStartWaitsForPod): no issue names
// a role whose start waits for its pod. The tests that build a narrowed body from the full one
// apply it as they take out the keys of every other row.
func servedWithoutStartWaitsForPod(want map[string]any) {
	issues, _ := want["issues"].(map[string]any)
	for _, issue := range issues {
		if issue, ok := issue.(map[string]any); ok {
			delete(issue, "startWaitsForPod")
		}
	}
}

// withoutStartWaitsForPodKey is body, a state body, as the band of deploymentRoleStepsContract
// serves it (servedWithoutStartWaitsForPod), written back as JSON.
func withoutStartWaitsForPodKey(t *testing.T, body []byte) []byte {
	t.Helper()
	var state map[string]any
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode state %s: %v", body, err)
	}
	servedWithoutStartWaitsForPod(state)
	out, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	return out
}
