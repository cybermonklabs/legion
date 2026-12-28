package api

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	capabilityChecksPath        = "/api/v2/me/capability-checks"
	capabilityActingSession     = "ses_capability_actor"
	capabilityControllerSession = "ses_capability_controller"
	capabilityTitled            = brokerTestProject + "-1"
	capabilityOwnP0             = brokerTestProject + "-2"
	capabilityPriorityTwo       = brokerTestProject + "-3"
	capabilityControlled        = brokerTestProject + "-4"
	capabilityKeyedPriority     = brokerTestProject + "-5"
	capabilityPrivateIssue      = privateTestProject + "-1"
	capabilityCommentPrefix     = "cafe0001"
	capabilityPrivateComment    = "c0ffee00-0000-4000-8000-000000000001"
	capabilityMissingID         = "c0ffee00-0000-4000-8000-0000000000ff"
)

func capabilityFixture(t *testing.T) storetest.Filled {
	t.Helper()
	return storetest.Filled{Key: "api capability checks (capabilityFixture)", Fill: func(ctx context.Context, database *store.Store) error {
		handler, deps, _, stop := newStoppableTestServer(t, testServerOptions{store: database})
		defer stop()
		person := func(method, path string, body any) *httptest.ResponseRecorder {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, withPerson(brokerRequest(t, method, path, body, "", ""), brokerTestPerson))
			return response
		}
		for _, project := range []string{brokerTestProject, privateTestProject} {
			requireTaken(t, "create project "+project, person(http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
		}
		for _, issue := range []struct {
			key, title string
			priority   any
		}{
			{capabilityTitled, "The issue the title checks rename", nil},
			{capabilityOwnP0, "An issue whose own priority is 0", 0},
			{capabilityPriorityTwo, "An issue whose own priority is 2", 2},
			{capabilityControlled, "An issue the controller makes P0", 2},
			{capabilityKeyedPriority, "An issue a keyed check asks about", 2},
		} {
			body := map[string]any{"project": brokerTestProject, "title": issue.title, "force": true}
			if issue.priority != nil {
				body["priority"] = issue.priority
			}
			if created := createdIssue(t, "file "+issue.key, person(http.MethodPost, "/api/v1/issues", body)); created.Key != issue.key {
				t.Fatalf("filed %s, want %s", created.Key, issue.key)
			}
		}
		if created := createdIssue(t, "file the private issue", person(http.MethodPost, "/api/v1/issues", map[string]any{
			"project": privateTestProject, "title": "Private work", "force": true,
		})); created.Key != capabilityPrivateIssue {
			t.Fatalf("filed %s, want %s", created.Key, capabilityPrivateIssue)
		}
		createIssueAsk(t, handler, capabilityPrivateIssue, "Is the private work done?")
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer func() { _ = tx.Rollback(ctx) }()
		by := model.Actor{Kind: "user", ID: brokerTestPerson}
		if _, _, err := access.SetOwner(ctx, tx, deps.Events, privateTestProject, brokerTestPerson, by); err != nil {
			return err
		}
		if _, _, err := access.SetVisibility(ctx, tx, deps.Events, privateTestProject, model.ProjectPrivate, by); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		for _, statement := range []struct {
			what, sql string
			args      []any
		}{
			{"the controller", `insert into project_controllers (project_key, session, written_at, publication_revision, published_session) values ($1, $2, now(), 1, $2)`,
				[]any{brokerTestProject, capabilityControllerSession}},
			{"a comment sharing a prefix", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
				[]any{chosenID(capabilityCommentPrefix, 1), capabilityTitled, idPrefixAuthor, "The first comment that shares its prefix."}},
			{"a second comment sharing it", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
				[]any{chosenID(capabilityCommentPrefix, 2), capabilityTitled, idPrefixAuthor, "The second comment that shares its prefix."}},
			{"the private comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)`,
				[]any{capabilityPrivateComment, capabilityPrivateIssue, idPrefixAuthor, "A comment of the private issue."}},
		} {
			if _, err := database.Pool.Exec(ctx, statement.sql, statement.args...); err != nil {
				return fmt.Errorf("write %s: %w", statement.what, err)
			}
		}
		return writeCredentialClassRows(ctx, database)
	}}
}

func capabilityTwins(t *testing.T, fill storetest.Filled, options testServerOptions, broker ...func(*ciphertoken.Options)) (check, call *brokerTokenRig) {
	t.Helper()
	broker = append([]func(*ciphertoken.Options){serveDelegationForTest}, broker...)
	twin := func(options testServerOptions) *brokerTokenRig {
		options.store = storetest.OpenFilled(t, fill)
		return newCapabilityServingRig(t, options, true, broker...)
	}
	check = twin(options)
	options.tracer = nil
	call = twin(options)
	return check, call
}

type capabilityWire struct {
	mu       sync.Mutex
	database *store.Store
	sent     *storetest.SentStatements
}

var capabilityWires sync.Map

func newCapabilityServingRig(t *testing.T, options testServerOptions, cookie bool, broker ...func(*ciphertoken.Options)) *brokerTokenRig {
	t.Helper()
	var wire *capabilityWire
	if options.tracer != nil {
		wire = &capabilityWire{database: options.store, sent: &storetest.SentStatements{}}
		options.store = storetest.SentStore(t, options.store, wire.sent, func(config *pgxpool.Config) {
			config.MinConns, config.MinIdleConns = 0, 0
		})
	}
	if cookie {
		pool := options.store.Pool
		if options.tracer != nil {
			pool = storetest.Traced(t, pool, options.tracer, nil)
		}
		options.identity = identity.CookieIdentity{SigningKey: testSigningKey, Sessions: peoplestore.NewPgSessionStore(pool)}
	}
	rig := newBrokerTokenRigOn(t, options, broker...)
	if wire != nil {
		capabilityWires.Store(rig, wire)
		t.Cleanup(func() { capabilityWires.Delete(rig) })
	}
	return rig
}

type credentialClass struct {
	name    string
	session string
	acting  bool
	request func(t *testing.T, method, path string, body any) *http.Request
}

func (class credentialClass) actor() any {
	if !class.acting {
		return nil
	}
	return map[string]any{"kind": "session", "id": capabilityActingSession}
}

func fixedPersonalToken(name string) string {
	random := sha256.Sum256([]byte("capability credential class " + name))
	return PersonalAgentTokenPrefix + base64.RawURLEncoding.EncodeToString(random[:])
}

var (
	readOnlyPersonalToken = fixedPersonalToken("read-only-personal")
	writingPersonalToken  = fixedPersonalToken("writing-personal")
)

func writeCredentialClassRows(ctx context.Context, database *store.Store) error {
	if _, err := peoplestore.NewPgSessionStore(database.Pool).EnsureSession(ctx, brokerTestPerson); err != nil {
		return err
	}
	for _, token := range []struct {
		table, plaintext string
		scopes           []string
	}{{"agent_read_tokens", readOnlyPersonalToken, []string{model.ScopeRead}}, {"agent_tokens", writingPersonalToken, []string{model.ScopePerson}}} {
		hash := sha256.Sum256([]byte(token.plaintext))
		if _, err := database.Pool.Exec(ctx, `insert into `+token.table+` (owner, name, token_hash, prefix, scopes) values ($1, $2, $3, $4, $5)`,
			brokerTestPerson, "credential class", hash[:], token.plaintext[len(PersonalAgentTokenPrefix):len(PersonalAgentTokenPrefix)+agentTokenPrefixLength], token.scopes); err != nil {
			return fmt.Errorf("write a personal token: %w", err)
		}
	}
	return nil
}

func credentialClasses(t *testing.T, issuer *serviceTokenIssuer, cut asof.Cut, rigs ...*brokerTokenRig) []credentialClass {
	t.Helper()
	generation, err := peoplestore.NewPgSessionStore(rigs[0].database.Pool).EnsureSession(t.Context(), brokerTestPerson)
	if err != nil {
		t.Fatalf("read the browser session: %v", err)
	}
	cookie, err := http.ParseSetCookie(auth.IssueSessionCookie(brokerTestPerson, generation, testSigningKey, true))
	if err != nil {
		t.Fatalf("parse the browser session cookie: %v", err)
	}
	caller := newBrokerCaller(t)
	broker := func(name, token string, answer ciphertoken.Introspection) credentialClass {
		for _, rig := range rigs {
			rig.broker.Says(token, answer)
		}
		return credentialClass{name: name, session: answer.Session, request: func(t *testing.T, method, path string, body any) *http.Request {
			return caller.presenting(t, method, path, token, body)
		}}
	}
	bearer := func(token string) func(*testing.T, string, string, any) *http.Request {
		return func(t *testing.T, method, path string, body any) *http.Request {
			return brokerRequest(t, method, path, body, "Bearer "+token, "")
		}
	}
	browser := func(t *testing.T, method, path string, body any) *http.Request {
		request := brokerRequest(t, method, path, body, "", "")
		request.AddCookie(cookie)
		if method != http.MethodGet {
			request.Header.Set("Origin", testServerURL)
		}
		return request
	}
	serviceToken := issuer.mint(t, serviceTokenAudience)
	pod := personScopedTokenAnswer(caller.jkt)
	pod.PersonPod = true
	delegated := personScopedTokenAnswer(caller.jkt)
	delegated.Subject, delegated.Scope = brokerTestSession, ""
	delegated.ProjectScope, delegated.Projects = ciphertoken.ProjectScopeDelegated, []string{brokerTestProject}
	delegated.Act = &oauthwire.Actor{Subject: ciphertoken.LegionDaemonSessionPrefix + brokerTestProject}
	return []credentialClass{
		{name: "browser", request: browser},
		broker("person-broker", "person", personScopedTokenAnswer(caller.jkt)),
		broker("person-pod", "pod", pod),
		broker("project-scoped", "project", liveNamedToken(caller.jkt)),
		broker("service-broker", "service", serviceOnlyToken(caller.jkt)),
		broker("box-sign-in", "box", signInApproveAnswer(caller.jkt)),
		broker("results-only", "results", resultsOnlyToken(caller.jkt, resultsTokenProject)),
		broker("approve-only", "approve", approveOnlyAnswer(caller.jkt)),
		broker("delegated", "delegated", delegated),
		broker("read-only-broker", "reader", readOnlyToken(caller.jkt)),
		broker("cut", "cut", cutTokenAnswer(t, caller.jkt, cut)),
		{name: "read-only-personal", acting: true, request: bearer(readOnlyPersonalToken)},
		{name: "writing-personal", acting: true, request: bearer(writingPersonalToken)},
		{name: "shared-agent", acting: true, request: bearer("agent-token")},
		{name: "service-token", acting: true, request: bearer(serviceToken)},
	}
}

func credentialClassNamed(t *testing.T, classes []credentialClass, name string) credentialClass {
	t.Helper()
	for _, class := range classes {
		if class.name == name {
			return class
		}
	}
	t.Fatalf("no credential class %s", name)
	return credentialClass{}
}

type capabilityRig struct {
	check, call *brokerTokenRig
	classes     []credentialClass
}

func (rig capabilityRig) rowID(t *testing.T, statement string) string {
	t.Helper()
	var id string
	if err := rig.check.database.Pool.QueryRow(t.Context(), statement).Scan(&id); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return id
}

const absentRowsStatement = `select coalesce(array_agg(named.id), '{}') from unnest($1::text[]) as named (id)
	where not exists (select from issues where key = named.id)
		and not exists (select from projects where key = named.id)
		and not exists (select from artifacts where id::text = named.id)
		and not exists (select from asks where id::text = named.id)
		and not exists (select from comments where id::text = named.id)
		and not exists (select from messages where id::text = named.id)
		and not exists (select from check_results where id::text = named.id)
		and not exists (select from graph_nodes where id = named.id)`

// requireRowsHeld fails a test of a row that its caller may not read where no such row is stored:
// that row and a missing one get one answer, so the test would pass and compare nothing.
func (rig capabilityRig) requireRowsHeld(t *testing.T, what string, ids ...string) {
	t.Helper()
	for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
		var absent []string
		if err := twin.database.Pool.QueryRow(t.Context(), absentRowsStatement, ids).Scan(&absent); err != nil {
			t.Fatalf("%s: read whether its rows are stored: %v", what, err)
		}
		if len(absent) != 0 {
			t.Fatalf("%s: no row holds %v, so the case is of no stored row", what, absent)
		}
	}
}

func checkCaller(served *server, request *http.Request) (ruleCaller, error) {
	actor, human, err := served.optionalActor(request)
	if err != nil {
		return ruleCaller{}, err
	}
	return served.callerOf(admitCaller(request, resolvedCaller{actor: actor, human: human}))
}

func newCapabilityRig(t *testing.T, options testServerOptions, broker ...func(*ciphertoken.Options)) capabilityRig {
	t.Helper()
	issuer := newServiceTokenIssuer(t)
	options.oidc = issuer.verifier(t)
	check, call := capabilityTwins(t, capabilityFixture(t), options, broker...)
	cut := asof.CutAt(databaseClock(t, check.database).Add(-time.Hour))
	return capabilityRig{check: check, call: call, classes: credentialClasses(t, issuer, cut, check, call)}
}

func (rig capabilityRig) class(t *testing.T, name string) credentialClass {
	t.Helper()
	return credentialClassNamed(t, rig.classes, name)
}

type capabilityAnswerForTest struct {
	Command  string                  `json:"command"`
	Decision string                  `json:"decision"`
	Steps    []capabilityStepForTest `json:"steps"`
	Gaps     []capabilityGapForTest  `json:"gaps"`
}

type capabilityStepForTest struct {
	Method  string `json:"method"`
	Route   string `json:"route"`
	Path    string `json:"path"`
	Verdict string `json:"verdict"`
	Code    string `json:"code"`
	Reason  string `json:"reason"`
	Input   string `json:"input"`
	Message string `json:"message"`
}

type capabilityGapForTest struct {
	Reason  string `json:"reason"`
	Input   string `json:"input"`
	Message string `json:"message"`
}

type checked struct {
	response *httptest.ResponseRecorder
	answer   capabilityAnswerForTest
}

func (rig capabilityRig) ask(t *testing.T, class credentialClass, command string, targets map[string]string, policy map[string]any) checked {
	t.Helper()
	answered := rig.send(t, class, capabilityRequest(class, command, targets, policy), nil)
	if answered.response.Code != http.StatusOK {
		t.Fatalf("%s's check of %s answered %d %s, want 200", class.name, command, answered.response.Code, answered.response.Body)
	}
	requireNoStandIn(t, answered.response)
	return answered
}

func (rig capabilityRig) tracedAsk(t *testing.T, class credentialClass, command string, targets map[string]string, policy map[string]any) capabilityAnswerForTest {
	t.Helper()
	response, _ := rig.tracedSend(t, class, capabilityRequest(class, command, targets, policy))
	return decodeBody[capabilityAnswerForTest](t, response)
}

func (rig capabilityRig) tracedSend(t *testing.T, class credentialClass, body map[string]any) (*httptest.ResponseRecorder, []capabilityStatement) {
	t.Helper()
	recorded, ok := capabilityWires.Load(rig.check)
	if !ok {
		t.Fatal("the capability request has no wire recorder on its server and identity pools")
	}
	wire := recorded.(*capabilityWire)
	wire.mu.Lock()
	defer wire.mu.Unlock()
	request := class.request(t, http.MethodPost, capabilityChecksPath, body)
	caller := capabilityRequestCaller(t, rig.check, wire.database, request)
	awaitQuietDatabase(t, wire.database, false)
	firstTrip, firstStatement := wire.sent.RoundTripCount(), len(wire.sent.Statements())
	trace := &capabilityTrace{}
	response := rig.check.serve(request.WithContext(context.WithValue(request.Context(), capabilityTraceKey{}, trace)))
	awaitQuietDatabase(t, wire.database, false)
	if blind := wire.sent.Blind(); len(blind) != 0 {
		t.Fatalf("the capability recorder could not read the complete wire: %v", blind)
	}
	status := trace.read()
	var statements []capabilityStatement
	completed, matched := 0, 0
	connections := map[int]*pgx.Conn{}
	statusConnections := map[*pgx.Conn]int{}
	for _, trip := range wire.sent.RoundTripsSince(firstTrip) {
		if len(trip.Refused) != 0 {
			t.Errorf("the check's wire exchange on connection %d was refused before execution: %+v", trip.Connection, trip.Refused)
		}
		for _, sent := range trip.Statements {
			completed++
			if sent.SQL == storetest.PoolPing || sent.ConnectionFirst && sent.SQL == store.RecordDefaultStatementTimeoutQuery {
				continue
			}
			statement := capabilityStatement{sql: sent.SQL, connection: trip.Connection, failed: sent.Failed, code: sent.Code}
			if matched < len(status) && normalizedStatement(status[matched].sql) == normalizedStatement(sent.SQL) {
				observed := status[matched]
				statement.before, statement.after = observed.before, observed.after
				if previous := connections[trip.Connection]; previous != nil && previous != observed.conn {
					t.Errorf("wire connection %d has status observations from two pgx connections", trip.Connection)
				}
				if previous := statusConnections[observed.conn]; previous != 0 && previous != trip.Connection {
					t.Errorf("one pgx connection has wire observations from connections %d and %d", previous, trip.Connection)
				}
				statusConnections[observed.conn] = trip.Connection
				connections[trip.Connection] = observed.conn
				statement.traced = true
				matched++
			}
			statement.callerResolution = caller.permits(sent)
			statements = append(statements, statement)
		}
	}
	if executed := len(wire.sent.Statements()) - firstStatement; completed != executed {
		t.Errorf("the check completed %d wire statements but only %d belong to completed exchanges", executed, completed)
	}
	if matched != len(status) {
		t.Errorf("the check's wire stream accounts for %d of %d status observations: %+v", matched, len(status), status)
	}
	requireCapabilityReadOnlyTransaction(t, statements)
	if caller.cookie && !slices.ContainsFunc(statements[:checkBegins(statements)], func(statement capabilityStatement) bool {
		return normalizedStatement(statement.sql) == callerSessionStatement && statement.callerResolution
	}) {
		t.Errorf("the browser's check recorded no caller session-generation lookup before its transaction: %+v", statements)
	}
	if response.Code != http.StatusOK {
		t.Fatalf("%s's check answered %d %s, want 200", class.name, response.Code, response.Body)
	}
	return response, statements
}

func capabilityRequest(class credentialClass, command string, targets map[string]string, policy map[string]any) map[string]any {
	named := map[string]any{}
	for name, value := range policy {
		named[name] = value
	}
	if _, chosen := named["actor"]; !chosen {
		if actor := class.actor(); actor != nil {
			named["actor"] = actor
		}
	}
	return map[string]any{"command": command, "targets": targets, "policy": named}
}

func (rig capabilityRig) send(t *testing.T, class credentialClass, body map[string]any, headers http.Header) checked {
	t.Helper()
	request := class.request(t, http.MethodPost, capabilityChecksPath, body)
	for name, values := range headers {
		request.Header[name] = values
	}
	response := rig.check.serve(request)
	answered := checked{response: response}
	if response.Code == http.StatusOK {
		answered.answer = decodeBody[capabilityAnswerForTest](t, response)
	}
	return answered
}

type capabilityCallDoer struct {
	t            *testing.T
	twin         *brokerTokenRig
	class        credentialClass
	added        map[string]any
	method, path string
}

func (doer *capabilityCallDoer) Do(request *http.Request) (*http.Response, error) {
	body := map[string]any{}
	if request.Body != nil {
		read, err := io.ReadAll(request.Body)
		if err != nil {
			return nil, err
		}
		if len(read) > 0 {
			if err := json.Unmarshal(read, &body); err != nil {
				return nil, err
			}
		}
	}
	if actor := doer.class.actor(); actor != nil {
		body["actor"] = actor
	}
	for name, value := range doer.added {
		body[name] = value
	}
	outgoing := doer.class.request(doer.t, request.Method, request.URL.EscapedPath(), body)
	doer.method, doer.path = outgoing.Method, outgoing.URL.EscapedPath()
	return doer.twin.serve(outgoing).Result(), nil
}

type callResult struct {
	status       int
	code         string
	body         string
	method, path string
}

func (rig capabilityRig) makeCall(t *testing.T, class credentialClass, command string, arguments, added map[string]any) callResult {
	t.Helper()
	doer := &capabilityCallDoer{t: t, twin: rig.call, class: class, added: added}
	caller := GoingCaller{
		Catalogue: rig.call.served.goingV2, BaseURL: testServerURL, Session: class.session,
		Doer: doer,
	}
	response, err := caller.Do(t.Context(), command, arguments)
	if err != nil {
		t.Fatalf("%s's call of %s: %v", class.name, command, err)
	}
	defer func() { _ = response.Body.Close() }()
	read, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatalf("read %s's call of %s: %v", class.name, command, err)
	}
	result := callResult{status: response.StatusCode, body: string(read), method: doer.method, path: doer.path}
	if response.StatusCode >= http.StatusBadRequest {
		var refusal refusalAnswer
		_ = json.Unmarshal(read, &refusal)
		result.code = refusal.Code
	}
	return result
}

func requirePairedWithCall(t *testing.T, what string, step capabilityStepForTest, call callResult) {
	t.Helper()
	switch step.Verdict {
	case "allowed":
		if call.status < http.StatusOK || call.status >= http.StatusMultipleChoices {
			t.Errorf("%s: the step is allowed, and its call answered %d %s", what, call.status, call.body)
		}
	case "denied":
		if call.status < http.StatusBadRequest || call.status >= http.StatusInternalServerError || call.code != step.Code {
			t.Errorf("%s: the step is denied %s, and its call answered %d %s", what, step.Code, call.status, call.body)
		}
	default:
		t.Errorf("%s: the step is %s (%s %s), want a verdict its call decides: %+v", what, step.Verdict, step.Reason, step.Code, step)
	}
}

func oneStep(t *testing.T, what string, answer capabilityAnswerForTest) capabilityStepForTest {
	t.Helper()
	if len(answer.Steps) != 1 {
		t.Fatalf("%s: %d steps, want one: %+v", what, len(answer.Steps), answer)
	}
	return answer.Steps[0]
}

func titleUpdate(issue, title string) (map[string]string, map[string]any) {
	return map[string]string{"issue": issue}, map[string]any{"title": title}
}

func callArguments(targets map[string]string, policy map[string]any) map[string]any {
	arguments := map[string]any{}
	for name, value := range targets {
		arguments[name] = value
	}
	for name, value := range policy {
		arguments[name] = value
	}
	return arguments
}

func prepareCapabilityCloseTrace(t *testing.T, rig capabilityMatrixRig, row unsettledCloseRow) {
	t.Helper()
	var sequences []int
	for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
		read := twin.serve(rig.class.request(t, http.MethodGet, "/api/v1/issues/"+row.issue, nil))
		requireTaken(t, "read the close trace's issue", read, http.StatusOK)
		issue := decodeBody[model.Issue](t, read)
		if issue.ClosedAt != nil || issue.Status == "done" {
			t.Fatalf("%s: %s is already closed", row.name, row.issue)
		}
		if asks := countRows(t, twin.database, `select count(*) from asks where issue_key = $1`, row.issue); asks != 0 {
			t.Fatalf("%s: %s already holds %d asks, want none before settlement", row.name, row.issue, asks)
		}
		if parent, named := row.body["parent"].(string); named {
			response := twin.serve(rig.class.request(t, http.MethodGet, "/api/v1/issues/"+parent, nil))
			requireTaken(t, "read the close trace's proposed parent", response, http.StatusOK)
			proposed := decodeBody[model.Issue](t, response)
			switch row.refusal {
			case "PARENT_TOO_DEEP":
				var depth int
				if err := twin.database.Pool.QueryRow(t.Context(), `
					with recursive above as (
						select key, parent_key, 0 as depth from issues where key = $1
						union all
						select i.key, i.parent_key, a.depth + 1 from issues i join above a on i.key = a.parent_key
					)
					select max(depth) from above
				`, parent).Scan(&depth); err != nil || depth != parentDepthCap {
					t.Fatalf("%s: the proposed parent is at depth %d (%v), want %d", row.name, depth, err, parentDepthCap)
				}
			case "ISSUE_CYCLE":
				if proposed.Parent == nil || *proposed.Parent != row.issue {
					t.Fatalf("%s: %s is not a child of %s", row.name, parent, row.issue)
				}
			}
		}
		if row.edit != "" {
			writeBrowserDocument(t, twin.deps.Docs.(*docs.Service), issue.PrimaryArtifactID, row.edit)
			testwait.Until(t, "the close trace's pending settlement", func() (bool, bool) {
				var pending bool
				if err := twin.database.Pool.QueryRow(t.Context(), `
					select exists (select from doc_settlements_pending p join artifacts a on a.id = p.artifact_id where a.issue_key = $1)
				`, row.issue).Scan(&pending); err != nil {
					t.Fatalf("%s: read the pending settlement: %v", row.name, err)
				}
				return pending, pending
			})
		}
		owed, err := docs.IssueOwesSettlement(t.Context(), twin.database.Pool, row.issue)
		if err != nil || owed != (row.edit != "") {
			t.Fatalf("%s: %s owes settlement %t (%v), want %t", row.name, row.issue, owed, err, row.edit != "")
		}
		read = twin.serve(rig.class.request(t, http.MethodGet, "/api/v1/issues/"+row.issue, nil))
		requireTaken(t, "read the close trace's sequence", read, http.StatusOK)
		sequences = append(sequences, decodeBody[model.Issue](t, read).LastSeq)
	}
	if sequences[0] != sequences[1] {
		t.Fatalf("%s: the check's issue is at sequence %d and the call's at %d, want one", row.name, sequences[0], sequences[1])
	}
	if row.ahead != nil {
		row.body["expected_sequence"] = sequences[0] + *row.ahead
	}
}

func requireCapabilityReadOnlyTransaction(t *testing.T, statements []capabilityStatement) {
	t.Helper()
	begun := checkBegins(statements)
	if begun < 0 {
		t.Fatalf("the check began no transaction: %+v", statements)
	}
	begin := statements[begun]
	if normalizedStatement(begin.sql) != "begin isolation level repeatable read read only" || begin.before != 'I' || begin.after != 'T' {
		t.Errorf("the check began %q (transaction status %c -> %c), want an idle connection opening a healthy repeatable read, read only transaction", begin.sql, begin.before, begin.after)
	}
	for _, statement := range statements {
		if !statement.traced {
			t.Errorf("the check's wire executed SQL with no attributable status observation on connection %d: %q", statement.connection, statement.sql)
		}
		if statement.failed {
			t.Errorf("the check's wire statement failed with SQLSTATE %s: %q", statement.code, statement.sql)
		}
		escaped, err := capabilitySQLHasUnicodeIdentifier(statement.sql)
		if err != nil {
			t.Errorf("the check's wire SQL could not be scanned (transaction status %c -> %c): %q: %v", statement.before, statement.after, statement.sql, err)
		} else if escaped {
			t.Errorf("the check's wire SQL uses an undecoded Unicode-escaped identifier (transaction status %c -> %c): %q", statement.before, statement.after, statement.sql)
		}
	}
	for _, statement := range statements[:begun] {
		if statement.before != 'I' || statement.after != 'I' || !statement.callerResolution {
			t.Errorf("before its transaction the check ran %q (connection %d, transaction status %c -> %c), which is no idle statement bound to the actual caller's credential rows",
				statement.sql, statement.connection, statement.before, statement.after)
		}
	}
	ended, visible := false, false
	for _, statement := range statements[begun+1:] {
		lower := normalizedStatement(pgmigrate.WithoutComments(statement.sql))
		if statement.connection != begin.connection {
			t.Errorf("the check ran %q on connection %d, outside its transaction on connection %d", statement.sql, statement.connection, begin.connection)
		}
		if normalizedStatement(statement.sql) == normalizedStatement(access.VisibleProjectsSQL) && !ended &&
			statement.connection == begin.connection && statement.before == 'T' && statement.after == 'T' && statement.traced && !statement.failed {
			visible = true
		}
		switch {
		case ended:
			t.Errorf("after its transaction the check ran %q (transaction status %c -> %c)", statement.sql, statement.before, statement.after)
		case lower == "rollback" || lower == "commit":
			if statement.before != 'T' || statement.after != 'I' {
				t.Errorf("the check ended its transaction with %q (transaction status %c -> %c), want a healthy transaction becoming idle", statement.sql, statement.before, statement.after)
			}
			ended = true
		case capabilityTransactionStatement.MatchString(lower):
			t.Errorf("the check changed its transaction: %q", statement.sql)
		case capabilityLockStatement.MatchString(lower):
			t.Errorf("the check took a lock: %q", statement.sql)
		case !capabilityStatementHasNoWrites(statement.sql) || writeStatement.MatchString(lower):
			t.Errorf("the check wrote: %q", statement.sql)
		case !capabilityReadStatement.MatchString(lower) || capabilityEffectStatement.MatchString(lower) || len(pgmigrate.Statements(statement.sql)) != 1:
			t.Errorf("the check ran SQL that is not one side-effect-free read: %q", statement.sql)
		}
		if lower != "rollback" && lower != "commit" && (statement.before != 'T' || statement.after != 'T') {
			t.Errorf("the check ran %q outside a healthy transaction (transaction status %c -> %c)", statement.sql, statement.before, statement.after)
		}
	}
	if !visible {
		t.Errorf("the check recorded no healthy caller visibility read inside its transaction: %+v", statements)
	}
	if !ended {
		t.Errorf("the check ended no transaction: %+v", statements)
	}
}

type capabilityTraceKey struct{}

type capabilityStatementKey struct{}

type capabilityStatement struct {
	sql              string
	before, after    byte
	conn             *pgx.Conn
	connection       int
	failed           bool
	code             string
	traced           bool
	callerResolution bool
}

type capabilityTrace struct {
	mu         sync.Mutex
	statements []capabilityStatement
	prepared   map[capabilityPrepared]string
}

type capabilityPrepared struct {
	conn *pgx.Conn
	name string
}

type capabilityPrepareKey struct{}

func (capabilityTracer) TracePrepareStart(ctx context.Context, _ *pgx.Conn, data pgx.TracePrepareStartData) context.Context {
	return context.WithValue(ctx, capabilityPrepareKey{}, data)
}

func (capabilityTracer) TracePrepareEnd(ctx context.Context, conn *pgx.Conn, data pgx.TracePrepareEndData) {
	trace, traced := ctx.Value(capabilityTraceKey{}).(*capabilityTrace)
	if !traced || data.Err != nil {
		return
	}
	prepared := ctx.Value(capabilityPrepareKey{}).(pgx.TracePrepareStartData)
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if trace.prepared == nil {
		trace.prepared = map[capabilityPrepared]string{}
	}
	trace.prepared[capabilityPrepared{conn: conn, name: prepared.Name}] = prepared.SQL
}

func (trace *capabilityTrace) read() []capabilityStatement {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return slices.Clone(trace.statements)
}

type capabilityTracer struct{}

func (capabilityTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if _, traced := ctx.Value(capabilityTraceKey{}).(*capabilityTrace); !traced {
		return ctx
	}
	return context.WithValue(ctx, capabilityStatementKey{}, capabilityStatement{sql: data.SQL, before: conn.PgConn().TxStatus()})
}

func (capabilityTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	statement, _ := ctx.Value(capabilityStatementKey{}).(capabilityStatement)
	recordCapabilityStatement(ctx, conn, statement)
}

type capabilityBatchKey struct{}

type capabilityBatch struct {
	before byte
	last   int
}

func (capabilityTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	if _, traced := ctx.Value(capabilityTraceKey{}).(*capabilityTrace); !traced {
		return ctx
	}
	return context.WithValue(ctx, capabilityBatchKey{}, &capabilityBatch{before: conn.PgConn().TxStatus(), last: -1})
}

func (capabilityTracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	batch, traced := ctx.Value(capabilityBatchKey{}).(*capabilityBatch)
	if !traced {
		return
	}
	batch.last = recordCapabilityStatement(ctx, conn, capabilityStatement{sql: data.SQL, before: batch.before})
	batch.before = conn.PgConn().TxStatus()
}

func (capabilityTracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	trace, traced := ctx.Value(capabilityTraceKey{}).(*capabilityTrace)
	if !traced {
		return
	}
	batch := ctx.Value(capabilityBatchKey{}).(*capabilityBatch)
	// pgx receives ReadyForQuery after the last batch query callback.
	if batch.last >= 0 {
		trace.mu.Lock()
		defer trace.mu.Unlock()
		trace.statements[batch.last].after = conn.PgConn().TxStatus()
	}
}

func (capabilityTracer) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	if _, traced := ctx.Value(capabilityTraceKey{}).(*capabilityTrace); !traced {
		return ctx
	}
	statement := capabilityStatement{sql: "insert into " + data.TableName.Sanitize() + " (copy from)", before: conn.PgConn().TxStatus()}
	return context.WithValue(ctx, capabilityStatementKey{}, statement)
}

func (capabilityTracer) TraceCopyFromEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	statement, _ := ctx.Value(capabilityStatementKey{}).(capabilityStatement)
	recordCapabilityStatement(ctx, conn, statement)
}

func recordCapabilityStatement(ctx context.Context, conn *pgx.Conn, statement capabilityStatement) int {
	trace, traced := ctx.Value(capabilityTraceKey{}).(*capabilityTrace)
	if !traced {
		return -1
	}
	statement.after = conn.PgConn().TxStatus()
	statement.conn = conn
	trace.mu.Lock()
	defer trace.mu.Unlock()
	if sql, prepared := trace.prepared[capabilityPrepared{conn: conn, name: statement.sql}]; prepared {
		statement.sql = sql
	}
	trace.statements = append(trace.statements, statement)
	return len(trace.statements) - 1
}
