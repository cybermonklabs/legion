package plan

import (
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/redact"
)

// needWord is a need written as Dispatch writes a reference to the block id of the plan document.
func needWord(id string) string { return "dispatch://ACME-1/artifact/plan-md#b-" + id }

// taskNeeding is a `plan_task` block id, with the steps `implementer reviewer`, whose `needs`
// writes the words needs, and no `needs` when there are none.
func taskNeeding(id string, needs ...string) Block {
	attributes := map[string]string{"steps": "implementer reviewer"}
	if len(needs) > 0 {
		attributes["needs"] = strings.Join(needs, " ")
	}
	return Block{ID: id, Type: TaskBlockType, Attributes: attributes, Text: "What task " + id + " does."}
}

// planOfTasksAToE is the plan of five tasks a to e, each need written as a reference to a block:
// c needs b, d needs a and c, and e needs d.
func planOfTasksAToE(t *testing.T) Plan {
	t.Helper()
	return planOf(t, 1, taskNeeding("a"), taskNeeding("b"), taskNeeding("c", needWord("b")),
		taskNeeding("d", needWord("a"), needWord("c")), taskNeeding("e", needWord("d")))
}

// FromBlocks gives each task's Needs as the ids of the tasks they name, in the order the block
// writes them: a reference's block id after its last `#b-`, decoded as Dispatch encodes one (`%2D`
// is a `-`) with a pin after it left out, and a word with no `#b-` as itself. A task named twice is
// needed once. Each word that names no task stays in Unresolved. So no caller holds a plan whose
// needs are words. The fault is a plan read with the words of its needs, which no reader of a task
// id can read, and which Validate takes; the control is a FromBlocks that keeps each word whole,
// under which d needs the words.
func TestFromBlocksReadsEachNeedAsTheTaskItNames(t *testing.T) {
	read := planOf(t, 1, taskNeeding("a-b"), taskNeeding("c"),
		taskNeeding("d", needWord("c")+"@v2", needWord("a%2Db"), "x", "c"),
		taskNeeding("e", "d", needWord("d")+"@vx"))
	if got := read.Tasks[2]; !reflect.DeepEqual(got.Needs, []string{"c", "a-b"}) || !reflect.DeepEqual(got.Unresolved, []string{"x"}) {
		t.Fatalf("d needs %q and leaves %q unresolved, want [c a-b] and [x]", got.Needs, got.Unresolved)
	}
	// A pin that is no `@v<N>` makes the reference name no block, as Dispatch reads it.
	if got := read.Tasks[3]; !reflect.DeepEqual(got.Needs, []string{"d"}) || !reflect.DeepEqual(got.Unresolved, []string{needWord("d") + "@vx"}) {
		t.Fatalf("e needs %q and leaves %q unresolved, want [d] and the reference with the bad pin", got.Needs, got.Unresolved)
	}
	if got := read.Tasks[0]; got.Needs != nil || got.Unresolved != nil {
		t.Fatalf("a, which needs nothing, needs %q and leaves %q unresolved", got.Needs, got.Unresolved)
	}
}

// A need that names no task of the plan waits for a task that never runs, so Validate refuses
// it for good, once for each such word in the order the block writes them, naming the word as the
// block writes it: a pinned reference with its pin, since the URL rule reads the pin's "@" as the
// pin it is (redact.URLCredentials). The fault is such a plan taken; the control is a FromBlocks
// that keeps each word whole, under which the reference to b-x is refused by its id and the plan
// of tasks a to e answers four refusals of a need of no task. The fault of the quote is a pin read
// as a host, as the URL rule read one before, under which the pinned reference is quoted as
// `dispatch://[a URL with credentials]`.
func TestANeedThatNamesNoTaskIsRefused(t *testing.T) {
	d := Deployment{Roles: BuiltinRoles()}
	for _, tc := range []struct {
		name string
		plan Plan
		want []Refusal
	}{
		{name: "a word", plan: planOf(t, 1, taskNeeding("a"), taskNeeding("d", "x")),
			want: []Refusal{{Task: "d", Reason: "task d needs x, which names no task of this plan."}}},
		{name: "a reference to the block of no task", plan: planOf(t, 1, taskNeeding("a"), taskNeeding("d", needWord("x"))),
			want: []Refusal{{Task: "d", Reason: "task d needs dispatch://ACME-1/artifact/plan-md#b-x, which names no task of this plan."}}},
		{name: "a pinned reference to the block of no task", plan: planOf(t, 1, taskNeeding("a"), taskNeeding("d", needWord("x")+"@v2")),
			want: []Refusal{{Task: "d", Reason: "task d needs dispatch://ACME-1/artifact/plan-md#b-x@v2, which names no task of this plan."}}},
		{name: "each word in the block's order", plan: planOf(t, 1, taskNeeding("a"), taskNeeding("d", "y", needWord("a"), "x")),
			want: []Refusal{
				{Task: "d", Reason: "task d needs y, which names no task of this plan."},
				{Task: "d", Reason: "task d needs x, which names no task of this plan."},
			}},
		{name: "a word written twice", plan: planOf(t, 1, taskNeeding("a"), taskNeeding("d", "x", "x")),
			want: []Refusal{{Task: "d", Reason: "task d needs x, which names no task of this plan."}}},
		{name: "the plan of tasks a to e", plan: planOfTasksAToE(t)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Validate(tc.plan, d); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Validate =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

func TestANeedIntoAnotherIssueIsKeptQualified(t *testing.T) {
	const otherDoc = "dispatch://ACME-2/artifact/plan-md"
	const other = otherDoc + "#b-a"
	for _, tc := range []struct {
		name      string
		block     Block
		needs     []string
		qualified []QualifiedNeed
		want      []Refusal
	}{
		{name: "a reference to a task of another issue's plan", block: taskNeeding("d", other),
			qualified: []QualifiedNeed{{Word: other, Issue: "ACME-2", Document: otherDoc, Task: "a"}}},
		{name: "that reference pinned and written twice, beside a task of this plan", block: taskNeeding("d", other+"@v2", needWord("a"), other+"@v2"),
			needs: []string{"a"}, qualified: []QualifiedNeed{{Word: other + "@v2", Issue: "ACME-2", Document: otherDoc, Task: "a"}}},
		{name: "a reference to a block of another issue that is no task here", block: taskNeeding("d", "dispatch://ACME-2/spec#b-r1"),
			qualified: []QualifiedNeed{{Word: "dispatch://ACME-2/spec#b-r1", Issue: "ACME-2", Document: "dispatch://ACME-2/spec", Task: "r1"}}},
		{name: "another issue itself", block: taskNeeding("d", "dispatch://ACME-2"),
			qualified: []QualifiedNeed{{Word: "dispatch://ACME-2", Issue: "ACME-2"}}},
		{name: "a block of another document of the plan's issue that is no task", block: taskNeeding("d", "dispatch://ACME-1/spec#b-r1"),
			want: []Refusal{{Task: "d", Reason: "task d needs dispatch://ACME-1/spec#b-r1, which names no task of this plan."}}},
		{name: "a reference with no dispatch://, to the plan's own document", block: taskNeeding("d", "plan-md#b-a"), needs: []string{"a"}},
		{name: "a reference with a malformed pin names no block", block: taskNeeding("d", other+"@h.example"),
			qualified: []QualifiedNeed{{Word: other + "@h.example", Issue: "ACME-2", Document: otherDoc}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := planOf(t, 1, taskNeeding("a"), tc.block)
			if got := p.Tasks[1].Needs; !reflect.DeepEqual(got, tc.needs) {
				t.Fatalf("d needs %q, want %q", got, tc.needs)
			}
			if got := p.Tasks[1].Qualified; !reflect.DeepEqual(got, tc.qualified) {
				t.Errorf("d has qualified needs %+v, want %+v", got, tc.qualified)
			}
			if got := Validate(p, builtin); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("Validate =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

func TestQualifiedNeedAliasesResolveOnceInBlockOrder(t *testing.T) {
	const build = "dispatch://ACME-2/artifact/plan-md#b-build"
	const specBuild = "dispatch://ACME-2/artifact/spec-md#b-build"
	const otherBuild = "dispatch://ACME-3/artifact/plan-md#b-build"
	p := planOf(t, 1, taskNeeding("build"), taskNeeding("join", build+"@v2", needWord("build"), specBuild, build, otherBuild))
	got := p.Tasks[1]
	want := []QualifiedNeed{
		{Word: build + "@v2", Issue: "ACME-2", Document: "dispatch://ACME-2/artifact/plan-md", Task: "build"},
		{Word: specBuild, Issue: "ACME-2", Document: "dispatch://ACME-2/artifact/spec-md", Task: "build"},
		{Word: otherBuild, Issue: "ACME-3", Document: "dispatch://ACME-3/artifact/plan-md", Task: "build"},
	}
	if !reflect.DeepEqual(got.Qualified, want) {
		t.Errorf("qualified needs = %+v, want %+v", got.Qualified, want)
	}
	if !reflect.DeepEqual(got.Needs, []string{"build"}) || len(got.Unresolved) != 0 {
		t.Errorf("local needs = %q, unresolved = %q; want only local build", got.Needs, got.Unresolved)
	}
	if refused := Validate(p, builtin); len(refused) != 0 {
		t.Errorf("Validate refused qualified needs before composition resolution: %+v", refused)
	}
}

func TestRunningChangeComparesQualifiedEndpoints(t *testing.T) {
	const build = "dispatch://ACME-2/artifact/plan-md#b-build"
	from := planOf(t, 1, taskNeeding("join", build))
	for _, tc := range []struct {
		name, need string
		refused    bool
	}{
		{name: "same endpoint with a pin", need: build + "@v2"},
		{name: "same task id in another issue", need: "dispatch://ACME-3/artifact/plan-md#b-build", refused: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			to := planOf(t, 2, taskNeeding("join", tc.need))
			if got := RunningChange(from, to, "join"); (got != nil) != tc.refused {
				t.Fatalf("RunningChange = %+v, want refusal=%t", got, tc.refused)
			}
		})
	}
}

func TestQualifiedRefusalWords(t *testing.T) {
	const doc = "dispatch://ACME-2/artifact/plan-md"
	const word = doc + "#b-build@v2"
	for _, tc := range []struct {
		name    string
		problem QualifiedProblem
		words   []string
	}{
		{"no block", QualifiedProblem{Fault: QualifiedNoBlock, Need: QualifiedNeed{Issue: "ACME-2", Word: doc}},
			[]string{`"` + doc + `"`, "names no block", "ACME-2"}},
		{"another project", QualifiedProblem{Fault: QualifiedOtherProject, Need: QualifiedNeed{Issue: "OTHER-9", Word: "dispatch://OTHER-9/artifact/plan-md#b-build", Task: "build"}},
			[]string{`"dispatch://OTHER-9/artifact/plan-md#b-build"`, "OTHER-9", "project OTHER", "daemon"}},
		{"different trees", QualifiedProblem{Fault: QualifiedOutsideComposition, Need: QualifiedNeed{Issue: "ACME-2", Word: word}, SubjectRoot: "ACME-1", TargetRoot: "ACME-8"},
			[]string{`"` + word + `"`, "ACME-2", "rooted at ACME-1", "rooted at ACME-8"}},
		{"no daemon record", QualifiedProblem{Fault: QualifiedNoIssueRecord, Need: QualifiedNeed{Issue: "ACME-2", Word: word}, SubjectRoot: "ACME-1"},
			[]string{`"` + word + `"`, "this daemon holds no record of ACME-2", "rooted at ACME-1"}},
		{"no selected plan", QualifiedProblem{Fault: QualifiedNoSelectedPlan, Need: QualifiedNeed{Issue: "ACME-2", Word: word}},
			[]string{`"` + word + `"`, "ACME-2 has no selected plan"}},
		{"missing task", QualifiedProblem{Fault: QualifiedMissingTask, Need: QualifiedNeed{Issue: "ACME-2", Word: word, Task: "build"}, PlanVersion: 7},
			[]string{`"` + word + `"`, "version 7 of the selected plan of ACME-2", "no task build", "planner element is not an executable task", "missing task is no work"}},
		{"other document", QualifiedProblem{Fault: QualifiedWrongDocument, Need: QualifiedNeed{Issue: "ACME-2", Word: "dispatch://ACME-2/artifact/spec-md#b-build"}, PlanDocument: doc},
			[]string{`"dispatch://ACME-2/artifact/spec-md#b-build"`, "selected plan document of ACME-2", `"` + doc + `"`}},
		{"redacted credentials", QualifiedProblem{Fault: QualifiedNoBlock, Need: QualifiedNeed{Issue: "ACME-2", Word: word + "@h.example"}},
			[]string{`"dispatch://` + redact.URLWithCredentials + `"`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.problem.Task = "join"
			got := QualifiedRefusals([]QualifiedProblem{tc.problem})
			if len(got) != 1 || got[0].Task != "join" {
				t.Fatalf("QualifiedRefusals = %+v, want one refusal of join", got)
			}
			for _, word := range append(tc.words, "task join") {
				if !strings.Contains(got[0].Reason, word) {
					t.Errorf("%q does not name %q", got[0].Reason, word)
				}
			}
		})
	}
}

func TestNeededTaskRemovedRefusalWords(t *testing.T) {
	got := NeededTaskRemovedRefusals([]NeededTaskRemoval{{Issue: "ACME-2", Task: "build", NeederIssue: "ACME-1", NeederTask: "join"}})
	if len(got) != 1 || got[0].Task != "build" {
		t.Fatalf("NeededTaskRemovedRefusals = %+v, want one refusal of build", got)
	}
	for _, word := range []string{"removes or replaces", "task build of ACME-2", "task join of ACME-1", "not done"} {
		if !strings.Contains(got[0].Reason, word) {
			t.Errorf("%q does not name %q", got[0].Reason, word)
		}
	}
}

func TestQualifiedRefusalBuildersBoundEachCause(t *testing.T) {
	problems := make([]QualifiedProblem, MostReasons+2)
	for i := range problems {
		problems[i] = QualifiedProblem{Fault: QualifiedNoBlock, Task: "join", Need: QualifiedNeed{Issue: "ACME-2", Word: "dispatch://ACME-2"}}
	}
	problems = append(problems, QualifiedProblem{Fault: QualifiedNoSelectedPlan, Task: "deploy", Need: QualifiedNeed{Issue: "ACME-3", Word: "dispatch://ACME-3/artifact/plan-md#b-build"}})
	got := QualifiedRefusals(problems)
	if len(got) != MostReasons+2 || got[MostReasons].Task != "" || !strings.Contains(got[MostReasons].Reason, "2 more of the qualified needs that name no block") || got[MostReasons+1].Task != "deploy" {
		t.Errorf("qualified refusals = %+v, want %d block refusals, a count of 2, and the selected-plan refusal", got, MostReasons)
	}
	removals := make([]NeededTaskRemoval, MostReasons+2)
	for i := range removals {
		removals[i] = NeededTaskRemoval{Issue: "ACME-2", Task: "build", NeederIssue: "ACME-1", NeederTask: "join"}
	}
	got = NeededTaskRemovedRefusals(removals)
	if len(got) != MostReasons+1 || got[MostReasons].Task != "" || !strings.Contains(got[MostReasons].Reason, "2 more of the removals or replacements") {
		t.Errorf("removal refusals = %+v, want %d removals and a count of 2", got, MostReasons)
	}
}

// A task that needs itself through other tasks never starts, so Validate refuses each set of
// tasks that need each other for good, once, with one cycle of the set: the shortest from its
// first task in id order back to that task, each task's needs taken in the order its block writes
// them. A need that closes no cycle is in none. So a set through which several cycles run gives
// one reason, which names its first task, and the owner who breaks that cycle reads the next one
// at the next try. The fault is a cycle that walks for ever or is taken, or a set named by no
// cycle. The control is Validate without the check of cycles, under which the first case answers
// no refusal.
func TestATaskThatNeedsItselfIsRefused(t *testing.T) {
	d := Deployment{Roles: BuiltinRoles()}
	itself := func(task, chain string) Refusal {
		return Refusal{Task: task, Reason: "task " + task + " needs itself: " + chain + "."}
	}
	for _, tc := range []struct {
		name string
		plan Plan
		want []Refusal
	}{
		{name: "a cycle of three tasks", plan: planOf(t, 1, taskNeeding("a", needWord("b")), taskNeeding("b", needWord("c")), taskNeeding("c", needWord("a"))),
			want: []Refusal{itself("a", "a needs b, b needs c, c needs a")}},
		{name: "a task that names itself", plan: planOf(t, 1, taskNeeding("a", "a")),
			want: []Refusal{itself("a", "a needs a")}},
		{name: "two cycles", plan: planOf(t, 1, taskNeeding("a", "b"), taskNeeding("b", "a"), taskNeeding("c", "d"), taskNeeding("d", "c")),
			want: []Refusal{itself("a", "a needs b, b needs a"), itself("c", "c needs d, d needs c")}},
		{name: "a cycle named by its first task in id order, whatever the document's order", plan: planOf(t, 1,
			taskNeeding("c", needWord("a")), taskNeeding("b", needWord("c")), taskNeeding("a", needWord("b"))),
			want: []Refusal{itself("a", "a needs b, b needs c, c needs a")}},
		{name: "two cycles through one task are one set, named by the shortest cycle from its first task", plan: planOf(t, 1,
			taskNeeding("a", "c", "b"), taskNeeding("b", "a"), taskNeeding("c", "d"), taskNeeding("d", "a")),
			want: []Refusal{itself("a", "a needs b, b needs a")}},
		{name: "two cycles that share a task are one set, named once", plan: planOf(t, 1, taskNeeding("a", "b"), taskNeeding("b", "a", "c"), taskNeeding("c", "b")),
			want: []Refusal{itself("a", "a needs b, b needs a")}},
		{name: "a need outside the cycle", plan: planOf(t, 1, taskNeeding("a", "b"), taskNeeding("b", "a"), taskNeeding("e", "a")),
			want: []Refusal{itself("a", "a needs b, b needs a")}},
		{name: "the plan of tasks a to e", plan: planOfTasksAToE(t)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Validate(tc.plan, d); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Validate =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

// This release refuses a plan with more than one task that no task needs, naming them in id
// order. That refusal is separate from the one for more than one task merging. The control is
// Supported without the sink refusal, whose answer to a and b lacks the first reason. A plan
// whose tasks all lead to one task is taken.
func TestTwoTasksThatNoTaskNeedsAreNotCarriedOutYet(t *testing.T) {
	two := planOf(t, 1, taskNeeding("b"), taskNeeding("a"))
	if got := Sinks(two.Tasks); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("Sinks(b, a) = %q, want [a b], in id order", got)
	}
	want := []Refusal{
		{Task: "", Reason: "the plan has 2 tasks that no task needs (a, b), and this release allows only one such task." + yet},
		{Task: "", Reason: "the plan has 2 tasks that merge (a, b), and this release merges one task of an issue." + yet},
	}
	if got := Supported(two, builtin); !reflect.DeepEqual(got, want) {
		t.Fatalf("Supported(a, b) =\n%+v\nwant\n%+v", got, want)
	}

	aToE := planOfTasksAToE(t)
	if got := Sinks(aToE.Tasks); !reflect.DeepEqual(got, []string{"e"}) {
		t.Fatalf("Sinks(the plan of tasks a to e) = %q, want [e]", got)
	}
	if got := Supported(aToE, builtin); len(got) != 0 {
		t.Fatalf("Supported(the plan of tasks a to e) = %+v, want none: e alone is a task that no task needs", got)
	}
}
