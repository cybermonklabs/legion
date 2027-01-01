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
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

var firedHook = record.HookPrompt{Hook: "back-to-implementing", Role: claim.RoleImplementer,
	From: phase.Reviewing, To: phase.Implementing, Count: 3,
	Counts:      map[string]int{"reviewing-implementing": 3, "testing-implementing": 1},
	PullRequest: "acme/widgets#86", Prompt: "Read the reviewer's thread before you write anything."}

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

func TestAHookPromptAListenerKeepsWaitsForTheListenersReportOfThatCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, dropped string
		comments      int
	}{
		{name: "a session took it"},
		{name: "Envoy dropped it", dropped: "Envoy found no live session that holds the role after its hour ended", comments: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			publisher := &holderPublisher{keeps: true}
			runner, _, pool := hookRunner(t, publisher)
			topic := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer))
			publisher.setAbsent(topic)
			enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", firedHook, time.Now().Add(-time.Minute)))
			key := rowKey(t, pool, noticeRowID(t, pool))

			for range 2 {
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("drain the hook prompt: %v", err)
				}
			}
			attempts, delivered := publisher.snapshot()
			if attempts != 1 || len(delivered) != 0 || len(publisher.keptCopies()) != 1 {
				t.Fatalf("publish attempts = %d with %d delivered and %d kept, want the one attempt, kept", attempts, len(delivered), len(publisher.keptCopies()))
			}
			if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 1 {
				t.Fatalf("hook prompt rows left = %d, want the prompt held for the listener's report of the copy it keeps", left)
			}
			report := intake.KeptCopyEnded{Key: key, Dropped: tc.dropped, Taken: tc.dropped == ""}
			for range 2 {
				if err := runner.settleKeptCopy(ctx, report, func(string, record.OutboxKind) {}); err != nil {
					t.Fatalf("settle the listener's report: %v", err)
				}
				if err := runner.RunOnce(ctx); err != nil {
					t.Fatalf("drain the hook prompt: %v", err)
				}
			}
			if kept := publisher.keptCopies(); len(kept) != 1 {
				t.Fatalf("kept copies of the prompt = %d, want the report to end the row with no send again", len(kept))
			}
			if left := rowsOf(t, pool, record.OutboxKindHookPrompt); left != 0 {
				t.Fatalf("hook prompt rows left = %d after the listener's report, want none", left)
			}
			comments := issueMessages(t, pool)
			if len(comments) != tc.comments {
				t.Fatalf("held comments = %q, want %d", comments, tc.comments)
			}
			if tc.comments > 0 {
				requireSays(t, comments[0], "Legion hook back-to-implementing fired at 3 moves back: reviewing to implementing.",
					"Envoy kept it for the next session of the implementer and dropped it: "+tc.dropped, "No session of the implementer received its words.")
			}
		})
	}
}

func TestAHookPromptRetriesEveryFailureAndWaitsOutNoHolder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-208", firedHook, time.Now()))
	row.CreatedAt = time.Now()
	publisher := &outboxPublisher{}
	runner := &outbox{project: "legion", pool: pool, records: records, notices: publisher, log: quietLogger(), now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	const denial = `envoy: the message bus denied the publish under this listener's own permissions: bus: NATS denied the publish to "notifications.agent.ses_t"`
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "a forward that did not reach its holder", err: notify.ErrNotDelivered{Reason: notify.ReasonDeliveryFailed, Holder: "ses_t"}},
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

type rekeyingPublisher struct {
	notify.Roles
	attempts int
}

func (p *rekeyingPublisher) PublishKept(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	p.attempts++
	return p.Roles.PublishKept(ctx, topic, message, payload, fmt.Sprintf("%s:attempt-%d", key, p.attempts))
}

func maybeStoredRow(t *testing.T, wrap func(notify.Roles) notify.Roles) string {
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

func TestAHookPromptAnswered503MaybeStoredReachesItsHolderOnce(t *testing.T) {
	t.Parallel()
	t.Run("the retry carries the first publish's key", func(t *testing.T) {
		t.Parallel()
		if failure := maybeStoredRow(t, func(p notify.Roles) notify.Roles { return p }); failure != "" {
			t.Fatal(failure)
		}
	})
	t.Run("control: a retry under a new key", func(t *testing.T) {
		t.Parallel()
		failure := maybeStoredRow(t, func(p notify.Roles) notify.Roles { return &rekeyingPublisher{Roles: p} })
		if failure == "" {
			t.Fatal("the row passed with each retry under a new key, so it does not show the retry's key keeps the holder to one copy")
		}
		t.Logf("the control fails, as it must: %s", failure)
	})
}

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
}

func parkedOverItsProcess(t *testing.T, sup *supervisor, issue string, role claim.Role) *supervise.Machine {
	t.Helper()
	ctx := context.Background()
	sup.deps.Clock = &heldClock{}
	sup.deps.WakePace = parkedFor(sup.deps.Clock, time.Hour)
	token := mustClaimToken(t, issue, role)
	live := liveClaim(1, token, sup.deps.PluginContract-1)
	live.Token, live.Project, live.Tree, live.Issue, live.Role, live.State = token, "legion", issue, issue, role, supervise.StateIdle
	machine, _, err := createPinnedForTest(t, sup, ctx, live)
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

func hookRunner(t *testing.T, publisher notify.Roles) (*outbox, *supervisor, *store.Pool) {
	t.Helper()
	runner, sup, pool := runnerIn(t, phase.Implementing, "in_progress", publisher, quietLogger())
	holdSlot(t, pool, "LEGION-208")
	return runner, sup, pool
}

func waitingRunner(t *testing.T, publisher notify.Roles) (*outbox, *supervisor, *store.Pool) {
	t.Helper()
	return runnerIn(t, phase.AwaitingChildren, "in_progress", publisher, quietLogger())
}

func runnerIn(t *testing.T, at phase.Phase, status string, publisher notify.Roles, log *slog.Logger) (*outbox, *supervisor, *store.Pool) {
	t.Helper()
	pool := isolatedOutboxPool(t)
	runner, sup := runnerOn(t, pool, record.NewStore(), at, status, publisher, log)
	return runner, sup, pool
}

func runnerOn(t *testing.T, pool *store.Pool, records record.Store, at phase.Phase, status string, publisher notify.Roles, log *slog.Logger) (*outbox, *supervisor) {
	t.Helper()
	issue := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION",
		Tree: "LEGION-208", Title: "Workflow", Phase: at, Generation: 1, Status: status, Rank: "U", LastDispatchSeq: 5}
	if at == phase.AwaitingChildren {
		issue.SetChildrenWait(&record.ChildrenWait{Start: endedByTheWait.From, Task: "Continue Workflow. Issue: LEGION-208. Phase: testing.",
			Reason: endedByTheWait.Reason, Since: time.Now().UTC().Add(-time.Minute)})
	}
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

func queuedClaim(t *testing.T, sup *supervisor, role claim.Role) *supervise.Machine {
	t.Helper()
	machine, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", role),
		Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: role, Generation: 1, ServingGeneration: 1,
		State:   supervise.StateQueued,
		Session: "ses-" + string(role), SessionFile: t.TempDir() + "/session.jsonl"})
	if err != nil {
		t.Fatalf("create the queued %s's claim: %v", role, err)
	}
	if held := machine.Claim(); held.State != supervise.StateQueued {
		t.Fatalf("the %s is %s, want it queued", role, held.State)
	}
	return machine
}

func recordedQueuedClaim(t *testing.T, runner *outbox, role claim.Role) *supervise.Machine {
	t.Helper()
	machine := queuedClaim(t, runner.supervisor, role)
	st, ok := runner.trees.(*store.Store)
	if !ok {
		t.Fatalf("the runner's trees are a %T, want the store that reads the claim's row", runner.trees)
	}
	if _, err := st.PutClaim(context.Background(), machine.Claim()); err != nil {
		t.Fatalf("record the queued %s's claim: %v", role, err)
	}
	return machine
}

func drainAt(t *testing.T, runner *outbox, ahead time.Duration, what string) time.Time {
	t.Helper()
	at := time.Now().Add(ahead).UTC()
	runner.now = func() time.Time { return at }
	if err := runner.RunOnce(testwait.Context(t)); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
	return at
}
