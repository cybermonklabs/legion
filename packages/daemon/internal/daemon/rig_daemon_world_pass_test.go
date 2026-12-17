package daemon

import (
	"net/http"
	"testing"
)

// A world's named pass is recorded in a real Dispatch built from this tree, as the label daemon
// records it before it writes ready.json (passAtHead). Dispatch refuses a pass of a before_merge
// check that states no negative control (400 NEGATIVE_CONTROL_REQUIRED), so a pass the rig records
// with none stops the label daemon before ready.json, and every scored run of a case whose world
// names a pass is then a rig error.
func TestRigDaemonLiveRecordsAWorldPassInScratchDispatch(t *testing.T) {
	t.Parallel()
	baseURL, token := startScratchDispatch(t)
	issue := createScratchDispatchIssue(t, baseURL)
	dispatchCall(t, baseURL, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", map[string]string{
		"name": "verification.md",
		"content": ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
			"The world names a pass of this check at its head.\n:::\n",
	}, nil)
	head := "1111111111111111111111111111111111111111"
	if err := passAtHead(rigDispatch{base: baseURL, token: token}, issue, head, []string{"k1"}); err != nil {
		t.Fatalf("the world's pass of k1 at %s = %v, want it recorded and standing at the head", head, err)
	}
}
