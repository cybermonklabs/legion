package workflow

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
)

// A followed report wakes the role that kept the named session. If the report omits the topic,
// the session is also the detail the task tells the role.
func TestAFollowedTopicMessageWakesTheReleasedSession(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	const session = "session-implementer"
	rig.apply("followed-topic", intake.ListenerWake{Kind: intake.ListenerWakeFollowed, Session: session, At: wakeAt, Report: "report-followed"})
	oneWake(t, rig.pool, claim.RoleImplementer, pods.WakeFollowedTopic, "a topic your session follows (`"+session+"`)")
}

// Every daemon reads the followed report, but a daemon that does not hold the session takes
// no wake and queues no start.
func TestAFollowedTopicMessageForAnotherDaemonsSessionWakesNothing(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	rig.apply("followed-topic", intake.ListenerWake{Kind: intake.ListenerWakeFollowed, Session: "somebody-elses-session",
		Topic: "notifications.team.x", At: wakeAt, Report: "report-followed"})
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("supervise start rows = %+v, want none for another daemon's session", starts)
	}
	if resumes := wakeResumes(t, rig.pool); len(resumes) != 0 {
		t.Fatalf("pod resumes = %v, want none for another daemon's session", resumes)
	}
}

func TestAFollowedTopicReportForAnUnclaimedSessionLeavesNoProcessedEvent(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	const id = "unclaimed-followed-topic"
	err := applyWake(rig, id, intake.ListenerWake{Kind: intake.ListenerWakeFollowed, Session: "unclaimed-session",
		Topic: "notifications.team.x", At: wakeAt, Report: id})
	if err != nil {
		t.Fatalf("apply the followed-topic report: %v", err)
	}
	if processedEvent(t, rig.pool, id) {
		t.Errorf("processed_events contains %q, want no mark for an unclaimed session", id)
	}
}
