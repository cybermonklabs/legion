package daemon

import (
	"context"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// TestANoticeWhoseSavedPublicationIsJSONButNoNoticeIsNeverOfferedAndTheGoalCheckGoesOnTime queues,
// before a root's goal check falls due, an ordinary notice to the root's architect whose row holds a
// saved first publication with a key and a message and a payload that is valid JSON but does not
// decode as a notice, which the read after the listener answers could not read back
// (noticeAnswered). The outbox refuses the row before anything is published, so the listener is
// never offered its bytes. The retry of its first attempt marks the row as failing for what it
// holds, and the goal check reaches the architect at its due time and not a microsecond before,
// while the older row stays queued and is tried again on its backoff.
func TestANoticeWhoseSavedPublicationIsJSONButNoNoticeIsNeverOfferedAndTheGoalCheckGoesOnTime(t *testing.T) {
	t.Parallel()
	r := newGoalTimerRig(t, "", false)
	r.seedStarted(goalRootA)
	firstDue := r.clock.Now().Add(goalHour)
	r.mustOpen(goalRootA, firstDue)
	listener := newListenerStandIn(t, http.StatusOK, `{"holder":"ses-goal-architect"}`)
	publisher := &olderNoticePublisher{Roles: r.publisher, older: listener.publisher}
	r.runner.notices = publisher

	queued := mustOutboxRow(t, goalRootA, record.Notice{Kind: olderNoticeKind, Role: claim.RoleArchitect,
		Reason: "the pull request of " + goalRootA + " is missing"}, r.clock.Now())
	var older int64
	r.tx(func(ctx context.Context, tx pgx.Tx) (err error) {
		older, err = r.records.EnqueueID(ctx, tx, queued)
		return err
	})
	r.tx(func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update outbox set first_publish = $2::text::jsonb where id = $1`, older,
			`{"message":"`+string(olderNoticeKind)+` on `+goalRootA+`","payload":"[1]","dedupe_key":"legion-outbox:`+
				strconv.FormatInt(older, 10)+`"}`)
		return err
	})
	r.drain()
	if row, kept := outboxRowOf(t, r.pool, older); !kept || row.Attempts != 1 {
		t.Fatalf("after its first attempt the older notice row %d is kept %t with %d attempts, want it queued with one: the case's premise",
			older, kept, row.Attempts)
	}
	if sent := listener.publishes(); len(sent) != 0 {
		t.Fatalf("the listener stand-in was offered %+v on the first attempt, want nothing: a saved publication that does not read back as a notice is not sent",
			sent)
	}
	if !noticeMarked(t, r.pool, older) {
		t.Fatalf("after its first attempt the older notice row %d, whose saved publication does not read back as a notice, is not marked as failing for what it holds (last error %q)",
			older, lastErrorOf(t, r.pool, older))
	}

	r.advance(goalHour - time.Microsecond)
	r.drain()
	r.wantPublications("a microsecond before the goal check is due", goalRootA)
	r.advance(time.Microsecond)
	r.drain()
	r.wantPublications("the goal check at its due time", goalRootA, firstDue)

	left, kept := outboxRowOf(t, r.pool, older)
	if !kept || left.Attempts < 2 {
		t.Fatalf("the older notice row %d is kept %t with %d attempts, want it queued and tried again on its backoff", older, kept, left.Attempts)
	}
	if sent := listener.publishes(); len(sent) != 0 {
		t.Fatalf("the listener stand-in was offered the older notice %d times over its %d attempts, want none", len(sent), left.Attempts)
	}
}
