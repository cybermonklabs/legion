package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
)

type tokenSource struct{}

func (tokenSource) Token(_ context.Context, role appauth.AppRole, _ string) (appauth.Lease, error) {
	name := "legion-implementer[bot]"
	if role == appauth.Review {
		name = "legion-reviewer[bot]"
	}
	return appauth.Lease{Token: "installation-token", ExpiresAt: time.Now().Add(time.Hour), Identity: appauth.GitIdentity{Name: name}}, nil
}

func (s tokenSource) ReadToken(ctx context.Context, role appauth.AppRole, _ string) (appauth.Lease, error) {
	lease, err := s.Token(ctx, role, "")
	lease.Token += "-read"
	return lease, err
}

func (tokenSource) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{"acme", "sjawhar"}, nil
}

func newCredentialHarness(t *testing.T, tokens appauth.Source) *harness {
	t.Helper()
	h := newHarness(t)
	h.handler = NewServer("127.0.0.1", 8437, Options{
		Steps:         config.DesignGateRootIssues.Steps(),
		Supervisor:    h.supervisor,
		BootTokens:    h.tokens,
		Project:       testProject,
		OperatorToken: testOperatorToken,
		Controller:    h.store,
		Grants:        credential.New(nil),
		Tokens:        tokens,
	}).Handler
	return h
}

func controllerGrant(t *testing.T, h *harness) GrantResponse {
	recorder := h.request(http.MethodPost, "/legion/v1/grants", map[string]any{}, http.Header{"Authorization": {"Bearer " + testOperatorToken}})
	if recorder.Code != http.StatusOK {
		t.Fatalf("controller grant = %d: %s", recorder.Code, recorder.Body)
	}
	var grant GrantResponse
	decodeInto(t, recorder, &grant)
	return grant
}

func TestAClaimsSessionGetsNoGrant(t *testing.T) {
	t.Parallel()
	h := newCredentialHarness(t, &tokenSource{})
	token, _ := h.launch("LEGION-208", claim.RoleImplementer)
	h.ready(token, "ses_implementer", 1)
	refused(t, h.request(http.MethodPost, "/legion/v1/grants", GrantRequest{SessionID: "ses_implementer", Secret: h.bootToken(token)}, nil),
		http.StatusForbidden, "INVALID_SESSION_SECRET")
	if stored := h.stored(token); len(stored.CapabilityHash) != 0 {
		t.Fatalf("the running claim keeps capability hash %x, want none: its agent proves nothing to the daemon", stored.CapabilityHash)
	}
}
