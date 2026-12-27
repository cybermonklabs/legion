package daemon

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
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

type issueMessageRow struct {
	body string
	due  time.Time
}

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

func requireDueAt(t *testing.T, message issueMessageRow, want time.Time, what string) {
	t.Helper()
	if gap := message.due.Sub(want); gap > time.Millisecond || gap < -time.Millisecond {
		t.Fatalf("%s is due at %s, want %s: the message is held for the hour from the first of its prompts to end", what, message.due.UTC(), want.UTC())
	}
}

func restartedHookRunner(t *testing.T, pool *store.Pool, publisher outboxNotices, posted *outboxDispatch) (*outbox, *supervisor) {
	t.Helper()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{
		dispatchProject: "LEGION", pool: pool, records: record.NewStore(), supervisor: sup, trees: outboxTreeStore(t, pool),
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), notices: publisher, dispatch: posted,
		now: time.Now, log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	return runner, sup
}

func failedClaim(t *testing.T, sup *supervisor, role claim.Role) {
	t.Helper()
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", role),
		Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: role, Generation: 1, ServingGeneration: 1,
		State: supervise.StateFailed}); err != nil {
		t.Fatalf("create the failed %s's claim: %v", role, err)
	}
}

func requireSays(t *testing.T, body string, words ...string) {
	t.Helper()
	for _, word := range words {
		if !strings.Contains(body, word) {
			t.Fatalf("the comment on the issue is\n\t%s\nwant it to say %q", body, word)
		}
	}
}

func TestAHookPromptNoSessionHoldsWaitsForTheRoleInsideTheHour(t *testing.T) {
	t.Parallel()
	runner, _, pool, publisher, _ := unheldHookRunner(t)
	hookRowMadeAt(t, runner, pool, firedHook, time.Now().Add(-time.Minute))

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("drain the hook prompt: %v", err)
	}

	if attempts, delivered := publisher.snapshot(); attempts != 1 || len(delivered) != 0 || len(publisher.keptCopies()) != 0 {
		t.Fatalf("publish attempts = %d, %d delivered, %d kept; want the one refused attempt", attempts, len(delivered), len(publisher.keptCopies()))
	}
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
		t.Fatalf("hook-prompt rows left = %d, want the row waiting for a session to hold the role", left)
	}
	var waited string
	if err := pool.QueryRow(context.Background(), `select last_error from outbox where kind = $1`, string(record.OutboxKindHookPrompt)).Scan(&waited); err != nil {
		t.Fatalf("read the row's last error: %v", err)
	}
	if !strings.Contains(waited, "waits for a session to hold") {
		t.Fatalf("the row's last error is %q, want the wait for a session to hold the role", waited)
	}
	if posted := issueMessages(t, pool); len(posted) != 0 {
		t.Fatalf("comments on the issue = %q, want none inside the hour", posted)
	}
}

func TestAHookPromptNoSessionHeldForAnHourEndsWithAMessageOnTheIssue(t *testing.T) {
	t.Parallel()
	runner, _, pool, publisher, _ := unheldHookRunner(t)
	hookRowMadeAt(t, runner, pool, firedHook, time.Now().Add(-time.Hour-time.Minute))

	ended := drainAt(t, runner, 0, "drain the hook prompt")

	if attempts, delivered := publisher.snapshot(); attempts != 0 || len(delivered) != 0 {
		t.Fatalf("publish attempts = %d with %d delivered, want none for a prompt past its hour", attempts, len(delivered))
	}
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
		t.Fatalf("hook-prompt rows left = %d, want the row finished", left)
	}
	held := heldMessages(t, pool)
	if len(held) != 1 {
		t.Fatalf("comments on the issue = %+v, want one", held)
	}
	t.Logf("the comment on the issue: %s", held[0].body)
	requireSays(t, held[0].body, "Legion hook prompts to the implementer of LEGION-208 were not delivered.",
		"Legion hook back-to-implementing fired at 3 moves back: reviewing to implementing.",
		"the hour after the hook fired passed and no session of the implementer took it", firedHook.Prompt,
		"No session of the implementer received", "will not send")
	requireDueAt(t, held[0], ended.Add(time.Hour), "the message")
}

func TestAHookPromptToARoleThatIsNotComingEndsAtOnceWithAMessageOnTheIssue(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	for _, tc := range []struct {
		name  string
		claim func(t *testing.T, runner *outbox, sup *supervisor, pool *store.Pool)
		ended string
	}{
		{name: "failed", ended: "failed to start", claim: func(t *testing.T, _ *outbox, sup *supervisor, _ *store.Pool) {
			failedClaim(t, sup, claim.RoleImplementer)
		}},
		{name: "over", ended: "is over", claim: func(t *testing.T, _ *outbox, sup *supervisor, pool *store.Pool) {
			overClaim(t, sup, pool, token, claim.RoleImplementer, true)
		}},
		{name: "over, its machine evicted", ended: "is over", claim: func(t *testing.T, _ *outbox, sup *supervisor, pool *store.Pool) {
			overClaim(t, sup, pool, token, claim.RoleImplementer, false)
		}},
		{name: "queued, its issue in the workflow", claim: func(t *testing.T, runner *outbox, _ *supervisor, _ *store.Pool) {
			recordedQueuedClaim(t, runner, claim.RoleImplementer)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runner, sup, pool, publisher, _ := unheldHookRunner(t)
			tc.claim(t, runner, sup, pool)
			hookRowMadeAt(t, runner, pool, firedHook, time.Now().Add(-time.Minute))

			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("drain the hook prompt: %v", err)
			}

			attempts, _ := publisher.snapshot()
			left := rowsOf(t, pool, record.OutboxKindHookPrompt)
			posted := issueMessages(t, pool)
			if tc.ended == "" {
				if attempts != 1 || left != 1 || len(posted) != 0 {
					t.Fatalf("publish attempts = %d, hook-prompt rows left = %d, messages on the issue %q; want one publish, the row waiting for a session to hold the role and no message",
						attempts, left, posted)
				}
				return
			}
			if attempts != 0 {
				t.Fatalf("publish attempts = %d, want none to a role whose claim %s", attempts, tc.ended)
			}
			if left != 0 {
				t.Fatalf("hook-prompt rows left = %d, want the row finished at once", left)
			}
			if len(posted) != 1 {
				t.Fatalf("comments on the issue = %q, want one", posted)
			}
			requireSays(t, posted[0], "Legion hook back-to-implementing", "LEGION-208",
				"the implementer's claim "+tc.ended+", so no session of it will hold the role again", firedHook.Prompt)
		})
	}
}

func TestTheHookPromptsOfOneRoleThatEndWithinAnHourShareOneMessage(t *testing.T) {
	t.Parallel()
	publisher := &holderPublisher{}
	runner, _, pool := hookRunner(t, publisher)
	posted := &outboxDispatch{}
	runner.dispatch = posted
	publisher.setAbsent(notify.RoleTopicPrefix+string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer)),
		notify.RoleTopicPrefix+string(mustClaimToken(t, "LEGION-208", claim.RoleTester)))
	testerHook := firedHook
	testerHook.Role, testerHook.Hook, testerHook.Prompt = claim.RoleTester, "tester-loop", "Run the failing case first."
	againHook := firedHook
	againHook.Hook, againHook.Prompt = "back-again", "Start from the failing test."

	hookRowMadeAt(t, runner, pool, firedHook, time.Now().Add(-time.Hour-time.Minute))
	opened := drainAt(t, runner, 0, "the first prompt's end")
	held := heldMessages(t, pool)
	if len(held) != 1 {
		t.Fatalf("after the first prompt's end the outbox holds messages %+v, want one", held)
	}
	requireDueAt(t, held[0], opened.Add(time.Hour), "the implementer's message")

	restarted, sup := restartedHookRunner(t, pool, publisher, posted)
	failedClaim(t, sup, claim.RoleImplementer)
	failedClaim(t, sup, claim.RoleTester)
	hookRowMadeAt(t, restarted, pool, loopHook, time.Now())
	hookRowMadeAt(t, restarted, pool, testerHook, time.Now())
	later := drainAt(t, restarted, 20*time.Minute, "the prompts that end 20 minutes later")
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
		t.Fatalf("hook-prompt rows left = %d, want both later prompts finished", left)
	}
	if len(posted.messages) != 0 {
		t.Fatalf("Dispatch was posted %q inside the implementer's hour, want nothing yet", posted.messages)
	}
	held = heldMessages(t, pool)
	if len(held) != 2 {
		t.Fatalf("the outbox holds messages %+v, want the implementer's and the tester's", held)
	}
	requireSays(t, held[0].body, "Legion hook prompts to the implementer of LEGION-208 were not delivered.",
		firedHook.Prompt, "the hour after the hook fired passed and no session of the implementer took it",
		loopHook.Prompt, "the implementer's claim failed to start, so no session of it will hold the role again")
	requireDueAt(t, held[0], opened.Add(time.Hour), "the implementer's message, with its second prompt")
	requireSays(t, held[1].body, "Legion hook prompts to the tester of LEGION-208 were not delivered.", testerHook.Prompt)
	if strings.Contains(held[1].body, firedHook.Prompt) || strings.Contains(held[0].body, testerHook.Prompt) {
		t.Fatalf("a role's message names another role's prompt: %+v", held)
	}
	requireDueAt(t, held[1], later.Add(time.Hour), "the tester's message")

	drainAt(t, restarted, 61*time.Minute, "the end of the implementer's hour")
	if len(posted.messages) != 1 {
		t.Fatalf("Dispatch was posted %d comments at the end of the implementer's hour, want one: %q", len(posted.messages), posted.messages)
	}
	t.Logf("the comment posted on the issue: %s", posted.messages[0])
	requireSays(t, posted.messages[0], "Legion hook prompts to the implementer of LEGION-208 were not delivered.",
		"Legion hook back-to-implementing fired", firedHook.Prompt, "Legion hook review-loop fired", loopHook.Prompt)
	if held = heldMessages(t, pool); len(held) != 1 || !strings.Contains(held[0].body, testerHook.Prompt) {
		t.Fatalf("after the implementer's message posted the outbox holds %+v, want the tester's alone", held)
	}

	hookRowMadeAt(t, restarted, pool, againHook, time.Now())
	third := drainAt(t, restarted, 70*time.Minute, "a prompt that ends after the implementer's hour")
	if len(posted.messages) != 1 {
		t.Fatalf("Dispatch was posted %q, want the implementer's first message alone", posted.messages)
	}
	held = heldMessages(t, pool)
	if len(held) != 2 || !strings.Contains(held[1].body, againHook.Prompt) || strings.Contains(held[1].body, firedHook.Prompt) {
		t.Fatalf("the outbox holds %+v, want the tester's message and a new one for the implementer naming its third prompt alone", held)
	}
	requireDueAt(t, held[1], third.Add(time.Hour), "the implementer's second message")
}

func TestAHookPromptReachesItsWokenRoleAfterAClaimSlowerThanTwoRetries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	runner, sup, pool, publisher, topic := unheldHookRunner(t)
<<<<<<< a76871f8eaf3900f28580fceebd7974755f2e197^1
	machine := recordedQueuedClaim(t, runner, claim.RoleImplementer)
	saved := machine.Claim()
	sup.deps.Conns.(*fake.Conns).Register(saved.Token, fake.NewConn())
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: saved.Token}); err != nil && !wait.OnlyRoutine(err) {
		t.Fatalf("start the claim: %v", err)
	}
	if held := machine.Claim(); held.State != supervise.StateLaunching || held.Locator == nil {
		t.Fatalf("after its start the claim is %s with locator %+v, want it launching with its process", held.State, held.Locator)
	}
	generation := machine.Claim().Generation
=======
	clock := &heldClock{at: time.Now().UTC()}
	sup.deps.Clock, sup.deps.WakePace = clock, parkedFor(clock, time.Minute)
	machine := recordedQueuedClaim(t, runner, claim.RoleImplementer)
	queued := machine.Claim()
	rt := sup.deps.Runtime.(*fake.Runtime)
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: queued.Token}); err != nil && !wait.OnlyRoutine(err) {
		t.Fatalf("start the queued implementer: %v", err)
	}
	launch := machine.View()
	if launch.State != supervise.StateLaunching || launch.Locator != nil ||
		launch.WakeWaiting == nil || launch.WakeWaiting.Kind != supervise.WakeLaunch {
		t.Fatalf("the implementer is %s recording %+v with wake %+v, want it launching with no process while pacing holds its start",
			launch.State, launch.Locator, launch.WakeWaiting)
	}
	pacingAt := launch.WakeWaiting.At
>>>>>>> a76871f8eaf3900f28580fceebd7974755f2e197^2
	hookRowMadeAt(t, runner, pool, firedHook, time.Now().Add(-time.Minute))
	key := rowKey(t, pool, noticeRowID(t, pool))

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("the row's first attempt: %v", err)
	}
<<<<<<< a76871f8eaf3900f28580fceebd7974755f2e197^1
	if attempts, delivered := publisher.snapshot(); attempts != 1 || len(delivered) != 0 {
		t.Fatalf("the first attempt made %d publishes, %d delivered; want one refused publish", attempts, len(delivered))
=======
	if attempts, _ := publisher.snapshot(); attempts != 0 {
		t.Fatalf("the first attempt published %d times, want none while pacing holds the implementer's start", attempts)
>>>>>>> a76871f8eaf3900f28580fceebd7974755f2e197^2
	}
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
		t.Fatalf("after the first attempt: hook-prompt rows left = %d, want the row still waiting", left)
	}
	for step := 1; step <= 2; step++ {
<<<<<<< a76871f8eaf3900f28580fceebd7974755f2e197^1
		drainAt(t, runner, time.Duration(step)*time.Minute, "a retry before the claim")
		if attempts, delivered := publisher.snapshot(); attempts != step+1 || len(delivered) != 0 {
			t.Fatalf("after retry %d: %d publishes, %d delivered; want %d refused publishes", step, attempts, len(delivered), step+1)
=======
		if step == 1 {
			clock.advance(pacingAt.Sub(clock.Now()))
			if fired := clock.fireAt(pacingAt); fired != 1 {
				t.Fatalf("timers fired at the implementer's pacing turn = %d, want one", fired)
			}
			if launch := machine.View(); launch.State != supervise.StateLaunching || launch.Locator == nil || launch.WakeWaiting != nil {
				t.Fatalf("after its pacing turn the implementer is %s recording %+v with wake %+v, want it launching on its resumed process without a paced wake",
					launch.State, launch.Locator, launch.WakeWaiting)
			}
		}
		drainAt(t, runner, time.Duration(step)*time.Minute, "a retry before the role has a holder")
		if attempts, delivered := publisher.snapshot(); attempts != step || len(delivered) != 0 {
			t.Fatalf("after retry %d: %d publishes, %d delivered; want %d refused publishes", step, attempts, len(delivered), step)
>>>>>>> a76871f8eaf3900f28580fceebd7974755f2e197^2
		}
		if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
			t.Fatalf("after retry %d: hook-prompt rows left = %d, want the row still waiting", step, left)
		}
		if held := machine.Claim(); held.State != supervise.StateLaunching || held.Generation != generation {
			t.Fatalf("after retry %d: the claim is %s at generation %d, want it still launching at generation %d",
				step, held.State, held.Generation, generation)
		}
	}
	for _, step := range []struct {
		event supervise.Event
		state supervise.ClaimState
	}{
		{supervise.StreamHello{Claim: saved.Token, Generation: generation}, supervise.StateShimConnected},
		{supervise.RequestRegister{Claim: saved.Token, Generation: generation, Session: saved.Session,
			SessionFile: saved.SessionFile, PluginContract: sup.deps.PluginContract}, supervise.StateRegistered},
		{supervise.RequestReady{Claim: saved.Token, Generation: generation, Session: saved.Session}, supervise.StateReady},
	} {
		if err := machine.Handle(ctx, step.event); err != nil {
			t.Fatalf("handle %T: %v", step.event, err)
		}
		if held := machine.Claim(); held.State != step.state {
			t.Fatalf("after %T the claim is %s, want %s", step.event, held.State, step.state)
		}
	}
	publisher.setAbsent()
	drainAt(t, runner, 3*time.Minute, "the attempt after the role has a holder")

	attempts, delivered := publisher.snapshot()
	want := firedHook.Message("LEGION-208")
	if attempts != 4 || len(delivered) != 1 || delivered[0].topic != topic ||
		delivered[0].message != want || delivered[0].payload != any(want) || delivered[0].key != key {
		t.Fatalf("%d publishes delivered %+v, want the prompt delivered once to %s under key %q on the fourth", attempts, delivered, topic, key)
	}
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
		t.Fatalf("hook-prompt rows left = %d, want the row finished", left)
	}
	if posted := issueMessages(t, pool); len(posted) != 0 {
		t.Fatalf("comments on the issue = %q, want none: the prompt was delivered", posted)
	}
<<<<<<< a76871f8eaf3900f28580fceebd7974755f2e197^1
	rt := sup.deps.Runtime.(*fake.Runtime)
	if resumes := rt.CallsOf("Resume"); len(resumes) != 1 || resumes[0].Spec.Claim != saved.Token ||
		resumes[0].Spec.ResumeSessionID != saved.Session || resumes[0].Spec.ResumeSessionFile != saved.SessionFile {
		t.Fatalf("runtime resumes = %+v, want the one start of %s in saved session %s at %s",
			resumes, saved.Token, saved.Session, saved.SessionFile)
	}
	if spawns := rt.CallsOf("Spawn"); len(spawns) != 0 {
		t.Fatalf("runtime spawns = %+v, want none: the claim resumes its saved session", spawns)
=======
	resumes, spawns := rt.CallsOf("Resume"), rt.CallsOf("Spawn")
	if len(resumes) != 1 || len(spawns) != 0 || resumes[0].Spec.Claim != queued.Token ||
		resumes[0].Spec.ResumeSessionFile != queued.SessionFile || resumes[0].Spec.ResumeSessionID != queued.Session {
		t.Fatalf("runtime calls include resumes %+v and spawns %+v, want only one resume of %s's session %q from %s",
			resumes, spawns, queued.Token, queued.Session, queued.SessionFile)
>>>>>>> a76871f8eaf3900f28580fceebd7974755f2e197^2
	}
}

func undeliveredNotices(t *testing.T, pool *store.Pool, publisher *holderPublisher) []string {
	t.Helper()
	reasons := noticeReasons(t, pool, string(record.HookPromptUndeliveredNotice))
	_, delivered := publisher.snapshot()
	for _, published := range delivered {
		if notice, ok := published.payload.(record.Notice); ok && notice.Kind == record.HookPromptUndeliveredNotice {
			reasons = append(reasons, notice.Reason)
		}
	}
	return reasons
}

func TestAnUndeliveredHookPromptTellsTheIssuesArchitectOnceForEachMessage(t *testing.T) {
	t.Parallel()
	publisher := &holderPublisher{}
	runner, sup, pool := hookRunner(t, publisher)
	failedClaim(t, sup, claim.RoleImplementer)
	failedClaim(t, sup, claim.RoleTester)
	testerHook := firedHook
	testerHook.Role, testerHook.Hook, testerHook.Prompt = claim.RoleTester, "tester-loop", "Run the failing case first."
	againHook := firedHook
	againHook.Hook, againHook.Prompt = "back-again", "Start from the failing test."

	hookRowMadeAt(t, runner, pool, firedHook, time.Now())
	hookRowMadeAt(t, runner, pool, loopHook, time.Now())
	hookRowMadeAt(t, runner, pool, testerHook, time.Now())
	drainAt(t, runner, 0, "the ends of three prompts, two to the implementer and one to the tester")
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
		t.Fatalf("UNKNOWN: hook-prompt rows left = %d, want all three ended, so the notices test nothing", left)
	}
	told := undeliveredNotices(t, pool, publisher)
	if len(told) != 2 {
		t.Fatalf("the architect's hook-prompt-undelivered notices = %q, want two: one for the implementer's message and one for the tester's", told)
	}
	byRole := map[claim.Role]string{}
	for _, reason := range told {
		for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
			if strings.Contains(reason, "to the "+string(role)+" of LEGION-208") {
				byRole[role] = reason
			}
		}
	}
	requireSays(t, byRole[claim.RoleImplementer], firedHook.Hook, "the implementer's claim failed to start", "posts at")
	requireSays(t, byRole[claim.RoleTester], testerHook.Hook, "the tester's claim failed to start")
	if strings.Contains(strings.Join(told, "\n"), loopHook.Hook) {
		t.Fatalf("a notice names %s, whose prompt joined the implementer's open message: %q", loopHook.Hook, told)
	}

	hookRowMadeAt(t, runner, pool, againHook, time.Now())
	drainAt(t, runner, 70*time.Minute, "a prompt to the implementer that ends after its message's hour")
	told = undeliveredNotices(t, pool, publisher)
	if len(told) != 3 || !strings.Contains(strings.Join(told, "\n"), againHook.Hook) {
		t.Fatalf("the architect's notices = %q, want a third, for the implementer's new message, naming %s", told, againHook.Hook)
	}
}

type restartRow struct {
	name  string
	after func(t *testing.T, runner *outbox, pool *store.Pool, publisher *holderPublisher, topic string) string
}

var restartRows = []restartRow{
	{name: "a session holds the role after the restart", after: func(t *testing.T, runner *outbox, pool *store.Pool, publisher *holderPublisher, topic string) string {
		publisher.setAbsent()
		drainAt(t, runner, 2*time.Minute, "the restarted daemon's attempt once a session holds the role")
		if reached := deliveriesTo(publisher, topic); reached != 1 {
			return fmt.Sprintf("the work-back reached the role's session %d times after the restart, want once", reached)
		}
		if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
			return fmt.Sprintf("hook-prompt rows left = %d after the delivery, want the row finished", left)
		}
		if held := heldMessages(t, pool); len(held) != 0 {
			return fmt.Sprintf("the issue holds messages %+v, want none: the work-back was delivered", held)
		}
		return ""
	}},
	{name: "no session holds the role before the hour ends", after: func(t *testing.T, runner *outbox, pool *store.Pool, publisher *holderPublisher, topic string) string {
		drainAt(t, runner, 2*time.Minute, "the restarted daemon's attempt inside the hour")
		if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
			return fmt.Sprintf("hook-prompt rows left = %d inside the hour after the restart, want the row waiting", left)
		}
		drainAt(t, runner, 51*time.Minute, "the restarted daemon's attempt past the hour")
		return endedWithTheMessage(t, pool, publisher, topic)
	}},
	{name: "the daemon stays down past the hour", after: func(t *testing.T, runner *outbox, pool *store.Pool, publisher *holderPublisher, topic string) string {
		drainAt(t, runner, 51*time.Minute, "the restarted daemon's first attempt, past the hour")
		return endedWithTheMessage(t, pool, publisher, topic)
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

func endedWithTheMessage(t *testing.T, pool *store.Pool, publisher *holderPublisher, topic string) string {
	t.Helper()
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
		return fmt.Sprintf("hook-prompt rows left = %d past the hour, want the row ended undelivered", left)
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
				runner, _, pool, publisher, topic := unheldHookRunner(t)
				hookRowMadeAt(t, runner, pool, firedHook, time.Now().Add(-10*time.Minute))
				drainAt(t, runner, 0, "the first daemon's attempt, which the listener refuses")
				if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 || deliveriesTo(publisher, topic) != 0 {
					t.Fatalf("before the restart %d hook-prompt rows wait and %d deliveries were made, want the one refused work-back waiting: a daemon that ends the row at the listener's refusal leaves the restart nothing to keep",
						left, deliveriesTo(publisher, topic))
				}
				restartedPool := pool
				if empty {
					_, _, restartedPool = hookRunner(t, publisher)
				}
				restarted, _ := restartedHookRunner(t, restartedPool, publisher, &outboxDispatch{})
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
