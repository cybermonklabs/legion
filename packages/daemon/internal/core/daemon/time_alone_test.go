package daemon_test

import (
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/core"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/daemon"
	"github.com/cybermonklabs/legion/packages/daemon/internal/core/workflow"
)

func quietStepIssue() workflow.State {
	return wfAt(1, wfLine())
}

func quietStartIssue() workflow.State {
	tester := workflow.LineStep{Phase: workflow.Testing, Role: workflow.Tester, Claim: wfClaim(workflow.Tester),
		ClaimAgent: "shared-tester"}
	issue := wfAt(1, []workflow.LineStep{{Phase: workflow.Implementing, Role: workflow.Implementer,
		Claim: wfClaim(workflow.Implementer), Implements: true}, tester})
	issue.Tasks = append(issue.Tasks, workflow.Task{ID: "b", At: 1, State: workflow.TaskRunning,
		Line: []workflow.LineStep{tester}})
	issue.Runs = append(issue.Runs, workflow.Run{Task: "b", Place: 1, Role: workflow.Tester,
		Claim: wfClaim(workflow.Tester), Entry: 1, Given: true})
	issue.Owed = append(issue.Owed, workflow.Owed{Effect: 1, Claim: wfClaim(workflow.Tester), Task: "b", Place: 1,
		Role: workflow.Tester, Entry: 1})
	issue.RunningAgentsKnown = true
	issue.RunningAgents = []workflow.AgentOccupant{{Task: "a", ClaimAgent: wfClaim(workflow.Implementer)},
		{Task: "b", ClaimAgent: "shared-tester"}}
	return issue
}

func TestAnOpenObligationOfEachKindTellsNoOneWhileOnlyTimePasses(t *testing.T) {
	t.Parallel()
	const opens core.Time = 5_000
	const hour core.Time = 3_600_000
	for _, c := range []struct {
		kind  string
		issue workflow.State
	}{
		{workflow.ObligationStep, quietStepIssue()},
		{"start", quietStartIssue()},
	} {
		t.Run(c.kind, func(t *testing.T) {
			t.Parallel()
			s, effects := daemon.StepWorkflow(wfOpened(c.issue), daemon.WorkflowCoreEvent(wfIssue,
				workflow.NewReport(opens, wfReport(workflow.Implementer, "", `{"head":"h2"}`))))
			var id daemon.ID
			for _, e := range s.Table.Entries {
				if e.ID.Kind == c.kind && e.Created == opens {
					id = e.ID
				}
			}
			if id == (daemon.ID{}) {
				t.Fatalf("the report opened no %s obligation at %d: entries %+v, effects %v", c.kind, opens, s.Table.Entries, wfKinds(effects))
			}
			for _, f := range effects {
				if f.Part == daemon.PartTable {
					t.Errorf("the open of %+v gave the runner the table effect %+v; an obligation asks for no time", id, f.Table)
				}
			}
			for _, p := range []daemon.Point{"work", "alert", "outage", "until"} {
				for _, after := range []core.Time{hour, 24 * hour} {
					next, out := daemon.StepWorkflow(s, daemon.WorkflowTableEvent(daemon.PointEvent(opens+after, id, p)))
					if len(out) != 0 || !reflect.DeepEqual(next, s) {
						t.Errorf("a %s point of %+v %d ms after it opened answered %v and changed the state %t; time alone tells no one",
							p, id, after, wfKinds(out), !reflect.DeepEqual(next, s))
					}
				}
			}
		})
	}
}
