package api

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/listseed"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// kept_values_lock_order_test.go holds the kept values' triggers to one order of the rows they
// lock at a commit: two transactions that each move the same two rows of agent_activity, or of
// user_agent_unread, through writes in opposite orders, and commit at once, both commit. No
// caller retries a deadlock (SQLSTATE 40P01), so the one Postgres breaks would answer 500.
//
// Each round makes the two commits meet: a third transaction holds the kept row the first
// transaction's first write moves, the first commit queues behind it, the second commit takes what
// it can and queues too, and the hold ends. A commit that locked its rows in the order its writes
// came would then hold the row the other waits for while it waits for the other's.

// lockOrderRounds is how many rounds each test runs, every one of which must end with both
// transactions committed.
const lockOrderRounds = 20

// lockOrderWrite is one transaction's writes, which commitBehind commits.
type lockOrderWrite func(ctx context.Context, tx pgx.Tx) error

// commitBehind runs write and commits it, on a connection of its own, while holder's transaction is
// open, and waits until that connection queues behind a lock holder holds. A commit that answers
// first fails t: it never waited on the held row, so the round tested no order. It answers the
// channel the commit's answer arrives on; the connection goes back to the pool once write has
// returned.
func commitBehind(t *testing.T, database *store.Store, holder pgx.Tx, what string, write lockOrderWrite) <-chan error {
	t.Helper()
	ctx := context.Background()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take a connection for %s: %v", what, err)
	}
	pid := conn.Conn().PgConn().PID()
	answered := make(chan error, 1)
	returned := make(chan struct{})
	go func() {
		defer close(returned)
		defer conn.Release()
		answered <- pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error { return write(ctx, tx) })
	}()
	testcleanup.Add(t, func() {
		_ = holder.Rollback(ctx)
		testwait.Receive(t, what+" to return before its connection goes back", returned)
	})
	if answer, early := storetest.WaitForQueuedBehind(t, holder, pid, answered); early {
		t.Fatalf("%s answered (%v) before it queued behind the held row", what, answer)
	}
	return answered
}

// commitInOppositeOrders is one round: holder holds the kept row that first's first write moves.
// It commits first and then second behind it (commitBehind), ends the hold, and answers how many
// of the two commits Postgres broke as a deadlock. Any other failure fails t.
func commitInOppositeOrders(t *testing.T, database *store.Store, holder pgx.Tx, round int, first, second lockOrderWrite) int {
	t.Helper()
	commits := []<-chan error{
		commitBehind(t, database, holder, fmt.Sprintf("round %d's first transaction", round), first),
		commitBehind(t, database, holder, fmt.Sprintf("round %d's second transaction", round), second),
	}
	if err := holder.Rollback(context.Background()); err != nil {
		t.Fatalf("end round %d's hold: %v", round, err)
	}
	deadlocks := 0
	for index, commit := range commits {
		err := testwait.Receive(t, fmt.Sprintf("round %d's transaction %d to commit", round, index+1), commit)
		var pgErr *pgconn.PgError
		switch {
		case err == nil:
		case errors.As(err, &pgErr) && pgErr.Code == "40P01":
			deadlocks++
			t.Logf("round %d: transaction %d: %v", round, index+1, err)
		default:
			t.Fatalf("round %d: transaction %d: %v", round, index+1, err)
		}
	}
	return deadlocks
}

// holdKeptRow begins a transaction and locks in it the one kept row statement selects, failing t
// where there is none: without it the round's commits would wait on nothing.
func holdKeptRow(t *testing.T, database *store.Store, what, statement string, arguments ...any) pgx.Tx {
	t.Helper()
	holder := beginRowTx(t, database)
	var held int
	if err := holder.QueryRow(context.Background(), statement, arguments...).Scan(&held); err != nil {
		t.Fatalf("hold %s: %v", what, err)
	}
	return holder
}

// Two issue closes each withdraw an open ask of session A and one of session B, as a close
// withdraws its issue's open asks (frozen asks.Settle statement), the first A's then B's and the
// second B's then A's, and commit at once: in every round both commit, and agent_activity then
// holds what the live read answers.
func TestTwoClosesWithdrawingTwoSessionsAsksInOppositeOrdersBothCommit(t *testing.T) {
	t.Parallel()
	database, _ := rosterTemplate.open(t)
	sessions := []string{"ses-lock-order-a", "ses-lock-order-b"}
	asks := map[string][]string{}
	for _, session := range sessions {
		for range 2 * lockOrderRounds {
			asks[session] = append(asks[session], insertAskAs(t, database.Pool, listseed.BigIssue, session))
		}
	}
	withdrawn := withdrawnBinds(t)
	withdraw := func(ids ...string) lockOrderWrite {
		return func(ctx context.Context, tx pgx.Tx) error {
			for _, id := range ids {
				if _, err := tx.Exec(ctx, frozenSettleAsk, id, withdrawn.state, withdrawn.keepAnswer, withdrawn.answer,
					withdrawn.keepResolution, withdrawn.resolution, withdrawn.from); err != nil {
					return fmt.Errorf("withdraw ask %s: %w", id, err)
				}
			}
			return nil
		}
	}
	deadlocked := 0
	for round := range lockOrderRounds {
		a, b := asks[sessions[0]], asks[sessions[1]]
		holder := holdKeptRow(t, database, sessions[0]+"'s agent_activity row",
			`select 1 from agent_activity where session_id = $1 for update`, sessions[0])
		if commitInOppositeOrders(t, database, holder, round,
			withdraw(a[2*round], b[2*round]), withdraw(b[2*round+1], a[2*round+1])) > 0 {
			deadlocked++
		}
	}
	if deadlocked > 0 {
		t.Errorf("%d of %d rounds of two closes withdrawing asks of %s and %s in opposite orders deadlocked at their commits", deadlocked, lockOrderRounds, sessions[0], sessions[1])
	}
	requireActivityKept(t, database, "the rounds of withdrawals in opposite orders")
}

// Two transactions each insert s1's reply under alice's direct message and one under bob's, as
// the base build inserts a reply (frozenInsertMessage), the first alice's then bob's and the
// second bob's then alice's, and commit at once: in every round both commit, and user_agent_unread
// then holds what the walk answers.
func TestTwoRepliesToTwoPeopleInOppositeOrdersBothCommit(t *testing.T) {
	t.Parallel()
	rig := newCounterRig(t)
	reply := func(at any, parents ...string) lockOrderWrite {
		return func(ctx context.Context, tx pgx.Tx) error {
			for _, parent := range parents {
				if _, err := tx.Exec(ctx, frozenInsertMessage, uuid.NewString(), nil, sessionActorJSON(counterSession),
					"Answered in opposite orders.", "session:"+counterSession, parent, nil, nil, nil, at); err != nil {
					return fmt.Errorf("insert s1's reply under %s: %w", parent, err)
				}
			}
			return nil
		}
	}
	deadlocked := 0
	for round := range lockOrderRounds {
		at := rig.now(t)
		holder := holdKeptRow(t, rig.database, "alice's user_agent_unread row for s1",
			`select 1 from user_agent_unread where login = 'alice' and session_id = $1 for update`, counterSession)
		if commitInOppositeOrders(t, rig.database, holder, round,
			reply(at, rig.aliceRoot.ID, rig.bobRoot.ID), reply(at, rig.bobRoot.ID, rig.aliceRoot.ID)) > 0 {
			deadlocked++
		}
	}
	if deadlocked > 0 {
		t.Errorf("%d of %d rounds of two transactions replying to alice and bob in opposite orders deadlocked at their commits", deadlocked, lockOrderRounds)
	}
	requireUnreadKept(t, rig.database, "the rounds of replies in opposite orders")
}
