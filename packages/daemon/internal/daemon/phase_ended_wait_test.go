package daemon

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// phaseEndedUndeliveredLine is the log line a phase-ended row ends with when no session of its
// role was handed the message (phaseEnded).
const phaseEndedUndeliveredLine = "outbox phase-ended message finished undelivered: no live session holds the role"

// unheldTesterRunner is hookRunner against a listener that keeps nothing for a role no live
// session holds, as the listener answers a publish that names no source session: every publish to
// the tester's topic is refused notify.ErrNoHolder until the test hands the role to a session
// (holderPublisher.setAbsent with no topic). Its log is logs.
func unheldTesterRunner(t *testing.T) (*outbox, *supervisor, *store.Pool, *holderPublisher, string, *syncBuffer) {
	t.Helper()
	publisher := &holderPublisher{}
	runner, sup, pool := hookRunner(t, publisher)
	logs := &syncBuffer{}
	runner.log = slog.New(slog.NewJSONHandler(logs, nil))
	topic := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleTester))
	publisher.setAbsent(topic)
	return runner, sup, pool, publisher, topic, logs
}

// phaseEndedRowMadeAt enqueues endedByTheWait's row for LEGION-208 as made at made, due now.
func phaseEndedRowMadeAt(t *testing.T, runner *outbox, pool *store.Pool, made time.Time) {
	t.Helper()
	row := mustOutboxRow(t, "LEGION-208", endedByTheWait, time.Now())
	row.CreatedAt = made
	enqueueOutbox(t, pool, runner.records, row)
}

// endedLines is each line of logs that ends a phase-ended row undelivered.
func endedLines(logs *syncBuffer) []string {
	var ended []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, phaseEndedUndeliveredLine) {
			ended = append(ended, line)
		}
	}
	return ended
}

// A phase-ended message the listener refuses because no live session holds its role (a listener
// that keeps nothing for a publish naming no source session, as the daemon's phase-ended messages
// name none) waits for a session to hold the role, retried on the row's backoff, and reaches that
// session once it holds the role inside the hour. The row is the message's keeper. At the head
// before this wait the row ends at the first refusal with its log line, and the session that holds
// the role a minute later gets nothing.
func TestAPhaseEndedMessageToAnUnheldRoleWaitsAndReachesItsSessionInsideTheHour(t *testing.T) {
	t.Parallel()
	runner, _, pool, publisher, topic, logs := unheldTesterRunner(t)
	phaseEndedRowMadeAt(t, runner, pool, time.Now().Add(-time.Minute))

	drainAt(t, runner, 0, "the row's first attempt, which the listener refuses")
	if left := rowsOf(t, pool, record.OutboxKindPhaseEnded); left != 1 {
		t.Fatalf("phase-ended rows left = %d after the refusal, want the row waiting for a session to hold the role", left)
	}
	var waited string
	if err := pool.QueryRow(context.Background(), `select last_error from outbox where kind = $1`, string(record.OutboxKindPhaseEnded)).Scan(&waited); err != nil {
		t.Fatalf("read the row's last error: %v", err)
	}
	if !strings.Contains(waited, "waits for a session to hold") {
		t.Fatalf("the row's last error is %q, want the wait for a session to hold the role", waited)
	}
	if ended := endedLines(logs); len(ended) != 0 {
		t.Fatalf("the row logged its end %q, want none inside the hour", ended)
	}

	publisher.setAbsent()
	drainAt(t, runner, 2*time.Minute, "the row's attempt once a session holds the role")
	if reached := deliveriesTo(publisher, topic); reached != 1 {
		t.Fatalf("the message reached the tester's session %d times, want once", reached)
	}
	if left := rowsOf(t, pool, record.OutboxKindPhaseEnded); left != 0 {
		t.Fatalf("phase-ended rows left = %d after the delivery, want the row finished", left)
	}
}

// Once the hour after its row was made has passed with no session of the role handed the message,
// the row ends before anything publishes it, with phaseEndedUndeliveredLine and the reason, and
// no message on the issue: the role's next task from the daemon names its phase anyway. At the
// head before this end the row publishes once more past its hour.
func TestAPhaseEndedMessagePastItsHourEndsWithItsLogLine(t *testing.T) {
	t.Parallel()
	runner, _, pool, publisher, _, logs := unheldTesterRunner(t)
	phaseEndedRowMadeAt(t, runner, pool, time.Now().Add(-time.Hour-time.Minute))

	drainAt(t, runner, 0, "the row's first attempt, past its hour")
	if attempts, delivered := publisher.snapshot(); attempts != 0 || len(delivered) != 0 {
		t.Fatalf("publish attempts = %d with %d delivered, want none for a message past its hour", attempts, len(delivered))
	}
	if left := rowsOf(t, pool, record.OutboxKindPhaseEnded); left != 0 {
		t.Fatalf("phase-ended rows left = %d, want the row ended at its hour", left)
	}
	ended := endedLines(logs)
	if len(ended) != 1 || !strings.Contains(ended[0], "the hour after the phase ended passed") {
		t.Fatalf("the row's end lines are %q, want one naming the hour", ended)
	}
	if held := heldMessages(t, pool); len(held) != 0 {
		t.Fatalf("messages on the issue = %+v, want none for a phase-ended message", held)
	}
}

// A role whose claim failed, or whose claim is over (queued on an issue that left the workflow for
// good, the store's mark claims.over), has no session coming back for it, so its phase-ended row
// ends at once, inside the hour, before anything publishes, with its log line naming that end. An
// over claim's row ends so whether the daemon holds the claim's machine or holds none and reads the
// stored claim (keptRoleMessageEnded). A queued claim of an issue in the workflow holds its role and
// its next start comes back to it, so its row publishes and waits for a session to hold the role.
// Each row is the others' control: a rule that ended no queued claim's row fails the over rows, and
// one that ended every queued claim's row fails the queued row.
func TestAPhaseEndedMessageToARoleThatIsNotComingEndsAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// claim makes the tester's claim on the runner's issue.
		claim func(t *testing.T, runner *outbox, sup *supervisor, pool *store.Pool)
		// ended is what the row's end line says of the claim, "" for a row that waits.
		ended string
	}{
		{name: "failed", ended: "failed to start", claim: func(t *testing.T, _ *outbox, sup *supervisor, _ *store.Pool) {
			if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", claim.RoleTester),
				Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleTester, Generation: 1, ServingGeneration: 1,
				State: supervise.StateFailed}, ""); err != nil {
				t.Fatalf("create the failed tester's claim: %v", err)
			}
		}},
		{name: "over", ended: "is over", claim: func(t *testing.T, runner *outbox, _ *supervisor, pool *store.Pool) {
			recordedQueuedClaim(t, runner, claim.RoleTester)
			if _, err := pool.Exec(context.Background(), `update issues set status = 'done' where key = 'LEGION-208'`); err != nil {
				t.Fatalf("close LEGION-208: %v", err)
			}
			var over bool
			if err := pool.QueryRow(context.Background(), `select over from claims where token = $1`,
				string(mustClaimToken(t, "LEGION-208", claim.RoleTester))).Scan(&over); err != nil || !over {
				t.Fatalf("the tester's claim reads over = %t (%v) once LEGION-208 is done, want it over", over, err)
			}
		}},
		{name: "over, its machine not held", ended: "is over", claim: func(t *testing.T, runner *outbox, sup *supervisor, pool *store.Pool) {
			st, ok := runner.trees.(*store.Store)
			if !ok {
				t.Fatalf("the runner's trees are a %T, want the store that holds the claim's row", runner.trees)
			}
			sup.store = st
			token := mustClaimToken(t, "LEGION-208", claim.RoleTester)
			if _, err := st.PutClaim(context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
				Issue: "LEGION-208", Role: claim.RoleTester, Generation: 1, ServingGeneration: 1, State: supervise.StateQueued}); err != nil {
				t.Fatalf("store the queued tester's claim: %v", err)
			}
			if _, err := pool.Exec(context.Background(), `update issues set status = 'done' where key = 'LEGION-208'`); err != nil {
				t.Fatalf("close LEGION-208: %v", err)
			}
			var over bool
			if err := pool.QueryRow(context.Background(), `select over from claims where token = $1`, string(token)).Scan(&over); err != nil || !over {
				t.Fatalf("the tester's claim reads over = %t (%v) once LEGION-208 is done, want it over", over, err)
			}
			if _, held := sup.Machine(token); held {
				t.Fatalf("the supervisor holds a machine of %s, want none: the row must read the stored claim", token)
			}
		}},
		{name: "queued, its issue in the workflow", claim: func(t *testing.T, runner *outbox, _ *supervisor, _ *store.Pool) {
			recordedQueuedClaim(t, runner, claim.RoleTester)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, sup, pool, publisher, _, logs := unheldTesterRunner(t)
			tc.claim(t, runner, sup, pool)
			phaseEndedRowMadeAt(t, runner, pool, time.Now().Add(-time.Minute))

			drainAt(t, runner, 0, "the row's first attempt")
			attempts, _ := publisher.snapshot()
			left := rowsOf(t, pool, record.OutboxKindPhaseEnded)
			ended := endedLines(logs)
			if tc.ended == "" {
				if attempts != 1 || left != 1 || len(ended) != 0 {
					t.Fatalf("publish attempts = %d, rows left = %d, end lines %q; want one publish and the row waiting for a session to hold the role",
						attempts, left, ended)
				}
				return
			}
			if attempts != 0 {
				t.Fatalf("publish attempts = %d, want none to a role whose claim is %s", attempts, tc.ended)
			}
			if left != 0 {
				t.Fatalf("phase-ended rows left = %d, want the row ended at once", left)
			}
			if len(ended) != 1 || !strings.Contains(ended[0], "the role's claim "+tc.ended) {
				t.Fatalf("the row's end lines are %q, want one saying the role's claim %s", ended, tc.ended)
			}
		})
	}
}
