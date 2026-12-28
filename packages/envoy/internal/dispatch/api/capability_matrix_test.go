package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type capabilityMatrixFamily struct {
	name    string
	private string
	public  string
	options func(t *testing.T) testServerOptions
	fill    func(t *testing.T, fill capabilityMatrixFill) error
	cases   []capabilityMatrixCase
	// tests share the family's cells, each a tool as one class, and unreadableTests share its states
	// whose row a caller may not read. Each test runs its lane alone, so that none lasts long.
	tests, unreadableTests []func(*testing.T)
}

var (
	capabilityMatrixFamilies = map[string]capabilityMatrixFamily{}
	capabilityMatrixTests    = map[string]bool{}
)

func registerCapabilityMatrixFamily(family capabilityMatrixFamily) bool {
	if _, held := capabilityMatrixFamilies[family.name]; held {
		panic("the capability matrix registers the family " + family.name + " twice")
	}
	if len(family.tests) == 0 {
		panic("the capability matrix family " + family.name + " lists no test, so none of its cells would run")
	}
	for _, test := range slices.Concat(family.tests, family.unreadableTests) {
		if capabilityMatrixTests[testName(test)] {
			panic(testName(test) + " is listed twice, and the cells of its place in the capability matrix family " + family.name + " would not run")
		}
		capabilityMatrixTests[testName(test)] = true
	}
	capabilityMatrixFamilies[family.name] = family
	return true
}

type capabilityMatrixFill struct {
	ctx      context.Context
	database *store.Store
	handler  http.Handler
	deps     Deps
}

func (fill capabilityMatrixFill) asPerson(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	fill.handler.ServeHTTP(response, withPerson(brokerRequest(t, method, path, body, "", ""), brokerTestPerson))
	return response
}

func (fill capabilityMatrixFill) exec(what, sql string, args ...any) error {
	if _, err := fill.database.Pool.Exec(fill.ctx, sql, args...); err != nil {
		return fmt.Errorf("write %s: %w", what, err)
	}
	return nil
}

func (fill capabilityMatrixFill) listOnWritingPersonalToken(projects ...string) error {
	hash := sha256.Sum256([]byte(writingPersonalToken))
	listed, err := fill.database.Pool.Exec(fill.ctx, `update agent_tokens set projects = $1 where token_hash = $2`, projects, hash[:])
	if err != nil {
		return fmt.Errorf("list %v on the writing personal token: %w", projects, err)
	}
	if listed.RowsAffected() != 1 {
		return fmt.Errorf("list %v on the writing personal token: %d tokens listed them, want 1", projects, listed.RowsAffected())
	}
	return nil
}

// capabilityMatrixFixture holds the rows of the named families alone, since the first test of a
// key pays for its fill. The key names the families because one template serves each key.
func capabilityMatrixFixture(t *testing.T, families ...string) storetest.Filled {
	t.Helper()
	base := capabilityFixture(t)
	names := slices.Sorted(slices.Values(families))
	return storetest.Filled{Key: "api capability matrix (" + strings.Join(names, ", ") + ")", From: &base, Fill: func(ctx context.Context, database *store.Store) error {
		fill := capabilityMatrixFill{ctx: ctx, database: database}
		// The token lists the same projects whichever families the fixture holds, so that its rows in
		// each family are of a token that lists projects.
		if err := fill.listOnWritingPersonalToken(matrixIssueCreatesPrivate, matrixIssuesPrivate); err != nil {
			return err
		}
		if len(names) == 0 {
			return nil
		}
		handler, deps, _, stop := newStoppableTestServer(t, testServerOptions{store: database})
		defer stop()
		fill.handler, fill.deps = handler, deps
		for _, name := range names {
			if err := registeredCapabilityMatrixFamily(t, name).fill(t, fill); err != nil {
				return fmt.Errorf("fill the %s family's states: %w", name, err)
			}
		}
		return nil
	}}
}

var filledCapabilityMatrices sync.Map

// fillCapabilityMatrixAlone fills the fixture of the named families for the tests that share it,
// where no test did. Call it before t.Parallel(), while no other test of the shard runs: beside
// seven of them a fill gets so little CPU that it takes a third of the cap of the first test's case.
func fillCapabilityMatrixAlone(t *testing.T, families ...string) storetest.Filled {
	t.Helper()
	fixture := capabilityMatrixFixture(t, families...)
	if _, filled := filledCapabilityMatrices.LoadOrStore(fixture.Key, true); !filled {
		storetest.OpenFilled(t, fixture)
	}
	return fixture
}

var capabilityMatrixClasses = []string{
	"browser", "person-broker", "person-pod", "project-scoped", "service-broker", "box-sign-in", "results-only", "approve-only",
	"delegated", "read-only-broker", "cut", "read-only-personal", "writing-personal", "shared-agent", "service-token",
	"project-scoped-unseen", "project-scoped-restricted",
}

type capabilityMatrixCase struct {
	tool       string
	state      string
	route      string
	targets    map[string]string
	policy     map[string]any
	added      map[string]any
	withheld   map[string]any
	lookup     map[string]string
	gaps       []string
	traced     bool
	want       func(class credentialClass) matrixWant
	pod        *matrixWant
	delegated  *matrixWant
	unseen     *matrixWant
	restricted *matrixWant
}

func matrixWantOf(each capabilityMatrixCase, class credentialClass) matrixWant {
	person := class
	person.name = "person-broker"
	switch class.name {
	case "person-pod":
		if each.pod != nil {
			return *each.pod
		}
		return each.want(person)
	case "delegated":
		if each.delegated != nil {
			return *each.delegated
		}
		if want := each.want(person); want.gap != "" {
			return want
		}
		return wantDenied("DELEGATION_ONLY_TOKEN")
	case "project-scoped-unseen":
		if each.unseen != nil {
			return *each.unseen
		}
		scoped := class
		scoped.name = "project-scoped"
		return each.want(scoped)
	case "project-scoped-restricted":
		if each.restricted != nil {
			return *each.restricted
		}
		scoped := class
		scoped.name = "project-scoped"
		want := each.want(scoped)
		switch {
		case want.gap != "":
			return want
		case matrixRowsHiddenAtTheGate[each.tool], matrixTargetHiddenAtTheGate(each),
			each.tool == "dispatch_result" && each.targets["issue"] == "":
			return wantDenied("PROJECT_SCOPE")
		case want.reason == "INPUT_REFUSED",
			want.verdict == "denied" && (want.code == "PROJECT_SCOPE" || matrixBeforeTheTargets[want.code]):
			return want
		}
		return wantTargetWritable()
	}
	return each.want(class)
}

var matrixBeforeTheTargets = map[string]bool{
	"OAUTH_SCOPE_REQUIRED": true, "ACTOR_SESSION_MISMATCH": true, "SESSION_SCOPE": true, "ISSUE_CREATE_SCOPE_REQUIRED": true,
	"PROJECT_SCOPE_DEPLOYMENT": true,
}

func matrixBodyBeforeTheTarget(code string) *matrixWant {
	return new(wantDenied(code))
}

var matrixRowsHiddenAtTheGate = map[string]bool{
	"dispatch_edit_comment": true, "dispatch_delete_comment": true, "dispatch_resolve_comment": true,
	"dispatch_edit_message": true, "dispatch_delete_message": true, "dispatch_edit_ask": true, "dispatch_resolve_ask": true,
}

func matrixTargetHiddenAtTheGate(each capabilityMatrixCase) bool {
	switch each.tool {
	case "dispatch_edit_ask", "dispatch_resolve_ask", "dispatch_follow", "dispatch_unfollow":
		return true
	case "dispatch_comment", "dispatch_suggest":
		return each.targets["issue"] != ""
	}
	return false
}

var matrixUnseenTarget = wantTargetNotReadable()

func unseenCredentialClass(t *testing.T, project string, rigs ...*brokerTokenRig) credentialClass {
	t.Helper()
	caller := newBrokerCaller(t)
	answer := liveNamedToken(caller.jkt)
	answer.Person, answer.Projects = unlistedPerson, []string{project}
	for _, rig := range rigs {
		rig.broker.Says("unseen", answer)
	}
	return credentialClass{name: "project-scoped-unseen", session: brokerTestSession, request: func(t *testing.T, method, path string, body any) *http.Request {
		return caller.presenting(t, method, path, "unseen", body)
	}}
}

const matrixRestrictedPerson = "matrix-restricted@example.com"

func restrictedCredentialClass(t *testing.T, project string, rigs ...*brokerTokenRig) credentialClass {
	t.Helper()
	caller := newBrokerCaller(t)
	answer := liveNamedToken(caller.jkt)
	answer.Person, answer.Projects = matrixRestrictedPerson, []string{project}
	for _, rig := range rigs {
		seedExec(t, rig.database, "the restricted member", `insert into people (email, member_kind) values ($1, $2)
			on conflict (email) do update set member_kind = excluded.member_kind`, matrixRestrictedPerson, string(model.MemberRestricted))
		rig.broker.Says("restricted", answer)
	}
	return credentialClass{name: "project-scoped-restricted", session: brokerTestSession, request: func(t *testing.T, method, path string, body any) *http.Request {
		return caller.presenting(t, method, path, "restricted", body)
	}}
}

type matrixWant struct {
	verdict, code, reason, gap, message, input string
	callCode                                   string
	status                                     int
	writable                                   bool
}

func wantAllowed() matrixWant           { return matrixWant{verdict: "allowed"} }
func wantDenied(code string) matrixWant { return matrixWant{verdict: "denied", code: code} }
func wantRuleAtCall(code string) matrixWant {
	return matrixWant{verdict: "at-call", reason: "RULE_AT_CALL", code: code}
}
func wantTargetNotReadable() matrixWant {
	return matrixWant{verdict: "at-call", reason: "TARGET_NOT_READABLE"}
}

// wantOwnerAtCall is the answer of a call that names no owner, where the call the matrix makes is
// refused with code for want of one.
func wantOwnerAtCall(code string) matrixWant {
	return matrixWant{verdict: "at-call", reason: "INPUT_NOT_RESOLVED", input: "issue", callCode: code}
}

func wantTargetHidden() matrixWant {
	want := wantTargetNotReadable()
	want.status = http.StatusNotFound
	return want
}

func wantTargetWritable() matrixWant {
	want := wantTargetNotReadable()
	want.writable = true
	return want
}
func wantGap(reason string) matrixWant { return matrixWant{gap: reason} }

func wantRuleAtCallAnswering(code string, status int) matrixWant {
	want := wantRuleAtCall(code)
	want.status = status
	return want
}

var matrixDelegatedAllowed = wantAllowed()

func (want matrixWant) String() string {
	if want.gap != "" {
		return "a " + want.gap + " gap"
	}
	verdict := strings.TrimSpace(want.verdict + " " + want.reason + " " + want.code)
	if want.status != 0 {
		verdict += fmt.Sprintf(" whose call answers %d", want.status)
	}
	return verdict
}

func runCapabilityMatrix(t *testing.T, family string) {
	matrix := registeredCapabilityMatrixFamily(t, family)
	lane := laneOf(t, matrix.tests)
	var tools []string
	for _, each := range matrix.cases {
		if !slices.Contains(tools, each.tool) {
			tools = append(tools, each.tool)
		}
	}
	for row, tool := range tools {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			for column, name := range capabilityMatrixClasses {
				if (row*len(capabilityMatrixClasses)+column)%len(matrix.tests) != lane {
					continue
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					rig := newCapabilityMatrixRig(t, matrix, name)
					for _, each := range matrix.cases {
						if each.tool == tool {
							rig.run(t, each)
						}
					}
				})
			}
		})
	}
}

// laneOf is the running test's place in tests, which share their cases: each runs the cases whose
// index leaves its place as the remainder of len(tests).
func laneOf(t *testing.T, tests []func(*testing.T)) int {
	t.Helper()
	lane := -1
	for index, test := range tests {
		if testName(test) != t.Name() {
			continue
		}
		if lane >= 0 {
			t.Fatalf("%s is listed twice among the tests that share its cases, and those of its second place would not run", t.Name())
		}
		lane = index
	}
	if lane < 0 {
		t.Fatalf("%s is not listed among the tests that share its cases", t.Name())
	}
	return lane
}

func registeredCapabilityMatrixFamily(t *testing.T, family string) capabilityMatrixFamily {
	t.Helper()
	matrix, registered := capabilityMatrixFamilies[family]
	if !registered {
		t.Fatalf("no capability matrix family %s is registered", family)
	}
	return matrix
}

type capabilityMatrixRig struct {
	capabilityRig
	class credentialClass
}

func newCapabilityMatrixRig(t *testing.T, family capabilityMatrixFamily, name string) capabilityMatrixRig {
	t.Helper()
	var options testServerOptions
	if family.options != nil {
		options = family.options(t)
	}
	options.tracer = requestTracer{}
	issuer := newServiceTokenIssuer(t)
	options.oidc = issuer.verifier(t)
	check, call := capabilityTwins(t, capabilityMatrixFixture(t, family.name), options)
	cut := asof.CutAt(databaseClock(t, check.database).Add(-time.Hour))
	private := family.private
	if private == "" {
		private = privateTestProject
	}
	public := family.public
	if public == "" {
		public = brokerTestProject
	}
	classes := append(credentialClasses(t, issuer, cut, check, call), unseenCredentialClass(t, private, check, call),
		restrictedCredentialClass(t, public, check, call))
	rig := capabilityRig{check: check, call: call, classes: classes}
	var names []string
	for _, class := range rig.classes {
		names = append(names, class.name)
	}
	if !slices.Equal(names, capabilityMatrixClasses) {
		t.Fatalf("credentialClasses gives %v, and the matrix asks as %v: name each class the matrix asks as", names, capabilityMatrixClasses)
	}
	return capabilityMatrixRig{capabilityRig: rig, class: rig.class(t, name)}
}

func matrixTargets(t *testing.T, check *brokerTokenRig, each capabilityMatrixCase) map[string]string {
	t.Helper()
	targets := maps.Clone(each.targets)
	for name, statement := range each.lookup {
		if targets == nil {
			targets = map[string]string{}
		}
		var id string
		if err := check.database.Pool.QueryRow(t.Context(), statement).Scan(&id); err != nil {
			t.Fatalf("%s on %s: look up the target %s: %v", each.tool, each.state, name, err)
		}
		targets[name] = id
	}
	return targets
}

var matrixRowName = regexp.MustCompile(`[0-9a-f]{8}(?:-[0-9a-f]{4}){3}-[0-9a-f]{12}|\bMX[A-Z]*(?:-[0-9]+)?\b`)

// matrixRowsNamed are the rows that a case names and that must be stored. A project create names the
// key it takes, and a case of a missing row says so in its state.
func matrixRowsNamed(t *testing.T, each capabilityMatrixCase, targets map[string]string) []string {
	t.Helper()
	if each.tool == "dispatch_project" || strings.Contains(each.state, "missing") {
		return nil
	}
	encoded, err := json.Marshal([]any{targets, each.policy})
	if err != nil {
		t.Fatal(err)
	}
	named := matrixRowName.FindAllString(string(encoded), -1)
	return slices.DeleteFunc(named, func(id string) bool { return id == capabilityMissingID })
}

func (rig capabilityMatrixRig) run(t *testing.T, each capabilityMatrixCase) {
	t.Helper()
	what := each.tool + " on " + each.state + " as " + rig.class.name
	want := matrixWantOf(each, rig.class)
	targets := matrixTargets(t, rig.check, each)
	rig.requireRowsHeld(t, what, matrixRowsNamed(t, each, targets)...)
	body := capabilityRequest(rig.class, each.tool, targets, each.policy)
	var response *httptest.ResponseRecorder
	if each.traced || each.route == "POST /api/v2/issues/{key}/result-carries" {
		response, _ = rig.tracedSend(t, rig.class, body)
	} else {
		response = rig.check.serve(rig.class.request(t, http.MethodPost, capabilityChecksPath, body))
	}
	if response.Code != http.StatusOK {
		t.Errorf("%s: the check answered %d %s, want 200", what, response.Code, response.Body)
		return
	}
	requireNoStandIn(t, response)
	answer := decodeBody[capabilityAnswerForTest](t, response)
	if answer.Command != each.tool {
		t.Errorf("%s: the check names command %q, want %q", what, answer.Command, each.tool)
	}
	if want.gap != "" {
		if answer.Decision != "at-call" || len(answer.Steps) != 0 || len(answer.Gaps) != 1 ||
			answer.Gaps[0].Reason != want.gap || answer.Gaps[0].Input != "" || answer.Gaps[0].Message == "" {
			t.Errorf("%s: the check answered %+v, want at-call, no step and one %s gap with no input", what, answer, want.gap)
		}
		return
	}
	if len(answer.Steps) != 1 {
		t.Errorf("%s: the check answered %+v, want one step %s", what, answer, want)
		return
	}
	step := answer.Steps[0]
	var gaps []string
	for _, gap := range answer.Gaps {
		if gap.Reason != "INPUT_NOT_DECLARED" {
			t.Errorf("%s: the check names the gap %+v, want inputs no step reads alone", what, gap)
		}
		gaps = append(gaps, gap.Input)
	}
	decision := want.verdict
	if decision == "allowed" && len(each.gaps) != 0 {
		decision = "at-call"
	}
	if answer.Decision != decision || !slices.Equal(gaps, each.gaps) {
		t.Errorf("%s: the check decided %s with the gaps %v, want %s with %v", what, answer.Decision, gaps, decision, each.gaps)
	}
	if each.route != "" && step.Method+" "+step.Route != each.route {
		t.Errorf("%s: the step takes %s %s, want %s", what, step.Method, step.Route, each.route)
	}
	if want.reason == "RULE_AT_CALL" && step.Message == "" {
		t.Errorf("%s: the at-call step names no rule: %+v", what, step)
	}
	if want.reason == "TARGET_NOT_READABLE" {
		requireUnreadableStep(t, what, answer, step.Method, step.Route)
	}
	arguments := callArguments(targets, each.policy)
	delete(arguments, "actor")
	maps.Copy(arguments, each.withheld)
	call := rig.makeCall(t, rig.class, each.tool, arguments, each.added)
	if want.reason != "TARGET_NOT_READABLE" && (step.Method != call.method || step.Path != call.path || step.Input != want.input) {
		t.Errorf("%s: the readable step names %s %s with input %q, want its real call %s %s with input %q",
			what, step.Method, step.Path, step.Input, call.method, call.path, want.input)
	}
	if step.Verdict != want.verdict || step.Code != want.code || step.Reason != want.reason || !strings.Contains(step.Message, want.message) {
		t.Errorf("%s: the step is %+v, want %s; its call answered %d %s", what, step, want, call.status, call.body)
		return
	}
	requireStepAsCall(t, what, step, call, want)
}

func requireStepAsCall(t *testing.T, what string, step capabilityStepForTest, call callResult, want matrixWant) {
	t.Helper()
	switch step.Verdict {
	case "allowed":
		if call.status < http.StatusOK || call.status >= http.StatusMultipleChoices {
			t.Errorf("%s: the step is allowed, and its call answered %d %s", what, call.status, call.body)
		}
	case "denied":
		var refusal refusalAnswer
		_ = json.Unmarshal([]byte(call.body), &refusal)
		if call.status < http.StatusBadRequest || call.status >= http.StatusInternalServerError || call.code != step.Code || refusal.Error != step.Message {
			t.Errorf("%s: the step is denied %s %q, and its call answered %d %s", what, step.Code, step.Message, call.status, call.body)
		}
	case "at-call":
		succeeded := call.status >= http.StatusOK && call.status < http.StatusMultipleChoices
		if step.Reason == "TARGET_NOT_READABLE" && !want.writable && call.status != http.StatusNotFound && !succeeded {
			t.Errorf("%s: the step is at-call TARGET_NOT_READABLE, and its call answered %d %s", what, call.status, call.body)
		}
		refused := call.status >= http.StatusBadRequest && call.status < http.StatusInternalServerError
		if step.Reason == "INPUT_REFUSED" {
			var refusal refusalAnswer
			_ = json.Unmarshal([]byte(call.body), &refusal)
			if !refused || call.code != step.Code || refusal.Error != step.Message {
				t.Errorf("%s: the input refusal is %s %q, and its call answered %d %s", what, step.Code, step.Message, call.status, call.body)
			}
		}
		if want.status != 0 && (call.status != want.status || (refused && call.code != "" && step.Code != "" && call.code != step.Code)) {
			t.Errorf("%s: the step is at-call %s %s, and its call answered %d %s, want %d", what, step.Reason, step.Code, call.status, call.body, want.status)
		}
		if want.callCode != "" && call.code != want.callCode {
			t.Errorf("%s: the step is at-call %s, and its call answered %d %s, want the code %s", what, step.Reason, call.status, call.body, want.callCode)
		}
	}
}

func testName(test func(*testing.T)) string {
	name := runtime.FuncForPC(reflect.ValueOf(test).Pointer()).Name()
	return name[strings.LastIndex(name, ".")+1:]
}
