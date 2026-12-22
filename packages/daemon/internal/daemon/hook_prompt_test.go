package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// firedHook is the row a hook of the deployment writes when it fires on a move back: the words of
// the hook, the move, the count that fired it and every backward-move count of the issue.
var firedHook = record.HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer,
	From: phase.Reviewing, To: phase.Implementing, Count: 3,
	Counts:      map[string]int{"reviewing-implementing": 3, "testing-implementing": 1},
	PullRequest: "acme/widgets#86", Prompt: "Read the reviewer's thread before you write anything."}

// A hook prompt is the deployment's own words for the round a move back opened, and the role the
// hook named is who they were written for: the row publishes its own message — the daemon's facts
// of the firing and then the hook's words — to that role's Envoy topic, under the row's own key and
// with keep, so the listener keeps it for a role no live session holds, and the row ends there.
func TestAHookPromptReachesItsRolesOwnTopicAndEndsTheRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := &outboxPublisher{}
	runner, _, pool := hookRunner(t, publisher)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", firedHook, time.Now().Add(-time.Minute)))
	key := rowKey(t, pool, noticeRowID(t, pool))

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("drain the hook prompt: %v", err)
	}

	topic := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer))
	published := publisher.publishes()
	if len(published) != 1 || published[0].topic != topic {
		t.Fatalf("publishes = %#v, want the one hook prompt to %s", published, topic)
	}
	want := firedHook.Message("LEGION-208")
	if published[0].message != want || published[0].payload != any(want) {
		t.Fatalf("the implementer was told\n\t%q\nwant\n\t%q", published[0].message, want)
	}
	t.Logf("the implementer was told: %s", published[0].message)
	if !published[0].keep {
		t.Fatalf("the prompt was published with keep: false, want keep: the listener is its keeper for a role no live session holds")
	}
	if published[0].key != key {
		t.Fatalf("the prompt went under key %q, want its row's own, %q: a retry under it while the copy is kept stores nothing new (notify.HTTPPublisher.PublishKept)", published[0].key, key)
	}
	if left := outboxRows(t, pool); left != 0 {
		t.Fatalf("outbox rows left = %d, want the row finished", left)
	}
}

// A listener that keeps a publish naming no source session for a role no live session holds —
// every listener release before the one that refuses such a keep — answers the prompt kept,
// holding it for an hour for the role's next holder, and the row ends with that listener as the
// prompt's keeper. A listener that keeps nothing for it answers notify.ErrNoHolder, and the row
// waits for a session to hold the role instead
// (TestAHookPromptNoSessionHoldsWaitsForTheRoleInsideTheHour).
func TestAHookPromptAListenerKeepsEndsTheRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := &holderPublisher{keeps: true}
	runner, _, pool := hookRunner(t, publisher)
	topic := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer))
	publisher.setAbsent(topic)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", firedHook, time.Now().Add(-time.Minute)))

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("drain the hook prompt: %v", err)
	}

	attempts, delivered := publisher.snapshot()
	if attempts != 1 || len(delivered) != 0 || len(publisher.keptCopies()) != 1 {
		t.Fatalf("publish attempts = %d with %d delivered and %d kept, want the one attempt, kept", attempts, len(delivered), len(publisher.keptCopies()))
	}
	if left := outboxRows(t, pool); left != 0 {
		t.Fatalf("outbox rows left = %d, want the prompt finished with the listener as its keeper", left)
	}
}

// The three answers of the confirmed publish route are other failures, and keep the ordinary retry:
// a holder that did not confirm the prompt in time can take it on the next attempt, a holder that
// does not advertise the delivery mode can be replaced by another session on the role, and a
// forward the listener's own NATS grant denies goes through once an operator changes that grant.
// A role with no live holder is a wait while the hour after the row was made runs. Past that hour
// the row ends before it publishes, a failure no retry repairs, which finishes the row with a
// message on the issue (keptRoleMessageEnded, permanentRefusal, finishRefused).
func TestAHookPromptRetriesEveryFailureAndWaitsOutNoHolder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	row := mustOutboxRow(t, "LEGION-208", firedHook, time.Now())
	row.ID, row.CreatedAt = 61, time.Now()
	publisher := &outboxPublisher{}
	runner := &outbox{project: "legion", pool: isolatedOutboxPool(t), records: record.NewStore(), notices: publisher, log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	const denial = `envoy: the message bus denied the publish under this listener's own permissions: bus: NATS denied the publish to "notifications.agent.ses_t"`
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "a holder that did not confirm it", err: notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_t"}},
		{name: "a holder that does not advertise the delivery mode", err: notify.ErrRefusedByHolder{Holder: "ses_t"}},
		{name: "a forward the listener's grant denies", err: notify.ErrPublishDenied{Message: denial}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			publisher.err = fmt.Errorf("publish to the implementer's topic: %w", tc.err)
			err := runner.execute(ctx, row)
			if err == nil || !errors.Is(err, tc.err) || errors.Is(err, wait.ErrWaiting) || permanentRefusal(row, err) {
				t.Fatalf("the hook prompt answered %v = %v, want the answer as a failure, retried", tc.err, err)
			}
			t.Logf("%s: %v", tc.name, err)
		})
	}
	publisher.err = fmt.Errorf("publish to the implementer's topic: %w: no holder", notify.ErrNoHolder)
	if err := runner.execute(ctx, row); !errors.Is(err, wait.ErrWaiting) || !errors.Is(err, notify.ErrNoHolder) || permanentRefusal(row, err) {
		t.Fatalf("the hook prompt no session holds, inside the hour = %v, want a wait on the no-holder answer", err)
	}
	row.CreatedAt = time.Now().Add(-time.Hour - time.Minute)
	if err := runner.execute(ctx, row); !errors.Is(err, errKeptRoleMessagePastItsHour) || errors.Is(err, wait.ErrWaiting) || !permanentRefusal(row, err) {
		t.Fatalf("the hook prompt past its hour = %v, want a failure no retry repairs, which ends the row", err)
	}
}

// storingListener is the listener's publish route as a stream that stores a message once per
// dedupe key meets it: the first key it stores is answered 503 maybe_stored with Retry-After, as
// the route answers a forward whose acknowledgement it did not read, and any later new key is
// stored and answered 200; a repeat of a stored key is the stream's duplicate, stores nothing and
// is answered 200. stored is the set of copies the holder would read.
type storingListener struct {
	mu       sync.Mutex
	keys     []string
	stored   map[string]bool
	answered []int
}

func (l *storingListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var request listenerwire.PublishRequest
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	l.keys = append(l.keys, request.DedupeKey)
	if l.stored[request.DedupeKey] {
		l.answered = append(l.answered, http.StatusOK)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"duplicate":true}`))
		return
	}
	l.stored[request.DedupeKey] = true
	if len(l.stored) == 1 {
		l.answered = append(l.answered, http.StatusServiceUnavailable)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(listenerwire.APIError{Code: listenerwire.CodeMaybeStored,
			Error: "envoy: the message bus did not acknowledge the publish; it may have been stored"})
		return
	}
	l.answered = append(l.answered, http.StatusOK)
	w.WriteHeader(http.StatusOK)
}

// rekeyingPublisher is a daemon whose retry carries a message id of its own, the control of
// TestAHookPromptAnswered503MaybeStoredReachesItsHolderOnce: each publish goes out under the row's
// key with the attempt's number after it. Its role read is the wrapped listener's.
type rekeyingPublisher struct {
	outboxNotices
	attempts int
}

func (p *rekeyingPublisher) PublishKept(ctx context.Context, topic, message string, payload any, key string) (bool, error) {
	p.attempts++
	return p.outboxNotices.PublishKept(ctx, topic, message, payload, fmt.Sprintf("%s:attempt-%d", key, p.attempts))
}

// maybeStoredRow drives one hook-prompt row against a listener that stores its first publish and
// answers it 503 maybe_stored, through the daemon's own publisher over HTTP (notify.HTTPPublisher)
// wrapped by wrap, and answers why the holder did not receive the prompt once, or "".
func maybeStoredRow(t *testing.T, wrap func(outboxNotices) outboxNotices) string {
	t.Helper()
	listener := &storingListener{stored: map[string]bool{}}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	runner, _, pool := hookRunner(t, wrap(notify.New(server.URL, "")))
	hookRowMadeAt(t, runner, pool, firedHook, time.Now().Add(-time.Minute))
	key := rowKey(t, pool, noticeRowID(t, pool))

	drainAt(t, runner, 0, "the first publish, which the listener stores and answers 503 maybe_stored")
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
		t.Fatalf("UNKNOWN: hook-prompt rows left = %d after the 503, want the row waiting for its retry, so the retry tests nothing", left)
	}
	drainAt(t, runner, 2*time.Minute, "the retry the 503 invites")

	listener.mu.Lock()
	defer listener.mu.Unlock()
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
		return fmt.Sprintf("hook-prompt rows left = %d after the retry, want the row finished", left)
	}
	if len(listener.keys) != 2 || listener.answered[0] != http.StatusServiceUnavailable {
		return fmt.Sprintf("the listener was sent keys %q and answered %v, want two publishes, the first answered 503", listener.keys, listener.answered)
	}
	if len(listener.stored) != 1 {
		return fmt.Sprintf("the stream stored %d copies under keys %q, want one: the holder receives the work-back %d times", len(listener.stored), listener.keys, len(listener.stored))
	}
	if listener.keys[0] != key {
		return fmt.Sprintf("the publishes carried %q, want the row's own key %q", listener.keys, key)
	}
	return ""
}

// A hook prompt whose first publish the stream stored and the listener answered 503 maybe_stored
// is retried, as any failure that is not permanent is, and the retry carries the first publish's
// message id, the row's own key (record.OutboxPublishKey): the stream drops the second copy as a
// duplicate, so the holder receives the work-back once. The control is a daemon whose retry
// carries a new id: the stream stores a second copy, and the row fails.
func TestAHookPromptAnswered503MaybeStoredReachesItsHolderOnce(t *testing.T) {
	t.Parallel()
	t.Run("the retry carries the first publish's key", func(t *testing.T) {
		t.Parallel()
		if failure := maybeStoredRow(t, func(p outboxNotices) outboxNotices { return p }); failure != "" {
			t.Fatal(failure)
		}
	})
	t.Run("control: a retry under a new key", func(t *testing.T) {
		t.Parallel()
		failure := maybeStoredRow(t, func(p outboxNotices) outboxNotices { return &rekeyingPublisher{outboxNotices: p} })
		if failure == "" {
			t.Fatal("the row passed with each retry under a new key, so it does not show the retry's key keeps the holder to one copy")
		}
		t.Logf("the control fails, as it must: %s", failure)
	})
}

// A relaunch the wake pacing parks over a process the claim still records holds no row: the
// machine leaves that claim as it stands, idle on its process (supervise's waitOnMachine), and its
// live session can take a publish now, so the row's first attempt publishes. The claim is one of
// the wave TestARelaunchKeepsTheRunningProcessUntilItsTurnAndNoSweepReapsIt reads, a process on an
// earlier plugin contract whose stale-plugin relaunch waits its turn (parkedOverItsProcess). A row
// held there would hold every delivery to a live session behind that session's paced refresh. The
// negative control is parkedLaunch without its first half, the claim launching with no process:
// each row then waits for the relaunch (parkedWait) and publishes nothing.
func TestARelaunchParkedOverALiveProcessHoldsNoRow(t *testing.T) {
	t.Parallel()
	t.Run("a hook prompt", func(t *testing.T) {
		ctx := context.Background()
		publisher := &holderPublisher{}
		runner, sup, pool := hookRunner(t, publisher)
		parkedOverItsProcess(t, sup, "LEGION-208", claim.RoleImplementer)
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", firedHook, time.Now().Add(-time.Minute)))

		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("the row's first attempt: %v", err)
		}
		topic := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer))
		attempts, delivered := publisher.snapshot()
		if attempts != 1 || len(delivered) != 1 || delivered[0].topic != topic || delivered[0].message != firedHook.Message("LEGION-208") {
			t.Fatalf("the first attempt made %d publishes and delivered %+v, want the prompt delivered to %s: the relaunch waits over a live session",
				attempts, delivered, topic)
		}
		if left := outboxRows(t, pool); left != 0 {
			t.Fatalf("outbox rows left = %d, want the row finished by its first attempt", left)
		}
	})
	t.Run("an architect's notice", func(t *testing.T) {
		ctx := context.Background()
		pool := isolatedOutboxPool(t)
		records := record.NewStore()
		noticeTree(t, pool, records, false)
		sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
		parkedOverItsProcess(t, sup, "LEGION-1", claim.RoleArchitect)
		publisher := &holderPublisher{}
		row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "phase-finished", Role: claim.RoleTester, Phase: phase.Testing}, time.Now()))
		runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

		if err := runner.execute(ctx, row); err != nil {
			t.Fatalf("the notice's first attempt = %v, want it published: the relaunch waits over a live session", err)
		}
		want := architectTopic(t, "LEGION-1")
		if _, delivered := publisher.snapshot(); len(delivered) != 1 || delivered[0].topic != want || delivered[0].key != record.OutboxPublishKey(row.ID, row.CreatedAt) {
			t.Fatalf("notice publishes = %+v, want one to %s under the row's key", delivered, want)
		}
	})
	t.Run("a paced launch without a pod holds its prompt", func(t *testing.T) {
		p := parkTheWake(t, firedHook, claim.RoleImplementer)
		at := drainAt(t, p.runner, 0, "the first attempt during the paced start")
		var attempts int
		var due time.Time
		if err := p.pool.QueryRow(t.Context(), `select attempts, next_at from outbox where id = $1`, p.row.ID).Scan(&attempts, &due); err != nil {
			t.Fatalf("read the waiting row: %v", err)
		}
		want := at.Add(parkedWakeBound)
		if attempts != 1 || !due.Equal(want.Truncate(time.Microsecond)) {
			t.Fatalf("the row has %d attempts and is due at %s; want one attempt and due at %s, not at the launch's turn %s",
				attempts, due, want, p.turn)
		}
		err := p.runner.execute(t.Context(), p.row)
		if until, ok := wait.UntilAt(err); !ok || !until.Equal(want) || !wait.OnlyRoutine(err) {
			t.Fatalf("the attempt answered %v at %s; want a routine wait until %s", err, until, want)
		}
		if attempts, _ := p.publisher.snapshot(); attempts != 0 {
			t.Fatalf("a launch with no pod made %d publishes; want none", attempts)
		}
	})
}

// parkedOverItsProcess creates role's claim on issue, the root of its own tree, as the stale-plugin
// wave of TestARelaunchKeepsTheRunningProcessUntilItsTurnAndNoSweepReapsIt leaves one: idle on
// the process it records, which speaks the contract before the daemon's (liveClaim), under the
// relaunch that lane raises for it, parked in the wake pacing over that process. The pacing lets
// the relaunch's place out an hour ahead (parkedFor) and the machines' clock fires no timer the
// test does not fire (heldClock), so the relaunch waits through the whole test. It is posted as
// the daemon's pass posts an idle claim's, holding a credit of the refresh gate (StalePlugin.Credit).
func parkedOverItsProcess(t *testing.T, sup *supervisor, issue string, role claim.Role) *supervise.Machine {
	t.Helper()
	ctx := context.Background()
	// A machine takes its deps where it is built, so the clock and the pacing go in before the
	// claim is created.
	sup.deps.Clock = &heldClock{}
	sup.deps.WakePace = parkedFor(sup.deps.Clock, time.Hour)
	token := mustClaimToken(t, issue, role)
	live := liveClaim(1, token, sup.deps.PluginContract-1)
	live.Token, live.Project, live.Tree, live.Issue, live.Role, live.State = token, "legion", issue, issue, role, supervise.StateIdle
	machine, _, err := createPinnedForTest(t, sup, ctx, live, "")
	if err != nil {
		t.Fatalf("create the live %s's claim: %v", role, err)
	}
	if err := machine.Handle(ctx, supervise.StalePlugin{Claim: token, Trigger: "sweep", Credit: sup.deps.RefreshGate.Admit()}); err != nil {
		t.Fatalf("raise the stale-plugin relaunch of the %s: %v", role, err)
	}
	if held := machine.View(); held.State != supervise.StateIdle || held.Locator == nil ||
		held.WakeWaiting == nil || held.WakeWaiting.Kind != supervise.WakePluginRefresh {
		t.Fatalf("the %s is %s recording %+v with wake %+v, want it idle on its process under the stale-plugin relaunch the pacing parked",
			role, held.State, held.Locator, held.WakeWaiting)
	}
	return machine
}

// hookRunner is an outbox runner over an isolated database holding LEGION-208 in implementing,
// the phase a move back to implementing leaves it in, with the admission slot its work holds. It
// drains on the caller's goroutine (RunOnce).
func hookRunner(t *testing.T, publisher outboxNotices) (*outbox, *supervisor, *store.Pool) {
	t.Helper()
	runner, sup, pool := runnerIn(t, phase.Implementing, "in_progress", publisher, quietLogger())
	holdSlot(t, pool, "LEGION-208")
	return runner, sup, pool
}

// runnerIn is an outbox runner over an isolated database holding LEGION-208 in phase at with
// Dispatch status status, its tree admitted, and a supervisor with no claim on it yet. It
// publishes to publisher, logs to log, and drains on the caller's goroutine (RunOnce).
func runnerIn(t *testing.T, at phase.Phase, status string, publisher outboxNotices, log *slog.Logger) (*outbox, *supervisor, *store.Pool) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	runner, sup := runnerOn(t, pool, record.NewStore(), at, status, publisher, log)
	return runner, sup, pool
}

// runnerOn is runnerIn over pool and records, for a caller that writes the issue's plan at
// generation 1 first: an issue at a step of a role the deployment defines stands there only on a
// plan that names that step (seedCheckerStep), which the seed of the issue then places.
func runnerOn(t *testing.T, pool *store.Pool, records record.Store, at phase.Phase, status string, publisher outboxNotices, log *slog.Logger) (*outbox, *supervisor) {
	t.Helper()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: at, Generation: 1, Status: status, Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{
		dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: outboxTreeStore(t, pool, issue.Tree),
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), notices: publisher,
		now: time.Now, log: log,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	return runner, sup
}

// queuedClaim creates role's claim on the rig's issue, queued with its session kept.
func queuedClaim(t *testing.T, sup *supervisor, role claim.Role) *supervise.Machine {
	t.Helper()
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", role),
		Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: role, Generation: 1, ServingGeneration: 1,
		State:   supervise.StateQueued,
		Session: "ses-" + string(role), SessionFile: t.TempDir() + "/session.jsonl"}, "")
	if err != nil {
		t.Fatalf("create the queued %s's claim: %v", role, err)
	}
	if held := machine.Claim(); held.State != supervise.StateQueued {
		t.Fatalf("the %s is %s, want it queued", role, held.State)
	}
	return machine
}

// recordedQueuedClaim is queuedClaim with the claim's row in the rig's database too, as the
// store's own tests put it (store.Store.PutClaim). A daemon's supervisor writes the row of every
// claim it holds (supervisor.Create, store.Store.AdmitClaim); the rig's supervisor writes its
// claims to a store of its own (outboxClaimStore), so the row is put here, in the store the runner
// reads.
func recordedQueuedClaim(t *testing.T, runner *outbox, role claim.Role) *supervise.Machine {
	t.Helper()
	machine := queuedClaim(t, runner.supervisor, role)
	st, ok := runner.trees.(*store.Store)
	if !ok {
		t.Fatalf("the runner's trees are a %T, want the store that reads the claim's row", runner.trees)
	}
	if err := st.PutClaim(context.Background(), machine.Claim()); err != nil {
		t.Fatalf("record the queued %s's claim: %v", role, err)
	}
	return machine
}

// drainAt drains runner's outbox with its clock held ahead of the wall clock by ahead, past the
// backoff of every attempt before it, and answers the moment that clock reads through the drain.
func drainAt(t *testing.T, runner *outbox, ahead time.Duration, what string) time.Time {
	t.Helper()
	at := time.Now().Add(ahead).UTC()
	runner.now = func() time.Time { return at }
	if err := runner.RunOnce(testwait.Context(t)); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return at
}

const parkedTurn = 2 * time.Hour

type parkedWake struct {
	runner *outbox
	pool *store.Pool
	publisher *holderPublisher
	machine *supervise.Machine
	row record.OutboxRow
	turn time.Time
}

// parkTheWake starts a queued claim through ordinary wake pacing with no pod yet. The
// delivery queued next must wait for that launch; the delivery cannot start the claim.
func parkTheWake(t *testing.T, payload record.OutboxPayload, role claim.Role) *parkedWake {
	t.Helper()
	publisher := &holderPublisher{keeps: true}
	runner, sup, pool := hookRunner(t, publisher)
	clock := &heldClock{}
	sup.deps.Clock, sup.deps.WakePace = clock, parkedFor(clock, parkedTurn)
	machine := recordedQueuedClaim(t, runner, role)
	token := machine.Claim().Token
	publisher.setAbsent(notify.RoleTopicPrefix + string(token))
	if err := machine.Handle(t.Context(), supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatalf("start the queued claim: %v", err)
	}
	view := machine.View()
	if view.State != supervise.StateLaunching || view.Locator != nil || view.WakeWaiting == nil || view.WakeWaiting.Kind != supervise.WakeLaunch {
		t.Fatalf("claim %s has locator %+v and wake %+v, want a paced launch without a pod", view.State, view.Locator, view.WakeWaiting)
	}
	row := mustOutboxRow(t, "LEGION-208", payload, time.Now().Add(-time.Minute))
	enqueueOutbox(t, pool, runner.records, row)
	row.ID = noticeRowID(t, pool)
	row.CreatedAt = rowCreatedAt(t, pool, row.ID)
	return &parkedWake{runner: runner, pool: pool, publisher: publisher, machine: machine, row: row, turn: view.WakeWaiting.At.UTC()}
}
