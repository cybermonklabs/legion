//go:build testhooks

package issues_test

import (
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/dispatch/internal/api/access"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apicode"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
)

// Every route that creates an issue - both API versions, their external-import form and the
// Legion daemon's outage route - judges the authenticated credential before creating anything.
// A body's session name grants no scope, and issue-create alone changes neither the actor nor the
// existing P0 rule. The daemon's broker token holds legion-status and never issue-create: the
// deployment's outage grant lets it open its own project's outage issue on the outage route alone,
// and no create on either issue API.
func TestEveryIssueCreatorRequiresItsAuthorizedScope(t *testing.T) {
	t.Parallel()
	for _, setting := range []struct {
		name    string
		on      bool
		granted []string
	}{
		{"enforcement off", false, nil},
		{"enforcement on", true, nil},
		{"enforcement on with the outage grant", true, []string{apitest.BrokerTestProject}},
	} {
		t.Run(setting.name, func(t *testing.T) {
			on := setting.on
			rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{IssueCreateScope: on, OutageIssueProjects: setting.granted})
			if response := rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{
				"key": apitest.BrokerTestProject, "name": "Issue creation",
			}); response.Code != http.StatusCreated {
				t.Fatalf("create project: %d %s", response.Code, response.Body.String())
			}
			if setting.granted == nil {
				requireCredentialCreates(t, rig, on)
			}
			requireTheDaemonsCreates(t, rig, on, setting.granted)
		})
	}
}

func requireCredentialCreates(t *testing.T, rig *testserver.BrokerTokenRig, on bool) {
	t.Helper()
	parentResponse := rig.AsPerson(t, http.MethodPost, "/api/v1/issues", map[string]any{
		"project": apitest.BrokerTestProject, "title": "Parent of the scope probes", "force": true,
	})
	if parentResponse.Code != http.StatusCreated {
		t.Fatalf("create parent: %d %s", parentResponse.Code, parentResponse.Body.String())
	}
	parent := apitest.DecodeBody[model.Issue](t, parentResponse).Key
	serial := 0
	for _, row := range []struct {
		name, session string
		scopes        []string
	}{
		{"neither scope", "ses_create_unscoped", nil},
		{"neither scope naming the daemon", core.LegionDaemonSessionPrefixForTest + apitest.BrokerTestProject, nil},
		{"person", "ses_create_person", []string{model.ScopePerson}},
		{"issue-create alone", "ses_create_granted", []string{model.ScopeIssueCreate}},
	} {
		token := testserver.PersonalTokenHolding(t, rig.Database, row.scopes...)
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
						"project": apitest.BrokerTestProject, "title": title, "force": true,
						"actor": map[string]any{"kind": "session", "id": row.session},
					}
					if form.child {
						body["parent"] = parent
					}
					if form.external {
						body["external"] = fmt.Sprintf("example/repo#%d", serial)
					}
					testserver.AwaitBackgroundWrites(t, rig.Served)
					before := apitest.IssueCreateRowCounts(t, rig.Database)
					response := apitest.AgentRequest(t, rig.Handler, http.MethodPost, path, body, token)
					testserver.AwaitBackgroundWrites(t, rig.Served)
					if on && len(row.scopes) == 0 {
						testserver.RequireIssueCreateRefused(t, rig.Database, response, before)
						return
					}
					if strings.HasPrefix(row.session, core.LegionDaemonSessionPrefixForTest) {
						apitest.RequireRefused(t, response, http.StatusForbidden, apicode.ActorSessionMismatch.V1Name())
						if after := apitest.IssueCreateRowCounts(t, rig.Database); !maps.Equal(after, before) {
							t.Errorf("the refused create changed the rows from %v to %v", before, after)
						}
						return
					}
					if response.Code != http.StatusCreated {
						t.Fatalf("create: %d %s, want 201", response.Code, response.Body.String())
					}
					issue := apitest.DecodeBody[model.Issue](t, response)
					actor := apitest.LatestEventActor(t, rig.Database, issue.Key, "issue.created")
					if actor.Kind != "session" || actor.ID != row.session || actor.Owner == nil || *actor.Owner != "alice" {
						t.Errorf("create recorded actor %+v, want session %s owned by alice", actor, row.session)
					}
					if issue.CreatedBy == nil || !reflect.DeepEqual(*issue.CreatedBy, actor) {
						t.Errorf("created issue actor %+v, want event actor %+v", issue.CreatedBy, actor)
					}
					if form.child && (issue.Parent == nil || *issue.Parent != parent) || !form.child && issue.Parent != nil {
						t.Errorf("created issue parent %v does not match child=%t of %s", issue.Parent, form.child, parent)
					}
					if got := apitest.CountRows(t, rig.Database, "select count(*) from issues"); got != before["issues"]+1 {
						t.Errorf("create left %d issues, want %d", got, before["issues"]+1)
					}
				})
			}
		}
	}
	creator := testserver.PersonalTokenHolding(t, rig.Database, model.ScopeIssueCreate)
	for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
		response := apitest.AgentRequest(t, rig.Handler, http.MethodPost, path, map[string]any{
			"project": apitest.BrokerTestProject, "title": "Issue-create grants no P0 " + path, "priority": 0,
			"actor": apitest.SessionActor(),
		}, creator)
		apitest.RequireP0Refusal(t, response)
	}
}

func requireTheDaemonsCreates(t *testing.T, rig *testserver.BrokerTokenRig, on bool, granted []string) {
	t.Helper()
	daemon := testserver.NewBrokerCaller(t)
	rig.Broker.Says("daemon", testserver.LiveDaemonToken(daemon.Jkt))
	for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
		t.Run("the daemon's own token "+path, func(t *testing.T) {
			create := func() *http.Request {
				return daemon.Presenting(t, http.MethodPost, path, "daemon", map[string]any{
					"project": apitest.BrokerTestProject, "title": "The daemon's own create on " + path, "force": true,
				})
			}
			if on {
				rig.RequireCreateRefused(t, create)
				return
			}
			apitest.WantStatus(t, "the daemon's create with enforcement off", rig.Serve(create()), http.StatusCreated)
		})
	}
	t.Run("the daemon's outage issue", func(t *testing.T) {
		join := func() *http.Request {
			request := daemon.Presenting(t, http.MethodPost, "/api/v2/projects/"+apitest.BrokerTestProject+"/legion-outages", "daemon",
				apitest.OutageJoin(1, 1, apitest.BrokerTestProject+"-1/task", "launch refused"))
			request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
			return request
		}
		if on && !slices.Contains(granted, apitest.BrokerTestProject) {
			testserver.AwaitBackgroundWrites(t, rig.Served)
			before := apitest.IssueCreateRowCounts(t, rig.Database)
			response := rig.Serve(join())
			testserver.AwaitBackgroundWrites(t, rig.Served)
			testserver.RequireIssueCreateRefused(t, rig.Database, response, before)
			if _, message := testserver.RefusalOf(t, response); !strings.Contains(message, "DISPATCH_ISSUE_CREATE_OUTAGE_PROJECTS") || !strings.Contains(message, apitest.BrokerTestProject) {
				t.Errorf("the refused join says %q, want the outage grant and project %s named", message, apitest.BrokerTestProject)
			}
			if got := apitest.CountRows(t, rig.Database, "select count(*) from core_outage_items"); got != 0 {
				t.Errorf("the refused join left %d outage items, want none", got)
			}
			return
		}
		opened := apitest.DecodeBody[core.LegionOutageRecordForTest](t, apitest.WantStatus(t, "the daemon's outage join", rig.Serve(join()), http.StatusOK))
		actor := apitest.LatestEventActor(t, rig.Database, opened.Issue, "issue.created")
		if opened.Issue == "" || actor.Kind != "session" || actor.ID != core.LegionDaemonSessionPrefixForTest+apitest.BrokerTestProject {
			t.Errorf("the join opened issue %q created by %+v, want an issue created by session %s%s", opened.Issue, actor, core.LegionDaemonSessionPrefixForTest, apitest.BrokerTestProject)
		}
	})
}

func TestPersonalTokenAPIsMintIssueCreateOnlyWhenNamed(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	holder := testserver.PersonalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove, model.ScopeIssueCreate)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, send := range []apitest.TokenSender{apitest.BrowserSender(handler), apitest.BearerSender(handler, holder)} {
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
				minted := apitest.DecodeTokenAnswer[access.CreateAgentTokenResponseForTest](t, response)
				if minted.Token == "" || !slices.Equal(minted.Scopes, want) {
					t.Fatalf("mint answered token present=%t scopes=%q, want %q", minted.Token != "", minted.Scopes, want)
				}
				if got := apitest.ListedTokenScopes(t, handler)[minted.ID]; !slices.Equal(got, want) {
					t.Errorf("listed scopes = %q, want %q", got, want)
				}
			}
		}
	}
}

func TestPersonalTokenAPIsRemoveAndRestoreIssueCreate(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{IssueCreateScope: true})
	if response := rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{
		"key": apitest.BrokerTestProject, "name": "Token creation authority",
	}); response.Code != http.StatusCreated {
		t.Fatalf("create project: status %d, want %d", response.Code, http.StatusCreated)
	}
	holder := testserver.PersonalTokenHolding(t, rig.Database, model.ScopePerson, model.ScopeApprove, model.ScopeIssueCreate)
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		for _, send := range []apitest.TokenSender{apitest.BrowserSender(rig.Handler), apitest.BearerSender(rig.Handler, holder)} {
			path := prefix + "/me/agent-tokens"
			response := send(t, http.MethodPost, path, map[string]any{
				"name": "creator", "scopes": []string{model.ScopeIssueCreate},
			})
			if response.Code != http.StatusCreated {
				t.Fatalf("mint creator: status %d, want %d", response.Code, http.StatusCreated)
			}
			minted := apitest.DecodeTokenAnswer[access.CreateAgentTokenResponseForTest](t, response)
			for step, scopes := range [][]string{
				{model.ScopeIssueCreate}, {}, {model.ScopeIssueCreate},
			} {
				if step > 0 {
					changed := send(t, http.MethodPatch, path+"/"+minted.ID, map[string]any{"scopes": scopes})
					if changed.Code != http.StatusOK {
						t.Fatalf("change creator to %q: status %d, want %d", scopes, changed.Code, http.StatusOK)
					}
					if got := apitest.DecodeTokenAnswer[model.AgentToken](t, changed).Scopes; !slices.Equal(got, scopes) {
						t.Errorf("changed scopes = %q, want %q", got, scopes)
					}
				}
				if got := apitest.ListedTokenScopes(t, rig.Handler)[minted.ID]; !slices.Equal(got, scopes) {
					t.Errorf("listed scopes = %q, want %q", got, scopes)
				}
				created := apitest.AgentRequest(t, rig.Handler, http.MethodPost, prefix+"/issues", map[string]any{
					"project": apitest.BrokerTestProject, "title": fmt.Sprintf("Creator %s step %d", minted.ID, step),
					"force": true, "actor": apitest.SessionActor(),
				}, minted.Token)
				if len(scopes) == 0 {
					refusal := apitest.DecodeTokenAnswer[apitest.RefusalAnswer](t, created)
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
	handler, database := testserver.NewTestHandlerWithStore(t)
	caller := testserver.PersonalTokenHolding(t, database, model.ScopePerson, model.ScopeApprove)
	targets := []string{
		"",
		apitest.PersonalTokenID(t, database, testserver.PersonalTokenHolding(t, database, model.ScopePerson)),
		apitest.PersonalTokenID(t, database, testserver.PersonalTokenHolding(t, database, model.ScopePerson, model.ScopeIssueCreate)),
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
			before := apitest.ListedTokenScopes(t, handler)
			response := apitest.AgentRequest(t, handler, method, route, body, caller)
			refusal := apitest.DecodeTokenAnswer[apitest.RefusalAnswer](t, response)
			if response.Code != http.StatusForbidden || refusal.Code != apicode.OAuthScopeRequired.V1Name() {
				t.Errorf("delegation: status %d, want %d %s", response.Code, http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
			}
			if !strings.Contains(refusal.Error, model.ScopeIssueCreate) {
				t.Error("delegation refusal names no issue-create scope")
			}
			if got, want := response.Header().Get("WWW-Authenticate"), `Bearer error="insufficient_scope", scope="issue-create"`; got != want {
				t.Errorf("delegation challenge = %q, want %q", got, want)
			}
			apitest.RequireTokensUnchanged(t, handler, before)
		}
	}
}

func TestPersonalTokenAPIsRefuseReadBesideIssueCreateBeforeStorage(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	browser := apitest.BrowserSender(handler)
	writer := apitest.PersonalTokenID(t, database, testserver.PersonalTokenHolding(t, database, model.ScopePerson))
	minted := browser(t, http.MethodPost, apitest.AgentTokensPath, map[string]any{
		"name": "reader", "scopes": []string{model.ScopeRead, model.ScopePerson},
	})
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint reader: status %d, want %d", minted.Code, http.StatusCreated)
	}
	reader := apitest.DecodeTokenAnswer[access.CreateAgentTokenResponseForTest](t, minted).ID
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
			before := apitest.ListedTokenScopes(t, handler)
			writers := apitest.CountRows(t, database, "select count(*) from agent_tokens")
			readers := apitest.CountRows(t, database, "select count(*) from agent_read_tokens")
			body := map[string]any{"scopes": attempt.scopes}
			if attempt.method == http.MethodPost {
				body["name"] = "invalid combination"
			}
			response := browser(t, attempt.method, attempt.route, body)
			refusal := apitest.DecodeTokenAnswer[apitest.RefusalAnswer](t, response)
			if response.Code != http.StatusBadRequest || refusal.Code != apicode.TokenScopesInput.V1Name() {
				t.Errorf("%s %s: status %d, want %d %s", attempt.method, attempt.route, response.Code, http.StatusBadRequest, apicode.TokenScopesInput.V1Name())
			}
			apitest.RequireTokensUnchanged(t, handler, before)
			if got := apitest.CountRows(t, database, "select count(*) from agent_tokens"); got != writers {
				t.Errorf("refused request left %d writing tokens, want %d", got, writers)
			}
			if got := apitest.CountRows(t, database, "select count(*) from agent_read_tokens"); got != readers {
				t.Errorf("refused request left %d read-only tokens, want %d", got, readers)
			}
		}
	}
}

func TestPersonalIssueCreateTokensKeepAuthorityBoundaries(t *testing.T) {
	t.Parallel()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{IssueCreateScope: true})
	if response := rig.AsPerson(t, http.MethodPost, "/api/v2/projects", map[string]any{
		"key": apitest.BrokerTestProject, "name": "Creation authority boundaries",
	}); response.Code != http.StatusCreated {
		t.Fatalf("create project: status %d, want %d", response.Code, http.StatusCreated)
	}
	for _, prefix := range []string{"/api/v1", "/api/v2"} {
		path := prefix + "/me/agent-tokens"
		creatorResponse := rig.AsPerson(t, http.MethodPost, path, map[string]any{
			"name": "creator", "scopes": []string{model.ScopeIssueCreate},
		})
		readerResponse := rig.AsPerson(t, http.MethodPost, path, map[string]any{
			"name": "reader", "scopes": []string{model.ScopeRead, model.ScopePerson},
		})
		if creatorResponse.Code != http.StatusCreated || readerResponse.Code != http.StatusCreated {
			t.Fatalf("mint boundary tokens: creator status %d; reader status %d; want both %d",
				creatorResponse.Code, readerResponse.Code, http.StatusCreated)
		}
		creator := apitest.DecodeTokenAnswer[access.CreateAgentTokenResponseForTest](t, creatorResponse).Token
		reader := apitest.DecodeTokenAnswer[access.CreateAgentTokenResponseForTest](t, readerResponse).Token
		body := map[string]any{
			"project": apitest.BrokerTestProject, "title": "Scope boundaries " + prefix, "priority": 0,
			"actor": apitest.SessionActor(),
		}
		p0 := apitest.AgentRequest(t, rig.Handler, http.MethodPost, prefix+"/issues", body, creator)
		p0Refusal := apitest.DecodeTokenAnswer[apitest.RefusalAnswer](t, p0)
		if p0.Code != http.StatusForbidden || p0Refusal.Code != apicode.OAuthScopeRequired.V1Name() {
			t.Errorf("create P0: status %d, want %d %s", p0.Code, http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
		}
		if got, want := p0.Header().Get("WWW-Authenticate"), `Bearer error="insufficient_scope", scope="`+model.ScopeP0+`"`; got != want {
			t.Errorf("P0 challenge = %q, want %q", got, want)
		}
		if !strings.Contains(p0Refusal.Error, model.ScopeP0) {
			t.Error("P0 refusal names no p0 scope")
		}
		before := apitest.ListedTokenScopes(t, rig.Handler)
		mint := apitest.AgentRequest(t, rig.Handler, http.MethodPost, path, map[string]any{
			"name": "cannot mint", "scopes": []string{model.ScopeIssueCreate},
		}, creator)
		refusal := apitest.DecodeTokenAnswer[apitest.RefusalAnswer](t, mint)
		if mint.Code != http.StatusForbidden || refusal.Code != apicode.OAuthScopeRequired.V1Name() {
			t.Errorf("mint without person: status %d, want %d %s", mint.Code, http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
		}
		apitest.RequireTokensUnchanged(t, rig.Handler, before)
		delete(body, "priority")
		readOnly := apitest.AgentRequest(t, rig.Handler, http.MethodPost, prefix+"/issues", body, reader)
		refusal = apitest.DecodeTokenAnswer[apitest.RefusalAnswer](t, readOnly)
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
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{IssueCreateScope: true})
	apitest.CreateTestProject(t, rig.Handler, projectA, projectB)

	ctrlA := testserver.NewBrokerCaller(t)
	const ctrlAToken1 = "controller-a-session-1"
	const ctrlAToken2 = "controller-a-session-2"
	rig.Broker.Says(ctrlAToken1, apitest.LiveIssueCreateToken(ctrlA.Jkt, projectA, "ses_ctrl_a_1"))
	rig.Broker.Says(ctrlAToken2, apitest.LiveIssueCreateToken(ctrlA.Jkt, projectA, "ses_ctrl_a_2"))

	ctrlB := testserver.NewBrokerCaller(t)
	const ctrlBToken = "controller-b-session-1"
	rig.Broker.Says(ctrlBToken, apitest.LiveIssueCreateToken(ctrlB.Jkt, projectB, "ses_ctrl_b_1"))

	workerA := testserver.NewBrokerCaller(t)
	const workerAToken = "issue-pod-a-unmarked"
	workerAAnswer := apitest.LiveNamedToken(workerA.Jkt)
	workerAAnswer.Session, workerAAnswer.Projects, workerAAnswer.Scope = "ses_worker_a_1", []string{projectA}, ""
	rig.Broker.Says(workerAToken, workerAAnswer)

	sharedPublic := testserver.NewBrokerCaller(t)
	const sharedPublicToken = "shared-public-spoofed-issue-create"
	sharedPublicAnswer := apitest.LiveNamedToken(sharedPublic.Jkt)
	sharedPublicAnswer.Session, sharedPublicAnswer.Projects, sharedPublicAnswer.Scope = "ses_shared_pub", nil, cipheroauth.ScopeIssueCreate
	rig.Broker.Says(sharedPublicToken, sharedPublicAnswer)

	spoofedBoth := testserver.NewBrokerCaller(t)
	const spoofedBothToken = "spoofed-legion-status-and-issue-create"
	spoofedBothAnswer := apitest.LiveNamedToken(spoofedBoth.Jkt)
	spoofedBothAnswer.Session = core.LegionDaemonSessionPrefixForTest + projectA
	spoofedBothAnswer.Projects = []string{projectA}
	spoofedBothAnswer.Scope = cipheroauth.ScopeLegionStatus + " " + cipheroauth.ScopeIssueCreate
	rig.Broker.Says(spoofedBothToken, spoofedBothAnswer)

	t.Run("controller A whoami reports project and issue-create scope alone", func(t *testing.T) {
		response := rig.Serve(ctrlA.Presenting(t, http.MethodGet, "/api/v2/me", ctrlAToken1, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("whoami: %d %s", response.Code, response.Body.String())
		}
		got := apitest.DecodeBody[apitest.WhoamiAnswer](t, response)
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
				response := rig.Serve(ctrlA.Presenting(t, http.MethodPost, path, sess.token, map[string]any{
					"project": projectA, "title": fmt.Sprintf("Controller A create %d", serial), "force": true,
				}))
				if response.Code != http.StatusCreated {
					t.Fatalf("create in %s: %d %s, want 201", projectA, response.Code, response.Body.String())
				}
				issue := apitest.DecodeBody[model.Issue](t, response)
				actor := apitest.LatestEventActor(t, rig.Database, issue.Key, "issue.created")
				if actor.Kind != "session" || actor.ID != sess.id || !actor.Proven || actor.Owner == nil || *actor.Owner != apitest.BrokerTestPerson {
					t.Errorf("recorded actor = %+v, want proven session %s owned by %s", actor, sess.id, apitest.BrokerTestPerson)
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
				rig.RequireCreateRefused(t, func() *http.Request {
					return ctrlA.Presenting(t, http.MethodPost, path, ctrlAToken1, body)
				})
			})
		}
	}

	for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
		t.Run("the rule refuses the unmarked issue pod before its body is read "+path, func(t *testing.T) {
			rig.RequireCreateRefused(t, func() *http.Request {
				return workerA.Presenting(t, http.MethodPost, path, workerAToken, map[string]any{"project": projectA, "title": 7, "force": true})
			})
		})
		t.Run("controller A passes the rule and its body is read before its project is judged "+path, func(t *testing.T) {
			response := rig.Serve(ctrlA.Presenting(t, http.MethodPost, path, ctrlAToken1, map[string]any{"project": projectB, "title": 7, "force": true}))
			if response.Code != http.StatusBadRequest {
				t.Fatalf("a body naming project B whose title is no string: %d %s, want the decoder's 400", response.Code, response.Body.String())
			}
		})
	}

	for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
		t.Run("controller B creates in B "+path, func(t *testing.T) {
			serial++
			response := rig.Serve(ctrlB.Presenting(t, http.MethodPost, path, ctrlBToken, map[string]any{
				"project": projectB, "title": fmt.Sprintf("Controller B create %d", serial), "force": true,
			}))
			if response.Code != http.StatusCreated {
				t.Fatalf("controller B create in %s: %d %s, want 201", projectB, response.Code, response.Body.String())
			}
		})
		t.Run("controller B refused in A "+path, func(t *testing.T) {
			serial++
			rig.RequireCreateRefused(t, func() *http.Request {
				return ctrlB.Presenting(t, http.MethodPost, path, ctrlBToken, map[string]any{
					"project": projectA, "title": fmt.Sprintf("Controller B cross-project %d", serial), "force": true,
				})
			})
		})
	}

	for _, target := range []string{projectA, projectB} {
		for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
			t.Run("unmarked issue pod refused in "+target+" "+path, func(t *testing.T) {
				serial++
				rig.RequireCreateRefused(t, func() *http.Request {
					return workerA.Presenting(t, http.MethodPost, path, workerAToken, map[string]any{
						"project": target, "title": fmt.Sprintf("Worker refused %d", serial), "force": true,
					})
				})
			})
		}
	}

	t.Run("controller A cannot mint personal tokens", func(t *testing.T) {
		before := apitest.ListedTokenScopes(t, rig.Handler)
		for _, path := range []string{"/api/v1/me/agent-tokens", "/api/v2/me/agent-tokens"} {
			response := rig.Serve(ctrlA.Presenting(t, http.MethodPost, path, ctrlAToken1, map[string]any{"name": "controller-probe"}))
			if response.Code != http.StatusForbidden {
				t.Fatalf("mint with an issue-create-only token: status %d, want %d", response.Code, http.StatusForbidden)
			}
			apitest.RequireRefused(t, response, http.StatusForbidden, apicode.OAuthScopeRequired.V1Name())
		}
		apitest.RequireTokensUnchanged(t, rig.Handler, before)
	})
	t.Run("controller A cannot set P0 without P0 scope or controller binding", func(t *testing.T) {
		for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
			serial++
			response := rig.Serve(ctrlA.Presenting(t, http.MethodPost, path, ctrlAToken1, map[string]any{
				"project": projectA, "title": fmt.Sprintf("Controller A P0 probe %d", serial), "priority": 0, "force": true,
			}))
			apitest.RequireP0Refusal(t, response)
		}
	})

	personalCreator := testserver.PersonalTokenHolding(t, rig.Database, model.ScopeIssueCreate)
	for _, target := range []string{projectA, projectB} {
		for _, path := range []string{"/api/v1/issues", "/api/v2/issues"} {
			t.Run("personal issue-create token creates in "+target+" "+path, func(t *testing.T) {
				serial++
				response := apitest.AgentRequest(t, rig.Handler, http.MethodPost, path, map[string]any{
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
		whoamiResp := rig.Serve(sharedPublic.Presenting(t, http.MethodGet, "/api/v2/me", sharedPublicToken, nil))
		if whoamiResp.Code != http.StatusOK {
			t.Fatalf("whoami: %d %s", whoamiResp.Code, whoamiResp.Body.String())
		}
		if got := apitest.DecodeBody[apitest.WhoamiAnswer](t, whoamiResp); len(got.Scopes) != 0 {
			t.Errorf("shared public-session whoami scopes = %q, want empty", got.Scopes)
		}
		for _, target := range []string{projectA, projectB} {
			serial++
			rig.RequireCreateRefused(t, func() *http.Request {
				return sharedPublic.Presenting(t, http.MethodPost, "/api/v1/issues", sharedPublicToken, map[string]any{
					"project": target, "title": fmt.Sprintf("Shared public spoofed %d", serial), "force": true,
				})
			})
		}
	})

	t.Run("legion-status and issue-create are never combined", func(t *testing.T) {
		whoamiResp := rig.Serve(spoofedBoth.Presenting(t, http.MethodGet, "/api/v2/me", spoofedBothToken, nil))
		if whoamiResp.Code != http.StatusOK {
			t.Fatalf("whoami: %d %s", whoamiResp.Code, whoamiResp.Body.String())
		}
		if got := apitest.DecodeBody[apitest.WhoamiAnswer](t, whoamiResp); len(got.Scopes) != 0 {
			t.Errorf("spoofed combined token whoami scopes = %q, want neither issue-create nor legion-status", got.Scopes)
		}
		serial++
		rig.RequireCreateRefused(t, func() *http.Request {
			return spoofedBoth.Presenting(t, http.MethodPost, "/api/v1/issues", spoofedBothToken, map[string]any{
				"project": projectA, "title": fmt.Sprintf("Combined scopes refused %d", serial), "force": true,
			})
		})
	})
}
