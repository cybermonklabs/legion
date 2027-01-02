package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify/rolestandin"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

const olderNoticeKind record.NoticeKind = "pull-request-missing"

// olderNoticePublisher sends the older notice of a goal-check rig to a listener stand-in over HTTP,
// and every other notice to the rig's own publisher. It records, in order, the kind of each notice
// a publish took.
type olderNoticePublisher struct {
	notify.Roles
	older *notify.HTTPPublisher
	mu    sync.Mutex
	taken []record.NoticeKind
}

func (p *olderNoticePublisher) Publish(ctx context.Context, topic, message string, payload any, key string) (notify.Published, error) {
	kind, _, _ := parseNoticeSummary(message)
	send := p.Roles.Publish
	if kind == olderNoticeKind {
		send = p.older.Publish
	}
	published, err := send(ctx, topic, message, payload, key)
	if err == nil {
		p.mu.Lock()
		p.taken = append(p.taken, kind)
		p.mu.Unlock()
	}
	return published, err
}

func (p *olderNoticePublisher) tookInOrder() []record.NoticeKind {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.taken)
}

// TestGoalChecksGoOnTimeBehindANoticeThatFailsForWhatItHolds queues, before a root's goal checks
// fall due, an ordinary notice to the root's architect whose every attempt fails for what its row
// holds: something on the way to the listener refuses it as too large, with no reason of the
// listener's, each time the row composes it again under a new key; or the first publication saved
// on the row has a payload that is not JSON. Each goal check reaches the architect at its due time
// and not a microsecond before, while the older notice stays queued and is tried again on its
// backoff. The control case fails the older notice for a cause that meets every notice alike, a
// listener whose bus does not answer: the goal check keeps its place behind the older notice and
// follows it once the listener answers.
func TestGoalChecksGoOnTimeBehindANoticeThatFailsForWhatItHolds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		status       int
		body         string
		unreadable   bool
		keepsInOrder bool
	}{
		{name: "a publish refused as too large on the way to the listener, with no reason of the listener's",
			status: http.StatusRequestEntityTooLarge, body: `<html>413 Request Entity Too Large</html>`},
		{name: "a first publication saved on the row whose payload is not JSON",
			status: http.StatusOK, body: `{"holder":"ses-goal-architect"}`, unreadable: true},
		{name: "control: a listener whose bus does not answer keeps the goal check behind the older notice",
			status: http.StatusServiceUnavailable, body: listenerBusDown, keepsInOrder: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newGoalTimerRig(t, "", false)
			r.seedStarted(goalRootA)
			firstDue := r.clock.Now().Add(goalHour)
			r.mustOpen(goalRootA, firstDue)
			listener := newListenerStandIn(t, tc.status, tc.body)
			publisher := &olderNoticePublisher{Roles: r.publisher, older: listener.publisher}
			r.runner.notices = publisher

			queued := mustOutboxRow(t, goalRootA, record.Notice{Kind: olderNoticeKind, Role: claim.RoleArchitect,
				Reason: "the pull request of " + goalRootA + " is missing"}, r.clock.Now())
			var older int64
			r.tx(func(ctx context.Context, tx pgx.Tx) (err error) {
				older, err = r.records.EnqueueID(ctx, tx, queued)
				return err
			})
			if tc.unreadable {
				r.tx(func(ctx context.Context, tx pgx.Tx) error {
					_, err := tx.Exec(ctx, `update outbox set first_publish = $2::text::jsonb where id = $1`, older,
						`{"message":"`+string(olderNoticeKind)+` on `+goalRootA+`","payload":"{not json","dedupe_key":"legion-outbox:`+
							strconv.FormatInt(older, 10)+`"}`)
					return err
				})
			}
			r.drain()
			if row, kept := outboxRowOf(t, r.pool, older); !kept || row.Attempts != 1 {
				t.Fatalf("after its first attempt the older notice row %d is kept %t with %d attempts, want it queued with one: the case's premise",
					older, kept, row.Attempts)
			}

			r.advance(goalHour - time.Microsecond)
			r.drain()
			r.wantPublications("a microsecond before the first goal check is due", goalRootA)
			r.advance(time.Microsecond)
			r.drain()
			marked := noticeMarked(t, r.pool, older)
			if marked == tc.keepsInOrder {
				t.Fatalf("the older notice row %d is marked as failing for what it holds: %t, want %t", older, marked, !tc.keepsInOrder)
			}

			if tc.keepsInOrder {
				r.wantPublications("the first goal check behind an older notice the listener's bus did not take", goalRootA)
				listener.mu.Lock()
				listener.status, listener.body = http.StatusOK, `{"holder":"ses-goal-architect"}`
				listener.mu.Unlock()
				for step := 0; step < 8 && len(r.publisher.publications()) == 0; step++ {
					r.advance(time.Second)
					r.drain()
				}
				var order []record.NoticeKind
				for _, kind := range publisher.tookInOrder() {
					if kind == olderNoticeKind || kind == record.GoalCheckNotice {
						order = append(order, kind)
					}
				}
				if want := []record.NoticeKind{olderNoticeKind, record.GoalCheckNotice}; !slices.Equal(order, want) {
					t.Fatalf("the architect took the notices %q, want %q: the goal check keeps its place behind the older notice", order, want)
				}
				if sent := r.publisher.publications(); len(sent) != 1 || !sent[0].at.After(firstDue) {
					t.Fatalf("goal-check publishes %+v, want one after %s, once the older notice went", sent, firstDue)
				}
				return
			}

			r.wantPublications("the first goal check at its due time", goalRootA, firstDue)
			secondDue := firstDue.Add(goalHour)
			r.mustOpen(goalRootA, secondDue)
			r.advance(goalHour - time.Microsecond)
			r.drain()
			r.wantPublications("a microsecond before the second goal check is due", goalRootA)
			r.advance(time.Microsecond)
			r.drain()
			r.wantPublications("the second goal check at its due time", goalRootA, secondDue)

			left, kept := outboxRowOf(t, r.pool, older)
			if !kept || left.Attempts < 3 {
				t.Fatalf("the older notice row %d is kept %t with %d attempts, want it queued and tried again on its backoff", older, kept, left.Attempts)
			}
			if slices.Contains(publisher.tookInOrder(), olderNoticeKind) {
				t.Fatalf("the architect took the notices %q, want the older notice not taken", publisher.tookInOrder())
			}
			want := left.Attempts
			if tc.unreadable {
				want = 0
			}
			sent := listener.publishes()
			if len(sent) != want {
				t.Fatalf("the listener stand-in was offered the older notice %d times, want %d over %d attempts", len(sent), want, left.Attempts)
			}
			for n, offered := range sent {
				if want := record.AfterRefusals(sent[0].DedupeKey, n); offered.DedupeKey != want {
					t.Fatalf("offer %d of the older notice went out under %s, want %s: each attempt after a refusal composes the notice again under a new key",
						n+1, offered.DedupeKey, want)
				}
			}
		})
	}
}

// proxyTooLarge is a 413 that something on the way to the listener answers, with no reason of the
// listener's in its body.
var proxyTooLarge = listenerAnswer{name: "413 of a proxy before the listener", status: http.StatusRequestEntityTooLarge,
	body: `<html>413 Request Entity Too Large</html>`}

// TestTheNoticesBehindAMarkedNoticeWaitForItOnceItHasSomethingElseToSend queues a notice whose first
// attempt something on the way to the listener refuses as too large, with no reason of the
// listener's. The refusal drops the row's saved publication, and the retry marks what the row sends
// next: a notice composed again under the next count of refusals (MarkNoticeFailsForItself). A
// second notice to the same architect goes past the row while that stands. Where the row's next
// attempt composes its notice again, saves it and meets a listener whose bus does not answer, a
// failure every notice meets, the row has a saved publication no mark names, so a third notice waits
// behind it. Where the listener records a refusal of the next attempt, the row drops what it saved
// under a count no mark names, so the third notice waits; and once the attempt after that saves the
// notice again and meets the bus that does not answer, it still waits. The control is a next attempt
// that meets the same 413 on the way: the retry marks the row's new state, and the third notice goes
// past it too.
func TestTheNoticesBehindAMarkedNoticeWaitForItOnceItHasSomethingElseToSend(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		next     listenerAnswer
		refusals int
		saved    bool
		then     bool
		waits    bool
	}{
		{name: "its next attempt composes the notice again and the bus does not answer",
			next: answeredBusDown, refusals: 1, saved: true, waits: true},
		{name: "the listener records a refusal of its next attempt, and the bus does not answer the attempt after",
			next: refusedUnclaimed, refusals: 2, then: true, waits: true},
		{name: "control: its next attempt meets the same 413 on the way", next: proxyTooLarge, refusals: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			listener := newListenerStandIn(t, 0, "")
			service := listener.answersAsRoleService(proxyTooLarge)
			runner, older, _ := queueWorkingArchitectsNotice(t, listener)
			olderKey := publishKey(t, runner.pool, older)
			second := queueLaterNotice(t, runner, "the second notice's instructions")
			third := queueLaterNotice(t, runner, "the third notice's instructions")
			ran := func(id int64, after time.Duration) {
				t.Helper()
				before, _ := outboxRowOf(t, runner.pool, id)
				runRowAt(t, runner, id, after)
				if now, kept := outboxRowOf(t, runner.pool, id); kept && now.Attempts != before.Attempts+1 {
					t.Fatalf("UNKNOWN: row %d did not run: %d attempts before and %d after, so the step tests nothing", id, before.Attempts, now.Attempts)
				}
			}
			wantState := func(when string, refusals int, saved bool) {
				t.Helper()
				got, publication := savedPublicationOf(t, runner.pool, older)
				if got != refusals || (publication != nil) != saved || saved && publication.DedupeKey != record.AfterRefusals(olderKey, refusals) {
					t.Fatalf("UNKNOWN: %s the older notice row %d counts %d refusals and keeps the saved publication %+v, want %d refusals and one saved: %t",
						when, older, got, publication, refusals, saved)
				}
			}
			ran(older, 0)
			wantState("after the 413 on the way", 1, false)
			if !noticeMarked(t, runner.pool, older) {
				t.Fatalf("UNKNOWN: the older notice row %d is not marked after the 413 on the way, so the case tests nothing", older)
			}
			next := tc.next
			service.holderTakes()
			service.intercept(func(request listenerwire.PublishRequest) (listenerAnswer, bool) {
				return next, request.DedupeKey == olderKey || strings.HasPrefix(request.DedupeKey, olderKey+":r")
			})
			ran(second, 0)
			if _, kept := outboxRowOf(t, runner.pool, second); kept {
				t.Fatalf("the second notice row %d is still queued (%q); want it past the marked row %d", second, lastErrorOf(t, runner.pool, second), older)
			}
			ran(older, 5*time.Minute)
			wantState("after its next attempt", tc.refusals, tc.saved)
			thirdWaits := func(when string) {
				t.Helper()
				ran(third, 5*time.Minute)
				_, kept := outboxRowOf(t, runner.pool, third)
				if kept != tc.waits {
					t.Fatalf("%s the third notice row %d is still queued: %t (%q), want %t: a marked row is passed only while it would send what its mark names",
						when, third, kept, lastErrorOf(t, runner.pool, third), tc.waits)
				}
				if behind := fmt.Sprintf("waits behind its row %d", older); tc.waits && !strings.Contains(lastErrorOf(t, runner.pool, third), behind) {
					t.Fatalf("%s the third notice row %d holds the last error %q, want it to say it %s", when, third, lastErrorOf(t, runner.pool, third), behind)
				}
			}
			thirdWaits("after the older row's next attempt,")
			if !tc.then {
				return
			}
			service.read(func() { next = answeredBusDown })
			ran(older, 5*time.Minute)
			wantState("after the bus did not answer the attempt after,", tc.refusals, true)
			thirdWaits("once the older row saved its notice again and the bus did not answer,")
		})
	}
}

// TestANoticeWhoseLeaseIsLostBeforeItsRetryCommitsIsNotMarked queues a notice whose first attempt
// fails because the listener's bus does not answer, so it has an attempt behind it and no mark. Its
// second attempt is refused as too large on the way to the listener, with no reason of the
// listener's. Where another attempt takes the row's lease before the retry commits, as one does
// once the lease lapses, the retry schedules nothing, so it writes no mark and no log line, and a
// later notice to the same architect still waits for the row. Where the row is gone before the
// retry commits, it writes no mark and no log line either. The control keeps the lease: the retry
// marks the row, logs it once, and the later notice goes past it.
func TestANoticeWhoseLeaseIsLostBeforeItsRetryCommitsIsNotMarked(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		lose  func(ctx context.Context, pool *store.Pool, id int64, until time.Time) error
		waits bool
	}{
		{name: "another attempt takes the lease before the retry commits", waits: true,
			lose: func(ctx context.Context, pool *store.Pool, id int64, until time.Time) error {
				_, err := pool.Exec(ctx, `update outbox set lease_token = 'another-attempt', lease_until = $2 where id = $1`, id, until)
				return err
			}},
		{name: "the row is gone before the retry commits",
			lose: func(ctx context.Context, pool *store.Pool, id int64, _ time.Time) error {
				_, err := pool.Exec(ctx, `delete from outbox where id = $1`, id)
				return err
			}},
		{name: "control: the attempt keeps its lease"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			listener := newListenerStandIn(t, 0, "")
			service := listener.answersAsRoleService(answeredBusDown)
			runner, older, _ := queueWorkingArchitectsNotice(t, listener)
			logs := &syncBuffer{}
			runner.log = slog.New(slog.NewJSONHandler(logs, nil))
			olderKey := publishKey(t, runner.pool, older)
			later := queueLaterNotice(t, runner, "the later notice's instructions")
			runRowAt(t, runner, older, 0)
			if row, kept := outboxRowOf(t, runner.pool, older); !kept || row.Attempts != 1 || noticeMarked(t, runner.pool, older) {
				t.Fatalf("UNKNOWN: after the bus did not answer the older notice row %d is kept %t with %d attempts, marked %t; want it queued with one attempt and no mark",
					older, kept, row.Attempts, noticeMarked(t, runner.pool, older))
			}
			service.holderTakes()
			lostAt := runner.now().Add(24 * time.Hour)
			reached := 0
			service.intercept(func(request listenerwire.PublishRequest) (listenerAnswer, bool) {
				if request.DedupeKey != olderKey {
					return listenerAnswer{}, false
				}
				reached++
				if tc.lose != nil {
					if err := tc.lose(ctx, runner.pool, older, lostAt); err != nil {
						t.Errorf("lose the lease of the older notice row %d: %v", older, err)
					}
				}
				return proxyTooLarge, true
			})
			runRowAt(t, runner, older, 5*time.Minute)
			var attempts int
			var token string
			err := runner.pool.QueryRow(ctx, `select attempts, lease_token from outbox where id = $1`, older).Scan(&attempts, &token)
			service.read(func() {
				gone := errors.Is(err, pgx.ErrNoRows)
				switch {
				case reached != 1:
					t.Fatalf("UNKNOWN: the second attempt of the older notice row %d reached the listener %d times, want once", older, reached)
				case err != nil && !gone:
					t.Fatalf("read the older notice row %d: %v", older, err)
				case tc.waits && (attempts != 1 || token != "another-attempt"):
					t.Fatalf("UNKNOWN: the older notice row %d has %d attempts under lease %q, want one, under the other attempt's lease", older, attempts, token)
				case tc.lose != nil && !tc.waits && !gone:
					t.Fatalf("UNKNOWN: the older notice row %d is still in the outbox, want it gone", older)
				case tc.lose == nil && attempts != 2:
					t.Fatalf("UNKNOWN: the older notice row %d has %d attempts, want its retry to count the second", older, attempts)
				}
			})
			lost := tc.lose != nil
			if marked := noticeMarked(t, runner.pool, older); marked == lost {
				t.Errorf("the older notice row %d is marked as failing for what it holds: %t, want %t", older, marked, !lost)
			}
			want := 1
			if lost {
				want = 0
			}
			if lines := loggedMessages(t, logs.String(), noticeFailsForItselfLine); len(lines) != want {
				t.Errorf("the outbox logged %d lines that the older notice row %d fails for what it holds (%v), want %d", len(lines), older, lines, want)
			}
			runRowAt(t, runner, later, 0)
			row, kept := outboxRowOf(t, runner.pool, later)
			if kept != tc.waits {
				t.Errorf("the later notice row %d is still queued: %t (%q), want %t", later, kept, lastErrorOf(t, runner.pool, later), tc.waits)
			}
			if behind := fmt.Sprintf("waits behind its row %d", older); tc.waits && (row.Attempts != 1 || !strings.Contains(lastErrorOf(t, runner.pool, later), behind)) {
				t.Errorf("the later notice row %d has %d attempts and the last error %q, want one attempt that %s", later, row.Attempts, lastErrorOf(t, runner.pool, later), behind)
			}
		})
	}
}

// TestANoticeRefusedForItsLengthAgainAndAgainKeepsOneMark queues a notice whose every attempt
// something on the way to the listener refuses as too large, with no reason of the listener's.
// Each refusal counts on the row and drops what it saved, so each retry marks a new state of the
// row. The row holds one mark all the same, the one that names what it sends next: a mark of a
// state the row has left is one the ordering never reads again. Once the listener takes the notice
// and its row is gone, the next mark, of another row, takes the gone row's mark with it.
func TestANoticeRefusedForItsLengthAgainAndAgainKeepsOneMark(t *testing.T) {
	t.Parallel()
	listener := newListenerStandIn(t, 0, "")
	service := listener.answersAsRoleService(proxyTooLarge)
	runner, older, _ := queueWorkingArchitectsNotice(t, listener)
	for attempt := 1; attempt <= 4; attempt++ {
		runRowAt(t, runner, older, 5*time.Minute)
		if refusals, _ := savedPublicationOf(t, runner.pool, older); refusals != attempt {
			t.Fatalf("UNKNOWN: after attempt %d the older notice row %d counts %d refusals, want %d: the case needs a new state at each attempt",
				attempt, older, refusals, attempt)
		}
		if marks := noticeMarks(t, runner.pool, older); marks != 1 {
			t.Fatalf("after attempt %d the older notice row %d holds %d marks of failing for what it holds, want one, of what it sends next",
				attempt, older, marks)
		}
	}
	service.holderTakes()
	runRowAt(t, runner, older, 5*time.Minute)
	if _, kept := outboxRowOf(t, runner.pool, older); kept {
		t.Fatalf("UNKNOWN: the older notice row %d is still queued (%q) once the holder takes it", older, lastErrorOf(t, runner.pool, older))
	}
	later := queueLaterNotice(t, runner, "the later notice's instructions")
	service.answer(proxyTooLarge)
	runRowAt(t, runner, later, 5*time.Minute)
	if marks := noticeMarks(t, runner.pool, later); marks != 1 {
		t.Fatalf("UNKNOWN: the later notice row %d holds %d marks after the 413 on the way, want one: the case needs a mark after the older row is gone",
			later, marks)
	}
	if marks := noticeMarks(t, runner.pool, older); marks != 0 {
		t.Fatalf("the older notice row %d is gone and %d marks of it are left after the next mark, want none", older, marks)
	}
}

// noticeMarks counts the marks of failing for what it holds that name outbox row id, whatever
// state of the row each names.
func noticeMarks(t *testing.T, pool *store.Pool, id int64) int {
	t.Helper()
	var marks int
	if err := pool.QueryRow(context.Background(), `select count(*) from processed_events where source = 'notice-fails-for-itself' and event_id like $1`,
		strconv.FormatInt(id, 10)+":%").Scan(&marks); err != nil {
		t.Fatalf("count the marks of outbox row %d: %v", id, err)
	}
	return marks
}

func queueLaterNotice(t *testing.T, runner *outbox, reason string) int64 {
	t.Helper()
	row := mustOutboxRow(t, "LEGION-2", record.Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: reason}, time.Now())
	var id int64
	if err := store.Transact(context.Background(), runner.pool, func(ctx context.Context, tx pgx.Tx) (err error) {
		id, err = runner.records.EnqueueID(ctx, tx, row)
		return err
	}); err != nil {
		t.Fatalf("queue a later notice: %v", err)
	}
	return id
}

// noticeMarked says whether outbox row id holds a mark of failing for what it holds (record's
// MarkNoticeFailsForItself), whatever state of the row it names.
func noticeMarked(t *testing.T, pool *store.Pool, id int64) bool {
	t.Helper()
	var marked bool
	if err := pool.QueryRow(context.Background(), `select exists(select 1 from processed_events where source = 'notice-fails-for-itself' and event_id like $1)`,
		strconv.FormatInt(id, 10)+":%").Scan(&marked); err != nil {
		t.Fatalf("read the mark of outbox row %d: %v", id, err)
	}
	return marked
}

func savedPublicationOf(t *testing.T, pool *store.Pool, id int64) (int, *record.FirstPublish) {
	t.Helper()
	var refusals int
	var saved []byte
	if err := pool.QueryRow(context.Background(), `select refusals, first_publish from outbox where id = $1`, id).Scan(&refusals, &saved); err != nil {
		t.Fatalf("read the refusals and the saved publication of outbox row %d: %v", id, err)
	}
	if saved == nil {
		return refusals, nil
	}
	var first record.FirstPublish
	if err := json.Unmarshal(saved, &first); err != nil {
		t.Fatalf("read the saved publication of outbox row %d: %v", id, err)
	}
	return refusals, &first
}

func lastErrorOf(t *testing.T, pool *store.Pool, id int64) string {
	t.Helper()
	var lastError string
	if err := pool.QueryRow(context.Background(), `select last_error from outbox where id = $1`, id).Scan(&lastError); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("read the last error of outbox row %d: %v", id, err)
	}
	return lastError
}

// TestANoticeTheBrokerRefusesForItsLengthIsRetriedAndTheNoticesBehindItGoPast sends an ordinary
// notice through the role service whose request is longer than the NATS server of the daemon's
// connection takes, so the NATS client refuses it before it leaves the daemon. The role service
// never sees it, as a listener never sees a request that a proxy on the way answers 413 with no
// reason of the listener's, so the notice is read as that 413 is: its row stays queued and is
// retried on its own, the retry marks it as failing for what it holds, and a later notice to the
// same architect goes past it. A row read as a refusal of the message itself would be gone after
// its first attempt.
func TestANoticeTheBrokerRefusesForItsLengthIsRetriedAndTheNoticesBehindItGoPast(t *testing.T) {
	t.Parallel()
	r := rowNamed(t, "an architect's notice").served(t, rolestandin.Delivers("ses_live", 0))
	if _, err := r.runner.pool.Exec(t.Context(), `update outbox set payload = jsonb_set(payload, '{reason}', to_jsonb(repeat('a', $2::int))) where id = $1`,
		r.id, rolestandin.MaxPayload); err != nil {
		t.Fatalf("make the notice longer than the NATS server takes: %v", err)
	}
	later := queueLaterNotice(t, r.runner, "the later notice's instructions")
	r.run(t, 0)
	if !r.waits(t) {
		t.Fatal("the notice the NATS client refused for its length is gone from the outbox, want it queued and retried on its own, " +
			"as a 413 with no reason of the listener's leaves a notice")
	}
	if !noticeMarked(t, r.runner.pool, r.id) {
		t.Fatalf("the notice row %d is not marked as failing for what it holds; its last error is %q", r.id, r.lastError(t))
	}
	if sends := r.service.Sends(); len(sends) != 0 {
		t.Fatalf("UNKNOWN: the role service got %d sends of the refused notice, want none: the case's premise is a refusal before the send", len(sends))
	}
	runRowAt(t, r.runner, later, 0)
	if _, kept := outboxRowOf(t, r.runner.pool, later); kept {
		t.Fatalf("the later notice row %d is still queued (%q), want it past the notice the NATS client refused", later, lastErrorOf(t, r.runner.pool, later))
	}
	if reached := r.service.KeysThatReached(r.target); len(reached) != 1 {
		t.Fatalf("%s got the messages under %v, want the later notice once", r.target, reached)
	}
}
