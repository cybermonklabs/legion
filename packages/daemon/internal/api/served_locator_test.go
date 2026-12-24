package api

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// A claim whose tmux pane holds a GitHub enrollment keeps it in the store, and neither the state's
// claim view nor the operator's carries it. The control is the claim's own locator, which keeps it.
func TestNoClaimViewServesThePanesGitHubEnrollment(t *testing.T) {
	t.Parallel()
	const enrollment = "0e9c3b52-7a41-4c8e-9d6f-2b1a8c4e5f70"
	locator := &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: "legion-legion-legion-208-implementer",
		Incarnation: "4242:1", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}, GitHubEnrollmentID: enrollment}
	c := supervise.Claim{Token: locator.Claim, State: supervise.StateReady, Locator: locator}
	for name, view := range map[string]any{"the state's claim view": ClaimViewOf(c), "the operator's claim view": operatorView(c, supervise.StepRecord{})} {
		body, err := json.Marshal(view)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if strings.Contains(string(body), enrollment) || !strings.Contains(string(body), `"pane":"%1"`) {
			t.Errorf("%s is %s, want the pane's locator without its GitHub enrollment", name, body)
		}
	}
	if locator.GitHubEnrollmentID != enrollment {
		t.Fatalf("serving the views changed the claim's own locator to %+v", locator)
	}
}
