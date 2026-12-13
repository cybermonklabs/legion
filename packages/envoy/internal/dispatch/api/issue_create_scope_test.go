package api

import (
	"context"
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

func TestPersonalTokenAPIsMintIssueCreateOnlyWhenNamed(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	holder := personalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove, model.ScopeIssueCreate)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, send := range []tokenSender{browserSender(handler), bearerSender(handler, holder)} {
			for _, scopes := range [][]string{
				nil,
				{model.ScopeIssueCreate},
				{model.ScopePerson, model.ScopeIssueCreate},
			} {
				body := map[string]any{"name": "issue creation"}
				want := scopes
				if scopes == nil {
					want = []string{model.ScopePerson, model.ScopeApprove}
				} else {
					body["scopes"] = scopes
				}
				response := send(t, http.MethodPost, prefix+"/me/agent-tokens", body)
				if response.Code != http.StatusCreated {
					t.Fatalf("%s mint %q: status %d, want %d", prefix, scopes, response.Code, http.StatusCreated)
				}
				minted := decodeTokenAnswer[createAgentTokenResponse](t, response)
				if minted.Token == "" || !slices.Equal(minted.Scopes, want) {
					t.Fatalf("mint answered token present=%t scopes=%q, want %q", minted.Token != "", minted.Scopes, want)
				}
				if got := listedTokenScopes(t, handler)[minted.ID]; !slices.Equal(got, want) {
					t.Errorf("listed scopes = %q, want %q", got, want)
				}
			}
		}
	}
}

func TestPersonalTokenAPIsRemoveAndRestoreIssueCreate(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	if response := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
		"key": brokerTestProject, "name": "Token creation authority",
	}); response.Code != http.StatusCreated {
		t.Fatalf("create project: status %d, want %d", response.Code, http.StatusCreated)
	}
	holder := personalTokenHolding(t, rig.database, model.ScopePerson, model.ScopeApprove, model.ScopeIssueCreate)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, send := range []tokenSender{browserSender(rig.handler), bearerSender(rig.handler, holder)} {
			path := prefix + "/me/agent-tokens"
			response := send(t, http.MethodPost, path, map[string]any{
				"name": "creator", "scopes": []string{model.ScopeIssueCreate},
			})
			if response.Code != http.StatusCreated {
				t.Fatalf("mint creator: status %d, want %d", response.Code, http.StatusCreated)
			}
			minted := decodeTokenAnswer[createAgentTokenResponse](t, response)
			for step, scopes := range [][]string{
				{model.ScopeIssueCreate}, {}, {model.ScopeIssueCreate},
			} {
				if step > 0 {
					changed := send(t, http.MethodPatch, path+"/"+minted.ID, map[string]any{"scopes": scopes})
					if changed.Code != http.StatusOK {
						t.Fatalf("change creator to %q: status %d, want %d", scopes, changed.Code, http.StatusOK)
					}
					if got := decodeTokenAnswer[model.AgentToken](t, changed).Scopes; !slices.Equal(got, scopes) {
						t.Errorf("changed scopes = %q, want %q", got, scopes)
					}
				}
				if got := listedTokenScopes(t, rig.handler)[minted.ID]; !slices.Equal(got, scopes) {
					t.Errorf("listed scopes = %q, want %q", got, scopes)
				}
				created := agentRequest(t, rig.handler, http.MethodPost, prefix+"/issues", map[string]any{
					"project": brokerTestProject, "title": fmt.Sprintf("Creator %s step %d", minted.ID, step),
					"force": true, "actor": sessionActor(),
				}, minted.Token)
				if len(scopes) == 0 {
					refusal := decodeTokenAnswer[refusalAnswer](t, created)
					if created.Code != http.StatusForbidden || refusal.Code != apicode.IssueCreateScopeRequired.V1Name() {
						t.Errorf("create without authority: status %d, want %d %s", created.Code, http.StatusForbidden, apicode.IssueCreateScopeRequired.V1Name())
					}
				} else if created.Code != http.StatusCreated {
					t.Fatalf("create with restored authority: status %d, want %d", created.Code, http.StatusCreated)
				}
			}
		}
	}
}

func TestPersonalTokenAPIsBoundIssueCreateDelegation(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	caller := personalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove)
	targets := []string{
		"",
		personalTokenID(t, database, personalTokenHolding(t, database, model.ScopePerson)),
		personalTokenID(t, database, personalTokenHolding(t, database, model.ScopePerson, model.ScopeIssueCreate)),
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		path := prefix + "/me/agent-tokens"
		for _, target := range targets {
			method, route := http.MethodPatch, path+"/"+target
			body := map[string]any{"scopes": []string{model.ScopePerson, model.ScopeIssueCreate}}
			if target == "" {
				method, route = http.MethodPost, path
				body["name"] = "not delegated"
			}
			before := listedTokenScopes(t, handler)
			response := agentRequest(t, handler, method, route, body, caller)
			refusal := decodeTokenAnswer[refusalAnswer](t, response)
			if response.Code != http.StatusForbidden || refusal.Code != apicode.OAuthScopeRequired.V1Name() {
				t.Errorf("delegation: status %d, want %d %s", response.Code, http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
			}
			if !strings.Contains(refusal.Error, model.ScopeIssueCreate) {
				t.Error("delegation refusal names no issue-create scope")
			}
			if got, want := response.Header().Get("WWW-Authenticate"), `Bearer error="insufficient_scope", scope="issue-create"`; got != want {
				t.Errorf("delegation challenge = %q, want %q", got, want)
			}
			requireTokensUnchanged(t, handler, before)
		}
	}
}

func TestPersonalTokenAPIsRefuseReadBesideIssueCreateBeforeStorage(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	browser := browserSender(handler)
	writer := personalTokenID(t, database, personalTokenHolding(t, database, model.ScopePerson))
	minted := browser(t, http.MethodPost, agentTokensPath, map[string]any{
		"name": "reader", "scopes": []string{model.ScopeRead, model.ScopePerson},
	})
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint reader: status %d, want %d", minted.Code, http.StatusCreated)
	}
	reader := decodeTokenAnswer[createAgentTokenResponse](t, minted).ID
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		path := prefix + "/me/agent-tokens"
		for _, attempt := range []struct {
			method, route string
			scopes        []string
		}{
			{http.MethodPost, path, []string{model.ScopeRead, model.ScopeIssueCreate}},
			{http.MethodPost, path, []string{model.ScopeRead, model.ScopePerson, model.ScopeIssueCreate}},
			{http.MethodPatch, path + "/" + reader, []string{model.ScopeRead, model.ScopeIssueCreate}},
			{http.MethodPatch, path + "/" + writer, []string{model.ScopeRead, model.ScopeIssueCreate}},
			{http.MethodPatch, path + "/" + reader, []string{model.ScopeIssueCreate}},
		} {
			before := listedTokenScopes(t, handler)
			writers := countRows(t, database, "select count(*) from agent_tokens")
			readers := countRows(t, database, "select count(*) from agent_read_tokens")
			body := map[string]any{"scopes": attempt.scopes}
			if attempt.method == http.MethodPost {
				body["name"] = "invalid combination"
			}
			response := browser(t, attempt.method, attempt.route, body)
			refusal := decodeTokenAnswer[refusalAnswer](t, response)
			if response.Code != http.StatusBadRequest || refusal.Code != apicode.TokenScopesInput.V1Name() {
				t.Errorf("%s %s: status %d, want %d %s", attempt.method, attempt.route, response.Code, http.StatusBadRequest, apicode.TokenScopesInput.V1Name())
			}
			requireTokensUnchanged(t, handler, before)
			if got := countRows(t, database, "select count(*) from agent_tokens"); got != writers {
				t.Errorf("refused request left %d writing tokens, want %d", got, writers)
			}
			if got := countRows(t, database, "select count(*) from agent_read_tokens"); got != readers {
				t.Errorf("refused request left %d read-only tokens, want %d", got, readers)
			}
		}
	}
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
			"name": "reader", "scopes": []string{model.ScopeRead, model.ScopePerson},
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
			t.Errorf("mint without person: status %d, want %d %s", mint.Code, http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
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

// The issue-create scope changes permission to create, not the credential's project sight:
// its list admits private projects, and a public project needs no entry.
func TestIssueCreateTokensKeepThePrivateProjectListRule(t *testing.T) {
	t.Parallel()
	rig := newBrokerTokenRigOn(t, testServerOptions{issueCreateScope: true})
	for _, project := range []string{"PRIVP", "PRIVQ", "PUBOUT"} {
		response := rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{
			"key": project, "name": "Issue creation in " + project,
		})
		if response.Code != http.StatusCreated {
			t.Fatalf("create project %s: %d %s", project, response.Code, response.Body.String())
		}
	}
	for _, project := range []string{"PRIVP", "PRIVQ"} {
		makeRLSPrivate(t, rig.database, rig.served.deps.Events, project)
	}
	minted := rig.asPerson(t, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
		"name": "Issue creator for PRIVP", "scopes": []string{model.ScopeIssueCreate}, "projects": []string{"PRIVP"},
	})
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint issue-create token: %d %s", minted.Code, minted.Body.String())
	}
	token := decodeTokenAnswer[createAgentTokenResponse](t, minted)
	if !slices.Equal(token.Scopes, []string{model.ScopeIssueCreate}) || !slices.Equal(token.Projects, []string{"PRIVP"}) {
		t.Fatalf("minted scopes=%v projects=%v, want issue-create alone and [PRIVP]", token.Scopes, token.Projects)
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, row := range []struct {
			name, project string
			created       bool
		}{
			{"a listed private project", "PRIVP", true},
			{"an unlisted private project answers as missing", "PRIVQ", false},
			{"an unlisted public project", "PUBOUT", true},
		} {
			t.Run(prefix+" "+row.name, func(t *testing.T) {
				send := func(project string) *httptest.ResponseRecorder {
					return agentRequest(t, rig.handler, http.MethodPost, prefix+"/issues", map[string]any{
						"project": project, "title": "Issue creator project rule " + prefix + " " + row.project,
						"force": true, "actor": sessionActor(),
					}, token.Token)
				}
				awaitBackgroundWrites(t, rig.served)
				before := issueCreateRowCounts(t, rig.database)
				if row.created {
					response := send(row.project)
					if response.Code != http.StatusCreated {
						t.Fatalf("create in %s: %d %s, want 201", row.project, response.Code, response.Body.String())
					}
					issue := decodeBody[model.Issue](t, response)
					if issue.Project != row.project {
						t.Errorf("create answered project %s, want %s", issue.Project, row.project)
					}
					awaitBackgroundWrites(t, rig.served)
					if got := issueCreateRowCounts(t, rig.database)["issues"]; got != before["issues"]+1 {
						t.Errorf("create left %d issues, want %d", got, before["issues"]+1)
					}
					return
				}
				missing, hidden := send("NOPE"), send(row.project)
				if missing.Code < 400 {
					t.Fatalf("nonexistent project create: %d %s, want a refusal", missing.Code, missing.Body.String())
				}
				if hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
					t.Errorf("unlisted private project create: %d %s, want the same token's nonexistent-project response %d %s",
						hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
				}
				awaitBackgroundWrites(t, rig.served)
				after := issueCreateRowCounts(t, rig.database)
				for table, want := range before {
					if got := after[table]; got != want {
						t.Errorf("refused project create changed %s from %d rows to %d", table, want, got)
					}
				}
			})
		}
	}
}
