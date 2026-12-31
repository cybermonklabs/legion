package daemon

import (
	"context"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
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
// holds. Each goal check reaches the architect at its due time and not a microsecond before, while
// the older notice stays queued and is tried again on its backoff. The control case fails the older
// notice for a cause that meets every notice alike, a listener whose bus does not answer: the goal
// check keeps its place behind the older notice and follows it once the listener answers.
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
		{name: "a first publication saved on the row that cannot be read back",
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
			marked := false
			r.tx(func(ctx context.Context, tx pgx.Tx) (err error) {
				marked, err = r.records.Processed(ctx, tx, noticeFailsForItselfMarks, strconv.FormatInt(older, 10))
				return err
			})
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
			if sent := listener.publishes(); len(sent) != want {
				t.Fatalf("the listener stand-in was offered the older notice %d times, want %d over %d attempts", len(sent), want, left.Attempts)
			}
		})
	}
}
