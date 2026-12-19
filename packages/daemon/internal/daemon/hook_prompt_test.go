package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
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
// with keep, so the listener keeps it for a role no live session holds. Restated for the notice
// core: before it, the row ended at the publish, with no claim of the role at all; under the core a
// role with no claim and no start queued has no holder, so the role here holds a claim, and the row
// ends at Envoy's receipt that a session of the role took the prompt.
func TestAHookPromptReachesItsRolesOwnTopicAndEndsTheRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := &outboxPublisher{}
	runner, sup, pool := hookRunner(t, publisher)
	startedClaim(t, sup, claim.RoleImplementer)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", firedHook, time.Now().Add(-time.Minute)))
	row := noticeRowID(t, pool)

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
	if want := record.OutboxKey(row); published[0].key != want {
		t.Fatalf("the prompt went under key %q, want its row's own, %q: a retry under it while the copy is kept stores nothing new (notify.HTTPPublisher.PublishKept)", published[0].key, want)
	}
	sessionsTakeDelivered(t, runner, publisher.delivered(), time.Now())
	if left := outboxRows(t, pool); left != 0 {
		t.Fatalf("outbox rows left after Envoy's receipt = %d, want the row finished", left)
	}
}

// A listener that keeps a publish for a role no live session holds answers the prompt kept,
// holding it for the role's next holder. Restated for the notice core: before it, the row ended
// there with that listener as the prompt's keeper, and with no claim of the role at all. Under the
// core the role holds a claim (a role with none and no start queued has no holder), and the row
// stands until Envoy's receipt that the role's next session took the kept copy, or its dead letter.
func TestAHookPromptAListenerKeepsEndsTheRow(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := &holderPublisher{keeps: true}
	runner, sup, pool := hookRunner(t, publisher)
	startedClaim(t, sup, claim.RoleImplementer)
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
	if left := outboxRows(t, pool); left != 1 {
		t.Fatalf("outbox rows left = %d, want the prompt held for Envoy's receipt of the kept copy", left)
	}
	sessionsTakeDelivered(t, runner, publisher.keptCopies(), time.Now())
	if left := outboxRows(t, pool); left != 0 {
		t.Fatalf("outbox rows left after Envoy's receipt = %d, want the prompt finished", left)
	}
}

// A role whose pod was released holds its session still, and its pod is one wake away. Restated
// for the notice core (CHECK's planted row R1): before it, the row woke the pod and waited on its
// backoff, publishing nothing until the resume had launched. Under the core a released claim is
// one Legion can start, so the row's first attempt publishes the prompt kept, once, and starts the
// role, which the wake does; the row waits for Envoy's receipt
// (TestAHookPromptForAReleasedPodIsKeptForItsWokenSession).
func TestAHookPromptForAReleasedPodWakesItAndWaits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	publisher := &outboxPublisher{}
	runner, _, pool := hookRunner(t, publisher)
	implementer := recordedReleasedClaim(t, runner, claim.RoleImplementer)
	enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", firedHook, time.Now().Add(-time.Minute)))

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("drain the hook prompt: %v", err)
	}

	if published := publisher.publishes(); len(published) != 1 || !published[0].keep {
		t.Fatalf("publishes = %#v, want the one prompt, published kept for the woken session", published)
	}
	if left := outboxRows(t, pool); left != 1 {
		t.Fatalf("outbox rows left = %d, want the prompt held for Envoy's receipt", left)
	}
	if held := implementer.Claim(); held.Released() {
		t.Fatalf("the implementer is %s by %s, want the core's start to have woken it", held.State, held.SuspendedBy)
	}
	if wakes := podResumes(t, pool, "LEGION-208"); wakes != 1 {
		t.Fatalf("recorded wakes = %d, want the one this row took", wakes)
	}
}

// A released role's woken session claims its role only after the core has published: the prompt
// is published with keep, so the listener keeps it for the role's next holder, which that woken
// session is, and the pod is woken once. Published with keep: false, the prompt would meet the
// no-holder answer and be kept nowhere, which is how a woken role lost it. Restated for the notice
// core: the first attempt publishes and wakes together (R1), and the row ends at Envoy's receipt
// that the woken session took the kept copy (keptAcrossTheWake).
func TestAHookPromptForAReleasedPodIsKeptForItsWokenSession(t *testing.T) {
	t.Parallel()
	keptAcrossTheWake(t, firedHook, claim.RoleImplementer, firedHook.Message("LEGION-208"))
}

// A released role's resume can wait for its turn in the wake pacing, which over a wave is more
// than an hour away, and meanwhile the claim reads launching with no process (supervise's
// waitOnMachine). Restated for the notice core: before it, the row published nothing while the wake
// waited and published once the turn had launched the resume. Under the core the first attempt
// publishes the prompt kept, once, whatever the park, and the row waits for Envoy's receipt as a
// routine wait, publishing nothing more. A park longer than the core's bound outlasts the keep, so
// the core writes the prompt on its issue at the bound; the wake still launches at its turn
// (keptAfterTheParkedWake).
func TestAHookPromptWaitsOutTheParkedWakeOfItsReleasedPod(t *testing.T) {
	t.Parallel()
	keptAfterTheParkedWake(t, firedHook, claim.RoleImplementer, firedHook.Message("LEGION-208"))
}

// The turn a parked resume waits for lives in the machine's memory alone, and an operator's
// resume ends the park long before it: the request drops the waiting wake and launches at once
// (supervise's dropWakeFor). Restated for the notice core: the prompt was published kept at the
// first attempt, the attempt at the bound publishes nothing more, and Envoy hands the launched
// session the kept copy, whose receipt ends the row (keptAfterAnOperatorsResume).
func TestAHookPromptFollowsAnOperatorsResumeOfItsParkedWakeWithinTheBound(t *testing.T) {
	t.Parallel()
	keptAfterAnOperatorsResume(t, firedHook, claim.RoleImplementer, firedHook.Message("LEGION-208"))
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

// forgettingPublisher is a daemon that reads a 503 maybe_stored as a plain failure and publishes
// again under a message id of its own, the control of
// TestAHookPromptAnswered503MaybeStoredReachesItsHolderOnce: each publish goes out under the row's
// key with the attempt's number after it, and an answer that may have been stored
// (notify.ErrAnswerLost) comes back as a plain error. Its role read is the wrapped listener's.
type forgettingPublisher struct {
	outboxNotices
	attempts int
}

func (p *forgettingPublisher) PublishKept(ctx context.Context, topic, message string, payload any, key string, keepFor time.Duration) (notify.Delivery, error) {
	p.attempts++
	delivery, err := p.outboxNotices.PublishKept(ctx, topic, message, payload, fmt.Sprintf("%s:attempt-%d", key, p.attempts), keepFor)
	if errors.Is(err, notify.ErrAnswerLost) {
		return delivery, errors.New("the listener's answer did not say whether it stored the publish")
	}
	return delivery, err
}

// maybeStoredRow drives one hook-prompt row, to the implementer's running claim, against a
// listener that stores its first publish and answers it 503 maybe_stored, through the daemon's own
// publisher over HTTP (notify.HTTPPublisher) wrapped by wrap, and answers why the holder did not
// receive the prompt once, or "".
func maybeStoredRow(t *testing.T, wrap func(outboxNotices) outboxNotices) string {
	t.Helper()
	listener := &storingListener{stored: map[string]bool{}}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	runner, sup, pool := hookRunner(t, wrap(notify.New(server.URL, "")))
	startedClaim(t, sup, claim.RoleImplementer)
	hookRowMadeAt(t, runner, pool, firedHook, time.Now().Add(-time.Minute))
	id := noticeRowID(t, pool)

	drainAt(t, runner, 0, "the first publish, which the listener stores and answers 503 maybe_stored")
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
		t.Fatalf("UNKNOWN: hook-prompt rows left = %d after the 503, want the row standing, so the attempt after it tests nothing", left)
	}
	drainAt(t, runner, 2*time.Minute, "the row's attempt after the 503")

	listener.mu.Lock()
	keys, answered, stored := append([]string(nil), listener.keys...), append([]int(nil), listener.answered...), len(listener.stored)
	listener.mu.Unlock()
	if len(keys) == 0 || answered[0] != http.StatusServiceUnavailable {
		return fmt.Sprintf("the listener was sent keys %q and answered %v, want the first publish answered 503", keys, answered)
	}
	if stored != 1 {
		return fmt.Sprintf("the stream stored %d copies under keys %q, want one: the holder receives the work-back %d times", stored, keys, stored)
	}
	if len(keys) != 1 || keys[0] != record.OutboxKey(id) {
		return fmt.Sprintf("the publishes carried %q, want the one under the row's own key %q: the core waits for Envoy's keep rather than publish again", keys, record.OutboxKey(id))
	}
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
		return fmt.Sprintf("hook-prompt rows left = %d before Envoy's receipt, want the row held for it", left)
	}
	topic := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer))
	sessionsTakeDelivered(t, runner, []outboxPublish{{topic: topic, key: keys[0]}}, runner.now())
	if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
		return fmt.Sprintf("hook-prompt rows left = %d after Envoy's receipt, want the row finished", left)
	}
	return ""
}

// A hook prompt whose first publish the stream stored and the listener answered 503 maybe_stored
// reaches its holder once. Restated for the notice core (rule 3 of the notice-delivery model,
// cybermonklabs/legion#10368): before it, the row retried the publish under its own key, and the
// stream dropped the second copy as a duplicate. Under the core the listener may have kept the
// copy, so the core waits for Envoy's keep — its receipt, or its dead letter — and publishes
// nothing more; Envoy's receipt of the one copy ends the row. The control is a daemon that reads
// the 503 as a plain failure and publishes again under a new id: the stream stores a second copy,
// and the row fails.
func TestAHookPromptAnswered503MaybeStoredReachesItsHolderOnce(t *testing.T) {
	t.Parallel()
	t.Run("the core waits for Envoy's keep", func(t *testing.T) {
		t.Parallel()
		if failure := maybeStoredRow(t, func(p outboxNotices) outboxNotices { return p }); failure != "" {
			t.Fatal(failure)
		}
	})
	t.Run("control: a daemon that publishes again under a new key", func(t *testing.T) {
		t.Parallel()
		failure := maybeStoredRow(t, func(p outboxNotices) outboxNotices { return &forgettingPublisher{outboxNotices: p} })
		if failure == "" {
			t.Fatal("the row passed with each publish under a new key after a plain failure, so it does not show the wait for Envoy's keep holds the holder to one copy")
		}
		t.Logf("the control fails, as it must: %s", failure)
	})
}

// A relaunch the wake pacing parks over a process the claim still records holds no row: the
// machine leaves that claim as it stands, idle on its process (supervise's waitOnMachine), and its
// live session can take a publish now, so the row's first attempt publishes. The claim is one of
// the wave TestARelaunchKeepsTheRunningProcessUntilItsTurnAndNoSweepReapsIt reads, a process on an
// earlier plugin contract whose stale-plugin relaunch waits its turn (parkedOverItsProcess).
// Restated for the notice core: before it, the row ended at its first attempt's publish; under the
// core it ends at Envoy's receipt that the live session took it.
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
		sessionsTakeDelivered(t, runner, delivered, time.Now())
		if left := outboxRows(t, pool); left != 0 {
			t.Fatalf("outbox rows left after Envoy's receipt = %d, want the row finished", left)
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
		runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
			now: time.Now, alerts: noTopicAlerts(t, quietLogger()), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}

		if err := runner.execute(ctx, row); !errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the notice's first attempt = %v, want it published and waiting for Envoy's receipt: the relaunch waits over a live session", err)
		}
		want := architectTopic(t, "LEGION-1")
		if _, delivered := publisher.snapshot(); len(delivered) != 1 || delivered[0].topic != want || delivered[0].key != record.OutboxKey(row.ID) {
			t.Fatalf("notice publishes = %+v, want one to %s under the row's key", delivered, want)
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
	machine, _, err := sup.Create(ctx, live, "")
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
// plan that names that step (seedCheckerStep), which the seed of the issue then places. The runner
// holds the workflow engine as the daemon builds it over the rig's pod tables (engineConfig), which
// the notice core's start of a released role for a role message takes its wake through
// (roleMessageWake).
func runnerOn(t *testing.T, pool *store.Pool, records record.Store, at phase.Phase, status string, publisher outboxNotices, log *slog.Logger) (*outbox, *supervisor) {
	t.Helper()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: at, Generation: 1, Status: status, Rank: "U", LastDispatchSeq: 5}
	putOutboxIssue(t, pool, records, issue)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	trees := outboxTreeStore(t, pool, issue.Tree)
	tables, err := trees.PodRecordsOf("LEGION")
	if err != nil {
		t.Fatalf("read the pod tables: %v", err)
	}
	runner := &outbox{
		dispatchProject: "LEGION", pool: pool, records: records, supervisor: sup, trees: trees,
		tokens: outboxTokens{}, project: "legion", stateDir: t.TempDir(), notices: publisher,
		now: time.Now, log: log, alerts: noTopicAlerts(t, log),
		engine:        workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Pods: tables, Clock: time.Now}, log, workflowtest.Core),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now,
	}
	return runner, sup
}

// noTopicAlerts is LEGION's alert route with no topic, logging to log: each alert is its alert
// line (alertline.NoRecipientMessage), as a deployment that names no alert topic writes it. The
// notice core gives every notice it writes on its issue one alert, so a runner that can reach that
// move needs a route.
func noTopicAlerts(t *testing.T, log *slog.Logger) *alertline.Route {
	t.Helper()
	route, err := alertline.NewRoute(context.Background(), log, "LEGION", "")
	if err != nil {
		t.Fatalf("make the alert route: %v", err)
	}
	return route
}

// releasedClaim creates role's claim on LEGION-208 as an idle release left it: suspended with the
// source `released`, its session intact, and nothing but a wake to bring its pod back.
func releasedClaim(t *testing.T, sup *supervisor, role claim.Role) *supervise.Machine {
	t.Helper()
	machine, _, err := sup.Create(context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", role),
		Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: role, Generation: 1, ServingGeneration: 1,
		State: supervise.StateSuspended, SuspendedBy: supervise.SuspendedByReleased,
		Session: "ses-" + string(role), SessionFile: t.TempDir() + "/session.jsonl"}, "")
	if err != nil {
		t.Fatalf("create the released %s's claim: %v", role, err)
	}
	if held := machine.Claim(); !held.Released() {
		t.Fatalf("the %s is %s by %s, want it released", role, held.State, held.SuspendedBy)
	}
	return machine
}

// recordedReleasedClaim is releasedClaim with the claim's row in the rig's database too, suspended
// with the source `released`, as the store's own tests put it (store.Store.PutClaim). A daemon's
// supervisor writes the row of every claim it holds (supervisor.Create, store.Store.AdmitClaim),
// and a delivery wake takes nothing for a claim the record holds no row of
// (store.Store.TakeDeliveryWake). The rig's supervisor writes its claims to a store of its own
// (outboxClaimStore), so the row is put here, in the store the runner reads.
func recordedReleasedClaim(t *testing.T, runner *outbox, role claim.Role) *supervise.Machine {
	t.Helper()
	machine := releasedClaim(t, runner.supervisor, role)
	st, ok := runner.trees.(*store.Store)
	if !ok {
		t.Fatalf("the runner's trees are a %T, want the store the delivery wake reads the claim's row from", runner.trees)
	}
	if err := st.PutClaim(context.Background(), machine.Claim()); err != nil {
		t.Fatalf("record the released %s's claim: %v", role, err)
	}
	return machine
}

// keptAcrossTheWake drives one row for role's released claim on LEGION-208 against a listener that
// keeps a kept publish for the role's next holder (holderPublisher with keeps), as the listener of
// cybermonklabs/legion#4079 answers a released role whose woken session has not claimed it yet.
//
// Restated for the notice core (CHECK's planted row R1): before it, the first attempt woke the pod
// and published nothing, and the next attempt published with keep and ended the row. Under the core
// a released claim is one Legion can start, so the first attempt publishes message kept, once, and
// starts the role, which the wake does; the row then waits, as a routine wait to the core's bound,
// for Envoy's receipt that the woken session took the copy, and an attempt before it publishes
// nothing more. The receipt ends the row (keptOnce).
func keptAcrossTheWake(t *testing.T, payload record.OutboxPayload, role claim.Role, message string) {
	t.Helper()
	ctx := context.Background()
	publisher := &holderPublisher{keeps: true}
	runner, _, pool := hookRunner(t, publisher)
	topic := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", role))
	publisher.setAbsent(topic)
	machine := recordedReleasedClaim(t, runner, role)
	row := mustOutboxRow(t, "LEGION-208", payload, time.Now().Add(-time.Minute))
	enqueueOutbox(t, pool, runner.records, row)
	row.ID = noticeRowID(t, pool)

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("the row's first attempt: %v", err)
	}
	if held := machine.Claim(); held.Released() {
		t.Fatalf("the %s is %s by %s after the first attempt, want the core's start to have woken it", role, held.State, held.SuspendedBy)
	}
	// The row's next attempt, past its backoff: the core holds the copy Envoy keeps, so nothing more
	// is published, and the row waits for Envoy's receipt.
	runner.now = func() time.Time { return time.Now().Add(time.Minute) }
	heldForTheReceipt(t, runner, row)
	keptOnce(t, runner, publisher, pool, role, row.ID, topic, message, "the first attempt")
}

// heldForTheReceipt runs row's executor once more under a lease of its own and fails the test
// unless it answers the routine wait the core makes for Envoy's receipt or dead letter
// (routineWait): settle warns at every attempt from the seventh of a wait that is not routine,
// about once a minute over a keep of an hour.
func heldForTheReceipt(t *testing.T, runner *outbox, row record.OutboxRow) {
	t.Helper()
	row.LeaseToken = leaseOutboxRow(t, runner.pool, row.ID)
	waited := runner.execute(context.Background(), row)
	if !errors.Is(waited, wait.ErrWaiting) || !routineWait(waited) || !strings.Contains(waited.Error(), "Envoy's dead letter or receipt") {
		t.Fatalf("the row's attempt before Envoy's receipt answers %v, want the routine wait for that receipt", waited)
	}
}

const (
	// parkedTurn is how far ahead the wake pacing of parkTheWake gives every wake its turn.
	parkedTurn = 2 * time.Hour
	// parkFound is how far ahead of the wall clock the runner's clock reads at the row's attempt
	// after the first: past the backoff the first attempt set, which is never above 64 s
	// (fault.Backoff).
	parkFound = 2 * time.Minute
)

// parkedWake is one row for a released claim on LEGION-208 whose resume the wake pacing parked,
// as parkTheWake leaves it: the runner, its database and the listener of keptAcrossTheWake, the
// claim's machine and the clock its timers wait on, the row as it was queued under its id, the
// role's topic, and the wake's turn.
type parkedWake struct {
	t         *testing.T
	runner    *outbox
	pool      *store.Pool
	publisher *holderPublisher
	machine   *supervise.Machine
	clock     *heldClock
	row       record.OutboxRow
	topic     string
	turn      time.Time
}

// parkTheWake queues one row for role's released claim on LEGION-208 and runs its first attempt,
// against the listener keptAcrossTheWake meets. The pacing lets the first wake's place out
// parkedTurn ahead (parkedFor) and the machines' clock fires a timer only when the test fires it
// (heldClock), so the resume the core's start makes waits, its claim launching with no process and
// its view naming the waiting launch.
//
// Restated for the notice core: before it, the attempts up to the park published nothing, since a
// kept copy's hour runs from its publish. Under the core the first attempt publishes the message
// kept, once, whatever the start's park (R1): Envoy keeps it for the role's next session, and a
// keep that ends before the pod comes back is Envoy's dead letter, which moves the notice on to its
// issue. The row's next attempt, parkFound on, publishes nothing more.
func parkTheWake(t *testing.T, payload record.OutboxPayload, role claim.Role) *parkedWake {
	t.Helper()
	publisher := &holderPublisher{keeps: true}
	runner, sup, pool := hookRunner(t, publisher)
	// A machine takes its deps where it is built, so the clock and the pacing go in before the
	// claim is created.
	clock := &heldClock{}
	sup.deps.Clock = clock
	sup.deps.WakePace = parkedFor(clock, parkedTurn)
	topic := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", role))
	publisher.setAbsent(topic)
	machine := recordedReleasedClaim(t, runner, role)
	row := mustOutboxRow(t, "LEGION-208", payload, time.Now().Add(-time.Minute))
	enqueueOutbox(t, pool, runner.records, row)
	row.ID = noticeRowID(t, pool)
	p := &parkedWake{t: t, runner: runner, pool: pool, publisher: publisher, machine: machine, clock: clock, row: row, topic: topic}

	drainAt(t, runner, 0, "the row's first attempt")
	held := machine.View()
	if held.State != supervise.StateLaunching || held.Locator != nil ||
		held.WakeWaiting == nil || held.WakeWaiting.Kind != supervise.WakeLaunch {
		t.Fatalf("the %s is %s recording %+v with wake %+v after the first attempt, want it launching with no process under the resume the pacing parked",
			role, held.State, held.Locator, held.WakeWaiting)
	}
	p.turn = held.WakeWaiting.At.UTC()
	if attempts, _ := publisher.snapshot(); attempts != 1 || len(publisher.keptCopies()) != 1 {
		t.Fatalf("the first attempt made %d publishes and Envoy keeps %d, want the one publish, kept for the role's next session", attempts, len(publisher.keptCopies()))
	}
	drainAt(t, runner, parkFound, "the row's next attempt")
	if attempts, _ := publisher.snapshot(); attempts != 1 {
		t.Fatalf("the attempts while the wake is parked made %d publishes, want the first attempt's one: the core holds the kept copy", attempts)
	}
	return p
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

// keptAfterTheParkedWake drives one row for role's released claim on LEGION-208 through a resume
// the wake pacing parks (parkTheWake) for parkedTurn, which is longer than the core's bound.
// Restated for the notice core: before it, the row waited for the parked launch as a routine wait to
// parkedWakeBound and published once the resume launched. Under the core the copy Envoy keeps was
// published at the first attempt with the time left to the core's bound as its keep; the row waits
// for Envoy's receipt through the park, as a routine wait, and publishes nothing more. No session
// takes the copy by the bound, so the core moves the message on: it is written on its issue with
// message's words, once, and nothing is published again. The wake still runs at its turn and the
// resume launches; the woken session reads its task, and the message it missed stands on the issue.
func keptAfterTheParkedWake(t *testing.T, payload record.OutboxPayload, role claim.Role, message string) {
	t.Helper()
	p := parkTheWake(t, payload, role)
	heldForTheReceipt(t, p.runner, p.row)
	drainAt(p.t, p.runner, parkFound+parkedWakeBound+time.Minute, "the row's attempt inside the core's bound")
	if left := outboxRows(t, p.pool); left != 1 {
		t.Fatalf("outbox rows inside the core's bound = %d, want the row held for Envoy's receipt", left)
	}
	drainAt(p.t, p.runner, parkedTurn+time.Minute, "an attempt past the core's bound and the wake's turn")
	if attempts, _ := p.publisher.snapshot(); attempts != 1 {
		t.Fatalf("the attempts while the wake waits made %d publishes, want the first attempt's one: the core holds the kept copy", attempts)
	}
	if posts := messagePostRows(t, p.pool); posts != 1 {
		t.Fatalf("%d messages queued for the issue past the core's bound, want the message written there once", posts)
	}
	if bodies := issueMessages(t, p.pool); len(bodies) != 1 || !strings.Contains(bodies[0], string(role)) {
		t.Fatalf("messages on the issue = %q, want one naming the %s", bodies, role)
	}
	// The wake's turn, the one timer armed for the moment the pacing gave: the resume launches.
	if fired := p.clock.fireAt(p.turn); fired != 1 {
		t.Fatalf("fired %d timers for the wake's turn, want the one the pacing armed", fired)
	}
	if held := p.machine.View(); held.WakeWaiting != nil || held.Locator == nil {
		t.Fatalf("the %s is %s recording %+v with wake %+v after the wake's turn, want the resume launched", role, held.State, held.Locator, held.WakeWaiting)
	}
	if attempts, _ := p.publisher.snapshot(); attempts != 1 {
		t.Fatalf("%d publishes after the resume, want the first attempt's one", attempts)
	}
}

// keptAfterAnOperatorsResume drives one row for role's released claim on LEGION-208 to the park
// the wake pacing makes of its resume (parkTheWake), and then resumes the claim as an operator does
// through the API's resume route (supervise.RequestResume): the request drops the waiting wake and
// launches at once (supervise's dropWakeFor), the pacing's timer never fired. Restated for the
// notice core: before it, the row's attempt at the bound published the message; under the core the
// first attempt published it kept, the attempt at the bound publishes nothing more, and Envoy hands
// the launched session the kept copy, whose receipt ends the row (keptOnce).
func keptAfterAnOperatorsResume(t *testing.T, payload record.OutboxPayload, role claim.Role, message string) {
	t.Helper()
	p := parkTheWake(t, payload, role)
	if err := p.machine.Handle(context.Background(), supervise.RequestResume{Claim: mustClaimToken(t, "LEGION-208", role), By: supervise.SuspendedByOperator}); err != nil {
		t.Fatalf("the operator's resume of the parked %s: %v", role, err)
	}
	if held := p.machine.View(); held.WakeWaiting != nil || held.Locator == nil {
		t.Fatalf("the %s is %s recording %+v with wake %+v after the operator's resume, want the resume launched at once", role, held.State, held.Locator, held.WakeWaiting)
	}
	drainAt(p.t, p.runner, parkFound+parkedWakeBound, "the row's attempt at the bound")
	keptOnce(t, p.runner, p.publisher, p.pool, role, p.row.ID, p.topic, message, "the first attempt")
}

// keptOnce is the end every driver checks, which what names in a failure: one publish, kept rather
// than delivered, of message to topic with keep and under the key of row, the row's own; the row
// standing until Envoy hands the role's session the kept copy, and ended by that session's receipt;
// and the one resume of role's pod, the start the row's first attempt made.
func keptOnce(t *testing.T, runner *outbox, publisher *holderPublisher, pool *store.Pool, role claim.Role, row int64, topic, message, what string) {
	t.Helper()
	attempts, delivered := publisher.snapshot()
	kept := publisher.keptCopies()
	if attempts != 1 || len(delivered) != 0 || len(kept) != 1 {
		t.Fatalf("%s made %d publishes, %d delivered and %d kept, want the one publish, kept for the role's next holder: a keep: false publish meets the no-holder answer and the message is kept nowhere",
			what, attempts, len(delivered), len(kept))
	}
	if kept[0].topic != topic || !kept[0].keep || kept[0].message != message || kept[0].payload != any(message) {
		t.Fatalf("the listener keeps %#v, want the message to %s, published with keep:\n\t%q", kept[0], topic, message)
	}
	if want := record.OutboxKey(row); kept[0].key != want {
		t.Fatalf("the message went under key %q, want its row's own, %q, which a retry of the row repeats", kept[0].key, want)
	}
	if left := outboxRows(t, pool); left != 1 {
		t.Fatalf("outbox rows left before Envoy's receipt = %d, want the row held for it", left)
	}
	// Envoy hands the role's session the kept copy, and that session's receipt follows.
	publisher.setAbsent()
	sessionsTakeDelivered(t, runner, kept, runner.now())
	if left := outboxRows(t, pool); left != 0 {
		t.Fatalf("outbox rows left after Envoy's receipt = %d, want the row ended", left)
	}
	if resumes := podResumes(t, pool, "LEGION-208"); resumes != 1 {
		t.Fatalf("recorded resumes of the %s = %d, want the one start the row's first attempt made", role, resumes)
	}
}
