package daemon_test

import (
	"fmt"
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

const (
	wfIssue = "LEG-7"
	wfOwner = "LEG-1/architect"
)

func wfClaim(role string) string { return wfIssue + "/" + role }

// wfAt is issue LEG-7 with task a standing at place of the line implementing, testing, whose step
// there was entered once and is owed: its owe effect is 2, the last effect the issue minted.
func wfAt(place int64, line []workflow.LineStep) workflow.State {
	step := line[place-1]
	return workflow.State{Issue: wfIssue, Tree: "LEG-1", Generation: 3, Owner: wfOwner,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2"},
		Tasks:       []workflow.Task{{ID: "a", Line: line, At: place, State: workflow.TaskRunning}},
		Runs: []workflow.Run{{Task: "a", Place: place, Role: step.Role, Claim: step.Claim, Entry: 1,
			Given: true}},
		Owed: []workflow.Owed{{Effect: 2, Claim: step.Claim, Task: "a", Place: place, Role: step.Role,
			Entry: 1}},
		LastEffect: 2}
}

func wfLine() []workflow.LineStep {
	return []workflow.LineStep{
		{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: wfClaim(workflow.Implementer),
			Implements: true},
		{Phase: workflow.Testing, Role: workflow.Tester, Claim: wfClaim(workflow.Tester)},
	}
}

// wfOwedID is the obligation of the task s owes first.
func wfOwedID(s workflow.State) daemon.ID {
	o := s.Owed[0]
	return daemon.ID{Kind: workflow.ObligationStep, Subject: wfSubject(s.Issue, o.Task, o.Place, o.Role, o.Entry),
		Episode: int64(o.Effect)}
}

func wfSubject(issue, task string, place int64, role string, entry int64) string {
	return fmt.Sprintf("%s/%s/%d/%s/%d", issue, task, place, role, entry)
}

// wfOpened is s with the table holding the obligation of each task s owes, opened at 900, as the
// step that owed it left it.
func wfOpened(l daemon.Limits, issues ...workflow.State) daemon.WorkflowState {
	var t daemon.Table
	for _, s := range issues {
		for _, o := range s.Owed {
			t, _ = daemon.StepTable(l, t, daemon.OpenEvent(900, core.Open{Kind: workflow.ObligationStep,
				Subject: wfSubject(s.Issue, o.Task, o.Place, o.Role, o.Entry), Episode: int64(o.Effect),
				Owner: s.Owner, WorkLimit: core.DeliverBound}))
		}
	}
	return daemon.WorkflowState{Table: t, Issues: issues}
}

func wfReport(role string, verdict, body string) workflow.Report {
	r := workflow.Report{Key: role + "-" + verdict, Claim: wfClaim(role), Role: role, Task: "a", Generation: 3,
		Serving: 3, Entry: 1, Commit: "h2", Verdict: verdict, Body: body}
	if body != "" {
		r.Write, r.Record, r.Version, r.Session = workflow.WriteWritten, "rec-"+r.Key, 1, "s-"+role
	}
	return r
}

func wfFind(t daemon.Table, id daemon.ID) (daemon.Entry, bool) {
	for _, e := range t.Entries {
		if e.ID == id {
			return e, true
		}
	}
	return daemon.Entry{}, false
}

// wfKinds names each effect by its part and kind, in order.
func wfKinds(effects []daemon.WorkflowEffect) []string {
	var out []string
	for _, f := range effects {
		switch f.Part {
		case daemon.PartWorkflow:
			out = append(out, "workflow "+string(f.Workflow.Kind))
		case daemon.PartTable:
			out = append(out, "table "+string(f.Table.Kind))
		default:
			out = append(out, "part "+string(f.Part))
		}
	}
	return out
}

func TestStepWorkflow(t *testing.T) {
	t.Parallel()
	l := daemon.DefaultLimits()

	t.Run("a report that moves its task on gives the table its close and its next step's open", func(t *testing.T) {
		t.Parallel()
		issue := wfAt(1, wfLine())
		s := wfOpened(l, issue)
		e := daemon.WorkflowCoreEvent(wfIssue, workflow.NewReport(5_000,
			wfReport(workflow.Implementer, "", `{"head":"h2"}`)))
		next, effects := daemon.StepWorkflow(l, s, e)

		wantIssue, coreEffects := workflow.Step(issue, e.Workflow)
		if !reflect.DeepEqual(next.Issues, []workflow.State{wantIssue}) {
			t.Fatalf("the issue's state is %+v, want the core's next state %+v", next.Issues, wantIssue)
		}
		if got, want := wfKinds(effects), []string{"workflow owe_task", "table ask_point", "table ask_point",
			"table ask_point", "workflow notice", "workflow end_step"}; !slices.Equal(got, want) {
			t.Fatalf("the step answered %v, want %v: the core's close and open go to the table, the rest pass", got, want)
		}
		if _, held := wfFind(next.Table, wfOwedID(issue)); held {
			t.Fatalf("the implementer's obligation is still in the table after the core closed it as advanced")
		}
		owed := wantIssue.Owed[0]
		id := daemon.ID{Kind: workflow.ObligationStep, Subject: wfSubject(wfIssue, "a", 2, workflow.Tester, 1),
			Episode: int64(owed.Effect)}
		entry, held := wfFind(next.Table, id)
		if !held || entry.Created != 5_000 || entry.WorkPoint != 5_000+l.WorkDeliver || entry.Owner != wfOwner {
			t.Fatalf("the tester's obligation in the table is %+v (held %v), want it created at 5000 with its work point at 5000 plus the deliver limit, owed by %s",
				entry, held, wfOwner)
		}
		for _, f := range effects {
			if f.Part == daemon.PartWorkflow && f.Issue != wfIssue {
				t.Fatalf("the core's effect %+v names issue %q, want %q", f, f.Issue, wfIssue)
			}
			if f.Part == daemon.PartWorkflow && coreEffects[slices.IndexFunc(coreEffects, func(c workflow.Effect) bool {
				return c.ID == f.Workflow.ID
			})] != f.Workflow {
				t.Fatalf("the core's effect %+v passed changed", f.Workflow)
			}
		}
	})

	t.Run("a pull request at the held completion's commit moves its task on and gives the table its next step's open", func(t *testing.T) {
		t.Parallel()
		issue := wfAt(1, wfLine())
		issue.Rows = []workflow.Row{{Task: "a", Place: 1, Role: workflow.Implementer, Claim: wfClaim(workflow.Implementer),
			Commit: "h3", Summary: "implemented", Record: "rec-impl", Version: 1, Report: `{"head":"h3"}`, Session: "s-impl"}}
		s := wfOpened(l, issue)
		pr := issue.PullRequest
		pr.Head = "h3"
		e := daemon.WorkflowCoreEvent(wfIssue, workflow.NewPullRequest(5_000,
			workflow.PullRequestEvent{Task: "a", PullRequest: pr, Own: true}))
		next, _ := daemon.StepWorkflow(l, s, e)
		moved, _ := workflow.Step(issue, e.Workflow)
		if len(moved.Owed) == 0 || moved.Tasks[0].At != 2 {
			t.Fatalf("the core did not move task a on to testing at the pull request: %+v", moved.Tasks)
		}
		owed := moved.Owed[len(moved.Owed)-1]
		id := daemon.ID{Kind: workflow.ObligationStep, Subject: wfSubject(wfIssue, "a", 2, workflow.Tester, 1),
			Episode: int64(owed.Effect)}
		entry, held := wfFind(next.Table, id)
		if !held || entry.Created != 5_000 || entry.WorkPoint != 5_000+l.WorkDeliver {
			t.Fatalf("the tester's obligation in the table is %+v (held %v), want it created at 5000 with the deliver limit", entry, held)
		}
	})

	t.Run("a delivery's close ends its obligation and answers nothing", func(t *testing.T) {
		t.Parallel()
		issue := wfAt(2, wfLine())
		s := wfOpened(l, issue)
		next, effects := daemon.StepWorkflow(l, s, daemon.WorkflowCoreEvent(wfIssue, workflow.NewDelivered(5_000, 2)))
		if effects != nil {
			t.Fatalf("the delivery answered %v, want no effect", wfKinds(effects))
		}
		if len(next.Table.Entries) != 0 || len(next.Issues[0].Owed) != 0 {
			t.Fatalf("after the delivery the table holds %+v and the issue owes %+v, want neither", next.Table.Entries,
				next.Issues[0].Owed)
		}
	})

	t.Run("a work point goes to the core that opened it, then the owner check tells its owner", func(t *testing.T) {
		t.Parallel()
		issue := wfAt(2, wfLine())
		s := wfOpened(l, issue)
		id := wfOwedID(issue)
		entry, _ := wfFind(s.Table, id)
		next, effects := daemon.StepWorkflow(l, s, daemon.WorkflowTableEvent(daemon.PointEvent(entry.WorkPoint, id,
			daemon.PointWork)))
		if got, want := wfKinds(effects), []string{"table owner_notice"}; !slices.Equal(got, want) {
			t.Fatalf("the work point answered %v, want %v", got, want)
		}
		if effects[0].Table.To != wfOwner || effects[0].Table.Ref != id {
			t.Fatalf("the owner notice is %+v, want it to tell %s of %+v", effects[0].Table, wfOwner, id)
		}
		after, _ := wfFind(next.Table, id)
		if !after.WorkDue || !after.OwnerTold || !reflect.DeepEqual(next.Issues, s.Issues) {
			t.Fatalf("after the work point the entry is %+v and the issues %+v; want it due and told, the issue as the core left it",
				after, next.Issues)
		}
	})

	// A stop's notice is told by today's notice path, not by the table, in this slice (INFRA-6532,
	// decided with LEGION on 2026-12-15): its Open makes no entry, so no work point, owner check,
	// controller point or outage point ever names it.
	t.Run("a fail with no step to return to stops its task and withdraws its obligation, and its notice escalates nowhere", func(t *testing.T) {
		t.Parallel()
		line := []workflow.LineStep{{Phase: workflow.StepPhase, Role: "auditor", Claim: wfClaim("auditor")},
			{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: wfClaim(workflow.Implementer),
				Implements: true}}
		issue := wfAt(1, line)
		s := wfOpened(l, issue)
		next, effects := daemon.StepWorkflow(l, s, daemon.WorkflowCoreEvent(wfIssue, workflow.NewReport(5_000,
			wfReport("auditor", workflow.VerdictFail, ""))))
		if got, want := wfKinds(effects), []string{"workflow stop", "workflow end_step"}; !slices.Equal(got, want) {
			t.Fatalf("the fail answered %v, want %v: the stop passes on and its notice asks for no point", got, want)
		}
		if slices.ContainsFunc(next.Table.Entries, func(e daemon.Entry) bool { return e.ID.Kind == workflow.ObligationNotice }) {
			t.Fatalf("the table holds a notice entry after the stop: %+v", next.Table.Entries)
		}
		if _, held := wfFind(next.Table, wfOwedID(issue)); held {
			t.Fatalf("the auditor's obligation is still in the table after the core withdrew it as stopped")
		}
		notice := daemon.ID{Kind: workflow.ObligationNotice, Subject: core.WorkflowNoticeSubject(wfIssue, "a"),
			Episode: int64(effects[0].Workflow.ID)}
		work := core.Time(5_000) + l.WorkNotice
		deadline := work + l.Budget()
		for _, p := range []struct {
			point daemon.Point
			at    core.Time
		}{
			{daemon.PointWork, work},
			{daemon.PointController, deadline - (l.Start/2 + l.Turn + 3*l.Runner)},
			{daemon.PointOutage, deadline - l.Runner},
		} {
			after, told := daemon.StepWorkflow(l, next, daemon.WorkflowTableEvent(daemon.PointEvent(p.at+l.Runner, notice, p.point)))
			if told != nil || !reflect.DeepEqual(after, next) {
				t.Fatalf("the %s point of the stop's notice answered %v and changed the state; want nothing", p.point, wfKinds(told))
			}
		}
	})

	t.Run("a place entered again withdraws the obligation it supersedes", func(t *testing.T) {
		t.Parallel()
		issue := wfAt(2, wfLine())
		// The implementer's task of entry 1 was still owed when testing began.
		issue.Runs = append([]workflow.Run{{Task: "a", Place: 1, Role: workflow.Implementer,
			Claim: wfClaim(workflow.Implementer), Entry: 1, Given: true}}, issue.Runs...)
		issue.Owed = append([]workflow.Owed{{Effect: 1, Claim: wfClaim(workflow.Implementer), Task: "a", Place: 1,
			Role: workflow.Implementer, Entry: 1}}, issue.Owed...)
		s := wfOpened(l, issue)
		superseded := wfOwedID(issue)
		next, effects := daemon.StepWorkflow(l, s, daemon.WorkflowCoreEvent(wfIssue, workflow.NewReport(5_000,
			wfReport(workflow.Tester, workflow.VerdictFail, `{"verdict":"fail"}`))))
		if _, held := wfFind(next.Table, superseded); held {
			t.Fatalf("the superseded implementer's obligation is still in the table; effects %v", wfKinds(effects))
		}
		if slices.ContainsFunc(effects, func(f daemon.WorkflowEffect) bool {
			k := f.Workflow.Kind
			return f.Part == daemon.PartWorkflow && (k == workflow.EffectOpen || k == workflow.EffectClose ||
				k == workflow.EffectMoot)
		}) {
			t.Fatalf("an open, close or moot passed through as an effect: %v", wfKinds(effects))
		}
	})

	t.Run("a work point of an obligation no workflow issue opened goes to no core, and its owner is told", func(t *testing.T) {
		t.Parallel()
		issue := wfAt(2, wfLine())
		s := wfOpened(l, issue)
		wait := daemon.ID{Kind: "wait", Subject: "w1", Episode: 1}
		s.Table, _ = daemon.StepTable(l, s.Table, daemon.OpenEvent(900, core.Open{Kind: wait.Kind,
			Subject: wait.Subject, Episode: 1, Owner: wfOwner, Until: 2_000}))
		next, effects := daemon.StepWorkflow(l, s, daemon.WorkflowTableEvent(daemon.PointEvent(2_000, wait,
			daemon.PointWork)))
		if got, want := wfKinds(effects), []string{"table owner_notice"}; !slices.Equal(got, want) {
			t.Fatalf("the work point answered %v, want %v", got, want)
		}
		if !reflect.DeepEqual(next.Issues, s.Issues) {
			t.Fatalf("the work point of another core's obligation changed the issues: %+v", next.Issues)
		}
	})

	t.Run("the runner gives the table only point events", func(t *testing.T) {
		t.Parallel()
		issue := wfAt(2, wfLine())
		s := wfOpened(l, issue)
		id := wfOwedID(issue)
		for _, e := range []daemon.TableEvent{
			daemon.OpenEvent(5_000, core.Open{Kind: "step", Subject: "LEG-7/b/1/tester/1", Episode: 9, Owner: wfOwner,
				WorkLimit: core.DeliverBound}),
			daemon.CloseEvent(5_000, core.Close{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode,
				Outcome: core.Delivered}),
			daemon.MootEvent(5_000, core.Moot{Kind: id.Kind, Subject: id.Subject, Episode: id.Episode,
				By: core.Backlog}),
			daemon.OwnerCheckEvent(5_000, id),
		} {
			next, effects := daemon.StepWorkflow(l, s, daemon.WorkflowTableEvent(e))
			if effects != nil || !reflect.DeepEqual(next, s) {
				t.Fatalf("the runner's %s changed the state or answered %v; only a core's effect opens, closes or withdraws an obligation",
					e.Kind, wfKinds(effects))
			}
		}
		// The words of a carried notice and of a restart are events the table no longer takes, so
		// even an entry whose owner was told stays.
		told := s
		told.Table.Entries = slices.Clone(s.Table.Entries)
		told.Table.Entries[0].OwnerTold = true
		for _, e := range []daemon.TableEvent{{Kind: "notice_carried", At: 5_000, Ref: id}, {Kind: "restart", At: 5_000}} {
			next, effects := daemon.StepWorkflow(l, told, daemon.WorkflowTableEvent(e))
			if effects != nil || !reflect.DeepEqual(next, told) {
				t.Fatalf("the runner's %s changed the state or answered %v", e.Kind, wfKinds(effects))
			}
		}
	})

	t.Run("an event of an issue the state does not hold, or of no part, changes nothing", func(t *testing.T) {
		t.Parallel()
		s := wfOpened(l, wfAt(1, wfLine()))
		for _, e := range []daemon.WorkflowEvent{
			daemon.WorkflowCoreEvent("LEG-404", workflow.NewReport(5_000, wfReport(workflow.Implementer, "", `{}`))),
			{Part: "a part no rule names", Issue: wfIssue, Workflow: workflow.NewRestart(5_000)},
		} {
			next, effects := daemon.StepWorkflow(l, s, e)
			if effects != nil || !reflect.DeepEqual(next, s) {
				t.Fatalf("%+v changed the state or answered %v", e, wfKinds(effects))
			}
		}
	})

	t.Run("the step leaves the state it was given as it was", func(t *testing.T) {
		t.Parallel()
		issues := []workflow.State{wfAt(1, wfLine()), {Issue: "LEG-8", Owner: wfOwner}}
		s := wfOpened(l, issues...)
		before := daemon.WorkflowState{Table: s.Table, Issues: slices.Clone(s.Issues)}
		before.Table.Entries = slices.Clone(s.Table.Entries)
		next, _ := daemon.StepWorkflow(l, s, daemon.WorkflowCoreEvent(wfIssue, workflow.NewReport(5_000,
			wfReport(workflow.Implementer, "", `{"head":"h2"}`))))
		if !reflect.DeepEqual(s, before) {
			t.Fatalf("the step changed the state it was given: %+v, was %+v", s, before)
		}
		if next.Issues[1].Issue != "LEG-8" || !reflect.DeepEqual(next.Issues[1], issues[1]) {
			t.Fatalf("the step changed another issue: %+v", next.Issues[1])
		}
	})
}
