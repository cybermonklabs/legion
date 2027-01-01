//go:build testhooks

package testserver

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/cipheroauth"
	"github.com/cybermonklabs/legion/packages/envoy/ciphertoken"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/identity"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/peoplestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func WriteFixture(t *testing.T) storetest.Filled {
	t.Helper()
	return storetest.Filled{Key: "api write answers (WriteFixture)", Fill: func(ctx context.Context, database *store.Store) error {
		handler, deps, _, stop := NewStoppableTestServer(t, TestServerOptions{Store: database})
		defer stop()
		person := func(method, path string, body any) *httptest.ResponseRecorder {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), apitest.BrokerTestPerson))
			return response
		}
		for _, project := range []string{apitest.BrokerTestProject, apitest.PrivateTestProject} {
			apitest.RequireTaken(t, "create project "+project, person(http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
		}
		for _, issue := range []struct {
			key, title string
			priority   any
		}{
			{apitest.WriteIssueTitled, "The issue the title checks rename", nil},
			{apitest.WriteIssueOwnP0, "An issue whose own priority is 0", 0},
			{apitest.WriteIssuePriorityTwo, "An issue whose own priority is 2", 2},
			{apitest.WriteIssueControlled, "An issue the controller makes P0", 2},
			{apitest.WriteIssueKeyed, "An issue a keyed check asks about", 2},
		} {
			body := map[string]any{"project": apitest.BrokerTestProject, "title": issue.title, "force": true}
			if issue.priority != nil {
				body["priority"] = issue.priority
			}
			if created := apitest.CreatedIssue(t, "file "+issue.key, person(http.MethodPost, "/api/v2/issues", body)); created.Key != issue.key {
				t.Fatalf("filed %s, want %s", created.Key, issue.key)
			}
		}
		if created := apitest.CreatedIssue(t, "file the private issue", person(http.MethodPost, "/api/v2/issues", map[string]any{
			"project": apitest.PrivateTestProject, "title": "Private work", "force": true,
		})); created.Key != apitest.WriteIssuePrivate {
			t.Fatalf("filed %s, want %s", created.Key, apitest.WriteIssuePrivate)
		}
		apitest.CreateIssueAsk(t, handler, apitest.WriteIssuePrivate, "Is the private work done?")
		apitest.AccessWrite(t, database, "make the write fixture's project private", func(tx pgx.Tx) error {
			by := model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}
			if _, _, err := access.SetOwner(ctx, tx, deps.Events, apitest.PrivateTestProject, apitest.BrokerTestPerson, by); err != nil {
				return err
			}
			if _, _, err := access.SetVisibility(ctx, tx, deps.Events, apitest.PrivateTestProject, model.ProjectPrivate, by); err != nil {
				return err
			}
			return nil
		})
		for _, statement := range []struct {
			what, sql string
			args      []any
		}{
			{"the controller", `insert into project_controllers (project_key, session, written_at, publication_revision, published_session) values ($1, $2, now(), 1, $2)`,
				[]any{apitest.BrokerTestProject, apitest.WriteControllerSession}},
			{"a comment sharing a prefix", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
				[]any{apitest.ChosenID(apitest.WriteCommentPrefix, 1), apitest.WriteIssueTitled, apitest.IdPrefixAuthor, "The first comment that shares its prefix."}},
			{"a second comment sharing it", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
				[]any{apitest.ChosenID(apitest.WriteCommentPrefix, 2), apitest.WriteIssueTitled, apitest.IdPrefixAuthor, "The second comment that shares its prefix."}},
			{"the private comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
				[]any{apitest.WriteCommentPrivate, apitest.WriteIssuePrivate, apitest.IdPrefixAuthor, "A comment of the private issue."}},
		} {
			if _, err := database.Pool.Exec(ctx, statement.sql, statement.args...); err != nil {
				return fmt.Errorf("write %s: %w", statement.what, err)
			}
		}
		return WriteCredentialClassRows(ctx, database)
	}}
}

func NewWriteServingRig(t *testing.T, options TestServerOptions, broker ...func(*ciphertoken.Options)) *BrokerTokenRig {
	t.Helper()
	pool := options.Store.Pool
	if options.Tracer != nil {
		pool = storetest.Traced(t, pool, options.Tracer, nil)
	}
	options.Identity = identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: peoplestore.NewPgSessionStore(pool)}
	return NewBrokerTokenRigOn(t, options, broker...)
}

func fixedPersonalToken(name string) string {
	random := sha256.Sum256([]byte("write credential class " + name))
	return apiaccess.PersonalAgentTokenPrefix + base64.RawURLEncoding.EncodeToString(random[:])
}

var (
	readOnlyPersonalToken = fixedPersonalToken("read-only-personal")
	WritingPersonalToken  = fixedPersonalToken("writing-personal")
)

func WriteCredentialClassRows(ctx context.Context, database *store.Store) error {
	if _, err := peoplestore.NewPgSessionStore(database.Pool).EnsureSession(ctx, apitest.BrokerTestPerson); err != nil {
		return err
	}
	for _, token := range []struct {
		table, plaintext string
		scopes           []string
	}{{"agent_read_tokens", readOnlyPersonalToken, []string{model.ScopeRead}}, {"agent_tokens", WritingPersonalToken, []string{model.ScopePerson}}} {
		hash := sha256.Sum256([]byte(token.plaintext))
		if _, err := database.Pool.Exec(ctx, `insert into `+token.table+` (owner, name, token_hash, prefix, scopes) values ($1, $2, $3, $4, $5)`,
			apitest.BrokerTestPerson, "credential class", hash[:], token.plaintext[len(apiaccess.PersonalAgentTokenPrefix):len(apiaccess.PersonalAgentTokenPrefix)+apiaccess.AgentTokenPrefixLengthForTest], token.scopes); err != nil {
			return fmt.Errorf("write a personal token: %w", err)
		}
	}
	return nil
}

func CredentialClasses(t *testing.T, issuer *apitest.ServiceTokenIssuer, cut asof.Cut, rig *BrokerTokenRig) []apitest.CredentialClass {
	t.Helper()
	generation, err := peoplestore.NewPgSessionStore(rig.Database.Pool).EnsureSession(t.Context(), apitest.BrokerTestPerson)
	if err != nil {
		t.Fatalf("read the browser session: %v", err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(apitest.BrokerTestPerson, generation, apitest.TestSigningKey, true))
	if err != nil {
		t.Fatalf("parse the browser session cookie: %v", err)
	}
	caller := NewBrokerCaller(t)
	broker := func(name, token string, answer ciphertoken.Introspection) apitest.CredentialClass {
		rig.Broker.Says(token, answer)
		return apitest.CredentialClass{Name: name, Session: answer.Session, Request: func(t *testing.T, method, path string, body any) *http.Request {
			return caller.Presenting(t, method, path, token, body)
		}}
	}
	bearer := func(token string) func(*testing.T, string, string, any) *http.Request {
		return func(t *testing.T, method, path string, body any) *http.Request {
			return apitest.BrokerRequest(t, method, path, body, "Bearer "+token, "")
		}
	}
	browser := func(t *testing.T, method, path string, body any) *http.Request {
		request := apitest.BrokerRequest(t, method, path, body, "", "")
		request.AddCookie(cookie)
		if method != http.MethodGet {
			request.Header.Set("Origin", apitest.TestServerURL)
		}
		return request
	}
	serviceToken := issuer.MintMethod(t, apitest.ServiceTokenAudience)
	pod := apitest.PersonScopedTokenAnswer(caller.Jkt)
	pod.PersonPod = true
	delegated := apitest.PersonScopedTokenAnswer(caller.Jkt)
	delegated.Subject, delegated.Scope = apitest.BrokerTestSession, ""
	delegated.ProjectScope, delegated.Projects = cipheroauth.ProjectScopeDelegated, []string{apitest.BrokerTestProject}
	delegated.Act = &cipheroauth.Actor{Subject: cipheroauth.LegionDaemonSessionPrefix + apitest.BrokerTestProject}
	return []apitest.CredentialClass{
		{Name: "browser", Request: browser},
		broker("person-broker", "person", apitest.PersonScopedTokenAnswer(caller.Jkt)),
		broker("person-pod", "pod", pod),
		broker("project-scoped", "project", apitest.LiveNamedToken(caller.Jkt)),
		broker("service-broker", "service", apitest.ServiceOnlyToken(caller.Jkt)),
		broker("box-sign-in", "box", apitest.SignInApproveAnswer(caller.Jkt)),
		broker("results-only", "results", apitest.ResultsOnlyToken(caller.Jkt, apitest.ResultsTokenProject)),
		broker("approve-only", "approve", apitest.ApproveOnlyAnswer(caller.Jkt)),
		broker("delegated", "delegated", delegated),
		broker("read-only-broker", "reader", apitest.ReadOnlyToken(caller.Jkt)),
		broker("cut", "cut", apitest.CutTokenAnswer(t, caller.Jkt, cut)),
		{Name: "read-only-personal", Acting: true, Request: bearer(readOnlyPersonalToken)},
		{Name: "writing-personal", Acting: true, Request: bearer(WritingPersonalToken)},
		{Name: "shared-agent", Acting: true, Request: bearer("agent-token")},
		{Name: "service-token", Acting: true, Request: bearer(serviceToken)},
	}
}

func UnseenCredentialClass(t *testing.T, project string, rig *BrokerTokenRig) apitest.CredentialClass {
	t.Helper()
	caller := NewBrokerCaller(t)
	answer := apitest.LiveNamedToken(caller.Jkt)
	answer.Person, answer.Projects = apitest.UnlistedPerson, []string{project}
	rig.Broker.Says("unseen", answer)
	return apitest.CredentialClass{Name: "project-scoped-unseen", Session: apitest.BrokerTestSession, Request: func(t *testing.T, method, path string, body any) *http.Request {
		return caller.Presenting(t, method, path, "unseen", body)
	}}
}

type WriteRig struct {
	*BrokerTokenRig
	Classes []apitest.CredentialClass
}

func (rig WriteRig) RowID(t *testing.T, statement string) string {
	t.Helper()
	var id string
	if err := rig.Database.Pool.QueryRow(t.Context(), statement).Scan(&id); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return id
}

// RequireRowsHeld fails a test of a row that its caller may not read where no such row is stored:
// that row and a missing one get one answer, so the test would pass and compare nothing.
func (rig WriteRig) RequireRowsHeld(t *testing.T, what string, ids ...string) {
	t.Helper()
	var absent []string
	if err := rig.Database.Pool.QueryRow(t.Context(), apitest.AbsentRowsStatement, ids).Scan(&absent); err != nil {
		t.Fatalf("%s: read whether its rows are stored: %v", what, err)
	}
	if len(absent) != 0 {
		t.Fatalf("%s: no row holds %v, so the case is of no stored row", what, absent)
	}
}

func NewWriteRig(t *testing.T, options TestServerOptions, broker ...func(*ciphertoken.Options)) WriteRig {
	t.Helper()
	return NewWriteRigOn(t, WriteFixture(t), options, broker...)
}

// NewWriteRigOn serves the rows of fill, with each credential class that writes them.
func NewWriteRigOn(t *testing.T, fill storetest.Filled, options TestServerOptions, broker ...func(*ciphertoken.Options)) WriteRig {
	t.Helper()
	issuer := apitest.NewServiceTokenIssuer(t)
	options.Oidc, options.Store = issuer.Verifier(t), storetest.OpenFilled(t, fill)
	served := NewWriteServingRig(t, options, append([]func(*ciphertoken.Options){apitest.ServeDelegationForTest}, broker...)...)
	cut := asof.CutAt(apitest.DatabaseClock(t, served.Database).Add(-time.Hour))
	return WriteRig{BrokerTokenRig: served, Classes: CredentialClasses(t, issuer, cut, served)}
}

func (rig WriteRig) Class(t *testing.T, name string) apitest.CredentialClass {
	t.Helper()
	return apitest.CredentialClassNamed(t, rig.Classes, name)
}

// WithCallerTx runs fn in one read-only transaction, as the caller that class admits.
func (rig WriteRig) WithCallerTx(t *testing.T, class apitest.CredentialClass, fn func(context.Context, pgx.Tx, core.RuleCallerForTest)) {
	t.Helper()
	ctx := t.Context()
	tx, err := rig.Database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin read-only transaction for %s: %v", class.Name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	request := class.Request(t, http.MethodGet, "/api/v2/me", nil)
	actor, human, err := api.ServerOptionalActorForTest(rig.Served, request)
	var caller core.RuleCallerForTest
	if err == nil {
		caller, err = api.ServerCallerOfForTest(rig.Served, core.AdmitCallerForTest(request, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: actor, Human: human})))
	}
	if err == nil {
		caller, err = core.RuleCallerWithViewerForTest(caller, ctx, tx)
	}
	if err != nil {
		t.Fatalf("resolve caller %s: %v", class.Name, err)
	}
	fn(ctx, tx, caller)
}

var callRefusals struct {
	mu       sync.Mutex
	contract *TourContract
	routes   map[string]core.ApiRouteForTest
}

func holdCallRefusal(t *testing.T, name string, response *httptest.ResponseRecorder) {
	t.Helper()
	callRefusals.mu.Lock()
	defer callRefusals.mu.Unlock()
	if callRefusals.contract == nil {
		callRefusals.contract, callRefusals.routes = NewTourContract(t), map[string]core.ApiRouteForTest{}
		for _, route := range api.ServerRoutesForTest(&api.ServerForTest{Server: &core.Server{}}) {
			callRefusals.routes[route.Method+" "+route.Pattern] = route
		}
	}
	route, served := callRefusals.routes[name]
	if !served {
		t.Fatalf("the table holds no %s", name)
	}
	callRefusals.contract.HoldStatusOrDefault(t, route, response)
}

// MakeCall sends the call that command makes with arguments as class, and added to its body.
func (rig WriteRig) MakeCall(t *testing.T, class apitest.CredentialClass, command string, arguments, added map[string]any) apitest.CallResult {
	t.Helper()
	call, err := GoingCallOf(api.ServerGoingV2ForTest(rig.Served), command, arguments, class.Session)
	if err != nil {
		t.Fatalf("%s's call of %s: %v", class.Name, command, err)
	}
	if actor := class.Actor(); actor != nil {
		call.Body["actor"] = actor
	}
	maps.Copy(call.Body, added)
	return rig.SendCall(t, class, call.Route.Method, call.Route.Pattern, call.Path, call.Body)
}

// SendCall sends body to path, which the route of pattern serves, as class.
func (rig WriteRig) SendCall(t *testing.T, class apitest.CredentialClass, method, pattern, path string, body any) apitest.CallResult {
	t.Helper()
	return rig.SendRequest(t, pattern, class.Request(t, method, path, body))
}

// SendRequest sends request, which the route of pattern serves, and holds a refusal to the contract.
func (rig WriteRig) SendRequest(t *testing.T, pattern string, request *http.Request) apitest.CallResult {
	t.Helper()
	response := rig.Serve(request)
	result := apitest.CallResult{Status: response.Code, Body: response.Body.String(), Method: request.Method, Path: request.URL.EscapedPath()}
	if response.Code >= http.StatusBadRequest {
		result.Code = apitest.DecodeBody[core.ErrorBodyForTest](t, response).Code
		holdCallRefusal(t, request.Method+" "+pattern, response)
	}
	return result
}
