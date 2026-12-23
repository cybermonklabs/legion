package claim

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

// The six words Legion's own roles travel as (a role of the issue's plan travels as its name): the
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

// A claim token is the Envoy role the agent claims and the name every file of its pane is filed
// under, so it is the shipped roleToken (packages/contracts/src/legion-roles.ts) byte for byte — a token Envoy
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
// (IsBuiltin), and a role of a plan's shape (IsPlanRoleName). `acceptance`, the name of Legion's
// own step of acceptance, which the architect works, is of the grammar, so each test but IsBuiltin
// takes it: which names a plan defines is the plan's to say.
var roleNames = []struct {
	role                                      Role
	isRoleName, isRole, isBuiltin, isPlanRole bool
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

// An issue's plan (a plan_role block) or its repository's role file (.legion/roles/<role>.md)
// defines roles of its own, so a claim can be on a role outside Legion's six: a name
// of the role grammar, `^[a-z][a-z0-9-]{0,31}$`, but the controller's and the sub-owner's. Its
// token has the shape of every role token, and the agent after the issue's part, the role's name,
// may hold a "-" of its own. A token whose issue's part is not `legion-<project>-<issue
// project>-<number>`, each part of its own grammar, names no agent, whatever it ends in: one with
// three parts before its name, one whose issue's project is not lowercased, and one with no number.
func TestATokenOfARoleOutsideLegions(t *testing.T) {
	if token, err := NewToken("acme", "ACME-1", Role("checker")); err != nil || token != "legion-acme-acme-1-checker" {
		t.Errorf("NewToken(acme, ACME-1, checker) = %q, %v; want legion-acme-acme-1-checker", token, err)
	}
	for token, want := range map[Token]struct {
		issue string
		agent Agent
	}{
		"legion-acme-acme-1-checker":      {"legion-acme-acme-1", "checker"},
		"legion-acme-acme-1-code-checker": {"legion-acme-acme-1", "code-checker"},
		"legion-acme-acme-1-x-tester":     {"legion-acme-acme-1", "x-tester"},
		"legion-acme-acme-1-tester":       {"legion-acme-acme-1", Agent(RoleTester)},
	} {
		if issue, agent, ok := token.Cut(); !ok || issue != want.issue || agent != want.agent {
			t.Errorf("%s.Cut() = %q, %q, %t; want %q, %q, true", token, issue, agent, ok, want.issue, want.agent)
		}
	}
	for _, token := range []Token{
		"legion-acme-acme-1-controller", "legion-acme-acme-1-sub-owner", "legion-acme-acme-1-Checker",
		"legion-acme-acme-1", "legion-acme-acme-1-", "legion-LEGION-209-implementer",
		"legion-acme-ACME-1-tester", "legion-acme-acme-x-tester", "other-acme-acme-1-tester",
	} {
		if issue, agent, ok := token.Cut(); ok {
			t.Errorf("%s.Cut() = %q, %q; want no agent", token, issue, agent)
		}
		if slot, ok := token.Slot(); ok {
			t.Errorf("%s.Slot() = %q; want no slot", token, slot)
		}
	}
	if !Token("legion-acme-controller").IsController() {
		t.Errorf("legion-acme-controller.IsController() = false, want the controller")
	}
	for _, name := range roleNames {
		token, err := NewToken("acme", "ACME-1", name.role)
		if (err == nil) != name.isRole {
			t.Errorf("NewToken(acme, ACME-1, %q) = %q, %v; want a token %t", name.role, token, err, name.isRole)
		}
	}
}

func TestIsPlanRoleNameDistinguishesTheIssueClaimRoles(t *testing.T) {
	for _, name := range roleNames {
		if got := IsPlanRoleName(name.role); got != name.isPlanRole {
			t.Errorf("IsPlanRoleName(%q) = %t, want %t", name.role, got, name.isPlanRole)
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

// A token names the controller or an agent: the controller's token is the controller's, which Cut
// does not split, and a workflow token's agent is the name it ends in. A token that only looks like
// the controller's is neither.
func TestATokenNamesTheControllerOrItsAgent(t *testing.T) {
	t.Parallel()
	for token, want := range map[Token]Agent{
		"legion-legion-legion-208-tester":    "tester",
		"legion-legion-legion-208-architect": "architect",
	} {
		if _, agent, ok := token.Cut(); !ok || agent != want || token.IsController() {
			t.Errorf("%s names the agent %q (%t), controller %t; want the agent %q", token, agent, ok, token.IsController(), want)
		}
	}
	if !ControllerToken("legion").IsController() {
		t.Errorf("%s is not the controller's", ControllerToken("legion"))
	}
	for _, token := range []Token{"legion--controller", "legion-a-b-controller", "other-legion-controller", "legion-Legion-controller"} {
		if token.IsController() {
			t.Errorf("%s is the controller's, want none", token)
		}
	}
}

// A claim is one agent of an issue, and its token ends in the agent's name, which can be a name no
// role has (`implementer-2`). Cut gives that name whole, with the issue's part before it, and the
// token of a role is the token of the agent named for that role.
func TestATokenEndsInItsAgent(t *testing.T) {
	t.Parallel()
	token, err := AgentToken("legion", "INFRA-12", Agent("implementer"))
	if err != nil || token != "legion-legion-infra-12-implementer" {
		t.Fatalf("AgentToken = %q, %v", token, err)
	}
	issue, agent, ok := Token("legion-legion-infra-12-implementer-2").Cut()
	if !ok || issue != "legion-legion-infra-12" || agent != "implementer-2" {
		t.Fatalf("Cut = %q %q %v, want the issue part and implementer-2", issue, agent, ok)
	}
	same, _ := NewToken("legion", "INFRA-12", RoleTester)
	if byAgent, _ := AgentToken("legion", "INFRA-12", Agent(RoleTester)); same != byAgent {
		t.Fatalf("NewToken %q and AgentToken %q differ for a role", same, byAgent)
	}
	if _, agent, ok := ControllerToken("legion").Cut(); ok {
		t.Errorf("Cut of the controller's token = %q, want none: it names no issue", agent)
	}
}

// A claim's token names the Dispatch key of its issue whole, whatever its agent's name: the key's
// project, which the token lowercases, reads back upper-cased, and the token of an agent of any key
// gives that key again. The controller's token names no issue.
func TestATokenNamesTheKeyOfItsIssue(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"INFRA-12", "LEGION-208", "A2B-1"} {
		for _, agent := range []Agent{"implementer", "implementer-2", "security-reviewer"} {
			token, err := AgentToken("legion", key, agent)
			if err != nil {
				t.Fatal(err)
			}
			if got, ok := token.IssueKey(); !ok || got != key {
				t.Errorf("IssueKey of %s = %q, %v; want %s", token, got, ok, key)
			}
		}
	}
	if key, ok := ControllerToken("legion").IssueKey(); ok {
		t.Errorf("IssueKey of the controller's token = %q, want none: it names no issue", key)
	}
}

// A claim token gives back the project token it was built from, so the token of another claim of
// its issue can be built with NewToken's checks, and a token that names no agent of an issue gives
// none.
func TestATokenGivesItsProject(t *testing.T) {
	t.Parallel()
	for token, want := range map[Token]string{
		"legion-legion-infra-12-implementer-2": "legion",
		"legion-acme-acme-1-checker":           "acme",
	} {
		if project, ok := token.Project(); !ok || project != want {
			t.Errorf("%s.Project() = %q, %t; want %q", token, project, ok, want)
		}
	}
	for _, token := range []Token{ControllerToken("legion"), "legion-acme-acme-1-controller", "legion-acme-acme-1", ""} {
		if project, ok := token.Project(); ok {
			t.Errorf("%s.Project() = %q, want none: it names no agent of an issue", token, project)
		}
	}
}

// A claim token gives back the key of its issue, the key AgentToken built it from, and a token that
// names no agent of an issue gives none.
func TestATokenGivesItsIssue(t *testing.T) {
	t.Parallel()
	for token, want := range map[Token]string{
		"legion-legion-infra-12-implementer-2": "INFRA-12",
		"legion-acme-acme-1-checker":           "ACME-1",
		"legion-infra-infra-204-reviewer":      "INFRA-204",
	} {
		issue, ok := token.Issue()
		if !ok || issue != want {
			t.Errorf("%s.Issue() = %q, %t; want %q", token, issue, ok, want)
			continue
		}
		project, _ := token.Project()
		_, agent, _ := token.Cut()
		if built, err := AgentToken(project, issue, agent); err != nil || built != token {
			t.Errorf("AgentToken(%q, %q, %q) = %q, %v; want %s back", project, issue, agent, built, err, token)
		}
	}
	for _, token := range []Token{ControllerToken("legion"), "legion-acme-acme-1-controller", "legion-acme-acme-1", ""} {
		if issue, ok := token.Issue(); ok {
			t.Errorf("%s.Issue() = %q, want none: it names no agent of an issue", token, issue)
		}
	}
}

// The slot of a claim's process is the agent its token ends in, which can be no role, and the
// controller's name for the controller's token; a token that names neither has no slot.
func TestATokensSlotIsItsAgentOrTheControllers(t *testing.T) {
	t.Parallel()
	for token, want := range map[Token]Agent{
		"legion-legion-infra-12-implementer-2": "implementer-2",
		"legion-legion-infra-12-tester":        "tester",
		ControllerToken("legion"):              Agent(RoleController),
	} {
		if slot, ok := token.Slot(); !ok || slot != want {
			t.Errorf("%s.Slot() = %q, %t; want %q", token, slot, ok, want)
		}
	}
	for _, token := range []Token{"legion-legion-infra-12", "legion-legion-infra-12-Tester", "legion-legion-infra-12-controller", ""} {
		if slot, ok := token.Slot(); ok {
			t.Errorf("%s.Slot() = %q; want no slot", token, slot)
		}
	}
}

// A claim reads as its role alone where its token names the agent named for that role, and as
// "role (agent)" where the agent is another, so two agents of one role read apart; a token that
// names no agent of an issue reads as the role.
func TestATokensDisplayNameIsItsRoleAndAnyOtherAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		token Token
		role  Role
		want  string
	}{
		{"legion-legion-infra-12-implementer", RoleImplementer, "implementer"},
		{"legion-legion-infra-12-implementer-2", RoleImplementer, "implementer (implementer-2)"},
		{"legion-legion-infra-12-worker-a", RoleTester, "tester (worker-a)"},
		{"legion-legion-infra-12-implementer", RoleTester, "tester (implementer)"},
		{ControllerToken("legion"), RoleController, "controller"},
		{"legion-legion-infra-12", RoleReviewer, "reviewer"},
	} {
		if got := tc.token.DisplayName(tc.role); got != tc.want {
			t.Errorf("%s.DisplayName(%s) = %q, want %q", tc.token, tc.role, got, tc.want)
		}
	}
}

// NewToken is the token of a role's agent, and it still refuses a name that is no role: its callers
// read that refusal as "no claim of this key". A role an issue's plan or its repository's
// .legion/roles defines can be any name of the role grammar, an agent's name such as
// `implementer-2` among them. Both builders refuse reserved
// names. IsController recognises the controller's token without reading a role.
func TestNewTokenKeepsItsRefusalOfANameThatIsNoRole(t *testing.T) {
	t.Parallel()
	if token, err := NewToken("legion", "INFRA-12", RoleController); err == nil || err.Error() != `claim token: "controller" is not a role` {
		t.Errorf("NewToken(controller) = %q, %v; want the refusal of a name that is no role", token, err)
	}
	if token, err := AgentToken("legion", "INFRA-12", Agent(RoleController)); err == nil {
		t.Errorf("AgentToken(controller) = %q, want a refusal: the controller names no agent of an issue", token)
	}
	if token, err := AgentToken("legion", "INFRA-12", Agent("implementer-2")); err != nil || token != "legion-legion-infra-12-implementer-2" {
		t.Errorf("AgentToken(implementer-2) = %q, %v; want legion-legion-infra-12-implementer-2", token, err)
	}
	if !ControllerToken("legion").IsController() {
		t.Error("ControllerToken(legion).IsController() = false, want true")
	}
	if Token("legion-legion-infra-12-implementer").IsController() {
		t.Error("an issue's token IsController() = true, want false")
	}
}

// An agent's name has the role grammar: a lowercase letter, then at most 31
// lowercase letters, digits or dashes. AgentToken refuses any other name, and the issue and the
// project as NewToken does.
func TestAgentTokenRefusesANameOutsideTheAgentGrammar(t *testing.T) {
	t.Parallel()
	for _, testCase := range []struct {
		name, project, issue string
		agent                Agent
		wantFragment         string
	}{
		{"no name", "legion", "INFRA-12", "", `""`},
		{"a name that starts with a digit", "legion", "INFRA-12", "2-implementer", `"2-implementer"`},
		{"an uppercase name", "legion", "INFRA-12", "Implementer", `"Implementer"`},
		{"a name of 33 bytes", "legion", "INFRA-12", Agent("a" + strings.Repeat("b", 32)), `"a` + strings.Repeat("b", 32) + `"`},
		{"a lowercase issue key", "legion", "infra-12", "implementer", `"infra-12"`},
		{"a project that is not a token", "Legion", "INFRA-12", "implementer", `"Legion"`},
	} {
		t.Run(testCase.name, func(t *testing.T) {
			token, err := AgentToken(testCase.project, testCase.issue, testCase.agent)
			if err == nil {
				t.Fatalf("AgentToken = %q, want a refusal", token)
			}
			if !strings.Contains(err.Error(), testCase.wantFragment) {
				t.Errorf("the refusal does not name %s: %v", testCase.wantFragment, err)
			}
		})
	}
	if token, err := AgentToken("legion", "INFRA-12", Agent("a"+strings.Repeat("b", 31))); err != nil {
		t.Errorf("AgentToken of a name of 32 bytes = %q, %v; want it taken", token, err)
	}
}

func TestIssueAgentTokensRefuseEveryNameReservedForThePod(t *testing.T) {
	t.Parallel()
	for _, name := range PodNames {
		t.Run(string(name), func(t *testing.T) {
			if token, err := AgentToken("legion", "INFRA-12", Agent(name)); err == nil {
				t.Errorf("AgentToken(%q) = %q, want a refusal", name, token)
			}
			if _, agent, ok := Token("legion-legion-infra-12-" + name).Cut(); ok {
				t.Errorf("Cut of a token ending in %q names %q, want no agent", name, agent)
			}
		})
	}
}
