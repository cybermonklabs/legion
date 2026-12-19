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

	"github.com/sjawhar/legion/daemon/internal/alertline"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// The engine's half of the notice core's table: each of the nineteen of today's behaviours CHECK
// planted in Cores/Notice/Faults (F1 to F12, C1 to C3, R1 to R3, U1), run through the outbox as the
// daemon runs it, against a listener that keeps a publish naming a keep time (keep_for) for the
// role's next holder, as the listener does for the daemon's own token. Each row asserts what the
// core decides for that situation; C3 is admission's half, in internal/admit.

// coreListener is the Envoy listener the rows publish to: a topic answers each publish with its
// refusal where the row set one (refuse), or its first n publishes with a failure (failFirst);
// where no session holds the topic (unhold), a publish that names a keep time is kept and every
// other is refused for no holder, as the listener refuses a keep that names no source session and
// no keep time; and every other publish is delivered to the topic's session. It records every
// publish, refused or not, and the keep time each kept publish asked for.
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

// failFirst has topic's next n publishes fail as a bus that did not answer.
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

// answer is the listener's answer to published, which asked for a keep of keepFor (0 for none).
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

func (l *coreListener) PublishKept(_ context.Context, topic, message string, payload any, key string, keepFor time.Duration) (notify.Delivery, error) {
	holder, kept, err := l.answer(outboxPublish{topic: topic, message: message, key: key, payload: unmarked(payload), keep: true}, keepFor)
	return notify.Delivery{Holder: holder, Kept: kept}, err
}

// keepsTo is the keep time each kept publish to topic asked for, in order.
func (l *coreListener) keepsTo(topic string) []time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.keeps[topic])
}

// to is every publish to topic, in order.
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

// noticeDispatch is Dispatch as the rows meet it: the messages posted and the writes into the
// project's outage item.
type noticeDispatch struct {
	postingDispatch
	outageMu sync.Mutex
	joins    []dispatch.OutageJoin
}

func (d *noticeDispatch) OutageJoin(_ context.Context, join dispatch.OutageJoin) (string, error) {
	d.outageMu.Lock()
	defer d.outageMu.Unlock()
	d.joins = append(d.joins, join)
	return "LEGION-900", nil
}

func (d *noticeDispatch) OutageEnd(context.Context, string, int64, int64) error { return nil }

func (d *noticeDispatch) outages() []dispatch.OutageJoin {
	d.outageMu.Lock()
	defer d.outageMu.Unlock()
	return slices.Clone(d.joins)
}

func (d *noticeDispatch) postsOn(issue string) []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.posted[issue])
}

// coreRig is the outbox over the notice tree (noticeTree: LEGION-1, its child LEGION-2 and the
// child's child LEGION-3), a registered controller whose session holds the controller's role live,
// the listener and Dispatch above, and a clock the row holds.
type coreRig struct {
	t        *testing.T
	pool     *store.Pool
	records  record.Store
	sup      *supervisor
	listener *coreListener
	dispatch *noticeDispatch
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
	route, err := alertline.NewRoute(context.Background(), log, "LEGION", "")
	if err != nil {
		t.Fatal(err)
	}
	r.runner = &outbox{log: log, pool: r.pool, dispatchProject: "LEGION", records: r.records, notices: r.listener, supervisor: r.sup,
		dispatch: r.dispatch, alerts: route, project: "legion", now: func() time.Time { return r.clock }}
	return r
}

func (r *coreRig) controllerTopic() string {
	return notify.RoleTopicPrefix + string(claim.ControllerToken("legion"))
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
	if err := r.runner.RunOnce(context.Background()); err != nil {
		r.t.Fatalf("run the outbox: %v", err)
	}
}

// after moves the clock by d and runs the outbox.
func (r *coreRig) after(d time.Duration) {
	r.t.Helper()
	r.clock = r.clock.Add(d)
	r.run()
}

// report applies Envoy's report of kind - its dead letter (intake.NoticeReportExpired) or its
// receipt (intake.NoticeReportTaken) - of row's notice, of the copy it kept or forwarded on topic,
// as the notice-report consumer applies one (noticeReports), and runs the outbox.
func (r *coreRig) report(kind, topic string, row int64) {
	r.t.Helper()
	report := intake.NoticeReport{Kind: kind, Role: strings.TrimPrefix(topic, notify.RoleTopicPrefix), Key: record.OutboxKey(row),
		At: r.clock, Report: fmt.Sprintf("%s-%s-%d", kind, topic, row)}
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := noticeReports{r: r.runner}.Apply(ctx, tx, report)
		return err
	}); err != nil {
		r.t.Fatalf("apply Envoy's %s of row %d on %s: %v", kind, row, topic, err)
	}
	r.run()
}

// noticeBound is the notice core's bound at each target: Envoy's keep and its longest expiry lag
// (noticeLimits), past which the core moves a notice on where no report came.
const noticeBound = noticeKeep + noticeLag

// noticeKinds is each publish's notice kind, for a failure's message.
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

// toldOnce asserts topic was published notice kind once, and answers that publish.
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

var phaseFinished = record.Notice{Kind: "phase-finished", Role: claim.RoleReviewer, Phase: phase.Reviewing, Summary: "approved the head"}

func TestTheNoticeCoreDecidesEachOfTodaysPlantedRows(t *testing.T) {
	t.Parallel()
	t.Run("F1 a notice to an architect an operator suspended goes to the controller at once", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		suspendedArchitect(t, r.sup, "LEGION-1", supervise.SuspendedByOperator)
		r.listener.unhold(architectTopic(t, "LEGION-1"))
		r.queue("LEGION-1", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"})
		r.run()
		r.toldOnce(r.controllerTopic(), "pull-request-missing")
		r.untold(architectTopic(t, "LEGION-1"))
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
		if !slices.Contains(keys, record.OutboxKey(first)) || !slices.Contains(keys, record.OutboxKey(second)) {
			t.Fatalf("published to the architect under %v, want both notices' keys, %s and %s\nlog:\n%s", keys,
				record.OutboxKey(first), record.OutboxKey(second), r.logged.String())
		}
	})
	t.Run("F3 a notice to a failed architect whose start is queued goes to the controller at Envoy's dead letter", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateFailed, "ses_arch")
		r.queueStartLater("LEGION-1")
		topic := architectTopic(t, "LEGION-1")
		r.listener.unhold(topic)
		id := r.queue("LEGION-1", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"})
		r.run()
		r.after(noticeKeep + time.Minute)
		r.untold(r.controllerTopic())
		r.report(intake.NoticeReportExpired, topic, id)
		r.toldOnce(r.controllerTopic(), "pull-request-missing")
	})
	t.Run("F4 a notice to a retired architect goes to the controller", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateRetired, "ses_arch")
		r.listener.unhold(architectTopic(t, "LEGION-1"))
		r.queue("LEGION-1", phaseFinished)
		r.run()
		r.toldOnce(r.controllerTopic(), "phase-finished")
	})
	t.Run("F5 a notice to an architect suspended with its lingering tree goes to the controller", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, true, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateSuspended, "ses_arch")
		r.queue("LEGION-1", phaseFinished)
		r.run()
		r.toldOnce(r.controllerTopic(), "phase-finished")
		r.untold(architectTopic(t, "LEGION-1"))
	})
	t.Run("F6 a notice on an issue the record does not hold goes to the controller", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		r.queue("LEGION-9", phaseFinished)
		r.run()
		r.toldOnce(r.controllerTopic(), "phase-finished")
	})
	for _, c := range []struct {
		row     string
		refusal error
	}{
		{"F7 a holder that refuses the delivery mode", notify.ErrRefusedByHolder{Holder: "ses_arch"}},
		{"F8 a forward the listener's grant denies", notify.ErrPublishDenied{Message: "nats: permissions violation"}},
		{"F9 the listener's refusal of the message itself", notify.ErrMessageRefused{Status: 413, Message: "too large"}},
	} {
		t.Run(c.row+" sends the notice to the controller in that run", func(t *testing.T) {
			t.Parallel()
			r := newCoreRig(t, false, true)
			architectClaimOn(t, r.sup, "LEGION-1", supervise.StateWorking, "ses_arch")
			r.listener.refuse(architectTopic(t, "LEGION-1"), fmt.Errorf("publish notice: %w", c.refusal))
			r.queue("LEGION-1", phaseFinished)
			r.run()
			r.toldOnce(r.controllerTopic(), "phase-finished")
		})
	}
	t.Run("F10 a notice whose receipt never comes is published again with no copy limit, then the controller", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateWorking, "ses_arch")
		topic := architectTopic(t, "LEGION-1")
		r.listener.refuse(topic, fmt.Errorf("publish notice: %w", notify.ErrNotDelivered{Reason: notify.ReasonReceiptTimeout, Holder: "ses_arch"}))
		id := r.queue("LEGION-1", phaseFinished)
		// The core moves the notice on at the first failure at or past its bound, and the row's
		// next run publishes it to the controller, one backoff later at most.
		end := r.clock.Add(noticeBound + fault.BackoffMost + time.Minute)
		r.run()
		for r.clock.Before(end) {
			next, ok := r.nextAt(id)
			if !ok {
				break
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
		r.toldOnce(r.controllerTopic(), "phase-finished")
	})
	t.Run("F11 a notice the listener keeps waits for Envoy's dead letter, then the controller", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateWorking, "ses_arch")
		topic := architectTopic(t, "LEGION-1")
		r.listener.unhold(topic)
		id := r.queue("LEGION-1", phaseFinished)
		r.run()
		r.after(noticeKeep + time.Minute)
		r.untold(r.controllerTopic())
		r.report(intake.NoticeReportExpired, topic, id)
		r.toldOnce(r.controllerTopic(), "phase-finished")
	})
	t.Run("F11 with no dead letter, a notice the listener keeps goes to the controller at the core's bound", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateWorking, "ses_arch")
		r.listener.unhold(architectTopic(t, "LEGION-1"))
		r.queue("LEGION-1", phaseFinished)
		r.run()
		r.after(noticeKeep + time.Minute)
		r.untold(r.controllerTopic())
		r.after(noticeLag)
		r.toldOnce(r.controllerTopic(), "phase-finished")
	})
	t.Run("F12 an owner notice to a suspended owner goes to the controller in its own run", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		owner := suspendedArchitect(t, r.sup, "LEGION-2", supervise.SuspendedByOperator)
		r.queue("LEGION-2", record.Notice{Kind: record.CoreObligationOwnerNotice, Role: claim.RoleArchitect, Claim: owner,
			Obligation: &record.ObligationRef{Kind: "step", Subject: "LEGION-2/a", Episode: 7}, Reason: "the step's work point came"})
		r.run()
		r.toldOnce(r.controllerTopic(), record.CoreObligationOwnerNotice)
	})
	t.Run("C1 a controller notice with no controller registered goes into the outage item", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, false)
		r.queue("LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning})
		r.run()
		if joins := r.dispatch.outages(); len(joins) != 1 {
			t.Fatalf("outage writes %+v, want the notice written into the outage item\nlog:\n%s", joins, r.logged.String())
		}
	})
	t.Run("C2 a controller notice the registered controller does not take goes into the outage item at the core's bound", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		r.listener.holds(string(claim.ControllerToken("legion")), "ses_other")
		r.queue("LEGION-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning})
		r.run()
		r.after(noticeKeep + time.Minute)
		if joins := r.dispatch.outages(); len(joins) != 0 {
			t.Fatalf("outage writes %+v before the core's bound, want none", joins)
		}
		r.after(noticeLag)
		if joins := r.dispatch.outages(); len(joins) != 1 {
			t.Fatalf("outage writes %+v at the core's bound, want the notice written into the outage item\nlog:\n%s", joins, r.logged.String())
		}
	})
	t.Run("U1 a disk notice to a retired architect is written on its issue with one alert and no controller copy", func(t *testing.T) {
		t.Parallel()
		r := newCoreRig(t, false, true)
		architectClaimOn(t, r.sup, "LEGION-1", supervise.StateRetired, "ses_arch")
		id := r.queue("LEGION-1", record.Notice{Kind: record.WorkspaceKeptNotice, Role: claim.RoleArchitect, Reason: "the pod holds unpushed work"})
		r.run()
		r.run()
		r.untold(r.controllerTopic())
		var copies int
		if err := r.pool.QueryRow(context.Background(), `select count(*) from outbox where kind = 'controller_notice'`).Scan(&copies); err != nil {
			t.Fatal(err)
		}
		if copies != 0 {
			t.Fatalf("%d controller notice rows, want no copy for the controller", copies)
		}
		if posts := r.dispatch.postsOn("LEGION-1"); len(posts) != 1 || !strings.Contains(posts[0], string(record.WorkspaceKeptNotice)) {
			t.Fatalf("messages on LEGION-1 %q, want one naming the disk notice\nlog:\n%s", posts, r.logged.String())
		}
		alertKey := fmt.Sprintf("key=outbox/%d", id)
		if lines := strings.Count(r.logged.String(), alertKey); !strings.Contains(r.logged.String(), alertline.NoRecipientMessage) || lines == 0 {
			t.Fatalf("log %q, want the alert line of the notice, keyed by its row", r.logged.String())
		}
	})
}

// suspendedArchitect creates issue's architect claim suspended by by, and answers its token.
func suspendedArchitect(t *testing.T, sup *supervisor, issue string, by supervise.SuspendSource) claim.Token {
	t.Helper()
	token := mustClaimToken(t, issue, claim.RoleArchitect)
	if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-1", Issue: issue,
		Role: claim.RoleArchitect, State: supervise.StateSuspended, SuspendedBy: by, Session: "ses_" + strings.ToLower(issue)}, ""); err != nil {
		t.Fatalf("create the suspended architect of %s: %v", issue, err)
	}
	return token
}

// queueStartLater queues a start of issue's architect that brings it work, due a day from now, so
// no run of the rig takes it.
func (r *coreRig) queueStartLater(issue string) {
	r.t.Helper()
	recorded := readIssue(r.t, r.pool, issue)
	start := mustOutboxRow(r.t, issue, record.SuperviseRequest{Op: "start", Tree: recorded.Tree, Role: claim.RoleArchitect,
		Generation: recorded.GenerationOf("start", claim.RoleArchitect), Task: "open the tree"}, r.clock.Add(24*time.Hour))
	enqueueOutbox(r.t, r.pool, r.records, start)
}

// nextAt is when row id is due, and whether the outbox still holds it.
func (r *coreRig) nextAt(id int64) (time.Time, bool) {
	r.t.Helper()
	var next time.Time
	if err := r.pool.QueryRow(context.Background(), `select next_at from outbox where id = $1`, id).Scan(&next); err != nil {
		return time.Time{}, false
	}
	return next.UTC(), true
}

// roleRig is the outbox over LEGION-208 in implementing (hookRunner) with a registered controller
// whose session holds the controller's role live, publishing to the rows' listener, on a clock the
// row holds.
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

func controllerTopic() string {
	return notify.RoleTopicPrefix + string(claim.ControllerToken("legion"))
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
	t.Run("R2 a hook prompt no session took goes to the controller at the core's bound, not onto the issue", func(t *testing.T) {
		t.Parallel()
		runner, sup, pool, listener, clock := roleRig(t)
		launchedClaim(t, sup, "LEGION-208", "LEGION-208", claim.RoleImplementer)
		listener.unhold(notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleImplementer)))
		posts := &noticeDispatch{}
		runner.dispatch = posts
		enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-208", firedHook, *clock))
		runOnce(t, runner)
		*clock = clock.Add(noticeKeep + time.Minute)
		runOnce(t, runner)
		if told := listener.to(controllerTopic()); len(told) != 0 {
			t.Fatalf("published to the controller %+v before the core's bound, want nothing", told)
		}
		*clock = clock.Add(noticeLag)
		runOnce(t, runner)
		runOnce(t, runner)
		if told := listener.to(controllerTopic()); len(told) != 1 {
			t.Fatalf("published to the controller %+v at the core's bound, want the hook prompt once", told)
		}
		if written := posts.postsOn("LEGION-208"); len(written) != 0 {
			t.Fatalf("messages on LEGION-208 %q, want none: the controller has the prompt", written)
		}
	})
	for _, c := range []struct {
		row   string
		claim func(t *testing.T, sup *supervisor)
	}{
		{"R3 a conflict notice to a retired phase owner goes to the controller", func(t *testing.T, sup *supervisor) {
			if _, _, err := sup.Create(context.Background(), supervise.Claim{Token: mustClaimToken(t, "LEGION-208", claim.RoleTester),
				Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleTester, Generation: 1,
				State: supervise.StateRetired, Session: "ses-tester"}, ""); err != nil {
				t.Fatalf("create the retired tester: %v", err)
			}
		}},
		{"R3 a conflict notice to a phase owner nobody holds goes to the controller at once", func(*testing.T, *supervisor) {}},
	} {
		t.Run(c.row, func(t *testing.T) {
			t.Parallel()
			listener := &coreListener{}
			runner, sup, pool, _ := mergeForwardRunner(t, listener, nil)
			registerProjectControllerAs(t, pool.Config().ConnString(), "legion", coreController)
			listener.holds(string(claim.ControllerToken("legion")), coreController)
			engine := workflow.New(runner.records, workflow.Config{Project: "legion", Repositories: testRepositories}, quietLogger())
			c.claim(t, sup)
			listener.unhold(notify.RoleTopicPrefix + string(mustClaimToken(t, "LEGION-208", claim.RoleTester)))
			read := intake.PullRequestMergeability{Repo: "acme/widgets", Number: 86, Base: "main", HeadSHA: "sha-1",
				Mergeable: record.MergeabilityConflicting, MergeState: record.MergeStateDirty,
				Rules: &record.BaseRules{Required: []string{"ci"}}, ReadAt: time.Now().Add(-2 * time.Minute)}
			applyFact(t, pool, "github", "conflict-first", read, engine)
			read.ReadAt = read.ReadAt.Add(time.Minute)
			applyFact(t, pool, "github", "conflict-second", read, engine)
			drainAt(t, runner, 0, "the confirmed conflict's notice")
			if told := listener.to(controllerTopic()); len(told) != 1 {
				t.Fatalf("published to the controller %+v, want the conflict notice once", told)
			}
		})
	}
}
