package plan

import (
	"context"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

func oneTask(id, steps string) Plan {
	parsed, err := ParseSteps(steps)
	if err != nil {
		panic("oneTask(" + id + ", " + steps + "): " + err.Error())
	}
	return Plan{Tasks: []Task{{ID: id, Steps: parsed}}}
}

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

func TestALineOfATaskThatDoesNotMergeEndsAtItsLastStep(t *testing.T) {
	steps, _ := ParseSteps("implementer reviewer")
	if got, want := Line(steps, false), []phase.Phase{phase.Implementing, phase.Reviewing}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Line(implementer reviewer, does not merge) = %v, want %v", got, want)
	}
	if got, want := Line(steps, true), []phase.Phase{phase.Implementing, phase.Reviewing, phase.Retro, phase.Merging}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Line(implementer reviewer, merges) = %v, want %v", got, want)
	}
}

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

func TestCommitsInPhaseForBuiltinRoles(t *testing.T) {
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
		{"an undefined role", Deployment{Roles: BuiltinRoles()}, "checker", true},
		{"reviewer on zero Deployment", Deployment{}, claim.RoleReviewer, false},
		{"tester on zero Deployment", Deployment{}, claim.RoleTester, true},
	} {
		if got := tc.d.CommitsInPhase(tc.role, nil); got != tc.want {
			t.Errorf("%s: CommitsInPhase(%q) = %t, want %t", tc.name, tc.role, got, tc.want)
		}
	}
}

func TestAPlanRoleCommitsInItsPhaseByThePlansType(t *testing.T) {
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
		{"a plan-only implementation role", Deployment{Roles: BuiltinRoles()}, "coder", &PlanRole{Name: "coder", Type: TypeImplementation}, true},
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
	deployment := Deployment{Roles: BuiltinRoles()}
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

func TestACheckWithoutARoleGoesToAReviewer(t *testing.T) {
	t.Parallel()
	work := Block{ID: "work", Type: "plan_task", Attributes: map[string]string{"role": "implementer"}, Text: "Build it."}
	for _, tc := range []struct {
		name       string
		attributes map[string]string
		role       string
		refusal    string
	}{
		{name: "no role", attributes: map[string]string{"attests": "work", "agent": "ada", "merges": "false"}, role: "reviewer"},
		{name: "a reviewer", attributes: map[string]string{"attests": "work", "role": "reviewer"}, role: "reviewer"},
		{name: "a tester", attributes: map[string]string{"attests": "work", "role": "tester"}, role: "tester"},
		{name: "an implementer", attributes: map[string]string{"attests": "work", "role": "implementer"}, role: "implementer"},
		{name: "a role of the repository", attributes: map[string]string{"attests": "work", "role": "auditor"}, role: "auditor"},
		{name: "a check that names steps", attributes: map[string]string{"attests": "work", "steps": "tester"}, refusal: "task check needs one role in a task-form plan"},
		{name: "a check that names an owner", attributes: map[string]string{"attests": "work", "owner": "architect"}, refusal: "task check needs one role in a task-form plan"},
		{name: "no role and no check", attributes: nil, refusal: "task check needs one role in a task-form plan"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, err := FromBlocks("plan-md", planDocument, 1, []Block{work, {ID: "check", Type: "plan_task", Attributes: tc.attributes, Text: "Check it."}})
			if tc.refusal != "" {
				if err == nil || err.Error() != tc.refusal {
					t.Fatalf("FromBlocks = %+v, %v; want the refusal %q", p.Tasks, err, tc.refusal)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			check := p.Tasks[1].Authored
			if check == nil || check.Role != tc.role || !slices.Equal(check.Attests, []string{"work"}) ||
				check.Agent != tc.attributes["agent"] || (check.Merge != nil) != (tc.attributes["merges"] != "") {
				t.Fatalf("the check reads as %+v, want the role %s with its own agent, merge mark and checked task", check, tc.role)
			}
		})
	}
	for _, tc := range []struct {
		name  string
		roles []Block
	}{
		{name: "without a role definition"},
		{name: "with a reviewer definition", roles: []Block{
			{ID: "custom-review", Type: RoleBlockType, Attributes: map[string]string{"type": string(TypeReview)}, Text: "Review the change."},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			blocks := append([]Block{
				{ID: "work", Type: TaskBlockType, Text: "Build it."},
				{ID: "check", Type: TaskBlockType, Attributes: map[string]string{"attests": "work"}, Text: "Check it."},
			}, tc.roles...)
			p, err := FromBlocks("plan-md", planDocument, 1, blocks)
			if err != nil || p.TaskForm() || len(p.Tasks) != 2 || p.Tasks[1].Authored != nil {
				t.Fatalf("the plan without any task role became a task-form plan: %+v, %v", p, err)
			}
		})
	}
}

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
	if p, err := FromBlocks("plan-md", planDocument, 1, []Block{{ID: "intro", Type: "paragraph", Text: "No task here."}}); err != nil || len(p.Tasks) != 0 {
		t.Fatalf("FromBlocks(no task block) = %+v, %v, want a plan with no task and no error", p, err)
	}
}

func TestRolesOfIsLegionsRolesThenThePlans(t *testing.T) {
	d := Deployment{Roles: BuiltinRoles()}
	deployed := maps.Clone(d.Roles)
	p := oneTask("a", "implementer prober checker")
	p.Roles = []PlanRole{{Name: "prober", Type: TypeTesting, Model: "m"}, {Name: "reviewer", Type: TypeTesting}, {Name: "checker", Type: TypeTesting, Model: "plan-model"}}
	roles := RolesOf(p, d)
	if want := (RoleDef{Name: "prober", Type: "testing", Model: "m", Backend: "omp"}); roles["prober"] != want {
		t.Errorf("RolesOf[prober] = %+v, want %+v", roles["prober"], want)
	}
	if want := (RoleDef{Name: "checker", Type: "testing", Model: "plan-model", Backend: "omp"}); roles["checker"] != want {
		t.Errorf("RolesOf[checker] = %+v, want the plan's %+v", roles["checker"], want)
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

func TestRoleOfTakesThePlansDefinitionForANameOfItsOwnAlone(t *testing.T) {
	for _, tc := range []struct {
		name    string
		planned bool
		want    Source
	}{
		{"prober", true, SourcePlan},
		{"prober", false, SourceNone},
		{"implementer", true, SourceLegion},
		{"controller", true, SourceLegion},
		{"acceptance", true, SourceLegion},
		{"tester", false, SourceLegion},
	} {
		if got := SourceOf(tc.name, tc.planned); got != tc.want {
			t.Errorf("SourceOf(%s, %t) = %v, want %v", tc.name, tc.planned, got, tc.want)
		}
		var planned *PlanRole
		if tc.planned {
			planned = &PlanRole{Name: tc.name, Type: TypeTesting}
		}
		if _, source := RoleOf(tc.name, planned, Deployment{Roles: BuiltinRoles()}); source != tc.want {
			t.Errorf("RoleOf(%s) with the plan defining it %t answers %v, which disagrees with SourceOf's %v",
				tc.name, tc.planned, source, tc.want)
		}
	}
}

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

func TestCanMoveBackDistinguishesEarlierPlacesFromRepeatedRoles(t *testing.T) {
	t.Parallel()
	for _, move := range []struct {
		from, to phase.Phase
		want     bool
	}{
		{phase.Testing, phase.Implementing, true},
		{phase.Merging, phase.Retro, true},
		{phase.Step, phase.Step, true},
		{phase.Testing, phase.Testing, true},
		{phase.Reviewing, phase.Reviewing, true},
		{phase.Accepting, phase.Accepting, false},
		{phase.Testing, phase.Merging, false},
	} {
		if got := CanMoveBack(move.from, move.to); got != move.want {
			t.Errorf("CanMoveBack(%s, %s) = %t, want %t", move.from, move.to, got, move.want)
		}
	}
}

func TestBackwardHookPhasePairsMatchTheHistoricalLines(t *testing.T) {
	t.Parallel()
	expected := map[phase.Phase][]phase.Phase{
		phase.Planning:     {phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting, phase.Step},
		phase.Implementing: {phase.Planning, phase.Implementing, phase.Step},
		phase.Testing:      {phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting, phase.Step},
		phase.Reviewing:    {phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting, phase.Step},
		phase.Accepting:    {phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Step},
		phase.Step:         {phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting, phase.Step},
		phase.Retro:        {phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting, phase.Step},
		phase.Merging:      {phase.Planning, phase.Implementing, phase.Testing, phase.Reviewing, phase.Accepting, phase.Step, phase.Retro},
	}
	for _, from := range phase.All {
		for _, to := range phase.All {
			if got, want := CanMoveBack(from, to), slices.Contains(expected[from], to); got != want {
				t.Errorf("CanMoveBack(%s, %s) = %t, want %t", from, to, got, want)
			}
		}
	}
}
