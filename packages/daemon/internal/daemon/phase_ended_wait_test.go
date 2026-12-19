package daemon

import (
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// phaseEndedUndeliveredLine is the log line a phase-ended row ends with when no session of its
// role was handed the message (phaseEnded).
const phaseEndedUndeliveredLine = "outbox phase-ended message finished undelivered: no live session holds the role"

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

// A phase-ended message to a role no live session holds waits for a session to hold the role and
// reaches that session once it does. Restated for the notice core: before it, the listener refused
// the publish, which named no keep time, and the row retried it inside the hour after it was made.
// Under the core the tester holds a claim (a role with none and no start queued has no holder), the
// core asks Envoy to keep the message for the time left to its bound, and Envoy keeps it for the
// role's next session: once a session holds the role, Envoy hands it the kept copy, and the
// session's receipt ends the row. Nothing is published twice.
func TestAPhaseEndedMessageToAnUnheldRoleWaitsAndReachesItsSessionInsideTheHour(t *testing.T) {
	t.Parallel()
	runner, sup, pool, publisher, topic, _ := unheldTesterRunner(t)
	startedClaim(t, sup, claim.RoleTester)
	phaseEndedRowMadeAt(t, runner, pool, time.Now().Add(-time.Minute))

	drainAt(t, runner, 0, "the row's first attempt, which Envoy keeps for the role's next session")
	drainAt(t, runner, 2*time.Minute, "an attempt before a session holds the role")
	if left := rowsOf(t, pool, record.OutboxKindPhaseEnded); left != 1 {
		t.Fatalf("phase-ended rows left = %d, want the row waiting for a session to hold the role", left)
	}
	if held := heldMessages(t, pool); len(held) != 0 {
		t.Fatalf("messages on the issue = %+v, want none inside the core's bound", held)
	}
	kept := publisher.keptCopies()
	if attempts, _ := publisher.snapshot(); attempts != 1 || len(kept) != 1 || kept[0].topic != topic {
		t.Fatalf("%d publishes with %d kept, want the one publish, kept on %s", attempts, len(kept), topic)
	}

	// A session holds the role now, and Envoy hands it the kept copy.
	publisher.setAbsent()
	sessionsTakeDelivered(t, runner, kept, runner.now())
	if left := rowsOf(t, pool, record.OutboxKindPhaseEnded); left != 0 {
		t.Fatalf("phase-ended rows left = %d after Envoy's receipt, want the row finished", left)
	}
}

// Once the core's bound has passed with no session of the role taking it, a phase-ended message is
// written on its issue as a Dispatch message, with one alert, and nothing publishes it again.
// Restated for the notice core: before it, the row ended once the hour after it was made had
// passed, before any publish, with phaseEndedUndeliveredLine and no message on the issue, since the
// role's next task names its phase anyway. Under the core the bound runs from the message's raise,
// and every notice its recipient cannot take is written on its issue with one alert.
func TestAPhaseEndedMessagePastItsHourEndsWithItsLogLine(t *testing.T) {
	t.Parallel()
	runner, sup, pool, publisher, _, logs := unheldTesterRunner(t)
	runner.alerts = noTopicAlerts(t, runner.log)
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
	held := heldMessages(t, pool)
	if len(held) != 1 {
		t.Fatalf("messages on the issue = %+v, want one", held)
	}
	requireSays(t, held[0].body, "tester", "LEGION-208", endedByTheWait.Reason)
	if alerts := strings.Count(logs.String(), `"msg":"legion alert"`); alerts != 1 {
		t.Fatalf("%d alerts, want one\nlog:\n%s", alerts, logs.String())
	}
}

// keptReleasedRows are two of the three kinds of kept role message, as a released-role test
// enqueues and reads them: a hook prompt to the implementer of an issue in implementing, and a
// phase-ended message to the tester of an issue in testing. Restated for the notice core: before
// it, the hook prompt ended with a message on the issue and the phase-ended message with its log
// line alone; under the core both end as every notice its recipient cannot take ends, written on
// its issue with the message's words. The third kind, the review round cap's prompt, takes the
// same flow (TestTheCapPromptReachesAReleasedRole).
var keptReleasedRows = []struct {
	kind    string
	role    claim.Role
	at      phase.Phase
	rows    record.OutboxKind
	words   string
	enqueue func(t *testing.T, runner *outbox, pool *store.Pool, made time.Time)
}{
	{
		kind: "a hook prompt", role: claim.RoleImplementer, at: phase.Implementing, rows: record.OutboxKindHookPrompt, words: firedHook.Prompt,
		enqueue: func(t *testing.T, runner *outbox, pool *store.Pool, made time.Time) {
			hookRowMadeAt(t, runner, pool, firedHook, made)
		},
	},
	{
		kind: "a phase-ended message", role: claim.RoleTester, at: phase.Testing, rows: record.OutboxKindPhaseEnded, words: endedByTheWait.Reason,
		enqueue: phaseEndedRowMadeAt,
	},
}

// A kept role message to a released role waits only while a start of that role can come. While the
// issue is in the workflow and its tree does not linger, the released claim is one Legion can start,
// so the core publishes the message and starts the role at its first attempt, and the row waits for
// the woken session. An issue that has left the workflow is not eligible: the core writes the
// message on its issue at once, publishes nothing and wakes nothing. Each row is the other's
// control. Restated for the notice core: before it, the wait ran past the hour after the row was
// made only while a wake could come, and the out-of-workflow row ended at that hour as its kind
// ended; under the core the bound runs from the raise, and the out-of-workflow row moves to its
// issue at once.
func TestAKeptRoleMessageToAReleasedRoleWaitsPastItsHourOnlyWhileAWakeCanCome(t *testing.T) {
	t.Parallel()
	for _, message := range keptReleasedRows {
		for _, tc := range []struct {
			name   string
			status string
			ends   bool
		}{
			{name: "the workflow still wakes the role", status: "in_progress"},
			{name: "the issue has left the workflow", status: "backlog", ends: true},
		} {
			t.Run(message.kind+": "+tc.name, func(t *testing.T) {
				t.Parallel()
				publisher := &holderPublisher{}
				logs := &syncBuffer{}
				runner, _, pool := runnerIn(t, message.at, tc.status, publisher, slog.New(slog.NewJSONHandler(logs, nil)))
				holdSlot(t, pool, "LEGION-208")
				publisher.setAbsent(notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", message.role)))
				machine := recordedReleasedClaim(t, runner, message.role)
				message.enqueue(t, runner, pool, time.Now().Add(-2*time.Hour))

				drainAt(t, runner, 0, "the row's first attempt")
				if tc.ends {
					if left := rowsOf(t, pool, message.rows); left != 0 {
						t.Fatalf("%s rows left = %d, want the row written on its issue at once: no start comes to a role of an issue out of the workflow", message.rows, left)
					}
					if attempts, _ := publisher.snapshot(); attempts != 0 {
						t.Fatalf("publish attempts = %d, want none for an issue out of the workflow", attempts)
					}
					if held := machine.Claim(); !held.Released() {
						t.Fatalf("the %s is %s by %s, want it left released: the issue is out of the workflow", message.role, held.State, held.SuspendedBy)
					}
					held := heldMessages(t, pool)
					if len(held) != 1 {
						t.Fatalf("messages on the issue = %+v, want one", held)
					}
					requireSays(t, held[0].body, message.words)
					return
				}
				if left := rowsOf(t, pool, message.rows); left != 1 {
					t.Fatalf("%s rows left = %d after the first attempt, want the row waiting while its released role is woken", message.rows, left)
				}
				if held := machine.Claim(); held.Released() {
					t.Fatalf("UNKNOWN: the %s is still %s by %s after the first attempt, so the row woke nothing and the wait tests nothing", message.role, held.State, held.SuspendedBy)
				}
				drainAt(t, runner, 2*time.Minute, "the row's attempt while the woken role launches")
				t.Logf("the woken %s is %s at the row's second attempt", message.role, machine.View().State)
				if left := rowsOf(t, pool, message.rows); left != 1 {
					t.Fatalf("%s rows left = %d, want the row waiting for the woken session", message.rows, left)
				}
				if held := heldMessages(t, pool); len(held) != 0 {
					t.Fatalf("messages on the issue = %+v, want none while the role's wake is under way", held)
				}
			})
		}
	}
}

// A role whose claim failed or was retired has no session coming back for it, so its phase-ended
// row ends at once, inside the hour, before anything publishes, with its log line naming that end.
// At the head before this end the row publishes to the role once first.
func TestAPhaseEndedMessageToARoleThatIsNotComingEndsAtOnce(t *testing.T) {
	t.Parallel()
	for _, state := range []supervise.ClaimState{supervise.StateFailed, supervise.StateRetired} {
		t.Run(string(state), func(t *testing.T) {
			t.Parallel()
			runner, sup, pool, publisher, _, logs := unheldTesterRunner(t)
			if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", claim.RoleTester),
				Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleTester, Generation: 1, ServingGeneration: 1,
				State: state}, ""); err != nil {
				t.Fatalf("create the %s tester's claim: %v", state, err)
			}
			phaseEndedRowMadeAt(t, runner, pool, time.Now().Add(-time.Minute))

			drainAt(t, runner, 0, "the row's first attempt")
			if attempts, _ := publisher.snapshot(); attempts != 0 {
				t.Fatalf("publish attempts = %d, want none to a role whose claim is %s", attempts, state)
			}
			if left := rowsOf(t, pool, record.OutboxKindPhaseEnded); left != 0 {
				t.Fatalf("phase-ended rows left = %d, want the row ended at once", left)
			}
			ended := endedLines(logs)
			if len(ended) != 1 || !strings.Contains(ended[0], "the role's claim is "+string(state)) {
				t.Fatalf("the row's end lines are %q, want one naming the %s claim", ended, state)
			}
		})
	}
}
