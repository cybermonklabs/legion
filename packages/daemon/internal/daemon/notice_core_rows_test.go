package daemon

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type coreListener struct {
	fakeRoleListener
	mu       sync.Mutex
	refusals map[string]error
	failures map[string]int
	unheld   map[string]bool
	attempts []outboxPublish
	keeps    map[string][]time.Duration
}

func (l *coreListener) refuse(topic string, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.refusals == nil {
		l.refusals = map[string]error{}
	}
	l.refusals[topic] = err
}

func (l *coreListener) failFirst(topic string, n int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.failures == nil {
		l.failures = map[string]int{}
	}
	l.failures[topic] = n
}

func (l *coreListener) unhold(topic string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.unheld == nil {
		l.unheld = map[string]bool{}
	}
	l.unheld[topic] = true
}

func (l *coreListener) answer(published outboxPublish, keepFor time.Duration) (holder string, kept bool, err error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.attempts = append(l.attempts, published)
	if published.keep {
		if l.keeps == nil {
			l.keeps = map[string][]time.Duration{}
		}
		l.keeps[published.topic] = append(l.keeps[published.topic], keepFor)
	}
	if err := l.refusals[published.topic]; err != nil {
		return "", false, err
	}
	if l.failures[published.topic] > 0 {
		l.failures[published.topic]--
		return "", false, fmt.Errorf(`publish notice to %s: listener returned 503 Service Unavailable: {"error":"envoy: the message bus did not answer"}`, published.topic)
	}
	if l.unheld[published.topic] {
		if published.keep && keepFor > 0 {
			return "", true, nil
		}
		return "", false, fmt.Errorf("publish notice to %s: listener returned 404 Not Found: {\"reason\":\"unclaimed\"}: %w", published.topic, notify.ErrNoHolder)
	}
	return "ses-of-" + published.topic, false, nil
}

func (l *coreListener) Publish(_ context.Context, topic, message string, payload any, key string) (string, error) {
	holder, _, err := l.answer(outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload)}, 0)
	return holder, err
}

func (l *coreListener) PublishKeptNotice(_ context.Context, topic, message string, payload any, key string, window notify.NoticeWindow) (notify.Delivery, error) {
	holder, kept, err := l.answer(outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload), keep: true}, window.KeepFor)
	return notify.Delivery{Holder: holder, Kept: kept}, err
}

func (l *coreListener) keepsTo(topic string) []time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.keeps[topic])
}

func (l *coreListener) to(topic string) []outboxPublish {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []outboxPublish
	for _, p := range l.attempts {
		if p.topic == topic {
			out = append(out, p)
		}
	}
	return out
}

type noticeDispatch struct {
	postingDispatch
}

func (d *noticeDispatch) postsOn(issue string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.posted[issue])
}

type coreRig struct {
	t        *testing.T
	pool     *store.Pool
	records  record.Store
	sup      *supervisor
	listener *coreListener
	dispatch *noticeDispatch
	alerts   *pubsubStandin
	runner   *outbox
	logged   *syncBuffer
	clock    time.Time
}

const coreController = "ses_controller"

func newCoreRig(t *testing.T, lingers, controller bool) *coreRig {
	t.Helper()
	r := &coreRig{t: t, pool: isolatedOutboxPool(t), records: record.NewStore(), listener: &coreListener{}, dispatch: &noticeDispatch{},
		logged: &syncBuffer{}, clock: time.Now().UTC().Truncate(time.Millisecond)}
	noticeTree(t, r.pool, r.records, lingers)
	r.sup, _ = newOutboxSupervisor(t, "legion", t.TempDir())
	if controller {
		registerProjectControllerAs(t, r.pool.Config().ConnString(), "legion", coreController)
		r.listener.holds(string(claim.ControllerToken("legion")), coreController)
	}
	log := slog.New(slog.NewTextHandler(r.logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.alerts = &pubsubStandin{}
	route := alertRouteTo(t, r.logged, r.alerts)
	r.runner = &outbox{log: log, pool: r.pool, dispatchProject: "LEGION", records: r.records, notices: r.listener, supervisor: r.sup,
		dispatch: r.dispatch, alerts: route, project: "legion", now: func() time.Time { return r.clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return r.clock }}
	return r
}

func (r *coreRig) queue(issue string, payload record.OutboxPayload) int64 {
	r.t.Helper()
	var id int64
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = r.records.EnqueueID(ctx, tx, mustOutboxRow(r.t, issue, payload, r.clock))
		return err
	}); err != nil {
		r.t.Fatalf("queue the row: %v", err)
	}
	return id
}

func (r *coreRig) run() {
	r.t.Helper()
	runOnce(r.t, r.runner)
}

func (r *coreRig) after(d time.Duration) {
	r.t.Helper()
	r.clock = r.clock.Add(d)
	r.run()
}

func (r *coreRig) report(kind, topic, key string) {
	r.t.Helper()
	report := intake.NoticeReport{Kind: kind, Role: strings.TrimPrefix(topic, notify.RoleTopicPrefix), Key: key,
		At: r.clock, Report: fmt.Sprintf("%s-%s-%s", kind, topic, key)}
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := noticeReports{r: r.runner}.Apply(ctx, tx, report)
		return err
	}); err != nil {
		r.t.Fatalf("apply Envoy's %s of %s on %s: %v", kind, key, topic, err)
	}
	r.run()
}

func sessionsTakeDelivered(t *testing.T, runner *outbox, delivered []outboxPublish, at time.Time) {
	t.Helper()
	for _, p := range delivered {
		if !strings.HasPrefix(p.topic, notify.RoleTopicPrefix) {
			continue
		}
		if _, ok := record.NoticeRowOfKey(p.key); !ok {
			continue
		}
		takePublishedNotice(t, runner, p, at)
	}
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("run the outbox after the receipts: %v", err)
	}
}

func takePublishedNotice(t *testing.T, runner *outbox, p outboxPublish, at time.Time) {
	t.Helper()
	role, ok := strings.CutPrefix(p.topic, notify.RoleTopicPrefix)
	if !ok || role == "" {
		t.Fatalf("the take receipt needs a role publish, got %q", p.topic)
	}
	session := p.holder
	if session == "" {
		session = runner.supervisedClaim(claim.Token(role)).Session
	}
	report := intake.NoticeReport{Kind: intake.NoticeReportTaken, Role: role, Key: p.key, Session: session,
		At: at, Report: fmt.Sprintf("taken-%s-%s", p.topic, p.key)}
	if err := store.Transact(t.Context(), runner.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := noticeReports{r: runner}.Apply(ctx, tx, report)
		return err
	}); err != nil {
		t.Fatalf("apply Envoy's receipt of %s on %s: %v", p.key, p.topic, err)
	}
}

func deliveredBy(notices outboxNotices) []outboxPublish {
	switch p := notices.(type) {
	case *outboxPublisher:
		return p.delivered()
	case *holderPublisher:
		_, delivered := p.snapshot()
		return delivered
	case *hookPublisher:
		return p.published()
	}
	return nil
}

const noticeBound = noticeKeep + noticeLag

func noticeKinds(published []outboxPublish) []string {
	var out []string
	for _, p := range published {
		switch payload := p.payload.(type) {
		case record.Notice:
			out = append(out, string(payload.Kind))
		case record.ControllerNotice:
			out = append(out, string(payload.Kind))
		default:
			out = append(out, p.message)
		}
	}
	return out
}

func (r *coreRig) toldOnce(topic string, kind record.NoticeKind) outboxPublish {
	r.t.Helper()
	published := r.listener.to(topic)
	if len(published) != 1 || noticeKinds(published)[0] != string(kind) {
		r.t.Fatalf("published to %s: %v, want one %s notice\nlog:\n%s", topic, noticeKinds(published), kind, r.logged.String())
	}
	return published[0]
}

func (r *coreRig) untold(topic string) {
	r.t.Helper()
	if published := r.listener.to(topic); len(published) != 0 {
		r.t.Fatalf("published to %s: %v, want nothing", topic, noticeKinds(published))
	}
}

func (r *coreRig) onItsIssue(issue string, kind record.NoticeKind, row int64) {
	r.t.Helper()
	r.run()
	if posts := r.dispatch.postsOn(issue); len(posts) != 1 || !strings.Contains(posts[0], string(kind)+": ") ||
		!strings.HasSuffix(posts[0], record.MessageMarker(row)) {
		r.t.Fatalf("messages on %s %q, want row %d's %s notice written there once\nlog:\n%s", issue, posts, row, kind, r.logged.String())
	}
	requireNoFallbackAlerts(r.t, r.alerts)
	r.untold(controllerRoleTopic)
}

func (r *coreRig) notOnItsIssue(issue string) {
	r.t.Helper()
	if posts := r.dispatch.postsOn(issue); len(posts) != 0 {
		r.t.Fatalf("messages on %s %q, want none yet", issue, posts)
	}
}

var phaseFinished = record.Notice{Kind: "phase-finished", Role: claim.RoleReviewer, Phase: phase.Reviewing, Summary: "approved the head"}

func TestTheNoticeCoreDecidesEachOfTodaysPlantedRows(t *testing.T) {
	t.Parallel()
	t.Run("F1 a notice to an architect an operator suspended is written on its issue at once", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		suspendedArchitect(t, r.sup, "LEGION-1", supervise.SuspendedByOperator)
		r.listener.unhold(architectTopic(t, "LEGION-1"))
		id := r.queue("LEGION-1", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"})
		r.run()
		r.onItsIssue("LEGION-1", "pull-request-missing", id)
	})
	t.Run("F2 a later notice to the same architect is published at once", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateWorking, "ses_arch")
		topic := architectTopic(t, "LEGION-1")
		r.listener.unhold(topic)
		first := r.queue("LEGION-1", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"})
		second := r.queue("LEGION-1", phaseFinished)
		r.run()
		var keys []string
		for _, p := range r.listener.to(topic) {
			keys = append(keys, p.key)
		}
		hasRow := func(id int64) bool {
			want := record.OutboxKey(id)
			return slices.ContainsFunc(keys, func(key string) bool {
				return key == want || strings.HasPrefix(key, want+":")
			})
		}
		if !hasRow(first) || !hasRow(second) {
			t.Fatalf("published to the architect under %v, want both rows %d and %d\nlog:\n%s", keys, first, second, r.logged.String())
		}
	})
	t.Run("F3 a notice to a failed architect whose start is queued is written on its issue at Envoy's dead letter", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateFailed, "ses_arch")
		r.queueStartLater("LEGION-1")
		topic := architectTopic(t, "LEGION-1")
		r.listener.unhold(topic)
		id := r.queue("LEGION-1", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"})
		r.run()
		r.after(noticeKeep + time.Minute)
		r.notOnItsIssue("LEGION-1")
		published := r.toldOnce(topic, "pull-request-missing")
		r.report(intake.NoticeReportExpired, topic, published.key)
		r.onItsIssue("LEGION-1", "pull-request-missing", id)
	})
	t.Run("F4 a notice to a retired architect is written on its issue", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateRetired, "ses_arch")
		r.listener.unhold(architectTopic(t, "LEGION-1"))
		id := r.queue("LEGION-1", phaseFinished)
		r.run()
		r.onItsIssue("LEGION-1", "phase-finished", id)
	})
	t.Run("F5 a notice to an architect suspended with its lingering tree is written on its issue", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, true, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateSuspended, "ses_arch")
		id := r.queue("LEGION-1", phaseFinished)
		r.run()
		r.onItsIssue("LEGION-1", "phase-finished", id)
		r.untold(architectTopic(t, "LEGION-1"))
	})
	t.Run("F6 a notice on an issue the record does not hold is written on that issue", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		id := r.queue("LEGION-9", phaseFinished)
		r.run()
		r.onItsIssue("LEGION-9", "phase-finished", id)
	})
	for _, c := range []struct {
		row     string
		refusal error
	}{
		{"F7 a holder that refuses the delivery mode", notify.ErrRefusedByHolder{Holder: "ses_arch"}},
		{"F8 a forward the listener's grant denies", notify.ErrPublishDenied{Message: "nats: permissions violation"}},
		{"F9 the listener's refusal of the message itself", notify.ErrMessageRefused{Status: 413, Message: "too large"}},
	} {
		t.Run(c.row+" writes the notice on its issue in that run", func(t *testing.T) {
			t.Parallel()
			r := newCoreRig(t, false, true)
			architectClaimOn(t, r.sup, "LEGION-1", supervise.StateWorking, "ses_arch")
			r.listener.refuse(architectTopic(t, "LEGION-1"), fmt.Errorf("publish notice: %w", c.refusal))
			id := r.queue("LEGION-1", phaseFinished)
			r.run()
			r.onItsIssue("LEGION-1", "phase-finished", id)
		})
	}
	t.Run("F10 a notice whose receipt never comes is published again with no copy limit, then written on its issue", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateWorking, "ses_arch")
		topic := architectTopic(t, "LEGION-1")
		r.listener.refuse(topic, fmt.Errorf("publish notice: %w", notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_arch"}))
		id := r.queue("LEGION-1", phaseFinished)
		end := r.clock.Add(noticeBound + fault.BackoffMost + time.Minute)
		r.run()
		for r.clock.Before(end) {
			var due *time.Time
			if err := r.pool.QueryRow(t.Context(), `select min(next_at) from outbox where issue = $1 and kind = 'notice'`, "LEGION-1").Scan(&due); err != nil {
				t.Fatal(err)
			}
			if due == nil {
				break
			}
			next := due.UTC()
			if !next.After(r.clock) {
				next = r.clock.Add(time.Second)
			}
			if next.After(end) {
				next = end
			}
			r.clock = next
			r.run()
		}
		if published := r.listener.to(topic); len(published) < 5 {
			t.Fatalf("published to the architect %d times before the bound, want at least five: no copy limit\nlog:\n%s", len(published), r.logged.String())
		}
		r.onItsIssue("LEGION-1", "phase-finished", id)
	})
	t.Run("F11 a notice stored for a live holder waits for Envoy's dead letter, then is written on its issue", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateWorking, "ses_arch")
		topic := architectTopic(t, "LEGION-1")
		id := r.queue("LEGION-1", phaseFinished)
		r.run()
		published := r.toldOnce(topic, "phase-finished")
		if _, held := r.nextAt(id); !held {
			t.Fatalf("row %d finished when Envoy stored it; want it held for a take, dead letter, or bound", id)
		}
		r.after(noticeKeep + time.Minute)
		r.notOnItsIssue("LEGION-1")
		r.report(intake.NoticeReportExpired, topic, published.key)
		r.onItsIssue("LEGION-1", "phase-finished", id)
	})
	t.Run("F11 without a report, a notice stored for a live holder is written on its issue at the core's bound", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateWorking, "ses_arch")
		topic := architectTopic(t, "LEGION-1")
		id := r.queue("LEGION-1", phaseFinished)
		r.run()
		r.toldOnce(topic, "phase-finished")
		if _, held := r.nextAt(id); !held {
			t.Fatalf("row %d finished when Envoy stored it; want it held for a take, dead letter, or bound", id)
		}
		r.after(noticeKeep + time.Minute)
		r.notOnItsIssue("LEGION-1")
		r.after(noticeLag)
		r.onItsIssue("LEGION-1", "phase-finished", id)
	})
	t.Run("F12 an owner notice to a suspended owner is written on its issue in its own run", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		owner := suspendedArchitect(t, r.sup, "LEGION-2", supervise.SuspendedByOperator)
		r.listener.unhold(architectTopic(t, "LEGION-2"))
		id := r.queue("LEGION-2", record.Notice{Kind: record.CoreObligationOwnerNotice, Role: claim.RoleArchitect, Claim: owner,
			Obligation: &record.ObligationRef{Kind: "step", Subject: "LEGION-2/a", Episode: 7}, Reason: "the step's work point came"})
		r.run()
		r.onItsIssue("LEGION-2", record.CoreObligationOwnerNotice, id)
	})
	t.Run("C1 a controller notice waits for registration before it is published", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, false)
		n := record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning, Reason: "The plan is held for its owner."}
		id := r.queue("LEGION-2", n)
		r.run()
		r.after(noticeKeep + time.Minute)
		r.notOnItsIssue("LEGION-2")
		if _, owed := r.nextAt(id); !owed || len(r.listener.to(controllerRoleTopic)) != 0 {
			t.Fatalf("the unregistered controller's row %d should still be owed without a publish", id)
		}
		registerProjectControllerAs(t, r.pool.Config().ConnString(), "legion", coreController)
		r.listener.holds(legionController, coreController)
		r.after(fault.BackoffMost + time.Second)
		got := r.toldOnce(controllerRoleTopic, "held")
		if copied, ok := got.payload.(record.Notice); !ok || copied.Reason != n.Reason {
			t.Fatalf("the later controller received %+v, want the original notice %q", got, n.Reason)
		}
	})
	t.Run("C2 a controller notice the registered controller does not take is written on its issue at the core's bound", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		n := record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning, Reason: "The plan is held for its owner."}
		id := r.queue("LEGION-2", n)
		r.run()
		r.toldOnce(controllerRoleTopic, "held")
		r.after(noticeKeep + time.Minute)
		r.notOnItsIssue("LEGION-2")
		r.after(noticeLag)
		r.run()
		if posts := r.dispatch.postsOn("LEGION-2"); len(posts) != 1 || !strings.HasSuffix(posts[0], record.MessageMarker(id)) ||
			!strings.Contains(posts[0], string(n.Kind)+": "+n.Reason) {
			t.Fatalf("messages on LEGION-2 %q at the core's bound, want row %d's original notice %q once\nlog:\n%s", posts, id, n.Reason, r.logged.String())
		}
		requireNoFallbackAlerts(t, r.alerts)
	})
	t.Run("U1 a disk notice to a retired architect is written only on its issue", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateRetired, "ses_arch")
		r.listener.unhold(architectTopic(t, "LEGION-1"))
		id := r.queue("LEGION-1", record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect, Reason: "the pod holds unpushed work"})
		r.run()
		r.onItsIssue("LEGION-1", record.WorkspaceKeptNotice, id)
		var copies int
		if err := r.pool.QueryRow(context.Background(), `select count(*) from outbox where kind = 'controller_notice'`).Scan(&copies); err != nil {
			t.Fatal(err)
		}
		if copies != 0 {
			t.Fatalf("%d controller notice rows, want no copy for the controller", copies)
		}
	})
}

func suspendedArchitect(t *testing.T, sup *supervisor, issue string, by supervise.SuspendSource) claim.Token {
	t.Helper()
	token := mustClaimToken(t, issue, claim.RoleArchitect)
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: issue,
		Role: claim.RoleArchitect, State: supervise.StateSuspended, SuspendedBy: by, Session: "ses_" + strings.ToLower(issue)}, ""); err != nil {
		t.Fatalf("create the suspended architect of %s: %v", issue, err)
	}
	return token
}

func (r *coreRig) queueStartLater(issue string) {
	r.t.Helper()
	recorded := readIssue(r.t, r.pool, issue)
	start := mustOutboxRow(r.t, issue, record.SuperviseRequest{Op: "start", Tree: recorded.Tree, Role: claim.RoleArchitect,
		Generation: recorded.GenerationOf("start", claim.RoleArchitect), Task: "open the tree"}, r.clock.Add(24*time.Hour))
	enqueueOutbox(r.t, r.pool, r.records, start)
}

func (r *coreRig) nextAt(id int64) (time.Time, bool) {
	r.t.Helper()
	var next time.Time
	if err := r.pool.QueryRow(context.Background(), `select next_at from outbox where id = $1`, id).Scan(&next); err != nil {
		return time.Time{}, false
	}
	return next.UTC(), true
}

func roleRig(t *testing.T) (*outbox, *supervisor, *store.Pool, *coreListener, *time.Time) {
	t.Helper()
	listener := &coreListener{}
	runner, sup, pool := hookRunner(t, listener)
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", coreController)
	listener.holds(string(claim.ControllerToken("legion")), coreController)
	clock := time.Now().UTC().Truncate(time.Millisecond)
	runner.now = func() time.Time { return clock }
	return runner, sup, pool, listener, &clock
}

func runOnce(t *testing.T, runner *outbox) {
	t.Helper()
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the outbox: %v", err)
	}
}

func TestTheNoticeCoreDecidesTodaysRoleMessageRows(t *testing.T) {
	t.Parallel()
	t.Run("R1 a role message to a released role is kept for it and the role woken", func(t *testing.T) {
		t.Parallel()
		runner, _, pool, listener, clock := roleRig(t)
		recordedReleasedClaim(t, runner, claim.RoleImplementer)
		topic := notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer))
		listener.unhold(topic)
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", record.RoleMessage{Role: string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer)),
			Body: "the head's checks settled: ci failed"}, *clock))
		runOnce(t, runner)
		published := listener.to(topic)
		if len(published) != 1 || !published[0].keep {
			t.Fatalf("published to the released role %+v, want one publish that asks Envoy to keep it", published)
		}
		if wakes := podResumes(t, pool, "LEGION-208"); wakes != 1 {
			t.Fatalf("recorded wakes = %d, want the one the core's start took", wakes)
		}
	})
	t.Run("R2 a hook prompt no session took is written on its issue at the core's bound, and the controller gets nothing", func(t *testing.T) {
		t.Parallel()
		runner, sup, pool, listener, clock := roleRig(t)
		launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleImplementer)
		listener.unhold(notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer)))
		outputs := captureNoticeOutputs(t, runner)
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", firedHook, *clock))
		runOnce(t, runner)
		*clock = clock.Add(noticeKeep + time.Minute)
		runOnce(t, runner)
		outputs.requireCount(t, "LEGION-208", 0)
		*clock = clock.Add(noticeLag)
		runOnce(t, runner)
		runOnce(t, runner)
		if written := outputs.requireCount(t, "LEGION-208", 1); !strings.Contains(written[0], "to the implementer of LEGION-208") ||
			!strings.Contains(written[0], firedHook.Prompt) {
			t.Fatalf("messages on LEGION-208 %q at the core's bound, want the hook prompt written there once", written)
		}
		if told := listener.to(controllerRoleTopic); len(told) != 0 {
			t.Fatalf("published to the controller %+v, want nothing: no agent carries a role's message", told)
		}
	})
	for _, c := range []struct {
		row   string
		claim func(t *testing.T, sup *supervisor)
	}{
		{"R3 a conflict notice to a retired phase owner is written on its issue", func(t *testing.T, sup *supervisor) {
			if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", claim.RoleTester),
				Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleTester, Generation: 1,
				State: supervise.StateRetired, Session: "ses-tester"}, ""); err != nil {
				t.Fatalf("create the retired tester: %v", err)
			}
		}},
		{"R3 a conflict notice to a phase owner nobody holds is written on its issue at once", func(*testing.T, *supervisor) {}},
	} {
		t.Run(c.row, func(t *testing.T) {
			t.Parallel()
			listener := &coreListener{}
			runner, sup, pool, _ := conflictNoticeRunner(t, listener)
			outputs := captureNoticeOutputs(t, runner)
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", coreController)
			listener.holds(string(claim.ControllerToken("legion")), coreController)
			engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			c.claim(t, sup)
			listener.unhold(notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleTester)))
			read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
				Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
				ReadAt: time.Now().Add(-2 * time.Minute)}
			applyFact(t, pool, "github", "conflict-first", read, engine)
			read.ReadAt = read.ReadAt.Add(time.Minute)
			applyFact(t, pool, "github", "conflict-second", read, engine)
			drainAt(t, runner, 0, "the confirmed conflict's notice")
			runOnce(t, runner)
			if written := outputs.requireCount(t, "LEGION-208", 1); !strings.Contains(written[0], "to the tester of LEGION-208") ||
				!strings.Contains(written[0], "sha-1") {
				t.Fatalf("messages on LEGION-208 %q, want the conflict notice written there once", written)
			}
			if told := listener.to(controllerRoleTopic); len(told) != 0 {
				t.Fatalf("published to the controller %+v, want nothing", told)
			}
		})
	}
}
