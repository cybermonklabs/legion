package api

//ci:reads tests/models/issue-pod/** TestIssuePodModelAgreesWithTheCode checks the actual authenticated completion decoder

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/modelreplay"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	evidence "github.com/sjawhar/legion/daemon/internal/podmodelevidence"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestIssuePodModelAgreesWithTheCode(t *testing.T) {
	for _, tc := range []struct {
		name  string
		steps int
	}{{"old_completion", 4}, {"current_completion", 2}, {"round_completion", 4}} {
		t.Run(tc.name, func(t *testing.T) {
			var h *harness
			var caller liveClaim
			var grant string
			evidence.Replay(t, tc.name, tc.steps, func(state modelreplay.State, event string, want modelreplay.Record) error {
				if state.Index == 0 {
					h, _ = newHandoffHarness(t, newHandoffGitHub(t), nil, nil)
					seedIssueAt(t, h, "LEGION-208", phase.Testing)
					caller = newLiveClaim(t, h, "LEGION-208", claim.RoleTester)
					grant = caller.grant(t)
				}
				switch event {
				case "init", "stutter", "unknown-field":
				case "turn": // newLiveClaim already established the real task's turn, before minting the grant.
				case "old-contract":
					// Seed the saved registration of an older daemon, then restore the real machine from it.
					// Re-registering through the live route here would test stale-registration relaunch instead.
					c := h.stored(caller.token)
					c.PluginContract = DaemonAPIVersion() - 1
					if err := h.store.PutClaim(h.ctx, c); err != nil {
						return err
					}
					h.supervisor.restart(t, caller.token)
				case "legacy-round":
					m, ok := h.supervisor.Machine(caller.token)
					if !ok {
						return fmt.Errorf("the API fixture lost its caller")
					}
					if err := m.Handle(h.ctx, supervise.PodUpdateOpen{Claim: caller.token, Round: "pod:model-pod", Reasons: "model round"}); err != nil {
						return err
					}
				case "completion":
					body := map[string]any{"grantId": grant, "summary": "model completion", "verdict": "pass", "modelUnknown": true, "ready": false}
					response := h.request(http.MethodPost, "/legion/v1/handoff/complete", body, nil)
					expected := evidence.Number(t, want, "completion")
					if response.Code != expected {
						return fmt.Errorf("completion status: Go=%d body=%s model=%d", response.Code, response.Body.String(), expected)
					}
				default:
					return fmt.Errorf("interface gap: completion API input %q", event)
				}
				return nil
			})
		})
	}
}
