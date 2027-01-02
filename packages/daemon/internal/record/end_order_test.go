package record

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

var endedIssue = Issue{Key: "LEGION-207", Tree: "LEGION-207", Project: "LEGION", Generation: 1}

func endRow(t *testing.T, issue Issue, op SuperviseOp) OutboxRow {
	t.Helper()
	request := SuperviseRequest{Op: op, Tree: issue.Tree, Role: claim.RoleImplementer, Generation: uint64(issue.Generation)}
	if op == "tree_close" {
		request.Linger = 1
	}
	row, err := NewOutboxRow(issue.Key, request, time.Now().UTC())
	must(t, err)
	return row
}

func unorderedEnd(t *testing.T, row OutboxRow) bool {
	t.Helper()
	var request SuperviseRequest
	must(t, json.Unmarshal(row.Payload, &request))
	return request.Unordered
}

// TestATaskStartWaitsForAnEndThatHasItsNumber holds a transaction open that has written the end of a worker, under each
// lock that such a write can hold. A start placed meanwhile must wait for it: without the wait, the start would take the
// later number without having read what the end decided.
func TestATaskStartWaitsForAnEndThatHasItsNumber(t *testing.T) {
	t.Parallel()
	for _, writer := range []struct {
		name string
		open func(context.Context, store.TxPool, string, func(context.Context, pgx.Tx) error) error
	}{
		{"the lock of the issue's tree", func(ctx context.Context, pool store.TxPool, issue string, write func(context.Context, pgx.Tx) error) error {
			return store.TransactScoped(ctx, pool, "end a worker", treelock.ForIssues(issue), write)
		}},
		{"the barrier of the project", func(ctx context.Context, pool store.TxPool, _ string, write func(context.Context, pgx.Tx) error) error {
			return store.TransactScoped(ctx, pool, "end a worker", treelock.Exclusive(), write)
		}},
		{"the lock of admission", func(ctx context.Context, pool store.TxPool, _ string, write func(context.Context, pgx.Tx) error) error {
			return store.TransactAdmission(ctx, pool, write)
		}},
	} {
		t.Run(writer.name, func(t *testing.T) {
			t.Parallel()
			st, records, issue := migratedStore(t), NewStore(), endedIssue
			inTx(t, st, func(tx pgx.Tx) { putRoot(t, context.Background(), records, tx, issue.Key) })
			written, held, ended := make(chan int64, 1), make(chan struct{}), make(chan error, 1)
			release := sync.OnceFunc(func() { close(held) })
			t.Cleanup(release)
			go func() {
				ended <- writer.open(t.Context(), st.Pool(), issue.Key, func(ctx context.Context, tx pgx.Tx) error {
					id, err := records.EnqueueID(ctx, tx, endRow(t, issue, "end_session"))
					if err != nil {
						return err
					}
					written <- id
					<-held
					return nil
				})
			}()
			var end int64
			select {
			case end = <-written:
			case err := <-ended:
				t.Fatalf("the end was not written: %v", err)
			}
			type answer struct {
				place store.TaskStartPlace
				err   error
			}
			placed := make(chan answer, 1)
			go func() {
				place, err := st.PlaceTaskStart(t.Context(), strings.ToLower(issue.Project), issue.Key, time.Hour)
				placed <- answer{place, err}
			}()
			waits := func() bool {
				if st.Pool().FactGateWaiting() > 0 {
					return true
				}
				var waiting int
				must(t, st.Pool().QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.WaitingOn("advisory")).Scan(&waiting))
				return waiting > 0
			}
			if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { return len(placed) > 0 || waits() }) {
				t.Fatal("the start neither took its place nor waited for the end")
			}
			if len(placed) > 0 {
				got := <-placed
				t.Fatalf("the start took its place %+v (%v) while the end %d was open; want it to wait", got.place, got.err, end)
			}
			release()
			must(t, testwait.Receive(t, "the commit of the end", ended))
			got := testwait.Receive(t, "the place of the start", placed)
			if got.err != nil || got.place.Row <= end || got.place.Tree != issue.Tree {
				t.Fatalf("the start took its place %+v (%v), want a number later than the end's %d in tree %s", got.place, got.err, end, issue.Tree)
			}
			var later int64
			must(t, writer.open(t.Context(), st.Pool(), issue.Key, func(ctx context.Context, tx pgx.Tx) (err error) {
				later, err = records.EnqueueID(ctx, tx, endRow(t, issue, "end_session"))
				return err
			}))
			if later <= got.place.Row {
				t.Fatalf("an end written after the start took the number %d, want one later than the start's %d", later, got.place.Row)
			}
		})
	}
}

// TestATaskStartStandsBehindNoLongPass holds the lock that a start needs for longer than the start waits. The start goes
// on in its tree with no number, so an end that was written before it can still end its worker.
func TestATaskStartStandsBehindNoLongPass(t *testing.T) {
	t.Parallel()
	for name, hold := range map[string]func(context.Context, store.TxPool, func(context.Context, pgx.Tx) error) error{
		"the barrier of the project": func(ctx context.Context, pool store.TxPool, pass func(context.Context, pgx.Tx) error) error {
			return store.TransactScoped(ctx, pool, "a long pass", treelock.Exclusive(), pass)
		},
		"the lock of admission": store.TransactAdmission,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st, records, issue := migratedStore(t), NewStore(), endedIssue
			inTx(t, st, func(tx pgx.Tx) { putRoot(t, context.Background(), records, tx, issue.Key) })
			must(t, hold(t.Context(), st.Pool(), func(context.Context, pgx.Tx) error {
				place, err := st.PlaceTaskStart(t.Context(), strings.ToLower(issue.Project), issue.Key, 200*time.Millisecond)
				if want := (store.TaskStartPlace{Tree: issue.Tree}); err != nil || place != want {
					t.Errorf("the start beside a long pass = %+v (%v), want %+v", place, err, want)
				}
				return nil
			}))
			place, err := st.PlaceTaskStart(t.Context(), strings.ToLower(issue.Project), issue.Key, time.Hour)
			if err != nil || place.Row == 0 {
				t.Fatalf("control: the start after the pass = %+v (%v), want a number", place, err)
			}
		})
	}
}

// TestAnEndUnderNoLockIsNeverLost writes ends in a transaction that holds no lock which orders them. A test fails there.
// A deployment writes the end and marks it, so that it ends its worker whatever number the worker's last start has.
func TestAnEndUnderNoLockIsNeverLost(t *testing.T) {
	t.Parallel()
	st, issue := migratedStore(t), endedIssue
	inTx(t, st, func(tx pgx.Tx) { putRoot(t, context.Background(), NewStore(), tx, issue.Key) })
	for _, op := range []SuperviseOp{"end_session", "step_stop", "issue_close", "tree_close"} {
		row := endRow(t, issue, op)
		must(t, store.Transact(pg.InClass(t.Context(), pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			if _, err := NewStore().EnqueueID(ctx, tx, row); !errors.Is(err, treelock.ErrNotRunner) {
				t.Errorf("the unlocked %s in a test = %v, want it refused", op, err)
			}
			marked, err := orderEnd(ctx, tx, row, false)
			if err != nil || !unorderedEnd(t, marked) {
				t.Errorf("the unlocked %s in a deployment = %s (%v), want it written and marked", op, marked.Payload, err)
			}
			marked, err = orderEnd(context.Background(), tx, row, true)
			if err != nil || !unorderedEnd(t, marked) {
				t.Errorf("the %s of a test that opened its own transaction = %s (%v), want it written and marked", op, marked.Payload, err)
			}
			return nil
		}))
	}
	must(t, store.Transact(t.Context(), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := NewStore().EnqueueID(ctx, tx, endRow(t, issue, "start")); err != nil {
			t.Errorf("a row that ends no worker = %v, want it written under no lock", err)
		}
		return nil
	}))
	must(t, store.TransactScoped(t.Context(), st.Pool(), "end a worker", treelock.ForIssues(issue.Key), func(ctx context.Context, tx pgx.Tx) error {
		if row, err := orderEnd(ctx, tx, endRow(t, issue, "end_session"), false); err != nil || unorderedEnd(t, row) {
			t.Errorf("control: an end under the lock of its tree = %s (%v), want no mark", row.Payload, err)
		}
		return nil
	}))
}
