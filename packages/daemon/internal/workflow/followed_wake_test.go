package workflow

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

// Every daemon reads the followed report, but a daemon that does not hold the session marks no
// claim and queues no start.
func TestAFollowedTopicMessageForAnotherDaemonsSessionMarksNothing(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	rig.apply("followed-topic", intake.ListenerWake{Kind: intake.ListenerWakeFollowed, Session: "somebody-elses-session",
		Topic: "notifications.team.x", At: wakeAt, Report: "report-followed"})
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("supervise start rows = %+v, want none for another daemon's session", starts)
	}
	if marked := messageMarked(t, rig.pool); len(marked) != 0 {
		t.Fatalf("claims marked for a message = %v, want none for another daemon's session", marked)
	}
}

func TestAFollowedTopicReportForAnUnclaimedSessionLeavesNoProcessedEvent(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	const id = "unclaimed-followed-topic"
	_, err := intake.ApplyFact(context.Background(), testpg.ForProject(rig.pool), "api", id, intake.ListenerWake{Kind: intake.ListenerWakeFollowed,
		Session: "unclaimed-session", Topic: "notifications.team.x", At: wakeAt, Report: id}, rig.engine, admissionStub{})
	if err != nil {
		t.Fatalf("apply the followed-topic report: %v", err)
	}
	if processedEvent(t, rig.pool, id) {
		t.Errorf("processed_events contains %q, want no mark for an unclaimed session", id)
	}
}

// processedEvent is whether the intake recorded event id as applied.
func processedEvent(t *testing.T, pool *pgxpool.Pool, id string) bool {
	t.Helper()
	var processed bool
	if err := pool.QueryRow(context.Background(), `select exists (select 1 from processed_events where event_id = $1)`,
		id).Scan(&processed); err != nil {
		t.Fatalf("read processed_events: %v", err)
	}
	return processed
}
