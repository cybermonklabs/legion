package workflow

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// unrecordedStopEvent is the Dispatch notice the fan-out writes on recipient for a stop of by: on
// the recipient's own issue, naming the stopped issue, the sequence of its stopping event and the
// cause, in the wire shape ccStopEvent uses.
func unrecordedStopEvent(t *testing.T, id int, recipient, by string, bySeq int64, cause string) []byte {
	t.Helper()
	encoded, err := json.Marshal(map[string]any{
		"id": id, "issue_key": recipient, "seq": 2, "type": "issue.stopped", "notify": true,
		"created_at": "2026-12-27T12:00:00Z", "actor": map[string]any{"kind": "user", "id": "alice"},
		"payload": map[string]any{"by": by, "by_seq": bySeq, "cause": cause},
	})
	if err != nil {
		t.Fatalf("encode the stop of %s: %v", recipient, err)
	}
	return encoded
}

// TestALocalBacklogMissesARowBeneathAnUnrecordedIntermediateAndItsOwnNoticeStopsIt is the daemon
// half of review finding B1 at f16ced5b. The shape is one project: root R recorded and running,
// its child I not recorded at all (I carries no legion label, so its daemon never records it), and
// I's child G recorded and running as a tree of its own whose parent is the missing I, as admission
// records it (admit_test.go TestApplyFactAdmitsOrphanAndLogsOnce).
//
// (i) A person's backlog of R alone does not reach G: RootsBeneath (record/store.go
// rootsBeneathSQL) joins only through recorded rows, so G stays in the workflow. If the daemon walk
// stops depending on recorded intermediates, this step turns red and must change with it.
// (ii) G's own issue.stopped notice, by R with cause backlog, fed as wire bytes through
// intake.DecodeDispatchEvent and the apply path, stops G. So G stops only if Dispatch sends G that
// notice; TestABacklogNotifiesARunningRowBeneathAnUnlabelledIntermediateOfItsOwnProject asserts the
// producer sends it.
//
// The control is the same tree with I recorded and open: there step (i) reaches G, and the notice
// in step (ii) changes nothing, so a G left running in the main case is about the missing record
// and nothing else.
func TestALocalBacklogMissesARowBeneathAnUnrecordedIntermediateAndItsOwnNoticeStopsIt(t *testing.T) {
	t.Parallel()
	const root, middle, beneath = "LEGION-208", "LEGION-209", "LEGION-300"
	for _, tc := range []struct {
		name           string
		middleRecorded bool
	}{
		{name: "the intermediate is not recorded", middleRecorded: false},
		{name: "control: the intermediate is recorded and open", middleRecorded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			engine := readsAfter(3 * time.Minute)
			rootIssue := liveRootOf(t, pool, root, 0)
			if tc.middleRecorded {
				seedAt(t, pool, record.Issue{Key: middle, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
					Tree: root, Parent: record.ParentOf(root), Project: "LEGION", Title: middle, Phase: phase.Implementing,
					Generation: 1, Status: "in_progress", Rank: "V", LastDispatchSeq: 1}, phase.Implementing)
			}
			seedAt(t, pool, record.Issue{Key: beneath, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion",
				Tree: beneath, Parent: record.ParentOf(middle), Project: "LEGION", Title: beneath, Phase: phase.Implementing,
				Generation: 1, Status: "in_progress", Rank: "W", LastDispatchSeq: 1}, phase.Implementing)
			seedWorkingClaim(t, pool, beneath, beneath)

			if recorded := issueRecord(t, pool, middle) != nil; recorded != tc.middleRecorded {
				t.Fatalf("premise: %s is recorded %t, want %t", middle, recorded, tc.middleRecorded)
			}
			g := issueRecord(t, pool, beneath)
			parent := ""
			if g.Parent != nil {
				parent = *g.Parent
			}
			if !record.InWorkflow(*g) || g.StoppedBy != "" || g.Tree != beneath || parent != middle {
				t.Fatalf("premise: %s stands %s/%s in tree %s beneath %q stopped by %q, "+
					"want it running as a tree of its own beneath %s with no stop",
					beneath, g.Phase, g.Status, g.Tree, parent, g.StoppedBy, middle)
			}

			apply := applyFacts(t, pool, engine)
			backlogSeq := rootIssue.LastDispatchSeq + 1
			mustTake(t, "the person's Dispatch backlog move", apply("root-backlog", intake.DispatchIssue{
				Key: root, Seq: backlogSeq, Type: "issue.updated", Status: "backlog",
				Title: rootIssue.Title, Rank: rootIssue.Rank, ResolvedRepo: rootIssue.Repo, HandedOver: rootIssue.HandedOver,
				StatusChanged: true, PersonActor: "alice",
			}))

			// (i) The local walk alone.
			g = issueRecord(t, pool, beneath)
			reached := g.StoppedBy == root && !record.InWorkflow(*g)
			t.Logf("MEASURED (%s): after the backlog of %s alone, %s stands %s/%s, in the workflow %t, stopped by %q — reached %t",
				tc.name, root, beneath, g.Phase, g.Status, record.InWorkflow(*g), g.StoppedBy, reached)
			switch {
			case tc.middleRecorded && !reached:
				t.Errorf("%s: the local stop of %s did not reach %s beneath the recorded %s", tc.name, root, beneath, middle)
			case !tc.middleRecorded && (!record.InWorkflow(*g) || g.StoppedBy != ""):
				t.Errorf("%s: the local stop of %s reached %s beneath the unrecorded %s (%s/%s, stopped by %q), "+
					"want it still in the workflow with no stop", tc.name, root, beneath, middle, g.Phase, g.Status, g.StoppedBy)
			}

			// (ii) G's own notice, by R with cause backlog.
			fact, _, err := intake.DecodeDispatchEvent("LEGION", beneath, unrecordedStopEvent(t, 500, beneath, root, backlogSeq, "backlog"))
			if err != nil {
				t.Fatalf("decode the stop of %s: %v", beneath, err)
			}
			if _, ok := fact.(intake.StopReached); !ok {
				t.Fatalf("the stop of %s decoded as %#v, want intake.StopReached", beneath, fact)
			}
			mustTake(t, "the stop notice on "+beneath, apply("stop-"+beneath, fact))

			g = issueRecord(t, pool, beneath)
			t.Logf("MEASURED (%s): after its own notice, %s stands %s/%s, in the workflow %t, stopped by %q",
				tc.name, beneath, g.Phase, g.Status, record.InWorkflow(*g), g.StoppedBy)
			if g.StoppedBy != root || record.InWorkflow(*g) {
				t.Errorf("%s: after the backlog of %s and its notice, %s stands %s/%s stopped by %q, "+
					"want it out of the workflow, stopped by %s", tc.name, root, beneath, g.Phase, g.Status, g.StoppedBy, root)
			}
		})
	}
}
