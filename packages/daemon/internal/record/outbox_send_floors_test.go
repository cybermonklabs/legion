package record

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// These are actual leased retries, copy inserts, explicit drops and finishes. The logical lock
// spans only each database transaction; an open insert proves that a copy cannot escape a floor
// by being allocated before the retry commits.
func TestOutboxSendFloorsSurviveLogicalSendTransitions(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	for _, kind := range []OutboxKind{OutboxKindNotice, OutboxKindRoleMessage} {
		t.Run(string(kind)+"/monotonic-and-stale-lease", func(t *testing.T) {
			st, records := migratedStore(t), NewStore()
			row := OutboxRow{Kind: kind, Issue: "LEGION-208", Payload: []byte(`{}`), NextAt: at, CreatedAt: at}
			if kind == OutboxKindNotice {
				row.Payload = []byte(`{"kind":"pull-request-missing","role":"architect"}`)
			}
			inTx(t, st, func(tx pgx.Tx) { var err error; row.ID, err = records.EnqueueID(ctx, tx, row); must(t, err) })
			read := func() OutboxRow {
				t.Helper()
				got, err := scanOutbox(st.Pool().QueryRow(ctx, "select "+outboxColumns+" from outbox where id=$1", row.ID))
				must(t, err)
				return got
			}
			long := at.Add(2 * time.Hour)
			for _, floor := range []*time.Time{&long, new(at.Add(time.Hour)), nil} {
				current := read()
				inTx(t, st, func(tx pgx.Tx) {
					leased, ok, err := records.ClaimRow(ctx, tx, row.ID, current.NextAt, time.Minute)
					must(t, err)
					if !ok {
						t.Fatal("the pending row was not claimable for evaluation")
					}
					must(t, records.RetryOutbox(ctx, tx, row.ID, leased.LeaseToken, OutboxRetry{NextAt: at.Add(time.Second), RetryAfterAt: floor, LastError: "retry"}))
				})
				got := read()
				if got.RetryAfterAt == nil || !got.RetryAfterAt.Equal(long) || got.NextAt.Before(long) {
					t.Fatalf("%s: retry shortened its live floor: %+v, want %s", t.Name(), got, long)
				}
			}
			inTx(t, st, func(tx pgx.Tx) {
				_, err := tx.Exec(ctx, "update outbox set lease_token='replacement', lease_until=$2 where id=$1", row.ID, long.Add(time.Hour))
				must(t, err)
			})
			before := read()
			inTx(t, st, func(tx pgx.Tx) {
				must(t, records.RetryOutbox(ctx, tx, row.ID, "old", OutboxRetry{NextAt: at, RetryAfterAt: new(long.Add(time.Hour)), LastError: "stale"}))
			})
			if got := read(); !reflect.DeepEqual(got, before) {
				t.Fatalf("stale lease changed row:\n%+v\nwant\n%+v", got, before)
			}
		})
	}
	for _, copyFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("rehold-copy-first-%t", copyFirst), func(t *testing.T) {
			st, records := migratedStore(t), NewStore()
			notice := Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
			row, err := NewOutboxRow("LEGION-208", notice, at)
			must(t, err)
			inTx(t, st, func(tx pgx.Tx) {
				var err error
				row.ID, err = records.EnqueueID(ctx, tx, row)
				must(t, err)
				var ok bool
				row, ok, err = records.ClaimRow(ctx, tx, row.ID, at, time.Minute)
				must(t, err)
				if !ok {
					t.Fatal("no source lease")
				}
			})
			floor := at.Add(time.Hour)
			copy := func(tx pgx.Tx) int64 {
				t.Helper()
				must(t, LockNoticeSend(ctx, tx, row.ID))
				state, err := NoticeSendState(ctx, tx, row.ID)
				must(t, err)
				if state.Ended {
					t.Fatal("active notice is already terminal")
				}
				notice.ResendOf, notice.Resends = row.ID, 1
				queued, err := NewOutboxRow(row.Issue, notice, at)
				must(t, err)
				queued.RetryAfterAt = state.RetryAfterAt
				id, err := records.EnqueueID(ctx, tx, queued)
				must(t, err)
				return id
			}
			var copied int64
			conn := floorOperationConnection(t, st)
			if copyFirst {
				open, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
				must(t, err)
				defer open.Rollback(ctx)
				copied = copy(open)
				finished := make(chan error, 1)
				go func() {
					tx, err := conn.BeginTx(ctx, pgx.TxOptions{})
					if err != nil {
						finished <- err
						return
					}
					defer tx.Rollback(ctx)
					err = records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, OutboxRetry{NextAt: at, RetryAfterAt: &floor, LastError: "429"})
					if err == nil {
						err = tx.Commit(ctx)
					}
					finished <- err
				}()
				awaitFloorOperationLock(t, open, conn.PgConn().PID(), "advisory", "retry to block on the open copy's logical-key lock", finished)
				must(t, open.Commit(ctx))
				must(t, testwait.Receive(t, "retry after the open copy commits", finished))
			} else {
				open, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
				must(t, err)
				defer open.Rollback(ctx)
				must(t, records.RetryOutbox(ctx, open, row.ID, row.LeaseToken, OutboxRetry{NextAt: at, RetryAfterAt: &floor, LastError: "429"}))
				copyDone := make(chan int64, 1)
				copyErr := make(chan error, 1)
				go func() {
					tx, err := conn.BeginTx(ctx, pgx.TxOptions{})
					if err != nil {
						copyErr <- err
						return
					}
					defer tx.Rollback(ctx)
					if err := LockNoticeSend(ctx, tx, row.ID); err != nil {
						copyErr <- err
						return
					}
					state, err := NoticeSendState(ctx, tx, row.ID)
					if err != nil {
						copyErr <- err
						return
					}
					n := notice
					n.ResendOf, n.Resends = row.ID, 1
					queued, err := NewOutboxRow(row.Issue, n, at)
					if err != nil {
						copyErr <- err
						return
					}
					queued.RetryAfterAt = state.RetryAfterAt
					id, err := records.EnqueueID(ctx, tx, queued)
					if err != nil {
						copyErr <- err
						return
					}
					if err := tx.Commit(ctx); err != nil {
						copyErr <- err
						return
					}
					copyDone <- id
					copyErr <- nil
				}()
				awaitFloorOperationLock(t, open, conn.PgConn().PID(), "advisory", "rehold copy to block on retry's logical-key lock", copyErr)
				must(t, open.Commit(ctx))
				must(t, testwait.Receive(t, "rehold copy after retry commits", copyErr))
				copied = testwait.Receive(t, "rehold copy id", copyDone)
			}
			inTx(t, st, func(tx pgx.Tx) {
				state, err := NoticeSendState(ctx, tx, row.ID)
				must(t, err)
				if state.RetryAfterAt == nil || !state.RetryAfterAt.Equal(floor) {
					t.Fatalf("copy/retry lost floor: %+v", state)
				}
				var copiedFloor *time.Time
				must(t, tx.QueryRow(ctx, "select retry_after_at from outbox where id=$1", copied).Scan(&copiedFloor))
				if copiedFloor == nil || !copiedFloor.Equal(floor) {
					t.Fatalf("continuation escaped floor: %v, want %s", copiedFloor, floor)
				}
			})
			// A successful finish is not a terminal telling drop: a legitimate delayed exception
			// can still insert its existing, capped rehold after the floor elapsed.
			inTx(t, st, func(tx pgx.Tx) {
				leased, ok, err := records.ClaimRow(ctx, tx, row.ID, floor, time.Minute)
				must(t, err)
				if !ok {
					t.Fatal("source not due at floor")
				}
				must(t, records.FinishOutbox(ctx, tx, leased.ID, leased.LeaseToken))
				state, err := NoticeSendState(ctx, tx, row.ID)
				must(t, err)
				if state.Ended {
					t.Fatal("successful finish suppressed a legitimate rehold")
				}
			})
			inTx(t, st, func(tx pgx.Tx) { must(t, records.DropOutboxRows(ctx, tx, []int64{copied})) })
			inTx(t, st, func(tx pgx.Tx) {
				state, err := NoticeSendState(ctx, tx, row.ID)
				must(t, err)
				if !state.Ended {
					t.Fatal("telling drop lost logical terminal end")
				}
				// The dropped source's delayed response changes no attempts, due time or floor.
				must(t, records.RetryOutbox(ctx, tx, copied, "deleted", OutboxRetry{NextAt: at, RetryAfterAt: new(floor.Add(time.Hour))}))
			})
		})
	}
	t.Run("leased-sibling-reads-terminal-before-and-after-floor", func(t *testing.T) {
		st, records := migratedStore(t), NewStore()
		var source, sibling OutboxRow
		floor := at.Add(time.Hour)
		inTx(t, st, func(tx pgx.Tx) {
			row, err := NewOutboxRow("LEGION-208", Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, at)
			must(t, err)
			source.ID, err = records.EnqueueID(ctx, tx, row)
			must(t, err)
			n := Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request", ResendOf: source.ID, Resends: 1}
			row, err = NewOutboxRow("LEGION-208", n, at)
			must(t, err)
			row.RetryAfterAt = &floor
			sibling.ID, err = records.EnqueueID(ctx, tx, row)
			must(t, err)
			var ok bool
			sibling, ok, err = records.ClaimRow(ctx, tx, sibling.ID, at, 2*time.Hour)
			must(t, err)
			if !ok {
				t.Fatal("sibling not leased for local evaluation")
			}
		})
		inTx(t, st, func(tx pgx.Tx) { must(t, records.DropOutboxRows(ctx, tx, []int64{source.ID})) })
		inTx(t, st, func(tx pgx.Tx) {
			state, err := records.OutboxSendState(ctx, tx, sibling.ID, sibling.LeaseToken)
			must(t, err)
			if !state.Leased || !state.Ended {
				t.Fatalf("leased continuation lost its lease or terminal gate: %+v", state)
			}
			err = records.RetryOutbox(ctx, tx, sibling.ID, sibling.LeaseToken, OutboxRetry{NextAt: floor.Add(time.Hour)})
			if !errors.Is(err, ErrNoticeEnded) {
				t.Fatalf("terminal retry = %v, want Notice terminal outcome", err)
			}
		})
		// Another run's lease is never deleted by the source's end.
		var count int
		must(t, st.Pool().QueryRow(ctx, "select count(*) from outbox where id=$1 and lease_token=$2", sibling.ID, sibling.LeaseToken).Scan(&count))
		if count != 1 {
			t.Fatal("a telling drop deleted another run's leased continuation")
		}
	})
	t.Run("retry-expedite-orders", func(t *testing.T) {
		for _, retryFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("retry-first-%t", retryFirst), func(t *testing.T) {
				st, records := migratedStore(t), NewStore()
				floor := at.Add(2 * time.Hour)
				later := at.Add(3 * time.Hour)
				var row OutboxRow
				inTx(t, st, func(tx pgx.Tx) {
					var err error
					row, err = NewOutboxRow("LEGION-208", Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, later)
					must(t, err)
					row.ID, err = records.EnqueueID(ctx, tx, row)
					must(t, err)
					var ok bool
					row, ok, err = records.ClaimRow(ctx, tx, row.ID, later, time.Minute)
					must(t, err)
					if !ok {
						t.Fatal("row not claimed")
					}
				})
				staleSnapshot := row
				staleSnapshot.RetryAfterAt = nil
				conn := floorOperationConnection(t, st)
				if retryFirst {
					open, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
					must(t, err)
					defer open.Rollback(ctx)
					must(t, records.RetryOutbox(ctx, open, row.ID, row.LeaseToken, OutboxRetry{NextAt: later, RetryAfterAt: &floor, LastError: "429"}))
					movedCh := make(chan bool, 1)
					errCh := make(chan error, 1)
					go func() {
						var moved bool
						err := store.Transact(ctx, conn, func(ctx context.Context, tx pgx.Tx) error {
							var err error
							moved, err = records.ExpediteOutbox(ctx, tx, staleSnapshot, at)
							return err
						})
						movedCh <- moved
						errCh <- err
					}()
					awaitFloorOperationLock(t, open, conn.PgConn().PID(), "transactionid", "expedite to wait on retry's row lock", errCh)
					must(t, open.Commit(ctx))
					must(t, testwait.Receive(t, "expedite after retry commits", errCh))
					moved := testwait.Receive(t, "expedite moved", movedCh)
					var due time.Time
					var saved *time.Time
					must(t, st.Pool().QueryRow(ctx, `select next_at,retry_after_at from outbox where id=$1`, row.ID).Scan(&due, &saved))
					if !moved || !due.Equal(floor) || saved == nil || !saved.Equal(floor) {
						t.Fatalf("retry-then-expedite = moved %t due %s floor %v, want true/%s/%s", moved, due, saved, floor, floor)
					}
				} else {
					open, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
					must(t, err)
					defer open.Rollback(ctx)
					moved, err := records.ExpediteOutbox(ctx, open, staleSnapshot, at)
					must(t, err)
					if !moved {
						t.Fatal("expedite before retry did not move later row")
					}
					errCh := make(chan error, 1)
					go func() {
						errCh <- store.Transact(ctx, conn, func(ctx context.Context, tx pgx.Tx) error {
							return records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, OutboxRetry{NextAt: at, RetryAfterAt: &floor, LastError: "429"})
						})
					}()
					awaitFloorOperationLock(t, open, conn.PgConn().PID(), "transactionid", "retry to wait on expedite's row lock", errCh)
					must(t, open.Commit(ctx))
					must(t, testwait.Receive(t, "retry after expedite commits", errCh))
					var due time.Time
					var saved *time.Time
					must(t, st.Pool().QueryRow(ctx, `select next_at,retry_after_at from outbox where id=$1`, row.ID).Scan(&due, &saved))
					if !due.Equal(floor) || saved == nil || !saved.Equal(floor) {
						t.Fatalf("expedite-then-retry = due %s floor %v, want %s/%s", due, saved, floor, floor)
					}
				}
			})
		}
	})
	t.Run("lock-orders", func(t *testing.T) {
		t.Run("concurrent-same-key-drops", func(t *testing.T) {
			st, records := migratedStore(t), NewStore()
			var source, copyID int64
			inTx(t, st, func(tx pgx.Tx) {
				row, err := NewOutboxRow("LEGION-208", Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, at)
				must(t, err)
				source, err = records.EnqueueID(ctx, tx, row)
				must(t, err)
				c, err := NewOutboxRow("LEGION-208", Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request", ResendOf: source, Resends: 1}, at)
				must(t, err)
				copyID, err = records.EnqueueID(ctx, tx, c)
				must(t, err)
			})
			open, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
			must(t, err)
			defer open.Rollback(ctx)
			must(t, records.DropOutboxRows(ctx, open, []int64{source}))
			conn := floorOperationConnection(t, st)
			errCh := make(chan error, 1)
			go func() {
				errCh <- store.Transact(ctx, conn, func(ctx context.Context, tx pgx.Tx) error {
					return records.DropOutboxRows(ctx, tx, []int64{copyID})
				})
			}()
			awaitFloorOperationLock(t, open, conn.PgConn().PID(), "advisory", "second same-key drop to wait on first drop's logical-key lock", errCh)
			must(t, open.Commit(ctx))
			must(t, testwait.Receive(t, "second same-key drop after first commits", errCh))
			inTx(t, st, func(tx pgx.Tx) {
				state, err := NoticeSendState(ctx, tx, source)
				must(t, err)
				if !state.Ended {
					t.Fatal("concurrent drops lost terminal marker")
				}
			})
		})
		t.Run("kept-claim-rehold-vs-handover", func(t *testing.T) {
			st, records := migratedStore(t), NewStore()
			ref := "dispatch://LEGION-1/ask/ask-lock"
			kept := KeptDecisions{Decisions: []DecisionMark{{Ref: ref, At: at, Issue: "LEGION-1"}}}
			floor := at.Add(time.Hour)
			var source int64
			inTx(t, st, func(tx pgx.Tx) {
				putRoot(t, ctx, records, tx, "LEGION-1")
				must(t, records.AddParkedDecision(ctx, tx, ParkedDecision{Issue: "LEGION-1", Ref: ref, Decision: DecisionAskAnswered, Actor: "user:alice", At: at}))
				row, err := NewOutboxRow("LEGION-1", Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "tree",
					CatchUp: &CatchUp{Generation: 1, Launch: 1, Decided: ref, Kept: &kept}}, at)
				must(t, err)
				row.RetryAfterAt = &floor
				source, err = records.EnqueueID(ctx, tx, row)
				must(t, err)
				must(t, records.ClaimKeptDecisions(ctx, tx, "LEGION-1", kept, source))
			})
			// Hand-over locks decision rows first; rehold locks decisions BEFORE LockNoticeSend,
			// so both serialize cleanly on decisions with no lock inversion.
			handover, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
			must(t, err)
			defer handover.Rollback(ctx)
			if _, _, err := records.UnclaimedKept(ctx, handover, "LEGION-1"); err != nil {
				t.Fatal(err)
			}
			conn := floorOperationConnection(t, st)
			errCh := make(chan error, 1)
			go func() {
				errCh <- store.Transact(ctx, conn, func(ctx context.Context, tx pgx.Tx) error {
					if err := LockKeptClaims(ctx, tx, source); err != nil {
						return err
					}
					if err := LockNoticeSend(ctx, tx, source); err != nil {
						return err
					}
					state, err := NoticeSendState(ctx, tx, source)
					if err != nil {
						return err
					}
					row, err := NewOutboxRow("LEGION-1", Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "tree",
						ResendOf: source, Resends: 1, CatchUp: &CatchUp{Generation: 1, Launch: 1, Decided: ref, Kept: &kept}}, at)
					if err != nil {
						return err
					}
					row.RetryAfterAt = state.RetryAfterAt
					copyID, err := records.EnqueueID(ctx, tx, row)
					if err != nil {
						return err
					}
					return records.MoveKeptClaims(ctx, tx, source, copyID)
				})
			}()
			awaitFloorOperationLock(t, handover, conn.PgConn().PID(), "transactionid", "rehold to wait on hand-over's kept-decision lock", errCh)
			must(t, handover.Commit(ctx))
			must(t, testwait.Receive(t, "rehold after hand-over commits", errCh))
			var claimedBy int64
			var copyFloor *time.Time
			inTx(t, st, func(tx pgx.Tx) {
				must(t, tx.QueryRow(ctx, `select coalesce(claimed_by, 0) from parked_decisions where issue='LEGION-1' and ref=$1`, ref).Scan(&claimedBy))
				must(t, tx.QueryRow(ctx, `select retry_after_at from outbox where id=$1`, claimedBy).Scan(&copyFloor))
			})
			if claimedBy == 0 || claimedBy == source || copyFloor == nil || !copyFloor.Equal(floor) {
				t.Fatalf("after rehold claimed_by=%d (source %d) floor=%v, want copy with floor %s", claimedBy, source, copyFloor, floor)
			}
		})
	})
}

// floorOperationConnection reserves one backend for the operation whose lock wait the test reads.
func floorOperationConnection(t *testing.T, st *store.Store) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), st.Pool().Config().ConnConfig.Copy())
	must(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// awaitFloorOperationLock watches the operation's own backend, not another database waiter.
func awaitFloorOperationLock(t *testing.T, holder pgx.Tx, pid uint32, locktype, what string, answered <-chan error) {
	t.Helper()
	testwait.Eventually(t, what, func() bool {
		select {
		case err := <-answered:
			t.Fatalf("%s: backend %d answered before queuing behind the held lock: %v", what, pid, err)
		default:
		}
		var waiting bool
		err := holder.QueryRow(t.Context(), `select exists (select 1 from pg_stat_activity
			where pid = $1 and `+lockwaittest.WaitingOn(locktype)+`
			and pg_backend_pid() = any(pg_blocking_pids(pid)))`, pid).Scan(&waiting)
		must(t, err)
		return waiting
	})
}

// A logical end deletes no row of its notice, whether the run that holds a row ends it under its
// lease (EndNotice) or a report of an earlier publish ends it with no row held (EndNoticeSend):
// every row of the notice stays, each to end through its own lease-checked finish. A held row
// keeps its lease and due time; an unleased row is due by the end's moment, a copy waiting out a
// send floor at that moment and the source already due at its own; a row of another notice stays
// as it was; and the notice reads ended.
//
// The control: an end that deletes the notice's unleased rows fails both arms.
func TestALogicalEndLeavesEveryRowOfItsNoticeToItsOwnFinish(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	floor := at.Add(time.Hour)
	ended := at.Add(time.Minute)
	for _, byRun := range []bool{true, false} {
		t.Run(fmt.Sprintf("held-by-a-run-%t", byRun), func(t *testing.T) {
			t.Parallel()
			st, records := migratedStore(t), NewStore()
			notice := Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}
			var source, waiting, other int64
			var held OutboxRow
			inTx(t, st, func(tx pgx.Tx) {
				row, err := NewOutboxRow("LEGION-208", notice, at)
				must(t, err)
				source, err = records.EnqueueID(ctx, tx, row)
				must(t, err)
				copied := notice
				copied.ResendOf, copied.Resends = source, 1
				row, err = NewOutboxRow("LEGION-208", copied, floor)
				must(t, err)
				row.RetryAfterAt = &floor
				waiting, err = records.EnqueueID(ctx, tx, row)
				must(t, err)
				row, err = NewOutboxRow("LEGION-208", notice, floor)
				must(t, err)
				other, err = records.EnqueueID(ctx, tx, row)
				must(t, err)
				if byRun {
					var ok bool
					held, ok, err = records.ClaimRow(ctx, tx, source, at, time.Minute)
					must(t, err)
					if !ok {
						t.Fatal("the source was not leased")
					}
				}
			})
			inTx(t, st, func(tx pgx.Tx) {
				if byRun {
					must(t, records.EndNotice(ctx, tx, held, ended))
					return
				}
				must(t, EndNoticeSend(ctx, tx, source, ended))
			})
			type stands struct {
				due   time.Time
				lease string
			}
			rows := map[int64]stands{}
			read, err := st.Pool().Query(ctx, `select id, next_at, lease_token from outbox`)
			must(t, err)
			for read.Next() {
				var id int64
				var row stands
				must(t, read.Scan(&id, &row.due, &row.lease))
				rows[id] = row
			}
			must(t, read.Err())
			want := map[int64]stands{source: {due: at}, waiting: {due: ended}, other: {due: floor}}
			if byRun {
				want[source] = stands{due: held.NextAt, lease: held.LeaseToken}
			}
			if len(rows) != len(want) {
				t.Fatalf("rows after the end = %+v, want %+v: every row of the notice stays", rows, want)
			}
			for id, row := range want {
				if got, ok := rows[id]; !ok || !got.due.Equal(row.due) || got.lease != row.lease {
					t.Fatalf("row %d after the end = %+v (present %t), want %+v", id, got, ok, row)
				}
			}
			inTx(t, st, func(tx pgx.Tx) {
				state, err := NoticeSendState(ctx, tx, source)
				must(t, err)
				if !state.Ended {
					t.Fatal("the notice does not read ended")
				}
			})
		})
	}
}
