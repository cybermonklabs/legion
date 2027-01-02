package plan

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/redact"
)

func needWord(id string) string { return "dispatch://ACME-1/artifact/plan-md#b-" + id }

func taskNeeding(id string, needs ...string) Task {
	return Task{ID: id, Steps: []Step{{Role: "implementer"}, {Role: "reviewer"}}, Needs: needs, Text: "What task " + id + " does."}
}

func planOfTasksAToE(t *testing.T) Plan {
	t.Helper()
	return planOf(t, 1, taskNeeding("a"), taskNeeding("b"), taskNeeding("c", needWord("b")),
		taskNeeding("d", needWord("a"), needWord("c")), taskNeeding("e", needWord("d")))
}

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
		{name: "the plan of tasks a to e", plan: planOfTasksAToE(t)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Validate(tc.plan, d); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Validate =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

func TestANeedIntoAnotherIssueIsRefused(t *testing.T) {
	d := Deployment{Roles: BuiltinRoles()}
	into := func(word string) Refusal {
		return Refusal{Task: "d", Reason: "task d needs " + word + ", which names another issue, ACME-2: a task can need only a task of this plan, " +
			"and an issue waits for another issue by a blocked_by link between the two, which dispatch issue blocker add makes."}
	}
	outside := func(word string, needs ...string) Task {
		task := taskNeeding("d", needs...)
		task.OutsideIssue = []string{word}
		return task
	}
	other := "dispatch://ACME-2/artifact/plan-md#b-a"
	for _, tc := range []struct {
		name  string
		task  Task
		needs []string
		want  []Refusal
	}{
		{name: "a reference to a task of another issue's plan", task: outside(other), want: []Refusal{into(other)}},
		{name: "that reference pinned, beside a task of this plan", task: outside(other+"@v2", needWord("a")),
			needs: []string{"a"}, want: []Refusal{into(other + "@v2")}},
		{name: "a reference to a block of another issue that is no task here", task: outside("dispatch://ACME-2/spec#b-r1"),
			want: []Refusal{into("dispatch://ACME-2/spec#b-r1")}},
		{name: "another issue itself", task: outside("dispatch://ACME-2"), want: []Refusal{into("dispatch://ACME-2")}},
		{name: "a block of another document of the plan's issue that is no task", task: taskNeeding("d", "dispatch://ACME-1/spec#b-r1"),
			want: []Refusal{{Task: "d", Reason: "task d needs dispatch://ACME-1/spec#b-r1, which names no task of this plan."}}},
		{name: "a reference whose @ starts no pin, quoted as a URL with credentials", task: outside(other + "@h.example"),
			want: []Refusal{into("dispatch://" + redact.URLWithCredentials)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := planOf(t, 1, taskNeeding("a"), tc.task)
			if got := p.Tasks[1].Needs; !reflect.DeepEqual(got, tc.needs) {
				t.Fatalf("d needs %q, want %q", got, tc.needs)
			}
			if got := Validate(p, d); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("Validate =\n%+v\nwant\n%+v", got, tc.want)
			}
		})
	}
}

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

func TestTwoTasksThatNoTaskNeedsAreTaken(t *testing.T) {
	two := planOf(t, 1, taskNeeding("b"), taskNeeding("a"))
	if got := Sinks(two.Tasks); !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Fatalf("Sinks(b, a) = %q, want [a b], in id order", got)
	}
	if got := Supported(two, builtin); len(got) != 0 {
		t.Fatalf("independent tasks were refused: %v", got)
	}

	aToE := planOfTasksAToE(t)
	if got := Sinks(aToE.Tasks); !reflect.DeepEqual(got, []string{"e"}) {
		t.Fatalf("Sinks(the plan of tasks a to e) = %q, want [e]", got)
	}
	if got := Supported(aToE, builtin); len(got) != 0 {
		t.Fatalf("Supported(the plan of tasks a to e) = %+v, want none: e alone is a task that no task needs", got)
	}
}
