package api

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestASecretRouteDoesNotActForAGenerationThatBeganAfterItsAuthentication(t *testing.T) {
	t.Parallel()
	const session = "ses_implementer"
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	for _, tc := range []struct {
		name    string
		prepare func(t *testing.T, h *harness, machine *supervise.Machine, token claim.Token, generation uint64)
		request func(t *testing.T, h *harness, token claim.Token, old claim.RegisterResponse, advance func()) func() *httptest.ResponseRecorder
	}{
		{"ready", nil, func(t *testing.T, h *harness, token claim.Token, old claim.RegisterResponse, advance func()) func() *httptest.ResponseRecorder {
			h.serveWith(Options{Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, Log: quiet,
				RoleHoldersChanged: func(context.Context, supervise.Claim) error { advance(); return nil }})
			return func() *httptest.ResponseRecorder {
				return h.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
					ClaimToken: token, SessionID: session, Secret: old.Secret, Generation: old.Generation + 1,
				}, nil)
			}
		}},
		{"exit", nil, func(t *testing.T, h *harness, token claim.Token, old claim.RegisterResponse, advance func()) func() *httptest.ResponseRecorder {
			machine, _ := h.supervisor.Machine(token)
			if err := machine.Handle(h.ctx, supervise.RequestReady{Claim: token, Generation: old.Generation, Session: session}); err != nil {
				t.Fatalf("ready at generation %d: %v", old.Generation, err)
			}
			checked := false
			h.serveWith(Options{Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, Log: quiet,
				PluginRelaunchable: true,
				NoPluginInstall: func(supervise.Claim) bool {
					if !checked {
						checked = true
						advance()
					}
					return true
				}})
			return func() *httptest.ResponseRecorder {
				return h.request(http.MethodPost, "/legion/v1/claims/exit", claim.ExitRequest{
					ClaimToken: token, SessionID: session, Secret: old.Secret, Generation: old.Generation + 1, Reason: "phase complete",
				}, nil)
			}
		}},
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
=======
		{"ready for update", func(t *testing.T, h *harness, machine *supervise.Machine, token claim.Token, generation uint64) {
			if err := machine.Handle(h.ctx, supervise.RequestReady{Claim: token, Generation: generation, Session: session}); err != nil {
				t.Fatalf("ready at generation %d: %v", generation, err)
			}
			if err := machine.Handle(h.ctx, supervise.PodUpdateOpen{Claim: token, Round: testUpdateRound, Reasons: "image"}); err != nil {
				t.Fatalf("open the update round: %v", err)
			}
		}, func(t *testing.T, h *harness, token claim.Token, old claim.RegisterResponse, _ func()) func() *httptest.ResponseRecorder {
			h.serveWith(Options{Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, Log: quiet})
			return func() *httptest.ResponseRecorder {
				return h.readyForUpdate(claim.ReadyForUpdateRequest{
					ClaimToken: token, SessionID: session, Secret: old.Secret, Generation: old.Generation + 1,
					Round: testUpdateRound, Head: "9f1c0a7d4b2e6f8a3c5d1e7b9a0f2c4d6e8b1a35",
				})
			}
		}},
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarnessUnrelaunchable(t)
			token, boot := h.launch("LEGION-209", claim.RoleImplementer)
			old := h.registerContract(boot, session, DaemonAPIVersion()-1, false)
			machine, ok := h.supervisor.Machine(token)
			if !ok {
				t.Fatal("no machine for the implementer")
			}
			var advanced supervise.Claim
			advance := func() {
				current := h.registered(h.relaunch(token), session)
				if current.Generation != old.Generation+1 {
					t.Fatalf("the relaunch registered generation %d, want %d", current.Generation, old.Generation+1)
				}
				if tc.prepare != nil {
					tc.prepare(t, h, machine, token, current.Generation)
				}
				advanced = machine.Claim()
			}
			send := tc.request(t, h, token, old, advance)
			before := machine.Claim()
			response := send()
			if response.Code != claim.StaleGeneration.Status && advanced.Generation == old.Generation+1 {
				t.Fatalf("the secret of generation %d acted after generation %d began during its request: HTTP %d %s, want the refusal %q",
					old.Generation, advanced.Generation, response.Code, response.Body, claim.StaleGeneration.Message)
			}
			wantRefusal(t, response, claim.StaleGeneration.Status, claim.StaleGeneration.Message)
			if advanced.Generation != 0 {
				t.Fatalf("the request went on after its authentication, where generation %d began, before it was refused for its generation", advanced.Generation)
			}
			if after := machine.Claim(); after.Generation != before.Generation || after.State != before.State || after.UpdateSignalledAt != nil {
				t.Fatalf("the claim after the refused request = %+v, want it as it was: %+v", after, before)
			}
		})
	}
}
