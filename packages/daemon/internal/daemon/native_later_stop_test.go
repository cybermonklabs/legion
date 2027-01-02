package daemon

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func TestALabelRemovedInAMoveBetweenParkedStatusesEndsWorkThatJoinedAfterThePark(t *testing.T) {
	t.Parallel()
	const root, child = "LEGION-430", "LEGION-431"
	at := workflow.PhaseStatus(phase.Verifying)
	r := newStopProofRig(t, record.Issue{Key: root, Tree: root, Phase: phase.Verifying, Generation: 1, Status: at, DispatchStatus: at, Rank: "U", LastDispatchSeq: 1, HandedOver: true})
	controller := map[string]any{"status_role": string(claim.RoleController)}
	r.event(root, "issue.updated", stopProofPerson, at, "title", nil)
	r.event(root, "issue.updated", stopProofController, "icebox", "status", controller)
	r.shows(root, "icebox", "")
	r.deliver("the controller's park", nativeLifecycleHint(root, 2))
	under := root
	putOutboxIssue(t, r.pool, r.records, record.Issue{Key: child, Tree: root, Parent: &under, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "V",
		LastDispatchSeq: 1, HandedOver: true, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Title: child})
	r.event(child, "issue.created", stopProofPerson, "in_progress", "status", map[string]any{"parent": root})
	r.board.children[root] = []dispatch.IssueSummary{{Key: child, Status: "in_progress", Parent: &under}}
	r.event(root, "issue.updated", stopProofController, "backlog", "status", map[string]any{"status_role": string(claim.RoleController),
		"changed": []string{"status", "labels"}, "labels": []string{}, "legion_label_change": "removed"})
	r.shows(root, "backlog", "")
	r.snapshot.Labeled = false
	r.deliver("the label removal with the move to backlog", nativeLifecycleHint(root, 3))
	r.state("after the label removal", root, root)
	r.state("after the label removal", child, root)
	if err := r.queue.applyStopNotice(t.Context(), 5003, intake.StopReached{Issue: child, By: root, BySeq: 3, Seq: 2, Cause: record.StopLabelRemoved}); err != nil {
		t.Fatal(err)
	}
	if got := r.state("after its own notice", child, root); got.StoppedBy != root || record.InWorkflow(*got) {
		t.Fatalf("the child stands at %s/%s, stopped by %q, after the label of %s was removed; want its work ended", got.Phase, got.Status, got.StoppedBy, root)
	}
}

func TestASessionsTodoAfterAnAncestorsStopReachedItsParkedChildClearsNothing(t *testing.T) {
	t.Parallel()
	for name, between := range map[string]bool{"the notice right after the park": false, "a person's icebox between the park and the notice": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			const root, child, source = "LEGION-440", "LEGION-441", "OTHER-1"
			under := root
			r := newStopProofRig(t, record.Issue{Key: root, Tree: root, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "U", LastDispatchSeq: 1, HandedOver: true},
				record.Issue{Key: child, Tree: root, Parent: &under, Phase: phase.Implementing, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "V", LastDispatchSeq: 1, HandedOver: true})
			place := map[string]any{"parent": root}
			r.event(child, "issue.updated", stopProofPerson, "in_progress", "title", place)
			r.event(child, "issue.updated", stopProofSession, "backlog", "status", place)
			status, seq := "backlog", int64(2)
			r.shows(child, status, root)
			r.deliver("the session's park", nativeLifecycleHint(child, 2))
			if between {
				status, seq = "icebox", 3
				r.event(child, "issue.updated", stopProofPerson, status, "status", place)
				r.shows(child, status, root)
				r.deliver("the person's icebox", nativeLifecycleHint(child, 3))
			}
			r.state("before the notice", child, child)
			seq++
			r.event(child, intake.StopReachedEventType, stopProofPerson, "", "", map[string]any{"by": source, "by_seq": 7, "cause": "backlog"})
			r.shows(child, status, root)
			r.deliver("the notice of a person's stop of an ancestor in another project", intake.IssueHint{Issue: child, Kind: intake.StopReachedEventType, Event: 1000 + seq, Revision: seq})
			r.state("after the notice", child, child)
			seq++
			r.event(child, "issue.updated", stopProofSession, "todo", "status", place)
			r.shows(child, "todo", root)
			r.deliver("the session's todo", nativeLifecycleHint(child, seq))
			if got := r.state("after the session's todo", child, child); got.StoppedBy == "" {
				t.Fatalf("the session's todo at %d cleared the hold though a person's stop of %s reached the child at %d: it stands at %s/%s", seq, source, seq-1, got.Phase, got.Status)
			}
			seq++
			r.event(child, "issue.updated", stopProofPerson, "todo", "status", place)
			r.shows(child, "todo", root)
			r.deliver("control: a person's todo", nativeLifecycleHint(child, seq))
			if got := r.state("control: after a person's todo", child, child); got.StoppedBy != "" {
				t.Errorf("control: a person's todo left the child stopped by %q", got.StoppedBy)
			}
		})
	}
}
