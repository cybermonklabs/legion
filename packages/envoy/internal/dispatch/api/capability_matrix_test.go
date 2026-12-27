package api

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type capabilityMatrixFamily struct {
	name         string
	private      string
	public       string
	options      func(t *testing.T) testServerOptions
	fill         func(t *testing.T, fill capabilityMatrixFill) error
	cases        []capabilityMatrixCase
	apart        []string
	classesApart []string
}

var capabilityMatrixFamilies = map[string]capabilityMatrixFamily{}

func registerCapabilityMatrixFamily(family capabilityMatrixFamily) bool {
	if _, held := capabilityMatrixFamilies[family.name]; held {
		panic("the capability matrix registers the family " + family.name + " twice")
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

func capabilityMatrixFixture(t *testing.T) storetest.Filled {
	t.Helper()
	base := capabilityFixture(t)
	names := slices.Sorted(maps.Keys(capabilityMatrixFamilies))
	return storetest.Filled{Key: "api capability matrix (" + strings.Join(names, ", ") + ")", From: &base, Fill: func(ctx context.Context, database *store.Store) error {
		handler, deps, _, stop := newStoppableTestServer(t, testServerOptions{store: database})
		defer stop()
		fill := capabilityMatrixFill{ctx: ctx, database: database, handler: handler, deps: deps}
		for _, name := range names {
			if err := capabilityMatrixFamilies[name].fill(t, fill); err != nil {
				return fmt.Errorf("fill the %s family's states: %w", name, err)
			}
		}
		return nil
	}}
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
	for _, tool := range matrix.apart {
		if !slices.ContainsFunc(matrix.cases, func(each capabilityMatrixCase) bool { return each.tool == tool }) {
			t.Errorf("the %s family runs %s in a test of its own, and none of its cases is of that tool", family, tool)
		}
	}
	for _, class := range matrix.classesApart {
		if !slices.Contains(capabilityMatrixClasses, class) {
			t.Errorf("the %s family runs the class %s in a test of its own, and the matrix has no such class", family, class)
		}
	}
	runCapabilityMatrixTools(t, matrix, func(tool string) bool { return !slices.Contains(matrix.apart, tool) },
		func(class string) bool { return !slices.Contains(matrix.classesApart, class) })
}

func runCapabilityMatrixApart(t *testing.T, family, tool string) {
	matrix := registeredCapabilityMatrixFamily(t, family)
	if !slices.Contains(matrix.apart, tool) {
		t.Fatalf("the %s family's own test runs %s, which it does not set apart", family, tool)
	}
	runCapabilityMatrixTools(t, matrix, func(each string) bool { return each == tool }, func(string) bool { return true })
}

func runCapabilityMatrixClassesApart(t *testing.T, family string) {
	matrix := registeredCapabilityMatrixFamily(t, family)
	if len(matrix.classesApart) == 0 {
		t.Fatalf("the %s family sets no credential class apart", family)
	}
	runCapabilityMatrixTools(t, matrix, func(tool string) bool { return !slices.Contains(matrix.apart, tool) },
		func(class string) bool { return slices.Contains(matrix.classesApart, class) })
}

func registeredCapabilityMatrixFamily(t *testing.T, family string) capabilityMatrixFamily {
	t.Helper()
	matrix, registered := capabilityMatrixFamilies[family]
	if !registered {
		t.Fatalf("no capability matrix family %s is registered", family)
	}
	return matrix
}

func runCapabilityMatrixTools(t *testing.T, matrix capabilityMatrixFamily, runs func(tool string) bool, holds func(class string) bool) {
	fill := capabilityMatrixFixture(t)
	var tools []string
	for _, each := range matrix.cases {
		if runs(each.tool) && !slices.Contains(tools, each.tool) {
			tools = append(tools, each.tool)
		}
	}
	for _, tool := range tools {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			for _, name := range capabilityMatrixClasses {
				if !holds(name) {
					continue
				}
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					rig := newCapabilityMatrixRig(t, fill, matrix, name)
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

type capabilityMatrixRig struct {
	capabilityRig
	class credentialClass
}

func newCapabilityMatrixRig(t *testing.T, fill storetest.Filled, family capabilityMatrixFamily, name string) capabilityMatrixRig {
	t.Helper()
	var options testServerOptions
	if family.options != nil {
		options = family.options(t)
	}
	options.tracer = capabilityTracer{}
	issuer := newServiceTokenIssuer(t)
	options.oidc = issuer.verifier(t)
	check, call := capabilityTwins(t, fill, options)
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

func (rig capabilityMatrixRig) run(t *testing.T, each capabilityMatrixCase) {
	t.Helper()
	what := each.tool + " on " + each.state + " as " + rig.class.name
	want := matrixWantOf(each, rig.class)
	targets := matrixTargets(t, rig.check, each)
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
