package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func TestASessionsBacklogIceboxOrTriageOfAMergedChildIsSetBackAndJudged(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox", "triage"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			rig := mergedChildWithPassingChecks(t)
			rig.fact(sessionStatusOfChild(status, "session-architect"))
			setBackOver(t, rig, status)
			closedOnChecks(t, rig, waitChild)
			want := "The daemon set your " + status + " on " + waitChild + " back."
			if told := noticesOfKind(t, rig.pool, waitRoot, "close-waits"); len(told) != 1 || !strings.HasPrefix(told[0].Reason, want) {
				t.Fatalf("the architect's close-waits notices = %+v, want one that says %q", told, want)
			}
		})
	}
}

func TestTheDoneOfASessionWithNoClaimOfTheTreeIsSetBackAndJudged(t *testing.T) {
	t.Parallel()
	rig := mergedChildWithPassingChecks(t)
	rig.fact(sessionStatusOfChild("done", "session-stranger"))
	setBackOver(t, rig, "done")
	closedOnChecks(t, rig, waitChild)
	want := "Session session-stranger set " + waitChild + " to done, and the daemon set it back."
	if told := noticesOfKind(t, rig.pool, waitChild, "close-waits"); len(told) != 1 || !strings.HasPrefix(told[0].Reason, want) {
		t.Fatalf("%s's close-waits notices = %+v, want one that says %q", waitChild, told, want)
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

func sessionStatusOfChild(status, session string) intake.DispatchIssue {
	kind := "issue.updated"
	if status == "done" {
		kind = "issue.closed"
	}
	return intake.DispatchIssue{Key: waitChild, Seq: 2, Type: kind, Status: status, Title: waitChild, Parent: waitRoot, Rank: "V", ActorSession: session}
}

func setBackOver(t *testing.T, rig *waitRig, status string) {
	t.Helper()
	var writes int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from outbox where kind = 'dispatch_status' and issue = $1
		and payload->>'status' = 'testing' and payload->>'observedStatus' = $2`, waitChild, status).Scan(&writes); err != nil {
		t.Fatalf("count %s's testing writes over %s: %v", waitChild, status, err)
	}
	if writes != 1 {
		t.Fatalf("%s's testing writes over the session's %s = %d, want the one that sets it back", waitChild, status, writes)
	}
}
