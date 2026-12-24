package daemon

import (
	"bytes"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestAnOldFailedClaimHoldCopyFinishesWithoutAnEscalation(t *testing.T) {
	t.Parallel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	runner, listener := routedOutbox(t, &bytes.Buffer{}, func() time.Time { return now })
	copy := record.ControllerNotice{Kind: "held", Role: claim.RoleImplementer, Phase: phase.Implementing,
		Failure: &record.NoticeFailure{Cause: "died", Detail: "the worker's session exited"}}
	enqueueOutbox(t, runner.pool, runner.records, datedOutboxRow(t, "LEGION-2", copy, now.Add(-time.Minute)))
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := listener.attemptedTopics(); len(got) != 0 {
		t.Errorf("retiring the unmarked failed-claim hold attempted delivery on %v; want no delivery", got)
	}
	if rows := outboxRows(t, runner.pool); rows != 0 {
		t.Errorf("retiring the unmarked failed-claim hold left %d rows; want no original row or new action", rows)
	}
}
