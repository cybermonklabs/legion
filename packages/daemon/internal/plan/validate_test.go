package plan

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/steprecord"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/redact"
)

const yet = " This release of Legion does not carry it out yet."

var builtin = Deployment{Roles: BuiltinRoles()}

const planDocument = "dispatch://ACME-1/artifact/plan-md"

func TestListedUsesOnlyTheSafeModelList(t *testing.T) {
	t.Parallel()
	pasted := "ghp" + "_" + "Qm4Vt8Lz2Wc6Rk0Jh5Nx3Bd7Gp9Fs1Yu2Ae4Ti"
	d := Deployment{Models: []string{pasted}}
	if got := d.Listed(); got != "it lists none" {
		t.Fatalf("Listed() without a safe list = %q, want it lists none", got)
	}
	if !d.Lists(pasted) || !d.Lists("") {
		t.Fatal("omitting the display list changed raw or default model membership")
	}
	d.ModelsShown = []string{"m-one", "provider/gpt-4o", "models entry 2"}
	if got, want := d.Listed(), "it lists m-one, provider/gpt-4o, models entry 2"; got != want {
		t.Fatalf("Listed() = %q, want %q", got, want)
	}
}

func TestValidateRefusesARoleThatNobodyDefines(t *testing.T) {
	d := Deployment{Roles: BuiltinRoles()}
	r := Validate(oneTask("a", "implementer prober reviewer"), d)
	want := Refusal{Task: "a", Reason: "step 2 of task a names the role prober, which neither Legion, the plan nor the repository's .legion/roles defines."}
	if len(r) != 1 || r[0] != want {
		t.Fatalf("got %+v, want %+v", r, want)
	}
	for _, taken := range []Plan{oneTask("a", "implementer tester"), oneTask("a", "implementer reviewer")} {
		if r := Validate(taken, d); len(r) != 0 {
			t.Fatalf("%v refused: %+v", taken, r)
		}
	}
	if r := Validate(oneTask("a", "implementer"), d); len(r) != 0 {
		t.Fatalf("Validate(implementer) = %+v, want none", r)
	}
	for _, role := range []string{"architect", "merger", "controller"} {
		r := Validate(oneTask("a", "implementer "+role+" reviewer"), d)
		want := Refusal{Task: "a", Reason: "step 2 of task a names the role " + role + ", which neither Legion, the plan nor the repository's .legion/roles defines."}
		if len(r) != 1 || r[0] != want {
			t.Fatalf("Validate(implementer %s reviewer) = %+v, want %+v", role, r, want)
		}
	}
	if r := Validate(oneTask("a", "prober implementer prober reviewer"), d); !reflect.DeepEqual(r, []Refusal{
		{Task: "a", Reason: "step 1 of task a names the role prober, which neither Legion, the plan nor the repository's .legion/roles defines."},
	}) {
		t.Fatalf("Validate(prober implementer prober reviewer) = %+v", r)
	}
	defined := oneTask("a", "implementer prober")
	defined.Roles = []PlanRole{{Name: "prober", Type: TypeTesting}}
	if r := Validate(defined, d); len(r) != 0 {
		t.Fatalf("Validate(a role the plan defines) = %+v, want none", r)
	}
}

func TestAPlanCannotMakeTheTesterAnImplementationRole(t *testing.T) {
	p := oneTask("a", "implementer tester")
	p.Roles = []PlanRole{{Name: "tester", Type: TypeImplementation}}
	if got := Refusals(p, builtin); len(got) == 0 {
		t.Fatal("a plan redefining the tester as an implementation role was taken")
	}
	if got := Refusals(oneTask("a", "implementer"), builtin); len(got) != 0 {
		t.Fatalf("a plan with the implementer's step was refused: %+v", got)
	}
}

func TestValidateRefusesAStepWhoseRoleIsTheArchitect(t *testing.T) {
	t.Parallel()
	if !IsLegionName(string(claim.RoleArchitect)) {
		t.Fatalf("IsLegionName(%s) = false, want it among Legion's names: the case's premise", claim.RoleArchitect)
	}
	undefined := oneTask("a", "implementer architect reviewer")
	if got, want := Validate(undefined, builtin), []Refusal{{Task: "a",
		Reason: "step 2 of task a names the role architect, which neither Legion, the plan nor the repository's .legion/roles defines."}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Validate(implementer architect reviewer) = %+v, want %+v", got, want)
	}
	defined := oneTask("a", "implementer architect")
	defined.Roles = []PlanRole{{Name: string(claim.RoleArchitect), Type: TypeTesting}}
	want := "the plan defines the role architect, which Legion defines already; a role of a plan takes a name of its own."
	if got := Validate(defined, builtin); !slices.ContainsFunc(got, func(r Refusal) bool { return r.Reason == want }) {
		t.Errorf("Validate(implementer architect, with a role block of architect) = %+v, want the refusal %q", got, want)
	}
	if got := Validate(oneTask("a", "implementer reviewer acceptance:owner"), builtin); len(got) != 0 {
		t.Errorf("Validate(implementer reviewer acceptance:owner) = %+v, want none: the owner's acceptance is a step of Legion's own role", got)
	}
	if got := Validate(oneTask("a", "implementer acceptance:owner"), builtin); len(got) != 0 {
		t.Errorf("Validate(implementer acceptance:owner) = %+v, want none", got)
	}
}

func TestValidateRefusesARoleNamedAsAnotherRolesNumberedAgent(t *testing.T) {
	t.Parallel()
	withBlocks := func(blocks ...string) Plan {
		p := oneTask("a", "implementer reviewer")
		for _, name := range blocks {
			p.Roles = append(p.Roles, PlanRole{Name: name})
		}
		return p
	}
	held := ", so an agent of each role would hold one claim."
	for _, tc := range []struct {
		name string
		plan Plan
		d    Deployment
		want string
	}{
		{"a second agent of Legion's planner", withBlocks("planner-2"), builtin,
			"the plan defines the role planner-2, the name Legion gives a second or later agent of the role planner" + held},
		{"a second agent of Legion's merger", withBlocks("merger-2"), builtin,
			"the plan defines the role merger-2, the name Legion gives a second or later agent of the role merger" + held},
		{"a third agent of Legion's architect", withBlocks("architect-3"), builtin,
			"the plan defines the role architect-3, the name Legion gives a second or later agent of the role architect" + held},
		{"a third agent of a role the plan defines after it", withBlocks("prober-3", "prober"), builtin,
			"the plan defines the role prober-3, the name Legion gives a second or later agent of the role prober" + held},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if r, want := Validate(tc.plan, tc.d), []Refusal{{Reason: tc.want}}; !reflect.DeepEqual(r, want) {
				t.Fatalf("Validate =\n%+v\nwant\n%+v", r, want)
			}
		})
	}
	control := withBlocks("security-reviewer", "planner2", "code-checker", "checker-1", "planner-02")
	if r := Validate(control, builtin); len(r) != 0 {
		t.Fatalf("Validate(roles no agent of another role takes) = %+v, want none", r)
	}
}

func TestValidateRefusesAPlanWithNoTask(t *testing.T) {
	d := Deployment{Roles: BuiltinRoles()}
	empty, err := FromBlocks("plan-md", planDocument, 1, []Block{{ID: "intro", Type: "paragraph", Text: "No task here."}})
	if err != nil {
		t.Fatalf("FromBlocks(no task block): %v", err)
	}
	if len(empty.Tasks) != 0 {
		t.Fatalf("FromBlocks(no task block) tasks = %+v, want none", empty.Tasks)
	}
	want := []Refusal{{Task: "", Reason: "the plan has no task block, so it gives Legion no work."}}
	if r := Validate(empty, d); !reflect.DeepEqual(r, want) {
		t.Fatalf("Validate(no task) = %+v, want %+v", r, want)
	}
	if r := Supported(empty, d); len(r) != 0 {
		t.Fatalf("Supported(no task) = %+v, want none: the cause is Validate's alone", r)
	}
	taken, err := FromBlocks("plan-md", planDocument, 1, []Block{{ID: "a", Type: "plan_task", Text: "Do the change."}})
	if err != nil {
		t.Fatalf("FromBlocks(one block): %v", err)
	}
	if r := append(Supported(taken, d), Validate(taken, d)...); len(r) != 0 {
		t.Fatalf("a plan of one block with no steps refused: %+v", r)
	}
}

func TestAPlanOfSeveralTasksIsTaken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		plan Plan
		want []Refusal
	}{
		{name: "two tasks, b needing a", plan: planOf(t, 1, taskNeeding("a"), taskNeeding("b", needWord("a")))},
		{name: "the plan of tasks a to e", plan: planOfTasksAToE(t)},
		{name: "two tasks that no task needs", plan: planOf(t, 1, taskNeeding("a"), taskNeeding("b"))},
		{name: "a cycle", plan: planOf(t, 1, taskNeeding("a", needWord("b")), taskNeeding("b", needWord("a")), taskNeeding("c", needWord("b"))),
			want: []Refusal{{Task: "a", Reason: "task a needs itself: a needs b, b needs a."}}},
		{name: "a task that needs itself", plan: planOf(t, 1, taskNeeding("a", needWord("a")), taskNeeding("b", needWord("a"))),
			want: []Refusal{{Task: "a", Reason: "task a needs itself: a needs a."}}},
		{name: "a need that names no task", plan: planOf(t, 1, taskNeeding("a"), taskNeeding("b", needWord("a"), "x")),
			want: []Refusal{{Task: "b", Reason: "task b needs x, which names no task of this plan."}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Refusals(tc.plan, builtin); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Refusals(%s) =\n%+v\nwant\n%+v", tc.name, got, tc.want)
			}
		})
	}
}

func TestAOneTaskPlanThatSaysWhetherItMergesIsTaken(t *testing.T) {
	t.Parallel()
	for _, value := range []string{"true", "false"} {
		t.Run(value, func(t *testing.T) {
			p := planOf(t, 1, Block{ID: "a", Type: TaskBlockType, Attributes: map[string]string{
				"merges": value, "steps": "implementer",
			}})
			if got := Supported(p, builtin); len(got) != 0 {
				t.Fatalf("Supported with merges=%q = %+v, want no refusal", value, got)
			}
		})
	}
}

func TestReadingStoredStepsDoesNotApplyDefaultSequenceRules(t *testing.T) {
	t.Parallel()
	p := oneTask("a", "reviewer tester+implementer tester")
	if got := Refusals(p, builtin); len(got) != 0 {
		t.Fatalf("reading the retained step data triggered an authoring refusal: %+v", got)
	}
}

func TestSupportedRefusesWhatThisReleaseDoesNotCarryOut(t *testing.T) {
	t.Parallel()
	implementer, _ := ParseSteps("implementer")
	withTask := func(task Task) Plan { return Plan{Tasks: []Task{task}} }
	for _, tc := range []struct {
		name string
		plan Plan
		want []Refusal
	}{
		{name: "owner", plan: withTask(Task{ID: "f", Owner: "architect"}),
			want: []Refusal{{Task: "f", Reason: "task f names owner." + yet}}},
		{name: "a part of a task", plan: withTask(Task{ID: "f1", PartOf: "f", Steps: implementer}),
			want: []Refusal{{Task: "f1", Reason: "task f1 is a part of task f." + yet}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Supported(tc.plan, builtin); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Supported =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}

	for _, steps := range []string{"implementer reviewer", "planner implementer tester reviewer acceptance:owner", "implementer acceptance:owner", "implementer", "implementer:cd reviewer"} {
		if r := defaultRefusals(t, steps); len(r) != 0 {
			t.Fatalf("default steps %q refused: %+v", steps, r)
		}
	}

	twoTasks := oneTask("a", "implementer prober")
	twoTasks.Tasks = append(twoTasks.Tasks, Task{ID: "b", Steps: implementer})
	got := append(Supported(twoTasks, builtin), Validate(twoTasks, builtin)...)
	want := []Refusal{
		{Task: "a", Reason: "step 2 of task a names the role prober, which neither Legion, the plan nor the repository's .legion/roles defines."},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("two tasks and prober =\n%+v\nwant\n%+v", got, want)
	}
}

func TestAKeyOtherThanOwnerIsTaken(t *testing.T) {
	t.Parallel()
	if got := defaultRefusals(t, "implementer:a tester:a reviewer"); len(got) != 0 {
		t.Fatalf("default sequence refused: %v", got)
	}
	if got := defaultRefusals(t, "implementer:owner reviewer"); len(got) != 1 || got[0].Reason != "step 1 of task default names the key owner."+yet {
		t.Fatalf("default sequence refusals = %v, want the key owner refused", got)
	}
	wantAcceptance := []Refusal{
		{Task: DefaultTask, Reason: "step 2 of task default names the key a." + yet},
	}
	if got := defaultRefusals(t, "implementer:a acceptance:a"); !reflect.DeepEqual(got, wantAcceptance) {
		t.Fatalf("default sequence refusals =\n%+v\nwant\n%+v", got, wantAcceptance)
	}
}

func defaultRefusals(t *testing.T, words string) []Refusal {
	t.Helper()
	steps, err := ParseSteps(words)
	if err != nil {
		t.Fatal(err)
	}
	return DefaultStepRefusals(steps, builtin)
}

func TestRoleFileReasonsAreBoundedAsEveryKindIs(t *testing.T) {
	t.Parallel()
	files := make([]Refusal, MostReasons+7)
	for i := range files {
		files[i] = Refusal{Reason: fmt.Sprintf(".legion/roles/r%02d.md of acme/widgets at 7a1c0de5 defines no role: its front matter names no type.", i)}
	}
	d := Deployment{Roles: BuiltinRoles()}
	twice := oneTask("a", "implementer tester tester")
	want := slices.Concat(Refusals(twice, d), files[:MostReasons], []Refusal{{Reason: "Legion leaves out 7 more of the role files of the issue's repository that define no role: this answer names the first 20."}})
	if got := Refusals(twice, d, files...); !reflect.DeepEqual(got, want) {
		t.Fatalf("Refusals with %d role files that define no role =\n%+v\nwant\n%+v", len(files), got, want)
	}
	if got := Refusals(twice, d, files[:MostReasons]...); !reflect.DeepEqual(got, slices.Concat(Refusals(twice, d), files[:MostReasons])) {
		t.Fatalf("Refusals with %d role files at the bound = %+v, want each named", MostReasons, got)
	}
}

func TestValidateRefusesAKeyLongerThanAnAgentsName(t *testing.T) {
	t.Parallel()
	d := Deployment{Roles: BuiltinRoles()}
	atBound := "k" + strings.Repeat("0", MostKeyBytes-1)
	if r := Validate(oneTask("a", "implementer:"+atBound+" reviewer"), d); len(r) != 0 {
		t.Fatalf("Validate of a key of %d bytes = %+v, want none", len(atBound), r)
	}
	past := atBound + "0"
	want := []Refusal{{Task: "a", Reason: "step 2 of task a names the key " + past +
		", which is longer than 32 bytes, the most a key holds, since a key names the agent of its steps."}}
	if r := Validate(oneTask("a", "implementer reviewer:"+past), d); !reflect.DeepEqual(r, want) {
		t.Fatalf("Validate of a key of %d bytes =\n%+v\nwant\n%+v", len(past), r, want)
	}
	if r := Refusals(oneTask("a", "implementer acceptance:"+past), d); !reflect.DeepEqual(r, want) {
		t.Fatalf("Refusals of a long key on stored acceptance = %+v, want only %+v", r, want)
	}
	wantDefault := []Refusal{
		{Task: DefaultTask, Reason: "step 2 of task default names the key " + past + "." + yet},
		{Task: DefaultTask, Reason: strings.Replace(want[0].Reason, "task a", "task default", 1)},
	}
	if got := defaultRefusals(t, "implementer acceptance:"+past); !reflect.DeepEqual(got, wantDefault) {
		t.Fatalf("configured default acceptance with a long key = %+v, want %+v", got, wantDefault)
	}
}

func TestValidateRefusesARoleThePlanCannotRun(t *testing.T) {
	listing := Deployment{Roles: BuiltinRoles(), Models: []string{"m-one", "m-two"}, ModelsShown: []string{"m-one", "m-two"}}
	withRoles := func(steps string, roles ...PlanRole) Plan {
		p := oneTask("a", steps)
		p.Roles = roles
		return p
	}
	const longName = "a-role-name-of-thirty-three-chars"
	const longType = "a-type-name-of-thirty-three-chars"
	const form = " is not of the form [a-z][a-z0-9-]* with at most 32 characters: Dispatch's step record takes no other."
	collides := func(name string) []Refusal {
		return []Refusal{{Task: "", Reason: "the plan defines the role " + name + ", which Legion defines already; a role of a plan takes a name of its own."}}
	}
	tmux := func() Deployment {
		return Deployment{Roles: BuiltinRoles(), Models: listing.Models, ModelsShown: listing.ModelsShown, GHDirBesideFiles: true}
	}
	const otherVolume = "gh-other"
	pods := func(volumes ...string) Deployment {
		d := tmux()
		d.GHDirBesideFiles, d.PodVolumes = false, volumes
		return d
	}
	const fails = ": the claim of that role would write its file where the directory is, and the later of the two to launch fails."
	ghTaken := func(role, agent string) []Refusal {
		return []Refusal{{Reason: "the plan defines the role " + role + ", the name of the GitHub directory the tmux runtime keeps for the agent " + agent + " beside its files" + fails}}
	}
	slotTaken := func(role, agent, volume string) []Refusal {
		return []Refusal{{Reason: "the role " + role + " has the agent " + agent + ", whose slot in the earlier issue-pod layout would hold the volume " + volume +
			", already named in runtime.kubernetes.pod.volumes; these names remain reserved for the controller and earlier issue pods."}}
	}
	for _, tc := range []struct {
		name string
		plan Plan
		d    Deployment
		want []Refusal
	}{
		{name: "a name of 33 characters", plan: withRoles("implementer "+longName, PlanRole{Name: longName, Type: TypeTesting}),
			want: []Refusal{{Task: "", Reason: "the plan defines the role " + longName + ", whose name" + form}}},
		{name: "the name tester", plan: withRoles("implementer tester", PlanRole{Name: "tester", Type: TypeTesting}), want: collides("tester")},
		{name: "the name merger", plan: withRoles("implementer merger reviewer", PlanRole{Name: "merger", Type: TypeTesting}), want: collides("merger")},
		{name: "the name controller", plan: withRoles("implementer controller reviewer", PlanRole{Name: "controller", Type: TypeTesting}), want: collides("controller")},
		{name: "the name agent", plan: withRoles("implementer agent", PlanRole{Name: "agent", Type: TypeTesting})},
		{name: "the name owner", plan: withRoles("implementer owner", PlanRole{Name: "owner", Type: TypeTesting})},
		{name: "the role owner done by the owner", plan: withRoles("implementer owner:owner reviewer", PlanRole{Name: "owner", Type: TypeTesting})},
		{name: "a type with an upper-case letter", plan: withRoles("implementer prober reviewer", PlanRole{Name: "prober", Type: "Fuzzing"}),
			want: []Refusal{{Task: "", Reason: "the plan defines the role prober with the type Fuzzing, which" + form}}},
		{name: "a type of 33 characters", plan: withRoles("implementer prober reviewer", PlanRole{Name: "prober", Type: longType}),
			want: []Refusal{{Task: "", Reason: "the plan defines the role prober with the type " + longType + ", which" + form}}},
		{name: "a type none of Legion's five", plan: withRoles("implementer prober reviewer", PlanRole{Name: "prober", Type: "fuzzing"})},
		{name: "no type", plan: withRoles("implementer prober reviewer", PlanRole{Name: "prober"})},
		{name: "a model the deployment does not list", plan: withRoles("implementer prober", PlanRole{Name: "prober", Type: TypeTesting, Model: "m-three"}),
			want: []Refusal{{Task: "a", Reason: "step 2 of task a names the role prober, whose model m-three the deployment does not list; it lists m-one, m-two."}}},
		{name: "a model of a deployment that lists none", plan: withRoles("implementer prober", PlanRole{Name: "prober", Type: TypeTesting, Model: "m-three"}),
			d:    Deployment{Roles: BuiltinRoles()},
			want: []Refusal{{Task: "a", Reason: "step 2 of task a names the role prober, whose model m-three the deployment does not list; it lists none."}}},
		{name: "a listed model", plan: withRoles("implementer prober", PlanRole{Name: "prober", Type: TypeTesting, Model: "m-two"})},
		{name: "no model", plan: withRoles("implementer prober", PlanRole{Name: "prober", Type: TypeTesting})},
		{name: "a model the deployment does not list, of a role no step names", plan: withRoles("implementer reviewer", PlanRole{Name: "spare", Type: TypeTesting, Model: "m-three"}),
			want: []Refusal{{Task: "", Reason: "the plan defines the role spare with the model m-three, which the deployment does not list; it lists m-one, m-two."}}},
		{name: "a prompt of 900,000 bytes", plan: withRoles("implementer prober", PlanRole{Name: "prober", Type: TypeTesting, Prompt: strings.Repeat("p", 900_000)})},
		{name: "a role named for the reviewer's GitHub directory, under tmux", plan: withRoles("implementer reviewer-gh", PlanRole{Name: "reviewer-gh", Type: TypeTesting}),
			d: tmux(), want: ghTaken("reviewer-gh", "reviewer")},
		{name: "a role named for the reviewer's GitHub directory, under kubernetes", plan: withRoles("implementer reviewer-gh", PlanRole{Name: "reviewer-gh", Type: TypeTesting}),
			d: pods(otherVolume)},
		{name: "a role named for the merger's GitHub directory, under tmux", plan: withRoles("implementer merger-gh", PlanRole{Name: "merger-gh", Type: TypeTesting}),
			d: tmux(), want: ghTaken("merger-gh", "merger")},
		{name: "the owner's acceptance has no GitHub directory under tmux", plan: withRoles("implementer acceptance:owner", PlanRole{Name: "acceptance-gh", Type: TypeTesting}),
			d: tmux()},
		{name: "a role named for the GitHub directory of another role of the plan, under tmux", plan: withRoles("implementer cache cache-gh",
			PlanRole{Name: "cache", Type: TypeTesting}, PlanRole{Name: "cache-gh", Type: TypeTesting}),
			d: tmux(), want: ghTaken("cache-gh", "cache")},
		{name: "a role named for the GitHub directory of another role of the plan, under kubernetes", plan: withRoles("implementer cache cache-gh",
			PlanRole{Name: "cache", Type: TypeTesting}, PlanRole{Name: "cache-gh", Type: TypeTesting}),
			d: pods(otherVolume)},
		{name: "a role named for the GitHub directory of no agent, under tmux", plan: withRoles("implementer prober-gh", PlanRole{Name: "prober-gh", Type: TypeTesting}),
			d: tmux()},
		{name: "a role whose slot takes an operator's pod volume", plan: withRoles("implementer cache", PlanRole{Name: "cache", Type: TypeTesting}),
			d: pods("gh-cache"), want: slotTaken("cache", "cache", "gh-cache")},
		{name: "control: the role beside an operator's pod volume of another name", plan: withRoles("implementer cache", PlanRole{Name: "cache", Type: TypeTesting}), d: pods(otherVolume)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := tc.d
			if d.Roles == nil {
				d = listing
			}
			if got := Validate(tc.plan, d); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Validate =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}

	var legion []string
	for _, role := range append(slices.Clone(claim.Roles), claim.RoleController, claim.RoleSubOwner) {
		legion = append(legion, string(role))
	}
	for _, role := range claim.PodNames {
		legion = append(legion, string(role))
	}
	for name := range BuiltinRoles() {
		legion = append(legion, name)
	}
	for _, name := range legion {
		if !IsLegionName(name) || !slices.Contains(LegionNames(), name) {
			t.Errorf("IsLegionName(%s) = %t, LegionNames = %v; want %s among Legion's names", name, IsLegionName(name), LegionNames(), name)
		}
		refused := Validate(withRoles("implementer", PlanRole{Name: name, Type: TypeTesting}), listing)
		want := "the plan defines the role " + name + ", which Legion defines already; a role of a plan takes a name of its own."
		if !slices.ContainsFunc(refused, func(r Refusal) bool { return r.Reason == want }) {
			t.Errorf("Validate of a plan role named %s = %+v, want the refusal %q", name, refused, want)
		}
	}
	for _, name := range []string{"owner", "prober"} {
		if IsLegionName(name) {
			t.Errorf("IsLegionName(%s) = true, want false", name)
		}
	}
}

func TestSlotChecksKeepLegionsClaimRoles(t *testing.T) {
	t.Parallel()
	for _, role := range claim.Roles {
		t.Run(string(role), func(t *testing.T) {
			p := oneTask("a", "")
			name := string(role) + claim.GHDirSuffix
			p.Roles = []PlanRole{{Name: name, Type: TypeTesting}}
			d := Deployment{GHDirBesideFiles: true}
			want := []Refusal{{Reason: "the plan defines the role " + name + ", the name of the GitHub directory the tmux runtime keeps for the agent " +
				string(role) + " beside its files: the claim of that role would write its file where the directory is, and the later of the two to launch fails."}}
			if got := Validate(p, d); !reflect.DeepEqual(got, want) {
				t.Fatalf("Validate = %+v, want %+v", got, want)
			}
			if got := AssignedSlotRefusals(p, d, nil); !reflect.DeepEqual(got, want) {
				t.Fatalf("AssignedSlotRefusals = %+v, want %+v", got, want)
			}
		})
	}
}

func TestValidateRefusesOneAgentOnRolesOfTwoModels(t *testing.T) {
	deployment := func(implementerBackend string) Deployment {
		roles := BuiltinRoles()
		implementer := roles["implementer"]
		implementer.Backend = implementerBackend
		roles["implementer"] = implementer
		return Deployment{Roles: roles, Models: []string{"m-one", "m-two"}, ModelsShown: []string{"m-one", "m-two"}}
	}
	withRoles := func(steps string, roles ...PlanRole) Plan {
		p := oneTask("a", steps)
		p.Roles = roles
		return p
	}
	prober := func(model string) PlanRole { return PlanRole{Name: "prober", Type: TypeTesting, Model: model} }
	for _, tc := range []struct {
		name    string
		plan    Plan
		backend string
		want    []Refusal
	}{
		{name: "a key on roles of two models", plan: withRoles("implementer:a prober:a", prober("m-two")), backend: "omp",
			want: []Refusal{{Task: "a", Reason: "the key a names one agent for implementer at step 1 of task a and prober at step 2 of task a, whose roles run on two models (the default model, m-two); one agent runs on one model."}}},
		{name: "a key on roles of two harnesses", plan: withRoles("implementer:a prober:a", prober("")), backend: "claude"},
		{name: "a key on two roles of one model and one harness", plan: withRoles("implementer:a reviewer:a"), backend: "omp"},
		{name: "two steps of no key", plan: withRoles("implementer prober", prober("m-two")), backend: "omp"},
		{name: "the owner on a role of another model", plan: withRoles("prober:owner", prober("m-two")), backend: "omp",
			want: []Refusal{{Task: "a", Reason: "step 1 of task a names prober:owner, whose model m-two is not the owner's (the default model); the owner runs on its own model."}}},
		{name: "a key on three roles, two of another model", plan: withRoles("implementer:a prober:a critic:a", prober("m-two"),
			PlanRole{Name: "critic", Type: TypeTesting, Model: "m-two"}), backend: "omp",
			want: []Refusal{{Task: "a", Reason: "the key a names one agent for implementer at step 1 of task a and prober at step 2 of task a, whose roles run on two models (the default model, m-two); one agent runs on one model."}}},
		{name: "the owner on a role of another harness", plan: withRoles("implementer:owner reviewer"), backend: "claude"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Validate(tc.plan, deployment(tc.backend)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Validate =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

func TestValidateRefusesWhatAnElementCannotBe(t *testing.T) {
	block := func(id, parent string, attributes ...string) Block {
		named := map[string]string{}
		for i := 0; i+1 < len(attributes); i += 2 {
			named[attributes[i]] = attributes[i+1]
		}
		return withParent(Block{ID: id, Type: TaskBlockType, Attributes: named, Text: "What block " + id + " says."}, parent)
	}
	a := block("a", "", "steps", "implementer reviewer")
	element := func(id, names string) string {
		return "task block " + id + " is an element of task a: it stands under a, which names no sub-owner. " +
			"Legion does not carry out an element, so an element names no steps, owner, merges or issue, and " + id + " names " + names + "."
	}
	for _, tc := range []struct {
		name   string
		blocks []Block
		want   []Refusal
	}{
		{name: "an element that names steps", blocks: []Block{a, block("e1", "a", "steps", "implementer")},
			want: []Refusal{{Task: "e1", Reason: element("e1", "steps")}}},
		{name: "an element under an element that names owner", blocks: []Block{a, block("e1", "a"), block("e2", "e1", "owner", "architect")},
			want: []Refusal{{Task: "e2", Reason: "task block e2 is an element of task a: it stands under e1, an element of a. " +
				"Legion does not carry out an element, so an element names no steps, owner, merges or issue, and e2 names owner."}}},
		{name: "an element that names merges", blocks: []Block{a, block("e1", "a", "merges", "false")},
			want: []Refusal{{Task: "e1", Reason: element("e1", "merges")}}},
		{name: "an element that names steps, owner and merges", blocks: []Block{a, block("e1", "a", "steps", "tester", "owner", "architect", "merges", "true")},
			want: []Refusal{{Task: "e1", Reason: element("e1", "steps, owner and merges")}}},
		{name: "a task that needs an element", blocks: []Block{a, block("e1", "a"), block("h", "", "steps", "implementer reviewer", "needs", needWord("a")+" "+needWord("e1"))},
			want: []Refusal{{Task: "h", Reason: "task h needs " + needWord("e1") + ", which is an element of task a. Legion does not carry out an element, so a task cannot need one."}}},
		{name: "a parent that names an id the version does not hold", blocks: []Block{a, block("b", "gone", "steps", "implementer reviewer", "needs", needWord("a"))},
			want: []Refusal{{Task: "b", Reason: "task block b names gone as its parent, which no typed block of version 1 of the plan holds. " +
				"Name a typed block of this version in parent, or leave parent out."}}},
		{name: "an element that names no task-only attribute", blocks: []Block{a, block("e1", "a", "needs", needWord("a"))}},
		{name: "a part that needs a sibling part", blocks: []Block{block("f", "", "owner", "architect"), block("f1", "f", "steps", "implementer reviewer"),
			block("f2", "f", "steps", "implementer reviewer", "needs", needWord("f1"))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Validate(planOf(t, 1, tc.blocks...), builtin); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Validate =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

func TestDefaultStepsTakeSerialOrders(t *testing.T) {
	for _, steps := range []string{"implementer reviewer tester", "implementer tester reviewer", "implementer acceptance:owner reviewer",
		"implementer reviewer acceptance:owner tester", "implementer tester planner", "planner implementer reviewer", "implementer reviewer planner tester",
		"planner implementer tester reviewer acceptance:owner"} {
		if r := defaultRefusals(t, steps); len(r) != 0 {
			t.Fatalf("default steps %q refused: %+v", steps, r)
		}
	}
	if r := defaultRefusals(t, "implementer planner"); len(r) != 0 {
		t.Fatalf("default implementer and planner refused: %+v", r)
	}
	want := Refusal{Task: DefaultTask, Reason: "task default names the role tester at steps 2 and 4." + yet}
	if r := defaultRefusals(t, "implementer tester reviewer tester"); len(r) != 1 || r[0] != want {
		t.Fatalf("default sequence refusals = %+v, want %+v", r, want)
	}
}

func TestDefaultStepsTakeAKeyOnTwoRoles(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps string
	}{
		{
			name:  "implementer and tester share a key",
			steps: "implementer:a tester:a reviewer",
		},
		{
			name:  "tester and reviewer share a key",
			steps: "implementer tester:b reviewer:b",
		},
		{
			name:  "two keys on two roles, in first-step order",
			steps: "planner:p implementer:k tester:p reviewer:k",
		},
		{
			name:  "a key on one step",
			steps: "implementer:a tester reviewer",
		},
		{
			name:  "acceptance:owner",
			steps: "implementer tester reviewer acceptance:owner",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := defaultRefusals(t, tc.steps); len(got) != 0 {
				t.Fatalf("default steps %q refused: %+v", tc.steps, got)
			}
		})
	}
}

func TestADefaultReaderNeedsAnImplementerBeforeIt(t *testing.T) {
	for _, tc := range []struct{ steps, reason string }{
		{"tester implementer", "step 1 of task a names tester, and no step before it names the role implementer, whose pull request tester reads; a role of the issue's plan that reports pass or fail needs none."},
		{"reviewer implementer", "step 1 of task a names reviewer, and no step before it names the role implementer, whose pull request reviewer reads; a role of the issue's plan that reports pass or fail needs none."},
		{"acceptance:owner implementer", "step 1 of task a names acceptance:owner, and no step before it names the role implementer, whose pull request acceptance:owner reads; a role of the issue's plan that reports pass or fail needs none."},
		{"planner reviewer implementer", "step 2 of task a names reviewer, and no step before it names the role implementer, whose pull request reviewer reads; a role of the issue's plan that reports pass or fail needs none."},
	} {
		want := []Refusal{{Task: DefaultTask, Reason: strings.Replace(tc.reason, "task a", "task default", 1) + yet}}
		if got := defaultRefusals(t, tc.steps); !reflect.DeepEqual(got, want) {
			t.Fatalf("default steps %q =\n%+v\nwant\n%+v", tc.steps, got, want)
		}
	}
	if got := defaultRefusals(t, "implementer planner"); len(got) != 0 {
		t.Fatalf("default implementer and planner refused: %+v", got)
	}
	want := []Refusal{
		{Task: DefaultTask, Reason: "task default has no step implementer and needs no task, so its steps have no work to read." + yet},
	}
	if got := defaultRefusals(t, "tester"); !reflect.DeepEqual(got, want) {
		t.Fatalf("default tester =\n%+v\nwant\n%+v", got, want)
	}
}

func TestSupportedTakesARoleBlock(t *testing.T) {
	p := oneTask("a", "implementer prober")
	p.Roles = []PlanRole{{Name: "prober", Type: TypeTesting, Model: "m-one", Prompt: "# Prober\n\nProbe the change."}}
	d := Deployment{Roles: BuiltinRoles(), Models: []string{"m-one"}, ModelsShown: []string{"m-one"}}
	if r := Supported(p, d); len(r) != 0 {
		t.Errorf("Supported(implementer prober) with the role block prober = %+v, want none", r)
	}
	if r := Validate(p, d); len(r) != 0 {
		t.Errorf("Validate(implementer prober) with prober on the listed model m-one = %+v, want none", r)
	}
}

func numbered(prefix string, count int) []string {
	words := make([]string, count)
	for i := range words {
		words[i] = fmt.Sprintf("%s%05d", prefix, i+1)
	}
	return words
}

type shown struct {
	task, item string
	count      int
}

func naming(task string, items ...string) []shown {
	reasons := make([]shown, len(items))
	for i, item := range items {
		reasons[i] = shown{task: task, item: item}
	}
	return reasons
}

func counting(count int) []shown { return []shown{{count: count}} }

func TestARefusalNamesTheFirstReasonsOfEachKindAndCountsTheRest(t *testing.T) {
	d := Deployment{Roles: BuiltinRoles()}
	steps := func(words ...[]string) Plan { return oneTask("a", strings.Join(slices.Concat(words...), " ")) }
	keyed := func(role string, keys []string) []string {
		words := make([]string, len(keys))
		for i, key := range keys {
			words[i] = role + ":" + key
		}
		return words
	}
	testers := func(count int) []string { return slices.Repeat([]string{"tester"}, count) }
	stepAt := func(count int) []string {
		words := make([]string, count)
		for i := range words {
			words[i] = fmt.Sprintf("step %d of", i+1)
		}
		return words
	}
	implementer := []string{"implementer"}
	ringOf := func(count int) (ring []Block, unresolved []shown) {
		for i := 1; i <= count; i++ {
			id, next := fmt.Sprintf("t%02d", i), fmt.Sprintf("t%02d", i%count+1)
			ring = append(ring, taskNeeding(id, next, "x"+id))
			if i <= MostReasons {
				unresolved = append(unresolved, shown{task: id, item: "needs x" + id + ","})
			}
		}
		return ring, unresolved
	}
	ring, ringWords := ringOf(22)
	ring21, ring21Words := ringOf(21)
	var selves []Block
	var selfSets []shown
	for i := 1; i <= 21; i++ {
		id := fmt.Sprintf("s%02d", i)
		selves = append(selves, taskNeeding(id, id))
		if i <= MostReasons {
			selfSets = append(selfSets, shown{task: id, item: "needs itself: " + id + " needs " + id})
		}
	}
	mixed := planOf(t, 1,
		Block{ID: "a", Type: TaskBlockType, Attributes: map[string]string{"steps": "implementer r00001 r00002", "needs": strings.Join(numbered("x", 25), " ")}},
		Block{ID: "b", Type: TaskBlockType, Attributes: map[string]string{"steps": "implementer r00003", "needs": strings.Join(numbered("y", 3), " ")}})
	const past = MostReasons + 7
	for _, tc := range []struct {
		name     string
		plan     Plan
		defaults bool
		want     []shown
	}{
		{name: "needs words that name no task, past the bound", plan: planOf(t, 1, taskNeeding("a", numbered("x", past)...)),
			want: slices.Concat(naming("a", numbered("x", MostReasons)...), counting(7))},
		{name: "needs words that name no task, at the bound", plan: planOf(t, 1, taskNeeding("a", numbered("x", MostReasons)...)),
			want: naming("a", numbered("x", MostReasons)...)},
		{name: "roles nobody defines, past the bound", plan: steps(implementer, numbered("r", past)),
			want: slices.Concat(naming("a", numbered("r", MostReasons)...), counting(7))},
		{name: "roles nobody defines, at the bound", plan: steps(implementer, numbered("r", MostReasons)),
			want: naming("a", numbered("r", MostReasons)...)},
		{name: "default keys, past the bound", plan: steps(implementer, keyed("acceptance", numbered("k", past))), defaults: true,
			want: slices.Concat(naming(DefaultTask, numbered("k", MostReasons)...), counting(7), naming(DefaultTask, "acceptance at steps 2 and 3"))},
		{name: "default keys, at the bound", plan: steps(implementer, keyed("acceptance", numbered("k", MostReasons))), defaults: true,
			want: slices.Concat(naming(DefaultTask, numbered("k", MostReasons)...), naming(DefaultTask, "acceptance at steps 2 and 3"))},
		{name: "default steps with no implementer before them, past the bound", plan: steps(testers(past), implementer), defaults: true,
			want: slices.Concat(naming(DefaultTask, "tester at steps 1 and 2"), naming(DefaultTask, stepAt(MostReasons)...), counting(7))},
		{name: "default steps with no implementer before them, at the bound", plan: steps(testers(MostReasons), implementer), defaults: true,
			want: slices.Concat(naming(DefaultTask, "tester at steps 1 and 2"), naming(DefaultTask, stepAt(MostReasons)...))},
		{name: "default role and sequence checks each have their own bound", plan: steps(implementer, keyed("acceptance", numbered("k", 25)), numbered("r", 25)), defaults: true,
			want: slices.Concat(naming(DefaultTask, numbered("k", MostReasons)...), counting(5), naming(DefaultTask, "acceptance at steps 2 and 3"),
				naming(DefaultTask, numbered("r", MostReasons)...), counting(5))},
		{name: "a cycle is named after more than MostReasons reasons of another kind", plan: planOf(t, 1, ring...),
			want: slices.Concat(ringWords, counting(2), naming("t01", "t19 needs t20, 2 more needs, t22 needs t01."))},
		{name: "a cycle of 21 tasks counts the one need it leaves out", plan: planOf(t, 1, ring21...),
			want: slices.Concat(ring21Words, counting(1), naming("t01", "t19 needs t20, 1 more need, t21 needs t01."))},
		{name: "21 sets of tasks that need each other: 20 named, 1 counted", plan: planOf(t, 1, selves...),
			want: slices.Concat(selfSets, counting(1))},
		{name: "the reasons named keep the checks' order, the dropped ones left out", plan: mixed,
			want: slices.Concat(naming("a", numbered("x", MostReasons)...),
				counting(8), naming("a", "r00001", "r00002"), naming("b", "r00003"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Refusals(tc.plan, d)
			if tc.defaults {
				got = DefaultStepRefusals(tc.plan.Tasks[0].Steps, d)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("the refusal holds %d reasons, want %d: %.3000v", len(got), len(tc.want), got)
			}
			for i, want := range tc.want {
				reason := got[i]
				switch {
				case want.count > 0:
					if reason.Task != "" || !strings.Contains(reason.Reason, fmt.Sprintf(" %d ", want.count)) {
						t.Errorf("reason %d is %+v, want one of the whole plan counting %d more of a kind", i+1, reason, want.count)
					}
				case reason.Task != want.task || !strings.Contains(reason.Reason, want.item):
					t.Errorf("reason %d is %+v, want one of task %q naming %q", i+1, reason, want.task, want.item)
				}
			}
		})
	}
}

func TestAReasonQuotesAWordOfThePlanWithinABound(t *testing.T) {
	d := Deployment{Roles: BuiltinRoles()}
	atBound := strings.Repeat("x", MostQuotedBytes)
	long := strings.Repeat("x", 1<<20)
	wide := "a" + strings.Repeat("é", 100)
	role := "r" + strings.Repeat("o", 300)
	cut := func(word string) string {
		return fmt.Sprintf("%s… (cut from %d bytes)", word[:MostQuotedBytes], len(word))
	}
	for _, tc := range []struct {
		name   string
		got    []Refusal
		at     int
		task   string
		quote  string
		quotes int
	}{
		{"a need of 1 MiB", Validate(planOf(t, 1, taskNeeding("a", long)), d), 0, "a", cut(long) + ",", 1},
		{"a need at the bound", Validate(planOf(t, 1, taskNeeding("a", atBound)), d), 0, "a", "needs " + atBound + ",", 1},
		{"a need cut at the start of a character", Validate(planOf(t, 1, taskNeeding("a", wide)), d), 0, "a", wide[:127] + "… (cut from 201 bytes),", 1},
		{"a role of 301 bytes", Validate(oneTask("a", "implementer "+role), d), 0, "a", cut(role) + ",", 1},
		{"a default key of 301 bytes", defaultRefusals(t, "implementer acceptance:"+role), 0, DefaultTask, cut(role) + ".", 1},
		{"a key of 301 bytes past an agent's name", Validate(oneTask("a", "implementer reviewer:"+role), d), 0, "a", cut(role) + ",", 1},
		{"a role block's id of 301 bytes", Validate(Plan{Roles: []PlanRole{{Name: role}}, Tasks: []Task{{ID: "a", Steps: []Step{{Role: "implementer"}}}}}, d), 0, "", cut(role) + ",", 1},
		{"a default role of 301 bytes at two steps", defaultRefusals(t, "implementer "+role+" "+role), 0, DefaultTask, cut(role) + " at steps 2 and 3.", 1},
		{"a default step of 308 bytes read before the implementer", defaultRefusals(t, "tester:"+role+" implementer"), 0, DefaultTask, cut("tester:"+role) + ",", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.got) <= tc.at {
				t.Fatalf("the reasons %.400q hold no reason %d", tc.got, tc.at+1)
			}
			reason := tc.got[tc.at]
			if reason.Task != tc.task || !strings.Contains(reason.Reason, tc.quote) || len(reason.Reason) > 300+tc.quotes*len(tc.quote) {
				t.Fatalf("reason %d is %.400q of task %q, want one of task %q quoting %.200q within 300 bytes of it", tc.at+1, reason.Reason, reason.Task, tc.task, tc.quote)
			}
			if count := strings.Count(reason.Reason, strings.TrimSuffix(tc.quote, ",")); count != tc.quotes {
				t.Errorf("reason %d names the quote %d times, want %d: %.600q", tc.at+1, count, tc.quotes, reason.Reason)
			}
		})
	}
	for _, edge := range quoteBoundaryCases() {
		t.Run("a need "+edge.name, func(t *testing.T) {
			redacted := redact.URLCredentials(edge.word)
			kept, cut := wholePrefixAtMost(redacted, MostQuotedBytes)
			want := "needs " + kept + ","
			if cut {
				want = fmt.Sprintf("%s… (cut from %d bytes),", kept, len(redacted))
			}
			got := Validate(planOf(t, 1, taskNeeding("a", edge.word)), d)
			if len(got) == 0 || got[0].Task != "a" || !strings.Contains(got[0].Reason, want) {
				t.Fatalf("Validate of %s, %d bytes before redaction and %d after, = %.400q, want a reason of task a quoting %q",
					edge.name, len(edge.word), len(redacted), got, want)
			}
		})
	}
	for _, tc := range []struct {
		name   string
		blocks []Block
		quote  string
	}{
		{"one id of 301 bytes on two blocks", []Block{{ID: role, Type: RoleBlockType}, taskNeeding(role)}, cut(role)},
		{"a step of 301 bytes outside the grammar", []Block{{ID: "a", Type: TaskBlockType, Attributes: map[string]string{"steps": "implementer " + strings.ToUpper(role)}}}, cut(strings.ToUpper(role))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := FromBlocks("plan-md", planDocument, 1, tc.blocks)
			if err == nil || !strings.Contains(err.Error(), tc.quote) || len(err.Error()) > 300+len(tc.quote) {
				t.Fatalf("FromBlocks = %.600v, want one error within 300 bytes of the quote %.200q", err, tc.quote)
			}
		})
	}
	for _, tc := range []struct {
		name  string
		id    string
		taken bool
	}{
		{"an id of TaskIDMax", "a" + strings.Repeat("0", steprecord.TaskIDMax-1), true},
		{"an id one byte past it", "a" + strings.Repeat("0", steprecord.TaskIDMax), false},
		{"an id with a dot", "a.b", false},
		{"an id with a capital", "A", false},
		{"an id of 900 KB", strings.Repeat("a", 900<<10), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := FromBlocks("plan-md", planDocument, 1, []Block{taskNeeding(tc.id)})
			if tc.taken != (err == nil) || err != nil && (len(err.Error()) > 500 ||
				!strings.Contains(err.Error(), "the task "+quoted(tc.id)+" has an id") || !strings.Contains(err.Error(), "lowercase letters, digits and hyphens")) {
				t.Fatalf("FromBlocks(an id of %d bytes) = %.600v, want taken %v, or one reason within 500 bytes stating the form", len(tc.id), err, tc.taken)
			}
		})
	}
}

type quoteBoundaryCase struct {
	name string
	word string
}

func quoteBoundaryCases() []quoteBoundaryCase {
	const boundarySpan = 8
	cases := []quoteBoundaryCase{}
	for total := MostQuotedBytes - boundarySpan; total <= MostQuotedBytes+boundarySpan; total++ {
		for _, char := range []string{"x", "é", "€", "𝄞"} {
			if total < MostQuotedBytes && total >= len(char) {
				start := total - len(char)
				cases = append(cases, quoteBoundaryCase{
					name: fmt.Sprintf("%d bytes, a %d-byte character ending at byte %d", total, len(char), total),
					word: strings.Repeat("a", start) + char,
				})
			}
			for start := max(0, MostQuotedBytes-len(char)); start <= MostQuotedBytes; start++ {
				suffix := total - start - len(char)
				if suffix < 0 {
					continue
				}
				cases = append(cases, quoteBoundaryCase{
					name: fmt.Sprintf("%d bytes, a %d-byte character at byte %d", total, len(char), start),
					word: strings.Repeat("a", start) + char + strings.Repeat("z", suffix),
				})
			}
		}
	}
	cases = append(cases,
		quoteBoundaryCase{
			name: "a malformed-byte run at the bound",
			word: strings.Repeat("a", MostQuotedBytes-boundarySpan) + strings.Repeat("\x80", boundarySpan*2),
		},
		quoteBoundaryCase{
			name: "a URL redacted under the bound",
			word: "https://" + strings.Repeat("u", MostQuotedBytes+boundarySpan*2) + "@h.example/p",
		},
	)
	return cases
}

func wholePrefixAtMost(text string, limit int) (string, bool) {
	if len(text) <= limit {
		return text, false
	}
	end := 0
	for at := range text {
		if at > limit {
			break
		}
		end = at
	}
	return text[:end], true
}

func TestFromBlocksHoldsATaskIDToDispatchsForm(t *testing.T) {
	for _, id := range []string{"a", "0", "default", "a-b", "01a1edce-23dd-726e-b804-626dd5bb3957",
		strings.Repeat("a", steprecord.TaskIDMax), strings.Repeat("a", steprecord.TaskIDMax+1),
		"a.b", "A", "-a", "a b", "a_b", ""} {
		t.Run(fmt.Sprintf("%.32q of %d bytes", id, len(id)), func(t *testing.T) {
			_, err := FromBlocks("plan-md", planDocument, 1, []Block{taskNeeding(id)})
			if want := steprecord.TaskIDHolds(id); want != (err == nil) {
				t.Fatalf("FromBlocks(%.64q) = %.300v, and steprecord.TaskIDHolds says %t", id, err, want)
			}
			if err != nil && id != "" && !strings.Contains(err.Error(), steprecord.TaskIDRule) {
				t.Errorf("the reason %.300q does not state the rule %q", err.Error(), steprecord.TaskIDRule)
			}
		})
	}
}

var plantedUser = strings.Repeat("planted-reader-", 20)

var (
	plantedURL  = "https://" + plantedUser + "@h.example/" + strings.Repeat("p", 200)
	redactedURL = redact.URLCredentials(plantedURL)
)

func credentialIn(text string) string {
	for at := 0; at+6 <= len(plantedUser); at++ {
		if part := plantedUser[at : at+6]; strings.Contains(text, part) {
			return part
		}
	}
	return ""
}

func TestAReasonQuotesNoByteOfAURLsCredential(t *testing.T) {
	d := Deployment{Roles: BuiltinRoles()}
	implementer := Step{Role: "implementer"}
	withSteps := func(steps ...Step) Plan { return Plan{Tasks: []Task{{ID: "a", Steps: steps}}} }
	cut := func(word string) string {
		return fmt.Sprintf("%s… (cut from %d bytes)", word[:MostQuotedBytes], len(word))
	}
	quote := cut(redactedURL)
	for _, tc := range []struct {
		name  string
		got   []Refusal
		task  string
		quote string
	}{
		{"a need", Validate(planOf(t, 1, taskNeeding("a", plantedURL)), d), "a", quote},
		{"a role nobody defines", Validate(withSteps(implementer, Step{Role: plantedURL}), d), "a", quote},
		{"a role block's id", Validate(Plan{Roles: []PlanRole{{Name: plantedURL}}, Tasks: []Task{{ID: "a", Steps: []Step{implementer}}}}, d), "", quote},
		{"a key acceptance does not take", DefaultStepRefusals([]Step{implementer, {Role: "acceptance", Key: plantedURL}}, d), DefaultTask, quote},
		{"a key longer than an agent's name", Validate(withSteps(implementer, Step{Role: "reviewer", Key: plantedURL}), d), "a", quote},
		{"a default role at two steps", DefaultStepRefusals([]Step{implementer, {Role: plantedURL}, {Role: plantedURL}}, d), DefaultTask, quote},
		{"a default step read before the implementer", DefaultStepRefusals([]Step{{Role: "tester", Key: plantedURL}, implementer}, d), DefaultTask, cut("tester:" + redactedURL)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if len(tc.got) == 0 || !slices.ContainsFunc(tc.got, func(r Refusal) bool { return r.Task == tc.task && strings.Contains(r.Reason, tc.quote) }) {
				t.Fatalf("the reasons %.1000q, want one of task %q quoting %.300q", tc.got, tc.task, tc.quote)
			}
			for _, reason := range tc.got {
				if part := credentialIn(reason.Reason); part != "" {
					t.Errorf("the reason %.1000q holds %q of the URL's credential", reason.Reason, part)
				}
			}
		})
	}
	for _, tc := range []struct {
		name   string
		blocks []Block
	}{
		{"one id on two blocks", []Block{{ID: plantedURL, Type: RoleBlockType}, {ID: plantedURL, Type: TaskBlockType}}},
		{"a task id outside the form", []Block{taskNeeding(plantedURL)}},
		{"a step outside the grammar", []Block{{ID: "a", Type: TaskBlockType, Attributes: map[string]string{"steps": plantedURL}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := FromBlocks("plan-md", planDocument, 1, tc.blocks)
			if err == nil || !strings.Contains(err.Error(), quote) {
				t.Fatalf("FromBlocks = %.1000v, want an error quoting %.300q", err, quote)
			}
			if part := credentialIn(err.Error()); part != "" {
				t.Errorf("the error %.1000q holds %q of the URL's credential", err.Error(), part)
			}
			if raw := strconv.Itoa(len(plantedURL)); strings.Contains(err.Error(), raw) {
				t.Errorf("the error %.1000q names %s, the length of the word with its credential", err.Error(), raw)
			}
		})
	}
}

func TestPlanSlotNamesAreCheckedOnlyForKubernetes(t *testing.T) {
	p := oneTask("a", "implementer probe-")
	p.Roles = []PlanRole{{Name: "probe-", Type: TypeTesting}}
	pods := Deployment{Roles: BuiltinRoles(), PodSlots: true}
	want := []Refusal{{Reason: "the role probe- has the agent probe-, whose name Kubernetes cannot use for a physical slot: its volume names and annotation keys must end in a letter or digit."}}
	if got := Validate(p, pods); !reflect.DeepEqual(got, want) {
		t.Fatalf("Validate under Kubernetes with no operator volumes = %+v, want %+v", got, want)
	}
	if got := Validate(p, Deployment{Roles: BuiltinRoles(), GHDirBesideFiles: true}); len(got) != 0 {
		t.Fatalf("tmux refused the shared role grammar: %+v", got)
	}
	if got := AssignedSlotRefusals(p, pods, map[claim.Agent]claim.Role{"probe-": "probe-"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("the assigned invalid slot = %+v, want %+v", got, want)
	}
	if got := AssignedSlotRefusals(p, pods, map[claim.Agent]claim.Role{"probe--2": "probe-"}); len(got) != 0 {
		t.Fatalf("the valid numbered slot was refused: %+v", got)
	}
}
