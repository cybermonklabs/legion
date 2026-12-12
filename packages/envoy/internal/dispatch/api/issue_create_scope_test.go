package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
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
