package daemon

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// loopHook is a second hook firing on the move back firedHook fired on, as two hooks of the
// deployment firing on one move back queue two prompts for one role.
var loopHook = record.HookPrompt{Hook: "review-loop", Role: claim.RoleImplementer,
	From: phase.Reviewing, To: phase.Implementing, Count: 3,
	Counts: map[string]int{"reviewing-implementing": 3, "testing-implementing": 1},
	Prompt: "Say what the reviewer asked for last time and what you did about it."}

// unheldHookRunner is hookRunner against a listener on which no live session holds the
// implementer's topic until the test hands the role to a session (holderPublisher.setAbsent with no
// topic): a publish there with no keep time is refused notify.ErrNoHolder, and one that asks for a
// keep time, as every publish of the notice core does, is kept for the role's next session. It
// gives the implementer no claim; a test that needs one makes it.
func unheldHookRunner(t *testing.T) (*outbox, *supervisor, *store.Pool, *holderPublisher, string) {
	t.Helper()
	publisher := &holderPublisher{}
	runner, sup, pool := hookRunner(t, publisher)
	topic := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer))
	publisher.setAbsent(topic)
	return runner, sup, pool, publisher, topic
}

// hookRowMadeAt enqueues payload's hook-prompt row for LEGION-208 as made at made, due now.
func hookRowMadeAt(t *testing.T, runner *outbox, pool *store.Pool, payload record.HookPrompt, made time.Time) {
	t.Helper()
	row := mustOutboxRow(t, "LEGION-208", payload, time.Now())
	row.CreatedAt = made
	enqueueOutbox(t, pool, runner.records, row)
}

// rowsOf is how many rows of kind the outbox holds for LEGION-208.
func rowsOf(t *testing.T, pool *store.Pool, kind record.OutboxKind) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = 'LEGION-208' and kind = $1`, string(kind)).Scan(&rows); err != nil {
		t.Fatalf("count the %s rows: %v", kind, err)
	}
	return rows
}

// issueMessages is the body of every Dispatch message the outbox holds for LEGION-208, in order.
func issueMessages(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	var bodies []string
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select payload->>'body' from outbox where issue = 'LEGION-208' and kind = $1 order by id`,
			string(record.OutboxKindDispatchMessage))
		if err != nil {
			return err
		}
		bodies, err = pgx.CollectRows(rows, pgx.RowTo[string])
		return err
	}); err != nil {
		t.Fatalf("read the Dispatch messages of LEGION-208: %v", err)
	}
	return bodies
}

// issueMessageRow is one Dispatch message row the outbox holds for LEGION-208: its body and when it
// is due to post.
type issueMessageRow struct {
	body string
	due  time.Time
}

// heldMessages is every Dispatch message row the outbox holds for LEGION-208, in order.
func heldMessages(t *testing.T, pool *store.Pool) []issueMessageRow {
	t.Helper()
	var held []issueMessageRow
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `select payload->>'body', next_at from outbox where issue = 'LEGION-208' and kind = $1 order by id`,
			string(record.OutboxKindDispatchMessage))
		if err != nil {
			return err
		}
		held, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (issueMessageRow, error) {
			var message issueMessageRow
			err := row.Scan(&message.body, &message.due)
			return message, err
		})
		return err
	}); err != nil {
		t.Fatalf("read the Dispatch messages of LEGION-208: %v", err)
	}
	return held
}

// restartedHookRunner is a runner over pool as a daemon that restarted reads it: a new outbox and a
// new supervisor, publishing to publisher, posting to posted and logging to log, at the wall clock.
// Nothing of an earlier runner carries over but what the database holds; a restarted daemon
// restores its claims from that database, so a test gives the new supervisor the claims it needs.
func restartedHookRunner(t *testing.T, pool *store.Pool, publisher outboxNotices, posted *outboxDispatch, log *slog.Logger) (*outbox, *supervisor) {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{
		dispatchProject: "LEGION", pool: pool, records: record.NewStore(), supervisor: sup, trees: outboxTreeStore(t, pool),
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), notices: publisher, dispatch: posted,
		now: time.Now, log: log, alerts: noticeAlertsForTest(t, log),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	return runner, sup
}

// failedClaim creates role's claim on LEGION-208 in sup as failed, so no session of it will hold
// the role again.
func failedClaim(t *testing.T, sup *supervisor, role claim.Role) {
	t.Helper()
	if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", role),
		Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: role, Generation: 1, ServingGeneration: 1,
		State: supervise.StateFailed}, ""); err != nil {
		t.Fatalf("create the failed %s's claim: %v", role, err)
	}
}

// requireSays fails unless body holds every one of words.
func requireSays(t *testing.T, body string, words ...string) {
	t.Helper()
	for _, word := range words {
		if !strings.Contains(body, word) {
			t.Fatalf("the message on the issue is\n\t%s\nwant it to say %q", body, word)
		}
	}
}

// loggedRunner gives runner a log that the test reads, with the alert route writing its alert
// lines there (noTopicAlerts), and answers the buffer.
func loggedRunner(t *testing.T, runner *outbox) *bytes.Buffer {
	t.Helper()
	logged := &bytes.Buffer{}
	runner.log = slog.New(slog.NewTextHandler(logged, nil))
	runner.alerts = noticeAlertsForTest(t, runner.log)
	return logged
}

// hookPromptRow is the id of the one hook-prompt row the outbox holds for LEGION-208.
func hookPromptRow(t *testing.T, pool *store.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `select id from outbox where issue = 'LEGION-208' and kind = $1`, string(record.OutboxKindHookPrompt)).Scan(&id); err != nil {
		t.Fatalf("read the hook-prompt row: %v", err)
	}
	return id
}

// A hook prompt to a role no live session holds waits for a session to hold the role, nothing
// posted on the issue. Restated for the notice core: before it, the listener refused the publish,
// which named no source session and no keep time, and the row retried it for the hour after it was
// made. Under the core the implementer holds a claim (a role with none and no start queued has no
// holder), the core asks Envoy to keep the prompt for the time left to its bound (keep_for), and
// Envoy keeps it for the role's next session: one publish, kept, and the row waits for Envoy's
// receipt or dead letter, publishing nothing more inside the bound.
func TestAHookPromptNoSessionHoldsWaitsForTheRoleInsideTheHour(t *testing.T) {
	t.Parallel()
	runner, sup, pool, publisher, _ := unheldHookRunner(t)
	startedClaim(t, sup, claim.RoleImplementer)
	hookRowMadeAt(t, runner, pool, firedHook, time.Now().Add(-time.Minute))

	drainAt(t, runner, 0, "drain the hook prompt")
	drainAt(t, runner, noticeBound/2, "an attempt inside the core's bound")

	if attempts, delivered := publisher.snapshot(); attempts != 1 || len(delivered) != 0 || len(publisher.keptCopies()) != 1 {
		t.Fatalf("publish attempts = %d, %d delivered, %d kept; want the one publish, kept for the role's next session", attempts, len(delivered), len(publisher.keptCopies()))
	}
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
		t.Fatalf("hook-prompt rows left = %d, want the row waiting for a session to hold the role", left)
	}
	if posted := issueMessages(t, pool); len(posted) != 0 {
		t.Fatalf("messages on the issue = %q, want none inside the core's bound", posted)
	}
}

// Once the core's bound has passed with no session of the role taking it, the prompt is written on
// its issue as a Dispatch message with the hook's words, and given one alert; nothing publishes it
// again. Restated for the notice core: before it, the row ended once the hour after it was made had
// passed, before any publish, and one message held for an hour named every prompt of the role that
// ended in it. Under the core the bound runs from the prompt's raise, and each prompt is a notice of
// its own: one message and one alert.
func TestAHookPromptNoSessionHeldForAnHourEndsWithAMessageOnTheIssue(t *testing.T) {
	t.Parallel()
	runner, sup, pool, publisher, _ := unheldHookRunner(t)
	logged := loggedRunner(t, runner)
	startedClaim(t, sup, claim.RoleImplementer)
	hookRowMadeAt(t, runner, pool, firedHook, time.Now().Add(-time.Hour-time.Minute))
	id := hookPromptRow(t, pool)

	drainAt(t, runner, 0, "the prompt's raise, which the listener refuses")
	drainAt(t, runner, noticeBound+time.Minute, "the attempt past the core's bound")
	attempts, delivered := publisher.snapshot()
	drainAt(t, runner, noticeBound+2*time.Minute, "the run after the move")

	if again, _ := publisher.snapshot(); len(delivered) != 0 || again != attempts {
		t.Fatalf("publish attempts = %d then %d with %d delivered, want none delivered and nothing published once the prompt went on its issue", attempts, again, len(delivered))
	}
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
		t.Fatalf("hook-prompt rows left = %d, want the row finished", left)
	}
	held := heldMessages(t, pool)
	if len(held) != 1 {
		t.Fatalf("messages on the issue = %+v, want one", held)
	}
	t.Logf("the message on the issue: %s", held[0].body)
	requireSays(t, held[0].body, "implementer", "LEGION-208", firedHook.Prompt)
	if alerts := alertsKeyed(logged.String(), id); alerts != 1 {
		t.Fatalf("%d alerts keyed outbox/%d, want one\nlog:\n%s", alerts, id, logged.String())
	}
}

// A role whose claim failed or was retired has no session coming back for it, so its prompt is
// written on its issue at once, with one alert, and nothing is published. Restated for the notice
// core: before it, the prompt ended at its first refusal with a message naming the claim's end;
// under the core a role that cannot be started cannot take the notice, so the core writes it on its
// issue before any publish.
func TestAHookPromptToARoleThatIsNotComingEndsAtOnceWithAMessageOnTheIssue(t *testing.T) {
	t.Parallel()
	for _, state := range []supervise.ClaimState{supervise.StateFailed, supervise.StateRetired} {
		t.Run(string(state), func(t *testing.T) {
			runner, sup, pool, publisher, _ := unheldHookRunner(t)
			logged := loggedRunner(t, runner)
			if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", claim.RoleImplementer),
				Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer, Generation: 1, ServingGeneration: 1,
				State: state}, ""); err != nil {
				t.Fatalf("create the %s implementer's claim: %v", state, err)
			}
			hookRowMadeAt(t, runner, pool, firedHook, time.Now().Add(-time.Minute))
			id := hookPromptRow(t, pool)

			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("drain the hook prompt: %v", err)
			}

			if attempts, _ := publisher.snapshot(); attempts != 0 {
				t.Fatalf("publish attempts = %d, want none to a role that is not coming", attempts)
			}
			if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
				t.Fatalf("hook-prompt rows left = %d, want the row finished at once", left)
			}
			posted := issueMessages(t, pool)
			if len(posted) != 1 {
				t.Fatalf("messages on the issue = %q, want one", posted)
			}
			requireSays(t, posted[0], "implementer", "LEGION-208", firedHook.Prompt)
			if alerts := alertsKeyed(logged.String(), id); alerts != 1 {
				t.Fatalf("%d alerts keyed outbox/%d, want one\nlog:\n%s", alerts, id, logged.String())
			}
		})
	}
}

// Each hook prompt its role cannot take is written on its issue as a message of its own, with one
// alert, at the run after the move: prompts to one role, to another role, and across a restart of
// the daemon. Restated for the notice core (and renamed: it was
// TestTheHookPromptsOfOneRoleThatEndWithinAnHourShareOneMessage): before it, one message held for
// an hour named every prompt of a role that ended in it. Under the core each notice its recipient
// cannot take is written on its issue with one alert, and none is held for another.
func TestEachHookPromptItsRoleCannotTakeIsWrittenOnItsIssueOnce(t *testing.T) {
	t.Parallel()
	publisher := &holderPublisher{}
	runner, sup, pool := hookRunner(t, publisher)
	posted := &outboxDispatch{}
	runner.dispatch = posted
	logged := loggedRunner(t, runner)
	failedClaim(t, sup, claim.RoleImplementer)
	failedClaim(t, sup, claim.RoleTester)
	testerHook := firedHook
	testerHook.Role, testerHook.Hook, testerHook.Prompt = claim.RoleTester, "tester-loop", "Run the failing case first."

	hookRowMadeAt(t, runner, pool, firedHook, time.Now())
	hookRowMadeAt(t, runner, pool, loopHook, time.Now())
	drainAt(t, runner, 0, "the two prompts to the implementer")
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
		t.Fatalf("UNKNOWN: hook-prompt rows left = %d, want both ended, so the messages test nothing", left)
	}
	held := heldMessages(t, pool)
	if len(held) != 2 || !strings.Contains(held[0].body, firedHook.Prompt) || !strings.Contains(held[1].body, loopHook.Prompt) {
		t.Fatalf("the outbox holds messages %+v, want one for each prompt, each naming its own words", held)
	}

	// The daemon restarts, with only the database carried over and its claims restored.
	restarted, restartedSup := restartedHookRunner(t, pool, publisher, posted, runner.log)
	failedClaim(t, restartedSup, claim.RoleTester)
	hookRowMadeAt(t, restarted, pool, testerHook, time.Now())
	drainAt(t, restarted, 20*time.Minute, "the prompt to the tester after the restart")
	drainAt(t, restarted, 21*time.Minute, "the run that posts the messages")
	if len(posted.messages) != 3 {
		t.Fatalf("Dispatch was posted %d messages, want three, one for each prompt: %q", len(posted.messages), posted.messages)
	}
	if strings.Contains(posted.messages[2], firedHook.Prompt) || !strings.Contains(posted.messages[2], testerHook.Prompt) {
		t.Fatalf("the tester's message names another prompt: %q", posted.messages[2])
	}
	if alerts := strings.Count(logged.String(), `msg="legion alert"`); alerts != 3 {
		t.Fatalf("%d alerts, want three, one for each prompt\nlog:\n%s", alerts, logged.String())
	}
}

// A released role's woken session can claim its role only after several of the row's attempts.
// The prompt reaches it once, the pod is woken once, and nothing is posted on the issue. Restated
// for the notice core (R1): before it, the first attempt woke the pod and published nothing, each
// later attempt before the claim was refused with nothing kept, and the first attempt after the
// claim delivered the prompt. Under the core the first attempt publishes the prompt with a keep
// time and starts the role: Envoy keeps it for the role's next session, the attempts before the
// claim publish nothing more, and once the woken session holds the role Envoy hands it the kept
// copy, whose receipt ends the row.
func TestAHookPromptReachesItsWokenRoleAfterAClaimSlowerThanTwoRetries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, _, pool, publisher, topic := unheldHookRunner(t)
	machine := recordedReleasedClaim(t, runner, claim.RoleImplementer)
	hookRowMadeAt(t, runner, pool, firedHook, time.Now().Add(-time.Minute))

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("the row's first attempt: %v", err)
	}
	if attempts, delivered := publisher.snapshot(); attempts != 1 || len(delivered) != 0 || len(publisher.keptCopies()) != 1 {
		t.Fatalf("the first attempt made %d publishes, %d delivered, %d kept; want the one publish, kept, beside the start", attempts, len(delivered), len(publisher.keptCopies()))
	}
	if held := machine.Claim(); held.Released() {
		t.Fatalf("the implementer is %s by %s after the first attempt, want the core's start to have woken it", held.State, held.SuspendedBy)
	}
	// Two attempts, each past the row's backoff, while the woken session has claimed nothing.
	for step := 1; step <= 2; step++ {
		drainAt(t, runner, time.Duration(step)*time.Minute, "an attempt before the claim")
		if attempts, _ := publisher.snapshot(); attempts != 1 {
			t.Fatalf("after attempt %d: %d publishes, want the first attempt's one: the core holds the kept copy", step+1, attempts)
		}
		if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
			t.Fatalf("after attempt %d: hook-prompt rows left = %d, want the row still waiting", step+1, left)
		}
	}
	// The woken session holds the role now, and Envoy hands it the kept copy.
	publisher.setAbsent()
	kept := publisher.keptCopies()
	if kept[0].topic != topic || kept[0].message != firedHook.Message("LEGION-208") {
		t.Fatalf("Envoy keeps %+v, want the prompt to %s", kept[0], topic)
	}
	sessionsTakeDelivered(t, runner, kept, runner.now())
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
		t.Fatalf("hook-prompt rows left = %d after Envoy's receipt, want the row finished", left)
	}
	if posted := issueMessages(t, pool); len(posted) != 0 {
		t.Fatalf("messages on the issue = %q, want none: the prompt was delivered", posted)
	}
	if resumes := podResumes(t, pool, "LEGION-208"); resumes != 1 {
		t.Fatalf("recorded resumes = %d, want the one start the row's first attempt made", resumes)
	}
}

// A hook prompt that ends undelivered tells no other agent: it is written on its issue, and the
// issue's architect gets no notice of it. Restated for the notice core (and renamed: it was
// TestAnUndeliveredHookPromptTellsTheIssuesArchitectOnceForEachMessage): before it, the prompt
// that opened a role's message wrote a hook-prompt-undelivered notice to the architect. No agent
// carries a notice for another, the architect included (the owner's answer,
// dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39), so the issue page replaces it.
func TestAnUndeliveredHookPromptTellsNoOtherAgent(t *testing.T) {
	t.Parallel()
	publisher := &holderPublisher{}
	runner, sup, pool := hookRunner(t, publisher)
	failedClaim(t, sup, claim.RoleImplementer)
	failedClaim(t, sup, claim.RoleTester)
	testerHook := firedHook
	testerHook.Role, testerHook.Hook, testerHook.Prompt = claim.RoleTester, "tester-loop", "Run the failing case first."

	hookRowMadeAt(t, runner, pool, firedHook, time.Now())
	hookRowMadeAt(t, runner, pool, loopHook, time.Now())
	hookRowMadeAt(t, runner, pool, testerHook, time.Now())
	drainAt(t, runner, 0, "the ends of three prompts, two to the implementer and one to the tester")
	drainAt(t, runner, time.Minute, "the run after their ends")
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
		t.Fatalf("UNKNOWN: hook-prompt rows left = %d, want all three ended, so the check tests nothing", left)
	}
	if told := noticeReasons(t, pool, string(record.HookPromptUndeliveredNotice)); len(told) != 0 {
		t.Fatalf("the architect's hook-prompt-undelivered notice rows = %q, want none: no agent carries the notice", told)
	}
	if attempts, delivered := publisher.snapshot(); attempts != 0 || len(delivered) != 0 {
		t.Fatalf("%d publishes with %d delivered, want none: the prompts' roles are not coming and nobody else is told", attempts, len(delivered))
	}
	if posted := issueMessages(t, pool); len(posted) != 3 {
		t.Fatalf("messages on the issue = %q, want three, one for each prompt", posted)
	}
}

// restartRow is one row of TestARestartedDaemonKeepsARefusedWorkBackInsideItsHour.
type restartRow struct {
	name string
	// after drives the restarted daemon (runner) over its database (pool) and answers why the row
	// failed, or "" for a row that passed.
	after func(t *testing.T, runner *outbox, pool *store.Pool, publisher *holderPublisher, topic string) string
}

// restartRows are the three rows c-r18-daemon names for a daemon that restarts while a work-back
// Envoy keeps for the role's next session waits inside the core's bound, which runs from the
// work-back's raise.
var restartRows = []restartRow{
	{name: "a session holds the role after the restart", after: func(t *testing.T, runner *outbox, pool *store.Pool, publisher *holderPublisher, topic string) string {
		drainAt(t, runner, 2*time.Minute, "the restarted daemon's attempt before a session holds the role")
		if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
			return fmt.Sprintf("hook-prompt rows left = %d after the restart, want the restarted daemon holding the work-back", left)
		}
		if attempts, _ := publisher.snapshot(); attempts != 1 {
			return fmt.Sprintf("the work-back was published %d times across the restart, want once: the core holds the kept copy", attempts)
		}
		// A session holds the role now, and Envoy hands it the kept copy.
		publisher.setAbsent()
		sessionsTakeDelivered(t, runner, publisher.keptCopies(), runner.now())
		if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
			return fmt.Sprintf("hook-prompt rows left = %d after Envoy's receipt, want the row finished", left)
		}
		if held := heldMessages(t, pool); len(held) != 0 {
			return fmt.Sprintf("the issue holds messages %+v, want none: the work-back was delivered", held)
		}
		return ""
	}},
	{name: "no session holds the role before the bound ends", after: func(t *testing.T, runner *outbox, pool *store.Pool, publisher *holderPublisher, topic string) string {
		drainAt(t, runner, 2*time.Minute, "the restarted daemon's attempt inside the bound")
		if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
			return fmt.Sprintf("hook-prompt rows left = %d inside the bound after the restart, want the row waiting", left)
		}
		drainAt(t, runner, noticeBound+time.Minute, "the restarted daemon's attempt past the bound")
		return endedWithTheMessage(t, pool, publisher, topic)
	}},
	{name: "the daemon stays down past the bound", after: func(t *testing.T, runner *outbox, pool *store.Pool, publisher *holderPublisher, topic string) string {
		drainAt(t, runner, noticeBound+time.Minute, "the restarted daemon's first attempt, past the bound")
		return endedWithTheMessage(t, pool, publisher, topic)
	}},
}

// deliveriesTo is how many publishes publisher delivered to topic.
func deliveriesTo(publisher *holderPublisher, topic string) int {
	_, delivered := publisher.snapshot()
	reached := 0
	for _, published := range delivered {
		if published.topic == topic {
			reached++
		}
	}
	return reached
}

// endedWithTheMessage is why a work-back's row did not end undelivered with the message on the
// issue that names it, or "" when it did.
func endedWithTheMessage(t *testing.T, pool *store.Pool, publisher *holderPublisher, topic string) string {
	t.Helper()
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
		return fmt.Sprintf("hook-prompt rows left = %d past the bound, want the row ended undelivered", left)
	}
	if reached := deliveriesTo(publisher, topic); reached != 0 {
		return fmt.Sprintf("the work-back reached the role %d times, want none: no session held it", reached)
	}
	held := heldMessages(t, pool)
	if len(held) != 1 || !strings.Contains(held[0].body, firedHook.Prompt) {
		return fmt.Sprintf("the issue holds messages %+v, want one naming the work-back's words", held)
	}
	return ""
}

// A daemon that restarts while a work-back no session took waits inside the core's bound keeps it:
// the row and the core's state are in the daemon's own database, so the restarted daemon, with a
// new outbox and a new supervisor, the claim restored and only the database carried over, holds the
// work-back until a session that holds the role after the restart takes it, writes it on its issue
// at the bound when none does, and writes it there at its first attempt when it stays down past the
// bound. The control runs each row again with the restarted daemon given a new database that holds
// the issue's record and no outbox row, which is what a daemon that kept the wait in its process
// memory alone would leave after the restart, and each must fail. Restated for the notice core: the
// listener no longer refuses the work-back, since the core asks Envoy to keep it for the time left
// to its bound; the hour after the row was made is the core's bound from the work-back's raise; the
// restarted supervisor restores the implementer's claim as a restarted daemon restores it from its
// store; and the work-back ends at Envoy's receipt that the session took the kept copy.
func TestARestartedDaemonKeepsARefusedWorkBackInsideItsHour(t *testing.T) {
	t.Parallel()
	for _, row := range restartRows {
		for _, empty := range []bool{false, true} {
			name := row.name
			if empty {
				name = "control: " + row.name + ", over a new empty database"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				runner, sup, pool, publisher, topic := unheldHookRunner(t)
				startedClaim(t, sup, claim.RoleImplementer)
				hookRowMadeAt(t, runner, pool, firedHook, time.Now().Add(-10*time.Minute))
				drainAt(t, runner, 0, "the first daemon's attempt, which Envoy keeps for the role's next session")
				if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 || deliveriesTo(publisher, topic) != 0 {
					t.Fatalf("before the restart %d hook-prompt rows wait and %d deliveries were made, want the one kept work-back waiting: a daemon that ends the row at the publish leaves the restart nothing to keep",
						left, deliveriesTo(publisher, topic))
				}
				// The restart: a new outbox and a new supervisor that restores the claim, and only
				// the database carried over, or, for the control, a new database.
				restartedPool := pool
				if empty {
					_, _, restartedPool = hookRunner(t, publisher)
				}
				restarted, restartedSup := restartedHookRunner(t, restartedPool, publisher, &outboxDispatch{}, quietLogger())
				startedClaim(t, restartedSup, claim.RoleImplementer)
				failure := row.after(t, restarted, restartedPool, publisher, topic)
				switch {
				case !empty && failure != "":
					t.Fatal(failure)
				case empty && failure == "":
					t.Fatal("the row passed with the restarted daemon given a new empty database, so it does not show the database keeps the work-back")
				case empty:
					t.Logf("the control fails, as it must: %s", failure)
				}
			})
		}
	}
}
