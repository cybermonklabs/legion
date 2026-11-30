package claim

//ci:reads packages/contracts/fixtures/project-tokens.json TestProjectTokenIsTheShippedSpelling

import (
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The six words Legion's own roles travel as (a role of the deployment travels as its name): the
// pane's `LEGION_ROLE`, the register response's `role`, the `workers` key in the state the plugin
// reads. A renamed word is a cross-language break, so the list is pinned here rather than left to
// the constant declarations.
func TestRoleConstantsAreTheWireWords(t *testing.T) {
	roles := []Role{RoleArchitect, RolePlanner, RoleImplementer, RoleTester, RoleReviewer, RoleMerger}
	want := []string{"architect", "planner", "implementer", "tester", "reviewer", "merger"}
	if len(roles) != len(want) {
		t.Fatalf("roles: got %d constants, want %d", len(roles), len(want))
	}
	for i, role := range roles {
		if string(role) != want[i] {
			t.Errorf("role %d: got %q, want %q", i, role, want[i])
		}
	}
}

// The register/ready/exit wire is exchanged with the Oh My Pi plugin and mirrored by
// `packages/contracts/src/legion-api.ts`, so every member name here is a contract with another
// language. Marshalling is what pins them: a renamed Go field silently changes the wire unless a
// test reads the bytes.
func TestWireMemberNames(t *testing.T) {
	for _, testCase := range []struct {
		name  string
		value any
		want  string
	}{
		{
			name: "register request",
			value: RegisterRequest{
				BootToken:      "boot-1",
				SessionID:      "ses_architect_208",
				OmpSessionFile: "/state/sessions/ses_architect_208.json",
				AgentID:        "agent-1",
				PluginContract: 1,
			},
			want: `{"bootToken":"boot-1","sessionId":"ses_architect_208",` +
				`"ompSessionFile":"/state/sessions/ses_architect_208.json","agentId":"agent-1",` +
				`"pluginContract":1}`,
		},
		{
			name: "register response",
			value: RegisterResponse{
				ClaimToken:   "legion-omp-LEGION-208-architect",
				Tree:         "LEGION-208",
				Issue:        "LEGION-208",
				Role:         RoleArchitect,
				Generation:   3,
				Secret:       "sec-1",
				PromptAgents: []string{"plan-gap-analyst", "scout"},
			},
			want: `{"claimToken":"legion-omp-LEGION-208-architect","tree":"LEGION-208",` +
				`"issue":"LEGION-208","role":"architect","generation":3,"secret":"sec-1",` +
				`"promptAgents":["plan-gap-analyst","scout"]}`,
		},
		{
			name: "register response with no prompt agents",
			value: RegisterResponse{
				ClaimToken:   "legion-omp-LEGION-208-merger",
				Tree:         "LEGION-208",
				Issue:        "LEGION-208",
				Role:         RoleMerger,
				Generation:   1,
				Secret:       "sec-3",
				PromptAgents: []string{},
			},
			want: `{"claimToken":"legion-omp-LEGION-208-merger","tree":"LEGION-208",` +
				`"issue":"LEGION-208","role":"merger","generation":1,"secret":"sec-3",` +
				`"promptAgents":[]}`,
		},
		{
			name: "ready request",
			value: ReadyRequest{
				ClaimToken: "legion-omp-LEGION-208-tester",
				SessionID:  "ses_tester_208",
				Secret:     "sec-2",
				Generation: 4,
			},
			want: `{"claimToken":"legion-omp-LEGION-208-tester","sessionId":"ses_tester_208",` +
				`"secret":"sec-2","generation":4}`,
		},
		{
			name: "ready request with a capability report",
			value: ReadyRequest{
				ClaimToken: "legion-omp-LEGION-208-tester",
				SessionID:  "ses_tester_208",
				Secret:     "sec-2",
				Generation: 4,
				Capabilities: &CapabilityReport{
					MeasuredAt: time.Date(2026, 10, 10, 2, 18, 59, 0, time.UTC),
					ElapsedMs:  1200,
					Rows: []CapabilityRow{
						{Name: "subagents", OK: true, Detail: "4 agents"},
						{Name: "web-search", OK: false, Detail: "web_search is not among the active tools"},
					},
				},
			},
			want: `{"claimToken":"legion-omp-LEGION-208-tester","sessionId":"ses_tester_208",` +
				`"secret":"sec-2","generation":4,"capabilities":{"measuredAt":"2026-10-10T02:18:59Z",` +
				`"elapsedMs":1200,"rows":[{"name":"subagents","ok":true,"detail":"4 agents"},` +
				`{"name":"web-search","ok":false,"detail":"web_search is not among the active tools"}]}}`,
		},
		{
			name: "exit request",
			value: ExitRequest{
				ClaimToken: "legion-omp-LEGION-208-tester",
				SessionID:  "ses_tester_208",
				Secret:     "sec-2",
				Generation: 4,
				Reason:     "phase complete",
			},
			want: `{"claimToken":"legion-omp-LEGION-208-tester","sessionId":"ses_tester_208",` +
				`"secret":"sec-2","generation":4,"reason":"phase complete"}`,
		},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			encoded, err := json.Marshal(testCase.value)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			if string(encoded) != testCase.want {
				t.Fatalf("wire shape\n got: %s\nwant: %s", encoded, testCase.want)
			}
		})
	}
}

// A refusal read back off the wire is the same value the route answered: the plugin decides
// whether to exit from the status, and an operator reads the sentence.
func TestRefusalsCarryTheStatusAndSentenceTheRoutesAnswer(t *testing.T) {
	for _, testCase := range []struct {
		name        string
		refusal     Refusal
		wantStatus  int
		wantMessage string
	}{
		{"invalid boot token", InvalidBootToken, http.StatusForbidden, "Invalid boot token"},
		{"stale generation", StaleGeneration, http.StatusConflict, "Stale generation"},
		{
			name:        "same agent refusal",
			refusal:     SameAgentRefusal,
			wantStatus:  http.StatusConflict,
			wantMessage: "Worker respawn must resume the same agent session",
		},
		{"invalid secret", InvalidSecret, http.StatusForbidden, "Invalid session secret"},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			if testCase.refusal.Status != testCase.wantStatus {
				t.Errorf("status: got %d, want %d", testCase.refusal.Status, testCase.wantStatus)
			}
			if testCase.refusal.Error() != testCase.wantMessage {
				t.Errorf("message: got %q, want %q", testCase.refusal.Error(), testCase.wantMessage)
			}
			encoded, err := json.Marshal(testCase.refusal)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			want := `{"error":"` + testCase.wantMessage + `"}`
			if string(encoded) != want {
				t.Fatalf("body\n got: %s\nwant: %s", encoded, want)
			}
		})
	}
}

// A handler wraps a refusal with the context of the request it refused; the caller still has to
// be able to ask which refusal it was, because the status it answers depends on it.
func TestAWrappedRefusalIsStillIdentifiable(t *testing.T) {
	wrapped := errors.Join(errors.New("register LEGION-208/tester"), SameAgentRefusal)
	if !errors.Is(wrapped, SameAgentRefusal) {
		t.Fatalf("errors.Is(wrapped, SameAgentRefusal): got false, want true")
	}
	if errors.Is(wrapped, StaleGeneration) {
		t.Fatalf("errors.Is(wrapped, StaleGeneration): got true, want false")
	}
}

// The project word every token and the private tmux server carry is the shipped daemon's
// (`legionProjectToken`, packages/contracts/src/legion-roles.ts): the operator's `project`
// lowercased, with everything outside [a-z0-9] dropped, so `sjawhar/legion` and `LEGION` name the
// same server either daemon would. Both read packages/contracts/fixtures/project-tokens.json, so the
// plugin, which compares its LEGION_PROJECT with the project this daemon reports, agrees with both.
func TestProjectTokenIsTheShippedSpelling(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "project-tokens.json"))
	if err != nil {
		t.Fatalf("read the project-token fixture: %v", err)
	}
	var fixture struct {
		Tokens  map[string]string `json:"tokens"`
		Refused []string          `json:"refused"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the project-token fixture: %v", err)
	}
	for project, want := range fixture.Tokens {
		got, err := ProjectToken(project)
		if err != nil || got != want {
			t.Errorf("ProjectToken(%q) = %q, %v; want %q", project, got, err, want)
		}
	}
	for _, project := range fixture.Refused {
		if _, err := ProjectToken(project); err == nil || !strings.Contains(err.Error(), "project") {
			t.Errorf("ProjectToken(%q) = %v, want a refusal naming project", project, err)
		}
	}
}

// An outbox key belongs to the project its part before the first `-` names, the whole key where it
// has none (KeyOfProject), read with either spelling of the project: the Dispatch key or the
// claim token's. A key of another project is not the project's, and neither is one whose project
// merely starts or ends with the same letters.
func TestKeyOfProjectAnswersNoForAKeyOfAnotherProject(t *testing.T) {
	for _, c := range []struct {
		project, key string
		want         bool
	}{
		{"LEGION", "LEGION-208", true},
		{"legion", "LEGION-208", true},
		{"LEGION", "LEGION", true},
		{"legion", "LEGION", true},
		{"LEGION", "OTHERPROJECT-9", false},
		{"legion", "OTHERPROJECT-9", false},
		{"LEGION", "OTHERPROJECT", false},
		{"LEGION", "LEGIONX-1", false},
		{"LEGION", "XLEGION-1", false},
		{"LEGION", "LEG-1", false},
		{"LEGION", "", false},
	} {
		if got := KeyOfProject(c.project, c.key); got != c.want {
			t.Errorf("KeyOfProject(%q, %q) = %t, want %t", c.project, c.key, got, c.want)
		}
	}
}

// A daemon's own Dispatch project takes exactly the keys whose project (KeyProject) is that project,
// compared as written, unlike KeyOfProject, and a daemon given no project takes every key
// (KeyOfOwnProject).
func TestKeyOfOwnProjectTakesEveryKeyOnlyWithNoProject(t *testing.T) {
	for _, c := range []struct {
		project, key string
		want         bool
	}{
		{"LEGION", "LEGION-208", true},
		{"LEGION", "OTHER-12", false},
		{"LEGION", "LEGIONX-1", false},
		{"legion", "LEGION-208", false},
		{"", "LEGION-208", true},
		{"", "OTHER-12", true},
	} {
		if got := KeyOfOwnProject(c.project, c.key); got != c.want {
			t.Errorf("KeyOfOwnProject(%q, %q) = %t, want %t", c.project, c.key, got, c.want)
		}
	}
}

// A claim token is the Envoy role the agent claims and the name every file of its pane is filed
// under, so it is the shipped roleToken byte for byte (legion-roles.ts:48-55) — a token Envoy
// would refuse, or one the TypeScript plugin would spell differently, is a role nobody reaches.
func TestNewTokenIsTheShippedRoleToken(t *testing.T) {
	got, err := NewToken("legion", "LEGION-208", RoleTester)
	if err != nil || got != "legion-legion-legion-208-tester" {
		t.Fatalf("NewToken = %q, %v; want legion-legion-legion-208-tester", got, err)
	}
	for _, testCase := range []struct {
		name, project, issue string
		role                 Role
		wantFragment         string
	}{
		{"a lowercase issue key", "legion", "legion-208", RoleTester, `"legion-208"`},
		{"an issue key with no number", "legion", "LEGION", RoleTester, `"LEGION"`},
		{"a role outside the grammar", "legion", "LEGION-208", Role("Operator"), `"Operator"`},
		{"a project that is not a token", "Legion", "LEGION-208", RoleTester, `"Legion"`},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			token, err := NewToken(testCase.project, testCase.issue, testCase.role)
			if err == nil {
				t.Fatalf("NewToken = %q, want a refusal", token)
			}
			if !strings.Contains(err.Error(), testCase.wantFragment) {
				t.Errorf("the refusal does not name %s: %v", testCase.wantFragment, err)
			}
		})
	}
}

// roleNames is every name the tests of a role read, each with the answer of each test written out:
// the role grammar (IsRoleName), a role a claim of an issue can be on (IsRole), one of Legion's six
// (IsBuiltin), and a role of the deployment's shape (IsDeploymentRole). `acceptance`, the name of
// Legion's own step of acceptance, which the architect works, is of the grammar, so each test but
// IsBuiltin takes it: which names a deployment defines is its settings' to say.
var roleNames = []struct {
	role                                        Role
	isRoleName, isRole, isBuiltin, isDeployment bool
}{
	{RoleArchitect, true, true, true, false},
	{RolePlanner, true, true, true, false},
	{RoleImplementer, true, true, true, false},
	{RoleTester, true, true, true, false},
	{RoleReviewer, true, true, true, false},
	{RoleMerger, true, true, true, false},
	{"checker", true, true, false, true},
	{"code-checker", true, true, false, true},
	{"c", true, true, false, true},
	{Role("c" + strings.Repeat("x", 31)), true, true, false, true},
	{"acceptance", true, true, false, true},
	{RoleController, true, false, false, false},
	{RoleSubOwner, true, false, false, false},
	{"", false, false, false, false},
	{"Checker", false, false, false, false},
	{"1checker", false, false, false, false},
	{"-checker", false, false, false, false},
	{"a::b", false, false, false, false},
	{"code_checker", false, false, false, false},
	{Role("c" + strings.Repeat("x", 32)), false, false, false, false},
}

// A deployment defines roles of its own, so a claim can be on a role outside Legion's six: a name
// of the role grammar, `^[a-z][a-z0-9-]{0,31}$`, but the controller's and the sub-owner's. Its
// token has the shape of every role token, and the role after the issue's part may hold a "-" of
// its own. A token whose issue's part is not `legion-<project>-<issue project>-<number>`, each
// part of its own grammar, names no role, whatever it ends in: one with three parts before its
// role, one whose issue's project is not lowercased, and one with no number.
func TestATokenOfADeploymentRole(t *testing.T) {
	if token, err := NewToken("acme", "ACME-1", Role("checker")); err != nil || token != "legion-acme-acme-1-checker" {
		t.Errorf("NewToken(acme, ACME-1, checker) = %q, %v; want legion-acme-acme-1-checker", token, err)
	}
	for token, want := range map[Token]struct {
		issue string
		role  Role
	}{
		"legion-acme-acme-1-checker":      {"legion-acme-acme-1", "checker"},
		"legion-acme-acme-1-code-checker": {"legion-acme-acme-1", "code-checker"},
		"legion-acme-acme-1-x-tester":     {"legion-acme-acme-1", "x-tester"},
		"legion-acme-acme-1-tester":       {"legion-acme-acme-1", RoleTester},
	} {
		if issue, role, ok := token.Cut(); !ok || issue != want.issue || role != want.role {
			t.Errorf("%s.Cut() = %q, %q, %t; want %q, %q, true", token, issue, role, ok, want.issue, want.role)
		}
		if role, ok := token.Role(); !ok || role != want.role {
			t.Errorf("%s.Role() = %q, %t; want %q", token, role, ok, want.role)
		}
	}
	for _, token := range []Token{
		"legion-acme-acme-1-controller", "legion-acme-acme-1-sub-owner", "legion-acme-acme-1-Checker",
		"legion-acme-acme-1", "legion-acme-acme-1-", "legion-LEGION-209-implementer",
		"legion-acme-ACME-1-tester", "legion-acme-acme-x-tester", "other-acme-acme-1-tester",
	} {
		if issue, role, ok := token.Cut(); ok {
			t.Errorf("%s.Cut() = %q, %q; want no role", token, issue, role)
		}
		if role, ok := token.Role(); ok {
			t.Errorf("%s.Role() = %q; want no role", token, role)
		}
	}
	if role, ok := Token("legion-acme-controller").Role(); !ok || role != RoleController {
		t.Errorf("legion-acme-controller.Role() = %q, %t; want the controller", role, ok)
	}
	for _, name := range roleNames {
		token, err := NewToken("acme", "ACME-1", name.role)
		if (err == nil) != name.isRole {
			t.Errorf("NewToken(acme, ACME-1, %q) = %q, %v; want a token %t", name.role, token, err, name.isRole)
		}
	}
}

func TestIsDeploymentRoleDistinguishesTheIssueClaimRoles(t *testing.T) {
	for _, name := range roleNames {
		if got := IsDeploymentRole(name.role); got != name.isDeployment {
			t.Errorf("IsDeploymentRole(%q) = %t, want %t", name.role, got, name.isDeployment)
		}
	}
}

// A claim can be on one of Legion's six or on any name of the role grammar but the controller's
// and the sub-owner's; IsBuiltin takes the six alone, and IsRoleName the whole grammar.
func TestARoleIsLegionsOrANameOfTheRoleGrammar(t *testing.T) {
	for _, name := range roleNames {
		if got := IsRoleName(string(name.role)); got != name.isRoleName {
			t.Errorf("IsRoleName(%q) = %t, want %t", name.role, got, name.isRoleName)
		}
		if got := IsRole(name.role); got != name.isRole {
			t.Errorf("IsRole(%q) = %t, want %t", name.role, got, name.isRole)
		}
		if got := IsBuiltin(name.role); got != name.isBuiltin {
			t.Errorf("IsBuiltin(%q) = %t, want %t", name.role, got, name.isBuiltin)
		}
	}
}

// The project controller's claim, which the daemon launches under `controller: daemon`, is on the
// role `controller`: the word the operator's controller already registers as and its pane is told
// as LEGION_ROLE. It is no workflow role — it holds no issue — so IsRole refuses it, no NewToken
// builds a token of it on an issue, and its one token is ControllerToken.
func TestTheControllerRoleIsTheControllersOwnAndNoWorkflowRole(t *testing.T) {
	if RoleController != "controller" {
		t.Fatalf("RoleController = %q, want the wire word controller", RoleController)
	}
	if IsRole(RoleController) {
		t.Fatal("IsRole(RoleController) = true; the controller holds no issue, so it is no workflow role")
	}
	if token, err := NewToken("legion", "LEGION-208", RoleController); err == nil {
		t.Fatalf("NewToken on an issue as the controller = %q, want a refusal", token)
	}
	if !IsController(RoleController, "", "") {
		t.Fatal("IsController(controller, no issue, no tree) = false, want true")
	}
	for _, place := range []struct{ issue, tree string }{{"LEGION-208", ""}, {"", "LEGION-208"}, {"LEGION-208", "LEGION-208"}} {
		if IsController(RoleController, place.issue, place.tree) {
			t.Errorf("IsController(controller, %q, %q) = true; the controller's claim is on no issue", place.issue, place.tree)
		}
	}
	if IsController(RoleArchitect, "", "") {
		t.Error("IsController(architect, no issue, no tree) = true, want false")
	}
}

// The sub-owner of a task writes the task's parts on the role `sub-owner`. It is none of Roles, so
// no pod's role list holds it, IsRole refuses it, and no NewToken builds a token of it.
func TestTheSubOwnerRoleIsNoneOfRoles(t *testing.T) {
	if RoleSubOwner != "sub-owner" {
		t.Fatalf("RoleSubOwner = %q, want the wire word sub-owner", RoleSubOwner)
	}
	if IsRole(RoleSubOwner) {
		t.Errorf("IsRole(RoleSubOwner) = true; Roles = %q, want none of them sub-owner", Roles)
	}
	if token, err := NewToken("legion", "LEGION-208", RoleSubOwner); err == nil {
		t.Errorf("NewToken on an issue as the sub-owner = %q, want a refusal", token)
	}
}

// A token names its role: a workflow role's token the role it ends in, and the controller's token
// the controller, which Cut does not split. Anything else names no role, a token that only looks
// like the controller's included.
func TestATokenNamesItsRoleTheControllersIncluded(t *testing.T) {
	for token, want := range map[Token]Role{
		"legion-legion-legion-208-tester":    RoleTester,
		"legion-legion-legion-208-architect": RoleArchitect,
		ControllerToken("legion"):            RoleController,
	} {
		if role, ok := token.Role(); !ok || role != want {
			t.Errorf("%s.Role() = %q, %t; want %q", token, role, ok, want)
		}
	}
	for _, token := range []Token{"legion-legion-legion-208", "legion--controller", "legion-a-b-controller", "other-legion-controller", "legion-Legion-controller"} {
		if role, ok := token.Role(); ok {
			t.Errorf("%s.Role() = %q, want none", token, role)
		}
	}
}
