package documentkit

import (
	"strings"
	"testing"
)

const planSizeRefKey = "CORE-1/plan-md"

func planTaskMarkdown(id, needs, body string) string {
	opening := ":::plan_task{#" + id
	if needs != "" {
		opening += " needs=\"" + needs + "\""
	}
	return opening + "}\n" + body + "\n:::\n"
}

func TestPlanSizeCountsOnlyTheNeedsOfTheSameDocument(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("The task says one thing. ", 24)
	markdown := strings.Join([]string{
		planTaskMarkdown("t1", strings.Join([]string{
			"dispatch://OTHER-1/artifact/plan-md#b-t3",
			"dispatch://CORE-1/artifact/notes-md#b-t3",
			"dispatch://CORE-1/spec#b-t3",
		}, " "), long),
		planTaskMarkdown("t2", "dispatch://CORE-1/artifact/plan-md#b-t1 dispatch://CORE-1/artifact/plan-md#b-t2", "Test it."),
		planTaskMarkdown("t3", "dispatch://CORE-1/artifact/plan-md#b-t2", long),
	}, "\n")

	size := PlanSizeFor(planSizeRefKey, nil, markdown)
	if size == nil {
		t.Fatalf("plan size of %q = nil, want the three tasks", markdown)
	}
	if len(size.Tasks) != 3 || size.Tasks[0].ID != "t1" || size.Tasks[1].ID != "t2" || size.Tasks[2].ID != "t3" {
		t.Fatalf("tasks = %#v, want t1, t2 and t3 in document order", size.Tasks)
	}
	tokens := 0
	for _, task := range size.Tasks {
		if task.Tokens <= 0 {
			t.Fatalf("task %s = %d tokens, want a count of its bytes", task.ID, task.Tokens)
		}
		tokens += task.Tokens
	}
	if size.Tokens != tokens {
		t.Fatalf("total = %d, want the %d tokens of its tasks", size.Tokens, tokens)
	}
	cut := size.Cut
	if cut == nil {
		t.Fatalf("size = %#v, want a cut: a need of t1 on t3 outside this document would close a cycle", size)
	}
	if cut.Needs != 1 || !cut.Proved {
		t.Fatalf("cut = %#v, want one needs across it, proved: of this document only t2 needs t1 and t3 needs t2", cut)
	}
	if strings.Join(cut.A.Tasks, " ") != "t1" || strings.Join(cut.B.Tasks, " ") != "t2 t3" {
		t.Fatalf("cut = %#v, want A = t1 and B = t2 t3, the nearer halves of the two cuts across one need", cut)
	}
}

func TestPlanSizeOfADocumentWithoutAPlanTaskIsAbsent(t *testing.T) {
	t.Parallel()
	for name, markdown := range map[string]string{
		"prose":           "# Plan\n\nThe plan says one thing.\n",
		"another block":   ":::requirement{#r1}\nThe requirement says one thing.\n:::\n",
		"broken markdown": ":::plan_task{#t1}\nUnclosed\n",
	} {
		if size := PlanSizeFor(planSizeRefKey, nil, markdown); size != nil {
			t.Errorf("plan size of %s = %#v, want none", name, size)
		}
	}
}

func TestPlanSizeOfOneTaskProposesNoCut(t *testing.T) {
	t.Parallel()
	size := PlanSizeFor(planSizeRefKey, nil, planTaskMarkdown("t1", "", "The task says one thing."))
	if size == nil || len(size.Tasks) != 1 || size.Cut != nil {
		t.Fatalf("plan size of one task = %#v, want the one task and no cut", size)
	}
}
