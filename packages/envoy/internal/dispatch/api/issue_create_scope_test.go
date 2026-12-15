package api

import (
	"context"
	"fmt"
	"maps"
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

// Both routes and their external-import form must judge the authenticated credential before
// creating anything. A body's session name grants no scope, and issue-create alone changes
// neither the actor nor the existing P0 rule.
func TestIssueCreationRequiresPersonOrIssueCreateWhenEnabled(t *testing.T) {
	t.Parallel()
	for _, on := range []bool{true, false} {
		t.Run(fmt.Sprintf("enforcement %t", on), func(t *testing.T) {
			rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: on})
			if response := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
				"key": brokerTestProject, "name": "Issue creation",
			}); response.Code != http.StatusCreated {
				t.Fatalf("create project: %d %s", response.Code, response.Body.String())
			}
			parentResponse := rig.asPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": brokerTestProject, "title": "Parent of the scope probes", "force": true,
			})
			if parentResponse.Code != http.StatusCreated {
				t.Fatalf("create parent: %d %s", parentResponse.Code, parentResponse.Body.String())
			}
			parent := decodeBody[model.Issue](t, parentResponse).Key
			serial := 0
			for _, row := range []struct {
				name, session string
				scopes        []string
			}{
				{"neither scope", "ses_create_unscoped", nil},
				{"neither scope naming the daemon", legionDaemonSessionPrefix + brokerTestProject, nil},
				{"person", "ses_create_person", []string{model.ScopePerson}},
				{"issue-create alone", "ses_create_granted", []string{model.ScopeIssueCreate}},
			} {
				token := personalTokenHolding(t, rig.database, row.scopes...)
				for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
					for _, form := range []struct {
						name            string
						external, child bool
					}{
						{"native root", false, false}, {"native child", false, true},
						{"external root", true, false}, {"external child", true, true},
					} {
						t.Run(row.name+" "+path+" "+form.name, func(t *testing.T) {
							serial++
							title := fmt.Sprintf("Issue creation scope probe %d", serial)
							body := map[string]any{
								"project": brokerTestProject, "title": title, "force": true,
								"actor": map[string]any{"kind": "session", "id": row.session},
							}
							if form.child {
								body["parent"] = parent
							}
							if form.external {
								body["external"] = fmt.Sprintf("example/repo#%d", serial)
							}
							awaitBackgroundWrites(t, rig.served)
							before := issueCreateRowCounts(t, rig.database)
							response := agentRequest(t, rig.handler, http.MethodPost, path, body, token)
							awaitBackgroundWrites(t, rig.served)
							if on && len(row.scopes) == 0 {
								requireIssueCreateRefused(t, rig.database, response, before)
								return
							}
							if response.Code != http.StatusCreated {
								t.Fatalf("create: %d %s, want 201", response.Code, response.Body.String())
							}
							issue := decodeBody[model.Issue](t, response)
							actor := latestEventActor(t, rig.database, issue.Key, "issue.created")
							if actor.Kind != "session" || actor.ID != row.session || actor.Owner == nil || *actor.Owner != "alice" {
								t.Errorf("create recorded actor %+v, want session %s owned by alice", actor, row.session)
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
			}
			creator := personalTokenHolding(t, rig.database, model.ScopeIssueCreate)
			for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
				response := agentRequest(t, rig.handler, http.MethodPost, path, map[string]any{
					"project": brokerTestProject, "title": "Issue-create grants no P0 " + path, "priority": 0,
					"actor": sessionActor(),
				}, creator)
				requireP0Refusal(t, response)
			}
		})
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

// requireIssueCreateRefused requires response to be 403 ISSUE_CREATE_SCOPE_REQUIRED, its message
// and its WWW-Authenticate challenge naming issue-create, and every table issueCreateRowCounts
// reads in database to hold the rows it held in before.
func requireIssueCreateRefused(t *testing.T, database *store.Store, response *httptest.ResponseRecorder, before map[string]int64) {
	t.Helper()
	requireRefused(t, response, http.StatusForbidden, apicode.IssueCreateScopeRequired.V1Name())
	_, message := refusalOf(t, response)
	if !strings.Contains(message, model.ScopeIssueCreate) {
		t.Errorf("refusal %q names no issue-create scope", message)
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

// requireCreateRefused serves the create request builds and requires requireIssueCreateRefused of
// its answer. It reads the row counts once the server's background writes have landed and builds
// the request after that, so a DPoP proof the request signs is fresh when it is served, and reads
// them again once the writes the create started have landed.
func (r *brokerTokenRig) requireCreateRefused(t *testing.T, request func() *http.Request) {
	t.Helper()
	awaitBackgroundWrites(t, r.served)
	before := issueCreateRowCounts(t, r.database)
	response := r.serve(request())
	awaitBackgroundWrites(t, r.served)
	requireIssueCreateRefused(t, r.database, response, before)
}

// The personal token APIs grant no issue-create: a Settings page that cannot draw the scope sends a
// token's whole set without it on every change, so a token holding it would lose it there. Through
// /api/v1 and /api/v2, from alice's browser and from a token of hers that holds issue-create
// itself, a mint naming issue-create, alone or beside person or read, and a change of a token's
// scopes to a set naming it, also for a token that holds it already, are 400 TOKEN_SCOPES_INPUT,
// and write no token and no scope. Each names the scopes these APIs grant, but a change naming read,
// which is refused for read first, as every change to read only is. A mint that names no scopes
// is the control: it answers 201 with person and approve, never issue-create.
func TestPersonalTokenAPIsGrantNoIssueCreate(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	holder := personalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove, model.ScopeIssueCreate)
	targets := []string{
		personalTokenID(t, database, personalTokenHolding(t, database, model.ScopePerson)),
		personalTokenID(t, database, personalTokenHolding(t, database, model.ScopePerson, model.ScopeIssueCreate)),
	}
	type attempt struct {
		method, route string
		body          map[string]any
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		path := prefix + "/me/agent-tokens"
		for _, sender := range []struct {
			name string
			send tokenSender
		}{
			{"alice's browser", browserSender(handler)},
			{"a token of alice's holding issue-create", bearerSender(handler, holder)},
		} {
			t.Run(prefix+" from "+sender.name, func(t *testing.T) {
				for _, scopes := range [][]string{
					{model.ScopeIssueCreate},
					{model.ScopePerson, model.ScopeIssueCreate},
					{model.ScopeRead, model.ScopeIssueCreate},
				} {
					attempts := []attempt{{http.MethodPost, path, map[string]any{"name": "issue creation", "scopes": scopes}}}
					for _, target := range targets {
						attempts = append(attempts, attempt{http.MethodPatch, path + "/" + target, map[string]any{"scopes": scopes}})
					}
					for _, attempt := range attempts {
						before := listedTokenScopes(t, handler)
						writers := countRows(t, database, "select count(*) from agent_tokens")
						readers := countRows(t, database, "select count(*) from agent_read_tokens")
						response := sender.send(t, attempt.method, attempt.route, attempt.body)
						// A mint's answer holds the token's plaintext, so a failure names the status,
						// the code and the refusal's text, never the body.
						refusal := decodeTokenAnswer[refusalAnswer](t, response)
						named := attempt.method == http.MethodPatch && slices.Contains(scopes, model.ScopeRead) ||
							strings.Contains(refusal.Error, "the scopes are person, approve, p0 and read")
						if response.Code != http.StatusBadRequest || refusal.Code != apicode.TokenScopesInput.V1Name() || !named {
							t.Errorf("%s %s naming %q: status %d code %q %q, want 400 %s naming the scopes these APIs grant",
								attempt.method, attempt.route, scopes, response.Code, refusal.Code, refusal.Error, apicode.TokenScopesInput.V1Name())
						}
						requireTokensUnchanged(t, handler, before)
						if got := countRows(t, database, "select count(*) from agent_tokens"); got != writers {
							t.Errorf("%s %s naming %q left %d writing tokens, want %d", attempt.method, attempt.route, scopes, got, writers)
						}
						if got := countRows(t, database, "select count(*) from agent_read_tokens"); got != readers {
							t.Errorf("%s %s naming %q left %d read-only tokens, want %d", attempt.method, attempt.route, scopes, got, readers)
						}
					}
				}
				response := sender.send(t, http.MethodPost, path, map[string]any{"name": "default scopes"})
				if response.Code != http.StatusCreated {
					t.Fatalf("mint with no scopes: status %d, want %d", response.Code, http.StatusCreated)
				}
				want := []string{model.ScopePerson, model.ScopeApprove}
				if got := listedTokenScopes(t, handler)[decodeTokenAnswer[createAgentTokenResponse](t, response).ID]; !slices.Equal(got, want) {
					t.Errorf("a mint with no scopes gave %q, want %q", got, want)
				}
			})
		}
	}
}

// A personal token that holds issue-create already, as a build whose token APIs granted it wrote
// it, keeps that authority and no more: with DISPATCH_ISSUE_CREATE_SCOPE on it creates issues, is
// refused P0 (403 OAUTH_SCOPE_REQUIRED naming p0) and a mint (it holds no person); a change that
// leaves issue-create out removes it, after which a create is 403 ISSUE_CREATE_SCOPE_REQUIRED; and
// a change that names it again is 400 TOKEN_SCOPES_INPUT, leaving the token without it. A
// read-only token is refused a create 403 READ_ONLY_TOKEN.
func TestAHeldPersonalIssueCreateKeepsItsBoundsAndIsRemovable(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	if response := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": brokerTestProject, "name": "Held creation authority",
	}); response.Code != http.StatusCreated {
		t.Fatalf("create project: status %d, want %d", response.Code, http.StatusCreated)
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		t.Run(prefix, func(t *testing.T) {
			path := prefix + "/me/agent-tokens"
			creator := personalTokenHolding(t, rig.database, model.ScopeIssueCreate)
			id := personalTokenID(t, rig.database, creator)
			create := func(t *testing.T, title string, extra map[string]any) *httptest.ResponseRecorder {
				t.Helper()
				body := map[string]any{"project": brokerTestProject, "title": title + " " + prefix, "force": true, "actor": sessionActor()}
				maps.Copy(body, extra)
				return agentRequest(t, rig.handler, http.MethodPost, prefix+"/issues", body, creator)
			}
			if created := create(t, "Held authority", nil); created.Code != http.StatusCreated {
				t.Fatalf("create with a held issue-create: status %d, want %d", created.Code, http.StatusCreated)
			}
			p0 := create(t, "Held authority at P0", map[string]any{"priority": 0})
			requireRefused(t, p0, http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
			if got, want := p0.Header().Get("WWW-Authenticate"), `Bearer error="insufficient_scope", scope="`+model.ScopeP0+`"`; got != want {
				t.Errorf("P0 challenge = %q, want %q", got, want)
			}
			before := listedTokenScopes(t, rig.handler)
			mint := agentRequest(t, rig.handler, http.MethodPost, path, map[string]any{
				"name": "cannot mint", "scopes": []string{model.ScopePerson},
			}, creator)
			if refusal := decodeTokenAnswer[refusalAnswer](t, mint); mint.Code != http.StatusForbidden || refusal.Code != apicode.OAuthScopeRequired.V1Name() {
				t.Errorf("a mint by a token holding issue-create alone: status %d code %q, want 403 %s", mint.Code, refusal.Code, apicode.OAuthScopeRequired.V1Name())
			}
			requireTokensUnchanged(t, rig.handler, before)

			removed := rig.asPerson(t, http.MethodPatch, path+"/"+id, map[string]any{"scopes": []string{}})
			if removed.Code != http.StatusOK {
				t.Fatalf("remove issue-create: status %d, want %d", removed.Code, http.StatusOK)
			}
			if got := listedTokenScopes(t, rig.handler)[id]; len(got) != 0 {
				t.Errorf("after the removal the token holds %q, want none", got)
			}
			requireRefused(t, create(t, "Removed authority", nil), http.StatusForbidden, apicode.IssueCreateScopeRequired.V1Name())
			restored := rig.asPerson(t, http.MethodPatch, path+"/"+id, map[string]any{"scopes": []string{model.ScopeIssueCreate}})
			requireRefused(t, restored, http.StatusBadRequest, apicode.TokenScopesInput.V1Name())
			if got := listedTokenScopes(t, rig.handler)[id]; len(got) != 0 {
				t.Errorf("after a refused restore the token holds %q, want none", got)
			}

			readerResponse := rig.asPerson(t, http.MethodPost, path, map[string]any{
				"name": "reader", "scopes": []string{model.ScopeRead, model.ScopePerson},
			})
			if readerResponse.Code != http.StatusCreated {
				t.Fatalf("mint a reader: status %d, want %d", readerResponse.Code, http.StatusCreated)
			}
			reader := decodeTokenAnswer[createAgentTokenResponse](t, readerResponse).Token
			readOnly := agentRequest(t, rig.handler, http.MethodPost, prefix+"/issues", map[string]any{
				"project": brokerTestProject, "title": "Read only " + prefix, "force": true, "actor": sessionActor(),
			}, reader)
			requireRefused(t, readOnly, http.StatusForbidden, apicode.ReadOnlyToken.V1Name())
		})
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
