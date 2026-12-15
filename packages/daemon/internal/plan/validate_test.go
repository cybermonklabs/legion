package plan

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/steprecord"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// yet ends each refusal of something a later release carries out.
const yet = " This release of Legion does not carry it out yet."

// builtin is the deployment of Legion's own roles alone.
var builtin = Deployment{Roles: BuiltinRoles()}

// planDocument is the plan document of these tests, ACME-1's plan.md, as a reference to one of its
// blocks names it (FromBlocks, ParentOf).
const planDocument = "dispatch://ACME-1/artifact/plan-md"

// Listed prints only the supplied safe list; an omitted display list never exposes raw membership.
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
	d.ModelsShown = []string{"m-one", "roles.checker.model", "models entry 2"}
	if got, want := d.Listed(), "it lists m-one, roles.checker.model, models entry 2"; got != want {
		t.Fatalf("Listed() = %q, want %q", got, want)
	}
}

// What no release carries out, as this release checks it: a step that names a role neither the
// deployment nor the plan defines is refused, naming the step, its task and the role. Validate
// refuses no plan for a step that it lacks, so each plan of Legion's own roles passes it whatever
// steps it leaves out; a task with no implementer step, and a tester, reviewer or acceptance step
// with no implementer before it, are what this release does not carry out yet, and Supported
// refuses them. The control is in the second half: a validator that also required a reviewer
// step would refuse `implementer tester`, and one that required a tester would refuse
// `implementer reviewer`.
func TestValidateRefusesARoleThatNobodyDefines(t *testing.T) {
	d := Deployment{Roles: BuiltinRoles()}
	r := Validate(oneTask("a", "implementer prober"), d)
	want := Refusal{Task: "a", Reason: "step 2 of task a names the role prober, which neither the deployment nor the plan defines."}
	if len(r) != 1 || r[0] != want {
		t.Fatalf("got %+v, want %+v", r, want)
	}
	for _, taken := range []Plan{oneTask("a", "implementer tester"), oneTask("a", "implementer reviewer"), oneTask("a", "implementer")} {
		if r := Validate(taken, d); len(r) != 0 {
			t.Fatalf("%v refused: %+v", taken, r)
		}
	}
	// architect, merger and controller are no roles of a step: Legion's step roles are five, and a deployment adds its own.
	for _, role := range []string{"architect", "merger", "controller"} {
		r := Validate(oneTask("a", "implementer "+role), d)
		want := Refusal{Task: "a", Reason: "step 2 of task a names the role " + role + ", which neither the deployment nor the plan defines."}
		if len(r) != 1 || r[0] != want {
			t.Fatalf("Validate(implementer %s) = %+v, want %+v", role, r, want)
		}
	}
	// A role named at two steps is one cause, refused once at its first step.
	if r := Validate(oneTask("a", "prober implementer prober"), d); !reflect.DeepEqual(r, []Refusal{
		{Task: "a", Reason: "step 1 of task a names the role prober, which neither the deployment nor the plan defines."},
	}) {
		t.Fatalf("Validate(prober implementer prober) = %+v", r)
	}
	// A role the plan's own role block defines is defined (Supported takes the role block too).
	defined := oneTask("a", "implementer prober")
	defined.Roles = []PlanRole{{Name: "prober", Type: TypeTesting}}
	if r := Validate(defined, d); len(r) != 0 {
		t.Fatalf("Validate(a role the plan defines) = %+v, want none", r)
	}
}

// No plan step is the architect's: Validate refuses a step whose role word is architect, a name
// Legion holds (LegionNames), whether the plan's role blocks leave it undefined or define it. The
// record's SQL map of a role to the phase it runs as reads a plan step's role word beside a run's
// role (its stepRolePhasesSQL), and there architect, the role of the owner's acceptance run, runs as
// accepting, where RunsAs answers step; so a plan step of the architect would stand at another phase
// in SQL than in Go. The control is the owner's acceptance itself, `acceptance:owner`, whose run is
// the architect's and which Validate takes. Its controls are Validate taking architect as a defined
// step role, which fails the first case, and roleReasons dropping IsLegionName, which fails the
// second.
func TestValidateRefusesAStepWhoseRoleIsTheArchitect(t *testing.T) {
	t.Parallel()
	if !IsLegionName(string(claim.RoleArchitect)) {
		t.Fatalf("IsLegionName(%s) = false, want it among Legion's names: the case's premise", claim.RoleArchitect)
	}
	undefined := oneTask("a", "implementer architect")
	if got, want := Validate(undefined, builtin), []Refusal{{Task: "a",
		Reason: "step 2 of task a names the role architect, which neither the deployment nor the plan defines."}}; !reflect.DeepEqual(got, want) {
		t.Errorf("Validate(implementer architect) = %+v, want %+v", got, want)
	}
	defined := oneTask("a", "implementer architect")
	defined.Roles = []PlanRole{{Name: string(claim.RoleArchitect), Type: TypeTesting}}
	want := "the plan defines the role architect, which the deployment or Legion defines already; a role of a plan takes a name of its own."
	if got := Validate(defined, builtin); !slices.ContainsFunc(got, func(r Refusal) bool { return r.Reason == want }) {
		t.Errorf("Validate(implementer architect, with a role block of architect) = %+v, want the refusal %q", got, want)
	}
	if got := Validate(oneTask("a", "implementer acceptance:owner"), builtin); len(got) != 0 {
		t.Errorf("Validate(implementer acceptance:owner) = %+v, want none: the owner's acceptance is a step of Legion's own role", got)
	}
}

// A role the plan defines is never named as a second or later agent of another role
// (claim.NumberedAgentName), Legion's, the deployment's or the plan's own, and its own such agent
// is never named as a role of the deployment: an agent of each role would hold one claim. Each
// cause is refused once, naming the role the plan defines. The control is a plan whose roles only
// look numbered or hold another role's name, which Validate takes.
func TestValidateRefusesARoleNamedAsAnotherRolesNumberedAgent(t *testing.T) {
	t.Parallel()
	withBlocks := func(blocks ...string) Plan {
		p := oneTask("a", "implementer")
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
		{"a second agent of the deployment's role", withBlocks("checker-2"), withRole("checker", TypeTesting),
			"the plan defines the role checker-2, the name Legion gives a second or later agent of the role checker" + held},
		{"a third agent of a role the plan defines after it", withBlocks("prober-3", "prober"), builtin,
			"the plan defines the role prober-3, the name Legion gives a second or later agent of the role prober" + held},
		{"a role of the deployment named as a second agent of the plan's role", withBlocks("prober"), withRole("prober-2", TypeTesting),
			"the plan defines the role prober, whose second or later agent Legion would name prober-2, the deployment's role" + held},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if r, want := Validate(tc.plan, tc.d), []Refusal{{Reason: tc.want}}; !reflect.DeepEqual(r, want) {
				t.Fatalf("Validate =\n%+v\nwant\n%+v", r, want)
			}
		})
	}
	control := withBlocks("security-reviewer", "planner2", "code-checker", "checker-1", "planner-02")
	if r := Validate(control, withRole("checker", TypeTesting)); len(r) != 0 {
		t.Fatalf("Validate(roles no agent of another role takes) = %+v, want none", r)
	}
}

// A plan with no task block gives Legion no work, and Validate refuses it with the one reason no
// later release lifts, so the route answers it as each other plan Legion does not take. The
// control: a plan of one block with no `steps` is taken.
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

// Legion takes a plan of several tasks: the plan of two tasks where b needs a, the plan of tasks a
// to e, where c needs b, d needs a and c, and e needs d, and the plan of two tasks that no task
// needs, each of which merges by itself, are each answered no reason by either check (Refusals).
// A cycle, a task that needs itself and a need that names no task are each refused by Validate's
// reason alone.
//
// The fault it catches is a validator that refuses several tasks that merge by themselves.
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

// Legion accepts either value on a one-task plan. The task still merges as the plan's sink.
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

// Each cause this release does not carry out yet (Supported), with its exact text and its task.
// Each cause gets one reason, so a plan with two causes gets two. The taken plans keep the
// implementer before each tester, reviewer and acceptance step, and the other steps at any place,
// and one of them names a key on a role but acceptance.
func TestSupportedRefusesWhatThisReleaseDoesNotCarryOut(t *testing.T) {
	t.Parallel()
	implementer, _ := ParseSteps("implementer")
	withTask := func(task Task) Plan { return Plan{Tasks: []Task{task}} }
	for _, tc := range []struct {
		name string
		plan Plan
		want []Refusal
	}{
		{name: "three tasks that no task needs, each of which merges by itself", plan: Plan{Tasks: []Task{
			{ID: "a", Steps: implementer}, {ID: "b", Steps: implementer}, {ID: "c"},
		}}},
		// c is needed by a reference to its block in the plan's own document (planDocument): a
		// reference into another document or issue names no task of this plan (resolveNeeds). a
		// alone is needed by no task, so the plan is taken.
		{name: "needs that lead to one task", plan: planOf(t, 1, taskNeeding("a", "b", "dispatch://ACME-1/artifact/plan-md#b-c"), taskNeeding("b"), taskNeeding("c"))},
		{name: "a step that reads a pull request before the implementer", plan: oneTask("a", "reviewer implementer"),
			want: []Refusal{{Task: "a", Reason: "step 1 of task a names reviewer, and no step before it names the role implementer, whose pull request reviewer reads; a role of this deployment that reports pass or fail needs none." + yet}}},
		{name: "a task that needs no task and has no implementer", plan: oneTask("a", "tester reviewer"), want: []Refusal{
			{Task: "a", Reason: "step 1 of task a names tester, whose step reads a pull request, and task a has no step implementer and needs no task, so it has no pull request to read." + yet},
			{Task: "a", Reason: "step 2 of task a names reviewer, whose step reads a pull request, and task a has no step implementer and needs no task, so it has no pull request to read." + yet},
		}},
		{name: "a role two times in a task", plan: oneTask("a", "implementer reviewer reviewer"),
			want: []Refusal{{Task: "a", Reason: "task a names the role reviewer at steps 2 and 3." + yet}}},
		{name: "acceptance with no key", plan: oneTask("a", "implementer acceptance"),
			want: []Refusal{{Task: "a", Reason: "step 2 of task a names acceptance with no key, which asks for a fresh agent of the role acceptance." + yet}}},
		{name: "the key owner on a role but acceptance", plan: oneTask("a", "implementer:owner"),
			want: []Refusal{{Task: "a", Reason: "step 1 of task a names the key owner." + yet}}},
		{name: "a key on acceptance but owner", plan: oneTask("a", "implementer acceptance:r"),
			want: []Refusal{{Task: "a", Reason: "step 2 of task a names the key r." + yet}}},
		{name: "owner", plan: withTask(Task{ID: "f", Owner: "architect"}),
			want: []Refusal{{Task: "f", Reason: "task f names owner." + yet}}},
		{name: "a part of a task", plan: withTask(Task{ID: "f1", PartOf: "f", Steps: implementer}),
			want: []Refusal{{Task: "f1", Reason: "task f1 is a part of task f." + yet}}},
		{name: "two causes in one task", plan: oneTask("a", "reviewer implementer reviewer"), want: []Refusal{
			{Task: "a", Reason: "task a names the role reviewer at steps 1 and 3." + yet},
			{Task: "a", Reason: "step 1 of task a names reviewer, and no step before it names the role implementer, whose pull request reviewer reads; a role of this deployment that reports pass or fail needs none." + yet},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Supported(tc.plan, builtin); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Supported =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}

	for _, steps := range []string{"implementer reviewer", "planner implementer tester reviewer acceptance:owner", "implementer acceptance:owner", "implementer", "implementer:cd reviewer"} {
		if r := Supported(oneTask("a", steps), builtin); len(r) != 0 {
			t.Fatalf("Supported(%s) = %+v, want none", steps, r)
		}
	}

	// Both checks run, so a plan with causes of each kind gets the reasons of both, as one refusal.
	twoTasks := oneTask("a", "implementer prober")
	readsFirst, _ := ParseSteps("reviewer implementer")
	twoTasks.Tasks = append(twoTasks.Tasks, Task{ID: "b", Steps: readsFirst})
	got := append(Supported(twoTasks, builtin), Validate(twoTasks, builtin)...)
	want := []Refusal{
		{Task: "b", Reason: "step 1 of task b names reviewer, and no step before it names the role implementer, whose pull request reviewer reads; a role of this deployment that reports pass or fail needs none." + yet},
		{Task: "a", Reason: "step 2 of task a names the role prober, which neither the deployment nor the plan defines."},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("two tasks and prober =\n%+v\nwant\n%+v", got, want)
	}
}

// Keys identify agents across roles. Only the owner's acceptance uses the key owner.
func TestAKeyOtherThanOwnerIsTaken(t *testing.T) {
	t.Parallel()
	if got := Supported(oneTask("t", "implementer:a tester:a reviewer"), builtin); len(got) != 0 {
		t.Fatalf("Supported = %v, want none", got)
	}
	if got := Supported(oneTask("t", "implementer:owner reviewer"), builtin); len(got) != 1 || got[0].Reason != "step 1 of task t names the key owner."+yet {
		t.Fatalf("Supported = %v, want the key owner refused", got)
	}
	wantAcceptance := []Refusal{
		{Task: "t", Reason: "step 2 of task t names the key a." + yet},
	}
	if got := Supported(oneTask("t", "implementer:a acceptance:a"), builtin); !reflect.DeepEqual(got, wantAcceptance) {
		t.Fatalf("Supported =\n%+v\nwant\n%+v", got, wantAcceptance)
	}
}

// A key holds at most MostKeyBytes, the most an agent's name holds.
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
	if r := Refusals(oneTask("a", "implementer acceptance:"+past), d); len(r) != 2 || r[1] != want[0] {
		t.Fatalf("Refusals of a long key on acceptance = %+v, want Supported's key and then the length of its own", r)
	}
}

// Validate refuses each role of a plan that Legion cannot run, each with its own reason: a name
// Dispatch's step record cannot hold, a name the deployment or Legion holds already, a type the
// step record cannot hold, and a model the deployment does not list, at the first step of each task
// that names the role, or for the whole plan where no step names it. A name nothing holds (agent,
// owner), a type no list holds, a role with no type or no model, and a prompt of 900,000 bytes are
// taken: the launch's own bound decides a prompt.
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
		return []Refusal{{Task: "", Reason: "the plan defines the role " + name + ", which the deployment or Legion defines already; a role of a plan takes a name of its own."}}
	}
	// tmux keeps a claim's GitHub directory beside its files as `<claim>-gh`; a pod keeps it in a
	// volume of its own, and carries the operator's pod volumes beside its slots' volumes.
	tmux := func(roles ...string) Deployment {
		d := Deployment{Roles: BuiltinRoles(), Models: listing.Models, ModelsShown: listing.ModelsShown, GHDirBesideFiles: true}
		for _, name := range roles {
			d.Roles[name] = RoleDef{Name: name, Type: TypeTesting}
		}
		return d
	}
	// A row a pod takes carries a pod volume no slot's volume is named for, so the check reads every
	// slot of the plan before it takes it.
	const otherVolume = "gh-other"
	pods := func(roles []string, volumes ...string) Deployment {
		d := tmux(roles...)
		d.GHDirBesideFiles, d.PodVolumes = false, volumes
		return d
	}
	const fails = ": the claim of that role would write its file where the directory is, and the later of the two to launch fails."
	ghTaken := func(role, agent string) []Refusal {
		return []Refusal{{Reason: "the plan defines the role " + role + ", the name of the GitHub directory the tmux runtime keeps for the agent " + agent + " beside its files" + fails}}
	}
	ghOfAgent := func(role, agent string) []Refusal {
		return []Refusal{{Reason: "the role " + role + " has the agent " + agent + ", whose GitHub directory the tmux runtime keeps beside its files as " + agent +
			"-gh, the name of the deployment's role " + agent + "-gh" + fails}}
	}
	slotTaken := func(role, agent, volume string) []Refusal {
		return []Refusal{{Reason: "the role " + role + " has the agent " + agent + ", whose slot would hold the volume " + volume +
			", the name of a volume of the operator's pods (runtime.kubernetes.pod.volumes); Kubernetes refuses a pod with two volumes of one name."}}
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
		{name: "the name merger", plan: withRoles("implementer merger", PlanRole{Name: "merger", Type: TypeTesting}), want: collides("merger")},
		{name: "the name controller", plan: withRoles("implementer controller", PlanRole{Name: "controller", Type: TypeTesting}), want: collides("controller")},
		{name: "the name agent", plan: withRoles("implementer agent", PlanRole{Name: "agent", Type: TypeTesting})},
		{name: "the name owner", plan: withRoles("implementer owner", PlanRole{Name: "owner", Type: TypeTesting})},
		{name: "the role owner done by the owner", plan: withRoles("implementer owner:owner", PlanRole{Name: "owner", Type: TypeTesting})},
		{name: "a type with an upper-case letter", plan: withRoles("implementer prober", PlanRole{Name: "prober", Type: "Fuzzing"}),
			want: []Refusal{{Task: "", Reason: "the plan defines the role prober with the type Fuzzing, which" + form}}},
		{name: "a type of 33 characters", plan: withRoles("implementer prober", PlanRole{Name: "prober", Type: longType}),
			want: []Refusal{{Task: "", Reason: "the plan defines the role prober with the type " + longType + ", which" + form}}},
		{name: "a type no list holds", plan: withRoles("implementer prober", PlanRole{Name: "prober", Type: "fuzzing"})},
		{name: "no type", plan: withRoles("implementer prober", PlanRole{Name: "prober"})},
		{name: "a model the deployment does not list", plan: withRoles("implementer prober", PlanRole{Name: "prober", Type: TypeTesting, Model: "m-three"}),
			want: []Refusal{{Task: "a", Reason: "step 2 of task a names the role prober, whose model m-three the deployment does not list; it lists m-one, m-two."}}},
		{name: "a model of a deployment that lists none", plan: withRoles("implementer prober", PlanRole{Name: "prober", Type: TypeTesting, Model: "m-three"}),
			d:    Deployment{Roles: BuiltinRoles()},
			want: []Refusal{{Task: "a", Reason: "step 2 of task a names the role prober, whose model m-three the deployment does not list; it lists none."}}},
		{name: "a listed model", plan: withRoles("implementer prober", PlanRole{Name: "prober", Type: TypeTesting, Model: "m-two"})},
		{name: "no model", plan: withRoles("implementer prober", PlanRole{Name: "prober", Type: TypeTesting})},
		{name: "a model the deployment does not list, of a role no step names", plan: withRoles("implementer", PlanRole{Name: "spare", Type: TypeTesting, Model: "m-three"}),
			want: []Refusal{{Task: "", Reason: "the plan defines the role spare with the model m-three, which the deployment does not list; it lists m-one, m-two."}}},
		{name: "a prompt of 900,000 bytes", plan: withRoles("implementer prober", PlanRole{Name: "prober", Type: TypeTesting, Prompt: strings.Repeat("p", 900_000)})},
		{name: "a role named for the reviewer's GitHub directory, under tmux", plan: withRoles("implementer reviewer-gh", PlanRole{Name: "reviewer-gh", Type: TypeTesting}),
			d: tmux(), want: ghTaken("reviewer-gh", "reviewer")},
		{name: "a role named for the reviewer's GitHub directory, under kubernetes", plan: withRoles("implementer reviewer-gh", PlanRole{Name: "reviewer-gh", Type: TypeTesting}),
			d: pods(nil, otherVolume)},
		{name: "a role named for the merger's GitHub directory, under tmux", plan: withRoles("implementer merger-gh", PlanRole{Name: "merger-gh", Type: TypeTesting}),
			d: tmux(), want: ghTaken("merger-gh", "merger")},
		{name: "the owner's acceptance has no GitHub directory under tmux", plan: withRoles("implementer acceptance:owner", PlanRole{Name: "acceptance-gh", Type: TypeTesting}),
			d: tmux()},
		{name: "a role named for the GitHub directory of another role of the plan, under tmux", plan: withRoles("implementer cache cache-gh",
			PlanRole{Name: "cache", Type: TypeTesting}, PlanRole{Name: "cache-gh", Type: TypeTesting}),
			d: tmux(), want: ghTaken("cache-gh", "cache")},
		{name: "a role named for the GitHub directory of another role of the plan, under kubernetes", plan: withRoles("implementer cache cache-gh",
			PlanRole{Name: "cache", Type: TypeTesting}, PlanRole{Name: "cache-gh", Type: TypeTesting}),
			d: pods(nil, otherVolume)},
		{name: "a role named for the GitHub directory of a role of the deployment alone, under tmux", plan: withRoles("implementer cache-gh",
			PlanRole{Name: "cache-gh", Type: TypeTesting}),
			d: tmux("cache"), want: ghTaken("cache-gh", "cache")},
		{name: "a role named for the GitHub directory of no agent, under tmux", plan: withRoles("implementer prober-gh", PlanRole{Name: "prober-gh", Type: TypeTesting}),
			d: tmux()},
		{name: "a role whose GitHub directory a role of the deployment is named for, under tmux", plan: withRoles("implementer cache", PlanRole{Name: "cache", Type: TypeTesting}),
			d: tmux("cache-gh"), want: ghOfAgent("cache", "cache")},
		{name: "a role whose GitHub directory a role of the deployment is named for, under kubernetes", plan: withRoles("implementer cache", PlanRole{Name: "cache", Type: TypeTesting}),
			d: pods([]string{"cache-gh"}, otherVolume)},
		{name: "a role whose slot takes an operator's pod volume", plan: withRoles("implementer cache", PlanRole{Name: "cache", Type: TypeTesting}),
			d: pods(nil, "gh-cache"), want: slotTaken("cache", "cache", "gh-cache")},
		{name: "control: the role beside an operator's pod volume of another name", plan: withRoles("implementer cache", PlanRole{Name: "cache", Type: TypeTesting}), d: pods(nil, otherVolume)},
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

	// Legion's names are read off claim's lists and BuiltinRoles, so a role either adds is one: each
	// is refused as a name of a plan's role, and `owner` and a role of the plan's own are not. The
	// sub-owner's name and each name an issue pod uses for itself (claim.PodNames) are Legion's too.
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
		want := "the plan defines the role " + name + ", which the deployment or Legion defines already; a role of a plan takes a name of its own."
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

// Built-in claims reserve their directories even when neither the deployment's step roles nor
// the effective plan slots list them, including the architect and merger.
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

// Validate refuses a role of a plan whose name a role of the deployment has, as it refuses one whose
// name is Legion's: the deployment defines checker, so a plan that defines checker is refused,
// naming it, and a plan that defines critic, which nothing else defines, is taken. Checking only
// IsLegionName would miss the deployment's role (Deployment.Defines).
func TestValidateRefusesAPlanRoleNamedAfterARoleOfTheDeployment(t *testing.T) {
	roles := BuiltinRoles()
	roles["checker"] = RoleDef{Name: "checker", Type: TypeTesting, Backend: planRoleBackend}
	deployment := Deployment{Roles: roles, Models: []string{"m-one"}, ModelsShown: []string{"m-one"}}
	defining := func(name string) Plan {
		p := oneTask("a", "implementer "+name)
		p.Roles = []PlanRole{{Name: name, Type: TypeTesting, Model: "m-one"}}
		return p
	}
	want := []Refusal{{Task: "", Reason: "the plan defines the role checker, which the deployment or Legion defines already; a role of a plan takes a name of its own."}}
	if got := Validate(defining("checker"), deployment); !reflect.DeepEqual(got, want) {
		t.Errorf("Validate of a plan role named checker, a role of the deployment =\n%+v\nwant\n%+v", got, want)
	}
	if got := Validate(defining("critic"), deployment); got != nil {
		t.Errorf("Validate of a plan role named critic, which nothing else defines = %+v, want no refusal", got)
	}
}

// One agent runs on one model, so Validate refuses a key whose steps name roles of two models, at
// the first step that differs from the key's first, once for each key, and takes a key whose steps
// name roles of two harnesses. Two roles of no model run on one model, the deployment's default.
// The steps of no key are each an agent of their own. The owner does a step of the key owner in
// its own session, so only its model is compared with the role's, and a role on another harness is
// taken there.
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
		{name: "the owner on a role of another harness", plan: withRoles("implementer:owner"), backend: "claude"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Validate(tc.plan, deployment(tc.backend)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Validate =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

// Legion does not carry out an element, so Validate refuses an element that names what only a task
// carries out, `steps`, `owner`, `merges` or `issue`, and a task that needs an element. It refuses a task
// block whose Parent names an id that no typed block of the version holds. Each reason names the
// block and the cause, and none says "yet": no release carries any of them out. An element that
// names none of those attributes is taken, and so is a part that needs a part of its own task, a sibling.
//
// The faults are an element with steps taken, whose steps Legion never runs though the block
// names them, and a task that waits for an element, which never ends. The controls: Places with
// no answer of an element, where a block under a task with no sub-owner stands at the top, makes
// the element with steps a task of the plan, and its row fails; and a FromBlocks that leaves
// MissingParent empty fails the row of that parent.
func TestValidateRefusesWhatAnElementCannotBe(t *testing.T) {
	// block is a task block id under the block parent, with the attributes named in pairs.
	block := func(id, parent string, attributes ...string) Block {
		named := map[string]string{}
		for i := 0; i+1 < len(attributes); i += 2 {
			named[attributes[i]] = attributes[i+1]
		}
		return withParent(Block{ID: id, Type: TaskBlockType, Attributes: named, Text: "What block " + id + " says."}, parent)
	}
	a := block("a", "", "steps", "implementer")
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
		{name: "a task that needs an element", blocks: []Block{a, block("e1", "a"), block("h", "", "steps", "implementer", "needs", needWord("a")+" "+needWord("e1"))},
			want: []Refusal{{Task: "h", Reason: "task h needs " + needWord("e1") + ", which is an element of task a. Legion does not carry out an element, so a task cannot need one."}}},
		{name: "a parent that names an id the version does not hold", blocks: []Block{a, block("b", "gone", "steps", "implementer", "needs", needWord("a"))},
			want: []Refusal{{Task: "b", Reason: "task block b names gone as its parent, which no typed block of version 1 of the plan holds. " +
				"Name a typed block of this version in parent, or leave parent out."}}},
		{name: "an element that names no task-only attribute", blocks: []Block{a, block("e1", "a", "needs", needWord("a"))}},
		{name: "a part that needs a sibling part", blocks: []Block{block("f", "", "owner", "architect"), block("f1", "f", "steps", "implementer"),
			block("f2", "f", "steps", "implementer", "needs", needWord("f1"))}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Validate(planOf(t, 1, tc.blocks...), builtin); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Validate =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

// A task names its steps in any order. The planner stands at any place, and the tester, the
// reviewer and the owner's acceptance each come after the implementer, in any order among them. A
// role named at two steps stays refused in this release. The twin: today's line, the steps an
// issue with no plan rows runs, is taken.
func TestSupportedTakesStepsInAnyOrder(t *testing.T) {
	for _, steps := range []string{"implementer reviewer tester", "implementer tester reviewer", "implementer acceptance:owner reviewer",
		"implementer reviewer acceptance:owner tester", "implementer planner", "planner implementer reviewer", "implementer reviewer planner tester",
		"planner implementer tester reviewer acceptance:owner"} {
		p := oneTask("a", steps)
		if r := Refusals(p, builtin); len(r) != 0 {
			t.Fatalf("%s refused: %+v", steps, r)
		}
	}
	want := Refusal{Task: "a", Reason: "task a names the role tester at steps 2 and 4. This release of Legion does not carry it out yet."}
	if r := Supported(oneTask("a", "implementer tester reviewer tester"), builtin); len(r) != 1 || r[0] != want {
		t.Fatalf("got %+v", r)
	}
}

// A key can run steps of different roles. The stored run records the role separately from its claim.
func TestSupportedTakesAKeyOnTwoRoles(t *testing.T) {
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
			if got := Supported(oneTask("a", tc.steps), builtin); len(got) != 0 {
				t.Fatalf("Supported(%q) = %+v, want no refusal", tc.steps, got)
			}
		})
	}
}

// In a task with an implementer, the tester, the reviewer and the owner's acceptance read the pull
// request the implementer opens (hasOpenOrMergedPR, the one guard of a move on), so this release
// refuses a step of one of those roles before its task's implementer step, by its role and with its
// word as the plan writes it. The planner reads no pull request, so it stands anywhere.
func TestAStepThatReadsAPullRequestNeedsAnImplementerBeforeIt(t *testing.T) {
	for _, tc := range []struct{ steps, reason string }{
		{"tester implementer", "step 1 of task a names tester, and no step before it names the role implementer, whose pull request tester reads; a role of this deployment that reports pass or fail needs none."},
		{"reviewer implementer", "step 1 of task a names reviewer, and no step before it names the role implementer, whose pull request reviewer reads; a role of this deployment that reports pass or fail needs none."},
		{"acceptance:owner implementer", "step 1 of task a names acceptance:owner, and no step before it names the role implementer, whose pull request acceptance:owner reads; a role of this deployment that reports pass or fail needs none."},
		{"planner reviewer implementer", "step 2 of task a names reviewer, and no step before it names the role implementer, whose pull request reviewer reads; a role of this deployment that reports pass or fail needs none."},
	} {
		want := []Refusal{{Task: "a", Reason: tc.reason + yet}}
		if r := Supported(oneTask("a", tc.steps), builtin); !reflect.DeepEqual(r, want) {
			t.Fatalf("Supported(%s) =\n%+v\nwant\n%+v", tc.steps, r, want)
		}
	}
	if r := Supported(oneTask("a", "implementer planner"), builtin); len(r) != 0 {
		t.Fatalf("Supported(implementer planner) = %+v, want none", r)
	}
	// The plan `tester` alone needs no task, so it has no pull request, and its tester's step has
	// none to read.
	want := []Refusal{
		{Task: "a", Reason: "step 1 of task a names tester, whose step reads a pull request, and task a has no step implementer and needs no task, so it has no pull request to read." + yet},
	}
	if r := Supported(oneTask("a", "tester"), builtin); !reflect.DeepEqual(r, want) {
		t.Fatalf("Supported(tester) =\n%+v\nwant\n%+v", r, want)
	}
}

// stepsNeeding is a `plan_task` block id with the steps steps, whose `needs` names each task of
// needs by a reference to its block (needWord), and no `needs` when there are none.
func stepsNeeding(id, steps string, needs ...string) Block {
	words := make([]string, len(needs))
	for i, need := range needs {
		words[i] = needWord(need)
	}
	block := taskNeeding(id, words...)
	block.Attributes["steps"] = steps
	return block
}

// R24 of dispatch://INFRA-3570/spec: a step of testing or review attests the implementation steps
// of its task, and in a task that has none, each task that its task needs. So a task that needs
// other tasks may have no step implementer: its tester, reviewer or acceptance reads the pull
// request Legion opens for it. The spec's example plan is taken (tasks a and b `implementer
// reviewer`, c needing b and d needing a and c, both `implementer:cd reviewer:r`, and e needing d,
// `tester` alone), and so is a task of `reviewer acceptance:owner` that needs another. A task that
// needs no task and has no implementer has no pull request, so each step of it that reads one is
// refused (TestATaskWithNoPullRequestTakesStepsThatReadNone). A task that needs another and has no
// implementer, but whose step of a role of the deployment has the type implementation, is refused
// too: Legion opens a task's pull request only where it has no step of that type
// (record.StoredPlan.Implements), and its owner does the retro only there (record.OwnersRetro). A
// step that reads a pull request before its own task's implementer is still refused, in a task
// that needs another as in one that needs none.
//
// The faults it catches are the example plan refused for task e, which has no implementer (its
// control: every task with no implementer refused), and a task whose only step of the type
// implementation is a deployment role's taken (its control: stepReasons's `implementsAt > 0`
// read as false, under which `coder tester` needing a is taken).
func TestATaskThatNeedsAnotherTaskMayHaveNoImplementer(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		plan Plan
		want []Refusal
	}{
		{name: "the spec's example plan", plan: planOf(t, 1, stepsNeeding("a", "implementer reviewer"), stepsNeeding("b", "implementer reviewer"),
			stepsNeeding("c", "implementer:cd reviewer:r", "b"), stepsNeeding("d", "implementer:cd reviewer:r", "a", "c"),
			stepsNeeding("e", "tester", "d"))},
		{name: "a review and the owner's acceptance of the task it needs", plan: planOf(t, 1, stepsNeeding("a", "implementer"),
			stepsNeeding("b", "reviewer acceptance:owner", "a"))},
		{name: "a task that needs no task and has no implementer", plan: oneTask("a", "tester reviewer acceptance:owner"), want: []Refusal{
			{Task: "a", Reason: "step 1 of task a names tester, whose step reads a pull request, and task a has no step implementer and needs no task, so it has no pull request to read." + yet},
			{Task: "a", Reason: "step 2 of task a names reviewer, whose step reads a pull request, and task a has no step implementer and needs no task, so it has no pull request to read." + yet},
		}},
		{name: "a review before the implementer of a task that needs another", plan: planOf(t, 1, stepsNeeding("a", "implementer"),
			stepsNeeding("b", "reviewer implementer", "a")), want: []Refusal{
			{Task: "b", Reason: "step 1 of task b names reviewer, and no step before it names the role implementer, whose pull request reviewer reads; a role of this deployment that reports pass or fail needs none." + yet},
		}},
		{name: "a step of the deployment of the type implementation in a task that needs another", plan: planOf(t, 1, stepsNeeding("a", "implementer"),
			stepsNeeding("b", "coder tester", "a")), want: []Refusal{
			{Task: "b", Reason: "task b has no step implementer and names coder at step 1, a step of the type implementation: a task with no step implementer has no step of that type in this release." + yet},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Refusals(tc.plan, withRole("coder", TypeImplementation)); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Refusals(%s) =\n%+v\nwant\n%+v", tc.name, got, tc.want)
			}
		})
	}
}

// A task with no step implementer that needs no task has no pull request: Legion opens one only
// for a task that needs another (the daemon's openTaskPullRequest). Such a task is taken where none
// of its steps reads a pull request, as a root whose work all lands in its children gives the
// owner's acceptance alone, and each step of the tester or the reviewer in it is refused by its
// place, since neither has a pull request to read. Such a task is refused where another task needs
// it, since it pushes no work for that task to join. A step of the deployment's type
// implementation is refused there as in a task that needs another. The control: the base's rule,
// which refused every such task as noImplementer, refuses `acceptance:owner` alone.
func TestATaskWithNoPullRequestTakesStepsThatReadNone(t *testing.T) {
	t.Parallel()
	reads := func(at int, role string) Refusal {
		return Refusal{Task: "a", Reason: fmt.Sprintf("step %d of task a names %s, whose step reads a pull request, and task a has no step implementer and needs no task, so it has no pull request to read.", at, role) + yet}
	}
	for _, tc := range []struct {
		name string
		plan Plan
		want []Refusal
	}{
		{name: "the owner's acceptance alone", plan: oneTask("a", "acceptance:owner")},
		{name: "a planner and the owner's acceptance", plan: oneTask("a", "planner acceptance:owner")},
		{name: "a role of the deployment of the type testing", plan: oneTask("a", "checker acceptance:owner")},
		{name: "the tester", plan: oneTask("a", "tester"), want: []Refusal{reads(1, "tester")}},
		{name: "the reviewer after the owner's acceptance", plan: oneTask("a", "acceptance:owner reviewer"), want: []Refusal{reads(2, "reviewer")}},
		{name: "a role of the deployment of the type implementation", plan: oneTask("a", "coder acceptance:owner"), want: []Refusal{
			{Task: "a", Reason: "task a has no step implementer and names coder at step 1, a step of the type implementation: a task with no step implementer has no step of that type in this release." + yet},
		}},
		{name: "a task that another task needs", plan: planOf(t, 1, stepsNeeding("a", "planner"), stepsNeeding("b", "implementer reviewer", "a")), want: []Refusal{
			{Task: "a", Reason: "task a has no step implementer and needs no task, so it has no pull request, and a task that needs it has no work of it to join." + yet},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := withRole("checker", TypeTesting)
			d.Roles["coder"] = RoleDef{Name: "coder", Type: TypeImplementation}
			if got := Refusals(tc.plan, d); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Refusals(%s) =\n%+v\nwant\n%+v", tc.name, got, tc.want)
			}
		})
	}
}

// withRole is Legion's own roles and one role of the deployment, name, of type typ.
func withRole(name string, typ Type) Deployment {
	roles := BuiltinRoles()
	roles[name] = RoleDef{Name: name, Type: typ}
	return Deployment{Roles: roles}
}

// Legion's retro is done by the implementer in this release, so a task whose last step of the
// type implementation is a role of the deployment after the implementer is refused: its retro
// would go to that role's agent, which this release does not carry out. A role of the deployment
// of the type implementation before the implementer leaves the implementer the last step of that
// type, and is taken. The control: the same plan under a deployment whose coder does testing work
// is taken, so the refusal reads the type the deployment gives the role.
func TestARetroOfAnotherRoleIsNotCarriedOutYet(t *testing.T) {
	d := withRole("coder", TypeImplementation)
	want := []Refusal{{Task: "a", Reason: "task a names coder at step 2, a step of the type implementation after the step implementer at step 1, and Legion's retro is done by the implementer in this release. This release of Legion does not carry it out yet."}}
	if r := Supported(oneTask("a", "implementer coder"), d); !reflect.DeepEqual(r, want) {
		t.Fatalf("Supported(implementer coder) =\n%+v\nwant\n%+v", r, want)
	}
	for _, taken := range []struct {
		steps string
		d     Deployment
	}{
		{"coder implementer", d},
		{"implementer coder", withRole("coder", TypeTesting)},
	} {
		p := oneTask("a", taken.steps)
		if r := Refusals(p, taken.d); len(r) != 0 {
			t.Fatalf("Refusals(%s) under coder of type %s = %+v, want none", taken.steps, taken.d.Roles["coder"].Type, r)
		}
	}
}

// An owner can define a role in its plan: a role block is no cause of Supported, and a task whose
// step names that role, on a model the deployment lists, is taken by both checks.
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

// The retro is judged by the type a step's role has as the plan's steps name it (RolesOf), so a
// role the plan defines of the type implementation after the implementer is refused as one of
// the deployment is: its retro would go to that role's agent. Before the implementer it is taken,
// and so is the same role of the type testing after it.
func TestARetroOfARoleOfAPlanIsNotCarriedOutYet(t *testing.T) {
	withCoder := func(steps string, typ Type) Plan {
		p := oneTask("a", steps)
		p.Roles = []PlanRole{{Name: "coder", Type: typ}}
		return p
	}
	want := []Refusal{{Task: "a", Reason: "task a names coder at step 2, a step of the type implementation after the step implementer at step 1, and Legion's retro is done by the implementer in this release." + yet}}
	if r := Supported(withCoder("implementer coder", TypeImplementation), builtin); !reflect.DeepEqual(r, want) {
		t.Fatalf("Supported(implementer coder) with the plan's coder of the type implementation =\n%+v\nwant\n%+v", r, want)
	}
	for _, p := range []Plan{withCoder("coder implementer", TypeImplementation), withCoder("implementer coder", TypeTesting)} {
		if r := append(Supported(p, builtin), Validate(p, builtin)...); len(r) != 0 {
			t.Fatalf("Supported(%s) with the plan's coder of the type %s = %+v, want none", p.Tasks[0].Steps, p.Roles[0].Type, r)
		}
	}
}

// The refusal of a step that reads a pull request with no implementer step before it says that a
// role of the deployment, which reports pass or fail, needs none. It reads the role and never the
// type: a role of the deployment of the type review before the implementer is taken, where
// Legion's reviewer there is refused.
func TestAStepThatReadsAPullRequestNamesARoleOfTheDeploymentThatNeedsNone(t *testing.T) {
	d := withRole("critic", TypeReview)
	want := []Refusal{{Task: "a", Reason: "step 1 of task a names reviewer, and no step before it names the role implementer, whose pull request reviewer reads; a role of this deployment that reports pass or fail needs none. This release of Legion does not carry it out yet."}}
	if r := Supported(oneTask("a", "reviewer implementer"), d); !reflect.DeepEqual(r, want) {
		t.Fatalf("Supported(reviewer implementer) =\n%+v\nwant\n%+v", r, want)
	}
	p := oneTask("a", "critic implementer")
	if r := Refusals(p, d); len(r) != 0 {
		t.Fatalf("Refusals(critic implementer) = %+v, want none", r)
	}
}

// A role runs at most one step of a task: a role of the deployment named at two steps is refused
// as Legion's own roles are, so neither an owner's plan (api's register_plan) nor a project's
// default steps (config's checkDefaultSteps), the two writers of a task's steps, can name one. The
// daemon reads the role of the step a task stands at from that step's run (record.Issue.RunWorkerAt),
// which names one step only while this holds. The control: the same deployment's
// plan that names the role once, beside another role of the deployment, is taken.
func TestARoleOfTheDeploymentAtTwoStepsIsRefused(t *testing.T) {
	d := withRole("checker", TypeTesting)
	d.Roles["linter"] = RoleDef{Name: "linter", Type: TypeTesting}
	want := []Refusal{{Task: "a", Reason: "task a names the role checker at steps 2 and 4." + yet}}
	if r := Supported(oneTask("a", "implementer checker linter checker"), d); !reflect.DeepEqual(r, want) {
		t.Fatalf("Supported(implementer checker linter checker) =\n%+v\nwant\n%+v", r, want)
	}
	p := oneTask("a", "implementer checker linter")
	if r := Refusals(p, d); len(r) != 0 {
		t.Fatalf("Refusals(implementer checker linter) = %+v, want none", r)
	}
}

// numbered is count words, prefix then a number of five digits from 1, so no word holds another.
func numbered(prefix string, count int) []string {
	words := make([]string, count)
	for i := range words {
		words[i] = fmt.Sprintf("%s%05d", prefix, i+1)
	}
	return words
}

// shown is a reason a refusal holds: one of task that names item, or, where count is above 0, one
// of the whole plan that counts the rest of a kind of cause.
type shown struct {
	task, item string
	count      int
}

// naming is one reason of task for each item, each naming it, in order.
func naming(task string, items ...string) []shown {
	reasons := make([]shown, len(items))
	for i, item := range items {
		reasons[i] = shown{task: task, item: item}
	}
	return reasons
}

// counting is the reason that counts count more causes of a kind.
func counting(count int) []shown { return []shown{{count: count}} }

// One refusal of a plan (Refusals: Supported's reasons, then Validate's, as every caller reads
// them) names the first MostReasons causes of each kind in the order the checks find them, and
// right after the last of them one more reason, of the whole plan, counts the rest of that kind,
// so the number of its reasons does not grow with the plan and no kind pushes another out. Each
// check that finds a cause for each item of the plan is held to it: a `needs` word that names no
// task, a role nobody defines, a step's key, a step that reads a pull request with no implementer
// before it, and a step of the type implementation after the implementer's. A kind with
// MostReasons causes or fewer is named whole. Each kind has its own bound, so a cycle is named
// whatever else the plan has, and the reasons named keep the order the checks find them in, the
// dropped ones left out. Each case holds the task and the word or step each reason names, and each
// count, in order; none holds a sentence. The fault is a refusal that names every cause, or one
// bound for the whole refusal, under which the plan of a ring of 22 tasks, each needing a word that
// names no task, names 20 of those words and counts its cycle among the rest. The control is
// reasons.add with its bound taken out, under which each case past the bound names every cause.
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
	// stepAt names the steps from 1 to count, as a reason of a step names it.
	stepAt := func(count int) []string {
		words := make([]string, count)
		for i := range words {
			words[i] = fmt.Sprintf("step %d of", i+1)
		}
		return words
	}
	implementer := []string{"implementer"}
	// ringOf is count tasks t01 to t<count>, each needing the next, the last needing t01, and each
	// needing x<its id>, a word that names no task, with the reasons of the first MostReasons such
	// words; the one set of tasks that need each other follows them.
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
	// selves is 21 tasks s01 to s21, each needing itself: 21 sets of one task, each named by the
	// reason of its set, `needs itself: s01 needs s01`.
	var selves []Block
	var selfSets []shown
	for i := 1; i <= 21; i++ {
		id := fmt.Sprintf("s%02d", i)
		selves = append(selves, taskNeeding(id, id))
		if i <= MostReasons {
			selfSets = append(selfSets, shown{task: id, item: "needs itself: " + id + " needs " + id})
		}
	}
	// mixed is task a with 25 words that name no task and two roles nobody defines, then task b
	// with 3 such words and one such role. The checks find them in that order (Validate's loop over
	// the tasks), so the 21st to 28th words are dropped, and b's role comes after a's.
	mixed := planOf(t, 1,
		Block{ID: "a", Type: TaskBlockType, Attributes: map[string]string{"steps": "implementer r00001 r00002", "needs": strings.Join(numbered("x", 25), " ")}},
		Block{ID: "b", Type: TaskBlockType, Attributes: map[string]string{"steps": "implementer r00003", "needs": strings.Join(numbered("y", 3), " ")}})
	const past = MostReasons + 7
	// coders are roles the deployment defines of the type implementation: each step of one after
	// the implementer is a cause of its own.
	coders := numbered("coder", past)
	for _, coder := range coders {
		d.Roles[coder] = RoleDef{Name: coder, Type: TypeImplementation}
	}
	for _, tc := range []struct {
		name string
		plan Plan
		want []shown
	}{
		{name: "needs words that name no task, past the bound", plan: planOf(t, 1, taskNeeding("a", numbered("x", past)...)),
			want: slices.Concat(naming("a", numbered("x", MostReasons)...), counting(7))},
		{name: "needs words that name no task, at the bound", plan: planOf(t, 1, taskNeeding("a", numbered("x", MostReasons)...)),
			want: naming("a", numbered("x", MostReasons)...)},
		{name: "roles nobody defines, past the bound", plan: steps(implementer, numbered("r", past)),
			want: slices.Concat(naming("a", numbered("r", MostReasons)...), counting(7))},
		{name: "roles nobody defines, at the bound", plan: steps(implementer, numbered("r", MostReasons)),
			want: naming("a", numbered("r", MostReasons)...)},
		// Each step acceptance:kNNNNN names a key this release does not take on acceptance, and
		// then the role acceptance is named at two steps.
		{name: "keys, past the bound", plan: steps(implementer, keyed("acceptance", numbered("k", past))),
			want: slices.Concat(naming("a", numbered("k", MostReasons)...), counting(7), naming("a", "acceptance at steps 2 and 3"))},
		{name: "keys, at the bound", plan: steps(implementer, keyed("acceptance", numbered("k", MostReasons))),
			want: slices.Concat(naming("a", numbered("k", MostReasons)...), naming("a", "acceptance at steps 2 and 3"))},
		// The role tester is named at two steps, and then each tester step has no implementer before it.
		{name: "steps with no implementer before them, past the bound", plan: steps(testers(past), implementer),
			want: slices.Concat(naming("a", "tester at steps 1 and 2"), naming("a", stepAt(MostReasons)...), counting(7))},
		{name: "steps with no implementer before them, at the bound", plan: steps(testers(MostReasons), implementer),
			want: slices.Concat(naming("a", "tester at steps 1 and 2"), naming("a", stepAt(MostReasons)...))},
		{name: "steps of the type implementation after the implementer, past the bound", plan: steps(implementer, coders),
			want: slices.Concat(naming("a", coders[:MostReasons]...), counting(7))},
		{name: "steps of the type implementation after the implementer, at the bound", plan: steps(implementer, coders[:MostReasons]),
			want: naming("a", coders[:MostReasons]...)},
		{name: "Supported's kinds and Validate's each have their own bound", plan: steps(implementer, keyed("acceptance", numbered("k", 25)), numbered("r", 25)),
			want: slices.Concat(naming("a", numbered("k", MostReasons)...), counting(5), naming("a", "acceptance at steps 2 and 3"),
				naming("a", numbered("r", MostReasons)...), counting(5))},
		// The ring's chain of 22 needs is named by its first MostReasons - 1, a count of the two
		// left out, and the need that closes it.
		{name: "a cycle is named after more than MostReasons reasons of another kind", plan: planOf(t, 1, ring...),
			want: slices.Concat(ringWords, counting(2), naming("t01", "t19 needs t20, 2 more needs, t22 needs t01."))},
		// A chain that leaves one need out counts it as one need, not "1 more needs": 21 tasks give
		// 19 named needs, the one left out, and the need that closes the ring.
		{name: "a cycle of 21 tasks counts the one need it leaves out", plan: planOf(t, 1, ring21...),
			want: slices.Concat(ring21Words, counting(1), naming("t01", "t19 needs t20, 1 more need, t21 needs t01."))},
		{name: "21 sets of tasks that need each other: 20 named, 1 counted", plan: planOf(t, 1, selves...),
			want: slices.Concat(selfSets, counting(1))},
		{name: "the reasons named keep the checks' order, the dropped ones left out", plan: mixed,
			want: slices.Concat(naming("a", numbered("x", MostReasons)...), counting(8), naming("a", "r00001", "r00002"), naming("b", "r00003"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Refusals(tc.plan, d)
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

// Every place that quotes a word of the plan quotes it to at most MostQuotedBytes, cut at the
// start of a character and marked with the length of the word, and a word at the bound whole:
// a need, a role nobody defines, a role block's id, a key acceptance does not take, a role at two
// steps, a step that reads a pull request with no implementer before it and a role of the type
// implementation after the implementer, each a reason whose task the case holds; one id on two
// blocks and a step outside the grammar, each an error of the read. And FromBlocks takes a task id
// at steprecord.TaskIDMax and refuses one outside Dispatch's task form with one reason, which
// states the form and quotes the id the same way. The fault is a reason that quotes a word whole;
// the control is quoted with its cut taken out, under which each long word is quoted whole and the
// 900 KB id's refusal grows with it.
func TestAReasonQuotesAWordOfThePlanWithinABound(t *testing.T) {
	d := Deployment{Roles: BuiltinRoles()}
	atBound := strings.Repeat("x", MostQuotedBytes)
	long := strings.Repeat("x", 1<<20)
	// 201 bytes whose byte at the bound falls inside a two-byte é.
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
		quote  string // the word as that reason quotes it
		quotes int    // how many times the reason names that quote
	}{
		{"a need of 1 MiB", Validate(planOf(t, 1, taskNeeding("a", long)), d), 0, "a", cut(long) + ",", 1},
		{"a need at the bound", Validate(planOf(t, 1, taskNeeding("a", atBound)), d), 0, "a", "needs " + atBound + ",", 1},
		{"a need cut at the start of a character", Validate(planOf(t, 1, taskNeeding("a", wide)), d), 0, "a", wide[:127] + "… (cut from 201 bytes),", 1},
		{"a role of 301 bytes", Validate(oneTask("a", "implementer "+role), d), 0, "a", cut(role) + ",", 1},
		{"a key of 301 bytes", Supported(oneTask("a", "implementer acceptance:"+role), d), 0, "a", cut(role) + ".", 1},
		{"a key of 301 bytes past an agent's name", Validate(oneTask("a", "implementer reviewer:"+role), d), 0, "a", cut(role) + ",", 1},
		{"a role block's id of 301 bytes", Validate(Plan{Roles: []PlanRole{{Name: role}}, Tasks: []Task{{ID: "a", Steps: []Step{{Role: "implementer"}}}}}, d), 0, "", cut(role) + ",", 1},
		{"a role of 301 bytes at two steps", Supported(oneTask("a", "implementer "+role+" "+role), d), 0, "a", cut(role) + " at steps 2 and 3.", 1},
		// A key on a role but acceptance is taken, so the step's reason is the only one. stepReasons
		// names the whole word `tester:<key>` twice, so its size includes two quotes.
		{"a step of 308 bytes read before the implementer", Supported(oneTask("a", "tester:"+role+" implementer"), d), 0, "a", cut("tester:"+role) + ",", 2},
		{"a role of 301 bytes of the type implementation after the implementer", Supported(oneTask("a", "implementer "+role), withRole(role, TypeImplementation)), 0, "a", cut(role) + " at step 2,", 1},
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
	// This table is the whole boundary, rather than examples someone picked. For each total byte
	// length from eight below through eight above the bound, each character width 1 to 4 starts at
	// every byte that can end at or straddle it. `wholePrefixAtMost` is the independent invariant:
	// after URL redaction, quoted keeps the longest whole-character prefix at most the bound. A
	// malformed-byte row holds the loop to its bounded look-back, and a URL row holds it to decide
	// the length after redaction, so it never indexes past a redacted string.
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

// quoteBoundaryCases generates each valid word at the quote's boundary: every total byte length
// from eight below through eight above it, every character width, and each position where that
// character ends at or crosses it. The malformed row proves Bytes looks back only as far as it
// promises. The URL row is longer than the bound before redaction and shorter after it.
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

// wholePrefixAtMost is the longest whole-character prefix of text whose bytes fit limit. It uses
// Go's range positions, not redact.Bytes, so quoteBoundaryCases holds the result to the invariant
// rather than restating Bytes' look-back loop. A malformed byte is one range item, so its prefix
// stays as long as the limit lets it.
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

// The daemon holds a task block's id to Dispatch's own form, and to no form of its own: the one
// generated from packages/contracts, which Dispatch's step write and plan write hold a task to and
// which the daemon reads through steprecord (steprecord.TaskIDHolds). Over the ids below,
// FromBlocks takes the block if and only if steprecord.TaskIDHolds takes its id, and the reason of
// an id it refuses states the rule's words as Dispatch's refusal states them
// (steprecord.TaskIDRule). The fault is a second form in the daemon, which a change of Dispatch's
// leaves behind with no test failing; the control is this comparison, which fails for any id the
// two read apart.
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

// plantedUser is the user name a planted URL carries as its userinfo, 300 bytes, written as the
// redact package's tests write theirs: a user name with no password, which a secret scanner takes
// for no credential, and which redact.URLCredentials removes as it removes a password or a token.
var plantedUser = strings.Repeat("planted-reader-", 20)

// plantedURL is a URL whose userinfo is plantedUser, and redactedURL is what the URL rule
// (redact.URLCredentials) leaves of it, read from the rule as quoteBoundaryCases' rows read it,
// never written out here: a rule that removes the userinfo and one that writes a mark in place of
// the whole authority both leave this test true. Its path is long enough that what the rule
// leaves is still past MostQuotedBytes, so a reason quotes it cut.
var (
	plantedURL  = "https://" + plantedUser + "@h.example/" + strings.Repeat("p", 200)
	redactedURL = redact.URLCredentials(plantedURL)
)

// credentialIn is the first run of six bytes of plantedUser that text holds, and "" where it holds
// none.
func credentialIn(text string) string {
	for at := 0; at+6 <= len(plantedUser); at++ {
		if part := plantedUser[at : at+6]; strings.Contains(text, part) {
			return part
		}
	}
	return ""
}

// No byte of a URL's credential that a word of the plan carries reaches a reason or an error that
// quotes the word, however long the word is: the word is read whole through the URL rule
// (redact.URLCredentials) before it is cut to MostQuotedBytes, so the cut, and the length its mark
// gives, are of what the rule left. Each place that quotes a word is given plantedURL: a need, a
// role nobody defines, a role block's id, a key acceptance does not take (a step of another role
// may name any key, and acceptance takes owner alone), a role at two steps, a step read before the
// implementer and a role of the type implementation after the implementer, each a reason of its
// task or of the whole plan, and one id on two blocks, a task id outside the form and a step
// outside the grammar, each an error of the read, which the route answers as a reason of the whole
// plan. Each case holds the reason's task, the quote of redactedURL cut and marked, and no run of
// six bytes of plantedUser, and each error of the read names no length of plantedURL, which would
// give away the length of its credential, where the rule leaves neither a part nor the length of
// one (redact.URLCredentials). The fault is a cut made before the rule, which can end inside the
// userinfo, before its "@", where the rule then finds no userinfo; the control is quoted cutting
// first, under which each quote keeps 120 bytes of plantedUser. The fault of the length is an
// error that prints the raw word's length beside its quote.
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
		task  string // the task of the reason that quotes the word
		quote string
	}{
		{"a need", Validate(planOf(t, 1, taskNeeding("a", plantedURL)), d), "a", quote},
		{"a role nobody defines", Validate(withSteps(implementer, Step{Role: plantedURL}), d), "a", quote},
		{"a role block's id", Validate(Plan{Roles: []PlanRole{{Name: plantedURL}}, Tasks: []Task{{ID: "a", Steps: []Step{implementer}}}}, d), "", quote},
		{"a key acceptance does not take", Supported(withSteps(implementer, Step{Role: "acceptance", Key: plantedURL}), d), "a", quote},
		{"a key longer than an agent's name", Validate(withSteps(implementer, Step{Role: "reviewer", Key: plantedURL}), d), "a", quote},
		{"a role at two steps", Supported(withSteps(implementer, Step{Role: plantedURL}, Step{Role: plantedURL}), d), "a", quote},
		{"a step read before the implementer", Supported(withSteps(Step{Role: "tester", Key: plantedURL}, implementer), d), "a", cut("tester:" + redactedURL)},
		{"a role of the type implementation after the implementer", Supported(withSteps(implementer, Step{Role: plantedURL}), withRole(plantedURL, TypeImplementation)), "a", quote},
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

// Kubernetes slot checks run with no operator volume, and after effective names are assigned.
// tmux retains the shared grammar; a numbered name's final digit makes its Kubernetes slot valid.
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

func TestAttestsReferencesResolveAndInvalidTargetsAreRefused(t *testing.T) {
	t.Parallel()
	a := Block{ID: "a", Type: TaskBlockType, Attributes: map[string]string{"steps": "implementer reviewer"}}
	tester := Block{ID: "t", Type: TaskBlockType, Attributes: map[string]string{
		"steps": "tester", "needs": needWord("a"), "attests": needWord("a") + " missing dispatch://OTHER-1/artifact/plan-md#b-z",
	}}
	p := planOf(t, 1, a, tester)
	got := p.Tasks[1]
	if !got.AttestsSpecified || !slices.Equal(got.Attests, []string{"a"}) ||
		!slices.Equal(got.AttestsUnresolved, []string{"missing"}) ||
		!slices.Equal(got.AttestsOutsideIssue, []string{"dispatch://OTHER-1/artifact/plan-md#b-z"}) {
		t.Fatalf("attestation targets = %+v", got)
	}
	refusals := Validate(p, builtin)
	for _, word := range []string{"missing", "OTHER-1"} {
		if !slices.ContainsFunc(refusals, func(r Refusal) bool { return r.Task == "t" && strings.Contains(r.Reason, word) }) {
			t.Errorf("attestation refusals = %+v, want target %q", refusals, word)
		}
	}
}

func TestEmptyAttestsDiffersFromAbsentAttests(t *testing.T) {
	t.Parallel()
	absent := planOf(t, 1, Block{ID: "t", Type: TaskBlockType, Attributes: map[string]string{"steps": "tester"}})
	empty := planOf(t, 2, Block{ID: "t", Type: TaskBlockType, Attributes: map[string]string{"steps": "tester", "attests": ""}})
	if absent.Tasks[0].AttestsSpecified || !empty.Tasks[0].AttestsSpecified {
		t.Fatalf("absent = %+v, empty = %+v", absent.Tasks[0], empty.Tasks[0])
	}
	if changed := ChangedTasks(absent, empty); !slices.Equal(changed, []string{"t"}) {
		t.Fatalf("changed tasks = %v, want t", changed)
	}
}

func TestWaitCyclesFollowSelectedAttestations(t *testing.T) {
	t.Parallel()
	makePlan := func(selected, merges bool) Plan {
		makeInput := func(id string) Block {
			block := taskNeeding(id)
			block.Attributes["steps"] = "implementer"
			if merges {
				block.Attributes["merges"] = "true"
			}
			return block
		}
		tester := func(id, target string) Block {
			block := taskNeeding(id, "a", "b")
			block.Attributes["steps"] = "tester"
			if selected {
				block.Attributes["attests"] = target
			}
			return block
		}
		return planOf(t, 1, makeInput("a"), makeInput("b"), tester("ta", "a"), tester("tb", "b"))
	}
	for _, tc := range []struct {
		name             string
		selected, merges bool
		cycle            bool
	}{
		{"selected attesters wait in a circle", true, true, true},
		{"each tester attests both needs", false, true, false},
		{"neither input merges alone", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refusals := Validate(makePlan(tc.selected, tc.merges), builtin)
			cycle := slices.ContainsFunc(refusals, func(r Refusal) bool { return strings.Contains(r.Reason, "wait") && strings.Contains(r.Reason, "cycle") })
			if cycle != tc.cycle {
				t.Fatalf("refusals = %+v, want wait cycle %t", refusals, tc.cycle)
			}
		})
	}
}

func TestSubOwnerRoleMustBeDefined(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		role    string
		defined bool
	}{
		{"architect", true},
		{"tester", true},
		{"no-such-role", false},
	} {
		t.Run(tc.role, func(t *testing.T) {
			p := Plan{Tasks: []Task{{ID: "f", Owner: tc.role}}}
			refusals := Validate(p, builtin)
			found := slices.ContainsFunc(refusals, func(r Refusal) bool {
				return r.Task == "f" && strings.Contains(r.Reason, tc.role)
			})
			if found == tc.defined {
				t.Fatalf("Validate with owner %s = %+v, defined %t", tc.role, refusals, tc.defined)
			}
		})
	}
}

func TestNestedAttestersDetectCycleOnlyWhenTheyWaitForTheOtherMerge(t *testing.T) {
	t.Parallel()
	makePlan := func(selected bool) Plan {
		owner := Block{ID: "f", Type: TaskBlockType, Attributes: map[string]string{"owner": "architect"}}
		part := func(id, steps string) Block {
			return Block{ID: id, Type: TaskBlockType, Attributes: map[string]string{"parent": needWord("f"), "steps": steps}}
		}
		f4, f5 := part("f4", "implementer"), part("f5", "implementer")
		f4.Attributes["merges"], f5.Attributes["merges"] = "true", "true"
		ft4, ft5 := part("ft4", "tester"), part("ft5", "tester")
		ft4.Attributes["needs"], ft5.Attributes["needs"] = needWord("f4")+" "+needWord("f5"), needWord("f4")+" "+needWord("f5")
		if selected {
			ft4.Attributes["attests"], ft5.Attributes["attests"] = needWord("f4"), needWord("f5")
		}
		return planOf(t, 1, owner, f4, f5, ft4, ft5)
	}
	for _, tc := range []struct {
		name     string
		selected bool
		want     bool
	}{
		{"each tester waits for the other's merge", true, true},
		{"each tester attests both inputs", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			refusals := Validate(makePlan(tc.selected), builtin)
			found := slices.ContainsFunc(refusals, func(r Refusal) bool {
				return strings.Contains(r.Reason, "cycle of waits")
			})
			if found != tc.want {
				t.Fatalf("refusals = %+v, want cycle %t", refusals, tc.want)
			}
		})
	}
}
