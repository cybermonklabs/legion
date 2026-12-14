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

	"github.com/sjawhar/envoy/internal/ciphertoken"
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

// The credential, not a body's session or published role, must supply issue-create.
// Marked controller tokens also remain bound to their project. An unrelated read first
// distinguishes a permission refusal from an authentication failure.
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
			// Published roles alone must not grant creation authority.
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
			rig.broker.Says("marked-controller", liveIssueCreateToken(rig.caller.jkt, brokerTestProject, controllerSession))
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
					name: "the project's marked controller on its own broker token",
					send: brokered("marked-controller"), session: controllerSession, owner: brokerTestPerson, holds: true,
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

// A DPoP proof must be signed after pending writes settle so it is fresh when served.
func (r *brokerTokenRig) requireCreateRefused(t *testing.T, request func() *http.Request) {
	t.Helper()
	awaitBackgroundWrites(t, r.served)
	before := issueCreateRowCounts(t, r.database)
	response := r.serve(request())
	awaitBackgroundWrites(t, r.served)
	requireIssueCreateScopeRefusal(t, r.database, response, before)
}

func TestIssueCreateIsATokenInputAndAWholeSetEditRevokesIt(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{issueCreateScope: true})
	if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": brokerTestProject, "name": "Issue creation by personal tokens",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: %d %s", response.Code, response.Body.String())
	}
	expanded := slices.Concat([]string{model.PersonWord}, model.WritingExpansionScopes)
	writingDefault := credentialResourceScopes(model.ScopeApprove, model.ScopeIssueCreate)
	browser := browserSender(handler)
	fullHolder := bearerSender(handler, personalTokenHolding(t, database, slices.Concat(expanded, []string{model.ScopeApprove, model.ScopeP0})...))
	lacking := bearerSender(handler, personalTokenHolding(t, database, credentialResourceScopes(model.ScopeApprove)...))
	serial := 0
	requireCreates := func(t *testing.T, token string, creates bool) {
		t.Helper()
		for _, prefix := range []string{"/api/v1", "/api/v2"} {
			serial++
			response := agentRequest(t, handler, http.MethodPost, prefix+"/issues", map[string]any{
				"project": brokerTestProject, "title": fmt.Sprintf("Issue created by a minted or edited token %d", serial),
				"force": true, "actor": sessionActor(),
			}, token)
			if creates {
				requireTaken(t, "create an issue with the token", response, http.StatusCreated)
			} else {
				requireRefused(t, response, http.StatusForbidden, apicode.IssueCreateScopeRequired.V1Name())
			}
		}
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			path := prefix + "/me/agent-tokens"
			t.Run("inputs outside the accepted vocabulary", func(t *testing.T) {
				target := personalTokenID(t, database, personalTokenHolding(t, database, expanded...))
				for _, method := range []string{http.MethodPost, http.MethodPatch} {
					for _, word := range []string{model.PersonWord, "not-a-scope"} {
						t.Run(method+" "+word, func(t *testing.T) {
							route := path
							body := map[string]any{"scopes": []string{word}}
							if method == http.MethodPost {
								body["name"] = "invalid word"
							} else {
								route += "/" + target
							}
							listed, stored := listedTokenScopes(t, handler), storedTokenScopes(t, database, target)
							requireRefused(t, browser(t, method, route, body), http.StatusBadRequest, apicode.TokenScopesInput.V1Name())
							requireTokensUnchanged(t, handler, listed)
							if after := storedTokenScopes(t, database, target); !slices.Equal(after, stored) {
								t.Errorf("the refused call changed stored scopes from %q to %q", stored, after)
							}
						})
					}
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
						if minted.Token == "" {
							t.Fatal("the mint answered no plaintext token")
						}
						requireTokenScopes(t, handler, database, minted.ID, minted.Scopes, mint.want)
						requireCreates(t, minted.Token, slices.Contains(mint.want, model.ScopeIssueCreate))
					})
				}
			})
			t.Run("an explicit issue-create mint", func(t *testing.T) {
				for _, maker := range []struct {
					name string
					by   tokenSender
				}{{"browser", browser}, {"holder", fullHolder}} {
					for _, scopes := range [][]string{{model.ScopeIssueCreate}, credentialResourceScopes(model.ScopeIssueCreate)} {
						t.Run(maker.name+" "+strings.Join(scopes, ","), func(t *testing.T) {
							response := maker.by(t, http.MethodPost, path, map[string]any{"name": "explicit creator", "scopes": scopes})
							requireTaken(t, "mint explicit issue-create", response, http.StatusCreated)
							minted := decodeBody[agentTokenResponse](t, response)
							if minted.Token == "" {
								t.Fatal("the mint answered no plaintext token")
							}
							requireTokenScopes(t, handler, database, minted.ID, minted.Scopes, scopes)
							requireCreates(t, minted.Token, true)
						})
					}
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
						requireCreates(t, minted.Token, false)
					})
				}
			})
			t.Run("a whole-set or partial edit", func(t *testing.T) {
				for _, edit := range []struct {
					name                 string
					by                   tokenSender
					target, scopes, want []string
					restore              bool
				}{
					{"by a browser omitting issue-create revokes it", browser,
						expanded, credentialResourceScopes(model.ScopeApprove), credentialResourceScopes(model.ScopeApprove), true},
					{"by a holder omitting issue-create revokes it", fullHolder,
						expanded, credentialResourceScopes(model.ScopeApprove), credentialResourceScopes(model.ScopeApprove), true},
					{"by a token lacking issue-create omitting it revokes the target's", lacking,
						expanded, credentialResourceScopes(model.ScopeApprove), credentialResourceScopes(model.ScopeApprove), false},
					{"by a browser to every resource and approve adds none to a target lacking it", browser,
						credentialResourceScopes(), credentialResourceScopes(model.ScopeApprove), credentialResourceScopes(model.ScopeApprove), false},
					{"by a holder to every resource and approve adds none to a target lacking it", fullHolder,
						credentialResourceScopes(), credentialResourceScopes(model.ScopeApprove), credentialResourceScopes(model.ScopeApprove), false},
					{"by a browser to a partial set revokes issue-create and stores no person", browser,
						expanded, []string{model.ScopeMessages}, []string{model.ScopeMessages}, false},
					{"by a token lacking issue-create to a partial set revokes the target's and stores no person", lacking,
						expanded, []string{model.ScopeMessages}, []string{model.ScopeMessages}, false},
					{"by a browser explicitly retaining issue-create", browser,
						[]string{model.ScopeIssueCreate}, []string{model.ScopeIssueCreate}, []string{model.ScopeIssueCreate}, false},
					{"by a holder explicitly retaining issue-create", fullHolder,
						[]string{model.ScopeIssueCreate}, []string{model.ScopeIssueCreate}, []string{model.ScopeIssueCreate}, false},
				} {
					t.Run(edit.name, func(t *testing.T) {
						token := personalTokenHolding(t, database, edit.target...)
						id := personalTokenID(t, database, token)
						response := edit.by(t, http.MethodPatch, path+"/"+id, map[string]any{"scopes": edit.scopes})
						requireTaken(t, "a whole-set or partial edit", response, http.StatusOK)
						requireTokenScopes(t, handler, database, id, decodeBody[agentTokenRow](t, response).Scopes, edit.want)
						requireCreates(t, token, slices.Contains(edit.want, model.ScopeIssueCreate))
						if edit.restore {
							scopes := []string{model.ScopeIssueCreate}
							restored := edit.by(t, http.MethodPatch, path+"/"+id, map[string]any{"scopes": scopes})
							requireTaken(t, "restore explicit issue-create", restored, http.StatusOK)
							requireTokenScopes(t, handler, database, id, decodeBody[agentTokenRow](t, restored).Scopes, scopes)
							requireCreates(t, token, true)
						}
					})
				}
			})
			t.Run("a caller cannot delegate unheld issue-create", func(t *testing.T) {
				for _, targetScopes := range [][]string{nil, {}, {model.ScopeIssueCreate}} {
					method, route, target := http.MethodPost, path, ""
					body := map[string]any{"name": "not delegated", "scopes": []string{model.ScopeIssueCreate}}
					if targetScopes != nil {
						target = personalTokenID(t, database, personalTokenHolding(t, database, targetScopes...))
						method, route = http.MethodPatch, path+"/"+target
						delete(body, "name")
					}
					listed := listedTokenScopes(t, handler)
					var stored []string
					if target != "" {
						stored = storedTokenScopes(t, database, target)
					}
					response := lacking(t, method, route, body)
					requireRefused(t, response, http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
					_, message := refusalOf(t, response)
					if !strings.Contains(message, model.ScopeIssueCreate) {
						t.Error("delegation refusal names no issue-create scope")
					}
					if got, want := response.Header().Get("WWW-Authenticate"), `Bearer error="insufficient_scope", scope="issue-create"`; got != want {
						t.Errorf("delegation challenge = %q, want %q", got, want)
					}
					requireTokensUnchanged(t, handler, listed)
					if target != "" && !slices.Equal(storedTokenScopes(t, database, target), stored) {
						t.Error("refused delegation changed the target's stored scopes")
					}
				}
			})
			t.Run("read and issue-create never share a token", func(t *testing.T) {
				writer := personalTokenID(t, database, personalTokenHolding(t, database, model.ScopeMessages))
				minted := browser(t, http.MethodPost, path, map[string]any{
					"name": "reader", "scopes": credentialResourceScopes(model.ScopeRead),
				})
				requireTaken(t, "mint reader", minted, http.StatusCreated)
				reader := decodeBody[createAgentTokenResponse](t, minted).ID
				for _, attempt := range []struct {
					method, route string
					scopes        []string
				}{
					{http.MethodPost, path, []string{model.ScopeRead, model.ScopeIssueCreate}},
					{http.MethodPost, path, credentialResourceScopes(model.ScopeIssueCreate, model.ScopeRead)},
					{http.MethodPatch, path + "/" + reader, []string{model.ScopeRead, model.ScopeIssueCreate}},
					{http.MethodPatch, path + "/" + writer, []string{model.ScopeRead, model.ScopeIssueCreate}},
					{http.MethodPatch, path + "/" + reader, []string{model.ScopeIssueCreate}},
				} {
					listed := listedTokenScopes(t, handler)
					writers := countRows(t, database, "select count(*) from agent_tokens")
					readers := countRows(t, database, "select count(*) from agent_read_tokens")
					body := map[string]any{"scopes": attempt.scopes}
					if attempt.method == http.MethodPost {
						body["name"] = "invalid combination"
					}
					requireRefused(t, browser(t, attempt.method, attempt.route, body), http.StatusBadRequest, apicode.TokenScopesInput.V1Name())
					requireTokensUnchanged(t, handler, listed)
					if got := countRows(t, database, "select count(*) from agent_tokens"); got != writers {
						t.Errorf("refused request left %d writing tokens, want %d", got, writers)
					}
					if got := countRows(t, database, "select count(*) from agent_read_tokens"); got != readers {
						t.Errorf("refused request left %d read-only tokens, want %d", got, readers)
					}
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
				{"mint", path, "post", credentialResourceScopes(model.ScopeApprove, model.ScopeP0, model.ScopeIssueCreate, model.ScopeRead)},
				{"edit", path + "/{id}", "patch", credentialResourceScopes(model.ScopeApprove, model.ScopeP0, model.ScopeIssueCreate)},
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

// An incomplete writing set must not keep legacy person: an earlier build would read that as
// creation authority even after a whole-set edit revoked issue-create.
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

func requireScopeSet(t *testing.T, what string, got, want []string) {
	t.Helper()
	if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
		t.Errorf("%s holds %q, want %q", what, got, want)
	}
}

func storedTokenScopes(t *testing.T, database *store.Store, id string) []string {
	t.Helper()
	var scopes []string
	if err := database.Pool.QueryRow(context.Background(), `select scopes from agent_tokens where id = $1`, id).Scan(&scopes); err != nil {
		t.Fatalf("read the stored scopes of personal token %s: %v", id, err)
	}
	return scopes
}

func TestPersonalIssueCreateTokensKeepAuthorityBoundaries(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	if response := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": brokerTestProject, "name": "Creation authority boundaries",
	}); response.Code != http.StatusCreated {
		t.Fatalf("create project: status %d, want %d", response.Code, http.StatusCreated)
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		path := prefix + "/me/agent-tokens"
		creatorResponse := rig.asPerson(t, http.MethodPost, path, map[string]any{
			"name": "creator", "scopes": []string{model.ScopeIssueCreate},
		})
		readerResponse := rig.asPerson(t, http.MethodPost, path, map[string]any{
			"name": "reader", "scopes": credentialResourceScopes(model.ScopeRead),
		})
		if creatorResponse.Code != http.StatusCreated || readerResponse.Code != http.StatusCreated {
			t.Fatalf("mint boundary tokens: creator status %d; reader status %d; want both %d",
				creatorResponse.Code, readerResponse.Code, http.StatusCreated)
		}
		creator := decodeTokenAnswer[createAgentTokenResponse](t, creatorResponse).Token
		reader := decodeTokenAnswer[createAgentTokenResponse](t, readerResponse).Token
		body := map[string]any{
			"project": brokerTestProject, "title": "Scope boundaries " + prefix, "priority": 0,
			"actor": sessionActor(),
		}
		p0 := agentRequest(t, rig.handler, http.MethodPost, prefix+"/issues", body, creator)
		p0Refusal := decodeTokenAnswer[refusalAnswer](t, p0)
		if p0.Code != http.StatusForbidden || p0Refusal.Code != apicode.OAuthScopeRequired.V1Name() {
			t.Errorf("create P0: status %d, want %d %s", p0.Code, http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
		}
		if got, want := p0.Header().Get("WWW-Authenticate"), `Bearer error="insufficient_scope", scope="`+model.ScopeP0+`"`; got != want {
			t.Errorf("P0 challenge = %q, want %q", got, want)
		}
		if !strings.Contains(p0Refusal.Error, model.ScopeP0) {
			t.Error("P0 refusal names no p0 scope")
		}
		before := listedTokenScopes(t, rig.handler)
		mint := agentRequest(t, rig.handler, http.MethodPost, path, map[string]any{
			"name": "cannot mint", "scopes": []string{model.ScopeIssueCreate},
		}, creator)
		refusal := decodeTokenAnswer[refusalAnswer](t, mint)
		if mint.Code != http.StatusForbidden || refusal.Code != apicode.OAuthScopeRequired.V1Name() {
			t.Errorf("mint without approve: status %d, want %d %s", mint.Code, http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
		}
		requireTokensUnchanged(t, rig.handler, before)
		delete(body, "priority")
		readOnly := agentRequest(t, rig.handler, http.MethodPost, prefix+"/issues", body, reader)
		refusal = decodeTokenAnswer[refusalAnswer](t, readOnly)
		if readOnly.Code != http.StatusForbidden || refusal.Code != apicode.ReadOnlyToken.V1Name() {
			t.Errorf("create with read-only token: status %d, want %d %s", readOnly.Code, http.StatusForbidden, apicode.ReadOnlyToken.V1Name())
		}
	}
}

func TestProjectScopedIssueCreateTokenIsBoundStrictlyToItsOneProject(t *testing.T) {
	t.Parallel()
	const (
		projectA = "PROJA"
		projectB = "PROJB"
	)
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	createTestProject(t, rig.handler, projectA, projectB)

	ctrlA := newBrokerCaller(t)
	const ctrlAToken1 = "controller-a-session-1"
	const ctrlAToken2 = "controller-a-session-2"
	rig.broker.Says(ctrlAToken1, liveIssueCreateToken(ctrlA.jkt, projectA, "ses_ctrl_a_1"))
	rig.broker.Says(ctrlAToken2, liveIssueCreateToken(ctrlA.jkt, projectA, "ses_ctrl_a_2"))

	ctrlB := newBrokerCaller(t)
	const ctrlBToken = "controller-b-session-1"
	rig.broker.Says(ctrlBToken, liveIssueCreateToken(ctrlB.jkt, projectB, "ses_ctrl_b_1"))

	workerA := newBrokerCaller(t)
	const workerAToken = "issue-pod-a-unmarked"
	workerAAnswer := liveNamedToken(workerA.jkt)
	workerAAnswer.Session, workerAAnswer.Projects, workerAAnswer.Scope = "ses_worker_a_1", []string{projectA}, ""
	rig.broker.Says(workerAToken, workerAAnswer)

	sharedPublic := newBrokerCaller(t)
	const sharedPublicToken = "shared-public-spoofed-issue-create"
	sharedPublicAnswer := liveNamedToken(sharedPublic.jkt)
	sharedPublicAnswer.Session, sharedPublicAnswer.Projects, sharedPublicAnswer.Scope = "ses_shared_pub", nil, ciphertoken.ScopeIssueCreate
	rig.broker.Says(sharedPublicToken, sharedPublicAnswer)

	spoofedBoth := newBrokerCaller(t)
	const spoofedBothToken = "spoofed-legion-status-and-issue-create"
	spoofedBothAnswer := liveNamedToken(spoofedBoth.jkt)
	spoofedBothAnswer.Session = legionDaemonSessionPrefix + projectA
	spoofedBothAnswer.Projects = []string{projectA}
	spoofedBothAnswer.Scope = ciphertoken.ScopeLegionStatus + " " + ciphertoken.ScopeIssueCreate
	rig.broker.Says(spoofedBothToken, spoofedBothAnswer)

	t.Run("controller A whoami reports project and issue-create scope alone", func(t *testing.T) {
		response := rig.serve(ctrlA.presenting(t, http.MethodGet, "/api/v1/whoami", ctrlAToken1, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("whoami: %d %s", response.Code, response.Body.String())
		}
		got := decodeBody[whoamiAnswer](t, response)
		if got.Project == nil || *got.Project != projectA {
			t.Errorf("whoami project = %v, want %q", got.Project, projectA)
		}
		if got.Session == nil || *got.Session != "ses_ctrl_a_1" {
			t.Errorf("whoami session = %v, want ses_ctrl_a_1", got.Session)
		}
		if !slices.Equal(got.Scopes, []string{model.ScopeIssueCreate}) {
			t.Errorf("whoami scopes = %q, want [%s]", got.Scopes, model.ScopeIssueCreate)
		}
	})

	serial := 0
	for _, sess := range []struct{ name, token, id string }{
		{"initial session", ctrlAToken1, "ses_ctrl_a_1"},
		{"replacement session", ctrlAToken2, "ses_ctrl_a_2"},
	} {
		for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
			t.Run("controller A creates in A "+sess.name+" "+path, func(t *testing.T) {
				serial++
				response := rig.serve(ctrlA.presenting(t, http.MethodPost, path, sess.token, map[string]any{
					"project": projectA, "title": fmt.Sprintf("Controller A create %d", serial), "force": true,
				}))
				if response.Code != http.StatusCreated {
					t.Fatalf("create in %s: %d %s, want 201", projectA, response.Code, response.Body.String())
				}
				issue := decodeBody[model.Issue](t, response)
				actor := latestEventActor(t, rig.database, issue.Key, "issue.created")
				if actor.Kind != "session" || actor.ID != sess.id || !actor.Proven || actor.Owner == nil || *actor.Owner != brokerTestPerson {
					t.Errorf("recorded actor = %+v, want proven session %s owned by %s", actor, sess.id, brokerTestPerson)
				}
				if actor.Act == nil || actor.Act.Session != sess.id || !actor.Act.SessionProven || !slices.Equal(actor.Act.Scopes, []string{model.ScopeIssueCreate}) {
					t.Errorf("recorded actor.Act = %+v, want session %s proven with scopes [%s]", actor.Act, sess.id, model.ScopeIssueCreate)
				}
				if issue.CreatedBy == nil || !reflect.DeepEqual(*issue.CreatedBy, actor) {
					t.Errorf("issue.CreatedBy = %+v, want event actor %+v", issue.CreatedBy, actor)
				}
			})
		}
	}

	// access.CredentialCovers lets a token that names one project write in every public project,
	// so these refusals come from the issue-create check's exact project comparison alone.
	for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
		for _, external := range []bool{false, true} {
			t.Run(fmt.Sprintf("controller A refused in public project B %s external=%t", path, external), func(t *testing.T) {
				serial++
				body := map[string]any{
					"project": projectB, "title": fmt.Sprintf("Cross-project create %d", serial), "force": true,
				}
				if external {
					body["external"] = fmt.Sprintf("example/repo#%d", serial)
				}
				rig.requireCreateRefused(t, func() *http.Request {
					return ctrlA.presenting(t, http.MethodPost, path, ctrlAToken1, body)
				})
			})
		}
	}

	for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
		t.Run("controller B creates in B "+path, func(t *testing.T) {
			serial++
			response := rig.serve(ctrlB.presenting(t, http.MethodPost, path, ctrlBToken, map[string]any{
				"project": projectB, "title": fmt.Sprintf("Controller B create %d", serial), "force": true,
			}))
			if response.Code != http.StatusCreated {
				t.Fatalf("controller B create in %s: %d %s, want 201", projectB, response.Code, response.Body.String())
			}
		})
		t.Run("controller B refused in A "+path, func(t *testing.T) {
			serial++
			rig.requireCreateRefused(t, func() *http.Request {
				return ctrlB.presenting(t, http.MethodPost, path, ctrlBToken, map[string]any{
					"project": projectA, "title": fmt.Sprintf("Controller B cross-project %d", serial), "force": true,
				})
			})
		})
	}

	for _, target := range []string{projectA, projectB} {
		for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
			t.Run("unmarked issue pod refused in "+target+" "+path, func(t *testing.T) {
				serial++
				rig.requireCreateRefused(t, func() *http.Request {
					return workerA.presenting(t, http.MethodPost, path, workerAToken, map[string]any{
						"project": target, "title": fmt.Sprintf("Worker refused %d", serial), "force": true,
					})
				})
			})
		}
	}

	t.Run("controller A cannot mint personal tokens", func(t *testing.T) {
		before := listedTokenScopes(t, rig.handler)
		for _, path := range []string{"/api/v1/me/agent-tokens", "/api/v2/me/agent-tokens"} {
			response := rig.serve(ctrlA.presenting(t, http.MethodPost, path, ctrlAToken1, map[string]any{"name": "controller-probe"}))
			if response.Code != http.StatusForbidden {
				t.Fatalf("mint with an issue-create-only token: status %d, want %d", response.Code, http.StatusForbidden)
			}
			requireRefused(t, response, http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
		}
		requireTokensUnchanged(t, rig.handler, before)
	})
	t.Run("controller A cannot set P0 without P0 scope or controller binding", func(t *testing.T) {
		for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
			serial++
			response := rig.serve(ctrlA.presenting(t, http.MethodPost, path, ctrlAToken1, map[string]any{
				"project": projectA, "title": fmt.Sprintf("Controller A P0 probe %d", serial), "priority": 0, "force": true,
			}))
			requireP0Refusal(t, response)
		}
	})

	// A personal token names no project, so no project binds its issue-create.
	personalCreator := personalTokenHolding(t, rig.database, model.ScopeIssueCreate)
	for _, target := range []string{projectA, projectB} {
		for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
			t.Run("personal issue-create token creates in "+target+" "+path, func(t *testing.T) {
				serial++
				response := agentRequest(t, rig.handler, http.MethodPost, path, map[string]any{
					"project": target, "title": fmt.Sprintf("Personal issue-create %d", serial), "force": true,
					"actor": map[string]any{"kind": "session", "id": "ses_personal_creator"},
				}, personalCreator)
				if response.Code != http.StatusCreated {
					t.Fatalf("personal issue-create in %s: %d %s, want 201", target, response.Code, response.Body.String())
				}
			})
		}
	}

	t.Run("shared public-session named token gets no issue-create even if spoofed", func(t *testing.T) {
		whoamiResp := rig.serve(sharedPublic.presenting(t, http.MethodGet, "/api/v1/whoami", sharedPublicToken, nil))
		if whoamiResp.Code != http.StatusOK {
			t.Fatalf("whoami: %d %s", whoamiResp.Code, whoamiResp.Body.String())
		}
		if got := decodeBody[whoamiAnswer](t, whoamiResp); len(got.Scopes) != 0 {
			t.Errorf("shared public-session whoami scopes = %q, want empty", got.Scopes)
		}
		for _, target := range []string{projectA, projectB} {
			serial++
			rig.requireCreateRefused(t, func() *http.Request {
				return sharedPublic.presenting(t, http.MethodPost, "/api/v1/issues", sharedPublicToken, map[string]any{
					"project": target, "title": fmt.Sprintf("Shared public spoofed %d", serial), "force": true,
				})
			})
		}
	})

	t.Run("legion-status and issue-create are never combined", func(t *testing.T) {
		whoamiResp := rig.serve(spoofedBoth.presenting(t, http.MethodGet, "/api/v1/whoami", spoofedBothToken, nil))
		if whoamiResp.Code != http.StatusOK {
			t.Fatalf("whoami: %d %s", whoamiResp.Code, whoamiResp.Body.String())
		}
		if got := decodeBody[whoamiAnswer](t, whoamiResp); slices.Contains(got.Scopes, model.ScopeIssueCreate) {
			t.Errorf("spoofed combined token whoami scopes = %q, must not hold issue-create beside legion-status", got.Scopes)
		}
		serial++
		rig.requireCreateRefused(t, func() *http.Request {
			return spoofedBoth.presenting(t, http.MethodPost, "/api/v1/issues", spoofedBothToken, map[string]any{
				"project": projectA, "title": fmt.Sprintf("Combined scopes refused %d", serial), "force": true,
			})
		})
	})
}
