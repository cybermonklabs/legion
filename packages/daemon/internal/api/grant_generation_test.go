package api

import (
	"io"
	"log/slog"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/credential"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

type relaunchingLookup struct {
	*testSupervisor
	after func()
}

func (s relaunchingLookup) Machine(token claim.Token) (*supervise.Machine, bool) {
	m, found := s.testSupervisor.Machine(token)
	if found && s.after != nil {
		s.after()
	}
	return m, found
}

func TestAGrantIsRefusedForTheSecretOfAGenerationThatEnded(t *testing.T) {
	t.Parallel()
	const session = "ses_implementer"
	h := newHarnessUnrelaunchable(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	held := h.registered(boot, session)
	advanced := false
	h.serveWith(Options{
		Supervisor: relaunchingLookup{testSupervisor: h.supervisor, after: func() {
			if advanced {
				return
			}
			advanced = true
			if next := h.registered(h.relaunch(token), session); next.Generation != held.Generation+1 {
				t.Errorf("the relaunch registered generation %d, want %d", next.Generation, held.Generation+1)
			}
		}},
		BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken, Controller: h.store,
		Grants: credential.New(nil), Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	response := h.request(http.MethodPost, "/legion/v1/grants",
		GrantRequest{SessionID: session, Secret: held.Secret, Tree: "LEGION-208", Issue: "LEGION-208"}, nil)

	if !advanced {
		t.Fatal("the claim did not begin its next generation during the request; the test proves nothing")
	}
	if response.Code != http.StatusForbidden {
		t.Fatalf("the grant for the secret of generation %d, which the relaunch ended, = %d %s, want 403: that secret authenticates nothing",
			held.Generation, response.Code, response.Body)
	}
}

func TestAGrantOfTheCurrentGenerationIsStillMinted(t *testing.T) {
	t.Parallel()
	const session = "ses_implementer"
	h := newHarnessUnrelaunchable(t)
	_, boot := h.launch("LEGION-208", claim.RoleImplementer)
	held := h.registered(boot, session)
	h.serveWith(Options{Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject,
		OperatorToken: testOperatorToken, Controller: h.store, Grants: credential.New(nil),
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))})

	response := h.request(http.MethodPost, "/legion/v1/grants",
		GrantRequest{SessionID: session, Secret: held.Secret, Tree: "LEGION-208", Issue: "LEGION-208"}, nil)

	if response.Code != http.StatusOK {
		t.Fatalf("the grant of generation %d, the one its secret authenticated, = %d %s, want 200",
			held.Generation, response.Code, response.Body)
	}
}

func TestAGrantIsRefusedWhenItsClaimBeginsAnotherGenerationDuringTheRequest(t *testing.T) {
	t.Parallel()
	const session = "ses_implementer"
	h := newHarnessUnrelaunchable(t)
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	held := h.registerContract(boot, session, DaemonAPIVersion()-1, false)
	advanced := false
	h.serveWith(Options{
		Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
		Controller: h.store, Grants: credential.New(nil), PluginRelaunchable: true,
		NoPluginInstall: func(supervise.Claim) bool {
			if !advanced {
				advanced = true
				if next := h.registered(h.relaunch(token), session); next.Generation != held.Generation+1 {
					t.Errorf("the relaunch registered generation %d, want %d", next.Generation, held.Generation+1)
				}
			}
			return true
		},
		Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})

	response := h.request(http.MethodPost, "/legion/v1/grants",
		GrantRequest{SessionID: session, Secret: held.Secret, Tree: "LEGION-208", Issue: "LEGION-208"}, nil)

	if !advanced {
		t.Fatal("the claim did not begin its next generation between the secret check and the mint; the test proves nothing")
	}
	wantRefusal(t, response, claim.StaleGeneration.Status, claim.StaleGeneration.Message)
}
