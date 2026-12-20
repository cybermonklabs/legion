package plan

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// oneTask is a plan of one task, id, whose block names steps in the grammar of ParseSteps; the
// empty steps are a block with no `steps` at all.
func oneTask(id, steps string) Plan {
	parsed, err := ParseSteps(steps)
	if err != nil {
		panic("oneTask(" + id + ", " + steps + "): " + err.Error())
	}
	return Plan{Tasks: []Task{{ID: id, Steps: parsed}}}
}

// A step is a role or a role and a key, each matching [a-z][a-z0-9-]*, with one space between
// two steps. A word with an upper-case letter, a second colon or an empty key is refused, so a
// plan that Legion takes names each role and each key in one spelling.
func TestParseSteps(t *testing.T) {
	got, err := ParseSteps("implementer:cd reviewer:r")
	if err != nil {
		t.Fatalf("ParseSteps: %v", err)
	}
	want := []Step{{Role: "implementer", Key: "cd"}, {Role: "reviewer", Key: "r"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseSteps = %+v, want %+v", got, want)
	}
	if got, err := ParseSteps("planner tester"); err != nil || !reflect.DeepEqual(got, []Step{{Role: "planner"}, {Role: "tester"}}) {
		t.Fatalf("ParseSteps(planner tester) = %+v, %v", got, err)
	}
	if got, err := ParseSteps(""); err != nil || len(got) != 0 {
		t.Fatalf("ParseSteps of no word = %+v, %v, want no step", got, err)
	}
	for _, refused := range []string{"Implementer", "a::b", "implementer:", ":cd", "implementer 9tester", "implementer:cd:e"} {
		if got, err := ParseSteps(refused); err == nil {
			t.Errorf("ParseSteps(%q) = %+v, want a refusal", refused, got)
		} else if !strings.Contains(err.Error(), "[a-z][a-z0-9-]*") {
			t.Errorf("ParseSteps(%q) refusal %q names no grammar", refused, err)
		}
	}
}

// Each step has one agent. The steps of one key are one agent, in any task; a step with no key is
// an agent of that step alone, the same at each return to it; and the key owner is the owner of
// the task. The fault: a keyed step given a fresh agent, so implementer:a and tester:a run in two
// sessions.
func TestStepsOfOneKeyHaveOneAgent(t *testing.T) {
	t.Parallel()
	steps, err := ParseSteps("implementer:a tester:a reviewer acceptance:owner")
	if err != nil {
		t.Fatal(err)
	}
	got := make([]Agent, len(steps))
	for i, s := range steps {
		got[i] = AgentOf("t", i+1, s)
	}
	if got[0] != got[1] {
		t.Errorf("implementer:a and tester:a: agents %+v and %+v, want one", got[0], got[1])
	}
	if other := AgentOf("u", 2, Step{Role: "reviewer", Key: "a"}); other != got[0] {
		t.Errorf("reviewer:a of task u: agent %+v, want %+v, the agent of the key a in task t", other, got[0])
	}
	if got[2] == got[0] || got[2] != (Agent{Task: "t", Place: 3}) {
		t.Errorf("reviewer: agent %+v, want a fresh agent of step 3", got[2])
	}
	if again := AgentOf("t", 3, steps[2]); again != got[2] {
		t.Errorf("reviewer again: agent %+v, want %+v, the agent it had", again, got[2])
	}
	if !got[3].Owner() || got[0].Owner() || got[2].Owner() {
		t.Errorf("owner: %v, %v and %v, want only acceptance:owner", got[3].Owner(), got[0].Owner(), got[2].Owner())
	}
}

// An agent's ID is the string a start names it by and a claim records the agent of its session by
// (AgentID), in the form claims.session_agent's fill writes it: `key:<key>` for the agent of a key
// in any task, `step:<place>:<task>` for the agent of a step with no key. Two agents are one
// exactly when their IDs are equal: the steps of one key, and a return to a step with no key, give
// one ID, and another step, another task or a key give another, even where a task's id holds a
// colon and a digit. The fault: two agents read as one, so the second resumed the first's session.
func TestAnAgentsIDIsOneExactlyForOneAgent(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		agent Agent
		want  AgentID
	}{
		{AgentOf("t", 1, Step{Role: "implementer", Key: "a"}), "key:a"},
		{AgentOf("u", 3, Step{Role: "tester", Key: "a"}), "key:a"},
		{AgentOf("t", 2, Step{Role: "reviewer"}), "step:2:t"},
		{AgentOf("t", 2, Step{Role: "implementer"}), "step:2:t"},
	} {
		if got := tc.agent.ID(); got != tc.want {
			t.Errorf("the ID of %+v = %q, want %q", tc.agent, got, tc.want)
		}
	}
	agents := []Agent{{Key: "a"}, {Key: "b"}, {Task: "t", Place: 1}, {Task: "t", Place: 12}, {Task: "2:t", Place: 1},
		{Task: "t", Place: 21}, {Task: "1:t", Place: 2}, {Task: "u", Place: 1}}
	for i, a := range agents {
		for j, b := range agents {
			if same := a.ID() == b.ID(); same != (i == j) {
				t.Errorf("%+v and %+v have IDs %q and %q: one = %t, want %t", a, b, a.ID(), b.ID(), same, i == j)
			}
		}
	}
}

// The default steps walk today's serial line: the five steps' phases in order, the tester before
// the reviewer, then Legion's own retro and merge.
func TestLineOfTheDefaultStepsIsTodaysOrder(t *testing.T) {
	if got := Line(DefaultSteps(), true); !reflect.DeepEqual(got, phase.Order) {
		t.Fatalf("Line(default steps) = %v, want %v", got, phase.Order)
	}
	steps, _ := ParseSteps("implementer reviewer")
	want := []phase.Phase{phase.Implementing, phase.Reviewing, phase.Retro, phase.Merging}
	if got := Line(steps, true); !reflect.DeepEqual(got, want) {
		t.Fatalf("Line(implementer reviewer) = %v, want %v", got, want)
	}
}

// The work of an issue merges once, at the end of the task no task needs, so only the task that
// merges walks Legion's retro and merge after its steps: a task another task needs ends at its
// last step. The fault it catches is a task that does not merge running a retro and a merge of its
// own (its control: Line appending them whatever merges says).
func TestALineOfATaskThatDoesNotMergeEndsAtItsLastStep(t *testing.T) {
	steps, _ := ParseSteps("implementer reviewer")
	if got, want := Line(steps, false), []phase.Phase{phase.Implementing, phase.Reviewing}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Line(implementer reviewer, does not merge) = %v, want %v", got, want)
	}
	if got, want := Line(steps, true), []phase.Phase{phase.Implementing, phase.Reviewing, phase.Retro, phase.Merging}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Line(implementer reviewer, merges) = %v, want %v", got, want)
	}
}

// Each of Legion's own roles of a step is one of five, with the type of work it does and the phase
// it runs as, on Oh My Pi.
func TestBuiltinRolesAreLegionsFiveStepRoles(t *testing.T) {
	want := map[string]RoleDef{
		"planner":     {Name: "planner", Type: TypePlanning, Phase: phase.Planning, Backend: "omp"},
		"implementer": {Name: "implementer", Type: TypeImplementation, Phase: phase.Implementing, Backend: "omp"},
		"tester":      {Name: "tester", Type: TypeTesting, Phase: phase.Testing, Backend: "omp"},
		"reviewer":    {Name: "reviewer", Type: TypeReview, Phase: phase.Reviewing, Backend: "omp"},
		"acceptance":  {Name: "acceptance", Type: TypeReview, Phase: phase.Accepting, Backend: "omp"},
	}
	roles := BuiltinRoles()
	if !reflect.DeepEqual(roles, want) {
		t.Fatalf("BuiltinRoles = %+v, want %+v", roles, want)
	}
	delete(roles, "planner")
	if _, ok := BuiltinRoles()["planner"]; !ok {
		t.Fatal("a caller that changed one answer of BuiltinRoles changed the next")
	}
}

// How a step runs is decided by its role alone: each of Legion's five roles of a step runs as its
// own phase, and every other role, a role of the deployment or of the plan, runs as the phase
// step, in the line too. No type is read, so a role of the deployment whose type is review still
// runs as step.
func TestHowAStepRunsIsItsRolesAndNeverItsType(t *testing.T) {
	for role, want := range map[string]phase.Phase{
		"planner": phase.Planning, "implementer": phase.Implementing, "tester": phase.Testing,
		"reviewer": phase.Reviewing, "acceptance": phase.Accepting,
		"checker": phase.Step, "linter": phase.Step, "owner": phase.Step,
	} {
		if got := RunsAs(role); got != want {
			t.Errorf("RunsAs(%q) = %q, want %q", role, got, want)
		}
	}
	steps, _ := ParseSteps("implementer checker reviewer")
	want := []phase.Phase{phase.Implementing, phase.Step, phase.Reviewing, phase.Retro, phase.Merging}
	if got := Line(steps, true); !reflect.DeepEqual(got, want) {
		t.Fatalf("Line(implementer checker reviewer) = %v, want %v", got, want)
	}
	steps, _ = ParseSteps("implementer checker linter")
	want = []phase.Phase{phase.Implementing, phase.Step, phase.Step, phase.Retro, phase.Merging}
	if got := Line(steps, true); !reflect.DeepEqual(got, want) {
		t.Fatalf("Line(implementer checker linter) = %v, want %v", got, want)
	}
}

// INFRA-6532, a plan contract the progress proof reads: a step that runs as implementing is of the
// type implementation, so the adapter marks it as implementing (corerun/workflowcore/line.go's
// lineSteps). Only the implementer runs as implementing (RunsAs reads the role's name alone), and
// Legion's implementer is of the type implementation. The type a stored step carries is RolesOf's
// over Legion's roles, the builtin type (TestRolesOfIsLegionsRolesThenThePlansThenTheDeployments), and
// no deployment or plan may take the implementer's name: config's readRoles refuses it
// (config/roles.go:132, TestTheDeploymentListsItsModelsAndHarnesses) and Validate refuses it as a
// plan's role (plan/validate.go:493, TestValidateRefusesARoleThePlanCannotRun). So a task with no
// implementer stands at no implementing step.
func TestAnImplementingStepIsAnImplementation(t *testing.T) {
	implementing := 0
	for _, def := range BuiltinRolesInOrder() {
		if RunsAs(def.Name) != phase.Implementing {
			continue
		}
		implementing++
		if def.Type != TypeImplementation {
			t.Errorf("Legion's role %q runs as implementing with type %q, want %q", def.Name, def.Type, TypeImplementation)
		}
	}
	if implementing != 1 {
		t.Errorf("%d of Legion's roles run as implementing, want 1, the implementer", implementing)
	}
	// The check that only the implementer's name runs as implementing: a role of the deployment or of
	// the plan, whatever its type, a name that begins as the implementer's among them, runs as step.
	for _, role := range []string{"coder", "checker", "implementer-2"} {
		if got := RunsAs(role); got == phase.Implementing {
			t.Errorf("RunsAs(%q) = %q, want a phase other than implementing", role, got)
		}
	}
	// Control: the reading that check makes tells phases apart: the implementer's name runs as
	// implementing and the tester's as testing, so a RunsAs that answered one phase for every name
	// would fail here, not pass the check unseen.
	if implementer, tester := RunsAs("implementer"), RunsAs("tester"); implementer != phase.Implementing || tester != phase.Testing {
		t.Errorf("control: RunsAs(implementer) = %q and RunsAs(tester) = %q; want implementing and testing", implementer, tester)
	}
}

// A deployment defines the roles its table holds and no other: Legion's own step roles, and a
// role its settings add beside them. A name the table does not hold is defined by none, and
// neither is a role of Legion's that no step names.
func TestADeploymentDefinesTheRolesOfItsTable(t *testing.T) {
	builtin := Deployment{Roles: BuiltinRoles()}
	checker := Deployment{Roles: BuiltinRoles()}
	checker.Roles["checker"] = RoleDef{Name: "checker", Type: TypeTesting}
	for _, tc := range []struct {
		name string
		d    Deployment
		role string
		want bool
	}{
		{"Legion's implementer", builtin, "implementer", true},
		{"Legion's acceptance", builtin, "acceptance", true},
		{"a checker no setting defines", builtin, "checker", false},
		{"the architect, no step's role", builtin, "architect", false},
		{"no name", builtin, "", false},
		{"a checker the settings define", checker, "checker", true},
		{"Legion's tester beside the checker", checker, "tester", true},
		{"a linter beside the checker", checker, "linter", false},
		{"a tester of no table", Deployment{}, "tester", false},
	} {
		if got := tc.d.Defines(tc.role); got != tc.want {
			t.Errorf("%s: Defines(%q) = %t, want %t", tc.name, tc.role, got, tc.want)
		}
	}
}

// CommitsInPhase is false for the reviewer, for any review role the deployment defines, and for
// the project controller; it is true for every role that commits to the issue's shared working
// copy in its phase: planner, implementer, tester, merger, architect, and any non-review role the
// deployment defines.
func TestCommitsInPhaseForBuiltinAndDeploymentRoles(t *testing.T) {
	custom := Deployment{Roles: BuiltinRoles()}
	custom.Roles["security-reviewer"] = RoleDef{Name: "security-reviewer", Type: TypeReview}
	custom.Roles["checker"] = RoleDef{Name: "checker", Type: TypeTesting}
	custom.Roles["coder"] = RoleDef{Name: "coder", Type: TypeImplementation}
	for _, tc := range []struct {
		name string
		d    Deployment
		role claim.Role
		want bool
	}{
		{"planner", Deployment{Roles: BuiltinRoles()}, claim.RolePlanner, true},
		{"implementer", Deployment{Roles: BuiltinRoles()}, claim.RoleImplementer, true},
		{"tester", Deployment{Roles: BuiltinRoles()}, claim.RoleTester, true},
		{"reviewer", Deployment{Roles: BuiltinRoles()}, claim.RoleReviewer, false},
		{"merger", Deployment{Roles: BuiltinRoles()}, claim.RoleMerger, true},
		{"architect", Deployment{Roles: BuiltinRoles()}, claim.RoleArchitect, true},
		{"controller", Deployment{Roles: BuiltinRoles()}, claim.RoleController, false},
		{"deployment review role", custom, "security-reviewer", false},
		{"deployment testing role", custom, "checker", true},
		{"deployment implementation role", custom, "coder", true},
		{"reviewer on zero Deployment", Deployment{}, claim.RoleReviewer, false},
		{"tester on zero Deployment", Deployment{}, claim.RoleTester, true},
	} {
		if got := tc.d.CommitsInPhase(tc.role, nil); got != tc.want {
			t.Errorf("%s: CommitsInPhase(%q) = %t, want %t", tc.name, tc.role, got, tc.want)
		}
	}
}

// A role the issue's plan defines commits in its phase by the plan's type, as a role of the
// deployment does by its own: a plan's role of type review commits nothing, is a review worker and
// is read so on its issue alone (RoleCommits), and a plan's role of any other type commits. Where
// the plan and the deployment define one name, the plan's type decides, both ways. A plan names no
// role of Legion's, so a role of the plan of a Legion name is not read. A read of the plan that
// fails is the reading's error, with no answer, and a nil RoleCommits reads the built-in roles.
func TestAPlanRoleCommitsInItsPhaseByThePlansType(t *testing.T) {
	deployment := Deployment{Roles: BuiltinRoles()}
	deployment.Roles["critic"] = RoleDef{Name: "critic", Type: TypeTesting}
	deployment.Roles["auditor"] = RoleDef{Name: "auditor", Type: TypeReview}
	review, testing := &PlanRole{Name: "critic", Type: TypeReview}, &PlanRole{Name: "critic", Type: TypeTesting}
	for _, tc := range []struct {
		name    string
		d       Deployment
		role    claim.Role
		planned *PlanRole
		want    bool
	}{
		{"a plan-only review role", Deployment{Roles: BuiltinRoles()}, "critic", review, false},
		{"a plan-only testing role", Deployment{Roles: BuiltinRoles()}, "critic", testing, true},
		{"a plan review role over a deployment testing role", deployment, "critic", review, false},
		{"a plan testing role over a deployment review role", deployment, "auditor", &PlanRole{Name: "auditor", Type: TypeTesting}, true},
		{"a plan implementation role over a deployment review role", deployment, "auditor", &PlanRole{Name: "auditor", Type: TypeImplementation}, true},
		{"the deployment's review role with no plan role", deployment, "auditor", nil, false},
		{"a plan role named reviewer", Deployment{Roles: BuiltinRoles()}, claim.RoleReviewer, &PlanRole{Name: "reviewer", Type: TypeTesting}, false},
		{"a plan role named tester", Deployment{Roles: BuiltinRoles()}, claim.RoleTester, &PlanRole{Name: "tester", Type: TypeReview}, true},
	} {
		if got := tc.d.CommitsInPhase(tc.role, tc.planned); got != tc.want {
			t.Errorf("%s: CommitsInPhase(%q, %+v) = %t, want %t", tc.name, tc.role, tc.planned, got, tc.want)
		}
		if got := tc.d.ReviewsRecordedHead(tc.role, tc.planned); got != !tc.want {
			t.Errorf("%s: ReviewsRecordedHead(%q, %+v) = %t, want %t", tc.name, tc.role, tc.planned, got, !tc.want)
		}
	}

	ctx := context.Background()
	var asked []string
	commits := deployment.CommitsOf(func(_ context.Context, issue string, role claim.Role) (PlanRole, bool, error) {
		asked = append(asked, issue+"/"+string(role))
		if issue == "LEGION-43" && role == "critic" {
			return *review, true, nil
		}
		return PlanRole{}, false, nil
	})
	for _, tc := range []struct {
		issue   string
		reviews bool
	}{{"LEGION-43", true}, {"LEGION-44", false}} {
		if got, err := commits.ReviewsRecordedHead(ctx, tc.issue, "critic"); err != nil || got != tc.reviews {
			t.Errorf("the critic on %s reviews a recorded head = %t, %v; want %t", tc.issue, got, err, tc.reviews)
		}
	}
	if want := []string{"LEGION-43/critic", "LEGION-44/critic"}; !slices.Equal(asked, want) {
		t.Errorf("the reading asked the plan for %v, want %v", asked, want)
	}
	if got, err := commits.ReviewsRecordedHead(ctx, "LEGION-43", claim.RoleController); err != nil || got {
		t.Errorf("the controller reviews a recorded head = %t, %v; want false", got, err)
	}
	unread := errors.New("the store did not answer")
	failing := deployment.CommitsOf(func(context.Context, string, claim.Role) (PlanRole, bool, error) {
		return PlanRole{}, false, unread
	})
	if got, err := failing.ReviewsRecordedHead(ctx, "LEGION-43", "auditor"); !errors.Is(err, unread) || got {
		t.Errorf("a reading whose plan read fails = %t, %v; want false and %v", got, err, unread)
	}
	var none RoleCommits
	for role, want := range map[claim.Role]bool{claim.RoleReviewer: true, claim.RoleTester: false, "critic": false} {
		if got, err := none.ReviewsRecordedHead(ctx, "LEGION-43", role); err != nil || got != want {
			t.Errorf("a nil reading's %s reviews a recorded head = %t, %v; want %t", role, got, err, want)
		}
	}
}

// A task with neither steps nor a sub-owner runs the project's default steps, and a block
// whose `steps` is empty is the same as a block with none. Neither check refuses such a plan.
func TestATaskWithNoStepsRunsTheDefaultSteps(t *testing.T) {
	defaults := DefaultSteps()
	if got := StepsOf(Task{ID: "a"}, defaults); !reflect.DeepEqual(got, defaults) {
		t.Fatalf("StepsOf(a task with no steps) = %+v, want the defaults %+v", got, defaults)
	}
	own, _ := ParseSteps("implementer reviewer")
	if got := StepsOf(Task{ID: "a", Steps: own}, defaults); !reflect.DeepEqual(got, own) {
		t.Fatalf("StepsOf(a task with steps) = %+v, want its own %+v", got, own)
	}
	if got := StepsOf(Task{ID: "f", Owner: "architect"}, defaults); got != nil {
		t.Fatalf("StepsOf(a task of a sub-owner) = %+v, want no step", got)
	}
	for _, attributes := range []map[string]string{nil, {"steps": ""}, {"steps": "  "}} {
		p, err := FromBlocks("plan-md", planDocument, 1, []Block{{ID: "a", Type: "plan_task", Attributes: attributes, Text: "Do the change."}})
		if err != nil {
			t.Fatalf("FromBlocks(%v): %v", attributes, err)
		}
		if len(p.Tasks) != 1 || p.Tasks[0].NamesSteps() || p.Tasks[0].Steps != nil {
			t.Fatalf("FromBlocks(%v) = %+v, want one task with no steps", attributes, p.Tasks)
		}
		if r := Supported(p, Deployment{Roles: BuiltinRoles()}); len(r) != 0 {
			t.Fatalf("Supported(%v) = %+v, want none", attributes, r)
		}
		if r := Validate(p, Deployment{Roles: BuiltinRoles()}); len(r) != 0 {
			t.Fatalf("Validate(%v) = %+v, want none", attributes, r)
		}
		if got := StepsOf(p.Tasks[0], defaults); !reflect.DeepEqual(got, defaults) {
			t.Fatalf("StepsOf(FromBlocks(%v)) = %+v, want the defaults", attributes, got)
		}
	}
}

// FromBlocks reads each `plan_task` block as a task, in the document's order, with what each
// attribute says: each `needs` word as the id of the task it names, and a word that names no task
// of the plan kept whole in Unresolved. A block whose parent is a task with a sub-owner is a part
// of that task, by its id, and each block's `parent` is kept whole as who its parent is
// (ParentRef), a requirement of another document among them. Each `plan_role` block is a role the
// plan defines, read whole: its name (the block's id), its type, its model and its prompt (the
// block's text). Every other block is the document's prose and no part of the plan.
func TestFromBlocksReadsTaskAndRoleBlocks(t *testing.T) {
	t.Parallel()
	p, err := FromBlocks("plan-md", planDocument, 3, []Block{
		{ID: "intro", Type: "paragraph", Text: "Why the issue is split so."},
		{ID: "d", Type: "plan_task", Attributes: map[string]string{
			"needs":  "dispatch://ACME-1/artifact/plan-md#b-f1 dispatch://ACME-1/artifact/plan-md#b-c@v2",
			"serves": "dispatch://ACME-1/spec#b-r1",
			"steps":  "implementer:cd reviewer:r",
			"parent": "dispatch://ACME-1/spec#b-r1",
		}, Text: "What task D does."},
		{ID: "f", Type: "plan_task", Attributes: map[string]string{"owner": "architect"}, Text: "What this part must reach."},
		{ID: "f1", Type: "plan_task", Attributes: map[string]string{
			"parent": "dispatch://ACME-1/artifact/plan-md#b-f", "steps": "implementer reviewer", "merges": "true",
		}, Text: "What task F1 does."},
		{ID: "prober", Type: RoleBlockType, Attributes: map[string]string{"type": "testing", "model": "listed-model"}, Text: "# Prober\n\nYou probe."},
	})
	if err != nil {
		t.Fatalf("FromBlocks: %v", err)
	}
	want := Plan{ArtifactID: "plan-md", Version: 3, Roles: []PlanRole{
		{Name: "prober", Type: "testing", Model: "listed-model", Prompt: "# Prober\n\nYou probe."},
	}, Tasks: []Task{
		{ID: "d", Needs: []string{"f1"}, Unresolved: []string{"dispatch://ACME-1/artifact/plan-md#b-c@v2"}, ParentRef: "dispatch://ACME-1/spec#b-r1",
			Steps: []Step{{Role: "implementer", Key: "cd"}, {Role: "reviewer", Key: "r"}}, Text: "What task D does."},
		{ID: "f", Owner: "architect", Text: "What this part must reach."},
		{ID: "f1", PartOf: "f", ParentRef: "dispatch://ACME-1/artifact/plan-md#b-f", Merges: true,
			Steps: []Step{{Role: "implementer"}, {Role: "reviewer"}}, Text: "What task F1 does."},
	}}
	if !reflect.DeepEqual(p, want) {
		t.Fatalf("FromBlocks =\n%+v\nwant\n%+v", p, want)
	}

	// The blocks FromBlocks cannot read at all: steps outside the grammar, a task or a role with
	// no id, and one id on two blocks of the plan.
	if _, err := FromBlocks("plan-md", planDocument, 1, []Block{{ID: "a", Type: "plan_task", Attributes: map[string]string{"steps": "implementer Reviewer"}}}); err == nil ||
		!strings.Contains(err.Error(), "task a") || !strings.Contains(err.Error(), `"Reviewer"`) {
		t.Fatalf("FromBlocks(steps outside the grammar) error = %v, want one naming task a and the word", err)
	}
	for name, blocks := range map[string][]Block{
		"a task with no id":         {{Type: "plan_task", Text: "Do it."}},
		"a role with no id":         {{ID: "a", Type: "plan_task"}, {Type: RoleBlockType}},
		"two tasks, one id":         {{ID: "a", Type: "plan_task"}, {ID: "a", Type: "plan_task"}},
		"a task and a role, one id": {{ID: "a", Type: "plan_task"}, {ID: "a", Type: RoleBlockType}},
	} {
		if p, err := FromBlocks("plan-md", planDocument, 1, blocks); err == nil {
			t.Errorf("FromBlocks(%s) = %+v, want an error", name, p)
		}
	}
	// A document with no task block is read, as a plan with no task, which Validate refuses.
	if p, err := FromBlocks("plan-md", planDocument, 1, []Block{{ID: "intro", Type: "paragraph", Text: "No task here."}}); err != nil || len(p.Tasks) != 0 {
		t.Fatalf("FromBlocks(no task block) = %+v, %v, want a plan with no task and no error", p, err)
	}
}

// The roles a step can name are Legion's, then the plan's own, then the rest of the deployment's,
// each role of the plan a role of Oh My Pi with its type and its model. A role of the plan is read
// before a role of the deployment of its name, as a launch reads it for the plan's issue, and
// Legion's own roles before both (Validate refuses a plan that takes either name). The answer is
// a fresh map, so the deployment's roles stay as they were.
func TestRolesOfIsLegionsRolesThenThePlansThenTheDeployments(t *testing.T) {
	d := Deployment{Roles: BuiltinRoles()}
	d.Roles["checker"] = RoleDef{Name: "checker", Type: TypeImplementation, Model: "deployment-model", Backend: "claude"}
	deployed := maps.Clone(d.Roles)
	p := oneTask("a", "implementer prober checker")
	p.Roles = []PlanRole{{Name: "prober", Type: TypeTesting, Model: "m"}, {Name: "reviewer", Type: TypeTesting}, {Name: "checker", Type: TypeTesting, Model: "plan-model"}}
	roles := RolesOf(p, d)
	if want := (RoleDef{Name: "prober", Type: "testing", Model: "m", Backend: "omp"}); roles["prober"] != want {
		t.Errorf("RolesOf[prober] = %+v, want %+v", roles["prober"], want)
	}
	if want := (RoleDef{Name: "checker", Type: "testing", Model: "plan-model", Backend: "omp"}); roles["checker"] != want {
		t.Errorf("RolesOf[checker] = %+v, want the plan's %+v, read before the deployment's", roles["checker"], want)
	}
	if got := roles["reviewer"].Type; got != TypeReview {
		t.Errorf("RolesOf[reviewer].Type = %q, want %q: Legion's reviewer wins over the plan's", got, TypeReview)
	}
	if len(roles) != 7 {
		t.Errorf("RolesOf has %d roles (%+v), want 7: Legion's five, prober and checker", len(roles), roles)
	}
	if !reflect.DeepEqual(d.Roles, deployed) {
		t.Errorf("RolesOf changed the deployment's roles: %+v", d.Roles)
	}
}

// A plan's role overrides the deployment's settings of its name exactly where SourceOf gives the
// name to the plan with the deployment holding it too: a name the plan defines that is none of
// Legion's. A name the plan does not define, and a name of Legion's whatever the plan says, keep
// the deployment's settings.
func TestAPlansRoleOverridesTheDeploymentForANameOfItsOwnAlone(t *testing.T) {
	for _, tc := range []struct {
		name    string
		planned bool
		want    bool
	}{
		{"prober", true, true},
		{"prober", false, false},
		{"implementer", true, false},
		{"controller", true, false},
		{"acceptance", true, false},
		{"tester", false, false},
	} {
		if got := Overrides(tc.name, tc.planned); got != tc.want {
			t.Errorf("Overrides(%s, %t) = %t, want %t", tc.name, tc.planned, got, tc.want)
		}
		var planned *PlanRole
		if tc.planned {
			planned = &PlanRole{Name: tc.name, Type: TypeTesting}
		}
		d := Deployment{Roles: map[string]RoleDef{tc.name: {Name: tc.name, Type: TypeTesting}}}
		if _, source := RoleOf(tc.name, planned, d); (source == SourcePlan) != tc.want {
			t.Errorf("RoleOf(%s) with the plan defining it %t and the deployment holding it answers %v, which disagrees with Overrides' %t",
				tc.name, tc.planned, source, tc.want)
		}
	}
}

// A task block's `merges` is true unless the block leaves the attribute out or writes `false`.
func TestTheBlockReadsMergesByItsValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		attrs map[string]string
		want  bool
	}{
		{name: "true", attrs: map[string]string{"merges": "true"}, want: true},
		{name: "false", attrs: map[string]string{"merges": "false"}, want: false},
		{name: "absent", want: false},
		{name: "bare", attrs: map[string]string{"merges": ""}, want: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := planOf(t, 1, Block{ID: "a", Type: TaskBlockType, Attributes: tc.attrs})
			if len(p.Tasks) != 1 || p.Tasks[0].Merges != tc.want {
				t.Fatalf("FromBlocks with attributes %v returned %+v; want one task with Merges=%v", tc.attrs, p.Tasks, tc.want)
			}
		})
	}
}

// CanMoveBack holds every pair MovePairs holds but the 16 no line of a task Supported takes makes
// as a move back, written out here rather than read from the checks: each step phase, step among
// them, to retro or to merging, and retro to merging, since the retro and the merge end every
// line, and implementing to testing, reviewing or accepting, since the steps that read the
// implementer's pull request come after it. Among the 41: a move back of another order than
// today's (testing-reviewing, on implementer reviewer tester), a planner's move back to the
// implementer (planning-implementing, on implementer planner), the merge's move back to the
// retro, and the moves of a step of a role the deployment defines, which may stand before the
// implementer or after it: step-implementing (implementer checker), implementing-step (checker
// implementer) and step-step (implementer checker linter).
func TestCanMoveBackHoldsTheMovesBackOfEveryLineSupportedTakes(t *testing.T) {
	never := []string{
		"planning-retro", "implementing-retro", "testing-retro", "reviewing-retro", "accepting-retro",
		"planning-merging", "implementing-merging", "testing-merging", "reviewing-merging", "accepting-merging",
		"retro-merging", "implementing-testing", "implementing-reviewing", "implementing-accepting",
		"step-retro", "step-merging",
	}
	for _, pair := range phase.MovePairs() {
		from, to, _ := phase.ParsePair(pair)
		fires := !slices.Contains(never, pair)
		if can := CanMoveBack(from, to); can != fires {
			t.Errorf("CanMoveBack(%s, %s) = %t, want %t", from, to, can, fires)
		}
	}
	for _, move := range [][2]phase.Phase{{phase.Testing, phase.Reviewing}, {phase.Planning, phase.Implementing}, {phase.Merging, phase.Retro},
		{phase.Step, phase.Implementing}, {phase.Implementing, phase.Step}, {phase.Step, phase.Step}} {
		if !CanMoveBack(move[0], move[1]) {
			t.Errorf("CanMoveBack(%s, %s) = false, want a move back", move[0], move[1])
		}
	}
}
