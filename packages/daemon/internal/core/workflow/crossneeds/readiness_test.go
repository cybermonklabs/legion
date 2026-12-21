package crossneeds

import (
	"slices"
	"testing"
)

func selected(issue, block string) SelectedRef {
	return SelectedRef{
		Task:      TaskRef{OriginIssue: issue, OriginalBlock: block},
		Selection: Selection{Document: "plan-" + issue, Generation: 13, Version: 2},
	}
}

func TestQualifiedNeedResolvesAgainstSelectedPlan(t *testing.T) {
	t.Parallel()
	child := selected("ACME-2", "build")
	parent := selected("ACME-1", "build")
	consumer := Task{Selected: parent, Repository: "owner/app", Needs: []SelectedRef{child}}
	pass := FinalPass{Revision: "new", Attempt: 9}
	source := TaskFacts{Selected: child, Availability: Active, Repository: "owner/lib",
		WorkRevision: "new", FinalAttempt: 9, LastPass: &pass}
	lastPass := InputProof{Selected: child, Repository: "owner/lib", Evidence: Evidence{
		Milestone: LastPass, Pass: pass,
	}}
	main := MainMerge{ProofRevision: "new", ContainingRevision: "main-merge"}
	ownMain := InputProof{Selected: child, Repository: "owner/lib", Evidence: Evidence{
		Milestone: OwnMain, Main: main,
	}}
	for _, c := range []struct {
		name  string
		alter func(*TaskFacts, *Task)
		want  *InputProof
	}{
		{name: "current final step passed", want: &lastPass},
		{name: "same block in the wrong issue", alter: func(row *TaskFacts, _ *Task) { row.Selected = parent }},
		{name: "recreated block is not the original task", alter: func(row *TaskFacts, _ *Task) {
			row.Selected.Task.OriginalBlock = "build-recreated"
		}},
		{name: "unselected document", alter: func(row *TaskFacts, _ *Task) { row.Selected.Selection.Document = "draft" }},
		{name: "stale generation", alter: func(row *TaskFacts, _ *Task) { row.Selected.Selection.Generation-- }},
		{name: "stale document version", alter: func(row *TaskFacts, _ *Task) { row.Selected.Selection.Version-- }},
		{name: "inactive", alter: func(row *TaskFacts, _ *Task) { row.Availability = Inactive }},
		{name: "inaccessible", alter: func(row *TaskFacts, _ *Task) { row.Availability = Inaccessible }},
		{name: "different daemon", alter: func(row *TaskFacts, _ *Task) { row.Availability = OtherDaemon }},
		{name: "implementation head is not the final report", alter: func(row *TaskFacts, _ *Task) { row.LastPass = nil }},
		{name: "current revision changed", alter: func(row *TaskFacts, _ *Task) { row.WorkRevision = "newer" }},
		{name: "old attempt at the same revision", alter: func(row *TaskFacts, _ *Task) { row.FinalAttempt++ }},
		{name: "empty revision", alter: func(row *TaskFacts, _ *Task) {
			row.WorkRevision = ""
			row.LastPass = &FinalPass{Attempt: 9}
		}},
		{name: "self-merger has passed but has not merged", alter: func(row *TaskFacts, _ *Task) { row.OwnMerge = true }},
		{name: "self-merger passed for its attester", alter: func(row *TaskFacts, task *Task) {
			row.OwnMerge = true
			task.Attests = []TaskRef{child.Task}
		}, want: &lastPass},
		{name: "same block in another issue is not the attested task", alter: func(row *TaskFacts, task *Task) {
			row.OwnMerge = true
			task.Attests = []TaskRef{parent.Task}
		}},
		{name: "merge into another issue is not main evidence", alter: func(row *TaskFacts, _ *Task) {
			row.OwnMerge = true
			row.MainMerge = &MainMerge{ProofRevision: "new"}
		}},
		{name: "main contains different work", alter: func(row *TaskFacts, _ *Task) {
			row.OwnMerge = true
			row.MainMerge = &MainMerge{ProofRevision: "old", ContainingRevision: "main-merge"}
		}},
		{name: "current work is on main", alter: func(row *TaskFacts, _ *Task) {
			row.OwnMerge = true
			row.MainMerge = &main
		}, want: &ownMain},
	} {
		t.Run(c.name, func(t *testing.T) {
			row, task := source, consumer
			if c.alter != nil {
				c.alter(&row, &task)
			}
			got, ok := NeedsDone(State{row}, task)
			if c.want == nil {
				if ok || len(got) != 0 {
					t.Fatalf("needs = %v, %t; want no proving vector", got, ok)
				}
				return
			}
			if !ok || !slices.Equal(got, []InputProof{*c.want}) || got[0].Revision() != "new" {
				t.Fatalf("needs = %v, %t; want %v, true, at work revision new", got, ok, *c.want)
			}
		})
	}
}

func TestQualifiedNeedAcceptsZeroCountersWithExactEvidence(t *testing.T) {
	t.Parallel()
	source := SelectedRef{Task: TaskRef{OriginIssue: "ACME-2", OriginalBlock: "build"}, Selection: Selection{Document: "plan"}}
	pass := FinalPass{Revision: "first"}
	state := State{{Selected: source, Availability: Active, Repository: "owner/lib", WorkRevision: "first", LastPass: &pass}}
	consumer := Task{Selected: selected("ACME-1", "test"), Repository: "owner/app", Needs: []SelectedRef{source}}
	want := []InputProof{{Selected: source, Repository: "owner/lib", Evidence: Evidence{Milestone: LastPass, Pass: pass}}}
	if got, ok := NeedsDone(state, consumer); !ok || !slices.Equal(got, want) {
		t.Fatalf("exact proof at generation, version and attempt zero = %v, %t, want %v, true", got, ok, want)
	}
}

func TestQualifiedFirstStartRechecksTheCompleteTicket(t *testing.T) {
	t.Parallel()
	child := selected("ACME-2", "build")
	sibling := selected("ACME-3", "build")
	pass := FinalPass{Revision: "shared-sha", Attempt: 2}
	source := func(ref SelectedRef, repo string) TaskFacts {
		return TaskFacts{Selected: ref, Availability: Active, Repository: repo,
			WorkRevision: "shared-sha", FinalAttempt: 2, LastPass: &pass}
	}
	task := Task{Selected: selected("ACME-1", "test"), Repository: "owner/app",
		Needs: []SelectedRef{sibling, child}}
	state := State{source(child, "owner/lib"), source(sibling, "owner/app")}
	gates := LocalGates{EnqueueOpen: true, FirstStartOpen: true}
	ticket, ok := Enqueue(state, task, gates)
	if !ok || !FirstStart(state, task, gates, ticket) {
		t.Fatal("two current needs with the local gates open did not allow first start")
	}
	wantLocal := InputProof{Selected: sibling, Repository: "owner/app",
		Evidence: Evidence{Milestone: LastPass, Pass: pass}}
	wantForeign := InputProof{Selected: child, Repository: "owner/lib",
		Evidence: Evidence{Milestone: LastPass, Pass: pass}}
	if !slices.Equal(ticket.Inputs, []InputProof{wantLocal, wantForeign}) {
		t.Fatalf("ticket = %+v, want the full vector in need order", ticket)
	}
	if got := SameRepositoryInputs(task.Repository, ticket.Inputs); !slices.Equal(got, []InputProof{wantLocal}) {
		t.Errorf("join inputs = %v, want only the input from the worker's repository", got)
	}
	if got := OtherRepositoryInputs(task.Repository, ticket.Inputs); !slices.Equal(got, []InputProof{wantForeign}) {
		t.Errorf("separate inputs = %v, want the exact foreign input", got)
	}
	unrelated := source(selected("ACME-4", "build"), "owner/app")
	unrelated.FinalAttempt++
	if got, allowed := Enqueue(append(State{unrelated}, state...), task, gates); !allowed || !slices.Equal(got.Inputs, ticket.Inputs) {
		t.Errorf("changing an unrelated build changed readiness: %+v, %t", got, allowed)
	}
	if got, allowed := NeedsDone(state[:1], task); allowed || len(got) != 0 {
		t.Errorf("one missing input left a partial proving vector: %v, %t", got, allowed)
	}
	if _, allowed := Enqueue(state, task, LocalGates{}); allowed {
		t.Error("enqueue ignored its local gate")
	}
	for _, c := range []struct {
		name  string
		alter func(State, *Task, *LocalGates, *Ticket)
	}{
		{name: "local gate closed", alter: func(_ State, _ *Task, g *LocalGates, _ *Ticket) { g.FirstStartOpen = false }},
		{name: "subject selection changed", alter: func(_ State, t *Task, _ *LocalGates, _ *Ticket) { t.Selected.Selection.Version++ }},
		{name: "subject repository changed", alter: func(_ State, t *Task, _ *LocalGates, _ *Ticket) { t.Repository = "owner/other" }},
		{name: "reordered delivery", alter: func(_ State, _ *Task, _ *LocalGates, t *Ticket) { slices.Reverse(t.Inputs) }},
		{name: "old delivery after a new pass at the same revision", alter: func(s State, _ *Task, _ *LocalGates, _ *Ticket) {
			s[0].FinalAttempt++
			s[0].LastPass = &FinalPass{Revision: "shared-sha", Attempt: 3}
		}},
		{name: "source repository changed", alter: func(s State, _ *Task, _ *LocalGates, _ *Ticket) { s[0].Repository = "owner/replaced" }},
	} {
		t.Run(c.name, func(t *testing.T) {
			rows, consumer, open, queued := slices.Clone(state), task, gates, ticket
			queued.Inputs = slices.Clone(queued.Inputs)
			c.alter(rows, &consumer, &open, &queued)
			if FirstStart(rows, consumer, open, queued) {
				t.Fatal("first start used a ticket that no longer matches the current task and every input")
			}
		})
	}
}

func TestQualifiedFirstStartRechecksTheMainEvidence(t *testing.T) {
	t.Parallel()
	subject := Task{Selected: selected("ACME-1", "use-build"), Repository: "owner/app"}
	source := TaskFacts{
		Selected: selected("ACME-2", "build"), Availability: Active, Repository: "owner/app",
		WorkRevision: "feature", OwnMerge: true,
		MainMerge: &MainMerge{ProofRevision: "feature", ContainingRevision: "main-1"},
	}
	subject.Needs = []SelectedRef{source.Selected}
	open := LocalGates{EnqueueOpen: true, FirstStartOpen: true}
	ticket, ok := Enqueue(State{source}, subject, open)
	if !ok || !FirstStart(State{source}, subject, open, ticket) {
		t.Fatal("current main evidence did not allow start")
	}
	source.MainMerge = &MainMerge{ProofRevision: "feature", ContainingRevision: "main-2"}
	fresh, ok := Enqueue(State{source}, subject, open)
	if !ok || !FirstStart(State{source}, subject, open, fresh) {
		t.Fatal("the replacement main evidence did not allow start with a new ticket")
	}
	if FirstStart(State{source}, subject, open, ticket) {
		t.Fatal("first start reused a ticket from a different main revision")
	}
}
