package api

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/boardrank"
	"github.com/sjawhar/envoy/internal/testwait"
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

// A renumbering move whose COMMIT wrote but whose answer from PostgreSQL never came does not tell
// its caller that nothing changed: before and after its 5 seconds end, it answers 500, as any write
// whose commit has no known outcome.
func TestARenumberingMoveWhoseCommitAnswerIsLostIsNotRefused(t *testing.T) {
	for _, late := range []bool{false, true} {
		name := "the connection fails inside the 5 seconds"
		if late {
			name = "the connection fails after the 5 seconds"
		}
		t.Run(name, func(t *testing.T) {
			h, db, deps := newTestServer(t, testServerOptions{settle: time.Hour})
			r := &crossRankRig{t: t, h: h, db: db, projects: map[string]bool{}}
			a, b, moved := r.issue("AA", "M", 1), r.issue("BB", "M", 2), r.issue("PP", "z", 3)
			before := r.snapshot()
			proxy := newPostgresProxy(t, deps)
			handler, pid := proxiedConnectionHandler(t, deps, proxy)
			proxy.dropNextCommitAnswerOf(pid)
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			request := newDispatchRequest(t, http.MethodPatch, "/api/v1/issues/"+moved, crossRankPlace(a, b), "alice").WithContext(ctx)
			answer := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				w := httptest.NewRecorder()
				handler.ServeHTTP(w, request)
				answer <- w
			}()
			testwait.Receive(t, "the proxy to drop the answer to the move's COMMIT", proxy.commitAnswerDropped)
			testwait.Until(t, "the move whose answer was lost to be stored", func() (struct{}, bool) {
				return struct{}{}, r.snapshot().cursor > before.cursor
			})
			if late {
				timer := time.NewTimer(renumberRetryWindow + 200*time.Millisecond)
				defer timer.Stop()
				select {
				case <-timer.C:
				case early := <-answer:
					t.Fatalf("the move answered before its connection failed: %d %s", early.Code, early.Body)
				}
			}
			proxy.mu.Lock()
			for _, conn := range proxy.open {
				_ = conn.Close()
			}
			proxy.mu.Unlock()
			got := testwait.Receive(t, "the move with no answer to its COMMIT to answer", answer)
			after := r.snapshot()
			code, _ := refusalOf(t, got)
			if ctx.Err() != nil {
				t.Fatal("the request's context ended, so the answer is not one a waiting caller reads")
			}
			if slices.Equal(before.cards, after.cards) || after.cursor != before.cursor+2 {
				t.Fatalf("the move did not store its change and its two events: cards %v -> %v, events %d -> %d",
					before.cards, after.cards, before.cursor, after.cursor)
			}
			if got.Code != http.StatusInternalServerError {
				t.Fatalf("the move committed and its answer was lost: HTTP %d %s, want 500", got.Code, code)
			}
		})
	}
}

// The lock_timeout that a renumbering move sets before its commit holds for that transaction alone:
// the next transaction on the same connection reads the connection's own lock_timeout.
func TestARenumberingMovesCommitLockTimeoutEndsWithItsTransaction(t *testing.T) {
	for _, commit := range []bool{true, false} {
		name := "after a rollback"
		if commit {
			name = "after a commit"
		}
		t.Run(name, func(t *testing.T) {
			_, db, deps := newTestServer(t, testServerOptions{settle: time.Hour})
			ctx := context.Background()
			conn, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig.Copy())
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			var before, during, after string
			if err := conn.QueryRow(ctx, `show lock_timeout`).Scan(&before); err != nil {
				t.Fatal(err)
			}
			tx, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			s := &server{deps: deps}
			window := s.newRenumberWindow(ctx)
			defer window.finish()
			if err := window.planned(true); err != nil {
				t.Fatal(err)
			}
			if err := window.commit(ctx, tx); err != nil {
				t.Fatal(err)
			}
			if err := tx.QueryRow(ctx, `show lock_timeout`).Scan(&during); err != nil {
				t.Fatal(err)
			}
			if during == before {
				t.Fatalf("the commit's lock_timeout stayed %s", during)
			}
			if commit {
				err = tx.Commit(ctx)
			} else {
				err = tx.Rollback(ctx)
			}
			if err != nil {
				t.Fatal(err)
			}
			next, err := conn.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer next.Rollback(ctx)
			if err := next.QueryRow(ctx, `show lock_timeout`).Scan(&after); err != nil {
				t.Fatal(err)
			}
			if after != before {
				t.Fatalf("lock_timeout %s before, %s in the move, %s in the next transaction", before, during, after)
			}
		})
	}
}

// Once a renumbering move's 5 seconds have ended, an error of its last try answers 409
// RANK_CONTENDED only where it is no refusal of the caller's own: a 400 RANK_INPUT keeps its code,
// and contention, a changed plan or a cancelled wait become the refusal.
func TestARenumberingMovePastItsWindowKeepsTheCodeOfARefusalOfTheCallersOwn(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	spent := &renumberWindow{clock: fake, state: renumberWindowEnded}
	open := &renumberWindow{clock: fake, state: renumberWindowRenumbering}
	input := errorf(apicode.RankInput, "rank neighbor does not exist")
	for _, row := range []struct {
		name   string
		err    error
		window *renumberWindow
		want   apicode.Code
	}{
		{"a rank input refusal after the window", input, spent, apicode.RankInput},
		{"a rank input refusal inside the window", input, open, apicode.RankInput},
		{"a contended key after the window", &boardrank.Contended{Renumber: true}, spent, apicode.RankContended},
		{"a cancelled wait after the window", context.Canceled, spent, apicode.RankContended},
		{"a contended key inside the window", &boardrank.Contended{Renumber: true}, open, apicode.Code{}},
		{"no error after the window", nil, spent, apicode.Code{}},
	} {
		got := spentWindowRefusal(row.err, row.window)
		if row.want == (apicode.Code{}) {
			if got != nil {
				t.Errorf("%s: spentWindowRefusal answers %v, want nil so the loop goes on", row.name, got)
			}
			continue
		}
		answered := row.err
		if got != nil {
			answered = got
		}
		var refusal *apiError
		if !errors.As(answered, &refusal) || refusal.code != row.want {
			t.Errorf("%s: the move answers %v, want the code %s", row.name, answered, row.want.Name())
		}
	}
}
