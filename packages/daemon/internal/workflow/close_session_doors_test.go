package workflow

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

type sessionDoorCase struct {
	name  string
	child func(*testing.T) *waitRig
	back  string
}

var sessionDoorCases = []sessionDoorCase{
	{name: "in verifying", child: mergedChildWithPassingChecks, back: "testing"},
	{name: "on its next change", child: childOnItsNextChange, back: "todo"},
}

// These are #14007's two scenarios, kept as the record that the enforcement moved rather than
// vanished (INFRA-3570, R47: Dispatch holds the only issue status). The daemon writes no
// corrective status of its own any more, so what these assert here is the daemon half: Dispatch's
// status stands and the daemon queues no write to set it back and tells nobody it did.
//
// The refusal itself is Dispatch's, at the real write boundary, not here: the status rights in
// packages/envoy/internal/dispatch/api/core/issue_status_rights.go answer a write they do not permit
// 403 STATUS_WRITE_NOT_PERMITTED and leave the prior status unchanged, which that package's
// issue_status_rights_test.go asserts.
func TestASessionsBacklogIceboxOrTriageOfAMergedChildLeavesTheDaemonNoSetBack(t *testing.T) {
	t.Parallel()
	for _, at := range sessionDoorCases {
		for _, status := range []string{"backlog", "icebox", "triage"} {
			t.Run(at.name+", "+status, func(t *testing.T) {
				rig := at.child(t)
				before := rig.issue(waitChild).Status
				rig.fact(sessionStatusOfChild(rig, status, "session-architect"))
				noDaemonSetBackOver(t, rig, at.back, status)
				rig.stands(waitChild, phase.Done, before)
				notToldOfSetBack(t, rig, waitRoot, "The daemon set your "+status+" on "+waitChild+" back.")
			})
		}
	}
}

func TestTheDoneOfASessionWithNoClaimOfTheTreeLeavesTheDaemonNoSetBack(t *testing.T) {
	t.Parallel()
	for _, at := range sessionDoorCases {
		t.Run(at.name, func(t *testing.T) {
			rig := at.child(t)
			rig.fact(sessionStatusOfChild(rig, "done", "session-stranger"))
			noDaemonSetBackOver(t, rig, at.back, "done")
			// The daemon records Dispatch's done as the issue's own status, unlike a backlog, icebox or triage.
			rig.stands(waitChild, phase.Done, "done")
			notToldOfSetBack(t, rig, waitChild, "Session session-stranger set "+waitChild+" to done, and the daemon set it back.")
		})
	}
}

// mergedChildWithPassingChecks and childOnItsNextChange seed the merged child as
// TestASessionsDispatchMoveTakesAMergedChildOutOfTheWorkflow does: the custody line deleted the
// close wait whose reads (holdsItsWait, readStampedAfter, waitRig.read) these fixtures used before.
func mergedChildWithPassingChecks(t *testing.T) *waitRig {
	t.Helper()
	return sessionDoorChild(t, phase.Verifying, "testing", waitGeneration, 0)
}

func childOnItsNextChange(t *testing.T) *waitRig {
	t.Helper()
	return sessionDoorChild(t, phase.Implementing, "in_progress", changeGeneration, changeGeneration)
}

func sessionDoorChild(t *testing.T, at phase.Phase, status string, generation, nextChange uint64) *waitRig {
	t.Helper()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	seedArchitectClaim(t, rig.pool, waitRoot)
	merge := record.Merge{Number: waitChildNumber, Head: headTwo, SHA: waitChildMerge,
		Base: "main", Repo: waitRepo, MergedAt: waitMergedAt}
	seedAt(t, rig.pool, record.Issue{Key: waitChild, Tree: waitRoot, Parent: new(waitRoot), Project: "LEGION",
		Title: waitChild, Rank: "V", Repo: waitRepo, GitHubRepo: waitRepo, DefaultBranch: "main", LastDispatchSeq: 1,
		Generation: generation, NextChange: nextChange, Status: status, DispatchStatus: status, Merge: merge}, at)
	seedPR(t, rig.pool, record.PullRequest{State: record.PullRequestMerged, Issue: waitChild, Repo: waitRepo,
		Number: waitChildNumber, Branch: "legion/" + waitChild, Base: "main", HeadSHA: headTwo,
		MergeSHA: waitChildMerge, MergedAt: waitMergedAt, Failing: []string{}})
	rig.stands(waitChild, at, status)
	return rig
}

func sessionStatusOfChild(rig *waitRig, status, session string) intake.DispatchIssue {
	kind := "issue.updated"
	if status == "done" {
		kind = "issue.closed"
	}
	return intake.DispatchIssue{Key: waitChild, Seq: rig.issue(waitChild).LastDispatchSeq + 1, Type: kind, Status: status, Title: waitChild, Parent: waitRoot,
		Rank: "V", ResolvedRepo: waitRepo, ActorSession: session, StatusChanged: true}
}

func noDaemonSetBackOver(t *testing.T, rig *waitRig, back, status string) {
	t.Helper()
	var writes int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'dispatch_status' and issue = $1
		and payload->>'status' = $2 and payload->>'observedStatus' = $3`, waitChild, back, status).Scan(&writes); err != nil {
		t.Fatalf("count %s's %s writes over %s: %v", waitChild, back, status, err)
	}
	if writes != 0 {
		t.Fatalf("%s's %s writes over the session's %s = %d, want none: Dispatch holds the only status, so the daemon sets nothing back", waitChild, back, status, writes)
	}
}

func notToldOfSetBack(t *testing.T, rig *waitRig, issue, unwanted string) {
	t.Helper()
	for _, notice := range noticesOfKind(t, rig.pool, issue, "close-waits") {
		if strings.HasPrefix(notice.Reason, unwanted) {
			t.Fatalf("%s was told %q, but the daemon sets no status back any more; Dispatch refuses the write instead", issue, unwanted)
		}
	}
}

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
