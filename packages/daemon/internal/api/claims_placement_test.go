package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg/pgplan"
)

// If this test fails because it is brittle, delete it.
func TestTheGrantFindsItsClaimAmongTenThousandRetiredClaims(t *testing.T) {
	t.Parallel()
	h := newCredentialHarness(t, &tokenSource{})
	token, boot := h.launch("LEGION-208", claim.RoleImplementer)
	registration := h.registered(boot, "ses_implementer")
	machine, _ := h.supervisor.Machine(token)
	if err := machine.Handle(h.ctx, supervise.RequestReady{Claim: token, Generation: machine.Claim().Generation, Session: "ses_implementer"}); err != nil {
		t.Fatalf("ready: %v", err)
	}
	seedClaims(t, h, pgplan.ClaimsFixture, pgplan.PoisonClaims)
	own := GrantRequest{SessionID: "ses_implementer", Secret: registration.Secret, Tree: "LEGION-208", Issue: "LEGION-208"}
	with := func(change func(*GrantRequest)) GrantRequest {
		req := own
		change(&req)
		return req
	}
	for _, tc := range []struct {
		name   string
		req    GrantRequest
		status int
	}{
		{name: "its own claim", req: own, status: http.StatusOK},
		{name: "a wrong tree", req: with(func(r *GrantRequest) { r.Tree = "LEGION-209" }), status: http.StatusForbidden},
		{name: "a wrong issue", req: with(func(r *GrantRequest) { r.Issue = "LEGION-209" }), status: http.StatusForbidden},
		{name: "a wrong session", req: with(func(r *GrantRequest) { r.SessionID = "ses_other" }), status: http.StatusForbidden},
		{name: "a wrong secret", req: with(func(r *GrantRequest) { r.Secret = "not-the-secret" }), status: http.StatusForbidden},
	} {
		h.supervisor.claimsReads()
		recorder := h.request(http.MethodPost, "/legion/v1/grants", tc.req, nil)
		if recorder.Code != tc.status {
			t.Errorf("%s: the grant = %d, want %d; body %s", tc.name, recorder.Code, tc.status, recorder.Body)
		}
		if tc.status == http.StatusForbidden && !strings.Contains(recorder.Body.String(), "INVALID_SESSION_SECRET") {
			t.Errorf("%s: the refusal %s, want INVALID_SESSION_SECRET as on main", tc.name, recorder.Body)
		}
		want := []string{fmt.Sprintf("GrantClaim(%s, %s, %s)", tc.req.Issue, tc.req.Tree, tc.req.SessionID)}
		if reads := h.supervisor.claimsReads(); !slices.Equal(reads, want) {
			t.Errorf("%s: the grant made the claims reads %q, want %q", tc.name, reads, want)
		}
	}
	nul := with(func(r *GrantRequest) { r.Tree = "LEGION-\x00208" })
	if recorder := h.request(http.MethodPost, "/legion/v1/grants", nul, nil); recorder.Code != http.StatusBadRequest {
		t.Errorf("a grant whose tree holds a NUL = %d, want 400 from its decoder; body %s", recorder.Code, recorder.Body)
	}
}
