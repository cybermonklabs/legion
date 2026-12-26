package record

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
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
			must(t, store.Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var err error
				row.ID, err = records.EnqueueID(ctx, tx, row)
				return err
			}))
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
			must(t, store.Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				var err error
				row.ID, err = records.EnqueueID(ctx, tx, row)
				must(t, err)
				var ok bool
				row, ok, err = records.ClaimRow(ctx, tx, row.ID, at, time.Minute)
				must(t, err)
				if !ok {
					t.Fatal("no source lease")
				}
				return nil
			}))
			floor := at.Add(time.Hour)
			copy := func(ctx context.Context, tx pgx.Tx) int64 {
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
				finished := make(chan error, 1)
				var id int64
				must(t, store.Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(copyCtx context.Context, open pgx.Tx) error {
					id = copy(copyCtx, open)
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
					return nil
				}))
				copied = id
				must(t, testwait.Receive(t, "retry after the open copy commits", finished))
			} else {
				open, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
				must(t, err)
				defer open.Rollback(ctx)
				must(t, records.RetryOutbox(ctx, open, row.ID, row.LeaseToken, OutboxRetry{NextAt: at, RetryAfterAt: &floor, LastError: "429"}))
				copyDone := make(chan int64, 1)
				copyErr := make(chan error, 1)
				go func() {
					var id int64
					err := store.Transact(pg.InClass(ctx, pg.ClassFacts), conn, func(ctx context.Context, tx pgx.Tx) error {
						if err := LockNoticeSend(ctx, tx, row.ID); err != nil {
							return err
						}
						state, err := NoticeSendState(ctx, tx, row.ID)
						if err != nil {
							return err
						}
						n := notice
						n.ResendOf, n.Resends = row.ID, 1
						queued, err := NewOutboxRow(row.Issue, n, at)
						if err != nil {
							return err
						}
						queued.RetryAfterAt = state.RetryAfterAt
						id, err = records.EnqueueID(ctx, tx, queued)
						return err
					})
					if err == nil {
						copyDone <- id
					}
					copyErr <- err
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
				must(t, records.RetryOutbox(ctx, tx, copied, "deleted", OutboxRetry{NextAt: at, RetryAfterAt: new(floor.Add(time.Hour))}))
			})
		})
	}
	t.Run("leased-sibling-reads-terminal-before-and-after-floor", func(t *testing.T) {
		st, records := migratedStore(t), NewStore()
		var source, sibling OutboxRow
		floor := at.Add(time.Hour)
		must(t, store.Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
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
			return nil
		}))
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
				must(t, store.Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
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
					return nil
				}))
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
			must(t, store.Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				row, err := NewOutboxRow("LEGION-208", Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, at)
				must(t, err)
				source, err = records.EnqueueID(ctx, tx, row)
				must(t, err)
				c, err := NewOutboxRow("LEGION-208", Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request", ResendOf: source, Resends: 1}, at)
				must(t, err)
				copyID, err = records.EnqueueID(ctx, tx, c)
				must(t, err)
				return nil
			}))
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
			must(t, store.Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				putRoot(t, ctx, records, tx, "LEGION-1")
				must(t, records.AddParkedDecision(ctx, tx, ParkedDecision{Issue: "LEGION-1", Ref: ref, Decision: DecisionAskAnswered, Actor: "user:alice", At: at}))
				row, err := NewOutboxRow("LEGION-1", Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: "tree",
					CatchUp: &CatchUp{Generation: 1, Launch: 1, Decided: ref, Kept: &kept}}, at)
				must(t, err)
				row.RetryAfterAt = &floor
				source, err = records.EnqueueID(ctx, tx, row)
				must(t, err)
				must(t, records.ClaimKeptDecisions(ctx, tx, "LEGION-1", kept, source))
				return nil
			}))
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

func floorOperationConnection(t *testing.T, st *store.Store) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(t.Context(), st.Pool().Config().ConnConfig.Copy())
	must(t, err)
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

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
// keeps its lease and due time; an unleased row that sent nothing is due by the end's moment, a
// copy waiting out a send floor at that moment and the source already due at its own; a row of
// another notice stays as it was; and the notice reads ended.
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
			must(t, store.Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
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
				return nil
			}))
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

// A logical end makes due, at its moment, exactly the unleased rows of its notice that it stops
// (OutboxSendState.EndStops): a row that sent nothing, a row whose answer is not stored, handled or
// recorded, and a row whose unknown answer is past the stream's duplicate window, also an end one
// nanosecond past it, which the database stores only to the microsecond. A row whose kept first
// publish has an unknown answer sent within the window keeps its next evaluation: the end does not
// move it before its ordinary retry time.
//
// The control: an end that makes every unleased row due fails each row within the window, and a
// window start truncated to the microsecond fails the row one nanosecond past it.
func TestALogicalEndMakesDueOnlyTheRowsItStops(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	ended := time.Now().UTC().Truncate(time.Microsecond)
	created := ended.Add(-time.Hour)
	backoff := ended.Add(4 * time.Second)
	sentAt := func(at time.Time) string { return at.Format(time.RFC3339Nano) }
	for _, tc := range []struct {
		name  string
		first map[string]any
		after time.Duration
		stops bool
	}{
		{"no first publish", nil, 0, true},
		{"sending", map[string]any{"answer": answerSending, "sent_at": sentAt(created)}, 0, false},
		{"maybe_stored at the end of its window", map[string]any{"answer": answerMaybeStored, "sent_at": sentAt(ended.Add(-RecoveryWindow))}, 0, false},
		{"maybe_stored past its window", map[string]any{"answer": answerMaybeStored, "sent_at": sentAt(ended.Add(-RecoveryWindow - time.Microsecond))}, 0, true},
		{"maybe_stored one nanosecond past its window", map[string]any{"answer": answerMaybeStored, "sent_at": sentAt(ended.Add(-RecoveryWindow))}, time.Nanosecond, true},
		{"no answer, kept by an earlier build", map[string]any{}, 0, false},
		{"not_stored", map[string]any{"answer": answerNotStored, "sent_at": sentAt(created)}, 0, true},
		{"handled", map[string]any{"answer": answerHandled, "sent_at": sentAt(created)}, 0, true},
		{"notice_recorded", map[string]any{"answer": answerSending, "sent_at": sentAt(created), "notice_recorded": true}, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var id int64
			must(t, store.Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				row, err := NewOutboxRow("LEGION-208", Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, backoff)
				must(t, err)
				row.CreatedAt = created
				id, err = records.EnqueueID(ctx, tx, row)
				must(t, err)
				if tc.first == nil {
					return nil
				}
				first := map[string]any{"message": "pull-request-missing on LEGION-208", "payload": `{"kind":"pull-request-missing"}`, "dedupe_key": "legion-outbox:208"}
				maps.Copy(first, tc.first)
				encoded, err := json.Marshal(first)
				must(t, err)
				_, err = tx.Exec(ctx, `update outbox set first_publish = $2::jsonb where id = $1`, id, string(encoded))
				must(t, err)
				return nil
			}))
			at := ended.Add(tc.after)
			inTx(t, st, func(tx pgx.Tx) { must(t, EndNoticeSend(ctx, tx, id, at)) })
			var due time.Time
			var state OutboxSendState
			inTx(t, st, func(tx pgx.Tx) {
				must(t, tx.QueryRow(ctx, `select next_at from outbox where id = $1`, id).Scan(&due))
				var err error
				state, err = records.OutboxSendState(ctx, tx, id, "")
				must(t, err)
			})
			if stops := state.EndStops(at) != nil; stops != tc.stops {
				t.Fatalf("the end stops the row: %t, want %t", stops, tc.stops)
			}
			want := backoff
			if tc.stops {
				want = ended
			}
			if !due.Equal(want) {
				t.Fatalf("the row is due at %s after the end at %s, want %s: the end makes due exactly the rows it stops", due, at, want)
			}
		})
	}
}

// What a row knows of the listener's answer to its kept first publish (AnswerClass) follows every
// send and every answer on the row's first_publish alone, so a fresh process reads it: each state
// (no first publish, "sending", "maybe_stored", "not_stored", "handled", notice_recorded, and a
// first publish kept with no answer by an earlier build) meets each write (the keep before a send,
// a retry the listener's 429 sender_rate_limited marks, an ordinary retry, the row's own end under
// its lease, and the record of its role notice) and leaves the answer, the first send's time and
// the class OutboxSendState reads. A retry of an ended notice's row whose answer is unknown reads
// its recovery window against the retry's now: it is refused with no now, takes the ordinary retry
// within the window and is ended past it; a retry of a row whose notice has not ended takes the
// ordinary retry with no now.
func TestTheAnswerOfAKeptFirstPublishFollowsEverySendAndAnswer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	sent := time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC)
	now := sent.Add(time.Hour)
	first := FirstPublish{Message: "pull-request-missing on LEGION-208", Payload: `{"kind":"pull-request-missing"}`, DedupeKey: "legion-outbox:208"}
	type kept struct {
		answer   string
		recorded bool
		sentAt   time.Time
	}
	at := func(answer string, recorded bool, sentAt time.Time) *kept {
		return &kept{answer: answer, recorded: recorded, sentAt: sentAt}
	}
	issues := 300
	leased := func(t *testing.T, from *kept) OutboxRow {
		t.Helper()
		issues++
		row, err := NewOutboxRow(fmt.Sprintf("LEGION-%d", issues), Notice{Kind: "pull-request-missing", Role: claim.RoleArchitect, Reason: "no pull request"}, sent)
		must(t, err)
		must(t, store.Transact(pg.InClass(ctx, pg.ClassFacts), st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
			row.ID, err = records.EnqueueID(ctx, tx, row)
			must(t, err)
			var ok bool
			row, ok, err = records.ClaimRow(ctx, tx, row.ID, now, time.Hour)
			must(t, err)
			if !ok {
				t.Fatalf("setup: row %d was not leased", row.ID)
			}
			if from == nil {
				return nil
			}
			state := map[string]any{"message": first.Message, "payload": first.Payload, "dedupe_key": first.DedupeKey}
			if from.answer != "" {
				state["answer"] = from.answer
			}
			if !from.sentAt.IsZero() {
				state["sent_at"] = from.sentAt.Format(time.RFC3339Nano)
			}
			if from.recorded {
				state["notice_recorded"] = true
			}
			encoded, err := json.Marshal(state)
			must(t, err)
			_, err = tx.Exec(ctx, `update outbox set first_publish = $2::jsonb where id = $1`, row.ID, string(encoded))
			must(t, err)
			return nil
		}))
		return row
	}
	read := func(t *testing.T, id int64) (*kept, OutboxSendState) {
		t.Helper()
		var held bool
		var answer string
		var recorded bool
		var sentAt *time.Time
		var created time.Time
		must(t, st.Pool().QueryRow(ctx, `select first_publish is not null, coalesce(first_publish->>'answer', ''),
			coalesce(first_publish ? 'notice_recorded', false), (first_publish->>'sent_at')::timestamptz, created_at
			from outbox where id = $1`, id).Scan(&held, &answer, &recorded, &sentAt, &created))
		var state OutboxSendState
		inTx(t, st, func(tx pgx.Tx) {
			var err error
			state, err = records.OutboxSendState(ctx, tx, id, "")
			must(t, err)
		})
		if !held {
			return nil, state
		}
		got := &kept{answer: answer, recorded: recorded}
		if sentAt != nil {
			got.sentAt = sentAt.UTC()
		}
		if want := cmp.Or(got.sentAt, created); !state.SentAt.Equal(want) {
			t.Fatalf("row %d reads its first send at %s, want %s: its sent_at, else its created_at", id, state.SentAt, want)
		}
		return got, state
	}
	writes := []struct {
		name  string
		write func(t *testing.T, tx pgx.Tx, row OutboxRow)
	}{
		{"the keep before a send", func(t *testing.T, tx pgx.Tx, row OutboxRow) {
			sends, err := records.KeepFirstPublish(ctx, tx, row.ID, row.LeaseToken, first, now)
			must(t, err)
			if sends != first {
				t.Fatalf("the keep answered %+v, want the bytes %+v", sends, first)
			}
		}},
		{"a retry of the listener's 429 sender_rate_limited", func(t *testing.T, tx pgx.Tx, row OutboxRow) {
			must(t, records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, OutboxRetry{NextAt: now, Now: now, NotStored: true, LastError: "429 sender_rate_limited"}))
		}},
		{"an ordinary retry", func(t *testing.T, tx pgx.Tx, row OutboxRow) {
			must(t, records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, OutboxRetry{NextAt: now, Now: now, LastError: "503 maybe_stored"}))
		}},
		{"the row's own end under its lease", func(t *testing.T, tx pgx.Tx, row OutboxRow) {
			must(t, records.EndNotice(ctx, tx, row, now))
		}},
		{"the record of its role notice", func(t *testing.T, tx pgx.Tx, row OutboxRow) {
			_, err := AcceptRoleNotice(ctx, tx, row)
			must(t, err)
		}},
	}
	unsent, unknown, notStored, handled, recorded := AnswerUnsent, AnswerUnknown, AnswerNotStored, AnswerHandled, AnswerRecorded
	for _, tc := range []struct {
		state string
		from  *kept
		reads AnswerClass
		after [5]*kept
		class [5]AnswerClass
	}{
		{"none", nil, unsent,
			[5]*kept{at("sending", false, now), nil, nil, nil, nil},
			[5]AnswerClass{unknown, unsent, unsent, unsent, unsent}},
		{"sending", at("sending", false, sent), unknown,
			[5]*kept{at("maybe_stored", false, sent), at("not_stored", false, sent), at("sending", false, sent), at("handled", false, sent), at("sending", true, sent)},
			[5]AnswerClass{unknown, notStored, unknown, handled, recorded}},
		{"maybe_stored", at("maybe_stored", false, sent), unknown,
			[5]*kept{at("maybe_stored", false, sent), at("maybe_stored", false, sent), at("maybe_stored", false, sent), at("handled", false, sent), at("maybe_stored", true, sent)},
			[5]AnswerClass{unknown, unknown, unknown, handled, recorded}},
		{"not_stored", at("not_stored", false, sent), notStored,
			[5]*kept{at("sending", false, now), at("not_stored", false, sent), at("not_stored", false, sent), at("handled", false, sent), at("not_stored", true, sent)},
			[5]AnswerClass{unknown, notStored, notStored, handled, recorded}},
		{"handled", at("handled", false, sent), handled,
			[5]*kept{at("handled", false, sent), at("handled", false, sent), at("handled", false, sent), at("handled", false, sent), at("handled", true, sent)},
			[5]AnswerClass{handled, handled, handled, handled, recorded}},
		{"notice_recorded", at("sending", true, sent), recorded,
			[5]*kept{at("maybe_stored", true, sent), at("not_stored", true, sent), at("sending", true, sent), at("handled", true, sent), at("sending", true, sent)},
			[5]AnswerClass{recorded, recorded, recorded, recorded, recorded}},
		{"no_answer_key", at("", false, time.Time{}), unknown,
			[5]*kept{at("maybe_stored", false, time.Time{}), at("", false, time.Time{}), at("", false, time.Time{}), at("handled", false, time.Time{}), at("", true, time.Time{})},
			[5]AnswerClass{unknown, unknown, unknown, handled, recorded}},
	} {
		for i, write := range writes {
			t.Run(tc.state+"/"+write.name, func(t *testing.T) {
				row := leased(t, tc.from)
				if _, state := read(t, row.ID); state.Answer != tc.reads {
					t.Fatalf("setup: row %d in state %s reads the class %d, want %d", row.ID, tc.state, state.Answer, tc.reads)
				}
				inTx(t, st, func(tx pgx.Tx) { write.write(t, tx, row) })
				got, state := read(t, row.ID)
				if want := tc.after[i]; (got == nil) != (want == nil) || got != nil &&
					(got.answer != want.answer || got.recorded != want.recorded || !got.sentAt.Equal(want.sentAt)) {
					t.Fatalf("%s on %s left the first publish %+v, want %+v", write.name, tc.state, got, want)
				}
				if state.Answer != tc.class[i] {
					t.Fatalf("%s on %s left the class %d, want %d", write.name, tc.state, state.Answer, tc.class[i])
				}
			})
		}
	}
	retried := func(t *testing.T, row OutboxRow, retry OutboxRetry) error {
		t.Helper()
		tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
		must(t, err)
		defer tx.Rollback(ctx)
		if err := records.RetryOutbox(ctx, tx, row.ID, row.LeaseToken, retry); err != nil {
			return err
		}
		must(t, tx.Commit(ctx))
		return nil
	}
	ended := func(t *testing.T, row OutboxRow) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) { must(t, EndNoticeSend(ctx, tx, row.ID, now)) })
	}
	attempts := func(t *testing.T, row OutboxRow) (int, string) {
		t.Helper()
		var tries int
		var lease string
		must(t, st.Pool().QueryRow(ctx, `select attempts, lease_token from outbox where id = $1`, row.ID).Scan(&tries, &lease))
		return tries, lease
	}
	t.Run("an ended row whose answer is unknown, with no now, is refused", func(t *testing.T) {
		row := leased(t, at("sending", false, sent))
		ended(t, row)
		if err := retried(t, row, OutboxRetry{NextAt: now, LastError: "503"}); err == nil || errors.Is(err, ErrNoticeEnded) {
			t.Fatalf("the retry with no now = %v, want it refused, not the notice's end: its recovery window cannot be read", err)
		}
		if tries, lease := attempts(t, row); tries != 0 || lease != row.LeaseToken {
			t.Fatalf("the refused retry left attempts %d and lease %q, want none recorded and the lease %q", tries, lease, row.LeaseToken)
		}
	})
	t.Run("a row whose notice has not ended, with no now, takes the ordinary retry", func(t *testing.T) {
		row := leased(t, at("sending", false, sent))
		must(t, retried(t, row, OutboxRetry{NextAt: now, LastError: "503"}))
		if tries, lease := attempts(t, row); tries != 1 || lease != "" {
			t.Fatalf("the retry left attempts %d and lease %q, want one attempt and the lease freed", tries, lease)
		}
	})
	t.Run("an ended row whose answer is unknown takes the ordinary retry within its window", func(t *testing.T) {
		row := leased(t, at("maybe_stored", false, sent))
		ended(t, row)
		must(t, retried(t, row, OutboxRetry{NextAt: now, Now: sent.Add(RecoveryWindow), LastError: "503"}))
		if tries, lease := attempts(t, row); tries != 1 || lease != "" {
			t.Fatalf("the retry left attempts %d and lease %q, want one attempt and the lease freed", tries, lease)
		}
	})
	t.Run("an ended row whose answer is unknown is ended past its window", func(t *testing.T) {
		row := leased(t, at("maybe_stored", false, sent))
		ended(t, row)
		var passed RecoveryWindowPassed
		err := retried(t, row, OutboxRetry{NextAt: now, Now: sent.Add(RecoveryWindow + time.Second), LastError: "503"})
		if !errors.As(err, &passed) || !errors.Is(err, ErrNoticeEnded) || !passed.SentAt.Equal(sent) {
			t.Fatalf("the retry past the window = %v, want the notice's end past the window of the first send at %s", err, sent)
		}
	})
}
