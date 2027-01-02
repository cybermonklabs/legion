package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestAControllersCompactionOfAKeyedStepGoesToTheAgentOfThatStep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		byClaim bool
	}{
		{name: "named by role"},
		{name: "named by claim", byClaim: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			h := newHarness(t)
			orders := &fakeOrders{done: true}
			keyed := freshSessionToken(t, "LEGION-209", claim.RoleImplementer)
			keyedTester(t, h, keyed)
			if _, err := h.store.OpenTreeLifecycle(ctx, testProject, "LEGION-208", treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatalf("open the lifecycle of LEGION-208: %v", err)
			}
			m, _, _, err := h.supervisor.Create(ctx, supervise.Claim{Token: keyed, Project: testProject, Tree: "LEGION-208", Issue: "LEGION-209",
				Role: claim.RoleTester, State: supervise.StateQueued})
			if err != nil {
				t.Fatalf("create key a's claim: %v", err)
			}
			if err := m.Handle(ctx, supervise.RequestSpawn{Claim: keyed}); err != nil {
				t.Fatalf("spawn key a's agent: %v", err)
			}
			orders.generation = func() uint64 { return m.Claim().Generation }
			h.serveWith(Options{
				Supervisor: h.supervisor, BootTokens: h.tokens, Project: testProject, OperatorToken: testOperatorToken,
				Controller: h.store, Pool: h.store.Pool(), Record: record.NewStore(),
				AgentRun: func(token claim.Token, _ uint64) bool { return token == keyed }, AgentOrders: orders,
			})
			h.ready(keyed, "ses_keyed", m.Claim().Generation)
			if c := m.Claim(); c.State != supervise.StateReady || c.Session != "ses_keyed" {
				t.Fatalf("key a's claim is %s recording %q, want it ready on its session: the case's premise", c.State, c.Session)
			}
			grant := controllerGrant(t, h)

			request := ClaimRequest{GrantID: grant.GrantID, Issue: "LEGION-209", Role: string(claim.RoleTester)}
			if tc.byClaim {
				request = ClaimRequest{GrantID: grant.GrantID, Claim: string(keyed)}
			}
			recorder := h.request(http.MethodPost, "/legion/v1/claims/compact", request, nil)
			if answer := decodeCompaction(t, recorder); !answer.Compacted {
				t.Fatalf("the compaction answered %+v, want the session compacted", answer)
			}
			if len(orders.given) != 1 || !strings.HasPrefix(orders.given[0], "compact "+string(keyed)+": ") {
				t.Fatalf("the launcher got %q, want one compaction of %s", orders.given, keyed)
			}
			if after := h.stored(keyed); after.State != supervise.StateReady || after.Session != "ses_keyed" {
				t.Fatalf("key a's claim is %s recording %q, want it ready on ses_keyed as before", after.State, after.Session)
			}
		})
	}
}
