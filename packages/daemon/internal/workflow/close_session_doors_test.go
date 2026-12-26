package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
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
// The refusal itself is Dispatch's and is proved at the real write boundary, not here, by
// TestOnlyAPersonOrTheControllerTakesAStartedChildsWorkAway in
// packages/envoy/internal/dispatch/api/child_work_removal_test.go: the same two writers on all
// six status-write routes are refused 403 STATUS_WRITE_NOT_PERMITTED with the prior status
// unchanged, and a person doing the same write succeeds, so "no daemon write" cannot pass
// because nobody can write at all.
func TestASessionsBacklogIceboxOrTriageOfAMergedChildLeavesTheDaemonNoSetBack(t *testing.T) {
	t.Parallel()
	for _, at := range sessionDoorCases {
		for _, status := range []string{"backlog", "icebox", "triage"} {
			t.Run(at.name+", "+status, func(t *testing.T) {
				rig := at.child(t)
				before := rig.issue(waitChild).Status
				rig.fact(sessionStatusOfChild(rig, status, "session-architect"))
				noDaemonSetBackOver(t, rig, at.back, status)
				keptItsOwnStatus(t, rig, before)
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
			before := rig.issue(waitChild).Status
			rig.fact(sessionStatusOfChild(rig, "done", "session-stranger"))
			noDaemonSetBackOver(t, rig, at.back, "done")
			keptItsOwnStatus(t, rig, before)
			notToldOfSetBack(t, rig, waitChild, "Session session-stranger set "+waitChild+" to done, and the daemon set it back.")
		})
	}
}

// The prior STATUS unchanged, and only the status: the daemon queues no write to restore it.
// The phase does move — with no corrective write the engine falls through to the out-of-workflow
// branch and leaves the tree, so the child reaches phase done. That is correct under R47 and is
// unreachable in production while Dispatch refuses the write, so this checks the one field the
// daemon would otherwise have rewritten, not the whole record.
func keptItsOwnStatus(t *testing.T, rig *waitRig, before string) {
	t.Helper()
	if got := rig.issue(waitChild).Status; got != before {
		t.Fatalf("%s stands at %q after the refused write, want the %q it held: the daemon writes no status of its own", waitChild, got, before)
	}
}

func mergedChildWithPassingChecks(t *testing.T) *waitRig {
	t.Helper()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	seedArchitectClaim(t, rig.pool, waitRoot)
	rig.mergeChild()
	holdsItsWait(t, rig, waitChild)
	readStampedAfter(t, rig, waitChild, answerOf(waitChild, nil, passing("c-child", waitChildMerge)))
	return rig
}

func childOnItsNextChange(t *testing.T) *waitRig {
	t.Helper()
	rig := newWaitRig(t, "")
	mergedChild(t, rig)
	seedArchitectClaim(t, rig.pool, waitRoot)
	approvedGate(t, rig, waitChild)
	rig.read(waitChild, answerOf(waitChild, nil, failing("c-after", waitChildMerge)))
	rig.started(waitChild, changeGeneration, 1)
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
