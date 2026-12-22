package workflow

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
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

func TestAFollowedTopicWakesAReleasedMemberOfAReopenedTree(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		epoch    int
		wantWake bool
	}{
		{name: "the open epoch matches", epoch: 1, wantWake: true},
		{name: "the reopen mark is stale", epoch: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const root, child, session = "LEGION-208", "LEGION-209", "session-child-implementer"
			rig := newWakeRig(t)
			seedTreeLifecycle(t, rig.pool, root)
			member := stepChild(t, rig.pool, child, phase.Implementing, nil)
			seedReleasedClaimOf(t, rig.pool, child, claim.RoleImplementer, session, int64(member.Generation))
			execSQL(t, rig.pool, `update issues set phase = 'done', status = 'backlog' where key = 'LEGION-208'`)
			if _, err := rig.pool.Exec(t.Context(), `update issues set tree_reopened_epoch = $1 where key = $2`, tc.epoch, root); err != nil {
				t.Fatal(err)
			}
			rig.apply("followed-member", intake.ListenerWake{Kind: intake.ListenerWakeFollowed, Session: session, At: wakeAt, Report: "report-followed"})
			if tc.wantWake {
				start := oneWakeOf(t, rig.pool, child, claim.RoleImplementer, pods.WakeFollowedTopic, session)
				if start.Tree != root || start.Generation != member.Generation {
					t.Fatalf("wake names tree %s and generation %d, want %s at generation %d", start.Tree, start.Generation, root, member.Generation)
				}
			} else if len(wakeStarts(t, rig.pool)) != 0 || len(podResumesOf(t, rig.pool, child)) != 0 {
				t.Fatal("a stale reopen mark permitted a wake")
			}
		})
	}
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
