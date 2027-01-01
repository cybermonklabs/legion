package logindb

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Write is a statement that writes the row of Session in Table, and no other row. Read takes the
// statement's answer. It is called again where the statement goes out again, and what it read may be looked at
// only once Send has answered no error: a batch that its writer has left can still be reading.
type Write struct {
	Table, Session string
	SQL            string
	Args           []any
	Read           func(pgx.BatchResults) error
}

// Send makes the write and answers once it is committed. It goes out together with the writes that wait in
// with, or alone on pool where with is nil.
//
// A batch that failed says nothing about the writes in it: one bad statement ends it for all, and a
// connection that was lost can have committed. So each goes out once more, alone, as a question of its own
// (Ask). A statement has to bear that: over the row that its first try stored, it has to answer as it would
// for the session's next sign-in.
func (w Write) Send(ctx context.Context, pool *pgxpool.Pool, with *Writes) error {
	if with != nil {
		waiting, end, err := Wait(ctx)
		if err != nil {
			return err
		}
		_, err = with.together.Ask(waiting, w)
		late := waiting.Err() != nil
		end()
		if err == nil || late {
			return err
		}
	}
	asking, end, err := Ask(ctx)
	if err != nil {
		return err
	}
	defer end()
	return finish(pool.SendBatch(asking, batchOf(w)), w)
}

const boundTheLocks = `select set_config('lock_timeout', '50ms', true)`

// Writes has the writes that wait at the same moment go out in one transaction, one transaction at a time, so
// that they wait for the disk one time together. Who waits, who leaves and when a batch goes out is as in
// Together. No write is answered before the commit of its batch.
//
// The writes of a batch lock their rows in the order of Table and then Session, whichever copy of the service
// sends them, so two batches cannot wait for each other. Whatever else locks several of these rows in one
// transaction has to take them in this order or to skip the locked ones. A batch gives up on a lock that it
// does not get soon, since all the others in it wait too: the write that needs the lock then waits alone.
//
// Its pool has to be READ COMMITTED, as those of OpenPool are: each statement has to see what was committed
// before it began, not before its batch began.
type Writes struct{ together *Together[Write, struct{}] }

// NewWrites has its batches go out on pool.
func NewWrites(pool *pgxpool.Pool) *Writes { return &Writes{NewTogether(pool, 1, sendInOrder)} }

// PrepareWrites prepares the statement that each batch begins with on conn, so that no batch waits for more
// than its one answer.
func PrepareWrites(ctx context.Context, conn *pgx.Conn) error {
	if _, err := conn.Prepare(ctx, boundTheLocks, boundTheLocks); err != nil {
		return fmt.Errorf("logindb: prepare the statement that a batch begins with: %w", err)
	}
	return nil
}

func sendInOrder(ctx context.Context, conn *pgxpool.Conn, writes []Write) ([]struct{}, error) {
	slices.SortStableFunc(writes, func(one, other Write) int {
		return cmp.Or(cmp.Compare(one.Table, other.Table), cmp.Compare(one.Session, other.Session))
	})
	all := append([]Write{{SQL: boundTheLocks, Read: func(results pgx.BatchResults) error {
		_, err := results.Exec()
		return err
	}}}, writes...)
	return make([]struct{}, len(writes)), finish(conn.SendBatch(ctx, batchOf(all...)), all...)
}

func batchOf(writes ...Write) *pgx.Batch {
	all := &pgx.Batch{}
	for _, one := range writes {
		all.Queue(one.SQL, one.Args...)
	}
	return all
}

func finish(results pgx.BatchResults, writes ...Write) (err error) {
	for _, one := range writes {
		if err == nil {
			err = one.Read(results)
		}
	}
	if closed := results.Close(); err == nil {
		err = closed
	}
	return err
}
