package plan

import (
	"regexp"
	"slices"
	"strings"
	"testing"
)

// stepsTask is a task id with the steps words (ParseSteps), which needs the tasks of needs, each
// by its id, and names no attests; it fails the test where words leave the grammar.
func stepsTask(t *testing.T, id, words string, needs ...string) Task {
	t.Helper()
	steps, err := ParseSteps(words)
	if err != nil {
		t.Fatalf("the steps %q of task %s: %v", words, id, err)
	}
	return Task{ID: id, Steps: steps, Needs: needs, Text: "What task " + id + " does."}
}

// attesting is task with attests, the tasks its steps attest.
func attesting(task Task, attests ...string) Task {
	task.Attests = attests
	return task
}

// merging is task, which merges by itself.
func merging(task Task) Task {
	task.Merges = true
	return task
}

// besideTheMerges says whether r is the reason of a plan of more than one task that merges, or of
// more than one task that no task needs: what this release does not carry out yet (Supported), the
// reason a plan of several merges gets beside its own causes until a later release carries such a
// plan out. TestThePlanValidatorRefusesEightPlansAndTakesFour names no such reason, and takes one
// beside the causes it names.
func besideTheMerges(r Refusal) bool {
	return r.Task == "" && strings.HasPrefix(r.Reason, "the plan has ") && strings.HasSuffix(r.Reason, notYet)
}

// refusalCause is a reason of a refusal as these tests hold it: the task it names, the kind of its
// cause, the tasks of the plan its words name, each as `task <id>` or in a chain of needs, and the
// words of the plan it quotes, a role, a step or a key. It holds no sentence whole: a reason is the
// cause where its words say kind (causeSays), name those tasks and no other task of the plan, and
// quote each of those words.
type refusalCause struct {
	task  string
	kind  cause
	tasks []string
	words []string
}

// causeSays is, of each kind of cause these tests hold, the words that say it in its reason.
var causeSays = map[cause]string{
	needsItself:     "needs itself",
	undefinedRole:   "which neither the deployment nor the plan defines",
	noImplementer:   "has no step implementer",
	roleTwice:       "at steps",
	unreachedAttest: "which it does not need",
	acceptanceOnly:  "has acceptance:owner as its only step",
	unattestedTask:  "no step of the plan attests it",
	attesterKey:     "names the same key",
	mergeWait:       "whose start waits for that merge",
	waitCycle:       "form a cycle",
	attestsDone:     "attests no task that is done",
}

// kindOf is the kind of cause whose words r says (causeSays), and false for a reason of no such
// kind. The words of no two kinds meet in one reason.
func kindOf(r Refusal) (cause, bool) {
	for kind, says := range causeSays {
		if strings.Contains(r.Reason, says) {
			return kind, true
		}
	}
	return 0, false
}

// heldBy says whether r is the cause c, of a plan whose tasks are ids.
func (c refusalCause) heldBy(r Refusal, ids []string) bool {
	if r.Task != c.task || !strings.Contains(r.Reason, causeSays[c.kind]) {
		return false
	}
	var named []string
	for _, id := range ids {
		word := regexp.QuoteMeta(id)
		if regexp.MustCompile(`\btasks? ` + word + `\b|(^|: |, )` + word + ` needs\b`).MatchString(r.Reason) {
			named = append(named, id)
		}
	}
	if !slices.Equal(named, slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !slices.Contains(c.tasks, id) })) {
		return false
	}
	return !slices.ContainsFunc(c.words, func(word string) bool {
		return !regexp.MustCompile(`\b` + regexp.QuoteMeta(word) + `\b`).MatchString(r.Reason)
	})
}

// holdsCauses fails t unless got, the refusals of p, holds each of want and no other reason but,
// where want names one, the reason of a plan of several merges (besideTheMerges).
func holdsCauses(t *testing.T, p Plan, got []Refusal, want []refusalCause) {
	t.Helper()
	ids := make([]string, len(p.Tasks))
	for i, task := range p.Tasks {
		ids[i] = task.ID
	}
	for _, c := range want {
		if !slices.ContainsFunc(got, func(r Refusal) bool { return c.heldBy(r, ids) }) {
			t.Errorf("Refusals holds no reason of task %q of the cause %q naming the tasks %v and the words %q\ngot %+v", c.task, causeSays[c.kind], c.tasks, c.words, got)
		}
	}
	for _, r := range got {
		held := slices.ContainsFunc(want, func(c refusalCause) bool { return c.heldBy(r, ids) })
		if !held && (len(want) == 0 || !besideTheMerges(r)) {
			t.Errorf("Refusals holds the reason %+v, of no cause the case names", r)
		}
	}
}

// TestThePlanValidatorRefusesEightPlansAndTakesFour is the check c-refusal: a table test of the
// plan validator (Refusals), with the plans of the check that this release carries out. Legion
// refuses eight, and the test holds each refusal by its task and its cause, with the tasks and the
// words of the plan that cause reads (refusalCause): (1) task a needs b and b needs a, a cycle of a
// and b; (2) a role that nobody defines, prober; (3) an implementation task that no step attests;
// (4) a step that attests a task, tester:k, names the key k of that task's implementation step,
// while a reviewer with a fresh agent also attests it; (5) task a merges by itself, u needs a, and t
// needs a and u and attests a: two causes, the wait of t's step for the merge of a through u, and
// waits of a, t and u that form a cycle; (6) tasks a and b each have the step implementer and merge
// by themselves, ta has the step tester, needs a and b and attests a, and tb has the step tester,
// needs a and b and attests b: ta waits for the merge of b, which waits for tb, which waits for the
// merge of a, which waits for ta, a cycle of the four; (7) a later version of a plan whose task a
// is done adds to task t, which it keeps, a step tester that attests a; (8) task z has the one step
// acceptance:owner and needs no task, so its reason names z and says this release does not carry
// it out yet. With a need of task a, `implementer tester`, that acceptance-only task is taken.
// A refused plan holds no other reason but the one of a plan of several merges (besideTheMerges),
// which (5) and (6) get beside their causes. Legion takes four plans, with no reason: the
// acceptance-only task with needs, one where a tester attests the work and no reviewer does,
// one where a reviewer attests it and no tester does, and one where the reviewer and the
// implementer have one model, which no rule of this release reads, so plain steps.
// The check's other plans need what this release has not built: a part of another task and
// a task with both steps and a sub-owner need sub-owners, a role's model and one agent on roles of
// two models need models of roles, a plan whose owner does the implementation step needs the
// owner's implementation, and `implementer tester:k+reviewer:k` needs the grammar and the one
// agent's serial run of steps joined with `+`; each comes with the piece that carries it out.
//
// Its controls, each alone: the refusal of an implementation task that no step attests taken out
// (unattestedReasons), under which (3) is taken; the refusal of the wait for a merge taken out
// (mergeWaitReasons), under which (5) lacks that cause; the refusal of waits that form a cycle
// taken out (waitCycleReasons), under which (6) is taken and (5) lacks that cause; the refusal of
// a task only where every step of the plan that attests it names one of its implementation keys,
// in place of the refusal of each such step, under which (4) is taken; a validator that requires a
// reviewer step, under which the plan the tester alone attests is refused; the refusal of a
// step that attests a done task taken out (doneAttestedReasons), under which (7) is taken; and
// stepReasons without its acceptance-only refusal, under which the no-needs case (8) is taken.
// Control for the taken case (8), in plan/validate.go, stepReasons:
// old: len(t.Needs) == 0 && len(t.Steps) == 1
// new: len(t.Steps) == 1
// fails at: holdsCauses in "taken 8: z has only acceptance:owner and needs a", which wants no refusal.
func TestThePlanValidatorRefusesEightPlansAndTakesFour(t *testing.T) {
	t.Parallel()
	impl, reviewed := "implementer", "implementer reviewer"
	heldSeven := Plan{ArtifactID: "plan-md", Version: 1, Tasks: []Task{stepsTask(t, "a", reviewed), stepsTask(t, "t", "reviewer", "a")}}
	for _, tc := range []struct {
		name     string
		plan     Plan
		standing Standing
		want     []refusalCause
	}{
		{name: "refused 1: a needs b and b needs a",
			plan: Plan{Tasks: []Task{stepsTask(t, "a", reviewed, "b"), stepsTask(t, "b", reviewed, "a")}},
			want: []refusalCause{{task: "a", kind: needsItself, tasks: []string{"a", "b"}}}},
		{name: "refused 2: a role that nobody defines",
			plan: Plan{Tasks: []Task{stepsTask(t, "a", "implementer reviewer prober")}},
			want: []refusalCause{{task: "a", kind: undefinedRole, tasks: []string{"a"}, words: []string{"prober"}}}},
		{name: "refused 3: an implementation task that no step attests",
			plan: Plan{Tasks: []Task{stepsTask(t, "a", impl)}},
			want: []refusalCause{{task: "a", kind: unattestedTask, tasks: []string{"a"}}}},
		{name: "refused 4: a step that attests with the implementer's key, beside a fresh reviewer",
			plan: Plan{Tasks: []Task{stepsTask(t, "a", "implementer:k tester:k reviewer")}},
			want: []refusalCause{{task: "a", kind: attesterKey, tasks: []string{"a"}, words: []string{"tester:k", "k"}}}},
		{name: "refused 5: t attests a, which merges by itself, and needs u, which waits for that merge",
			plan: Plan{Tasks: []Task{merging(stepsTask(t, "a", impl)), stepsTask(t, "u", reviewed, "a"), attesting(stepsTask(t, "t", "tester", "a", "u"), "a")}},
			want: []refusalCause{
				{task: "t", kind: mergeWait, tasks: []string{"a", "u", "t"}, words: []string{"tester"}},
				{task: "a", kind: waitCycle, tasks: []string{"a", "u", "t"}},
			}},
		{name: "refused 6: ta and tb each wait for the merge of the task the other attests",
			plan: Plan{Tasks: []Task{merging(stepsTask(t, "a", impl)), merging(stepsTask(t, "b", impl)),
				attesting(stepsTask(t, "ta", "tester", "a", "b"), "a"), attesting(stepsTask(t, "tb", "tester", "a", "b"), "b")}},
			want: []refusalCause{{task: "a", kind: waitCycle, tasks: []string{"a", "b", "ta", "tb"}}}},
		{name: "refused 7: a later version adds to t a step that attests a, which is done",
			plan:     Plan{ArtifactID: "plan-md", Version: 2, Tasks: []Task{stepsTask(t, "a", reviewed), stepsTask(t, "t", "reviewer tester", "a")}},
			standing: Standing{Later: true, Held: &heldSeven, Done: []string{"a"}},
			want:     []refusalCause{{task: "t", kind: attestsDone, tasks: []string{"a", "t"}, words: []string{"tester"}}}},
		{name: "refused 7: a later version adds to t a second reviewer, which attests a, which is done",
			plan:     Plan{ArtifactID: "plan-md", Version: 2, Tasks: []Task{stepsTask(t, "a", reviewed), stepsTask(t, "t", "reviewer reviewer", "a")}},
			standing: Standing{RouteChecked: true, Later: true, Held: &heldSeven, Done: []string{"a"}},
			want:     []refusalCause{{task: "t", kind: attestsDone, tasks: []string{"a", "t"}, words: []string{"reviewer"}}}},
		{name: "taken 8: z has only acceptance:owner and needs a",
			plan: Plan{Tasks: []Task{stepsTask(t, "a", "implementer tester"), stepsTask(t, "z", "acceptance:owner", "a")}}},
		{name: "refused 8: z has only acceptance:owner and needs no task",
			plan: Plan{Tasks: []Task{stepsTask(t, "z", "acceptance:owner")}},
			want: []refusalCause{{task: "z", kind: acceptanceOnly, tasks: []string{"z"}, words: []string{"acceptance:owner", "This release of Legion does not carry it out yet"}}}},
		{name: "taken 1: a tester attests the work, and no reviewer",
			plan: Plan{Tasks: []Task{stepsTask(t, "a", "implementer tester")}}},
		{name: "taken 2: a reviewer attests the work, and no tester",
			plan: Plan{Tasks: []Task{stepsTask(t, "a", reviewed)}}},
		{name: "taken 3: the reviewer and the implementer of one model",
			plan: Plan{Tasks: []Task{stepsTask(t, "a", impl), stepsTask(t, "r", "reviewer", "a")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			holdsCauses(t, tc.plan, Refusals(tc.plan, builtin, tc.standing), tc.want)
		})
	}
}

// A task that names no steps runs the project's default steps, and the version's rows say which
// it runs (Standing.Runs, the workflow's givenRows): where they are `implementer:k reviewer:r`, the
// step tester:k of another task, which needs it and so attests it, attests work the agent of k made
// and is refused, and the step tester:j is taken. The control is attestationsOf reading a task's
// block alone (runOf without runs), under which the task that names no steps has no key and the
// first plan is taken.
func TestAStepThatAttestsWithTheKeyOfTheDefaultStepsATaskRunsIsRefused(t *testing.T) {
	t.Parallel()
	runs := Standing{Runs: map[string][]RunStep{"a": {
		{Step: Step{Role: "implementer", Key: "k"}, Type: TypeImplementation},
		{Step: Step{Role: "reviewer", Key: "r"}, Type: TypeReview},
	}}}
	byDefault := func(tester string) Plan {
		return Plan{Tasks: []Task{{ID: "a", Text: "What task a does."}, stepsTask(t, "t", tester, "a")}}
	}
	keyed := byDefault("tester:k")
	holdsCauses(t, keyed, Refusals(keyed, builtin, runs), []refusalCause{{task: "t", kind: attesterKey, tasks: []string{"a", "t"}, words: []string{"tester:k", "k"}}})
	other := byDefault("tester:j")
	holdsCauses(t, other, Refusals(other, builtin, runs), nil)
}

// A task that implements its own work attests that task itself, whatever its `attests` names
// (Attested), as the record reads a stored task (record.StoredPlan.AttestedInputs): d,
// `implementer reviewer`, needs a and names attests a, and its reviewer attests d alone. So the plan
// whose a is `implementer reviewer` is taken, and the one whose a is `implementer` is refused, as
// no step attests a. The control is Attested reading `attests` before whether the task implements,
// under which d attests a and not itself, and the second plan is refused for d.
func TestAnImplementationTaskThatNamesAttestsAttestsItself(t *testing.T) {
	t.Parallel()
	d := attesting(stepsTask(t, "d", "implementer reviewer", "a"), "a")
	reviewed := Plan{Tasks: []Task{stepsTask(t, "a", "implementer reviewer"), d}}
	holdsCauses(t, reviewed, Refusals(reviewed, builtin, Standing{}), nil)
	bare := Plan{Tasks: []Task{stepsTask(t, "a", "implementer"), d}}
	holdsCauses(t, bare, Refusals(bare, builtin, Standing{}), []refusalCause{{task: "a", kind: unattestedTask, tasks: []string{"a"}}})
}

// A version that changes only the text of tasks that run, and a later version as register_plan
// reads it before the fact, are judged for what ChangedTasks cannot compare alone, a role block,
// and for what no release carries out (Validate): so a task that runs at the release keeps the
// steps it runs, `implementer:owner reviewer:owner` among them, which every other version is
// refused for, for the key owner (Supported) and for the want of a step that attests
// (attestationRefusals). A first plan register_plan reads before the fact gets Supported's and
// Validate's reasons and none of those the workflow judges, the refusals R24 brings: they read
// where the tasks stand; and the workflow, which reads them, runs Supported and Validate no second
// time on a version the route judged with them (RouteChecked). The controls: Refusals without the
// exemption of a text-only version, under which the first case is refused; without that of a later
// version before the fact, under which the second is; and Supported run under RouteChecked, under
// which the version the route checked is refused for a's key owner again.
func TestATextOnlyVersionKeepsTheStepsItsRunningTaskRuns(t *testing.T) {
	t.Parallel()
	grandfathered := Plan{ArtifactID: "plan-md", Version: 2, Tasks: []Task{stepsTask(t, "a", "implementer:owner reviewer:owner")}}
	for _, s := range []Standing{{TextOnly: true, Later: true, Held: &grandfathered}, {Before: true, Later: true}} {
		if got := Refusals(grandfathered, builtin, s); len(got) != 0 {
			t.Errorf("Refusals under %+v = %+v, want none", s, got)
		}
	}
	want := []Refusal{
		{Task: "a", Reason: "step 1 of task a names the key owner." + notYet},
		{Task: "a", Reason: "step 2 of task a names the key owner." + notYet},
		{Task: "a", Reason: "task a has a step of the type implementation, and no step of the plan attests it: " +
			"each implementation task needs a step of the type testing or review that attests it, in its own steps or in a task that needs it."},
	}
	if got := Refusals(grandfathered, builtin, Standing{Later: true, Held: &grandfathered}); !slices.Equal(got, want) {
		t.Errorf("Refusals of a version that changes more than text =\n%+v\nwant\n%+v", got, want)
	}
	if got := Refusals(grandfathered, builtin, Standing{Before: true}); !slices.Equal(got, want[:2]) {
		t.Errorf("Refusals of a first plan before the fact =\n%+v\nwant\n%+v", got, want[:2])
	}
	if got := Refusals(grandfathered, builtin, Standing{RouteChecked: true}); !slices.Equal(got, want[2:]) {
		t.Errorf("Refusals of a version the route checked =\n%+v\nwant\n%+v", got, want[2:])
	}
	withRole := grandfathered
	withRole.RoleBlocks = []string{"prober"}
	if got, want := Refusals(withRole, builtin, Standing{TextOnly: true}), []Refusal{{Reason: "the plan defines the role prober." + notYet}}; !slices.Equal(got, want) {
		t.Errorf("Refusals of a text-only version with a role block = %+v, want %+v", got, want)
	}
}

// An `attests` task that the task does not reach through its needs, directly or through tasks with
// no step of the type implementation, is refused where the steps the version stores are known, as
// a first plan is judged (the zero Standing) and as the workflow judges a version the route checked
// (RouteChecked), since Legion would store the word and never read it; a task that implements its
// own work among them. A version that changes only the text of tasks that run is not judged for it
// (TextOnly): its blocks, `attests` among them, equal those of the plan in force. A task reached
// through tasks with no implementation step is taken, one that implements and one that does not,
// and so is `attests` of a task it needs on a task that implements its own work, its steps or the
// default steps: such a task attests itself (TestAnImplementationTaskThatNamesAttestsAttestsItself).
// The control is attestationRefusals without attestsReasons, under which each refused plan is
// taken.
func TestAnAttestsTaskThatTheTaskDoesNotReachIsRefused(t *testing.T) {
	t.Parallel()
	reviewed := "implementer reviewer"
	for _, tc := range []struct {
		name string
		plan Plan
		want []refusalCause
	}{
		{name: "attests of a task it needs on a task with an implementer",
			plan: Plan{Tasks: []Task{stepsTask(t, "a", reviewed), attesting(stepsTask(t, "b", reviewed, "a"), "a")}}},
		{name: "attests of a task it needs on a task that runs the default steps",
			plan: Plan{Tasks: []Task{stepsTask(t, "a", reviewed), attesting(Task{ID: "b", Needs: []string{"a"}}, "a")}}},
		{name: "an attests task a task with an implementer does not need",
			plan: Plan{Tasks: []Task{stepsTask(t, "a", reviewed), stepsTask(t, "b", reviewed), attesting(stepsTask(t, "d", reviewed, "a"), "b")}},
			want: []refusalCause{{task: "d", kind: unreachedAttest, tasks: []string{"d", "b"}}}},
		{name: "an attests task the task does not need",
			plan: Plan{Tasks: []Task{stepsTask(t, "a", reviewed), stepsTask(t, "b", reviewed),
				attesting(stepsTask(t, "t", "tester", "a"), "b"), stepsTask(t, "z", "tester", "t", "b")}},
			want: []refusalCause{{task: "t", kind: unreachedAttest, tasks: []string{"t", "b"}}}},
		{name: "an attests task reached through an implementation task",
			plan: Plan{Tasks: []Task{stepsTask(t, "a", reviewed), stepsTask(t, "b", reviewed, "a"), attesting(stepsTask(t, "t", "tester", "b"), "a")}},
			want: []refusalCause{{task: "t", kind: unreachedAttest, tasks: []string{"t", "a"}}}},
		{name: "an attests task with no step of the type implementation the task does not reach",
			plan: Plan{Tasks: []Task{stepsTask(t, "a", reviewed), stepsTask(t, "b", reviewed), stepsTask(t, "m", "tester", "a"),
				attesting(stepsTask(t, "t", "tester", "b"), "m"), stepsTask(t, "z", "tester", "m", "t")}},
			want: []refusalCause{{task: "t", kind: unreachedAttest, tasks: []string{"t", "m"}}}},
		{name: "an attests task reached through a task with no implementation step",
			plan: Plan{Tasks: []Task{stepsTask(t, "a", reviewed), stepsTask(t, "m", "tester", "a"), attesting(stepsTask(t, "t", "reviewer", "m"), "a")}}},
		{name: "an attests task with no step of the type implementation reached through another",
			plan: Plan{Tasks: []Task{stepsTask(t, "a", reviewed), stepsTask(t, "m", "tester", "a"), stepsTask(t, "n", "tester", "m"),
				attesting(stepsTask(t, "t", "reviewer", "n"), "m")}}},
		{name: "an attests task of a task with an implementer reached through a task with no implementation step",
			plan: Plan{Tasks: []Task{stepsTask(t, "a", reviewed), stepsTask(t, "m", "tester", "a"), attesting(stepsTask(t, "d", reviewed, "m"), "a")}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			holdsCauses(t, tc.plan, Refusals(tc.plan, builtin, Standing{}), tc.want)
			holdsCauses(t, tc.plan, Refusals(tc.plan, builtin, Standing{RouteChecked: true}), tc.want)
			holdsCauses(t, tc.plan, Refusals(tc.plan, builtin, Standing{TextOnly: true}), nil)
		})
	}
}

// Whether a task reaches the task an `attests` word names reads the types of the steps the
// version stores: the types its running tasks stored, whatever the deployment now gives their roles
// (Standing.Runs). Task m runs `p reviewer`, stored when p was a role of the type planning, and needs
// a, `implementer reviewer`; t, `tester`, needs m and attests a, which it reaches through m. The
// deployment now gives p the type implementation. A version that changes only the text of running
// tasks is not judged for the reach, and a version the workflow judges on m's stored steps
// (RouteChecked, with m's runs) reaches a through m: both are taken. The same plan judged first,
// on the deployment's types, is refused: t's walk stops at m, which now implements, so t does not
// reach a, beside m's want of an implementer (Supported). The controls: the reach judged on a
// text-only version with the deployment's types (attestsReasons in Refusals' text-only case, of
// attestationsOf(p, d, nil)), under which the first is refused; and attestationsOf reading the
// deployment's types alone (runOf without runs), under which the second is.
func TestTheReachOfAttestsReadsTheTypesOfTheStepsTasksStore(t *testing.T) {
	t.Parallel()
	d := withRole("p", TypeImplementation)
	p := Plan{ArtifactID: "plan-md", Version: 2, Tasks: []Task{stepsTask(t, "a", "implementer reviewer"),
		stepsTask(t, "m", "p reviewer", "a"), attesting(stepsTask(t, "t", "tester", "m"), "a")}}
	runs := map[string][]RunStep{"m": {{Step: Step{Role: "p"}, Type: TypePlanning}, {Step: Step{Role: "reviewer"}, Type: TypeReview}}}
	holdsCauses(t, p, Refusals(p, d, Standing{TextOnly: true, Later: true, Held: &p, Runs: runs}), nil)
	holdsCauses(t, p, Refusals(p, d, Standing{RouteChecked: true, Runs: runs}), nil)
	holdsCauses(t, p, Refusals(p, d, Standing{}), []refusalCause{
		{task: "t", kind: unreachedAttest, tasks: []string{"t", "a"}},
		{task: "m", kind: noImplementer, tasks: []string{"m"}, words: []string{"p"}},
	})
}
