package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

type sessionDoorCase struct {
	name   string
	child  func(*testing.T) *waitRig
	back   string
	stands func(*testing.T, *waitRig)
}

var sessionDoorCases = []sessionDoorCase{
	{name: "in verifying", child: mergedChildWithPassingChecks, back: "testing",
		stands: func(t *testing.T, rig *waitRig) { closedOnChecks(t, rig, waitChild) }},
	{name: "on its next change", child: childOnItsNextChange, back: "todo",
		stands: func(_ *testing.T, rig *waitRig) { rig.started(waitChild, changeGeneration, 1) }},
}

func TestASessionsBacklogIceboxOrTriageOfAMergedChildIsSetBackAndJudged(t *testing.T) {
	t.Parallel()
	for _, at := range sessionDoorCases {
		for _, status := range []string{"backlog", "icebox", "triage"} {
			t.Run(at.name+", "+status, func(t *testing.T) {
				t.Parallel()
				rig := at.child(t)
				rig.fact(sessionStatusOfChild(rig, status, "session-architect"))
				setBackOver(t, rig, at.back, status)
				at.stands(t, rig)
				toldOnce(t, rig, waitRoot, "The daemon set your "+status+" on "+waitChild+" back.")
			})
		}
	}
}

func TestTheDoneOfASessionWithNoClaimOfTheTreeIsSetBackAndJudged(t *testing.T) {
	t.Parallel()
	for _, at := range sessionDoorCases {
		t.Run(at.name, func(t *testing.T) {
			t.Parallel()
			rig := at.child(t)
			rig.fact(sessionStatusOfChild(rig, "done", "session-stranger"))
			setBackOver(t, rig, at.back, "done")
			at.stands(t, rig)
			toldOnce(t, rig, waitChild, "Session session-stranger set "+waitChild+" to done, and the daemon set it back.")
		})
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

func setBackOver(t *testing.T, rig *waitRig, back, status string) {
	t.Helper()
	var writes int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'dispatch_status' and issue = $1
		and payload->>'status' = $2 and payload->>'observedStatus' = $3`, waitChild, back, status).Scan(&writes); err != nil {
		t.Fatalf("count %s's %s writes over %s: %v", waitChild, back, status, err)
	}
	if writes != 1 {
		t.Fatalf("%s's %s writes over the session's %s = %d, want the one that sets it back", waitChild, back, status, writes)
	}
}

func toldOnce(t *testing.T, rig *waitRig, issue, want string) {
	t.Helper()
	var told int
	for _, notice := range noticesOfKind(t, rig.pool, issue, "close-waits") {
		if strings.HasPrefix(notice.Reason, want) {
			told++
		}
	}
	if told != 1 {
		t.Fatalf("%s's close-waits notices that say %q = %d, want one", issue, want, told)
	}
}
