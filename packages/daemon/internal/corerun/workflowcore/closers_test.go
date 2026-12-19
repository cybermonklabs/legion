package workflowcore_test

import (
	"slices"
	"sort"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
)

// closer is the production event that ends an obligation kind the workflow core opens, the daemon
// entry point that applies that event, and a drive of that entry point through the adapter over
// Postgres that answers whether the kind's obligation is still live after it.
type closer struct {
	event, entry string
	liveAfter    func(t *testing.T) int
}

// closers is each obligation kind the workflow core opens (workflow.OpenedKinds), with its closer.
var closers = map[string]closer{
	workflow.ObligationStep: {
		event: "delivered (workflow.NewDelivered)",
		entry: "internal/daemon workflowRuntime.owedTaskDelivered: the runner's Apply under workflowcore.DeliveredKey",
		liveAfter: func(t *testing.T) int {
			r, report := planned(t)
			first := r.apply(report.Key, workflow.NewReport(0, report))
			var owed core.EffectID
			for _, effect := range workflowEffects(first.Effects) {
				if effect.Kind == workflow.EffectOweTask {
					owed = effect.ID
				}
			}
			if live := liveOf(r, workflow.ObligationStep); owed == 0 || live != 1 {
				t.Fatalf("the planner's report owed %d with %d live step obligations, want an owe_task and its one obligation: the row's own premise", owed, live)
			}
			r.apply(workflowcore.DeliveredKey(owed), workflow.NewDelivered(0, owed))
			return liveOf(r, workflow.ObligationStep)
		},
	},
	"start": {
		event: "agent_available (workflow.NewAgentAvailable)",
		entry: "workflowcore.Events.AgentAvailable, the hand-on of each fact of the engine's handlers after its settle's starts (events.go)",
		liveAfter: func(t *testing.T) int {
			r, plannedReport := plannedRig(t)
			implementer := r.load(workflow.Event{}).Tasks[0].Line[1].Claim
			wait := workflow.Owe{Claim: implementer, Role: "implementer", Task: "default", Place: 2, Phase: workflow.Implementing,
				Report: plannedReport, Reason: "its agent works task b"}
			r.carry("busy", func(s *workflow.State) { s.Tasks[0].At, s.Tasks[0].Wait = 2, workflow.WaitAgent },
				workflow.Effect{Kind: workflow.EffectAwaitAgent, Owe: wait}, waitOpens(wait))
			return liveOf(r, "start")
		},
	},
}

// liveOf is the count of the issue's live workflow obligations of kind.
func liveOf(r *rig, kind string) int {
	return r.count(`select count(*) from core_live_obligations where core = $1 and issue = $2 and kind = $3`, workflowcore.Name, issueKey, kind)
}

// Every obligation kind the workflow core opens has a production event that ends it: closers holds
// a row for each kind of workflow.OpenedKinds and no other (the core's own test,
// TestTheCoreOpensOnlyStepAndStartObligations, replays every generated sequence and fails on an
// open of a kind OpenedKinds lacks), and each row's entry point, driven once through the adapter,
// leaves no obligation of its kind live. A kind the core opens with no row, or a row whose entry
// point no longer ends its kind, fails here.
func TestEveryKindTheCoreOpensHasAProductionCloser(t *testing.T) {
	t.Parallel()
	var rows []string
	for kind := range closers {
		rows = append(rows, kind)
	}
	sort.Strings(rows)
	kinds := slices.Clone(workflow.OpenedKinds)
	sort.Strings(kinds)
	if !slices.Equal(rows, kinds) {
		t.Fatalf("closers has rows for %v, want one for each kind the core opens, %v", rows, kinds)
	}
	for _, kind := range kinds {
		c := closers[kind]
		t.Run(kind, func(t *testing.T) {
			t.Parallel()
			if live := c.liveAfter(t); live != 0 {
				t.Fatalf("after %s through %s, %d %s obligations are live, want 0: the entry point no longer ends its kind", c.event, c.entry, live, kind)
			}
		})
	}
}
