// approve_only_token_test.go holds Dispatch's side of a person's approvals through the secrets
// broker's proxy: the broker mints a token of the one scope approve for a person's approve grant,
// binds it to its own pod's key and spends it for the session, never releasing it. Dispatch serves
// that token, an approve-only one, as its person with the scopes person and approve on the routes
// its approve list names and on caller-introspection routes, and refuses it on every other route
// before the route runs. Every test here runs Dispatch's real registered server
// (newBrokerTokenRigOn), its real verifier and its real route table.
package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func approveOnlyAnswer(jkt string) ciphertoken.Introspection {
	answer := personScopedTokenAnswer(jkt)
	answer.Scope = ciphertoken.ScopeApprove
	return answer
}

type approveOnlyVersion struct {
	prefix, project string
}

var (
	approveV1 = approveOnlyVersion{prefix: "/api/v1", project: "APO"}
	approveV2 = approveOnlyVersion{prefix: "/api/v2", project: "APT"}
)

var approveOnlyVersions = []approveOnlyVersion{approveV1, approveV2}

type approveOnlyRig struct {
	*brokerTokenRig
	caller      *brokerCaller
	approveOnly string
	person      string
}

func newApproveOnlyRig(t *testing.T, serving testServerOptions) *approveOnlyRig {
	t.Helper()
	rig := &approveOnlyRig{
		brokerTokenRig: newBrokerTokenRigOn(t, serving),
		caller:         newBrokerCaller(t),
		approveOnly:    "an-approve-only-token",
		person:         "the-boxs-person-scoped-token",
	}
	rig.broker.Says(rig.approveOnly, approveOnlyAnswer(rig.caller.jkt))
	rig.broker.Says(rig.person, personScopedTokenAnswer(rig.caller.jkt))
	return rig
}

func (rig *approveOnlyRig) send(t *testing.T, token, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.serve(rig.caller.presenting(t, method, path, token, body))
}

func refusedAsApproveOnly(response *httptest.ResponseRecorder) bool {
	return response.Code == http.StatusForbidden && gateRefusalOf(response).Code == contracts.DispatchApproveOnlyToken
}

// TestAnApproveOnlyTokenApprovesAsItsPersonAndNothingElse: Dispatch's registered server answers
// the approve-only token's review of a document 201 and records the review as its person's, while
// the person-scoped token of the same session - the box's own - is refused 403
// OAUTH_SCOPE_REQUIRED naming approve on the same route. The approve-only token's comment on the
// issue, its mint and change of a personal token, and its change of the project's access record are
// refused 403 APPROVE_ONLY_TOKEN, and neither the comment nor the token is recorded. Each holds on
// /api/v1 and on /api/v2.
func TestAnApproveOnlyTokenApprovesAsItsPersonAndNothingElse(t *testing.T) {
	t.Parallel()
	rig := newApproveOnlyRig(t, testServerOptions{})
	for _, version := range approveOnlyVersions {
		t.Run(version.prefix, func(t *testing.T) {
			issue := createInteractionIssue(t, rig.handler, version.project, "Approve through the proxy", "A document to approve.\n")
			reviews := version.prefix + "/artifacts/" + issue.PrimaryArtifactID + "/reviews"

			refused := rig.send(t, rig.person, http.MethodPost, reviews, map[string]any{"state": "approved"})
			if refusal := decodeBody[refusalAnswer](t, refused); refused.Code != http.StatusForbidden || refusal.Code != apicode.OAuthScopeRequired.V1Name() {
				t.Fatalf("the person-scoped token's review = %d %s; want 403 %s", refused.Code, refused.Body.String(), apicode.OAuthScopeRequired.V1Name())
			}

			approved := rig.send(t, rig.approveOnly, http.MethodPost, reviews, map[string]any{"state": "approved"})
			if approved.Code != http.StatusCreated {
				t.Fatalf("the approve-only token's review = %d %s; want 201", approved.Code, approved.Body.String())
			}
			var review struct {
				State string `json:"state"`
				Actor struct {
					Kind string          `json:"kind"`
					ID   string          `json:"id"`
					Act  *model.ActorAct `json:"act"`
				} `json:"actor"`
			}
			if err := json.Unmarshal(approved.Body.Bytes(), &review); err != nil {
				t.Fatalf("decode the review: %v", err)
			}
			if review.Actor.Kind != "user" || review.Actor.ID != brokerTestPerson || review.State != "approved" {
				t.Fatalf("the review = %+v; want an approval by %s", review, brokerTestPerson)
			}
			if review.Actor.Act == nil || !slices.Equal(review.Actor.Act.Scopes, []string{model.ScopePerson, model.ScopeApprove}) {
				t.Fatalf("the review's act = %+v; want the scopes person and approve and no other", review.Actor.Act)
			}

			comment, tokenName := "an approve-only token's comment on "+version.prefix, "minted through the proxy on "+version.prefix
			for _, write := range []struct {
				method, path string
				body         any
			}{
				{http.MethodPost, version.prefix + "/issues/" + issue.Key + "/comments", map[string]any{"body": comment}},
				{http.MethodPost, version.prefix + "/me/agent-tokens", map[string]any{"name": tokenName, "scopes": []string{model.ScopePerson, model.ScopeApprove}}},
				{http.MethodPatch, version.prefix + "/me/agent-tokens/00000000-0000-4000-8000-000000000001", map[string]any{"scopes": []string{model.ScopePerson, model.ScopeApprove}}},
				{http.MethodPut, version.prefix + "/projects/" + version.project + "/access", map[string]any{"visibility": model.ProjectPublic}},
			} {
				response := rig.send(t, rig.approveOnly, write.method, write.path, write.body)
				if !refusedAsApproveOnly(response) {
					t.Errorf("%s %s under the approve-only token = %d %s; want 403 %s", write.method, write.path, response.Code, response.Body.String(), contracts.DispatchApproveOnlyToken)
				}
			}
			var comments, tokens int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from comments where body = $1`, comment).Scan(&comments); err != nil {
				t.Fatal(err)
			}
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from agent_tokens where name = $1`, tokenName).Scan(&tokens); err != nil {
				t.Fatal(err)
			}
			if comments != 0 || tokens != 0 {
				t.Fatalf("the refused writes recorded %d comments and %d tokens; want none", comments, tokens)
			}
		})
	}
}

func TestBrokerApprovalCanSettleButAnActingPersonCannotDeleteSomeoneElsesNode(t *testing.T) {
	t.Parallel()
	rig := newApproveOnlyRig(t, testServerOptions{})
	pod := personScopedTokenAnswer(rig.caller.jkt)
	pod.PersonPod = true
	rig.broker.Says(rig.person, pod)
	issue := createInteractionIssue(t, rig.handler, "APO", "Approve a conversation proposal", "Keep a record of the decision.\n")
	opened := sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks",
		map[string]any{"question": "What should stay visible?", "actor": sessionActor()})
	if opened.Code != http.StatusCreated {
		t.Fatalf("open source ask: %d %s", opened.Code, opened.Body)
	}
	ask := decodeBody[struct{ ID string }](t, opened).ID
	answered := rig.serve(newDispatchRequest(t, http.MethodPost, "/api/v1/asks/"+ask+"/answer",
		map[string]any{"selected": []string{}, "text": "Keep ten rows", "expected_edited_at": nil}, brokerTestPerson))
	if answered.Code != http.StatusOK {
		t.Fatalf("give the source a direct answer: %d %s", answered.Code, answered.Body)
	}
	path := "/api/v2/issues/" + issue.Key + "/node-operations"
	created := sessionRequest(t, rig.handler, http.MethodPost, path,
		map[string]any{"actor": sessionActor(), "ops": []any{requirementFrom("dispatch://ask/" + ask)}})
	if created.Code != http.StatusOK {
		t.Fatalf("create a different session's proposal: %d %s", created.Code, created.Body)
	}
	node := decodeBody[conversationNodeAnswer](t, created).Nodes[0]
	settle := statePath(issue.Key, node.Address, "settle")
	remove := map[string]any{"ops": []any{map[string]any{"op": "delete", "node": node.Address}}}
	requireRefusedNaming(t, "the person-scoped broker session does not own this proposal",
		rig.send(t, rig.person, http.MethodPost, path, remove), http.StatusForbidden, "DELETE_NOT_PERMITTED")
	requireRefusedNaming(t, "person-scoped broker session has no approve",
		rig.send(t, rig.person, http.MethodPost, settle, map[string]any{"revision": node.Revision}), http.StatusForbidden, "SETTLE_NOT_PERMITTED")
	if settled := rig.send(t, rig.approveOnly, http.MethodPost, settle, map[string]any{"revision": node.Revision}); settled.Code != http.StatusOK {
		t.Fatalf("the approve-only broker credential settles the reviewed revision: %d %s", settled.Code, settled.Body)
	}
	requireRefusedNaming(t, "the person-scoped broker session cannot delete the settled node",
		rig.send(t, rig.person, http.MethodPost, path, remove), http.StatusForbidden, "DELETE_NOT_PERMITTED")
	if !refusedAsApproveOnly(rig.send(t, rig.approveOnly, http.MethodPost, path, remove)) {
		t.Fatal("the approve-only token also reached the delete operation")
	}
	podMade := rig.send(t, rig.person, http.MethodPost, path,
		map[string]any{"ops": []any{requirementFrom("dispatch://ask/" + ask)}})
	if podMade.Code != http.StatusOK {
		t.Fatalf("person pod creates its own proposal: %d %s", podMade.Code, podMade.Body)
	}
	podNode := decodeBody[conversationNodeAnswer](t, podMade).Nodes[0]
	podRemove := map[string]any{"ops": []any{map[string]any{"op": "delete", "node": podNode.Address}}}
	other := pod
	other.Session = "ses_other_approver_1234"
	rig.broker.Says("second-person-pod-token", other)
	requireRefusedNaming(t, "a different pod of the same person cannot delete the proposal",
		rig.send(t, "second-person-pod-token", http.MethodPost, path, podRemove), http.StatusForbidden, "DELETE_NOT_PERMITTED")
	if deleted := rig.send(t, rig.person, http.MethodPost, path, podRemove); deleted.Code != http.StatusOK {
		t.Fatalf("the original pod deletes its own proposal: %d %s", deleted.Code, deleted.Body)
	}
}

// TestEveryRowTheApproveListDoesNotNameRefusesAnApproveOnlyTokenBeforeItsHandler walks every row of
// the registered table, its test hooks in: each caller-introspection route answers 200; each other
// row the approve list does not name, GET /ws/live and GET /ws/doc/{room}, answers 403
// APPROVE_ONLY_TOKEN; and each row the list names whole answers anything but that refusal.
// TestAnApproveOnlyTokenIsHeldToTheStatesOfAByStateRoute walks rows the list names by state. A walk
// that walked nothing fails.
func TestEveryRowTheApproveListDoesNotNameRefusesAnApproveOnlyTokenBeforeItsHandler(t *testing.T) {
	t.Parallel()
	rig := newApproveOnlyRig(t, testServerOptions{testHooks: true})
	walked, listed, introspection := 0, 0, 0
	walking := readOnlyWalkToken{name: "the approve-only token", token: rig.approveOnly}
	for _, route := range rig.served.routes() {
		name := route.Method + " " + route.Pattern
		response := rig.serve(walking.probe(t, rig.caller, route))
		refused := refusedAsApproveOnly(response)
		switch {
		case route.CallerIntrospection:
			if response.Code != http.StatusOK {
				t.Errorf("%s is caller introspection and answered the approve-only token %d %s; want 200", name, response.Code, response.Body.String())
			}
		case route.ApproveStates != nil:
		case route.ApproveOnly && refused:
			t.Errorf("%s is on the approve list and refused the approve-only token %s", name, response.Body.String())
		case !route.ApproveOnly && !refused:
			t.Errorf("%s is not on the approve list and answered the approve-only token %d %s; want 403 %s", name, response.Code, response.Body.String(), contracts.DispatchApproveOnlyToken)
		}
		if route.ApproveOnly {
			listed++
		} else if route.CallerIntrospection {
			introspection++
		}
		walked++
	}
	live := rig.send(t, rig.approveOnly, http.MethodGet, liveSocketPattern, nil)
	if !refusedAsApproveOnly(live) {
		t.Errorf("GET %s under the approve-only token = %d %s; want 403 %s", liveSocketPattern, live.Code, live.Body.String(), contracts.DispatchApproveOnlyToken)
	}
	const room = "/ws/doc/00000000-0000-0000-0000-000000000001"
	if document := rig.send(t, rig.approveOnly, http.MethodGet, room, nil); !refusedAsApproveOnly(document) {
		t.Errorf("GET %s under the approve-only token = %d %s; want 403 %s", room, document.Code, document.Body.String(), contracts.DispatchApproveOnlyToken)
	}
	if walked == 0 || listed == 0 {
		t.Fatalf("walked %d rows, %d of them on the approve list; want both above zero", walked, listed)
	}
	t.Logf("walked %d rows of the table (test hooks in), GET %s and GET /ws/doc/{room}: %d on the approve list, %d for caller introspection, %d refused",
		walked, liveSocketPattern, listed, introspection, walked-listed-introspection+2)
}

// TestAnApproveOnlyTokenIsHeldToTheStatesOfAByStateRoute walks every /api/v2 row the approve list
// names by state, and sends each state the row declares under the approve-only token: it is refused
// 403 APPROVE_ONLY_TOKEN exactly when the row's states for the token leave it out, so a state the
// list does not give the token cannot be reached by naming it. The states are read from each row's
// union, never listed here. A state the token may not send carries an Idempotency-Key, and none of
// those keys is claimed: the check runs before the keyed layer. A walk that sent no state the token
// may send, or none it may not, fails.
// If this test fails because it is brittle, delete it.
func TestAnApproveOnlyTokenIsHeldToTheStatesOfAByStateRoute(t *testing.T) {
	t.Parallel()
	rig := newApproveOnlyRig(t, testServerOptions{})
	const keys = "approve-only-state-"
	sent, left := 0, 0
	for _, route := range rig.served.routes() {
		if route.ApproveStates == nil {
			continue
		}
		path := readOnlyProbePath(route.Pattern)
		for _, state := range slices.Sorted(maps.Keys(route.Body.Arms)) {
			allowed := slices.Contains(route.ApproveStates, state)
			request := rig.caller.presenting(t, route.Method, path, rig.approveOnly, unionArmBody(t, route, state))
			if !allowed {
				request.Header.Set(contracts.IdempotencyKeyHeader, keys+strconv.Itoa(left))
			}
			response := rig.serve(request)
			if refusedAsApproveOnly(response) == allowed {
				t.Errorf("%s %s with state %s under the approve-only token = %d %s; refused as approve-only = %v, want %v",
					route.Method, route.Pattern, state, response.Code, response.Body.String(), !allowed, allowed)
			}
			if allowed {
				sent++
			} else {
				left++
			}
		}
	}
	if sent == 0 || left == 0 {
		t.Fatalf("the walk sent %d states the token may send and %d it may not; want both above zero", sent, left)
	}
	var claimed int
	if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from request_keys where idempotency_key like $1`, keys+"%").Scan(&claimed); err != nil {
		t.Fatal(err)
	}
	if claimed != 0 {
		t.Fatalf("the refused states claimed %d idempotency keys; want none", claimed)
	}
}
