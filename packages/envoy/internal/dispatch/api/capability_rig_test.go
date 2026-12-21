package api

// capability_rig_test.go is the rig the capability route's tests and the verdict matrix share: the
// fixture both twins clone, the credential classes, the route's answer as a test reads it, the
// going call a step is paired with, and the tracer of the statements a request runs.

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

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	capabilityChecksPath = "/api/v2/me/capability-checks"
	// capabilityActingSession is the session a credential that proves none names in actor, as the
	// write body takes it, and so in its check's policy.
	capabilityActingSession = "ses_capability_actor"
	// capabilityControllerSession is the session project_controllers binds to brokerTestProject in
	// capabilityFixture.
	capabilityControllerSession = "ses_capability_controller"
	// The issues capabilityFixture files in brokerTestProject, in the order it files them, and the
	// one it files in privateTestProject.
	capabilityTitled        = brokerTestProject + "-1"
	capabilityOwnP0         = brokerTestProject + "-2"
	capabilityPriorityTwo   = brokerTestProject + "-3"
	capabilityControlled    = brokerTestProject + "-4"
	capabilityKeyedPriority = brokerTestProject + "-5"
	capabilityPrivateIssue  = privateTestProject + "-1"
	// capabilityCommentPrefix is the prefix two comments of capabilityTitled share.
	capabilityCommentPrefix = "cafe0001"
	// capabilityPrivateComment is a comment of capabilityPrivateIssue, by its whole id.
	capabilityPrivateComment = "c0ffee00-0000-4000-8000-000000000001"
	// capabilityMissingID is a whole id no row holds.
	capabilityMissingID = "c0ffee00-0000-4000-8000-0000000000ff"
)

// capabilityFixture is the filled fixture each capability test's twins clone: the projects
// brokerTestProject and privateTestProject (private, owned by brokerTestPerson), the issues the
// capability constants name, the controller binding of brokerTestProject, two comments of
// capabilityTitled whose ids share capabilityCommentPrefix, a comment and an ask of the private
// issue, and the rows the credential classes need (writeCredentialClassRows).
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

// capabilityTwins is two servers on two clones of fill's template, each built with options and
// newBrokerTokenRigOn, whose verifier serves the delegated token, as Dispatch's does
// (cmd/dispatch's brokerTokenVerifier, serveDelegationForTest), and takes broker, so a test can set
// its clock: check answers the capability route and call makes the call it judges, so the call
// changes nothing the check reads.
// Each server's browser sign-in reads the sessions of its own clone (identity.CookieIdentity). The
// call server carries no tracer: a write takes locks and writes rows that a check must not. Each
// rig has its own broker stub; credentialClasses says each class's answer to both.
func capabilityTwins(t *testing.T, fill storetest.Filled, options testServerOptions, broker ...func(*ciphertoken.Options)) (check, call *brokerTokenRig) {
	t.Helper()
	broker = append([]func(*ciphertoken.Options){serveDelegationForTest}, broker...)
	twin := func(options testServerOptions) *brokerTokenRig {
		options.store = storetest.OpenFilled(t, fill)
		options.identity = identity.CookieIdentity{SigningKey: testSigningKey, Sessions: peoplestore.NewPgSessionStore(options.store.Pool)}
		return newBrokerTokenRigOn(t, options, broker...)
	}
	check = twin(options)
	options.tracer = nil
	call = twin(options)
	return check, call
}

// credentialClass is one credential class a caller-introspection route answers: a browser
// sign-in, each broker-issued token, a personal token, the shared agent token and a service
// token. session is the session the credential proves, "" for none, and acting says a write it
// makes names the session it acts as in actor, since it proves none (bodyNamesWriter).
type credentialClass struct {
	name    string
	session string
	acting  bool
	// request is a request of method to path carrying body as JSON, presenting the credential, to
	// a server whose database holds writeCredentialClassRows's rows.
	request func(t *testing.T, method, path string, body any) *http.Request
}

// actor is the actor a write by class names in its body, nil where its credential proves the
// session it writes as.
func (class credentialClass) actor() any {
	if !class.acting {
		return nil
	}
	return map[string]any{"kind": "session", "id": capabilityActingSession}
}

// fixedPersonalToken is a personal token whose plaintext name alone decides, so a template
// filled once serves every test that clones it.
func fixedPersonalToken(name string) string {
	random := sha256.Sum256([]byte("capability credential class " + name))
	return PersonalAgentTokenPrefix + base64.RawURLEncoding.EncodeToString(random[:])
}

// The two personal tokens writeCredentialClassRows writes, each owned by brokerTestPerson.
var (
	readOnlyPersonalToken = fixedPersonalToken("read-only-personal")
	writingPersonalToken  = fixedPersonalToken("writing-personal")
)

// writeCredentialClassRows writes the rows the credential classes need: the browser sign-in's
// session of brokerTestPerson, and the read-only and the writing personal tokens.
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

// credentialClasses are the credential classes on rigs, whose databases each hold
// writeCredentialClassRows's rows: each broker-issued token's answer is said to every rig's broker,
// issuer mints the service token, and the read-only token's cut is cut. The browser sign-in's
// cookie is of the session rigs[0]'s database holds, which every rig's clone holds too.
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
	broker := func(name string, answer ciphertoken.Introspection) func(*testing.T, string, string, any) *http.Request {
		for _, rig := range rigs {
			rig.broker.Says(name, answer)
		}
		return func(t *testing.T, method, path string, body any) *http.Request {
			return caller.presenting(t, method, path, name, body)
		}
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
	// A token the broker minted for a person's pod: the person's broker token, which acts for its
	// person but is refused that person's own decisions (personPodDecisionRefusal).
	pod := personScopedTokenAnswer(caller.jkt)
	pod.PersonPod = true
	// The broker's registered-session delegation: its subject is the session it proves, and its
	// act is the Legion daemon of the one project it names. It reads as that session and writes
	// only text answers in that project (delegationAdmits, delegatedTargetRefusal).
	delegated := personScopedTokenAnswer(caller.jkt)
	delegated.Subject, delegated.Scope = brokerTestSession, ""
	delegated.ProjectScope, delegated.Projects = ciphertoken.ProjectScopeDelegated, []string{brokerTestProject}
	delegated.Act = &oauthwire.Actor{Subject: ciphertoken.LegionDaemonSessionPrefix + brokerTestProject}
	return []credentialClass{
		{name: "browser", request: browser},
		{name: "person-broker", session: brokerTestSession, request: broker("person", personScopedTokenAnswer(caller.jkt))},
		{name: "person-pod", session: brokerTestSession, request: broker("pod", pod)},
		{name: "project-scoped", session: brokerTestSession, request: broker("project", liveNamedToken(caller.jkt))},
		{name: "service-broker", session: brokerTestSession, request: broker("service", serviceOnlyToken(caller.jkt))},
		{name: "box-sign-in", session: brokerTestSession, request: broker("box", signInApproveAnswer(caller.jkt))},
		{name: "results-only", session: brokerTestSession, request: broker("results", resultsOnlyToken(caller.jkt, resultsTokenProject))},
		{name: "approve-only", session: brokerTestSession, request: broker("approve", approveOnlyAnswer(caller.jkt))},
		{name: "delegated", session: brokerTestSession, request: broker("delegated", delegated)},
		{name: "read-only-broker", session: brokerTestSession, request: broker("reader", readOnlyToken(caller.jkt))},
		{name: "cut", session: brokerTestSession, request: broker("cut", cutTokenAnswer(t, caller.jkt, cut))},
		{name: "read-only-personal", acting: true, request: bearer(readOnlyPersonalToken)},
		{name: "writing-personal", acting: true, request: bearer(writingPersonalToken)},
		{name: "shared-agent", acting: true, request: bearer("agent-token")},
		{name: "service-token", acting: true, request: bearer(serviceToken)},
	}
}

// credentialClassNamed is the class of classes named name.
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

// capabilityRig is a test's twins and the credential classes on both.
type capabilityRig struct {
	check, call *brokerTokenRig
	classes     []credentialClass
}

// newCapabilityRig is the twins of capabilityFixture built with options, and the credential
// classes on both.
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

// capabilityAnswerForTest is a capability route's answer.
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

// checked is one answer of the capability route: the response, and its body as an answer where it
// is 200.
type checked struct {
	response *httptest.ResponseRecorder
	answer   capabilityAnswerForTest
}

// ask sends class's capability check of command, with targets and policy, to the check twin, with
// headers set on the request, and requires 200. An acting class names its session in policy.
func (rig capabilityRig) ask(t *testing.T, class credentialClass, command string, targets map[string]string, policy map[string]any) checked {
	t.Helper()
	answered := rig.send(t, class, capabilityRequest(class, command, targets, policy), nil)
	if answered.response.Code != http.StatusOK {
		t.Fatalf("%s's check of %s answered %d %s, want 200", class.name, command, answered.response.Code, answered.response.Body)
	}
	return answered
}

// capabilityRequest is the body of class's check of command. An acting class names its session in
// policy, where policy names no actor of its own.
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

// send sends body to the capability route as class, with headers set on the request.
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

// capabilityCallDoer is the going caller's client for class on the call twin: it sends each
// request the caller builds as class presents it, with actor in the body for a class that proves
// no session, and with added, the members a client leaves out of its check (prose, file bytes).
type capabilityCallDoer struct {
	t     *testing.T
	twin  *brokerTokenRig
	class credentialClass
	added map[string]any
}

func (doer capabilityCallDoer) Do(request *http.Request) (*http.Response, error) {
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
	return doer.twin.serve(doer.class.request(doer.t, request.Method, request.URL.EscapedPath(), body)).Result(), nil
}

// callResult is the call twin's answer to one call: its status and, for a refusal, its code.
type callResult struct {
	status int
	code   string
	body   string
}

// makeCall makes on the call twin the call the going caller sends for class of command with
// arguments, adding added to its body.
func (rig capabilityRig) makeCall(t *testing.T, class credentialClass, command string, arguments, added map[string]any) callResult {
	t.Helper()
	caller := GoingCaller{
		Catalogue: rig.call.served.goingV2, BaseURL: testServerURL, Session: class.session,
		Doer: capabilityCallDoer{t: t, twin: rig.call, class: class, added: added},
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
	result := callResult{status: response.StatusCode, body: string(read)}
	if response.StatusCode >= http.StatusBadRequest {
		var refusal refusalAnswer
		_ = json.Unmarshal(read, &refusal)
		result.code = refusal.Code
	}
	return result
}

// requirePairedWithCall holds step's verdict to the call's answer: allowed with a 2xx, denied
// with the call's status's refusal and its code.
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

// oneStep is the one step of answer, and fails t where it holds another count.
func oneStep(t *testing.T, what string, answer capabilityAnswerForTest) capabilityStepForTest {
	t.Helper()
	if len(answer.Steps) != 1 {
		t.Fatalf("%s: %d steps, want one: %+v", what, len(answer.Steps), answer)
	}
	return answer.Steps[0]
}

// titleUpdate is the arguments of one dispatch_issue_update that sets issue's title.
func titleUpdate(issue, title string) (map[string]string, map[string]any) {
	return map[string]string{"issue": issue}, map[string]any{"title": title}
}

// callArguments is targets and policy as the call's arguments.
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

// capabilityTraceKey is the request-context key of the statements a traced request runs.
type capabilityTraceKey struct{}

// capabilityStatementKey is the query-context key of the statement a traced query runs.
type capabilityStatementKey struct{}

// capabilityStatement is one statement a traced request ran, and whether its connection was in a
// transaction once it ended.
type capabilityStatement struct {
	sql  string
	inTx bool
}

type capabilityTrace struct {
	mu         sync.Mutex
	statements []capabilityStatement
}

func (trace *capabilityTrace) read() []capabilityStatement {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return slices.Clone(trace.statements)
}

// capabilityTracer records each statement a request carrying a *capabilityTrace runs; background
// work on the same pool carries none.
type capabilityTracer struct{}

func (capabilityTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return context.WithValue(ctx, capabilityStatementKey{}, data.SQL)
}

func (capabilityTracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	trace, traced := ctx.Value(capabilityTraceKey{}).(*capabilityTrace)
	if !traced {
		return
	}
	sql, _ := ctx.Value(capabilityStatementKey{}).(string)
	status := conn.PgConn().TxStatus()
	trace.mu.Lock()
	defer trace.mu.Unlock()
	trace.statements = append(trace.statements, capabilityStatement{sql: sql, inTx: status == 'T' || status == 'E'})
}
