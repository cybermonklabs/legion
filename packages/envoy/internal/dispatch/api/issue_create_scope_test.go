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
								requireRefused(t, response, http.StatusForbidden, apicode.IssueCreateScopeRequired.V1Name())
								_, message := refusalOf(t, response)
								if !strings.Contains(message, model.ScopeIssueCreate) {
									t.Errorf("refusal %q names no issue-create scope", message)
								}
								if got, want := response.Header().Get("WWW-Authenticate"), `Bearer error="insufficient_scope", scope="issue-create"`; got != want {
									t.Errorf("challenge = %q, want %q", got, want)
								}
								after := issueCreateRowCounts(t, rig.database)
								for table, want := range before {
									if got := after[table]; got != want {
										t.Errorf("refused create changed %s from %d rows to %d", table, want, got)
									}
								}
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

// The reader stage must not let an expanded model.Scopes change either token API's mint or edit
// inputs, or give issue-create through a mint that names no scopes.
func TestIssueCreateReaderDoesNotEnableTokenMintOrEdit(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	holder := personalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove, model.ScopeIssueCreate)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		path := prefix + "/me/agent-tokens"
		before := listedTokenScopes(t, handler)
		refused := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
			"name": "not mintable", "scopes": []string{model.ScopeIssueCreate},
		}, "alice")
		if refused.Code != http.StatusBadRequest {
			t.Fatalf("mint with an unsupported scope: status %d, want %d", refused.Code, http.StatusBadRequest)
		}
		requireRefused(t, refused, http.StatusBadRequest, apicode.TokenScopesInput.V1Name())
		requireTokensUnchanged(t, handler, before)
		target := personalTokenHolding(t, database, model.ScopePerson)
		id := personalTokenID(t, database, target)
		before = listedTokenScopes(t, handler)
		refused = dispatchRequest(t, handler, http.MethodPatch, path+"/"+id, map[string]any{
			"scopes": []string{model.ScopePerson, model.ScopeIssueCreate},
		}, "alice")
		if refused.Code != http.StatusBadRequest {
			t.Fatalf("edit with an unsupported scope: status %d, want %d", refused.Code, http.StatusBadRequest)
		}
		requireRefused(t, refused, http.StatusBadRequest, apicode.TokenScopesInput.V1Name())
		requireTokensUnchanged(t, handler, before)
		for _, send := range []tokenSender{browserSender(handler), bearerSender(handler, holder)} {
			minted := send(t, http.MethodPost, path, map[string]any{"name": "unchanged defaults"})
			if minted.Code != http.StatusCreated {
				t.Fatalf("mint with no scopes: status %d, want %d", minted.Code, http.StatusCreated)
			}
			var token createAgentTokenResponse
			if err := json.Unmarshal(minted.Body.Bytes(), &token); err != nil {
				t.Fatal("mint with no scopes: response is not a token object")
			}
			if got := listedTokenScopes(t, handler)[token.ID]; !slices.Equal(got, []string{model.ScopePerson, model.ScopeApprove}) {
				t.Errorf("default mint gave %q, want person and approve without issue-create", got)
			}
		}
	}
}

// TestProjectScopedIssueCreateTokenIsBoundStrictlyToItsOneProject verifies that under
// DISPATCH_ISSUE_CREATE_SCOPE=on, a project-scoped broker token holding issue-create creates issues
// only in its exact named project (never in another public project, even though CredentialCovers
// covers public projects), preserves its actual dynamic session and act.scopes=["issue-create"],
// cannot mint personal tokens or set P0 without P0 authority, and that unmarked issue-pod tokens,
// shared public-session named tokens (even if spoofed), and combined legion-status+issue-create
// tokens cannot create issues, while personal issue-create-only tokens still create in any project.
func TestProjectScopedIssueCreateTokenIsBoundStrictlyToItsOneProject(t *testing.T) {
	t.Parallel()
	const (
		projectA = "PROJA"
		projectB = "PROJB"
	)
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	for _, proj := range []struct{ key, name string }{{projectA, "Project A"}, {projectB, "Project B"}} {
		if response := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
			"key": proj.key, "name": proj.name,
		}); response.Code != http.StatusCreated {
			t.Fatalf("create project %s: %d %s", proj.key, response.Code, response.Body.String())
		}
	}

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

	requireIssueCreateRefused := func(t *testing.T, response *httptest.ResponseRecorder, before map[string]int64) {
		t.Helper()
		requireRefused(t, response, http.StatusForbidden, apicode.IssueCreateScopeRequired.V1Name())
		_, message := refusalOf(t, response)
		if !strings.Contains(message, model.ScopeIssueCreate) {
			t.Errorf("refusal %q names no issue-create scope", message)
		}
		if got, want := response.Header().Get("WWW-Authenticate"), `Bearer error="insufficient_scope", scope="issue-create"`; got != want {
			t.Errorf("challenge = %q, want %q", got, want)
		}
		after := issueCreateRowCounts(t, rig.database)
		for table, want := range before {
			if got := after[table]; got != want {
				t.Errorf("refused create changed %s from %d rows to %d", table, want, got)
			}
		}
	}

	// whoami reports project A and ["issue-create"] alone for Controller A.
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

	// Controller A creates in A (v1 & v2) across initial and replacement dynamic sessions, with
	// actor proven as that actual session and act.scopes == ["issue-create"].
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

	// Controller A is refused in public project B (v1 & v2, native & external import), zero writes.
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
				awaitBackgroundWrites(t, rig.served)
				before := issueCreateRowCounts(t, rig.database)
				response := rig.serve(ctrlA.presenting(t, http.MethodPost, path, ctrlAToken1, body))
				awaitBackgroundWrites(t, rig.served)
				requireIssueCreateRefused(t, response, before)
			})
		}
	}

	// Controller B creates in B (v1 & v2) and is refused in A (v1 & v2, zero writes).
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
			awaitBackgroundWrites(t, rig.served)
			before := issueCreateRowCounts(t, rig.database)
			response := rig.serve(ctrlB.presenting(t, http.MethodPost, path, ctrlBToken, map[string]any{
				"project": projectA, "title": fmt.Sprintf("Controller B cross-project %d", serial), "force": true,
			}))
			awaitBackgroundWrites(t, rig.served)
			requireIssueCreateRefused(t, response, before)
		})
	}

	// Unmarked issue-pod account for A is refused in both A and B (v1 & v2, zero writes).
	for _, target := range []string{projectA, projectB} {
		for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
			t.Run("unmarked issue pod refused in "+target+" "+path, func(t *testing.T) {
				serial++
				awaitBackgroundWrites(t, rig.served)
				before := issueCreateRowCounts(t, rig.database)
				response := rig.serve(workerA.presenting(t, http.MethodPost, path, workerAToken, map[string]any{
					"project": target, "title": fmt.Sprintf("Worker refused %d", serial), "force": true,
				}))
				awaitBackgroundWrites(t, rig.served)
				requireIssueCreateRefused(t, response, before)
			})
		}
	}

	// Controller A cannot mint personal tokens (403 OAUTH_SCOPE_REQUIRED) and cannot set P0 without
	// P0 scope or controller binding.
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

	// Personal issue-create-only token (callerProject == "") still creates in both A and B.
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

	// Shared public-session named token (Projects: nil) gets no issue-create scope even if spoofed.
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
			awaitBackgroundWrites(t, rig.served)
			before := issueCreateRowCounts(t, rig.database)
			response := rig.serve(sharedPublic.presenting(t, http.MethodPost, "/api/v1/issues", sharedPublicToken, map[string]any{
				"project": target, "title": fmt.Sprintf("Shared public spoofed %d", serial), "force": true,
			}))
			awaitBackgroundWrites(t, rig.served)
			requireIssueCreateRefused(t, response, before)
		}
	})

	// LegionStatus and IssueCreate are never combined on a broker token.
	t.Run("legion-status and issue-create are never combined", func(t *testing.T) {
		whoamiResp := rig.serve(spoofedBoth.presenting(t, http.MethodGet, "/api/v1/whoami", spoofedBothToken, nil))
		if whoamiResp.Code != http.StatusOK {
			t.Fatalf("whoami: %d %s", whoamiResp.Code, whoamiResp.Body.String())
		}
		if got := decodeBody[whoamiAnswer](t, whoamiResp); slices.Contains(got.Scopes, model.ScopeIssueCreate) {
			t.Errorf("spoofed combined token whoami scopes = %q, must not hold issue-create beside legion-status", got.Scopes)
		}
		serial++
		awaitBackgroundWrites(t, rig.served)
		before := issueCreateRowCounts(t, rig.database)
		response := rig.serve(spoofedBoth.presenting(t, http.MethodPost, "/api/v1/issues", spoofedBothToken, map[string]any{
			"project": projectA, "title": fmt.Sprintf("Combined scopes refused %d", serial), "force": true,
		}))
		awaitBackgroundWrites(t, rig.served)
		requireIssueCreateRefused(t, response, before)
	})
}
