// approve_only_state_routes_test.go holds what the approve-only token does on the approve list's
// routes that take several operations by state, and on the routes beside the review and the
// answer that settle what a person settles: it keeps a decision's block and decides a credential
// request as its person on /api/v1 and on /api/v2, and it is held to the states the list sends a
// /api/v2 route, so the dismissal of a credential request stays closed to it as it is on /api/v1.
package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// decisionAtBlock is the decision of the view at block, or a failure naming the blocks the view
// holds.
func decisionAtBlock(t *testing.T, view issueDecisions, block string) displaymodel.Decision {
	t.Helper()
	blocks := make([]string, 0, len(view.Decisions))
	for _, decision := range view.Decisions {
		if decision.BlockID == block {
			return decision
		}
		blocks = append(blocks, decision.BlockID)
	}
	t.Fatalf("no decision at block %q; the view holds %v", block, blocks)
	return displaymodel.Decision{}
}

// TestAnApproveOnlyTokenKeepsADecisionOnBothVersions: the token's keep of a decision's block is
// recorded as its person's on POST /api/v1/artifacts/{id}/blocks/{block_id}/keep and on PUT
// /api/v2/issues/{key}/decisions/{block_id}/state, and the decision stops waiting for review. The
// /api/v2 route takes a keep alone, which the list names, so the token needs no
// other state of it. Each decision is a `decision` block an agent wrote in a document of the
// issue, which waits for a person's review until one keeps it.
func TestAnApproveOnlyTokenKeepsADecisionOnBothVersions(t *testing.T) {
	t.Parallel()
	rig := newApproveOnlyRig(t, testServerOptions{})
	createReferenceAPIProject(t, rig.handler, "KEP")
	issue := createSpecIssue(t, rig.handler, "KEP", "A spec to decide about.\n")
	uploaded := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": "choices.md", "actor": sessionActor(),
		"content": ":::decision{#keep-v1}\nKeep the v1 decision, for the first reason.\n:::\n\n" +
			":::decision{#keep-v2}\nKeep the v2 decision, for the second reason.\n:::\n",
	})
	requireAgentWrite(t, "the agent's decisions", uploaded, http.StatusCreated)
	decisions := decodeBody[artifactUploadResponse](t, uploaded).Artifact
	for _, version := range []struct {
		approveOnlyVersion
		block string
	}{
		{approveV1, "keep-v1"},
		{approveV2, "keep-v2"},
	} {
		t.Run(version.prefix, func(t *testing.T) {
			decision := decisionAtBlock(t, readIssueDecisions(t, rig.handler, issue.Key), version.block)
			if decision.Kept != nil || !decision.WaitingReview {
				t.Fatalf("the decision before the keep = %#v; want it waiting for review and kept by nobody", decision)
			}
			var kept *http.Request
			if version.prefix == approveV1.prefix {
				kept = rig.caller.presenting(t, http.MethodPost, version.prefix+"/artifacts/"+decisions.ID+"/blocks/"+decision.BlockID+"/keep", rig.approveOnly,
					map[string]any{"text_sha256": decision.TextSHA256})
			} else {
				kept = rig.caller.presenting(t, http.MethodPut, version.prefix+"/issues/"+issue.Key+"/decisions/"+decision.BlockID+"/state", rig.approveOnly,
					map[string]any{"state": "kept", "text_sha256": decision.TextSHA256})
			}
			response := rig.serve(kept)
			if response.Code != http.StatusOK {
				t.Fatalf("the approve-only token's keep = %d %s; want 200", response.Code, response.Body.String())
			}
			if keep := decodeBody[model.DecisionKeep](t, response); keep.BlockID != decision.BlockID || keep.KeptBy != brokerTestPerson {
				t.Fatalf("the keep = %#v; want %s kept by %s", keep, decision.BlockID, brokerTestPerson)
			}
			after := decisionAtBlock(t, readIssueDecisions(t, rig.handler, issue.Key), version.block)
			if after.Kept == nil || after.WaitingReview {
				t.Fatalf("the decision after the keep = %#v; want it kept and waiting for no review", after)
			}
		})
	}
}

// TestAnApproveOnlyTokenDecidesACredentialRequestAndDismissesNone: the token's approve and deny of
// a credential request reach the secrets broker as its person on POST
// /api/v1/credential-requests/{id}/approve and /deny and on PUT /api/v2/credential-requests/{id}/state
// with state approved or denied, and its dismissal is refused 403
// APPROVE_ONLY_TOKEN on both versions before the broker is asked anything: on /api/v2 the route
// takes the dismissal as a state, which the state check holds the token out of.
func TestAnApproveOnlyTokenDecidesACredentialRequestAndDismissesNone(t *testing.T) {
	t.Parallel()
	broker := newFakeBrokerRig(t)
	rig := newApproveOnlyRig(t, testServerOptions{agentSecretsURL: broker.server.URL})
	const record = "rec1"
	for _, version := range approveOnlyVersions {
		t.Run(version.prefix, func(t *testing.T) {
			send := func(state string) *http.Request {
				if version.prefix == approveV1.prefix {
					action := map[string]string{"approved": "approve", "denied": "deny", "dismissed": "dismiss"}[state]
					return rig.caller.presenting(t, http.MethodPost, version.prefix+"/credential-requests/"+record+"/"+action, rig.approveOnly, map[string]any{"code": "123456"})
				}
				return rig.caller.presenting(t, http.MethodPut, version.prefix+"/credential-requests/"+record+"/state", rig.approveOnly, map[string]any{"state": state, "code": "123456"})
			}
			for _, state := range []string{"approved", "denied"} {
				before := broker.calls
				response := rig.serve(send(state))
				if refusedAsApproveOnly(response) {
					t.Errorf("the approve-only token's %s of a credential request = %d %s; want it past the approve-only checks", state, response.Code, response.Body.String())
				}
				if broker.calls == before {
					t.Errorf("the approve-only token's %s of a credential request asked the broker nothing: %d %s", state, response.Code, response.Body.String())
				}
				// /api/v1 relays the decision; /api/v2 reads the record the decision left (a lookup
				// by the code) after it, so its last request to the broker is that read.
				if version.prefix == approveV1.prefix && !strings.Contains(broker.lastBody, `"approver":"`+brokerTestPerson+`"`) {
					t.Errorf("the broker's last request after the %s = %s; want the token's person %s as the approver", state, broker.lastBody, brokerTestPerson)
				}
			}
			before := broker.calls
			dismissed := rig.serve(send("dismissed"))
			if !refusedAsApproveOnly(dismissed) {
				t.Errorf("the approve-only token's dismissal of a credential request = %d %s; want 403 %s", dismissed.Code, dismissed.Body.String(), contracts.DispatchApproveOnlyToken)
			}
			if broker.calls != before {
				t.Errorf("the refused dismissal asked the broker %d times; want none", broker.calls-before)
			}
		})
	}
}
