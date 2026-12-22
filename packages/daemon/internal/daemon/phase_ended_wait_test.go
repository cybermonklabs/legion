package daemon

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// unheldTesterRunner is hookRunner against a listener on which no live session holds the tester's
// topic until the test hands the role to a session (holderPublisher.setAbsent with no topic): a
// publish there with no keep time is refused notify.ErrNoHolder, and one that asks for a keep
// time, as every publish of the notice core does, is kept for the role's next session. Its log is
// logs.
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

// A phase-ended message to a role no live session holds waits for a session to hold the role and
// reaches that session once it does. Under the core the tester holds a claim (a role with none and
// no start queued has no holder), the core asks Envoy to keep the message for the time left to its
// bound, and Envoy keeps it for the role's next session: once a session holds the role, Envoy hands
// it the kept copy, and the session's receipt ends the row. Nothing is published twice.
func TestAPhaseEndedMessageToAnUnheldRoleWaitsAndReachesItsSessionInsideTheHour(t *testing.T) {
	t.Parallel()
	runner, sup, pool, publisher, topic, _ := unheldTesterRunner(t)
	outputs := captureNoticeOutputs(t, runner)
	startedClaim(t, sup, claim.RoleTester)
	phaseEndedRowMadeAt(t, runner, pool, time.Now().Add(-time.Minute))
	key := rowKey(t, pool, noticeRowID(t, pool))

	drainAt(t, runner, 0, "the row's first attempt, which Envoy keeps for the role's next session")
	drainAt(t, runner, 2*time.Minute, "an attempt before a session holds the role")
	if left := rowsOf(t, pool, record.OutboxKindPhaseEnded); left != 1 {
		t.Fatalf("phase-ended rows left = %d, want the row waiting for a session to hold the role", left)
	}
	outputs.requireCount(t, "LEGION-208", 0)
	kept := publisher.keptCopies()
	if attempts, _ := publisher.snapshot(); attempts != 1 || len(kept) != 1 || kept[0].topic != topic || kept[0].key != key {
		t.Fatalf("%d publishes, kept %+v; want one kept copy on %s under %q", attempts, kept, topic, key)
	}

	// A session holds the role now, and Envoy hands it the kept copy.
	publisher.setAbsent()
	sessionsTakeDelivered(t, runner, kept, runner.now())
	if left := rowsOf(t, pool, record.OutboxKindPhaseEnded); left != 0 {
		t.Fatalf("phase-ended rows left = %d after Envoy's receipt, want the row finished", left)
	}
}

// Once the core's bound has passed with no session of the role taking it, a phase-ended message is
// written on its issue as a Dispatch message, with one alert, and nothing publishes it again. Under
// the core the bound runs from the message's raise, and every notice its recipient cannot take is
// written on its issue with one alert.
func TestAPhaseEndedMessagePastItsHourEndsWithItsLogLine(t *testing.T) {
	t.Parallel()
	runner, sup, pool, publisher, _, _ := unheldTesterRunner(t)
	outputs := captureNoticeOutputs(t, runner)
	startedClaim(t, sup, claim.RoleTester)
	phaseEndedRowMadeAt(t, runner, pool, time.Now().Add(-time.Hour-time.Minute))

	drainAt(t, runner, 0, "the row's raise, which the listener refuses")
	drainAt(t, runner, noticeBound+time.Minute, "the row's attempt past the core's bound")
	attempts, delivered := publisher.snapshot()
	drainAt(t, runner, noticeBound+2*time.Minute, "the run after the move")
	if again, _ := publisher.snapshot(); len(delivered) != 0 || again != attempts {
		t.Fatalf("publish attempts = %d then %d with %d delivered, want none delivered and nothing published once the message went on its issue", attempts, again, len(delivered))
	}
	if left := rowsOf(t, pool, record.OutboxKindPhaseEnded); left != 0 {
		t.Fatalf("phase-ended rows left = %d, want the row ended at the core's bound", left)
	}
	messages := outputs.requireCount(t, "LEGION-208", 1)
	requireSays(t, messages[0], "tester", "LEGION-208", endedByTheWait.Reason)
}

// A role whose claim failed, or whose claim is over (queued on an issue that left the workflow for
// good, the store's mark claims.over), has no session coming back for it, so its phase-ended
// message goes on its issue at once, before anything publishes to the role. An over claim's row
// ends so whether the daemon holds the claim's machine or holds none and reads the stored claim.
// A queued claim of an issue in the workflow holds its role and its next start comes back to it,
// so its row publishes and waits for a session to take the message. Each row is the others'
// control: a rule that ended no queued claim's row fails the over rows, and one that ended every
// queued claim's row fails the queued row.
func TestAPhaseEndedMessageToARoleThatIsNotComingEndsAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// claim makes the tester's claim on the runner's issue.
		claim func(t *testing.T, runner *outbox, sup *supervisor, pool *store.Pool)
		// ended is what the claim is where its row goes on its issue at once, "" for a row that waits.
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
			if err := st.PutClaim(context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208",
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
			runner, sup, pool, publisher, _, _ := unheldTesterRunner(t)
			outputs := captureNoticeOutputs(t, runner)
			tc.claim(t, runner, sup, pool)
			phaseEndedRowMadeAt(t, runner, pool, time.Now().Add(-time.Minute))

			drainAt(t, runner, 0, "the row's first attempt")
			attempts, _ := publisher.snapshot()
			left := rowsOf(t, pool, record.OutboxKindPhaseEnded)
			if tc.ended == "" {
				if attempts != 1 || left != 1 {
					t.Fatalf("publish attempts = %d, rows left = %d; want one publish and the row waiting for a session to take the message",
						attempts, left)
				}
				outputs.requireCount(t, "LEGION-208", 0)
				return
			}
			if attempts != 0 {
				t.Fatalf("publish attempts = %d, want none to a role whose claim is %s", attempts, tc.ended)
			}
			if left != 0 {
				t.Fatalf("phase-ended rows left = %d, want the row ended at once", left)
			}
			messages := outputs.requireCount(t, "LEGION-208", 1)
			requireSays(t, messages[0], "tester", "LEGION-208", endedByTheWait.Reason)
		})
	}
}
