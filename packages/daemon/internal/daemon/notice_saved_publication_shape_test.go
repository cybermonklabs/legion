package daemon

import (
	"context"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// TestGoalChecksGoOnTimeBehindANoticeWhoseSavedPublicationHasTheWrongShape queues, before a root's
// goal check falls due, an ordinary notice to the root's architect whose first_publish is JSON that
// does not have the shape of a saved publication: its payload is a JSON object, where a saved
// publication holds the payload's text, as a person who repairs the row by hand might write it. The
// reads of the outbox go on past the row: its due rows, the claim of the row, and the read of the
// notices before the goal check. The outbox refuses the row before anything is published. The retry
// of its first attempt marks the row as failing for what it holds and logs that once, with the row,
// its issue and the field at fault. The goal check reaches the architect at its due time and not a
// microsecond before, while the older row stays queued, is tried again on its backoff, and logs no
// second line while its bytes stay the same.
func TestGoalChecksGoOnTimeBehindANoticeWhoseSavedPublicationHasTheWrongShape(t *testing.T) {
	t.Parallel()
	r := newGoalTimerRig(t, "", false)
	logs := &syncBuffer{}
	r.runner.log = slog.New(slog.NewJSONHandler(logs, nil))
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
			`{"message":"`+string(olderNoticeKind)+` on `+goalRootA+`","payload":{"kind":"`+string(olderNoticeKind)+
				`","role":"architect"},"dedupe_key":"legion-outbox:`+strconv.FormatInt(older, 10)+`"}`)
		return err
	})
	r.drain()
	if row, kept := outboxRowOf(t, r.pool, older); !kept || row.Attempts != 1 {
		t.Fatalf("UNKNOWN: after the first drain the older notice row %d is kept %t with %d attempts (last error %q), want it queued with one: the outbox did not read, claim and try the row, so the case tests nothing",
			older, kept, row.Attempts, lastErrorOf(t, r.pool, older))
	}

	r.advance(goalHour - time.Microsecond)
	r.drain()
	r.wantPublications("a microsecond before the goal check is due", goalRootA)
	r.advance(time.Microsecond)
	r.drain()
	r.wantPublications("the goal check at its due time", goalRootA, firstDue)

	if !noticeMarked(t, r.pool, older) {
		t.Fatalf("the older notice row %d, whose first_publish does not have the shape of a saved publication, is not marked as failing for what it holds (last error %q)",
			older, lastErrorOf(t, r.pool, older))
	}
	left, kept := outboxRowOf(t, r.pool, older)
	if !kept || left.Attempts < 2 {
		t.Fatalf("the older notice row %d is kept %t with %d attempts, want it queued and tried again on its backoff", older, kept, left.Attempts)
	}
	if sent := listener.publishes(); len(sent) != 0 {
		t.Fatalf("the listener stand-in was offered the older notice %d times over its %d attempts, want none", len(sent), left.Attempts)
	}
	lines := loggedMessages(t, logs.String(), noticeFailsForItselfLine)
	if len(lines) != 1 {
		t.Fatalf("the outbox logged %d lines that the older notice row %d fails for what it holds over its %d attempts (%v), want one for its one state",
			len(lines), older, left.Attempts, lines)
	}
	row, _ := lines[0]["row"].(float64)
	issue, _ := lines[0]["issue"].(string)
	cause, _ := lines[0]["error"].(string)
	if int64(row) != older || issue != goalRootA || !strings.Contains(cause, "first_publish has a JSON object as its payload, not a string") {
		t.Fatalf("the line names row %v, issue %q and the cause %q; want row %d, issue %s and the payload field that does not fit", lines[0]["row"], issue, cause, older, goalRootA)
	}
}
