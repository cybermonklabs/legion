package daemon_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/daemon/leancopy"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// The reads and joins the workflow core asks are obligations the route opens and ends (LEGION
// 2026-12-17 22:45Z part (c)). Each case of TestReadJoinRoundObligations but the two superseded ones
// is the witness of its name in Cores/Daemon/WorkflowAsked.lean; the superseded ones are the moot
// rows of the copy's askedEnd (Cores/Daemon/Workflow.lean).

const askOwner = "L-1/architect"

// askGated is Cores/Workflow/Witnesses/Restated.lean's gatedState: task a at its testing place,
// task z keeping the merge's gate shut.
func askGated() workflow.State {
	return workflow.State{
		Issue: "L-7", Tree: "L-1", Generation: 3, Owner: askOwner, Attests: true,
		PullRequest: workflow.PullRequest{State: workflow.PullRequestOpen, Head: "h2", MergeState: "clean"},
		Tasks: []workflow.Task{
			{ID: "a", At: 2, State: workflow.TaskRunning, Line: []workflow.LineStep{
				{Phase: workflow.Implementing, Role: workflow.Implementer, Claim: "i", Implements: true},
				{Phase: workflow.Testing, Role: workflow.Tester, Claim: "t"},
				{Phase: workflow.Merging, Role: workflow.Merger, Claim: "m"},
			}},
			{ID: "z", At: 1, State: workflow.TaskRunning, Line: []workflow.LineStep{
				{Phase: workflow.Planning, Role: workflow.Planner, Claim: "q"},
			}},
		},
		Runs: []workflow.Run{
			{Task: "a", Place: 1, Role: workflow.Implementer, Claim: "i", Entry: 1, Given: true},
			{Task: "a", Place: 2, Role: workflow.Tester, Claim: "t", Entry: 1, Given: true},
		},
	}
}

// askGatedPass is the tester's pass of task a, which the shut gate holds.
func askGatedPass() workflow.Report {
	return workflow.Report{Key: "tester-1", Claim: "t", Role: workflow.Tester, Task: "a", Generation: 3, Serving: 3,
		Entry: 1, Commit: "h2", Verdict: workflow.VerdictPass, Body: "{}", Write: workflow.WriteWritten,
		Record: "rec", Version: 1, Session: "s"}
}

// askCovered is askGated with a read of task a's own head that stands (workflow.OwnHeadCovered).
func askCovered() workflow.State {
	s := askGated()
	s.Tasks[0].JoinedHead = "h2"
	s.Tasks[0].JoinedInputs = []workflow.Input{{Key: "head:a", Head: "h2"}}
	return s
}

// askJoin is issue L-7 with task c at place 1 at join attempt attempt, waiting for wait; a task that
// waits for its join waits for its carried join.
func askJoin(wait string, attempt int64) workflow.State {
	return workflow.State{
		Issue: "L-7", Tree: "L-1", Generation: 3, Owner: askOwner,
		Tasks: []workflow.Task{{ID: "c", At: 1, State: workflow.TaskRunning, Wait: wait,
			JoinUnqueued: wait == workflow.WaitJoin, JoinAttempt: attempt,
			Line: []workflow.LineStep{{Phase: workflow.Testing, Role: workflow.Tester, Claim: "t"}}}},
	}
}

// askHeld is the table the open of one obligation of kind and subject, episode 1, made at 200.
func askHeld(t *testing.T, l daemon.Limits, kind, subject string) daemon.Table {
	t.Helper()
	tab, effects := daemon.StepTable(l, daemon.Table{}, daemon.OpenEvent(200, core.Open{Kind: kind, Subject: subject,
		Episode: 1, Owner: askOwner, WorkLimit: core.DeliverBound}))
	if len(tab.Entries) != 1 || len(effects) != 3 {
		t.Fatalf("the table did not open %s %s: %v", kind, subject, effects)
	}
	return tab
}

// askEntries are the entries of the kinds the route opens for the core's asks.
func askEntries(tab daemon.Table) []daemon.Entry {
	var out []daemon.Entry
	for _, x := range tab.Entries {
		if x.ID.Kind == "read" || x.ID.Kind == "join" {
			out = append(out, x)
		}
	}
	return out
}

// askForwarded is the first effect of kind the step passed on from the core.
func askForwarded(effects []daemon.WorkflowEffect, kind workflow.EffectKind) (workflow.Effect, bool) {
	for _, f := range effects {
		if f.Part == daemon.PartWorkflow && f.Workflow.Kind == kind {
			return f.Workflow, true
		}
	}
	return workflow.Effect{}, false
}

// askTable says whether the step's effects hold a table effect of kind.
func askTable(effects []daemon.WorkflowEffect, kind daemon.TableEffectKind) bool {
	for _, f := range effects {
		if f.Part == daemon.PartTable && f.Table.Kind == kind {
			return true
		}
	}
	return false
}

// askWant is one asked entry after the step; its episode is the ID of the effect the step passed on.
type askWant struct {
	Kind, Subject string
	Created       core.Time
	WorkPoint     core.Time
}

func TestReadJoinRoundObligations(t *testing.T) {
	l := daemon.DefaultLimits()
	readID := daemon.ID{Kind: "read", Subject: "L-7/a/2/read/0/1", Episode: 1}
	joinID := daemon.ID{Kind: "join", Subject: "L-7/c/1/join/2", Episode: 1}
	cases := []struct {
		name string
		// step runs the case from its start: StepWorkflow of one event.
		step      func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEffect)
		ask       workflow.EffectKind // a precondition: the core asks this effect in the step
		want      []askWant
		wantOwner bool // an owner_notice in the step's effects
	}{
		{
			name: "read_opened_routed: a read_attestations effect opens a read obligation",
			step: func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEffect) {
				return daemon.StepWorkflow(l, daemon.WorkflowState{Issues: []workflow.State{askGated()}},
					daemon.WorkflowCoreEvent("L-7", workflow.NewReport(200, askGatedPass())))
			},
			ask:  workflow.EffectReadInputs,
			want: []askWant{{Kind: "read", Subject: readID.Subject, Created: 200, WorkPoint: 200 + l.WorkDeliver}},
		},
		{
			name: "join_opened_routed: a carried join opens a join obligation",
			step: func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEffect) {
				return daemon.StepWorkflow(l, daemon.WorkflowState{Issues: []workflow.State{askJoin(workflow.WaitJoin, 2)}},
					daemon.WorkflowCoreEvent("L-7", workflow.NewSettle(300)))
			},
			ask:  workflow.EffectJoin,
			want: []askWant{{Kind: "join", Subject: joinID.Subject, Created: 300, WorkPoint: 300 + l.WorkDeliver}},
		},
		{
			name: "read_answered_at_work_point: the read stands, so it closes answered and no owner is told",
			step: func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEffect) {
				return daemon.StepWorkflow(l, daemon.WorkflowState{Table: askHeld(t, l, "read", readID.Subject),
					Issues: []workflow.State{askCovered()}},
					daemon.WorkflowTableEvent(daemon.PointEvent(200+l.WorkDeliver, readID, daemon.PointWork)))
			},
		},
		{
			name: "join_made_at_work_point: the join was made, so it closes joined and no owner is told",
			step: func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEffect) {
				return daemon.StepWorkflow(l, daemon.WorkflowState{Table: askHeld(t, l, "join", joinID.Subject),
					Issues: []workflow.State{askJoin("", 2)}},
					daemon.WorkflowTableEvent(daemon.PointEvent(200+l.WorkDeliver, joinID, daemon.PointWork)))
			},
		},
		{
			name: "read_answered_after_step: a settle finds the read standing before its work point and closes it",
			step: func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEffect) {
				return daemon.StepWorkflow(l, daemon.WorkflowState{Table: askHeld(t, l, "read", readID.Subject),
					Issues: []workflow.State{askCovered()}},
					daemon.WorkflowCoreEvent("L-7", workflow.NewSettle(1000)))
			},
		},
		{
			name: "join_made_after_step: a settle finds the join made before its work point and closes it",
			step: func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEffect) {
				return daemon.StepWorkflow(l, daemon.WorkflowState{Table: askHeld(t, l, "join", joinID.Subject),
					Issues: []workflow.State{askJoin("", 2)}},
					daemon.WorkflowCoreEvent("L-7", workflow.NewSettle(1000)))
			},
		},
		{
			// Task a stands at its merge place, where it has no run: the read asked at place 2 is no longer
			// the read the core would ask, so the route withdraws it (entry_superseded).
			name: "read_superseded_after_step: a settle finds the read no longer asked and withdraws it",
			step: func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEffect) {
				s := askGated()
				s.Tasks[0].At = 3
				return daemon.StepWorkflow(l, daemon.WorkflowState{Table: askHeld(t, l, "read", readID.Subject),
					Issues: []workflow.State{s}},
					daemon.WorkflowCoreEvent("L-7", workflow.NewSettle(1000)))
			},
		},
		{
			// Task c is at join attempt 3: the route withdraws the join of attempt 2 before the core's
			// effects, and the carried join of attempt 3 the settle asks opens its own obligation.
			name: "join_superseded_after_step: a settle finds the join attempt moved past it, withdraws it and opens the new one",
			step: func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEffect) {
				return daemon.StepWorkflow(l, daemon.WorkflowState{Table: askHeld(t, l, "join", joinID.Subject),
					Issues: []workflow.State{askJoin(workflow.WaitJoin, 3)}},
					daemon.WorkflowCoreEvent("L-7", workflow.NewSettle(1000)))
			},
			ask:  workflow.EffectJoin,
			want: []askWant{{Kind: "join", Subject: "L-7/c/1/join/3", Created: 1000, WorkPoint: 1000 + l.WorkDeliver}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			next, effects := tc.step(t)
			var askedEffect workflow.Effect
			if tc.ask != "" {
				f, ok := askForwarded(effects, tc.ask)
				if !ok {
					t.Fatalf("precondition: the step passed on no %s effect: %v", tc.ask, effects)
				}
				askedEffect = f
			}
			if told := askTable(effects, daemon.OwnerNotice); told != tc.wantOwner {
				t.Errorf("owner told: %v, want %v", told, tc.wantOwner)
			}
			for _, refused := range []daemon.TableEffectKind{daemon.RefuseClose, daemon.RefuseMoot, daemon.RefuseEnd} {
				if askTable(effects, refused) {
					t.Errorf("the table answered %s: %+v", refused, effects)
				}
			}
			got := askEntries(next.Table)
			if len(got) != len(tc.want) {
				t.Fatalf("asked entries after the step: %d, want %d: %+v", len(got), len(tc.want), got)
			}
			for i, w := range tc.want {
				x := got[i]
				wantID := daemon.ID{Kind: w.Kind, Subject: w.Subject, Episode: int64(askedEffect.ID)}
				if x.ID != wantID || x.Owner != askOwner || x.Created != w.Created || x.WorkPoint != w.WorkPoint {
					t.Errorf("entry %d: %+v, want ID %+v, owner %s, created %d, work point %d", i, x, wantID,
						askOwner, w.Created, w.WorkPoint)
				}
			}
		})
	}
}

func TestReadJoinRoundOutcomes(t *testing.T) {
	for _, tc := range []struct {
		kind    string
		outcome core.Outcome
		want    bool
	}{
		{"read", "answered", true},
		{"join", "joined", true},
		{"read", "joined", false},
		{"join", "answered", false},
	} {
		t.Run(fmt.Sprintf("%s_%s", tc.kind, tc.outcome), func(t *testing.T) {
			if got := core.ValidOutcome(tc.kind, tc.outcome); got != tc.want {
				t.Errorf("ValidOutcome(%q, %q) = %v, want %v", tc.kind, tc.outcome, got, tc.want)
			}
		})
	}
}

// askFrozen is a planted fault: the step's table keeps the read and join entries it held and gains
// none, as the route did before LEGION 2026-12-17 22:45Z part (c).
func askFrozen(l daemon.Limits, s daemon.WorkflowState, e daemon.WorkflowEvent) (daemon.WorkflowState, []daemon.WorkflowEffect) {
	next, effects := daemon.StepWorkflow(l, s, e)
	entries := slices.DeleteFunc(slices.Clone(next.Table.Entries), func(x daemon.Entry) bool {
		return x.ID.Kind == "read" || x.ID.Kind == "join"
	})
	next.Table.Entries = append(entries, askEntries(s.Table)...)
	return next, effects
}

// The route's reads and joins (workflow.go) and its Lean copy (Cores/Daemon/Workflow.lean) agree on
// the whole next state and every effect after each event of runs that open, answer, withdraw and
// leave unanswered an asked read and an asked join. The fixed seeds of TestWorkflowStepAgreesWithLean
// reach the read's open, but no join and no end of either. Each run disagrees under askFrozen, so
// each exercises an open or an end.
func TestWorkflowAskedAgreesWithLean(t *testing.T) {
	t.Parallel()
	wfRequireLean(t)
	l := daemon.DefaultLimits()
	readID := daemon.ID{Kind: "read", Subject: "L-7/a/2/read/0/1", Episode: 1}
	joinID := daemon.ID{Kind: "join", Subject: "L-7/c/1/join/2", Episode: 1}
	// unanswered is first, then the work, controller and outage point events, each at its point, of
	// the entry of kind that first opens from start.
	unanswered := func(t *testing.T, start daemon.WorkflowState, first daemon.WorkflowEvent, kind string) []daemon.WorkflowEvent {
		t.Helper()
		next, _ := daemon.StepWorkflow(l, start, first)
		for _, x := range next.Table.Entries {
			if x.ID.Kind == kind {
				return []daemon.WorkflowEvent{first,
					daemon.WorkflowTableEvent(daemon.PointEvent(x.WorkPoint, x.ID, daemon.PointWork)),
					daemon.WorkflowTableEvent(daemon.PointEvent(x.ControllerPoint, x.ID, daemon.PointController)),
					daemon.WorkflowTableEvent(daemon.PointEvent(x.OutagePoint, x.ID, daemon.PointOutage))}
			}
		}
		t.Fatalf("the first event opened no %s entry: %+v", kind, next.Table.Entries)
		return nil
	}
	settle := daemon.WorkflowCoreEvent("L-7", workflow.NewSettle(1000))
	for _, c := range []struct {
		name string
		run  func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEvent)
	}{
		{"a read the tester's held pass asks, unanswered to its outage", func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEvent) {
			start := daemon.WorkflowState{Issues: []workflow.State{askGated()}}
			return start, unanswered(t, start, daemon.WorkflowCoreEvent("L-7", workflow.NewReport(200, askGatedPass())), "read")
		}},
		{"a join the settle carries, unmade to its outage", func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEvent) {
			start := daemon.WorkflowState{Issues: []workflow.State{askJoin(workflow.WaitJoin, 2)}}
			return start, unanswered(t, start, daemon.WorkflowCoreEvent("L-7", workflow.NewSettle(300)), "join")
		}},
		{"a read answered at its work point", func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEvent) {
			return daemon.WorkflowState{Table: askHeld(t, l, "read", readID.Subject), Issues: []workflow.State{askCovered()}},
				[]daemon.WorkflowEvent{daemon.WorkflowTableEvent(daemon.PointEvent(200+l.WorkDeliver, readID, daemon.PointWork))}
		}},
		{"a read answered after a step", func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEvent) {
			return daemon.WorkflowState{Table: askHeld(t, l, "read", readID.Subject), Issues: []workflow.State{askCovered()}},
				[]daemon.WorkflowEvent{settle}
		}},
		{"a read no longer asked, withdrawn after a step", func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEvent) {
			s := askGated()
			s.Tasks[0].At = 3
			return daemon.WorkflowState{Table: askHeld(t, l, "read", readID.Subject), Issues: []workflow.State{s}},
				[]daemon.WorkflowEvent{settle}
		}},
		{"a read of an issue the step does not hold, withdrawn at its work point", func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEvent) {
			return daemon.WorkflowState{Table: askHeld(t, l, "read", readID.Subject)},
				[]daemon.WorkflowEvent{daemon.WorkflowTableEvent(daemon.PointEvent(200+l.WorkDeliver, readID, daemon.PointWork))}
		}},
		{"a join made at its work point", func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEvent) {
			return daemon.WorkflowState{Table: askHeld(t, l, "join", joinID.Subject), Issues: []workflow.State{askJoin("", 2)}},
				[]daemon.WorkflowEvent{daemon.WorkflowTableEvent(daemon.PointEvent(200+l.WorkDeliver, joinID, daemon.PointWork))}
		}},
		{"a join made after a step", func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEvent) {
			return daemon.WorkflowState{Table: askHeld(t, l, "join", joinID.Subject), Issues: []workflow.State{askJoin("", 2)}},
				[]daemon.WorkflowEvent{settle}
		}},
		{"a join whose attempt moved past it, withdrawn and asked again after a step", func(t *testing.T) (daemon.WorkflowState, []daemon.WorkflowEvent) {
			return daemon.WorkflowState{Table: askHeld(t, l, "join", joinID.Subject), Issues: []workflow.State{askJoin(workflow.WaitJoin, 3)}},
				[]daemon.WorkflowEvent{settle}
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			start, evs := c.run(t)
			d, err := wfCompare(leancopy.Workflow, daemon.StepWorkflow, l, start, evs, nil)
			if err != nil {
				t.Fatal(err)
			}
			if d != nil {
				t.Fatalf("the route and its Lean copy differ first at %v", d)
			}
			d, err = wfCompare(leancopy.Workflow, askFrozen, l, start, evs, nil)
			if err != nil {
				t.Fatal(err)
			}
			if d == nil {
				t.Fatal("control: the planted fault askFrozen agrees with the copy, so the run opens and ends no read or join")
			}
			t.Logf("the comparison failed as planted: %v", d)
		})
	}
}
