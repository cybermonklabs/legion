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
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// writeStatement is SQL that writes a row: an insert, an update (not a FOR UPDATE lock), a delete,
// a merge or a truncate, anywhere in the statement, a CTE's included.
var writeStatement = regexp.MustCompile(
	`\b(?:insert into|delete from|merge into|truncate)\b|\bupdate [a-z_."]+(?: (?:as )?[a-z_]+)? set\b`)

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
	// A broker token naming each private project the capability tests seed, acting for a person
	// no project's access list names: it passes the project gate on a row of those projects
	// (access.CredentialCovers) and still reads none of them.
	unseen := liveNamedToken(caller.jkt)
	unseen.Person, unseen.Projects = unlistedPerson, []string{
		privateTestProject, matrixAsksPrivate, matrixDocumentsPrivate, matrixIssuesPrivate, matrixMessagesPrivate, matrixRecordsPrivate, matrixUploadsPrivate,
	}
	return []credentialClass{
		{name: "browser", request: browser},
		{name: "person-broker", session: brokerTestSession, request: broker("person", personScopedTokenAnswer(caller.jkt))},
		{name: "person-pod", session: brokerTestSession, request: broker("pod", pod)},
		{name: "project-scoped", session: brokerTestSession, request: broker("project", liveNamedToken(caller.jkt))},
		{name: "project-scoped-unseen", session: brokerTestSession, request: broker("unseen", unseen)},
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

func TestTheCapabilityRouteNamesNoDeclarationForAToolTheCatalogueLeavesOut(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	for _, command := range []string{"dispatch_review", "dispatch_finding", "dispatch_no_such_tool"} {
		t.Run(command, func(t *testing.T) {
			answer := rig.ask(t, writer, command, map[string]string{"issue": capabilityTitled}, nil).answer
			if answer.Command != command || answer.Decision != "at-call" || answer.Steps == nil || len(answer.Steps) != 0 ||
				len(answer.Gaps) != 1 || answer.Gaps[0].Reason != "NO_DECLARATION" || answer.Gaps[0].Input != command || answer.Gaps[0].Message == "" {
				t.Fatalf("%s answered %+v, want decision at-call, no step and one NO_DECLARATION gap naming the command", command, answer)
			}
		})
	}
}

func TestTheReasonOfAnIssueUpdateIsAnInputNoStepReads(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	targets, policy := titleUpdate(capabilityTitled, "Renamed with a reason")
	policy["reason"] = "the old title was wrong"
	answer := rig.ask(t, writer, "dispatch_issue_update", targets, policy).answer
	step := oneStep(t, "a title update with a reason", answer)
	if step.Method != http.MethodPatch || step.Route != "/api/v2/issues/{key}" || step.Path != "/api/v2/issues/"+capabilityTitled || step.Verdict != "allowed" {
		t.Errorf("the title update's step is %+v, want PATCH /api/v2/issues/{key} at its path, allowed", step)
	}
	if answer.Decision != "at-call" || len(answer.Gaps) != 1 || answer.Gaps[0].Reason != "INPUT_NOT_DECLARED" || answer.Gaps[0].Input != "reason" {
		t.Errorf("answer %+v, want decision at-call and one INPUT_NOT_DECLARED gap naming reason", answer)
	}
	requirePairedWithCall(t, "a title update with a reason", step, rig.makeCall(t, writer, "dispatch_issue_update", callArguments(targets, policy), nil))

	t.Run("an argument the tool does not declare", func(t *testing.T) {
		targets, policy := titleUpdate(capabilityTitled, "Renamed with a colour")
		policy["colour"] = "blue"
		answer := rig.ask(t, writer, "dispatch_issue_update", targets, policy).answer
		if answer.Decision != "at-call" || !slices.ContainsFunc(answer.Gaps, func(gap capabilityGapForTest) bool {
			return gap.Reason == "INPUT_NOT_DECLARED" && gap.Input == "colour"
		}) {
			t.Errorf("answer %+v, want decision at-call and an INPUT_NOT_DECLARED gap naming colour", answer)
		}
	})
}

func TestAReadOnlyTokenIsDeniedEachWriteStep(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	reader := rig.class(t, "read-only-broker")
	targets, policy := titleUpdate(capabilityTitled, "Renamed by a reader")
	answer := rig.ask(t, reader, "dispatch_issue_update", targets, policy).answer
	step := oneStep(t, "a reader's title update", answer)
	if step.Verdict != "denied" || step.Code != "READ_ONLY_TOKEN" || answer.Decision != "denied" {
		t.Errorf("a reader's title update answered %+v, want its step denied READ_ONLY_TOKEN", answer)
	}
	requirePairedWithCall(t, "a reader's title update", step, rig.makeCall(t, reader, "dispatch_issue_update", callArguments(targets, policy), nil))
}

func TestAClientsOwnStepListChangesNoVerdict(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	targets, policy := titleUpdate(capabilityPriorityTwo, "Renamed with a step list")
	policy["priority"] = 0
	plain := capabilityRequest(writer, "dispatch_issue_update", targets, policy)
	listed := capabilityRequest(writer, "dispatch_issue_update", targets, policy)
	listed["steps"] = []map[string]any{{"method": http.MethodPatch, "route": "/api/v2/issues/{key}", "verdict": "allowed"}}
	without, with := rig.send(t, writer, plain, nil).response, rig.send(t, writer, listed, nil).response
	if without.Code != http.StatusOK || with.Code != without.Code || with.Body.String() != without.Body.String() {
		t.Fatalf("with a step list %d %s, without one %d %s; want the same answer", with.Code, with.Body, without.Code, without.Body)
	}
}

func TestThePriorityZeroRuleReadsTheStoredPriority(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	controller := newBrokerCaller(t)
	controllerAnswer := liveNamedToken(controller.jkt)
	controllerAnswer.Session = capabilityControllerSession
	for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
		twin.broker.Says("controller", controllerAnswer)
	}
	controlling := credentialClass{name: "controller", session: capabilityControllerSession, request: func(t *testing.T, method, path string, body any) *http.Request {
		return controller.presenting(t, method, path, "controller", body)
	}}
	for _, row := range []struct {
		name    string
		class   credentialClass
		issue   string
		verdict string
		code    string
	}{
		{"own priority 0", writer, capabilityOwnP0, "allowed", ""},
		{"own priority 2", writer, capabilityPriorityTwo, "denied", "OAUTH_SCOPE_REQUIRED"},
		{"the project's controller", controlling, capabilityControlled, "allowed", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			targets, policy := map[string]string{"issue": row.issue}, map[string]any{"priority": 0}
			step := oneStep(t, row.name, rig.ask(t, row.class, "dispatch_issue_update", targets, policy).answer)
			if step.Method != http.MethodPatch || step.Route != "/api/v2/issues/{key}" || step.Verdict != row.verdict || step.Code != row.code {
				t.Errorf("priority 0 on %s from %s answered %+v, want PATCH /api/v2/issues/{key} %s %q", row.issue, row.class.name, step, row.verdict, row.code)
			}
			requirePairedWithCall(t, row.name, step, rig.makeCall(t, row.class, "dispatch_issue_update", callArguments(targets, policy), nil))
		})
	}
}

func TestAnUnreadableTargetIsAtCallAndToldNothingMore(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	unreadable := func(t *testing.T, command string, targets map[string]string, policy map[string]any) string {
		t.Helper()
		answered := rig.ask(t, writer, command, targets, policy)
		step := oneStep(t, command, answered.answer)
		if step.Verdict != "at-call" || step.Reason != "TARGET_NOT_READABLE" || step.Path != "" || step.Code != "" || step.Message != "" {
			t.Errorf("%s of %v answered %+v, want at-call TARGET_NOT_READABLE with no path, code or message", command, targets, step)
		}
		return answered.response.Body.String()
	}
	t.Run("an issue the writer may not read and a missing key", func(t *testing.T) {
		private := unreadable(t, "dispatch_issue_update", map[string]string{"issue": capabilityPrivateIssue}, map[string]any{"title": "Renamed unseen"})
		missing := unreadable(t, "dispatch_issue_update", map[string]string{"issue": missingIssue}, map[string]any{"title": "Renamed unseen"})
		if private != missing {
			t.Errorf("the private issue answered %s and the missing key %s, want the same bytes", private, missing)
		}
		for _, told := range []string{capabilityPrivateIssue, privateTestProject, "Private work"} {
			if strings.Contains(private, told) {
				t.Errorf("the answer about an unreadable issue tells %q: %s", told, private)
			}
		}
	})
	t.Run("an external reference no readable issue holds", func(t *testing.T) {
		unreadable(t, "dispatch_issue_update", map[string]string{"issue": "acme/widgets#7"}, map[string]any{"title": "Renamed by reference"})
	})
	t.Run("an ask and a comment of the private project", func(t *testing.T) {
		var ask string
		if err := rig.check.database.Pool.QueryRow(t.Context(), `select id::text from asks where issue_key = $1`, capabilityPrivateIssue).Scan(&ask); err != nil {
			t.Fatalf("read the private ask: %v", err)
		}
		for _, row := range []struct {
			command, target, held string
			policy                map[string]any
		}{
			{"dispatch_edit_ask", "ask", ask, map[string]any{"question": "Edited unseen"}},
			{"dispatch_delete_comment", "comment", capabilityPrivateComment, nil},
		} {
			held := rig.ask(t, writer, row.command, map[string]string{row.target: row.held}, row.policy)
			missing := rig.ask(t, writer, row.command, map[string]string{row.target: capabilityMissingID}, row.policy)
			if held.response.Body.String() != missing.response.Body.String() {
				t.Errorf("%s of the private %s answered %s and of an id no row holds %s, want the same bytes", row.command, row.target, held.response.Body, missing.response.Body)
			}
		}
	})
	t.Run("comment prefixes", func(t *testing.T) {
		ambiguous := oneStep(t, "an ambiguous comment prefix", rig.ask(t, writer, "dispatch_delete_comment", map[string]string{"comment": capabilityCommentPrefix}, nil).answer)
		if ambiguous.Verdict != "denied" || ambiguous.Code != "ID_AMBIGUOUS" {
			t.Errorf("a comment prefix two comments share answered %+v, want denied ID_AMBIGUOUS", ambiguous)
		}
		unreadable(t, "dispatch_delete_comment", map[string]string{"comment": "deadbeef"}, nil)
	})
}

func TestAPrivateIssueAndAMissingKeyAnswerAlike(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	for _, row := range []struct{ class, code string }{{"project-scoped", "PROJECT_SCOPE"}, {"results-only", "RESULTS_ONLY_TOKEN"}} {
		t.Run(row.class, func(t *testing.T) {
			class := rig.class(t, row.class)
			var steps []capabilityStepForTest
			for _, issue := range []string{capabilityPrivateIssue, missingIssue} {
				targets, policy := titleUpdate(issue, "Renamed out of scope")
				step := oneStep(t, issue, rig.ask(t, class, "dispatch_issue_update", targets, policy).answer)
				call := rig.makeCall(t, class, "dispatch_issue_update", callArguments(targets, policy), nil)
				if step.Verdict != "denied" || step.Code != row.code || call.code != row.code || call.status != http.StatusForbidden {
					t.Errorf("%s on %s: the step is %+v and the call answered %d %s, want both 403 %s", row.class, issue, step, call.status, call.body, row.code)
				}
				var refusal refusalAnswer
				_ = json.Unmarshal([]byte(call.body), &refusal)
				if step.Message != refusal.Error {
					t.Errorf("%s on %s: the step's message %q, the call's %q, want the call's", row.class, issue, step.Message, refusal.Error)
				}
				step.Path = ""
				steps = append(steps, step)
			}
			if steps[0] != steps[1] {
				t.Errorf("%s: the private issue answered %+v and the missing key %+v, want the same verdict, code and message", row.class, steps[0], steps[1])
			}
		})
	}
}

func TestAnIdempotencyKeyOnACapabilityCheckStoresNothing(t *testing.T) {
	t.Parallel()
	cacheClock := clocktest.New(time.Now())
	rig := newCapabilityRig(t, testServerOptions{}, func(options *ciphertoken.Options) { options.Now = cacheClock.Now })
	caller := newBrokerCaller(t)
	answer := consentedToken(caller.jkt, model.ScopePerson)
	answer.ExpiresAt = cacheClock.Now().Add(time.Hour).Unix()
	rig.check.broker.Says("keyed", answer)
	class := credentialClass{name: "keyed", session: brokerTestSession, request: func(t *testing.T, method, path string, body any) *http.Request {
		return caller.presenting(t, method, path, "keyed", body)
	}}
	const key = "a-capability-check-key"
	body := capabilityRequest(class, "dispatch_issue_update", map[string]string{"issue": capabilityKeyedPriority}, map[string]any{"priority": 0})
	headers := http.Header{"Idempotency-Key": {`"` + key + `"`}}
	var verdicts []string
	for range 2 {
		answered := rig.send(t, class, body, headers)
		if answered.response.Code != http.StatusOK || answered.response.Header().Get("Idempotency-Replayed") != "" {
			t.Fatalf("a keyed check answered %d %s with Idempotency-Replayed %q, want 200 and no replay",
				answered.response.Code, answered.response.Body, answered.response.Header().Get("Idempotency-Replayed"))
		}
		verdicts = append(verdicts, oneStep(t, "a keyed check", answered.answer).Verdict)
		answer.Scope = model.ScopePerson + " " + model.ScopeP0
		rig.check.broker.Says("keyed", answer)
		cacheClock.Set(cacheClock.Now().Add(ciphertoken.AffirmativeCacheTTL))
	}
	if !slices.Equal(verdicts, []string{"denied", "allowed"}) {
		t.Errorf("the two keyed checks answered %v, want denied then allowed once the token holds p0", verdicts)
	}
	if held := countRows(t, rig.check.database, `select count(*) from request_keys where idempotency_key = $1`, key); held != 0 {
		t.Errorf("the request keys hold %d rows for the check's key, want none", held)
	}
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

// callerResolutionWrites are the writes the caller's own resolution makes, each by its table and the
// columns it writes: a broker token's spent proof (dpopreplay's insert into dpop_proofs), a personal
// or read-only token's use (agentTokenUse), and a signed-in person's own row (peoplestore's Record,
// and its Confirm and ConfirmSubject, which Membership.Confirm writes through its rule).
var callerResolutionWrites = []resolutionWrite{
	{table: "dpop_proofs", columns: []string{"expires_at", "htu", "jti"}},
	{table: "agent_tokens", columns: []string{"last_used_at"}},
	{table: "agent_read_tokens", columns: []string{"last_used_at"}},
	{table: "people", columns: []string{"email"}},
	{table: "people", columns: []string{"confirmed_at", "refresh_token"}},
}

type resolutionWrite struct {
	table   string
	columns []string
}

var (
	insertedColumns = regexp.MustCompile(`^insert into (?:public\.)?(\w+)(?: as \w+)? \(([^)]*)\)`)
	updatedColumns  = regexp.MustCompile(`^update (?:public\.)?(\w+)(?: as \w+)? set (.*?)(?: where | returning |$)`)
	conflictColumns = regexp.MustCompile(` do update set (.*?)(?: where | returning |$)`)
)

// callerResolutionWrite reports whether sql is one of callerResolutionWrites: a single-table insert
// or update whose table and set of written columns are one entry's exactly, so another write of
// the same table, such as a token's revoke, is not.
func callerResolutionWrite(sql string) bool {
	normalized := strings.ToLower(strings.Join(strings.Fields(sql), " "))
	var table string
	var columns []string
	if match := insertedColumns.FindStringSubmatch(normalized); match != nil {
		table = match[1]
		for _, column := range strings.Split(match[2], ",") {
			columns = append(columns, strings.TrimSpace(column))
		}
		if conflict := conflictColumns.FindStringSubmatch(normalized); conflict != nil {
			columns = append(columns, assignedColumns(conflict[1])...)
		}
	} else if match := updatedColumns.FindStringSubmatch(normalized); match != nil {
		table, columns = match[1], assignedColumns(match[2])
	} else {
		return false
	}
	slices.Sort(columns)
	columns = slices.Compact(columns)
	return slices.ContainsFunc(callerResolutionWrites, func(write resolutionWrite) bool {
		return write.table == table && slices.Equal(write.columns, columns)
	})
}

// assignedColumns is the column each assignment of a set list assigns, splitting the list at the
// commas outside parentheses.
func assignedColumns(list string) []string {
	var columns []string
	depth, start := 0, 0
	assigned := func(assignment string) {
		column, _, _ := strings.Cut(strings.TrimSpace(assignment), "=")
		columns = append(columns, strings.TrimSpace(column))
	}
	for index, char := range list {
		switch char {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				assigned(list[start:index])
				start = index + 1
			}
		}
	}
	assigned(list[start:])
	return columns
}

func TestEveryReadOfACapabilityCheckRunsInOneReadOnlyTransaction(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{tracer: capabilityTracer{}})
	for _, class := range rig.classes {
		t.Run(class.name, func(t *testing.T) {
			trace := &capabilityTrace{}
			targets, policy := titleUpdate(capabilityTitled, "Renamed by the "+class.name+" check")
			request := class.request(t, http.MethodPost, capabilityChecksPath, capabilityRequest(class, "dispatch_issue_update", targets, policy))
			response := rig.check.serve(request.WithContext(context.WithValue(request.Context(), capabilityTraceKey{}, trace)))
			if response.Code != http.StatusOK {
				t.Fatalf("%s's check answered %d %s, want 200", class.name, response.Code, response.Body)
			}
			step := oneStep(t, class.name, decodeBody[capabilityAnswerForTest](t, response))
			if step.Verdict != "at-call" {
				requirePairedWithCall(t, class.name, step, rig.makeCall(t, class, "dispatch_issue_update", callArguments(targets, policy), nil))
			}
			statements := trace.read()
			begun := slices.IndexFunc(statements, func(statement capabilityStatement) bool {
				return strings.HasPrefix(strings.ToLower(strings.TrimSpace(statement.sql)), "begin")
			})
			if begun < 0 {
				t.Fatalf("the check began no transaction: %+v", statements)
			}
			if begin := strings.ToLower(statements[begun].sql); !strings.Contains(begin, "repeatable read") || !strings.Contains(begin, "read only") {
				t.Errorf("the check began %q, want a repeatable read, read only transaction", statements[begun].sql)
			}
			for _, statement := range statements[:begun] {
				if writeStatement.MatchString(strings.ToLower(statement.sql)) && !callerResolutionWrite(statement.sql) {
					t.Errorf("before its transaction the check wrote %q, which is no write of the caller's resolution", statement.sql)
				}
			}
			ended := false
			for _, statement := range statements[begun+1:] {
				lower := strings.ToLower(strings.TrimSpace(statement.sql))
				switch {
				case ended:
					t.Errorf("after its transaction the check ran %q", statement.sql)
				case lower == "rollback" || lower == "commit":
					ended = true
				case !statement.inTx:
					t.Errorf("the check ran %q outside its transaction", statement.sql)
				case lower == "begin" || strings.HasPrefix(lower, "begin "):
					t.Errorf("the check began a second transaction: %q", statement.sql)
				case writeStatement.MatchString(lower):
					t.Errorf("the check wrote: %q", statement.sql)
				case strings.Contains(lower, "pg_advisory") || strings.Contains(lower, "owner_lock"):
					t.Errorf("the check took a lock: %q", statement.sql)
				}
			}
		})
	}
}

func TestThePatchStillLocksTheControllerBindingItRechecks(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{tracer: capabilityTracer{}})
	controller := newBrokerCaller(t)
	answer := liveNamedToken(controller.jkt)
	answer.Session = capabilityControllerSession
	rig.check.broker.Says("controller", answer)
	trace := &capabilityTrace{}
	request := controller.presenting(t, http.MethodPatch, "/api/v2/issues/"+capabilityControlled, "controller", map[string]any{"priority": 0})
	request.Header.Set("Idempotency-Key", `"a-controllers-p0-patch"`)
	response := rig.check.serve(request.WithContext(context.WithValue(request.Context(), capabilityTraceKey{}, trace)))
	if response.Code != http.StatusOK {
		t.Fatalf("the controller's P0 PATCH answered %d %s, want 200", response.Code, response.Body)
	}
	if !slices.ContainsFunc(trace.read(), func(statement capabilityStatement) bool {
		sql := strings.ToLower(statement.sql)
		return statement.inTx && strings.Contains(sql, "from project_controllers") && strings.Contains(sql, "for share")
	}) {
		t.Errorf("the controller's P0 PATCH read its binding with no for share lock in its transaction: %+v", trace.read())
	}
}

func TestACallValueTheToolSpecRefusesIsRefusedWithNoVerdict(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	for _, row := range []struct {
		name   string
		body   map[string]any
		naming string
	}{
		{"a declared argument of the wrong kind", capabilityRequest(writer, "dispatch_issue_update", map[string]string{"issue": capabilityTitled}, map[string]any{"title": 5}), "title"},
		{"a name in both targets and policy", capabilityRequest(writer, "dispatch_issue_update", map[string]string{"issue": capabilityTitled}, map[string]any{"issue": capabilityOwnP0, "title": "Two issues"}), "issue"},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := rig.send(t, writer, row.body, nil).response
			refusal := decodeBody[refusalAnswer](t, response)
			if response.Code != http.StatusBadRequest || refusal.Code != "INVALID_BODY" || !strings.Contains(refusal.Error, row.naming) {
				t.Fatalf("%s answered %d %s, want 400 INVALID_BODY naming %s", row.name, response.Code, response.Body, row.naming)
			}
			if strings.Contains(response.Body.String(), `"verdict"`) || strings.Contains(response.Body.String(), `"steps"`) {
				t.Errorf("%s answered a verdict: %s", row.name, response.Body)
			}
		})
	}
}

func TestACallWithoutItsProseIsJudged(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	targets := map[string]string{"issue": capabilityTitled}
	step := oneStep(t, "a comment with no body", rig.ask(t, writer, "dispatch_comment", targets, nil).answer)
	if step.Method != http.MethodPost || step.Route != "/api/v2/issues/{key}/comments" || step.Verdict != "allowed" {
		t.Errorf("a comment with no body answered %+v, want POST /api/v2/issues/{key}/comments allowed", step)
	}
	// body is a required argument of dispatch_comment, which the going caller refuses a call without.
	arguments := callArguments(targets, map[string]any{"body": "The prose the client never sends to a check."})
	requirePairedWithCall(t, "a comment with no body", step, rig.makeCall(t, writer, "dispatch_comment", arguments, nil))
}

func TestAMappingTheStepsDecoderRefusesIsNeverAllowed(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	for _, row := range []struct {
		name, command string
		targets       map[string]string
		policy        map[string]any
		input         string
	}{
		{"an issue update with a reason", "dispatch_issue_update", map[string]string{"issue": capabilityTitled}, map[string]any{"title": "Renamed with a reason", "reason": "the old title was wrong"}, "reason"},
		{"a comment with mention strings", "dispatch_comment", map[string]string{"issue": capabilityTitled}, map[string]any{"mentions": []any{brokerTestSession}}, "mentions"},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := rig.ask(t, writer, row.command, row.targets, row.policy).answer
			named := slices.ContainsFunc(answer.Gaps, func(gap capabilityGapForTest) bool { return gap.Input == row.input }) ||
				slices.ContainsFunc(answer.Steps, func(step capabilityStepForTest) bool {
					return step.Reason == "INPUT_REFUSED" && step.Input == row.input
				})
			if answer.Decision == "allowed" || !named {
				t.Errorf("%s answered %+v, want a gap or an INPUT_REFUSED step naming %s, and no allowed decision", row.name, answer, row.input)
			}
		})
	}
}

func TestACommandBindingOfARouteIsOneStepOfItsRoute(t *testing.T) {
	t.Parallel()
	update := cliInputRow()
	update.Versions = onlyV2
	update.CLI[0].Fixed = []cliFixed{{cliInput{partBody, "kind"}, "note"}}
	update.CLI[0].Bind = []cliBind{
		{cliInput: cliInput{partPath, "id"}, Flag: "--comment"},
		{cliInput: cliInput{partBody, "body"}, Item: true},
	}
	update.Body = requestBody{Kind: bodyJSON, Type: struct {
		Body string `json:"body"`
		Kind string `json:"kind"`
	}{}}
	routes := mountRow(update)
	for _, row := range []routeRow{
		{Method: http.MethodPost, Pattern: "/issues/{key}/notes", Versions: onlyV2, Shape: routeShape{Status: http.StatusNoContent},
			Body: requestBody{Kind: bodyJSON, Type: struct {
				Body string `json:"body"`
			}{}}, CLI: []cliBinding{{
				Path: "note add", Bind: []cliBind{{cliInput: cliInput{partPath, "key"}, Flag: "--issue"}, {cliInput: cliInput{partBody, "body"}, Item: true}},
				Variant:  &cliVariant{TargetFlag: "--issue", Flags: []string{"--issue"}, Output: "issue notes"},
				Examples: []string{"note add --issue ACME-1 hello", "note add --issue ACME-2 again"},
			}}},
		{Method: http.MethodPost, Pattern: "/artifacts/{id}/notes", Versions: onlyV2, Shape: routeShape{Status: http.StatusNoContent},
			Body: requestBody{Kind: bodyJSON, Type: struct {
				Body string `json:"body"`
			}{}}, CLI: []cliBinding{{
				Path: "note add", Bind: []cliBind{{cliInput: cliInput{partPath, "id"}, Flag: "--artifact"}, {cliInput: cliInput{partBody, "body"}, Item: true}},
				Variant:  &cliVariant{TargetFlag: "--artifact", Flags: []string{"--artifact"}, Output: "artifact notes"},
				Examples: []string{"note add --artifact a1 hello", "note add --artifact a2 again"},
			}}},
	} {
		routes = append(routes, mountRow(row)...)
	}

	steps, gaps, held := cliBindingSteps(routes, "comment update", map[string]any{"id": "c1", "body": "Revised", "colour": "blue"})
	if !held || len(steps) != 1 {
		t.Fatalf("comment update planned %d steps (held %t), want one", len(steps), held)
	}
	step := steps[0]
	var body map[string]any
	if err := json.Unmarshal(step.body, &body); err != nil {
		t.Fatalf("the step's body %s: %v", step.body, err)
	}
	if step.route.Method != http.MethodPatch || step.route.Pattern != "/api/v2/comments/{id}" || step.path != "/api/v2/comments/c1" ||
		step.values.PathValue("id") != "c1" || body["kind"] != "note" || body["body"] != "Revised" || len(body) != 2 {
		t.Errorf("comment update planned %s %s at %s, values %v, body %s; want PATCH /api/v2/comments/{id} at /api/v2/comments/c1 with its fixed kind and its bound body",
			step.route.Method, step.route.Pattern, step.path, step.values, step.body)
	}
	if len(gaps) != 1 || gaps[0].reason != gapInputNotDeclared || gaps[0].input != "colour" {
		t.Errorf("comment update's gaps %+v, want one INPUT_NOT_DECLARED gap naming colour", gaps)
	}

	steps, gaps, held = cliBindingSteps(routes, "note add", map[string]any{"key": "ACME-1", "body": "hello"})
	if !held || len(steps) != 1 || steps[0].path != "/api/v2/issues/ACME-1/notes" || len(gaps) != 0 {
		t.Errorf("note add naming its issue planned %+v with gaps %+v, want one step on the issue's notes", steps, gaps)
	}
	steps, gaps, held = cliBindingSteps(routes, "note add", map[string]any{"key": "ACME-1", "id": "a1", "body": "hello"})
	if !held || len(steps) != 0 || len(gaps) != 1 || gaps[0].reason != gapRouteNotChosen {
		t.Errorf("note add naming both target flags planned %+v with gaps %+v, want no step and one ROUTE_NOT_CHOSEN gap", steps, gaps)
	}
	if _, _, held := cliBindingSteps(routes, "note remove", map[string]any{}); held {
		t.Errorf("a command path no binding holds was held")
	}
}
