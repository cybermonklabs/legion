package api

// The verdict matrix holds the capability route (POST /api/v2/me/capability-checks) to the calls it
// judges: for each mapped tool and each credential class, the check goes to one server and the
// same call, through GoingCaller, to its twin on a clone of the same fixture, and the step's
// verdict must be the call's answer. One family of routes is one file,
// capability_matrix_<family>_test.go, which adds itself and edits no shared file:
//
//   - It registers the family: var _ = registerCapabilityMatrixFamily(capabilityMatrixFamily{name:
//     "<family>", options: ..., fill: ..., cases: ...}).
//
//   - fill, a func(t *testing.T, fill capabilityMatrixFill) error, writes the family's states once
//     into the one fixture every family's test clones (capabilityMatrixFixture), on top of
//     capabilityFixture's rows, families in the order of their names: fill.asPerson(t, method,
//     path, body) is a test server's answer on the template to brokerTestPerson at a browser,
//     fill.exec(what, sql, args...) a statement on it, and fill.ctx, fill.database and fill.deps
//     (deps.Events for access.SetOwner and SetVisibility) are there for the rest. A fill writes
//     into projects of its own family's (keys of two to ten capitals and digits, the first a
//     capital), so the keys its cases name do not depend on another family's fill. The fixture's
//     Key names every registered family, since storetest.Filled makes one template per Key in a
//     test binary, with the Fill of the first test that asks.
//
//   - options, a func(t *testing.T) testServerOptions or nil, are both twins' options (the
//     parent-status rule, DISPATCH_ISSUE_CREATE_SCOPE, an Envoy or a GitHub stub); the harness adds
//     the OIDC issuer and the tracer, which records only a traced case's check.
//
//   - cases are one slice literal of capabilityMatrixCase, each with tool and state written as
//     string constants, which the census (internal/lint/capabilitycensus) reads from this package's
//     test files. A case asks tool
//     about one state: targets and policy are what the check sends and, merged, the arguments the
//     call sends, but for policy's actor, which the check puts in the step's body and the call
//     sends only through added, the members only the call's body carries (an actor, prose, a
//     reason the check leaves out), and withheld the arguments only the call names (a required
//     argument the check leaves out, which GoingCaller refuses a call without). lookup names a
//     target the fill made with an id it drew, such as an ask's: argument name to one statement
//     selecting that id as text, read on the check twin, whose id the call twin's clone shares.
//     traced fails the case on a pg_advisory or owner_lock statement the check sends, but for a
//     write of its caller's resolution before its transaction (callerResolutionWrite: the session
//     tie takes a shared lock). want gives each class's verdict: wantAllowed() (the call answers
//     2xx), wantDenied(code) (the call answers that code, a 4xx, with the step's message),
//     wantRuleAtCall(code), wantRuleAtCallAnswering(code, status) (the call answers status, and
//     code where its body names one), wantTargetNotReadable() (the call answers its not-found, or
//     2xx for a target the class may write but not read), or wantGap(reason) (no step, and no call
//     is made). A class a layer refuses before the route's handler expects that layer's denial; the
//     classes are capabilityMatrixClasses. The person-pod class wants person-broker's verdict but
//     where the case gives pod, its want of a person's pod's token, and the delegated class the
//     delegation's refusal but where the case gives delegated, or person-broker's gap where no step
//     is planned (matrixWantOf). The cases of one tool and class run in order on one pair of
//     servers, so a case targets rows no other case of its tool writes.
//
//   - The family's top-level test is TestCapabilityMatrix<Family>, whose body is
//     runCapabilityMatrix(t, "<family>"), listed in BUILD.bazel's CAPABILITY. Its subtests are
//     <tool>/<class>, which run beside each other; each builds its two servers (capabilityTwins)
//     and the classes on them at its first case, so -run 'TestCapabilityMatrixIssues/dispatch_claim/'
//     builds only that tool's pairs.
//
//   - The family's census states are one var _ = capabilityMatrixStates{...} literal in the same
//     file, keyed by each rule's name as the census prints it (api.claimTakeRefusal,
//     api.server.readIssueCreate). Each rule the census walks to from the handler of a route of
//     the family, outside every stop, that the route's judge does not name in a ruleAtCallOf takes
//     an entry: cases, each "<tool>/<state>" of a case whose state makes it refuse, the tool bound
//     to that route; or noFixture, why no fixture can produce its refusal; or noInput, the binding
//     whose fixed body no planned step's inputs reach it from. A reason keyed by the rule alone
//     holds on every route of the rule; one keyed "<METHOD> <pattern> <rule>" holds on that route
//     alone, and takes precedence there. A rule another family's routes run too takes an entry in
//     each family's literal, which the census merges. routeLayers' rules need none: the classes are
//     their states.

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

// capabilityMatrixFamily is one family's part of the matrix: its name, its servers' options
// (nil for none), the states it writes into the fixture and the cases it asks.
type capabilityMatrixFamily struct {
	name string
	// private is the private project whose rows the family's fill writes, which the
	// project-scoped-unseen class's token names; privateTestProject where it is empty.
	private string
	// public is the public project whose rows the family's fill writes, which the
	// project-scoped-restricted class's token names; brokerTestProject where it is empty.
	public  string
	options func(t *testing.T) testServerOptions
	fill    func(t *testing.T, fill capabilityMatrixFill) error
	cases   []capabilityMatrixCase
}

// capabilityMatrixFamilies holds each registered family by name.
var capabilityMatrixFamilies = map[string]capabilityMatrixFamily{}

// registerCapabilityMatrixFamily registers family, from a package-level var of the family's file,
// and panics for a name registered twice.
func registerCapabilityMatrixFamily(family capabilityMatrixFamily) bool {
	if _, held := capabilityMatrixFamilies[family.name]; held {
		panic("the capability matrix registers the family " + family.name + " twice")
	}
	capabilityMatrixFamilies[family.name] = family
	return true
}

// capabilityMatrixFill is what a family's fill writes through: the template's store and a test
// server on it.
type capabilityMatrixFill struct {
	ctx      context.Context
	database *store.Store
	handler  http.Handler
	deps     Deps
}

// asPerson is the server's answer to a request of method to path carrying body, from
// brokerTestPerson at a browser.
func (fill capabilityMatrixFill) asPerson(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	fill.handler.ServeHTTP(response, withPerson(brokerRequest(t, method, path, body, "", ""), brokerTestPerson))
	return response
}

// exec runs one statement on the template, naming what in its error.
func (fill capabilityMatrixFill) exec(what, sql string, args ...any) error {
	if _, err := fill.database.Pool.Exec(fill.ctx, sql, args...); err != nil {
		return fmt.Errorf("write %s: %w", what, err)
	}
	return nil
}

// capabilityMatrixFixture is the one fixture every family's test clones: capabilityFixture's rows,
// then each registered family's states, in the order of their names.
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

// capabilityMatrixClasses are the names of the credential classes the matrix asks as, in the
// order credentialClasses gives them, and then the family's project-scoped-unseen class
// (unseenCredentialClass) and its project-scoped-restricted class (restrictedCredentialClass).
var capabilityMatrixClasses = []string{
	"browser", "person-broker", "person-pod", "project-scoped", "service-broker", "box-sign-in", "results-only", "approve-only",
	"delegated", "read-only-broker", "cut", "read-only-personal", "writing-personal", "shared-agent", "service-token",
	"project-scoped-unseen", "project-scoped-restricted",
}

// capabilityMatrixCase is one call a family asks one tool about, on one state. traced holds the
// check to taking no lock: no pg_advisory and no public.owner_lock statement, but in a write of its
// caller's resolution before its transaction (callerResolutionWrite). pod is the person-pod class's
// want where it is not person-broker's, delegated the delegated class's where it is not the
// delegation's refusal, unseen the project-scoped-unseen class's where it is not the
// project-scoped class's, and restricted the project-scoped-restricted class's where it is not a
// reader's refusal of a row it may not read (matrixWantOf).
type capabilityMatrixCase struct {
	tool       string
	state      string
	targets    map[string]string
	policy     map[string]any
	added      map[string]any
	withheld   map[string]any
	lookup     map[string]string
	traced     bool
	want       func(class credentialClass) matrixWant
	pod        *matrixWant
	delegated  *matrixWant
	unseen     *matrixWant
	restricted *matrixWant
}

// matrixWantOf is each's want of class. A person's pod's token acts for its person as the
// person's broker token does, so the person-pod class wants what person-broker wants, but where
// the case makes its person's own decision (personPodDecisionRefusal, approvalCloseRefusal) and
// names the pod's own want. Both twins still run as the pod, so a route that answers the pod
// otherwise than the person's broker token, where the case names no pod want, fails the case.
//
// A delegated token is refused 403 DELEGATION_ONLY_TOKEN on every route the delegation does not
// admit (limitedTokenRefusal), on every write that does not resolve within its one project,
// brokerTestProject (projectScopeRefusal), where no family writes its states, on a body member or a
// target its text answer may not carry (delegatedBodyRefusal, delegatedTargetRefusal), and on a
// delivery reply that names no delivery of its subject (delegatedReplyRefusal). So the delegated
// class wants that refusal, but where no step is planned, which person-broker's want shows, its
// credential proving the same session, and where the case names the delegated class's own want: a
// text answer the delegation admits (matrixDelegatedAllowed).
//
// The project-scoped-unseen class's token, like the project-scoped class's, covers every public
// project (access.CredentialCovers), and it names one private project, its family's, whose rows
// its person, unlistedPerson, reads none of. A row of that project on a route whose project gate
// holds a write to what its caller reads is refused there as an id no row holds, 403 PROJECT_SCOPE,
// as the project-scoped class's write to a private project it does not name is. So the class wants
// what the project-scoped class wants, but where the case names the class's own want: a row of the
// private project on a route that reads it after the gate, and a rule its person decides.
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
			// The project gate holds the write before the body, the session and the authority
			// layers it wraps.
			return wantDenied("PROJECT_SCOPE")
		case want.reason == "INPUT_REFUSED",
			want.verdict == "denied" && (want.code == "PROJECT_SCOPE" || matrixBeforeTheTargets[want.code]):
			return want
		}
		return wantTargetWritable()
	}
	return each.want(class)
}

// matrixBeforeTheTargets are the codes of the layers and rules that refuse a write whatever row it
// names, before its targets are read, in judgeStep's order: the route's OAuth scopes
// (routeScopeRefusal) and a body value's (the authority gate), the session a token proves
// (sessionScopeRefusal), a create's scope, which it checks before it reads the body's project
// (refuseIssueCreateWithoutScope), and the deployment scope of a project's or a deploy's write.
var matrixBeforeTheTargets = map[string]bool{
	"OAUTH_SCOPE_REQUIRED": true, "ACTOR_SESSION_MISMATCH": true, "SESSION_SCOPE": true, "ISSUE_CREATE_SCOPE_REQUIRED": true,
	"PROJECT_SCOPE_DEPLOYMENT": true,
}

// matrixBodyBeforeTheTarget is the project-scoped-restricted class's want of a body whose call is
// refused by a rule of its handler that reads nothing, on a target the call reads only inside its
// handler: a row the class may write but not read, or a document its handler reads by its id.
// The handler runs that rule before it reads the target, so the check answers the refusal before
// the target's verdict too (judgeStep runs the route's judge on unreadTargetQueryer).
func matrixBodyBeforeTheTarget(code string) *matrixWant {
	return new(wantDenied(code))
}

// matrixRowsHiddenAtTheGate are the tools whose routes hold a write by a credential that names a
// project to the rows its caller reads, at the project gate (routeRow.HidesRow): a row of a
// project the caller may not read is refused there as an id no row holds. dispatch_result's
// retraction, a case that names no issue, is one too.
var matrixRowsHiddenAtTheGate = map[string]bool{
	"dispatch_edit_comment": true, "dispatch_delete_comment": true, "dispatch_resolve_comment": true,
	"dispatch_edit_message": true, "dispatch_delete_message": true, "dispatch_edit_ask": true, "dispatch_resolve_ask": true,
}

// matrixTargetHiddenAtTheGate is whether each's route names an ask by its id or creates a comment
// on an issue, which the hidden-target layer marks where the caller does not see that ask or issue
// (seenTargetRule); a comment on a document is no such write. The project gate then refuses a
// credential that names a project as for an id no row holds (hidesPathTarget), and the
// project-scoped-restricted class's person sees no ask or issue of its project.
func matrixTargetHiddenAtTheGate(each capabilityMatrixCase) bool {
	switch each.tool {
	case "dispatch_edit_ask", "dispatch_resolve_ask", "dispatch_follow", "dispatch_unfollow":
		return true
	case "dispatch_comment", "dispatch_suggest":
		return each.targets["issue"] != ""
	}
	return false
}

// matrixUnseenTarget is the project-scoped-unseen class's want of a private target on a route
// whose own check does not answer it as a missing one: the project gate lets the token through, as
// its list names the target's project (access.CredentialCovers), and the route then finds a row
// its person does not read.
var matrixUnseenTarget = wantTargetNotReadable()

// unseenCredentialClass is the project-scoped-unseen class on rigs: a broker token naming project,
// a private project, and acting for unlistedPerson, whom its access list does not name. The list
// covers the project (access.CredentialCovers), so the project gate lets the token through to a
// row of it, which its person still does not read. A named token names one project, so each
// family's class names the family's own.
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

// matrixRestrictedPerson is the project-scoped-restricted class's person, a restricted member.
const matrixRestrictedPerson = "matrix-restricted@example.com"

// restrictedCredentialClass is the project-scoped-restricted class on rigs: a broker token naming
// project, a public project, and acting for matrixRestrictedPerson, a restricted member whom its
// access list does not name. A restricted member sees only the projects that name it
// (accessrule.PersonSeesProjectSQL), so the person reads none of the project's rows, though the
// token's list covers it and the project gate lets it through (access.CredentialCovers).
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

// matrixWant is the verdict a case wants of one class's check: a verdict with its code and, for
// at-call, its reason, and a text its message holds; or, where gap is set, no step and one gap of
// that reason. status, where it is set, is the status an at-call step's call answers
// (wantRuleAtCallAnswering). writable is a target the class may write but not read
// (wantTargetWritable), whose call may answer anything.
type matrixWant struct {
	verdict, code, reason, gap, message string
	status                              int
	writable                            bool
}

func wantAllowed() matrixWant           { return matrixWant{verdict: "allowed"} }
func wantDenied(code string) matrixWant { return matrixWant{verdict: "denied", code: code} }
func wantRuleAtCall(code string) matrixWant {
	return matrixWant{verdict: "at-call", reason: "RULE_AT_CALL", code: code}
}
func wantTargetNotReadable() matrixWant {
	return matrixWant{verdict: "at-call", reason: "TARGET_NOT_READABLE"}
}

// wantTargetHidden is wantTargetNotReadable() whose call answers 404 alone: a route that refuses a
// caller who cannot read the row's project as it refuses a missing row, so neither a write that
// succeeds nor a refusal naming the row's author tells that caller the row exists.
func wantTargetHidden() matrixWant {
	want := wantTargetNotReadable()
	want.status = http.StatusNotFound
	return want
}

// wantTargetWritable is wantTargetNotReadable() of a target the class may write but not read: a
// public project's row, which a restricted member's token naming the project may write
// (access.CredentialCovers) though its person sees no project that does not list it. The call
// writes the row or meets the route's own rules on it, so its answer is held to nothing.
func wantTargetWritable() matrixWant {
	want := wantTargetNotReadable()
	want.writable = true
	return want
}
func wantGap(reason string) matrixWant { return matrixWant{gap: reason} }

// wantRuleAtCallAnswering is wantRuleAtCall(code) whose call answers status. The check cannot
// decide a rule at call, so an at-call step's call is held to nothing; but where the case's state
// decides the rule, as a row the call reads and no row holds does, the call's answer is known,
// and without it a step naming a code the call never answers there would pass.
func wantRuleAtCallAnswering(code string, status int) matrixWant {
	want := wantRuleAtCall(code)
	want.status = status
	return want
}

// matrixDelegatedAllowed is the delegated class's want of a text answer in brokerTestProject that
// the delegation admits.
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

// capabilityMatrixStates are a family's census states, by the name the census gives each rule
// (api.claimBlockedBy, api.server.readIssueCreate), declared as var _ = capabilityMatrixStates{...}
// and read from this package's test files by the census (internal/lint/capabilitycensus). A rule
// another family's routes run too takes an entry in each family's literal, each naming its own
// cases.
type capabilityMatrixStates map[string]capabilityMatrixState

// capabilityMatrixState is one rule's census state: the cases, "<tool>/<state>", whose state makes
// it refuse; or noFixture, why no fixture can produce its refusal; or noInput, the binding whose
// fixed body no planned step's inputs reach its branch from.
type capabilityMatrixState struct {
	cases     []string
	noFixture string
	noInput   string
}

// runCapabilityMatrix runs the cases of family, one subtest per tool and class.
func runCapabilityMatrix(t *testing.T, family string) {
	matrix, registered := capabilityMatrixFamilies[family]
	if !registered {
		t.Fatalf("no capability matrix family %s is registered", family)
	}
	fill := capabilityMatrixFixture(t)
	var tools []string
	for _, each := range matrix.cases {
		if !slices.Contains(tools, each.tool) {
			tools = append(tools, each.tool)
		}
	}
	for _, tool := range tools {
		t.Run(tool, func(t *testing.T) {
			t.Parallel()
			for _, name := range capabilityMatrixClasses {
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

// capabilityMatrixRig is one tool and class's twins, the classes on them, and the class asked as.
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

// run asks the check of one case, makes its call on the twin, and holds the two to the case's want.
func (rig capabilityMatrixRig) run(t *testing.T, each capabilityMatrixCase) {
	t.Helper()
	what := each.tool + " on " + each.state + " as " + rig.class.name
	want := matrixWantOf(each, rig.class)
	targets := maps.Clone(each.targets)
	for name, statement := range each.lookup {
		if targets == nil {
			targets = map[string]string{}
		}
		var id string
		if err := rig.check.database.Pool.QueryRow(t.Context(), statement).Scan(&id); err != nil {
			t.Fatalf("%s: look up the target %s: %v", what, name, err)
		}
		targets[name] = id
	}
	body := capabilityRequest(rig.class, each.tool, targets, each.policy)
	request := rig.class.request(t, http.MethodPost, capabilityChecksPath, body)
	trace := &capabilityTrace{}
	if each.traced {
		request = request.WithContext(context.WithValue(request.Context(), capabilityTraceKey{}, trace))
	}
	response := rig.check.serve(request)
	if response.Code != http.StatusOK {
		t.Errorf("%s: the check answered %d %s, want 200", what, response.Code, response.Body)
		return
	}
	answer := decodeBody[capabilityAnswerForTest](t, response)
	statements := trace.read()
	begun := checkBegins(statements)
	for index, statement := range statements {
		if (begun < 0 || index < begun) && callerResolutionWrite(statement.sql) {
			continue
		}
		if lower := strings.ToLower(statement.sql); strings.Contains(lower, "pg_advisory") || strings.Contains(lower, "owner_lock") {
			t.Errorf("%s: the check took a lock: %q", what, statement.sql)
		}
	}
	if want.gap != "" {
		if len(answer.Steps) != 0 || !slices.ContainsFunc(answer.Gaps, func(gap capabilityGapForTest) bool { return gap.Reason == want.gap }) {
			t.Errorf("%s: the check answered %+v, want %s and no step", what, answer, want)
		}
		return
	}
	if len(answer.Steps) != 1 {
		t.Errorf("%s: the check answered %+v, want one step %s", what, answer, want)
		return
	}
	step := answer.Steps[0]
	// policy.actor is no argument of a tool: the check moves it into the step's body, and the call
	// sends it in its body through added.
	arguments := callArguments(targets, each.policy)
	delete(arguments, "actor")
	maps.Copy(arguments, each.withheld)
	call := rig.makeCall(t, rig.class, each.tool, arguments, each.added)
	if step.Verdict != want.verdict || step.Code != want.code || step.Reason != want.reason || !strings.Contains(step.Message, want.message) {
		t.Errorf("%s: the step is %+v, want %s; its call answered %d %s", what, step, want, call.status, call.body)
		return
	}
	requireStepAsCall(t, what, step, call, want)
}

// requireStepAsCall holds step's verdict to its call's answer: allowed with a 2xx, denied with the
// call's refusal, code and message, and at-call TARGET_NOT_READABLE with the call's not-found. want
// is the matrix's want of the step; its zero value asks nothing more of an at-call step.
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
		// A target the caller cannot read is its call's not-found, or its success for a target the
		// class may write but not read; any other answer is a rule the call meets before it reads the
		// target, which the step must answer as the call does. A target the class may write but not
		// read (wantTargetWritable) meets the route's own rules too.
		succeeded := call.status >= http.StatusOK && call.status < http.StatusMultipleChoices
		if step.Reason == "TARGET_NOT_READABLE" && !want.writable && call.status != http.StatusNotFound && !succeeded {
			t.Errorf("%s: the step is at-call TARGET_NOT_READABLE, and its call answered %d %s", what, call.status, call.body)
		}
		// The step names the code its call is refused with, so a refusal whose body names one names
		// the step's.
		refused := call.status >= http.StatusBadRequest && call.status < http.StatusInternalServerError
		if want.status != 0 && (call.status != want.status || (refused && call.code != "" && step.Code != "" && call.code != step.Code)) {
			t.Errorf("%s: the step is at-call %s %s, and its call answered %d %s, want %d", what, step.Reason, step.Code, call.status, call.body, want.status)
		}
	}
}
