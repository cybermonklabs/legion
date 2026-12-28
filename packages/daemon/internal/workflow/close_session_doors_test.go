package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestASessionsDispatchMoveTakesAMergedChildOutOfTheWorkflow(t *testing.T) {
	t.Parallel()
	for _, at := range []struct {
		name       string
		phase      phase.Phase
		status     string
		generation uint64
		nextChange uint64
	}{
		{name: "in verifying", phase: phase.Verifying, status: "testing", generation: waitGeneration},
		{name: "on its next change", phase: phase.Implementing, status: "in_progress", generation: changeGeneration, nextChange: changeGeneration},
	} {
		for _, move := range []struct {
			status, session, kind, op string
			notice                    record.NoticeKind
		}{
			{"backlog", "session-architect", "issue.updated", "end_session", "child-status"},
			{"icebox", "session-architect", "issue.updated", "end_session", "child-status"},
			{"triage", "session-architect", "issue.updated", "end_session", "child-status"},
			{"done", "session-stranger", "issue.closed", "issue_close", "child-closed"},
		} {
			t.Run(at.name+", "+move.status, func(t *testing.T) {
				rig := newWaitRig(t, "")
				rig.seedRoot(phase.Implementing, "in_progress")
				seedArchitectClaim(t, rig.pool, waitRoot)
				merge := record.Merge{Number: waitChildNumber, Head: headTwo, SHA: waitChildMerge,
					Base: "main", Repo: waitRepo, MergedAt: waitMergedAt}
				seedAt(t, rig.pool, record.Issue{Key: waitChild, Tree: waitRoot, Parent: new(waitRoot), Project: "LEGION",
					Title: waitChild, Rank: "V", Repo: waitRepo, GitHubRepo: waitRepo, DefaultBranch: "main", LastDispatchSeq: 1,
					Generation: at.generation, NextChange: at.nextChange, Status: at.status, DispatchStatus: at.status, Merge: merge}, at.phase)
				seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, Issue: waitChild, Repo: waitRepo,
					Number: waitChildNumber, Branch: "legion/" + waitChild, Base: "main", HeadSHA: headTwo,
					MergeSHA: waitChildMerge, MergedAt: waitMergedAt, Failing: []string{}})
				rig.stands(waitChild, at.phase, at.status)
				mustTake(t, "the session's Dispatch move", rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: move.kind,
					Status: move.status, Title: waitChild, Parent: waitRoot, Rank: "V", ResolvedRepo: waitRepo,
					ActorSession: move.session, StatusChanged: true}))

				if child := rig.issue(waitChild); child.Phase != phase.Done || move.status == "done" && child.Status != "done" {
					t.Errorf("the child's move to %s left it in %s with status %s, want it out of the workflow", move.status, child.Phase, child.Status)
				}
				rig.stands(waitRoot, phase.Implementing, "in_progress")
				if writes := queuedStatusRows(t, rig.pool, waitChild); len(writes) != 0 {
					t.Errorf("Dispatch had already moved the child to %s, but the daemon queued status writes %+v", move.status, writes)
				}
				if got := superviseRowsOf(t, rig.pool, waitChild, move.op); len(got) == 0 {
					t.Errorf("the child's move to %s queued no %s requests", move.status, move.op)
				}
				if got := noticesOfKind(t, rig.pool, waitChild, move.notice); len(got) != 1 || got[0].Reason != waitChild+" is "+move.status {
					t.Errorf("the child's move to %s queued %s notices %+v, want one naming the move", move.status, move.notice, got)
				}
			})
		}
	}
}
