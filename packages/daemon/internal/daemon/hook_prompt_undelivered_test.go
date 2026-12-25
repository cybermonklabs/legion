package daemon

import (
	"context"
	"fmt"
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

var loopHook = record.HookPrompt{Hook: "review-loop", Role: claim.RoleImplementer,
	From: phase.Reviewing, To: phase.Implementing, Count: 3,
	Counts: map[string]int{"reviewing-implementing": 3, "testing-implementing": 1},
	Prompt: "Say what the reviewer asked for last time and what you did about it."}

func unheldHookRunner(t *testing.T) (*outbox, *supervisor, *store.Pool, *holderPublisher, string) {
	t.Helper()
	publisher := &holderPublisher{}
	runner, sup, pool := hookRunner(t, publisher)
	topic := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer))
	publisher.setAbsent(topic)
	return runner, sup, pool, publisher, topic
}

func hookRowMadeAt(t *testing.T, runner *outbox, pool *store.Pool, payload record.HookPrompt, made time.Time) {
	t.Helper()
	row := mustOutboxRow(t, "LEGION-208", payload, time.Now())
	row.CreatedAt = made
	enqueueOutbox(t, pool, runner.records, row)
}

func rowsOf(t *testing.T, pool *store.Pool, kind record.OutboxKind) int {
	t.Helper()
	var rows int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where issue = 'LEGION-208' and kind = $1`, string(kind)).Scan(&rows); err != nil {
		t.Fatalf("count the %s rows: %v", kind, err)
	}
	return rows
}

func restartedHookRunner(t *testing.T, pool *store.Pool, publisher outboxNotices, log *slog.Logger) (*outbox, *supervisor) {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{
		dispatchProject: "LEGION", pool: pool, records: record.NewStore(), supervisor: sup, trees: outboxTreeStore(t, pool),
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), notices: publisher,
		now: time.Now, log: log,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	return runner, sup
}

func failedClaim(t *testing.T, sup *supervisor, role claim.Role) {
	t.Helper()
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", role),
		Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: role, Generation: 1, ServingGeneration: 1,
		State: supervise.StateFailed}, ""); err != nil {
		t.Fatalf("create the failed %s's claim: %v", role, err)
	}
}

func requireSays(t *testing.T, body string, words ...string) {
	t.Helper()
	for _, word := range words {
		if !strings.Contains(body, word) {
			t.Fatalf("the message on the issue is\n\t%s\nwant it to say %q", body, word)
		}
	}
}

func hookPromptRow(t *testing.T, pool *store.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), `select id from outbox where issue = 'LEGION-208' and kind = $1`, string(record.OutboxKindHookPrompt)).Scan(&id); err != nil {
		t.Fatalf("read the hook-prompt row: %v", err)
	}
	return id
}

func TestAHookPromptNoSessionHoldsWaitsForTheRoleInsideTheHour(t *testing.T) {
	t.Parallel()
	runner, sup, pool, publisher, _ := unheldHookRunner(t)
	outputs := captureNoticeOutputs(t, runner)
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
	outputs.requireCount(t, "LEGION-208", 0)
}

func TestAHookPromptNoSessionHeldForAnHourEndsWithAMessageOnTheIssue(t *testing.T) {
	t.Parallel()
	runner, sup, pool, publisher, _ := unheldHookRunner(t)
	outputs := captureNoticeOutputs(t, runner)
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
	messages := outputs.requireCount(t, "LEGION-208", 1)
	requireSays(t, messages[0], string(record.RoleMessageUndeliveredNotice)+": ", "implementer", firedHook.Hook,
		string(firedHook.From), string(firedHook.To), firedHook.Prompt, record.MessageMarker(id))
}

func TestAHookPromptToARoleThatIsNotComingEndsAtOnceWithAMessageOnTheIssue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		state   supervise.ClaimState
		evicted bool
	}{
		{state: supervise.StateFailed},
		{state: supervise.StateRetired},
		{state: supervise.StateRetired, evicted: true},
	} {
		state := tc.state
		name := string(state)
		if tc.evicted {
			name += " and evicted"
		}
		t.Run(name, func(t *testing.T) {
			runner, sup, pool, publisher, _ := unheldHookRunner(t)
			outputs := captureNoticeOutputs(t, runner)
			token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
			if tc.evicted {
				evictedRetiredClaim(t, sup, pool, token, claim.RoleImplementer)
			} else if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token,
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
			posted := outputs.requireCount(t, "LEGION-208", 1)
			requireSays(t, posted[0], string(record.RoleMessageUndeliveredNotice)+": ", "implementer", firedHook.Prompt, record.MessageMarker(id))
		})
	}
}

func TestEachHookPromptItsRoleCannotTakeIsWrittenOnItsIssueOnce(t *testing.T) {
	t.Parallel()
	publisher := &holderPublisher{}
	runner, sup, pool := hookRunner(t, publisher)
	outputs := captureNoticeOutputs(t, runner)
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
	posted := outputs.requireCount(t, "LEGION-208", 2)
	if !strings.Contains(posted[0], firedHook.Prompt) || !strings.Contains(posted[1], loopHook.Prompt) {
		t.Fatalf("Dispatch accepted %q, want one message for each of the first two prompts", posted)
	}

	restarted, restartedSup := restartedHookRunner(t, pool, publisher, runner.log)
	outputs.attach(t, restarted)
	failedClaim(t, restartedSup, claim.RoleTester)
	hookRowMadeAt(t, restarted, pool, testerHook, time.Now())
	drainAt(t, restarted, 20*time.Minute, "the prompt to the tester after the restart")
	drainAt(t, restarted, 21*time.Minute, "the run that posts the messages")
	posted = outputs.requireCount(t, "LEGION-208", 3)
	if strings.Contains(posted[2], firedHook.Prompt) || !strings.Contains(posted[2], testerHook.Prompt) {
		t.Fatalf("the tester's message names another prompt: %q", posted[2])
	}
}

func TestAHookPromptReachesItsWokenRoleAfterAClaimSlowerThanTwoRetries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, _, pool, publisher, topic := unheldHookRunner(t)
	outputs := captureNoticeOutputs(t, runner)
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
	for step := 1; step <= 2; step++ {
		drainAt(t, runner, time.Duration(step)*time.Minute, "an attempt before the claim")
		if attempts, _ := publisher.snapshot(); attempts != 1 {
			t.Fatalf("after attempt %d: %d publishes, want the first attempt's one: the core holds the kept copy", step+1, attempts)
		}
		if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
			t.Fatalf("after attempt %d: hook-prompt rows left = %d, want the row still waiting", step+1, left)
		}
	}
	publisher.setAbsent()
	kept := publisher.keptCopies()
	if kept[0].topic != topic || kept[0].message != firedHook.Message("LEGION-208") {
		t.Fatalf("Envoy keeps %+v, want the prompt to %s", kept[0], topic)
	}
	sessionsTakeDelivered(t, runner, kept, runner.now())
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
		t.Fatalf("hook-prompt rows left = %d after Envoy's receipt, want the row finished", left)
	}
	outputs.requireCount(t, "LEGION-208", 0)
	if resumes := podResumes(t, pool, "LEGION-208"); resumes != 1 {
		t.Fatalf("recorded resumes = %d, want the one start the row's first attempt made", resumes)
	}
}

func TestAnUndeliveredHookPromptTellsNoOtherAgent(t *testing.T) {
	t.Parallel()
	publisher := &holderPublisher{}
	runner, sup, pool := hookRunner(t, publisher)
	outputs := captureNoticeOutputs(t, runner)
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
	outputs.requireCount(t, "LEGION-208", 3)
}

type restartRow struct {
	name string

	after func(t *testing.T, runner *outbox, pool *store.Pool, publisher *holderPublisher, topic string, outputs noticeTestOutputs, id int64) string
}

var restartRows = []restartRow{
	{name: "a session holds the role after the restart", after: func(t *testing.T, runner *outbox, pool *store.Pool, publisher *holderPublisher, topic string, outputs noticeTestOutputs, _ int64) string {
		drainAt(t, runner, 2*time.Minute, "the restarted daemon's attempt before a session holds the role")
		if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
			return fmt.Sprintf("hook-prompt rows left = %d after the restart, want the restarted daemon holding the work-back", left)
		}
		if attempts, _ := publisher.snapshot(); attempts != 1 {
			return fmt.Sprintf("the work-back was published %d times across the restart, want once: the core holds the kept copy", attempts)
		}
		publisher.setAbsent()
		sessionsTakeDelivered(t, runner, publisher.keptCopies(), runner.now())
		if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
			return fmt.Sprintf("hook-prompt rows left = %d after Envoy's receipt, want the row finished", left)
		}
		requests, accepted := outputs.alerts.state()
		if posted := outputs.board.postsOn("LEGION-208"); len(posted) != 0 || requests != 0 || len(accepted) != 0 {
			return fmt.Sprintf("the issue holds %q, the alert topic received %d requests and accepted %d alerts; want none: the work-back was delivered", posted, requests, len(accepted))
		}
		return ""
	}},
	{name: "no session holds the role before the bound ends", after: func(t *testing.T, runner *outbox, pool *store.Pool, publisher *holderPublisher, topic string, outputs noticeTestOutputs, id int64) string {
		drainAt(t, runner, 2*time.Minute, "the restarted daemon's attempt inside the bound")
		if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
			return fmt.Sprintf("hook-prompt rows left = %d inside the bound after the restart, want the row waiting", left)
		}
		drainAt(t, runner, noticeBound+time.Minute, "the restarted daemon's attempt past the bound")
		return endedWithTheMessage(t, pool, publisher, topic, outputs, id)
	}},
	{name: "the daemon stays down past the bound", after: func(t *testing.T, runner *outbox, pool *store.Pool, publisher *holderPublisher, topic string, outputs noticeTestOutputs, id int64) string {
		drainAt(t, runner, noticeBound+time.Minute, "the restarted daemon's first attempt, past the bound")
		return endedWithTheMessage(t, pool, publisher, topic, outputs, id)
	}},
}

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

func endedWithTheMessage(t *testing.T, pool *store.Pool, publisher *holderPublisher, topic string, outputs noticeTestOutputs, id int64) string {
	t.Helper()
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
		return fmt.Sprintf("hook-prompt rows left = %d past the bound, want the row ended undelivered", left)
	}
	if reached := deliveriesTo(publisher, topic); reached != 0 {
		return fmt.Sprintf("the work-back reached the role %d times, want none: no session held it", reached)
	}
	posted := outputs.board.postsOn("LEGION-208")
	requests, accepted := outputs.alerts.state()
	if len(posted) != 1 || !strings.Contains(posted[0], string(record.RoleMessageUndeliveredNotice)+": ") ||
		!strings.Contains(posted[0], firedHook.Prompt) || !strings.Contains(posted[0], record.MessageMarker(id)) ||
		requests != 0 || len(accepted) != 0 {
		return fmt.Sprintf("Dispatch accepted %q, the alert topic received %d requests and accepted %d alerts; want one undelivered-message post of row %d naming the work-back and no alerts", posted, requests, len(accepted), id)
	}
	return ""
}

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
				id := hookPromptRow(t, pool)
				drainAt(t, runner, 0, "the first daemon's attempt, which Envoy keeps for the role's next session")
				if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 || deliveriesTo(publisher, topic) != 0 {
					t.Fatalf("before the restart %d hook-prompt rows wait and %d deliveries were made, want the one kept work-back waiting: a daemon that ends the row at the publish leaves the restart nothing to keep",
						left, deliveriesTo(publisher, topic))
				}
				restartedPool := pool
				if empty {
					_, _, restartedPool = hookRunner(t, publisher)
				}
				restarted, restartedSup := restartedHookRunner(t, restartedPool, publisher, quietLogger())
				outputs := captureNoticeOutputs(t, restarted)
				startedClaim(t, restartedSup, claim.RoleImplementer)
				failure := row.after(t, restarted, restartedPool, publisher, topic, outputs, id)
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
