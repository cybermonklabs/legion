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
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ciphertoken"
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

func CapabilityFixture(t *testing.T) storetest.Filled {
	t.Helper()
	return storetest.Filled{Key: "api capability checks (capabilityFixture)", Fill: func(ctx context.Context, database *store.Store) error {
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
			{apitest.CapabilityTitled, "The issue the title checks rename", nil},
			{apitest.CapabilityOwnP0, "An issue whose own priority is 0", 0},
			{apitest.CapabilityPriorityTwo, "An issue whose own priority is 2", 2},
			{apitest.CapabilityControlled, "An issue the controller makes P0", 2},
			{apitest.CapabilityKeyedPriority, "An issue a keyed check asks about", 2},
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
		})); created.Key != apitest.CapabilityPrivateIssue {
			t.Fatalf("filed %s, want %s", created.Key, apitest.CapabilityPrivateIssue)
		}
		apitest.CreateIssueAsk(t, handler, apitest.CapabilityPrivateIssue, "Is the private work done?")
		apitest.AccessWrite(t, database, "make the capability fixture's project private", func(tx pgx.Tx) error {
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
				[]any{apitest.BrokerTestProject, apitest.CapabilityControllerSession}},
			{"a comment sharing a prefix", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
				[]any{apitest.ChosenID(apitest.CapabilityCommentPrefix, 1), apitest.CapabilityTitled, apitest.IdPrefixAuthor, "The first comment that shares its prefix."}},
			{"a second comment sharing it", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
				[]any{apitest.ChosenID(apitest.CapabilityCommentPrefix, 2), apitest.CapabilityTitled, apitest.IdPrefixAuthor, "The second comment that shares its prefix."}},
			{"the private comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
				[]any{apitest.CapabilityPrivateComment, apitest.CapabilityPrivateIssue, apitest.IdPrefixAuthor, "A comment of the private issue."}},
		} {
			if _, err := database.Pool.Exec(ctx, statement.sql, statement.args...); err != nil {
				return fmt.Errorf("write %s: %w", statement.what, err)
			}
		}
		return WriteCredentialClassRows(ctx, database)
	}}
}

func CapabilityTwins(t *testing.T, fill storetest.Filled, options TestServerOptions, broker ...func(*ciphertoken.Options)) (check, call *BrokerTokenRig) {
	t.Helper()
	broker = append([]func(*ciphertoken.Options){apitest.ServeDelegationForTest}, broker...)
	twin := func(options TestServerOptions) *BrokerTokenRig {
		options.Store = storetest.OpenFilled(t, fill)
		return NewCapabilityServingRig(t, options, true, broker...)
	}
	check = twin(options)
	options.Tracer = nil
	call = twin(options)
	return check, call
}

func NewCapabilityServingRig(t *testing.T, options TestServerOptions, cookie bool, broker ...func(*ciphertoken.Options)) *BrokerTokenRig {
	t.Helper()
	var wire *apitest.CapabilityWire
	if options.Tracer != nil {
		wire = &apitest.CapabilityWire{Database: options.Store, Sent: &storetest.SentStatements{}}
		options.Store = storetest.SentStore(t, options.Store, wire.Sent, func(config *pgxpool.Config) {
			config.MinConns, config.MinIdleConns = 0, 0
		})
	}
	if cookie {
		pool := options.Store.Pool
		if options.Tracer != nil {
			pool = storetest.Traced(t, pool, options.Tracer, nil)
		}
		options.Identity = identity.CookieIdentity{SigningKey: apitest.TestSigningKey, Sessions: peoplestore.NewPgSessionStore(pool)}
	}
	rig := NewBrokerTokenRigOn(t, options, broker...)
	rig.wire = wire
	return rig
}

func fixedPersonalToken(name string) string {
	random := sha256.Sum256([]byte("capability credential class " + name))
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

func CredentialClasses(t *testing.T, issuer *apitest.ServiceTokenIssuer, cut asof.Cut, rigs ...*BrokerTokenRig) []apitest.CredentialClass {
	t.Helper()
	generation, err := peoplestore.NewPgSessionStore(rigs[0].Database.Pool).EnsureSession(t.Context(), apitest.BrokerTestPerson)
	if err != nil {
		t.Fatalf("read the browser session: %v", err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(apitest.BrokerTestPerson, generation, apitest.TestSigningKey, true))
	if err != nil {
		t.Fatalf("parse the browser session cookie: %v", err)
	}
	caller := NewBrokerCaller(t)
	broker := func(name, token string, answer ciphertoken.Introspection) apitest.CredentialClass {
		for _, rig := range rigs {
			rig.Broker.Says(token, answer)
		}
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
	delegated.ProjectScope, delegated.Projects = ciphertoken.ProjectScopeDelegated, []string{apitest.BrokerTestProject}
	delegated.Act = &oauthwire.Actor{Subject: ciphertoken.LegionDaemonSessionPrefix + apitest.BrokerTestProject}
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

type CapabilityRig struct {
	Check, Call *BrokerTokenRig
	Classes     []apitest.CredentialClass
}

func (rig CapabilityRig) RowID(t *testing.T, statement string) string {
	t.Helper()
	var id string
	if err := rig.Check.Database.Pool.QueryRow(t.Context(), statement).Scan(&id); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return id
}

// requireRowsHeld fails a test of a row that its caller may not read where no such row is stored:
// that row and a missing one get one answer, so the test would pass and compare nothing.
func (rig CapabilityRig) RequireRowsHeld(t *testing.T, what string, ids ...string) {
	t.Helper()
	for _, twin := range []*BrokerTokenRig{rig.Check, rig.Call} {
		var absent []string
		if err := twin.Database.Pool.QueryRow(t.Context(), apitest.AbsentRowsStatement, ids).Scan(&absent); err != nil {
			t.Fatalf("%s: read whether its rows are stored: %v", what, err)
		}
		if len(absent) != 0 {
			t.Fatalf("%s: no row holds %v, so the case is of no stored row", what, absent)
		}
	}
}

func CheckCaller(served *api.ServerForTest, request *http.Request) (core.RuleCallerForTest, error) {
	actor, human, err := api.ServerOptionalActorForTest(served, request)
	if err != nil {
		return core.RuleCallerForTest{}, err
	}
	return api.ServerCallerOfForTest(served, core.AdmitCallerForTest(request, *core.NewResolvedCallerForTest(core.ResolvedCallerFieldsForTest{Actor: actor, Human: human})))
}

func NewCapabilityRig(t *testing.T, options TestServerOptions, broker ...func(*ciphertoken.Options)) CapabilityRig {
	t.Helper()
	issuer := apitest.NewServiceTokenIssuer(t)
	options.Oidc = issuer.Verifier(t)
	check, call := CapabilityTwins(t, CapabilityFixture(t), options, broker...)
	cut := asof.CutAt(apitest.DatabaseClock(t, check.Database).Add(-time.Hour))
	return CapabilityRig{Check: check, Call: call, Classes: CredentialClasses(t, issuer, cut, check, call)}
}

func (rig CapabilityRig) Class(t *testing.T, name string) apitest.CredentialClass {
	t.Helper()
	return apitest.CredentialClassNamed(t, rig.Classes, name)
}

func (rig CapabilityRig) Ask(t *testing.T, class apitest.CredentialClass, command string, targets map[string]string, policy map[string]any) apitest.Checked {
	t.Helper()
	answered := rig.Send(t, class, apitest.CapabilityRequest(class, command, targets, policy), nil)
	if answered.Response.Code != http.StatusOK {
		t.Fatalf("%s's check of %s answered %d %s, want 200", class.Name, command, answered.Response.Code, answered.Response.Body)
	}
	apitest.RequireNoStandIn(t, answered.Response)
	return answered
}

func (rig CapabilityRig) TracedAsk(t *testing.T, class apitest.CredentialClass, command string, targets map[string]string, policy map[string]any) apitest.CapabilityAnswerForTest {
	t.Helper()
	response, _ := rig.TracedSend(t, class, apitest.CapabilityRequest(class, command, targets, policy))
	return apitest.DecodeBody[apitest.CapabilityAnswerForTest](t, response)
}

func (rig CapabilityRig) recordFirstUse(t *testing.T, class apitest.CredentialClass) {
	t.Helper()
	rig.Check.Serve(class.Request(t, http.MethodGet, "/api/v1/whoami", nil))
}

func (rig CapabilityRig) TracedSend(t *testing.T, class apitest.CredentialClass, body map[string]any) (*httptest.ResponseRecorder, []apitest.RequestTraceStatement) {
	t.Helper()
	response, check := rig.recordedSend(t, class, body, func() { rig.recordFirstUse(t, class) })
	statements := check.marked()
	apitest.RequireCapabilityReadOnlyTransaction(t, statements)
	if check.caller.cookie && !slices.ContainsFunc(statements[:apitest.CheckBegins(statements)], func(statement apitest.RequestTraceStatement) bool {
		return apitest.NormalizedStatement(statement.Sql) == apitest.CallerSessionStatement && statement.CallerResolution
	}) {
		t.Errorf("the browser's check recorded no caller session-generation lookup before its transaction: %+v", statements)
	}
	return response, statements
}

type recordedCheck struct {
	caller     capabilityCaller
	statements []apitest.RequestTraceStatement
	sent       []storetest.SentStatement
}

func (check recordedCheck) marked() []apitest.RequestTraceStatement {
	statements := slices.Clone(check.statements)
	check.caller.markCallerStatements(statements, check.sent)
	return statements
}

// BorrowedCheck is one capability check of a token that a Legion daemon borrowed, as the server ran
// it or changed. Each method that changes it answers a changed copy.
type BorrowedCheck struct {
	recordedCheck
	fence, use, useStep, person, personStep int
}

// BorrowedCheck sends the check as TracedSend does, with a token that a Legion daemon borrowed.
func (rig CapabilityRig) BorrowedCheck(t *testing.T, class apitest.CredentialClass, body map[string]any) BorrowedCheck {
	t.Helper()
	_, recorded := rig.recordedSend(t, class, body, func() {
		rig.recordFirstUse(t, class)
		rig.Check.Served.SessionRecords.Forget()
	})
	if recorded.caller.borrowingProject == "" {
		t.Fatalf("no Legion daemon borrowed %s's token", class.Name)
	}
	after := func(start int, sql string) int {
		found := slices.IndexFunc(recorded.statements[start:], func(statement apitest.RequestTraceStatement) bool {
			return apitest.NormalizedStatement(statement.Sql) == sql
		})
		if found < 0 {
			t.Fatalf("the check ran no %q at or after its statement %d: %+v", sql, start, recorded.statements)
		}
		return start + found
	}
	_, _, use := store.SessionUseStatementsForTest()
	check := BorrowedCheck{recordedCheck: recorded, fence: after(0, apitest.FenceReadStatement)}
	check.use = after(check.fence, apitest.NormalizedStatement(use))
	check.useStep = after(check.use, apitest.FenceStepReadStatement)
	check.person = after(check.useStep, apitest.SessionTieWriteStatement)
	check.personStep = after(check.person, apitest.FenceStepReadStatement)
	return check
}

// Faults is what is wrong with the check's statements (apitest.CapabilityTransactionFaults).
func (check BorrowedCheck) Faults() []string {
	return apitest.CapabilityTransactionFaults(check.marked())
}

// BorrowedBy is the check as one of a token that project's daemon borrowed, or no daemon where
// project is empty.
func (check BorrowedCheck) BorrowedBy(project string) BorrowedCheck {
	check.caller.borrowingProject = project
	return check
}

// WithASecondFenceRead is the check with its read of the fence run twice.
func (check BorrowedCheck) WithASecondFenceRead() BorrowedCheck {
	check.statements = slices.Insert(slices.Clone(check.statements), check.fence, check.statements[check.fence])
	check.sent = slices.Insert(slices.Clone(check.sent), check.fence, check.sent[check.fence])
	return check
}

// WithTheUseUnfenced is the check whose record of the session's use has no step of the fence.
func (check BorrowedCheck) WithTheUseUnfenced() BorrowedCheck {
	return check.without(check.use+1, check.useStep+1)
}

// WithThePersonUnfenced is the check whose record of the session's person has no step of the fence.
func (check BorrowedCheck) WithThePersonUnfenced() BorrowedCheck {
	return check.without(check.person+1, check.personStep+1)
}

// WithThePersonRepeatedUntraced is the check that records the session's person twice, the second time
// with no status observation of the statement.
func (check BorrowedCheck) WithThePersonRepeatedUntraced() BorrowedCheck {
	again := check.statements[check.person]
	again.Traced = false
	check.statements = slices.Insert(slices.Clone(check.statements), check.person+1, again)
	check.sent = slices.Insert(slices.Clone(check.sent), check.person+1, check.sent[check.person])
	return check
}

func (check BorrowedCheck) without(from, to int) BorrowedCheck {
	check.statements = slices.Delete(slices.Clone(check.statements), from, to)
	check.sent = slices.Delete(slices.Clone(check.sent), from, to)
	return check
}

func (rig CapabilityRig) recordedSend(t *testing.T, class apitest.CredentialClass, body map[string]any, before func()) (*httptest.ResponseRecorder, recordedCheck) {
	t.Helper()
	wire := rig.Check.wire
	if wire == nil {
		t.Fatal("the capability request has no wire recorder on its server and identity pools")
	}
	wire.Mu.Lock()
	defer wire.Mu.Unlock()
	before()
	request := class.Request(t, http.MethodPost, apitest.CapabilityChecksPath, body)
	caller := capabilityRequestCaller(t, rig.Check, wire.Database, request)
	AwaitQuietDatabase(t, wire.Database, false)
	firstTrip, firstStatement := wire.Sent.RoundTripCount(), len(wire.Sent.Statements())
	trace := &apitest.RequestTrace{}
	response := rig.Check.Serve(request.WithContext(context.WithValue(request.Context(), apitest.RequestTraceKey{}, trace)))
	AwaitQuietDatabase(t, wire.Database, false)
	if blind := wire.Sent.Blind(); len(blind) != 0 {
		t.Fatalf("the capability recorder could not read the complete wire: %v", blind)
	}
	status := trace.Read()
	var statements []apitest.RequestTraceStatement
	var sentStatements []storetest.SentStatement
	completed, matched := 0, 0
	connections := map[int]*pgx.Conn{}
	statusConnections := map[*pgx.Conn]int{}
	for _, trip := range wire.Sent.RoundTripsSince(firstTrip) {
		if len(trip.Refused) != 0 {
			t.Errorf("the check's wire exchange on connection %d was refused before execution: %+v", trip.Connection, trip.Refused)
		}
		for _, sent := range trip.Statements {
			completed++
			if sent.SQL == storetest.PoolPing || sent.ConnectionFirst && sent.SQL == store.RecordDefaultStatementTimeoutQuery {
				continue
			}
			statement := apitest.RequestTraceStatement{Sql: sent.SQL, Connection: trip.Connection, Failed: sent.Failed, Code: sent.Code}
			if matched < len(status) && apitest.NormalizedStatement(status[matched].Sql) == apitest.NormalizedStatement(sent.SQL) {
				observed := status[matched]
				statement.Before, statement.After = observed.Before, observed.After
				if previous := connections[trip.Connection]; previous != nil && previous != observed.Conn {
					t.Errorf("wire connection %d has status observations from two pgx connections", trip.Connection)
				}
				if previous := statusConnections[observed.Conn]; previous != 0 && previous != trip.Connection {
					t.Errorf("one pgx connection has wire observations from connections %d and %d", previous, trip.Connection)
				}
				statusConnections[observed.Conn] = trip.Connection
				connections[trip.Connection] = observed.Conn
				statement.Traced = true
				matched++
			}
			statements = append(statements, statement)
			sentStatements = append(sentStatements, sent)
		}
	}
	if executed := len(wire.Sent.Statements()) - firstStatement; completed != executed {
		t.Errorf("the check completed %d wire statements but only %d belong to completed exchanges", executed, completed)
	}
	if matched != len(status) {
		t.Errorf("the check's wire stream accounts for %d of %d status observations: %+v", matched, len(status), status)
	}
	if response.Code != http.StatusOK {
		t.Fatalf("%s's check answered %d %s, want 200", class.Name, response.Code, response.Body)
	}
	return response, recordedCheck{caller: caller, statements: statements, sent: sentStatements}
}

func (rig CapabilityRig) Send(t *testing.T, class apitest.CredentialClass, body map[string]any, headers http.Header) apitest.Checked {
	t.Helper()
	request := class.Request(t, http.MethodPost, apitest.CapabilityChecksPath, body)
	for name, values := range headers {
		request.Header[name] = values
	}
	response := rig.Check.Serve(request)
	answered := apitest.Checked{Response: response}
	if response.Code == http.StatusOK {
		answered.Answer = apitest.DecodeBody[apitest.CapabilityAnswerForTest](t, response)
	}
	return answered
}

var callRefusals struct {
	mu       sync.Mutex
	contract *TourContract
	routes   map[string]core.ApiRouteForTest
}

func (rig CapabilityRig) MakeCall(t *testing.T, class apitest.CredentialClass, command string, arguments, added map[string]any) apitest.CallResult {
	t.Helper()
	call, err := GoingCallOf(api.ServerGoingV2ForTest(rig.Call.Served), command, arguments, class.Session)
	if err != nil {
		t.Fatalf("%s's call of %s: %v", class.Name, command, err)
	}
	if actor := class.Actor(); actor != nil {
		call.Body["actor"] = actor
	}
	maps.Copy(call.Body, added)
	request := class.Request(t, call.Route.Method, call.Path, call.Body)
	response := rig.Call.Serve(request)
	result := apitest.CallResult{Status: response.Code, Body: response.Body.String(), Method: request.Method, Path: request.URL.EscapedPath()}
	if response.Code >= http.StatusBadRequest {
		result.Code = apitest.DecodeBody[core.ErrorBodyForTest](t, response).Code
		callRefusals.mu.Lock()
		defer callRefusals.mu.Unlock()
		if callRefusals.contract == nil {
			callRefusals.contract, callRefusals.routes = NewTourContract(t), map[string]core.ApiRouteForTest{}
			for _, route := range api.ServerRoutesForTest(&api.ServerForTest{Server: &core.Server{}}) {
				callRefusals.routes[route.Method+" "+route.Pattern] = route
			}
		}
		route, served := callRefusals.routes[call.Route.Method+" "+call.Route.Pattern]
		if !served {
			t.Fatalf("%s calls %s %s, which the table does not hold", command, call.Route.Method, call.Route.Pattern)
		}
		callRefusals.contract.HoldStatusOrDefault(t, route, response)
	}
	return result
}
