package api

import (
	"context"
	"errors"
	"io"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
)

// A move that gives other issues new ranks reports its 5 seconds spent after it began its commit
// only where PostgreSQL itself refused the commit for a lock wait (55P03), which rolls it back. An
// error that leaves the commit's outcome unknown, such as a connection lost before the answer
// came, passes on as it is, also after the 5 seconds end: the commit may have written.
func TestARenumberingMoveIsRefusedAfterItsCommitOnlyWhereTheServerRefusedIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		err   error
		spent bool
	}{
		{"the server refused the commit for a lock wait", &pgconn.PgError{Code: "55P03"}, true},
		{"the connection ended before the commit's answer", io.ErrUnexpectedEOF, false},
		{"the commit's answer never came", errors.New("timeout: no answer to the commit"), false},
		{"the server refused the commit for another reason", &pgconn.PgError{Code: "40001"}, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
			window := &renumberWindow{clock: fake}
			window.ctx, window.cancel = context.WithCancelCause(context.Background())
			if err := window.planned(true); err != nil {
				t.Fatal(err)
			}
			window.state = renumberWindowCommitting
			fake.Advance(renumberRetryWindow + time.Second)
			got := window.attemptEnded(row.err)
			if spent := errors.Is(got, errRenumberWindowSpent); spent != row.spent {
				t.Fatalf("attemptEnded(%v) after the 5 seconds ended = %v; a refusal: %t, want %t", row.err, got, spent, row.spent)
			}
			if !row.spent && got != row.err {
				t.Fatalf("attemptEnded(%v) = %v, want the error as it came", row.err, got)
			}
		})
	}
}
