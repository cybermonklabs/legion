package daemon

import (
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The notice core reads a queued claim whose session ended (its session kept) as one Legion can
// start (roleHolder), and its start is carried out in the attempt that raises the message, beside
// the publish Envoy keeps for the role's next session: one start row of the role, which resumes the
// session the claim kept (startSessionEnded, workflow.SessionEndedStartRow). Three messages to
// that role make one start between them: each later attempt finds the start already queued. A
// start that started nothing would leave the role down, and every message would wait out the core's
// bound and go on its issue.
func TestANoticeToAQueuedWorkerStartsItOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	publisher := &holderPublisher{}
	runner, _, pool := hookRunner(t, publisher)
	token := recordedQueuedClaim(t, runner, claim.RoleImplementer).Claim().Token
	publisher.setAbsent(notify.RoleTopicPrefix + string(token))
	rows := []record.OutboxRow{
		leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", firedHook, time.Now())),
		leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", loopHook, time.Now())),
		leasedOutboxRow(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.CapPrompt{
			Role: claim.RoleImplementer, Claim: token, Body: "Read the results before you continue.",
		}, time.Now())),
	}
	for i, row := range rows {
		if err := runner.execute(ctx, row); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("message %d (%s) = %v, want it published and waiting for the role's take", i+1, row.Kind, err)
		}
		starts := startRequestsOf(t, pool, "LEGION-208")
		if len(starts) != 1 {
			t.Fatalf("after message %d the outbox holds %d starts %+v, want one start of the implementer", i+1, len(starts), starts)
		}
		start := starts[0]
		if start.Role != claim.RoleImplementer || start.Claim != "" || start.WakeKind != pods.WakeRoleMessage ||
			start.Task != workflow.SessionWakeTask(pods.WakeRoleMessage, string(token)) {
			t.Fatalf("the start is %+v, want the implementer's own claim started for a message, its session kept", start)
		}
		if attempts, kept := publisher.snapshot(); attempts != i+1 || len(publisher.keptCopies()) != i+1 || len(kept) != 0 {
			t.Fatalf("after message %d: %d publishes, %d kept, %d stored; want each message published once and kept for the role's next session",
				i+1, attempts, len(publisher.keptCopies()), len(kept))
		}
	}
}
