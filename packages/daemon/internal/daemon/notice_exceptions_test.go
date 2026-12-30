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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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

func TestACopyIsDueOnceItsArchitectCanTakeIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		architect       supervise.ClaimState
		session, holder string
		due             time.Duration
	}{
		{"no receipt from the live session at work", supervise.StateWorking, "ses_live", "ses_live", 0},
		{"no receipt from the live session at rest", supervise.StateIdle, "ses_live", "ses_live", 0},
		{"no receipt and no holder named, the role taken since", supervise.StateWorking, "ses_live", "", 0},
		{"no receipt and no holder named, the claim relaunching", supervise.StateLaunching, "", "", noticeReholdDelays[0]},
		{"no receipt while the claim relaunches", supervise.StateLaunching, "", "ses_stopped", noticeReholdDelays[0]},
		{"no receipt from the stopped session after the new one registered", supervise.StateRegistered, "ses_new", "ses_stopped", noticeReholdDelays[0]},
		{"no receipt from the stopped session after the new one is ready", supervise.StateReady, "ses_new", "ses_stopped", 0},
		{"no receipt from a resumed session before it said ready", supervise.StateRegistered, "ses_arch", "ses_arch", noticeReholdDelays[0]},
		{"no receipt from a resumed session that said ready inside the receipt window", supervise.StateReady, "ses_arch", "ses_arch", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", tc.architect, tc.session)
			clock := time.Now()
			publisher := &outboxPublisher{err: confirmedAnswer(notify.ReasonReceiptTimeout, tc.holder)}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
				now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, clock))
			original := noticeRowID(t, pool)
			key := rowKey(t, pool, original)

			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the notice: %v", err)
			}
			var nextAt time.Time
			if err := pool.QueryRow(context.Background(), "select next_at from outbox where kind = 'notice'").Scan(&nextAt); err != nil {
				t.Fatalf("read the re-held row: %v", err)
			}
			want := fmt.Sprintf(`LEGION-2 {"kind": "pull-request-missing", "role": "architect", "reason": "no pull request", "resends": 1, "resend_of": %d}`, original)
			if got := queuedNotices(t, pool); len(got) != 1 || got[0] != want || !nextAt.Equal(clock.Add(tc.due).Truncate(time.Microsecond)) {
				t.Fatalf("queued %v due %s; want %s, counted as one re-send, copying row %d, due %s", got, nextAt, want, original, clock.Add(tc.due))
			}
			publisher.answers(nil)

			if tc.due > 0 {
				if err := runner.RunOnce(context.Background()); err != nil {
					t.Fatalf("run before it is due: %v", err)
				}
				if published := publisher.publishes(); len(published) != 1 {
					t.Fatalf("published %+v before the re-hold delay passed, want the original alone", published)
				}
				clock = clock.Add(tc.due)
			}
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run once due: %v", err)
			}
			published := publisher.publishes()
			if fmt.Sprint(deliveredKinds(t, published)) != "[pull-request-missing to LEGION-1 pull-request-missing to LEGION-1]" || outboxRows(t, pool) != 0 {
				t.Fatalf("published %v with %d rows left, want the notice and then its copy at the root architect", deliveredKinds(t, published), outboxRows(t, pool))
			}
			if sent := published[1]; sent.key != key || sent.payload.(record.Notice).ResendOf != 0 {
				t.Fatalf("the copy went out under key %q with payload %+v; want %s, the key of row %d, and the notice without the row it copies", sent.key, sent.payload, key, original)
			}
		})
	}
}

func TestAReheldNoticeIsPublishedByItsLaneWithoutASweep(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		architect       supervise.ClaimState
		session, holder string
		delayed         bool
	}{
		{"a copy due at once", supervise.StateWorking, "ses_live", "ses_live", false},
		{"a copy due after the re-send delay", supervise.StateLaunching, "", "ses_stopped", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			noticeTree(t, pool, record.NewStore(), false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", tc.architect, tc.session)
			clock := microClock()
			var mu sync.Mutex
			var published []outboxPublish
			sent := func() []outboxPublish {
				mu.Lock()
				defer mu.Unlock()
				return slices.Clone(published)
			}
			publisher := &answeredSend{answer: func(publish outboxPublish) (notify.Published, error) {
				mu.Lock()
				defer mu.Unlock()
				publish.payload = unmarked(publish.payload)
				published = append(published, publish)
				if len(published) == 1 {
					return notify.Published{}, confirmedAnswer(notify.ReasonReceiptTimeout, tc.holder)
				}
				return notify.Published{}, nil
			}}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", notices: publisher, supervisor: sup, project: "legion", owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now}
			runner.records = wakingRecords(runner)
			runLanes(t, runner, clock)

			delay := noticeReholdDelays[0]
			testwait.Eventually(t, "the outbox armed its sweep at boot, which waits as long as the re-send delay", func() bool {
				live, _ := clock.armed(delay)
				return live == 1
			})
			enqueueOutbox(t, pool, runner.records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, clock.Now()))
			if tc.delayed {
				testwait.Eventually(t, "the lane armed its wait for the re-send delay beside the sweep", func() bool {
					live, _ := clock.armed(delay)
					return live == 2
				})
				if published := sent(); len(published) != 1 || outboxRows(t, pool) != 1 {
					t.Fatalf("published %+v with %d rows left before the re-send delay passed, want the original alone and the copy held", published, outboxRows(t, pool))
				}
				clock.advance(delay)
				if fired := clock.fire(delay); fired == 0 {
					t.Fatal("no timer armed for the re-send delay fired")
				}
			}
			testwait.Eventually(t, "the re-held notice was published", func() bool {
				return len(sent()) == 2 && outboxRows(t, pool) == 0
			})
			got := sent()
			if fmt.Sprint(deliveredKinds(t, got)) != "[pull-request-missing to LEGION-1 pull-request-missing to LEGION-1]" || got[1].key != got[0].key {
				t.Fatalf("published %v, the copy under key %q, want the notice and then its copy at the root architect under %s, the key of the row it copies", deliveredKinds(t, got), got[1].key, got[0].key)
			}
			if _, sweeps := clock.armed(outboxLease); !tc.delayed && sweeps != 1 {
				t.Fatalf("sweep timers armed = %d, want the one Run armed at boot and never fired", sweeps)
			}
		})
	}
}

func TestAnUnconfirmedNoticeOfANegativeCountOfCopiesEndsWithOneWarning(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	var logged bytes.Buffer
	publisher := &outboxPublisher{err: confirmedAnswer(notify.ReasonReceiptTimeout, "ses_live")}
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Resends: -1}, time.Now()))
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the notice: %v", err)
	}
	if published := publisher.publishes(); len(published) != 1 {
		t.Fatalf("published %+v, want the notice once", published)
	}
	if got := queuedNotices(t, pool); len(got) != 0 ||
		strings.Count(logged.String(), `level=WARN msg="outbox notice not re-held: it names a negative count of copies sent"`) != 1 || !strings.Contains(logged.String(), " resends=-1") {
		t.Fatalf("queued %v, log %q; want no copy and one warning naming the count -1", got, logged.String())
	}
}

func confirmedAnswer(reason, holder string) error {
	return fmt.Errorf(`publish notice: listener returned 504 Gateway Timeout: {"reason":%q,"holder":%q}: %w`, reason, holder,
		notify.ErrNotDelivered{Reason: reason, Holder: holder})
}

func answerUnconfirmed(t *testing.T, runner *outbox, id int64, issue string, notice record.Notice, holder string) {
	t.Helper()
	row := mustOutboxRow(t, issue, notice, runner.now())
	row.ID = id
	if err := runner.noticeAnswered(context.Background(), row, notice, treeSnapshot{}, mustClaimToken(t, "LEGION-1", claim.RoleArchitect), record.OutboxKey(id),
		notify.Published{}, confirmedAnswer(notify.ReasonReceiptTimeout, holder)); err != nil {
		t.Fatalf("answer the publish of row %d with a receipt timeout: %v", id, err)
	}
}

func noticeRowID(t *testing.T, pool *store.Pool) int64 {
	t.Helper()
	var id int64
	if err := pool.QueryRow(context.Background(), "select id from outbox where "+notStateRows).Scan(&id); err != nil {
		t.Fatalf("read the notice row: %v", err)
	}
	return id
}

func TestANoticeItsArchitectsSessionDidNotConfirmIsQueuedAgainOnTheReholdSchedule(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateLaunching, "")
	clock := time.Now()
	var logged bytes.Buffer
	publisher := &outboxPublisher{err: confirmedAnswer(notify.ReasonReceiptTimeout, "ses_stopped")}
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, clock))
	original := noticeRowID(t, pool)
	key := rowKey(t, pool, original)

	for resends, delay := range noticeReholdDelays {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run copy %d: %v", resends, err)
		}
		published := publisher.publishes()
		if len(published) != resends+1 || published[resends].key != key || published[resends].topic != architectTopic(t, "LEGION-1") {
			t.Fatalf("after copy %d published %+v; want one publish more, to the root architect under the key of row %d", resends, published, original)
		}
		var nextAt time.Time
		if err := pool.QueryRow(context.Background(), "select next_at from outbox where kind = 'notice'").Scan(&nextAt); err != nil {
			t.Fatalf("read the re-held row after copy %d: %v", resends, err)
		}
		want := fmt.Sprintf(`LEGION-2 {"kind": "pull-request-missing", "role": "architect", "reason": "no pull request", "resends": %d, "resend_of": %d}`, resends+1, original)
		if got := queuedNotices(t, pool); len(got) != 1 || got[0] != want || !nextAt.Equal(clock.Add(delay).Truncate(time.Microsecond)) {
			t.Fatalf("after copy %d queued %v due %s; want only %s, due %s", resends, got, nextAt, want, clock.Add(delay))
		}
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run before copy %d is due: %v", resends+1, err)
		}
		if published := publisher.publishes(); len(published) != resends+1 {
			t.Fatalf("published %d times before the re-hold delay passed, want %d", len(published), resends+1)
		}
		clock = clock.Add(delay)
	}
	if err := runner.RunOnce(context.Background()); err != nil {
		t.Fatalf("run the last copy: %v", err)
	}
	if published, rows := publisher.publishes(), outboxRows(t, pool); len(published) != len(noticeReholdDelays)+1 || rows != 0 ||
		strings.Count(logged.String(), `msg="outbox notice not re-held again`) != 1 {
		t.Fatalf("published %d times, %d rows left, log %q; want the notice and its three copies, no fourth copy, and one line saying so", len(published), rows, logged.String())
	}
}

func TestOneNoticePublishAnsweredTwiceIsQueuedAgainOnce(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateLaunching, "")
	publisher := &outboxPublisher{err: confirmedAnswer(notify.ReasonReceiptTimeout, "ses_stopped")}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	notice := record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
	row := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-2", notice, time.Now()))

	for _, answer := range []string{"the first answer", "the second answer"} {
		if err := runner.execute(context.Background(), row); err != nil {
			t.Fatalf("%s: %v", answer, err)
		}
	}
	want := []string{
		`LEGION-2 {"kind": "pull-request-missing", "role": "architect", "reason": "no pull request"}`,
		fmt.Sprintf(`LEGION-2 {"kind": "pull-request-missing", "role": "architect", "reason": "no pull request", "resends": 1, "resend_of": %d}`, row.ID),
	}
	if got := queuedNotices(t, pool); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("queued %v; want the leased row and one copy of it, %v", got, want)
	}
}

func TestANoticeTheListenerCouldNotForwardAtAllIsRetriedWithoutACap(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	clock := time.Now()
	publisher := &outboxPublisher{err: confirmedAnswer(notify.ReasonDeliveryFailed, "")}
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

	ticks := len(noticeReholdDelays) + 2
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

			answerUnconfirmed(t, runner, 78, "LEGION-2", notice, "ses_arch")
			if got := queuedNotices(t, pool); len(got) != 0 {
				t.Fatalf("queued %v for an architect stopped with its finished tree, want no copy", got)
			}
			copied := notice
			copied.Resends, copied.ResendOf = 1, 78
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", copied, time.Now()))
			if err := runner.RunOnce(context.Background()); err != nil {
				t.Fatalf("run the copy queued before the close: %v", err)
			}
			_, delivered := publisher.snapshot()
			lines := strings.Split(strings.TrimSpace(logged.String()), "\n")
			named := func(line string) bool {
				return strings.Contains(line, "kind=phase-finished") && strings.Contains(line, "issue=LEGION-2") && !strings.Contains(line, "could not forward")
			}
			if len(delivered) != 0 || outboxRows(t, pool) != 0 || len(lines) != 2 || !named(lines[0]) || !named(lines[1]) {
				t.Fatalf("delivered %+v, %d rows left, log %q; want nothing sent, the copy finished, and one line for each naming phase-finished on LEGION-2 and no forwarding failure",
					delivered, outboxRows(t, pool), logged.String())
			}
		})
	}
}

func TestAStoppedTreesSpecDecisionGoesToTheControllerOnce(t *testing.T) {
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
	relayed := func() int {
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from processed_events where source = 'parked-decision' and event_id = 'legion-outbox:78'`).Scan(&n); err != nil {
			t.Fatalf("count the relays: %v", err)
		}
		return n
	}
	to := func(topic string) int {
		_, delivered := publisher.snapshot()
		n := 0
		for _, published := range delivered {
			if published.topic == topic {
				n++
			}
		}
		return n
	}
	for _, answer := range []string{"the first answer", "the second answer"} {
		answerUnconfirmed(t, runner, 78, "LEGION-1", notice, "ses_arch")
		if got := queuedNotices(t, pool); len(got) != 0 || relayed() != 1 {
			t.Fatalf("after %s: queued %v, %d relays; want no copy and one relay", answer, got, relayed())
		}
	}
	copied := notice
	copied.Resends, copied.ResendOf = 1, 78
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", copied, time.Now()))
	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the copy queued before the close and the controller row: %v", err)
	}
	if relayed() != 1 || to(controllerRoleTopic) != 1 || to(architectTopic(t, "LEGION-1")) != 0 ||
		!strings.Contains(logged.String(), `msg="outbox parked decision handled before under this key"`) || !strings.Contains(logged.String(), "key=legion-outbox:78") {
		t.Fatalf("%d relays, %d to the controller, %d to the architect, log %q; want one relay told to the controller once, none to the architect, and the copy logged as handled before",
			relayed(), to(controllerRoleTopic), to(architectTopic(t, "LEGION-1")), logged.String())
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
					publisher.answers(confirmedAnswer(notify.ReasonReceiptTimeout, "ses_stopped"))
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
			if len(received) != 1 || strings.Contains(logged.String(), "level=WARN") {
				t.Fatalf("after %s: %d publishes, received %+v by the relaunched session, log %q; want the notice received once, nothing dropped",
					clock.Sub(start), taken, received, logged.String())
			}
		})
	}
}

func TestANoticeWrittenAfterTheRelaunchIsNotHeldBehindAWaitingCopy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, stopped, relaunched string }{
		{"the session resumed", "ses_arch", "ses_arch"},
		{"a new session", "ses_stopped", "ses_new"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateLaunching, tc.stopped)
			start := time.Now()
			clock := start
			relaunched := start.Add(4 * time.Minute)
			written := relaunched.Add(30 * time.Second)
			publisher := &outboxPublisher{err: confirmedAnswer(notify.ReasonReceiptTimeout, tc.stopped)}
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
				now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
			enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, start))

			taken, received, readyDone, writtenDone := 0, []string{}, false, false
			var arrivedB time.Time
			for clock.Before(start.Add(15*time.Minute)) && arrivedB.IsZero() {
				if !readyDone && !clock.Before(relaunched) {
					if err := runner.releaseWaiting(context.Background(), architectTopicToken(t, "LEGION-1")); err != nil {
						t.Fatalf("release at %s: %v", clock.Sub(start), err)
					}
					publisher.answers(nil)
					readyDone = true
				}
				if !writtenDone && !clock.Before(written) {
					enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "design-approved", Version: 2}, clock))
					writtenDone = true
				}
				if err := runner.RunOnce(context.Background()); err != nil {
					t.Fatalf("run at %s: %v", clock.Sub(start), err)
				}
				published := publisher.publishes()
				for _, copy := range published[taken:] {
					if clock.Before(relaunched) {
						continue
					}
					kind := copy.payload.(record.Notice).Kind
					received = append(received, string(kind))
					if kind == "design-approved" {
						arrivedB = clock
					}
				}
				taken = len(published)
				clock = clock.Add(5 * time.Second)
			}
			if fmt.Sprint(received) != "[pull-request-missing design-approved]" || arrivedB.IsZero() || arrivedB.Sub(written) > 10*time.Second {
				t.Fatalf("received %v, the later notice %s after it was written; want the waiting copy then the later notice, within seconds", received, arrivedB.Sub(written))
			}
		})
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
	later := now.Add(noticeReholdDelays[1])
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
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateRegistered, "ses_arch")
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Resends: 1}, time.Now().Add(noticeReholdDelays[1])))
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	w := &workflowRuntime{outbox: runner, log: quietLogger(), readied: newWakeSet[claim.Token]()}
	due := func() bool {
		t.Helper()
		var due bool
		if err := pool.QueryRow(context.Background(), "select next_at <= $1 from outbox where "+notStateRows, time.Now()).Scan(&due); err != nil {
			t.Fatalf("read the waiting notice: %v", err)
		}
		return due
	}

	w.claimReady(supervise.Claim{Token: architectTopicToken(t, "LEGION-1"), Role: claim.RoleArchitect})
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
}

func TestANoticeToALiveClaimThatHearsNothingKeepsItsSchedule(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
	start := time.Now()
	clock := start
	var logged bytes.Buffer
	publisher := &outboxPublisher{err: confirmedAnswer(notify.ReasonReceiptTimeout, "ses_live")}
	runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, start))

	const tick = 5 * time.Second
	onTick := func(d time.Duration) time.Duration { return (d + tick - 1) / tick * tick }
	wantSent, at := []string{time.Duration(0).String(), tick.String()}, tick
	for _, delay := range noticeReholdDelays[1:] {
		at += onTick(delay)
		wantSent = append(wantSent, at.String())
	}
	wantDropped := at

	taken, sent, dropped := 0, []string{}, time.Duration(0)
	for clock.Before(start.Add(wantDropped+time.Minute)) && dropped == 0 {
		if err := runner.RunOnce(context.Background()); err != nil {
			t.Fatalf("run at %s: %v", clock.Sub(start), err)
		}
		published := publisher.publishes()
		for range published[taken:] {
			sent = append(sent, clock.Sub(start).String())
		}
		taken = len(published)
		if strings.Contains(logged.String(), `msg="outbox notice not re-held again`) {
			dropped = clock.Sub(start)
		}
		clock = clock.Add(tick)
	}
	if fmt.Sprint(sent) != fmt.Sprint(wantSent) || dropped != wantDropped {
		t.Fatalf("publishes at %v, dropped at %s; want %v dropped at %s: the original, one copy at once, then one heartbeat (noticeReholdDelays[1]) after it, then the cap, and dropped only at that last answer", sent, dropped, wantSent, wantDropped)
	}
}

func TestWhenACopyIsDueAtOnce(t *testing.T) {
	t.Parallel()
	claimOn := func(state supervise.ClaimState) supervise.Claim {
		return supervise.Claim{State: state, Session: "ses_arch"}
	}
	for _, tc := range []struct {
		name      string
		held      supervise.Claim
		resends   int
		recipient string
		want      bool
	}{
		{"an unsupervised claim", supervise.Claim{}, 0, "ses_arch", false},
		{"a relaunching claim", claimOn(supervise.StateLaunching), 0, "ses_old", false},
		{"a registered claim, before it says it is ready", claimOn(supervise.StateRegistered), 0, "ses_arch", false},
		{"a suspended claim", claimOn(supervise.StateQueued), 0, "ses_old", false},
		{"the first copy, its own session", claimOn(supervise.StateReady), 0, "ses_arch", true},
		{"the first copy, another session", claimOn(supervise.StateWorking), 0, "ses_old", true},
		{"the first copy, no session named", claimOn(supervise.StateIdle), 0, "", true},
		{"a later copy, another session", claimOn(supervise.StateReady), 1, "ses_old", true},
		{"the last copy, another session", claimOn(supervise.StateWorking), 2, "ses_old", true},
		{"a later copy, its own session", claimOn(supervise.StateReady), 1, "ses_arch", false},
		{"a later copy, no session named", claimOn(supervise.StateIdle), 2, "", false},
		{"a later copy, another session, before the role is taken", claimOn(supervise.StateRegistered), 1, "ses_old", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := copyDueAtOnce(tc.held, tc.resends, tc.recipient); got != tc.want {
				t.Fatalf("copyDueAtOnce(%s on %q, %d copies, report from %q) = %t, want %t", tc.held.State, tc.held.Session, tc.resends, tc.recipient, got, tc.want)
			}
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
		reheld     bool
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
			runner := &outbox{log: slog.New(slog.NewTextHandler(&logged, nil)), pool: pool, dispatchProject: "LEGION", records: records, notices: &holderPublisher{},
				supervisor: sup, project: "legion", now: time.Now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
			notice := record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "generation 1",
				CatchUp: &record.CatchUp{Generation: 1, Launch: 2, Gates: []record.CatchUpGate{{Step: record.DesignStepSpec, Gated: true, Unregistered: true}}, Issues: []record.CatchUpIssue{}}}

			answerUnconfirmed(t, runner, 7, "LEGION-1", notice, "ses_stopped")
			queued := queuedNotices(t, pool)
			superseded := strings.Contains(logged.String(), `msg="outbox catch-up not re-held: a newer catch-up supersedes it; what it named is handed over"`)
			if tc.reheld && (len(queued) != 1 || superseded) || !tc.reheld && (len(queued) != 0 || !superseded) {
				t.Fatalf("queued %v, logged:\n%s\nwant re-held %t", queued, logged.String(), tc.reheld)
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

	kept := runner.noticeAnswered(context.Background(), row, notice, treeSnapshot{}, architect, notice.PublishKey(row), notify.Published{}, refused())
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
	if dropped := runner.noticeAnswered(context.Background(), row, notice, treeSnapshot{}, architect, notice.PublishKey(row), notify.Published{}, refused()); dropped != nil {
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
	if held := runner.noticeAnswered(context.Background(), row, notice, tree, architect, notice.PublishKey(row), notify.Published{}, noHolder); !errors.Is(held, errNoticeWaits) {
		t.Fatalf("answer for an architect whose start is queued = %v, want the notice held for it (errNoticeWaits)", held)
	}

	if _, err := pool.Exec(context.Background(), `delete from outbox where id = $1`, startID); err != nil {
		t.Fatalf("finish the architect's start: %v", err)
	}
	if finished := runner.noticeAnswered(context.Background(), row, notice, tree, architect, notice.PublishKey(row), notify.Published{}, noHolder); finished != nil {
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
	if held := runner.noticeAnswered(context.Background(), row, notice, tree, architect, notice.PublishKey(row), notify.Published{}, noHolder); !errors.Is(held, errNoticeWaits) || !wait.OnlyRoutine(held) {
		t.Fatalf("answer for a failed architect whose start is queued = %v, want the notice held for it as a routine wait (errNoticeWaits)", held)
	}

	if _, err := pool.Exec(context.Background(), `delete from outbox where id = $1`, startID); err != nil {
		t.Fatalf("finish the architect's start: %v", err)
	}
	if finished := runner.noticeAnswered(context.Background(), row, notice, tree, architect, notice.PublishKey(row), notify.Published{}, noHolder); finished != nil {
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

	if held := runner.noticeAnswered(context.Background(), row, notice, tree, architect, notice.PublishKey(row), notify.Published{}, noHolder); !errors.Is(held, errNoticeWaits) {
		t.Fatalf("answer for an architect whose start made its claim between the notice's two reads = %v, want the notice held for it (errNoticeWaits)", held)
	}
	if landing.land != nil {
		t.Fatal("the notice never read the architect's role run, so the start never landed between its reads")
	}
}

func TestAGoalCheckNoticeIsNotCopiedOverOneOfItsOpening(t *testing.T) {
	t.Parallel()
	const opening = "LEGION-1:1:1000000"
	for _, waiting := range []bool{false, true} {
		t.Run(fmt.Sprintf("another notice of the opening waits: %t", waiting), func(t *testing.T) {
			t.Parallel()
			pool := isolatedOutboxPool(t)
			records := record.NewStore()
			noticeTree(t, pool, records, false)
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			architectClaimOn(t, sup, "LEGION-1", supervise.StateWorking, "ses_live")
			clock := time.Now()
			runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: &holderPublisher{}, supervisor: sup, project: "legion",
				now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
			notice := record.Notice{Kind: record.GoalCheckNotice, Role: claim.RoleArchitect, Reason: "Run the goal check.",
				GoalCheck: &record.NoticeGoalCheck{Opening: opening}}
			answered := leasedOutboxRow(t, pool, records, mustOutboxRow(t, "LEGION-1", notice, clock))
			if waiting {
				if err := store.Transact(context.Background(), pool, func(ctx context.Context, tx pgx.Tx) error {
					return records.Enqueue(ctx, tx, mustOutboxRow(t, "LEGION-1", notice, clock.Add(time.Hour)))
				}); err != nil {
					t.Fatal(err)
				}
			}
			answerUnconfirmed(t, runner, answered.ID, "LEGION-1", notice, "ses_live")
			got := queuedNotices(t, pool)
			if len(got) != 2 || strings.Contains(got[1], fmt.Sprintf(`"resend_of": %d`, answered.ID)) == waiting {
				t.Fatalf("queued %v; want one notice of the opening beside the answered row %d: the waiting one when one waits (%t), else the copy", got, answered.ID, waiting)
			}
		})
	}
}

func TestAGoalCheckNoticeItsArchitectsSessionDidNotConfirmIsQueuedAgain(t *testing.T) {
	t.Parallel()
	const opening = "LEGION-1:1:1000000"
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, "LEGION-1", supervise.StateLaunching, "")
	clock := time.Now()
	publisher := &outboxPublisher{err: confirmedAnswer(notify.ReasonReceiptTimeout, "ses_stopped")}
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher, supervisor: sup, project: "legion",
		now: func() time.Time { return clock }, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutGoalCheck(ctx, tx, record.GoalCheck{Issue: "LEGION-1", Opening: opening, Generation: 1,
			OpenedAt: clock, DueAt: clock.Add(time.Hour)})
	}); err != nil {
		t.Fatal(err)
	}
	enqueueOutbox(t, pool, records, mustOutboxRow(t, "LEGION-1", record.Notice{Kind: record.GoalCheckNotice, Role: claim.RoleArchitect,
		Reason: "Run the goal check.", GoalCheck: &record.NoticeGoalCheck{Opening: opening}}, clock))
	original := noticeRowID(t, pool)

	if err := runner.RunOnce(ctx); err != nil {
		t.Fatalf("run the goal-check notice: %v", err)
	}
	if published := publisher.publishes(); len(published) != 1 {
		t.Fatalf("published %+v; want the goal-check notice once", published)
	}
	got := queuedNotices(t, pool)
	if len(got) != 1 || !strings.Contains(got[0], `"resends": 1`) || !strings.Contains(got[0], fmt.Sprintf(`"resend_of": %d`, original)) ||
		!strings.Contains(got[0], opening) {
		t.Fatalf("queued %v; want the one copy of row %d of opening %s, counted as one re-send", got, original, opening)
	}
}

// TestATaskEndWhoseCopyIsRefusedAtCommitStaysOwedToTheTryThatCommits drives the copy that the outbox
// queues when the receipt of a task end is not confirmed (noticeAnswered, reholdNotice,
// queueNoticeCopy) into a commit that fails. A deferred trigger refuses the first commit that would
// queue a copy with a serialization failure (SQLSTATE 40001), after the copy's write ran to its end
// and recorded that a copy holds the end. Nothing inside queueNoticeCopy runs that write again: the
// error goes back to the outbox, which retries the row. That retry is the next attempt, made once
// the session takes the role again, so it delivers the end and queues no copy. The refused commit
// must leave no copy, no spent mark of the copy and no line of a re-hold, and it must not settle
// the end on the copy it did not commit: the end stays in its own row, which the next attempt
// delivers once. The regression it catches is a failed copy commit treated as a delivery: an attempt
// that answered no error with the end settled on the uncommitted copy would finish the row
// (keepTaskEnd settles only on that), so the end would be held nowhere.
func TestATaskEndWhoseCopyIsRefusedAtCommitStaysOwedToTheTryThatCommits(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	ctx := t.Context()
	commits := refuseTheFirstCopyCommit(t, rig.pool)
	marks := func() int {
		t.Helper()
		var n int
		if err := rig.pool.QueryRow(ctx, `select count(*) from processed_events where source = $1`, reholdMarks).Scan(&n); err != nil {
			t.Fatalf("count the spent marks of copies: %v", err)
		}
		return n
	}
	lastError := func() string {
		t.Helper()
		var failed string
		if err := rig.pool.QueryRow(ctx, `select coalesce((select last_error from outbox where id = $1), '')`, rig.notice).Scan(&failed); err != nil {
			t.Fatalf("read the last error of the task end's row: %v", err)
		}
		return failed
	}
	const reheldLine = "outbox notice re-held: the listener could not forward it to its architect's session"

	rig.publisher.unconfirmed.Store(true)
	rig.run("at the attempt whose copy's commit is refused")
	if n := commits(); n != 1 {
		t.Fatalf("the refusing trigger fired %d times at the first attempt, want once: the copy's write ran to its commit once, and nothing inside the attempt ran it again:\n%s",
			n, rig.logs.String())
	}
	if rows, copies, failed := rig.noticeRows(), rig.noticeCopies(), lastError(); rows != 1 || len(copies) != 0 || !strings.Contains(failed, "SQLSTATE 40001") {
		t.Fatalf("after the refused commit the outbox holds %d notice rows, the copies %+v and the last error %q of the end's row; want the task end in its own row alone, "+
			"retried on the refusal (SQLSTATE 40001): no copy committed, so the end is settled on none:\n%s", rows, copies, failed, rig.logs.String())
	}
	if spent, lines := marks(), linesOf(t, rig.logs, reheldLine); spent != 0 || len(lines) != 0 {
		t.Fatalf("after the refused commit %d marks of a copy are spent and %d lines say the end was re-held, want neither: the commit that spends the mark and logs the line did not happen",
			spent, len(lines))
	}

	rig.wantTakenOnce("at the next attempt, once the session takes the role", rig.noticeNextAt())
	if n, copies, spent, lines := commits(), rig.noticeCopies(), marks(), linesOf(t, rig.logs, reheldLine); n != 1 || len(copies) != 0 || spent != 0 || len(lines) != 0 {
		t.Fatalf("after the next attempt %d commits queued a copy, the copies are %+v, %d marks of a copy are spent and %d lines say the end was re-held; "+
			"want the one refused commit, no copy, no mark and no line: the attempt that committed delivered the end, and only its effects stand", n, copies, spent, len(lines))
	}
}

// refuseTheFirstCopyCommit plants, in the test's own database, a deferred trigger that refuses
// the first commit that queues a copy of a notice with a serialization failure (SQLSTATE 40001),
// and gives the count of commits that queued a copy so far, the refused one among them. The trigger
// fires at the commit, after the copy's write ran to its end, and counts in a sequence, which a
// rollback does not undo.
func refuseTheFirstCopyCommit(t *testing.T, pool *store.Pool) func() int64 {
	t.Helper()
	ctx := t.Context()
	if _, err := pool.Exec(ctx, `
		create sequence gapretry_copy_commits;
		create function gapretry_refuse_first_copy_commit() returns trigger language plpgsql as $$
		begin
			if nextval('gapretry_copy_commits') = 1 then
				raise exception using errcode = '40001', message = 'the test refuses the first commit that queues a copy';
			end if;
			return null;
		end $$;
		create constraint trigger gapretry_refuse_first_copy_commit after insert on outbox
			deferrable initially deferred for each row
			when (new.kind = 'notice' and new.payload->>'resend_of' is not null)
			execute function gapretry_refuse_first_copy_commit();
	`); err != nil {
		t.Fatalf("plant the refusal of the first commit that queues a copy: %v", err)
	}
	return func() int64 {
		t.Helper()
		var n int64
		if err := pool.QueryRow(ctx, `select case when is_called then last_value else 0 end from gapretry_copy_commits`).Scan(&n); err != nil {
			t.Fatalf("count the commits that queued a copy: %v", err)
		}
		return n
	}
}

// TestAStoredNoticeOfATaskEndLogsItsCopyOnlyOnceItsFactCommits drives the listener's stored notice
// that ends a task end the role's store kept (settleStoredNotice, keepReportedTaskEnd,
// queueNoticeCopy). The daemon applies a stored notice as a fact, and the copy's write joins the
// fact's commit, so that commit is the one that queues the copy. A deferred trigger refuses it once
// with a serialization failure (SQLSTATE 40001), after the copy's write ran to its end and recorded
// that a copy holds the end. That delivery must queue no copy and log no line that a copy holds the
// end. The stored notice is then delivered again, as intake does after a fact that did not commit,
// and that delivery commits: it queues the one copy and logs the line once.
func TestAStoredNoticeOfATaskEndLogsItsCopyOnlyOnceItsFactCommits(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	sent := rig.settleAsStored()
	commits := refuseTheFirstCopyCommit(t, rig.pool)

	err := rig.applyStored(listenerwire.ReasonExpired, sent.offered, sent.bytes)
	if n := commits(); n != 1 || err == nil || !strings.Contains(err.Error(), "SQLSTATE 40001") {
		t.Fatalf("the first delivery of the stored notice = %v, and %d commits queued a copy; want the commit of its fact refused once (SQLSTATE 40001)", err, n)
	}
	if copies := rig.noticeCopies(); len(copies) != 0 {
		t.Fatalf("after the refused commit of the stored notice's fact the notice's copies are %+v, want none:\n%s", copies, rig.logs.String())
	}
	rig.wantLine("after the refused commit of the stored notice's fact", taskEndCopiedLine, 0)

	rig.stored(listenerwire.ReasonExpired, sent)
	if n := commits(); n != 2 {
		t.Fatalf("%d commits queued a copy once the stored notice was delivered again, want the refused one and the one that queued its copy", n)
	}
	rig.onlyCopy("after the stored notice was delivered again", 1)
	rig.wantLine("after the stored notice was delivered again", taskEndCopiedLine, 1)
}

// TestATaskEndKeptOutsideAnyCommitLogsItsCopyAtOnce calls keepReportedTaskEnd outside any commit,
// with the end that the listener's stored notice reports as the daemon reads it
// (exceptionNotice). No stored notice is settled that way today: each is settled inside the
// commit of its fact. A caller outside any commit has no commit to wait for, so the copy's own
// commit is the last, and the line that a copy holds the end is logged once, at once.
func TestATaskEndKeptOutsideAnyCommitLogsItsCopyAtOnce(t *testing.T) {
	t.Parallel()
	rig := newTaskFinishedBoundRig(t)
	sent := rig.settleAsStored()
	reported, ok, err := rig.runner.exceptionNotice(t.Context(), listenerwire.RoleLaneException{OriginalTopic: sent.offered.topic,
		EventID: "evt-original", Reason: listenerwire.ReasonExpired, PayloadSummary: sent.offered.message, Payload: string(sent.bytes),
		DedupeKey: sent.offered.key})
	if err != nil || !ok {
		t.Fatalf("read the end the stored notice reports = %t, %v; want the daemon's own task end", ok, err)
	}
	if err := rig.runner.keepReportedTaskEnd(t.Context(), reported, listenerwire.ReasonExpired); err != nil {
		t.Fatalf("keep the end outside any commit: %v", err)
	}
	rig.onlyCopy("after the end was kept outside any commit", 1)
	rig.wantLine("after the end was kept outside any commit", taskEndCopiedLine, 1)
}
