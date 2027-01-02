package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/credential"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestAnArchitectsGrantIsRefusedBeforeTheClaimIsLookedUp(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	grants := credential.New(nil)
	server := func(withRecord bool) http.Handler {
		opts := Options{Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
			Controller: h.store, Grants: grants, Releaser: h.runtime, Trees: h.store}
		if withRecord {
			opts.Pool, opts.Record = h.store.Pool(), record.NewStore()
		}
		return NewServer("127.0.0.1", 8437, opts).Handler
	}
	withRecord, withoutRecord := server(true), server(false)
	h.handler = withRecord
	architect := treeArchitect(t, h)
	for _, op := range agentDoorActions {
		for _, named := range []string{"", "legion-legion-legion-209-tester"} {
			t.Run(op.name+"/claim "+named, func(t *testing.T) {
				h.handler = withRecord
				architectGrant, controllerGrantID := architect.grant(t), controllerGrant(t, h).GrantID
				h.handler = withoutRecord
				ask := func(grant string) ClaimRequest {
					return ClaimRequest{GrantID: grant, Issue: "LEGION-209", Role: string(claim.RoleImplementer), Claim: named}
				}
				refusedSaying(t, h.request(http.MethodPost, op.route, ask(architectGrant), nil),
					http.StatusForbidden, "CONTROLLER_REQUIRED", op.as.name+" requires a controller grant")
				recorder := h.request(http.MethodPost, op.route, ask(controllerGrantID), nil)
				if recorder.Code != http.StatusInternalServerError || !strings.Contains(recorder.Body.String(), "CLAIM_TOKEN_FAILED") {
					t.Fatalf("the controller's %s on a daemon that cannot read the record = %d %s, want 500 CLAIM_TOKEN_FAILED: the lookup runs once the grant passes",
						op.name, recorder.Code, recorder.Body)
				}
			})
		}
	}
}
