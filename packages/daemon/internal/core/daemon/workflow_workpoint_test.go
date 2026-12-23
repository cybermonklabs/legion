package daemon_test

import (
	"reflect"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
)

// A start's work point reaches the core of the issue its subject names, and no other: with LEG-7 and
// LEG-8 each holding a start whose agent is free, the point of one issue's start starts that issue's
// waiter and leaves the other issue and its start as they were. A start of an issue the state holds
// no core for (LEG-9) changes no issue, and its owner is told. The work points of the step and wait
// kinds are TestStepWorkflow's.
func TestWorkflowWorkPointRoutesToIssue(t *testing.T) {
	t.Parallel()
	l := daemon.DefaultLimits()
	keys := []string{"LEG-7", "LEG-8"}
	s := wfOpened(l, wfSharedTesterIssue(keys[0]), wfSharedTesterIssue(keys[1]))
	for _, key := range keys {
		for _, e := range wfStartWaitEvents(key, true) {
			s, _ = daemon.StepWorkflow(l, s, e)
		}
		if len(s.Issues[slices.Index(keys, key)].AgentWaiters) != 1 {
			t.Fatalf("%s holds the waiters %+v before the point, want task a's start", key,
				s.Issues[slices.Index(keys, key)].AgentWaiters)
		}
	}
	nowhere := wfStartRef("LEG-9")
	s.Table, _ = daemon.StepTable(l, s.Table, daemon.OpenEvent(900, core.Open{Kind: nowhere.Kind, Subject: nowhere.Subject,
		Episode: nowhere.Episode, Owner: wfOwner, WorkLimit: core.StartBound}))

	for i, key := range keys {
		t.Run("the start of "+key, func(t *testing.T) {
			ref, other := wfStartRef(key), wfStartRef(keys[1-i])
			entry, held := wfFind(s.Table, ref)
			if !held {
				t.Fatalf("the table holds no start %+v: %+v", ref, s.Table.Entries)
			}
			next, effects := daemon.StepWorkflow(l, s, daemon.WorkflowTableEvent(daemon.PointEvent(entry.WorkPoint, ref,
				daemon.PointWork)))
			if waiters := next.Issues[i].AgentWaiters; len(waiters) != 0 {
				t.Errorf("%s still holds the waiters %+v after its start's work point", key, waiters)
			}
			if !reflect.DeepEqual(next.Issues[1-i], s.Issues[1-i]) {
				t.Errorf("the point of %s's start changed %s:\n%+v\nwant\n%+v", key, keys[1-i], next.Issues[1-i], s.Issues[1-i])
			}
			if _, held := wfFind(next.Table, ref); held {
				t.Errorf("the start %+v is still in the table after its core started it", ref)
			}
			if before, _ := wfFind(s.Table, other); !slices.Contains(next.Table.Entries, before) {
				t.Errorf("the point of %s's start changed the entry of %s's start: %+v", key, keys[1-i], next.Table.Entries)
			}
			owed := slices.ContainsFunc(effects, func(f daemon.WorkflowEffect) bool {
				return f.Part == daemon.PartWorkflow && f.Issue == key && f.Workflow.Kind == workflow.EffectOweTask &&
					f.Workflow.Owe.Task == "a" && f.Workflow.Owe.Place == 2
			})
			if !owed || slices.ContainsFunc(effects, func(f daemon.WorkflowEffect) bool {
				return f.Part == daemon.PartWorkflow && f.Issue != key || f.Part == daemon.PartTable && f.Table.Kind == daemon.OwnerNotice
			}) {
				t.Errorf("the point of %s's start answered %v (%+v), want %s's owe of task a's testing step and no owner notice",
					key, wfKinds(effects), effects, key)
			}
		})
	}

	t.Run("the start of an issue no core holds", func(t *testing.T) {
		entry, _ := wfFind(s.Table, nowhere)
		next, effects := daemon.StepWorkflow(l, s, daemon.WorkflowTableEvent(daemon.PointEvent(entry.WorkPoint, nowhere,
			daemon.PointWork)))
		if !reflect.DeepEqual(next.Issues, s.Issues) {
			t.Errorf("the point of LEG-9's start changed the issues: %+v", next.Issues)
		}
		if got, want := wfKinds(effects), []string{"table owner_notice"}; !slices.Equal(got, want) ||
			effects[0].Table.Ref != nowhere || effects[0].Table.To != wfOwner {
			t.Errorf("the point of LEG-9's start answered %v (%+v), want the owner notice of %+v to %s", got, effects, nowhere, wfOwner)
		}
	})
}
