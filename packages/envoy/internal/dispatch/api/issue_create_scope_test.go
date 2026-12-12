package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// issueCreateCaller is one credential the issue-creation permission is judged for: how it sends a
// request, the actor its body names (nil for a broker token, which proves its own session), the
// session and the person a create it makes records ("" for no person), and whether it holds
// issue-create, which alone admits a create with enforcement on.
type issueCreateCaller struct {
	name           string
	send           tokenSender
	actor          map[string]any
	session, owner string
	holds          bool
}

// Both routes and their external-import form judge the authenticated credential before creating
// anything, and with enforcement on only issue-create on that credential admits the create. A
// personal token's person mark, the ten resource scopes, approve and p0 admit nothing, and neither
// does a body's session name. Credentials that act as no person are refused alike: the shared
// token, a pod's service-account token, an unmarked service-account broker token naming its one
// project, the issue pod's broker token of the parent's architect, and the project's registered
// controller, since no controller grant exists here. So are Dispatch sign-ins whose consent gave
// no issue-create. Each caller first passes GET /api/v1/users, so the refusal is the permission's
// and not authentication's, and with enforcement off every caller creates as before. issue-create
// alone changes neither the actor nor the existing P0 rule.
func TestIssueCreationRequiresTheIssueCreateScopeWhenEnabled(t *testing.T) {
	t.Parallel()
	issuer := newServiceTokenIssuer(t)
	paths := []string{"/api/v1/issues", "/api/v2/issues"}
	for _, on := range []bool{true, false} {
		t.Run(fmt.Sprintf("enforcement %t", on), func(t *testing.T) {
			rig := newControllerAPIRig(t, testServerOptions{issueCreateScope: on, oidc: issuer.verifier(t)})
			parentResponse := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": brokerTestProject, "title": "Parent of the scope probes", "force": true,
			})
			if parentResponse.Code != http.StatusCreated {
				t.Fatalf("create parent: %d %s", parentResponse.Code, parentResponse.Body.String())
			}
			parent := decodeBody[model.Issue](t, parentResponse).Key
			// The project's daemon publishes the issue pod's session as the parent's architect and
			// registers the project's controller: two roles a create must not read as a grant.
			const architectSession, controllerSession = "ses_create_architect", "ses_create_controller"
			published := rig.send(t, "daemon-"+brokerTestProject, http.MethodPut, "/api/v1/issues/"+parent+"/role-holders", map[string]any{
				"holders": []issueRoleHolder{{Role: "architect", Session: architectSession}},
			})
			requireTaken(t, "publish the parent's architect", published, http.StatusOK)
			rig.publishRevision(t, brokerTestProject, new(controllerSession), 1)

			brokered := func(token string) tokenSender {
				return func(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
					return rig.send(t, token, method, path, body)
				}
			}
			account := liveJobNamedToken(rig.caller.jkt)
			account.Session = "ses_create_account"
			rig.broker.Says("unmarked-account", account)
			// The answer of the broker's pod-session exchange: a named token with no person and
			// no scope.
			issuePod := personlessAccountToken(rig.caller.jkt)
			issuePod.Session = architectSession
			rig.broker.Says("issue-role", issuePod)
			controller := liveJobNamedToken(rig.caller.jkt)
			controller.Session = controllerSession
			rig.broker.Says("registered-controller", controller)
			emptyConsent := consentedToken(rig.caller.jkt, "")
			emptyConsent.Session = "ses_create_empty_consent"
			rig.broker.Says("empty-consent", emptyConsent)
			p0Consent := consentedToken(rig.caller.jkt, model.ScopeP0)
			p0Consent.Session = "ses_create_p0_consent"
			rig.broker.Says("p0-consent", p0Consent)

			personal := func(name, session string, holds bool, scopes ...string) issueCreateCaller {
				return issueCreateCaller{
					name:    name,
					send:    bearerSender(rig.handler, personalTokenHolding(t, rig.database, scopes...)),
					actor:   map[string]any{"kind": "session", "id": session},
					session: session, owner: brokerTestPerson, holds: holds,
				}
			}
			callers := []issueCreateCaller{
				// The row as the expansion migration stores a legacy writing person grant.
				personal("an expanded legacy writing person grant", "ses_create_expanded", true,
					slices.Concat([]string{model.PersonWord}, model.WritingExpansionScopes)...),
				personal("issue-create alone", "ses_create_granted", true, model.ScopeIssueCreate),
				personal("no scope", "ses_create_unscoped", false),
				personal("no scope naming the daemon", legionDaemonSessionPrefix+brokerTestProject, false),
				personal("messages alone", "ses_create_messages", false, model.ScopeMessages),
				personal("approve alone", "ses_create_approve", false, model.ScopeApprove),
				personal("p0 alone", "ses_create_p0", false, model.ScopeP0),
				personal("the ten resources and approve without issue-create", "ses_create_resources", false,
					credentialResourceScopes(model.ScopeApprove)...),
				{
					name: "the deployment's shared token", send: bearerSender(rig.handler, "agent-token"),
					actor: map[string]any{"kind": "session", "id": "ses_create_shared"}, session: "ses_create_shared",
				},
				{
					name: "a pod's verified service-account token", send: bearerSender(rig.handler, issuer.mint(t, serviceTokenAudience)),
					actor: map[string]any{"kind": "session", "id": "ses_create_pod"}, session: "ses_create_pod",
				},
				{
					name: "an unmarked service-account broker token naming its one project",
					send: brokered("unmarked-account"), session: account.Session,
				},
				{
					name: "the issue pod's broker token of the parent's architect",
					send: brokered("issue-role"), session: architectSession,
				},
				{
					name: "the project's registered controller on its unmarked service-account broker token",
					send: brokered("registered-controller"), session: controllerSession,
				},
				{
					name: "a Dispatch sign-in consenting no scopes",
					send: brokered("empty-consent"), session: emptyConsent.Session, owner: brokerTestPerson,
				},
				{
					name: "a Dispatch sign-in consenting p0 alone",
					send: brokered("p0-consent"), session: p0Consent.Session, owner: brokerTestPerson,
				},
			}
			serial := 0
			for _, caller := range callers {
				t.Run(caller.name, func(t *testing.T) {
					requireTaken(t, "the unrelated read GET /api/v1/users", caller.send(t, http.MethodGet, "/api/v1/users", nil), http.StatusOK)
					for _, path := range paths {
						for _, form := range []struct {
							name            string
							external, child bool
						}{
							{"native root", false, false}, {"native child", false, true},
							{"external root", true, false}, {"external child", true, true},
						} {
							t.Run(path+" "+form.name, func(t *testing.T) {
								serial++
								body := map[string]any{
									"project": brokerTestProject, "title": fmt.Sprintf("Issue creation scope probe %d", serial), "force": true,
								}
								if caller.actor != nil {
									body["actor"] = caller.actor
								}
								if form.child {
									body["parent"] = parent
								}
								if form.external {
									body["external"] = fmt.Sprintf("example/repo#%d", serial)
								}
								awaitBackgroundWrites(t, rig.served)
								before := issueCreateRowCounts(t, rig.database)
								response := caller.send(t, http.MethodPost, path, body)
								awaitBackgroundWrites(t, rig.served)
								if on && !caller.holds {
									requireIssueCreateScopeRefusal(t, rig.database, response, before)
									return
								}
								if response.Code != http.StatusCreated {
									t.Fatalf("create: %d %s, want 201", response.Code, response.Body.String())
								}
								issue := decodeBody[model.Issue](t, response)
								actor := latestEventActor(t, rig.database, issue.Key, "issue.created")
								if actor.Kind != "session" || actor.ID != caller.session || deref(actor.Owner) != caller.owner {
									t.Errorf("create recorded actor %+v, want session %s owned by %q", actor, caller.session, caller.owner)
								}
								if issue.CreatedBy == nil || !reflect.DeepEqual(*issue.CreatedBy, actor) {
									t.Errorf("created issue actor %+v, want event actor %+v", issue.CreatedBy, actor)
								}
								if form.child && (issue.Parent == nil || *issue.Parent != parent) || !form.child && issue.Parent != nil {
									t.Errorf("created issue parent %v does not match child=%t of %s", issue.Parent, form.child, parent)
								}
								if got := countRows(t, rig.database, "select count(*) from issues"); got != before["issues"]+1 {
									t.Errorf("create left %d issues, want %d", got, before["issues"]+1)
								}
							})
						}
					}
				})
			}
			creator := personalTokenHolding(t, rig.database, model.ScopeIssueCreate)
			for _, path := range paths {
				title := "Issue-create grants no P0 " + path
				requireP0Refusal(t, agentRequest(t, rig.handler, http.MethodPost, path, map[string]any{
					"project": brokerTestProject, "title": title, "priority": 0,
					"actor": sessionActor(),
				}, creator))
				requireNoIssueTitled(t, rig.brokerTokenRig, title)
			}
		})
	}
}

// requireIssueCreateScopeRefusal fails unless response is the issue-creation refusal, 403
// ISSUE_CREATE_SCOPE_REQUIRED with a message and a challenge naming the issue-create scope alone,
// and the refused create changed none of the tables a creation writes since before was read.
func requireIssueCreateScopeRefusal(t *testing.T, database *store.Store, response *httptest.ResponseRecorder, before map[string]int64) {
	t.Helper()
	requireRefused(t, response, http.StatusForbidden, apicode.IssueCreateScopeRequired.V1Name())
	_, message := refusalOf(t, response)
	if !strings.Contains(message, model.ScopeIssueCreate) || strings.Contains(message, model.PersonWord+" scope") {
		t.Errorf("refusal %q does not name the issue-create scope alone", message)
	}
	if got, want := response.Header().Get("WWW-Authenticate"), `Bearer error="insufficient_scope", scope="issue-create"`; got != want {
		t.Errorf("challenge = %q, want %q", got, want)
	}
	after := issueCreateRowCounts(t, database)
	for table, want := range before {
		if got := after[table]; got != want {
			t.Errorf("refused create changed %s from %d rows to %d", table, want, got)
		}
	}
}

// issueCreateRowCounts reads the tables an issue creation can change in one database statement.
func issueCreateRowCounts(t *testing.T, database *store.Store) map[string]int64 {
	t.Helper()
	var issues, issueLinks, graphNodes, graphTuples int64
	var events, issueExternalLinks, artifacts, nearCopyChecks int64
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from issues),
		       (select count(*) from issue_links),
		       (select count(*) from graph_nodes),
		       (select count(*) from graph_tuples),
		       (select count(*) from events),
		       (select count(*) from issue_external_links),
		       (select count(*) from artifacts),
		       (select count(*) from near_copy_checks)
	`).Scan(&issues, &issueLinks, &graphNodes, &graphTuples, &events, &issueExternalLinks, &artifacts, &nearCopyChecks); err != nil {
		t.Fatalf("count issue creation rows: %v", err)
	}
	return map[string]int64{
		"issues":               issues,
		"issue_links":          issueLinks,
		"graph_nodes":          graphNodes,
		"graph_tuples":         graphTuples,
		"events":               events,
		"issue_external_links": issueExternalLinks,
		"artifacts":            artifacts,
		"near_copy_checks":     nearCopyChecks,
	}
}

// Before the client stage, issue-create is a word a personal token may store and no token input
// accepts. An explicit issue-create, read beside it, person and an unknown word are 400
// TOKEN_SCOPES_INPUT at both versions' mint and edit and change no token, and both versions'
// generated mint and edit request enums advertise exactly the accepted words. A mint naming no
// scopes gives the caller's holdings within the writing default (the ten resources, approve and
// issue-create, never p0), so a browser's or a full holder's token creates an issue with
// enforcement on, while a caller lacking issue-create delegates none, and an explicit all-resource
// set gains none. A whole-set edit omitting issue-create keeps it on a target that held it, even
// from an editor lacking it, and adds it to no target lacking it; a partial edit stores no legacy
// person. Each is read from the stored row as well as from the answer and the token list.
func TestIssueCreateStaysAReaderOnlyTokenWordUntilTheClientStage(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{issueCreateScope: true})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": brokerTestProject, "name": "Issue creation by personal tokens",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", response.Code, response.Body.String())
	}
	// expanded is a legacy writing person grant as the expansion migration stores it.
	expanded := slices.Concat([]string{model.PersonWord}, model.WritingExpansionScopes)
	writingDefault := credentialResourceScopes(model.ScopeApprove, model.ScopeIssueCreate)
	browser := browserSender(handler)
	fullHolder := bearerSender(handler, personalTokenHolding(t, database, slices.Concat(expanded, []string{model.ScopeApprove, model.ScopeP0})...))
	lacking := bearerSender(handler, personalTokenHolding(t, database, credentialResourceScopes(model.ScopeApprove)...))
	serial := 0
	// requireCreates fails unless token's create of an issue at prefix, with enforcement on, answers
	// 201 where creates and 403 ISSUE_CREATE_SCOPE_REQUIRED otherwise.
	requireCreates := func(t *testing.T, prefix, token string, creates bool) {
		t.Helper()
		serial++
		response := agentRequest(t, handler, http.MethodPost, prefix+"/issues", map[string]any{
			"project": brokerTestProject, "title": fmt.Sprintf("Issue created by a minted or edited token %d", serial),
			"force": true, "actor": sessionActor(),
		}, token)
		if creates {
			requireTaken(t, "create an issue with the token", response, http.StatusCreated)
			return
		}
		requireRefused(t, response, http.StatusForbidden, apicode.IssueCreateScopeRequired.V1Name())
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			path := prefix + "/me/agent-tokens"
			t.Run("inputs outside the accepted vocabulary", func(t *testing.T) {
				target := personalTokenID(t, database, personalTokenHolding(t, database, expanded...))
				edit := path + "/" + target
				for _, attempt := range []struct {
					name, method, path string
					body               map[string]any
				}{
					{"a mint naming issue-create", http.MethodPost, path,
						map[string]any{"name": "issue-create", "scopes": []string{model.ScopeIssueCreate}}},
					{"a mint naming messages and issue-create", http.MethodPost, path,
						map[string]any{"name": "messages and issue-create", "scopes": []string{model.ScopeMessages, model.ScopeIssueCreate}}},
					{"a mint naming read and issue-create", http.MethodPost, path,
						map[string]any{"name": "read and issue-create", "scopes": []string{model.ScopeRead, model.ScopeIssueCreate}}},
					{"a mint naming person", http.MethodPost, path,
						map[string]any{"name": "person", "scopes": []string{model.PersonWord}}},
					{"a mint naming an unknown word", http.MethodPost, path,
						map[string]any{"name": "an unknown word", "scopes": []string{"not-a-scope"}}},
					{"an edit naming issue-create", http.MethodPatch, edit,
						map[string]any{"scopes": []string{model.ScopeIssueCreate}}},
					{"an edit naming every accepted word and issue-create", http.MethodPatch, edit,
						map[string]any{"scopes": credentialResourceScopes(model.ScopeApprove, model.ScopeP0, model.ScopeIssueCreate)}},
					{"an edit naming person", http.MethodPatch, edit,
						map[string]any{"scopes": []string{model.PersonWord}}},
					{"an edit naming an unknown word", http.MethodPatch, edit,
						map[string]any{"scopes": []string{"not-a-scope"}}},
				} {
					t.Run(attempt.name, func(t *testing.T) {
						listed, stored := listedTokenScopes(t, handler), storedTokenScopes(t, database, target)
						requireRefused(t, browser(t, attempt.method, attempt.path, attempt.body), http.StatusBadRequest, apicode.TokenScopesInput.V1Name())
						requireTokensUnchanged(t, handler, listed)
						if after := storedTokenScopes(t, database, target); !slices.Equal(after, stored) {
							t.Errorf("the refused call changed the stored scopes of %s from %q to %q", target, stored, after)
						}
					})
				}
			})
			t.Run("a mint naming no scopes", func(t *testing.T) {
				for _, mint := range []struct {
					name string
					by   tokenSender
					want []string
				}{
					{"by a browser", browser, writingDefault},
					{"by a token holding the expanded writing set, approve and p0", fullHolder, writingDefault},
					{"by a token holding the ten resources and approve without issue-create", lacking, credentialResourceScopes(model.ScopeApprove)},
				} {
					t.Run(mint.name, func(t *testing.T) {
						response := mint.by(t, http.MethodPost, path, map[string]any{"name": "default " + mint.name})
						requireTaken(t, "a mint naming no scopes", response, http.StatusCreated)
						minted := decodeBody[agentTokenResponse](t, response)
						requireTokenScopes(t, handler, database, minted.ID, minted.Scopes, mint.want)
						requireCreates(t, prefix, minted.Token, slices.Contains(mint.want, model.ScopeIssueCreate))
					})
				}
			})
			t.Run("an explicit all-resource mint", func(t *testing.T) {
				for _, mint := range []struct {
					name   string
					by     tokenSender
					scopes []string
				}{
					{"by a browser naming the ten resources", browser, credentialResourceScopes()},
					{"by a browser naming the ten resources and approve", browser, credentialResourceScopes(model.ScopeApprove)},
					{"by a token holding issue-create naming the ten resources", fullHolder, credentialResourceScopes()},
				} {
					t.Run(mint.name, func(t *testing.T) {
						response := mint.by(t, http.MethodPost, path, map[string]any{"name": "explicit " + mint.name, "scopes": mint.scopes})
						requireTaken(t, "an explicit all-resource mint", response, http.StatusCreated)
						minted := decodeBody[agentTokenResponse](t, response)
						requireTokenScopes(t, handler, database, minted.ID, minted.Scopes, mint.scopes)
						requireCreates(t, prefix, minted.Token, false)
					})
				}
			})
			t.Run("a whole-set or partial edit", func(t *testing.T) {
				for _, edit := range []struct {
					name                 string
					by                   tokenSender
					target, scopes, want []string
				}{
					{"by a browser omitting issue-create keeps it", browser,
						expanded, credentialResourceScopes(model.ScopeApprove), writingDefault},
					{"by a token lacking issue-create omitting it keeps the target's", lacking,
						expanded, credentialResourceScopes(model.ScopeApprove), writingDefault},
					{"by a browser to every resource and approve adds none to a target lacking it", browser,
						credentialResourceScopes(), credentialResourceScopes(model.ScopeApprove), credentialResourceScopes(model.ScopeApprove)},
					{"by a token holding issue-create to every resource and approve adds none to a target lacking it", fullHolder,
						credentialResourceScopes(), credentialResourceScopes(model.ScopeApprove), credentialResourceScopes(model.ScopeApprove)},
					{"by a browser to a partial set keeps issue-create and stores no person", browser,
						expanded, []string{model.ScopeMessages}, []string{model.ScopeMessages, model.ScopeIssueCreate}},
					{"by a token lacking issue-create to a partial set keeps the target's and stores no person", lacking,
						expanded, []string{model.ScopeMessages}, []string{model.ScopeMessages, model.ScopeIssueCreate}},
				} {
					t.Run(edit.name, func(t *testing.T) {
						token := personalTokenHolding(t, database, edit.target...)
						id := personalTokenID(t, database, token)
						response := edit.by(t, http.MethodPatch, path+"/"+id, map[string]any{"scopes": edit.scopes})
						requireTaken(t, "a whole-set or partial edit", response, http.StatusOK)
						requireTokenScopes(t, handler, database, id, decodeBody[agentTokenRow](t, response).Scopes, edit.want)
						requireCreates(t, prefix, token, slices.Contains(edit.want, model.ScopeIssueCreate))
					})
				}
			})
		})
	}
	t.Run("the generated request enums", func(t *testing.T) {
		eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
			var document map[string]any
			if err := json.Unmarshal(renderOpenAPI(t, version), &document); err != nil {
				t.Fatalf("read the generated /api/v%d document: %v", version, err)
			}
			resolve := func(schema map[string]any) map[string]any {
				for {
					ref, isRef := schema["$ref"].(string)
					if !isRef {
						return schema
					}
					schema = openAPIAt(document, "components", "schemas", strings.TrimPrefix(ref, openAPISchemaPrefix))
				}
			}
			path := versionPrefix(version) + "/me/agent-tokens"
			for _, request := range []struct {
				name, path, method string
				want               []string
			}{
				{"mint", path, "post", credentialResourceScopes(model.ScopeApprove, model.ScopeP0, model.ScopeRead)},
				{"edit", path + "/{id}", "patch", credentialResourceScopes(model.ScopeApprove, model.ScopeP0)},
			} {
				body := resolve(openAPIAt(document, "paths", request.path, request.method, "requestBody", "content", "application/json", "schema"))
				listed, _ := openAPIAt(body, "properties", "scopes", "items")["enum"].([]any)
				words := make([]string, 0, len(listed))
				for _, word := range listed {
					text, _ := word.(string)
					words = append(words, text)
				}
				requireScopeSet(t, fmt.Sprintf("the /api/v%d %s request's scopes enum", version, request.name), words, request.want)
			}
		})
	})
}

// requireTokenScopes fails unless alice's writable personal token id holds exactly want, in any
// order, in answered (its mint's or edit's answer), in her token list and in its stored row. The
// stored row may also keep legacy person, which no answer and no list carries, but only beside the
// whole writing expansion set: a row short of it that kept person would read as create authority to
// an earlier build.
func requireTokenScopes(t *testing.T, handler http.Handler, database *store.Store, id string, answered, want []string) {
	t.Helper()
	requireScopeSet(t, "the answer", answered, want)
	requireScopeSet(t, "the token list", listedTokenScopes(t, handler)[id], want)
	stored := storedTokenScopes(t, database, id)
	whole := !slices.ContainsFunc(model.WritingExpansionScopes, func(scope string) bool { return !slices.Contains(want, scope) })
	if slices.Contains(stored, model.PersonWord) && !whole {
		t.Errorf("the stored row of %s is %q: legacy person beside a set short of the writing expansion set", id, stored)
	}
	requireScopeSet(t, "the stored row less legacy person",
		slices.DeleteFunc(slices.Clone(stored), func(scope string) bool { return scope == model.PersonWord }), want)
}

// requireScopeSet fails unless got holds exactly the words of want, in any order.
func requireScopeSet(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
		t.Errorf("%s holds %q, want %q", what, got, want)
	}
}

// storedTokenScopes is the scopes column of the writable personal token id as stored, legacy
// person included.
func storedTokenScopes(t *testing.T, database *store.Store, id string) []string {
	t.Helper()
	var scopes []string
	if err := database.Pool.QueryRow(context.Background(), `select scopes from agent_tokens where id = $1`, id).Scan(&scopes); err != nil {
		t.Fatalf("read the stored scopes of personal token %s: %v", id, err)
	}
	return scopes
}
