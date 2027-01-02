package daemon

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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

func architectClaimOn(t *testing.T, sup *supervisor, issue string, state supervise.ClaimState, session string) {
	t.Helper()
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: mustClaimToken(t, issue, claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: issue, Role: claim.RoleArchitect, State: state, Session: session,
	}); err != nil {
		t.Fatalf("create the architect claim of %s: %v", issue, err)
	}
}

func queuedNotices(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), "select issue, payload::text from outbox where kind = 'notice' order by id")
	if err != nil {
		t.Fatalf("read notice rows: %v", err)
	}
	defer rows.Close()
	got := []string{}
	for rows.Next() {
		var issue, payload string
		if err := rows.Scan(&issue, &payload); err != nil {
			t.Fatalf("scan notice row: %v", err)
		}
		got = append(got, issue+" "+payload)
	}
	return got
}

func undeliveredTo(holder string) error {
	return fmt.Errorf(`publish notice: listener returned 504 Gateway Timeout: {"reason":%q,"holder":%q}: %w`, notify.ReasonDeliveryFailed, holder,
		notify.ErrNotDelivered{Reason: notify.ReasonDeliveryFailed, Holder: holder})
}

func noticeRowID(t *testing.T, pool *store.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), "select id from outbox where "+notStateRows).Scan(&id); err != nil {
		t.Fatalf("read the notice row: %v", err)
	}
	return id
}

func TestANoticeTheListenerCouldNotForwardAtAllIsRetriedWithoutACap(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	clock := time.Now()
	publisher := &outboxPublisher{err: undeliveredTo("")}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	row := mustOutboxRow(t, "LEGION-2", notice, clock)
	enqueueOutbox(t, pool, records, row)
	row.ID = noticeRowID(t, pool)
	row.LeaseToken = leaseOutboxRow(t, pool, row.ID)
	var notDelivered notify.ErrNotDelivered
	if err := runner.execute(context.Background(), row); !errors.As(err, &notDelivered) || notDelivered.Reason != notify.ReasonDeliveryFailed || errors.Is(err, errNoticeWaits) {
		t.Fatalf("execute = %v, want the listener's delivery_failed answer as a failure", err)
	}
	if _, err := pool.Exec(context.Background(), "update outbox set lease_token = '', lease_until = null where id = $1", row.ID); err != nil {
		t.Fatalf("release the lease: %v", err)
	}

	const ticks = 5
	for tick := range ticks {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
		clock = clock.Add(2 * time.Minute)
	}
	want := `LEGION-2 {"kind": "pull-request-missing", "role": "architect", "reason": "no pull request"}`
	if published, got := publisher.publishes(), queuedNotices(t, pool); len(published) != ticks+1 || len(got) != 1 || got[0] != want {
		t.Fatalf("published %d times, queued %v; want the row tried on every one of %d ticks and still %s, with no copy", len(published), got, ticks, want)
	}
	publisher.answers(nil)
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run once the listener forwards: %v", err)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("%d rows left once the listener forwarded the notice, want none", rows)
	}
}

func TestANoticeTheHolderRefusesFinishesUndelivered(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	var logged bytes.Buffer
	publisher := &outboxPublisher{err: fmt.Errorf(`publish notice: listener returned 403 Forbidden: {"reason":"capability","holder":"ses_live"}: %w`, notify.ErrRefusedByHolder{Holder: "ses_live"})}
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, time.Now()))

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
	if published, rows := publisher.publishes(), outboxRows(t, pool); len(published) != 1 || rows != 0 || len(lines) != 1 ||
		!strings.Contains(lines[0], "does not advertise the delivery mode") || !strings.Contains(lines[0], "issue=LEGION-2") || !strings.Contains(lines[0], "holder=ses_live") {
		t.Fatalf("published %d times, %d rows left, log %q; want one publish, the row finished with no copy, and one line naming LEGION-2 and the holder", len(published), rows, logged.String())
	}
}

func TestANoticeTheListenerIsDeniedToForwardFinishesUndelivered(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":"envoy: the message bus denied the publish under this listener's own permissions: bus: NATS denied the publish to \"notifications.agent.ses_live\": nats: permissions violation: Permissions Violation for Publish to \"notifications.agent.ses_live\""}`))
	}))
	t.Cleanup(listener.Close)
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: notify.New(listener.URL, ""), supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, time.Now()))

	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run: %v", err)
	}
	if rows := outboxRows(t, pool); rows != 0 {
		t.Fatalf("%d rows left after the listener answered 403 publish_denied, want the row finished undelivered: the denial repeats until an operator changes the grant", rows)
	}
}

func TestANoticeToAnArchitectStoppedWithItsFinishedTreeIsNotSentAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		state supervise.ClaimState
	}{
		{"the close suspended the architect", supervise.StateQueued},
		{"the architect's claim retired", supervise.StateQueued},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, true)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", tc.state, "ses_arch")
			var logged bytes.Buffer
			publisher := &holderPublisher{}
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
				project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			notice := record.Notice{Kind: "phase-finished", Role: claim.RoleReviewer, Phase: phase.Reviewing, Summary: "approved the head"}

			copied := notice
			copied.Resends, copied.ResendOf = 1, 78
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", copied, time.Now()))
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the copy queued before the close: %v", err)
			}
			_, delivered := publisher.snapshot()
			lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
			if len(delivered) != 0 || outboxRows(t, pool) != 0 || len(lines) != 1 ||
				!strings.Contains(lines[0], "kind=phase-finished") || !strings.Contains(lines[0], "issue=LEGION-2") {
				t.Fatalf("delivered %+v, %d rows left, log %q; want nothing sent, the copy finished, and one line naming phase-finished on LEGION-2",
					delivered, outboxRows(t, pool), logged.String())
			}
		})
	}
}

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
func TestAStoppedTreesSpecDecisionIsKeptOnceForItsNextArchitect(t *testing.T) {
=======
func TestAStoppedTreesSpecDecisionReportSendsNoControllerCopy(t *testing.T) {
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, true)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateQueued, "ses_arch")
	var logged bytes.Buffer
	registerProjectControllerAs(t, pool.Config().ConnString(), "legion", "ses_controller")
	publisher := &holderPublisher{}
	publisher.holds(legionController, "ses_controller")
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup,
		project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	notice := record.Notice{Kind: "design-approved", Version: 3, Actor: "user:alice", Ref: "dispatch://LEGION-1/spec"}
	relayed := func(id int64) int {
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from processed_events where source = 'parked-decision' and event_id = $1`, record.OutboxKey(id)).Scan(&n); err != nil {
			t.Fatalf("count the relays: %v", err)
		}
		return n
	}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", notice, time.Now()))
	id := noticeRowID(t, pool)
	key := rowKey(t, pool, id)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the decision's notice: %v", err)
	}
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	if got := queuedNotices(t, pool); len(got) != 0 || relayed(id) != 1 {
		t.Fatalf("after the notice: queued %v, %d relays; want the notice finished and one relay", got, relayed(id))
=======
	if relayed() != 1 || to(controllerRoleTopic) != 0 || to(architectTopic(t, "LEGION-1")) != 0 ||
		!strings.Contains(logged.String(), `msg="outbox parked decision handled before under this key"`) || !strings.Contains(logged.String(), "key=legion-outbox:78") {
		t.Fatalf("%d settlements, %d to the controller, %d to the architect, log %q; want one settlement, no publication and a deduplicated repeat",
			relayed(), to(controllerRoleTopic), to(architectTopic(t, "LEGION-1")), logged.String())
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	}
	if got := controllerNoticeRows(t, pool); got != 0 {
		t.Fatalf("queued %d notices for the controller, want none", got)
	}
	if !strings.Contains(logged.String(), `msg="outbox parked decision kept for its tree's next start"`) {
		t.Fatalf("log %q, want the approval kept for the tree's next start", logged.String())
	}
	earlierCopy{issue: "LEGION-1", sent: notice, key: key, of: id, due: time.Now()}.besideItsNotice(t, pool, records)
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the copy queued before the close: %v", err)
	}
	_, delivered := publisher.snapshot()
	relays, queued := relayed(id), controllerNoticeRows(t, pool)
	if relays != 1 || queued != 0 || len(delivered) != 0 ||
		!strings.Contains(logged.String(), `msg="outbox parked decision handled before under this key"`) || !strings.Contains(logged.String(), "key="+record.OutboxKey(id)) {
		t.Fatalf("%d relays, %d queued controller notices, published %+v, log %q; want one relay, no controller notices, no publishes, and the copy logged as handled before",
			relays, queued, delivered, logged.String())
	}
	kept := keptDecisions(t, pool, records, "LEGION-1")
	if len(kept) != 1 || kept[0].Decision != record.DecisionDesignApproved || kept[0].Ref != notice.Ref ||
		kept[0].Actor != notice.Actor || kept[0].Version != notice.Version {
		t.Fatalf("kept %+v, want the approval of %s version %d by %s once", kept, notice.Ref, notice.Version, notice.Actor)
	}
}

func TestANoticeReachesAnArchitectThatTakesMinutesToRelaunch(t *testing.T) {
	t.Parallel()
	for _, relaunch := range []time.Duration{4 * time.Minute, 7 * time.Minute} {
		t.Run(relaunch.String(), func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateRegistered, "ses_new")
			start := time.Now()
			clock := start
			lapsed, relaunched := start.Add(5*time.Minute), start.Add(relaunch)
			var logged bytes.Buffer
			publisher := &outboxPublisher{}
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
				now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, start))

			taken, received := 0, []outboxPublish{}
			for clock.Before(start.Add(15*time.Minute)) && len(received) == 0 {
				switch {
				case !clock.Before(relaunched):
					publisher.answers(nil)
				case clock.Before(lapsed):
					publisher.answers(undeliveredTo("ses_stopped"))
				default:
					publisher.answers(fmt.Errorf("publish notice: listener returned 404 Not Found: %w", notify.ErrNoHolder))
				}
				if err := runner.RunOnce(context.Background()); err != nil {
					t.Fatalf("run at %s: %v", clock.Sub(start), err)
				}
				published := publisher.publishes()
				if !clock.Before(relaunched) {
					received = append(received, published[taken:]...)
				}
				taken = len(published)
				clock = clock.Add(5 * time.Second)
			}
			if len(received) != 1 || strings.Contains(logged.String(), "finished undelivered") {
				t.Fatalf("after %s: %d publishes, received %+v by the relaunched session, log %q; want the notice received once, nothing dropped",
					clock.Sub(start), taken, received, logged.String())
			}
		})
	}
}

func TestANoticeWrittenAfterTheRelaunchIsNotHeldBehindAWaitingCopy(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateReady, "ses_arch")
	clock := time.Now()
	publisher := &outboxPublisher{}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	earlierCopy{issue: "LEGION-2", sent: record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"},
		key: record.OutboxPublishKey(7, clock.Add(-4*time.Minute)), of: 7, due: clock.Add(6 * time.Minute)}.besideItsNotice(t, pool, records)

	if err := runner.releaseWaiting(ctx, architectTopicToken(t, "LEGION-1")); err != nil {
		t.Fatalf("release the copy that waits for the relaunched architect: %v", err)
	}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "design-approved", Version: 2}, clock))
	for range 3 {
		if err := runner.RunOnce(ctx); err != nil {
			t.Fatalf("run the outbox: %v", err)
		}
		clock = clock.Add(5 * time.Second)
	}
	if received := fmt.Sprint(deliveredKinds(t, publisher.publishes())); received != "[pull-request-missing to LEGION-1 design-approved to LEGION-1]" || outboxRows(t, pool) != 0 {
		t.Fatalf("received %s with %d rows left within seconds of the later notice; want the waiting copy and then the later notice", received, outboxRows(t, pool))
	}
}

func architectTopicToken(t *testing.T, issue string) claim.Token {
	t.Helper()
	return mustClaimToken(t, issue, claim.RoleArchitect)
}

func TestAReadyArchitectReleasesOnlyItsOwnNotices(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	putOutboxIssue(t, pool, records, record.Issue{Key: "LEGION-9", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-9", Title: "Another root", Phase: phase.Implementing, Generation: 1, Status: "in_progress"})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateRegistered, "ses_arch")
	architectClaimOn(t, sup, "LEGION-2", supervise.StateWorking, "ses_sub")
	architectClaimOn(t, sup, "LEGION-9", supervise.StateReady, "ses_other")
	now := time.Now()
	later := now.Add(2 * time.Minute)
	for _, c := range []struct {
		issue   string
		resends int
	}{
		{"LEGION-1", 1},
		{"LEGION-1", 0},
		{"LEGION-3", 1},
		{"LEGION-9", 1},
	} {
		enqueueOutbox(t, pool, records, mustOutboxRow(t, c.issue, record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Resends: c.resends}, later))
	}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion", now: func() time.Time { return now }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return now }}
	if err := runner.releaseWaiting(context.Background(), architectTopicToken(t, "LEGION-1"), architectTopicToken(t, "LEGION-9")); err != nil {
		t.Fatalf("release: %v", err)
	}
	rows, err := pool.Query(context.Background(), "select issue, next_at <= $1 from outbox where "+notStateRows+" order by id", now)
	if err != nil {
		t.Fatalf("read the copies: %v", err)
	}
	defer rows.Close()
	got := []string{}
	for rows.Next() {
		var issue string
		var due bool
		if err := rows.Scan(&issue, &due); err != nil {
			t.Fatalf("scan a copy: %v", err)
		}
		got = append(got, fmt.Sprintf("%s due=%t", issue, due))
	}
	if fmt.Sprint(got) != "[LEGION-1 due=true LEGION-1 due=true LEGION-3 due=false LEGION-9 due=true]" {
		t.Fatalf("notices %v; want the roots' three due now and the sub-architect's kept", got)
	}
}

func TestAReadyArchitectsNoticesAreReleasedOffTheReadyRoute(t *testing.T) {
	t.Parallel()
	now := func(w *workflowRuntime, c supervise.Claim) error { w.claimReady(c); return nil }
	boot := func(w *workflowRuntime, c supervise.Claim) error {
		return w.replayTerminal(context.Background(), []supervise.Claim{c}, bootTimeout)
	}
	for _, row := range []struct {
		name  string
		says  func(*workflowRuntime, supervise.Claim) error
		state supervise.ClaimState
	}{
		{"the architect is ready now", now, supervise.StateReady},
		{"the daemon ended after it stored the ready", boot, supervise.StateReady},
		{"and a turn began before it ended", boot, supervise.StateWorking},
		{"and that turn was over", boot, supervise.StateIdle},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateRegistered, "ses_arch")
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Resends: 1}, time.Now().Add(time.Hour)))
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			w := &workflowRuntime{pool: pool, handlers: []intake.Handler{&outboxFactHandler{}}, outbox: runner, log: quietLogger(), readied: newWakeSet[claim.Token]()}
			due := func() bool {
				t.Helper()
				var due bool
				if err := pool.QueryRow(context.Background(), "select next_at <= $1 from outbox where "+notStateRows, time.Now()).Scan(&due); err != nil {
					t.Fatalf("read the waiting notice: %v", err)
				}
				return due
			}

			if err := row.says(w, supervise.Claim{Token: architectTopicToken(t, "LEGION-1"), Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1",
				Role: claim.RoleArchitect, Generation: 1, State: row.state}); err != nil {
				t.Fatal(err)
			}
			if due() {
				t.Fatalf("the hook released the notice itself, so the ready route waited on the release")
			}
			ctx, cancel := context.WithCancel(context.Background())
			stopped := make(chan struct{})
			go func() {
				w.releaseReadied(ctx)
				close(stopped)
			}()
			defer func() {
				cancel()
				testwait.Receive(t, "the readied release loop to end", stopped)
			}()
			testwait.Eventually(t, "the release loop to release the ready architect's waiting notice", due)
		})
	}
}

func TestAReheldCatchUpNeverFollowsANewerOne(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		state      supervise.ClaimState
		launch     uint64
		generation uint64
		published  bool
	}{
		{"the claim ready at a later launch", supervise.StateReady, 3, 1, false},
		{"the claim working at a later launch", supervise.StateWorking, 3, 1, false},
		{"the claim relaunching", supervise.StateLaunching, 3, 1, true},
		{"the claim ready at the catch-up's own launch", supervise.StateReady, 2, 1, true},
		{"the root re-admitted at a later generation", supervise.StateReady, 2, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			root := record.Issue{Key: "LEGION-1", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: "LEGION", Tree: "LEGION-1", Title: "Root", Phase: phase.Implementing, Generation: tc.generation, Status: "in_progress"}
			putOutboxIssue(t, pool, records, root)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
				Token: mustClaimToken(t, "LEGION-1", claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleArchitect,
				State: tc.state, Session: "ses_new", Generation: tc.launch,
			}); err != nil {
				t.Fatalf("create the architect claim: %v", err)
			}
			var logged bytes.Buffer
			publisher := &holderPublisher{}
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
				supervisor: sup, project: "legion", now: time.Now, engine: wakeEngine(records, nil, time.Now), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "generation 1", Resends: 1, ResendOf: 7,
				CatchUp: &record.CatchUp{Generation: 1, Launch: 2, Gates: []record.CatchUpGate{{Step: record.DesignStepSpec, Gated: true, Unregistered: true}}, Issues: []record.CatchUpIssue{}}}, time.Now()))

			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the copy: %v", err)
			}
			_, delivered := publisher.snapshot()
			superseded := strings.Contains(logged.String(), `msg="outbox catch-up finished without publishing: a newer catch-up supersedes it"`)
			if rows := outboxRows(t, pool); rows != 0 || (len(delivered) == 1) != tc.published || superseded == tc.published {
				t.Fatalf("delivered %+v, %d rows left, logged:\n%s\nwant the copy published %t, else ended by the newer catch-up", delivered, rows, logged.String(), tc.published)
			}
		})
	}
}

func TestACatchUpCopyCommittedAfterTheFreshOneIsNotPublished(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{
		Token: mustClaimToken(t, "LEGION-1", claim.RoleArchitect), Project: "legion", Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleArchitect,
		State: supervise.StateReady, Session: "ses_arch", Generation: 3,
	}); err != nil {
		t.Fatalf("create the architect claim: %v", err)
	}
	catchUp := func(launch uint64, resends int, resendOf int64) record.Notice {
		return record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: fmt.Sprintf("launch %d", launch), Resends: resends, ResendOf: resendOf,
			CatchUp: &record.CatchUp{Generation: 1, Launch: launch, Gates: []record.CatchUpGate{{Step: record.DesignStepSpec, Gated: true, Unregistered: true}}, Issues: []record.CatchUpIssue{}}}
	}
	clock := time.Now()
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", catchUp(3, 0, 0), clock))
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", catchUp(2, 1, 7), clock))
	var logged bytes.Buffer
	publisher := &holderPublisher{}
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
		supervisor: sup, project: "legion", now: func() time.Time { return clock }, engine: wakeEngine(records, nil, func() time.Time { return clock }), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}

	for tick := range 2 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("tick %d: %v", tick, err)
		}
	}
	_, delivered := publisher.snapshot()
	var got []string
	for _, published := range delivered {
		got = append(got, fmt.Sprintf("launch %d", published.payload.(record.Notice).CatchUp.Launch))
	}
	if fmt.Sprint(got) != "[launch 3]" || outboxRows(t, pool) != 0 || !strings.Contains(logged.String(), `msg="outbox catch-up finished without publishing: a newer catch-up supersedes it"`) {
		t.Fatalf("delivered %v with %d rows left, logged:\n%s\nwant the fresh catch-up alone and the stale copy finished", got, outboxRows(t, pool), logged.String())
	}
}

func TestANoticeIsKeptWhileItsArchitectsSessionIsUnresponsive(t *testing.T) {
	t.Parallel()
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{supervisor: sup, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	architect := claim.Token("legion-LEGION-2-architect")
	notice := record.Notice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}
	row := mustOutboxRow(t, "LEGION-2", notice, time.Now())
	row.ID = 71
	state := "unresponsive"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"error":"role holder ses_architect lapsed; claim retained","reason":"holder_lapsed",`+
			`"holder":"ses_architect","holder_state":"`+state+`","last_seen":1,"claim_released":false}`)
	}))
	defer server.Close()
	refused := func() error {
		_, err := notify.New(server.URL, "").Publish(context.Background(), notify.RoleTopicPrefix+string(architect),
			noticeSummary(notice.Kind, row.Issue), notice, record.OutboxKey(row.ID))
		return err
	}

	kept := runner.noticeAnswered(context.Background(), row, notice, treeSnapshot{}, architect, notify.Published{}, refused())
	if !errors.Is(kept, notify.ErrHolderUnresponsive) || errors.Is(kept, errNoticeWaits) {
		t.Fatalf("answer to an unresponsive holder = %v, want the row kept and retried on its backoff", kept)
	}
	if !errors.Is(kept, wait.ErrWaiting) {
		t.Fatalf("answer to an unresponsive holder = %v, want a wait rather than a failure of the row's", kept)
	}
	if !strings.Contains(kept.Error(), "ses_architect") || !strings.Contains(kept.Error(), "unresponsive") {
		t.Fatalf("answer to an unresponsive holder = %q, want it to name the holder and its state", kept)
	}

	state = "gone"
	if dropped := runner.noticeAnswered(context.Background(), row, notice, treeSnapshot{}, architect, notify.Published{}, refused()); dropped != nil {
		t.Fatalf("answer to a holder that is gone = %v, want the notice finished undelivered", dropped)
	}
}

func TestANoticeWaitsForAnArchitectWhoseStartIsQueued(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := record.Issue{Key: "LEGION-2", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-2",
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "A"}
	putOutboxIssue(t, pool, records, root)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{supervisor: sup, records: records, pool: pool, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	architect, err := claim.NewToken("legion", root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	tree := treeSnapshot{noticeRoute: noticeRoute{project: "legion", root: root, issues: map[string]record.Issue{root.Key: root}}}
	notice := record.Notice{Kind: "next-change-workspace", Role: claim.RoleArchitect, Phase: phase.Implementing,
		Reason: "Legion starts no role of the next change of " + root.Key + ": the head its branch starts from is not recorded."}
	row := mustOutboxRow(t, root.Key, notice, time.Now())
	row.ID = 72
	noHolder := fmt.Errorf("publish notice: %w", notify.ErrNoHolder)

	start := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleArchitect,
		Generation: root.GenerationOf("start", claim.RoleArchitect), Task: "open the tree"}, time.Now())
	var startID int64
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		startID, err = records.EnqueueID(ctx, tx, start)
		return err
	}); err != nil {
		t.Fatalf("queue the architect's start: %v", err)
	}
	if held := runner.noticeAnswered(context.Background(), row, notice, tree, architect, notify.Published{}, noHolder); !errors.Is(held, errNoticeWaits) {
		t.Fatalf("answer for an architect whose start is queued = %v, want the notice held for it (errNoticeWaits)", held)
	}

	if _, err := pool.Exec(context.Background(), `delete from outbox where id = $1`, startID); err != nil {
		t.Fatalf("finish the architect's start: %v", err)
	}
	if finished := runner.noticeAnswered(context.Background(), row, notice, tree, architect, notify.Published{}, noHolder); finished != nil {
		t.Fatalf("answer for an architect with no claim and no start queued = %v, want the notice finished undelivered", finished)
	}
}

func TestANoticeWaitsForAFailedArchitectWhoseStartIsQueued(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := record.Issue{Key: "LEGION-2", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-2",
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "A"}
	putOutboxIssue(t, pool, records, root)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	runner := &outbox{supervisor: sup, records: records, pool: pool, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	architect, err := claim.NewToken("legion", root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: architect, Project: "legion", Tree: root.Key, Issue: root.Key,
		Role: claim.RoleArchitect, Generation: root.GenerationOf("start", claim.RoleArchitect), State: supervise.StateFailed}); err != nil {
		t.Fatalf("make the architect's failed claim: %v", err)
	}
	tree := treeSnapshot{noticeRoute: noticeRoute{project: "legion", root: root, issues: map[string]record.Issue{root.Key: root}}}
	notice := record.Notice{Kind: "next-change-workspace", Role: claim.RoleArchitect, Phase: phase.Implementing,
		Reason: "Legion starts no role of the next change of " + root.Key + ": the head its branch starts from is not recorded."}
	row := mustOutboxRow(t, root.Key, notice, time.Now())
	row.ID = 74
	noHolder := fmt.Errorf("publish notice: %w", notify.ErrNoHolder)

	start := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleArchitect,
		Generation: root.GenerationOf("start", claim.RoleArchitect), Task: "open the tree"}, time.Now())
	var startID int64
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		startID, err = records.EnqueueID(ctx, tx, start)
		return err
	}); err != nil {
		t.Fatalf("queue the architect's start: %v", err)
	}
	if held := runner.noticeAnswered(context.Background(), row, notice, tree, architect, notify.Published{}, noHolder); !errors.Is(held, errNoticeWaits) || !wait.OnlyRoutine(held) {
		t.Fatalf("answer for a failed architect whose start is queued = %v, want the notice held for it as a routine wait (errNoticeWaits)", held)
	}

	if _, err := pool.Exec(context.Background(), `delete from outbox where id = $1`, startID); err != nil {
		t.Fatalf("finish the architect's start: %v", err)
	}
	if finished := runner.noticeAnswered(context.Background(), row, notice, tree, architect, notify.Published{}, noHolder); finished != nil {
		t.Fatalf("answer for a failed architect with no start queued = %v, want the notice finished undelivered", finished)
	}
}

type startBetweenReads struct {
	record.Store
	land func()
}

func (s *startBetweenReads) RoleRun(ctx context.Context, tx pgx.Tx, token claim.Token, issue record.Issue, role claim.Role) (record.RoleRun, error) {
	if land := s.land; land != nil {
		s.land = nil
		land()
	}
	return s.Store.RoleRun(ctx, tx, token, issue, role)
}

func TestANoticeWaitsForAnArchitectWhoseStartRunsBetweenItsReads(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	root := record.Issue{Key: "LEGION-2", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-2",
		Project: "LEGION", Title: "root", Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "A"}
	putOutboxIssue(t, pool, records, root)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architect, err := claim.NewToken("legion", root.Key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	start := mustOutboxRow(t, root.Key, record.SuperviseRequest{Op: "start", Tree: root.Key, Role: claim.RoleArchitect,
		Generation: root.GenerationOf("start", claim.RoleArchitect), Task: "open the tree"}, time.Now())
	var startID int64
	if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		startID, err = records.EnqueueID(ctx, tx, start)
		return err
	}); err != nil {
		t.Fatalf("queue the architect's start: %v", err)
	}
	landing := &startBetweenReads{Store: records, land: func() {
		if _, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: architect, Project: "legion", Tree: root.Key, Issue: root.Key,
			Role: claim.RoleArchitect, State: supervise.StateQueued}); err != nil {
			t.Errorf("make the architect's claim: %v", err)
		}
		if _, err := pool.Exec(context.Background(), `delete from outbox where id = $1`, startID); err != nil {
			t.Errorf("finish the architect's start: %v", err)
		}
	}}
	runner := &outbox{supervisor: sup, records: landing, pool: pool, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
	tree := treeSnapshot{noticeRoute: noticeRoute{project: "legion", root: root, issues: map[string]record.Issue{root.Key: root}}}
	notice := record.Notice{Kind: "next-change-workspace", Role: claim.RoleArchitect, Phase: phase.Implementing,
		Reason: "Legion starts no role of the next change of " + root.Key + ": the head its branch starts from is not recorded."}
	row := mustOutboxRow(t, root.Key, notice, time.Now())
	row.ID = 73
	noHolder := fmt.Errorf("publish notice: %w", notify.ErrNoHolder)

	if held := runner.noticeAnswered(context.Background(), row, notice, tree, architect, notify.Published{}, noHolder); !errors.Is(held, errNoticeWaits) {
		t.Fatalf("answer for an architect whose start made its claim between the notice's two reads = %v, want the notice held for it (errNoticeWaits)", held)
	}
	if landing.land != nil {
		t.Fatal("the notice never read the architect's role run, so the start never landed between its reads")
	}
}
