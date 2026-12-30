package logindb

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Write is a statement that writes the row of Session in Table, and no other row. Read takes the
// statement's answer. It is called again where the statement goes out again, and what it read counts only
// once Send has answered no error.
type Write struct {
	Table, Session string
	SQL            string
	Args           []any
	Read           func(pgx.BatchResults) error
}

// Row is the Read of a statement that answers one row, which it scans into into.
func Row(into ...any) func(pgx.BatchResults) error {
	return func(results pgx.BatchResults) error { return results.QueryRow().Scan(into...) }
}

// Send makes the write and answers once it is committed. It goes out together with the writes that wait in
// with, or alone on pool where with is nil.
//
// A batch that failed says nothing about the writes in it: one bad statement ends it for all, and a
// connection that was lost can have committed. So each goes out once more, alone, as a question of its own
// (Ask). A statement has to bear that: over the row that its first try stored, it has to answer as it would for the
// session's next sign-in.
func (w Write) Send(ctx context.Context, pool *pgxpool.Pool, with *Writes) error {
	if with != nil {
		waiting, end, err := Wait(ctx)
		if err != nil {
			return err
		}
		err = with.send(waiting, w)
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
	return finish(pool.SendBatch(asking, together(w)), w)
}

const batchesAtOnce = 1

const boundTheLocks = `select set_config('lock_timeout', '50ms', true)`

// Writes has the writes that wait for a connection at the same moment go out in one transaction, so that
// they wait for the disk one time together. No timer holds a write back: one that finds no batch under way
// goes out at once, and those that come while a batch is under way are the next one.
//
// No write is answered before the commit of its batch. A write whose ctx ends leaves: its answer is the end
// of its ctx, and the batch goes on for the others until none of them waits any more.
//
// The writes of a batch lock their rows in the order of Table and then Session, whichever copy of the service
// sends them, so two batches cannot wait for each other. Whatever else locks several of these rows in one
// transaction has to take them in this order or to skip the locked ones. A batch gives up on a lock that it
// does not get soon, since all the others in it wait too: the write that needs the lock then waits alone.
//
// Its pool has to be READ COMMITTED, as those of OpenPool are: each statement has to see what was committed
// before it began, not before its batch began.
type Writes struct {
	pool *pgxpool.Pool

	mu      sync.Mutex
	running int
	next    *batch
}

type batch struct {
	ctx    context.Context
	end    context.CancelFunc
	writes []*waiting
	left   int
}

type waiting struct {
	Write
	in       *batch
	answered chan error
}

// NewWrites has its batches go out on pool.
func NewWrites(pool *pgxpool.Pool) *Writes { return &Writes{pool: pool} }

// PrepareWrites prepares the statement that each batch begins with on conn, so that no batch waits for more
// than its one answer.
func PrepareWrites(ctx context.Context, conn *pgx.Conn) error {
	if _, err := conn.Prepare(ctx, boundTheLocks, boundTheLocks); err != nil {
		return fmt.Errorf("logindb: prepare the statement that a batch begins with: %w", err)
	}
	return nil
}

func (w *Writes) send(ctx context.Context, one Write) error {
	mine := w.join(one)
	select {
	case err := <-mine.answered:
		return err
	case <-ctx.Done():
		w.leave(mine)
		return ctx.Err()
	}
}

func (w *Writes) join(one Write) *waiting {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.next == nil {
		w.next = &batch{}
		w.next.ctx, w.next.end = context.WithCancel(context.Background())
	}
	mine := &waiting{Write: one, in: w.next, answered: make(chan error, 1)}
	w.next.writes = append(w.next.writes, mine)
	w.next.left++
	if w.running < batchesAtOnce {
		w.running++
		go w.run()
	}
	return mine
}

func (w *Writes) leave(mine *waiting) {
	w.mu.Lock()
	defer w.mu.Unlock()
	b, open := mine.in, mine.in == w.next
	if b.left--; b.left == 0 {
		b.end()
	}
	switch {
	case open && b.left == 0:
		w.next = nil
	case open:
		b.writes = slices.DeleteFunc(b.writes, func(one *waiting) bool { return one == mine })
	}
}

func (w *Writes) run() {
	var conn *pgxpool.Conn
	for b := w.open(); b != nil; b = w.open() {
		var err error
		if conn == nil {
			conn, err = w.pool.Acquire(b.ctx)
		}
		if b = w.close(b, err != nil); b == nil {
			continue
		}
		if err == nil {
			err = b.send(conn)
		}
		b.answer(err)
		if conn != nil && conn.Conn().IsClosed() {
			conn.Release()
			conn = nil
		}
	}
	if conn != nil {
		conn.Release()
	}
}

func (w *Writes) open() *batch {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.next == nil {
		w.running--
	}
	return w.next
}

func (w *Writes) close(b *batch, noOther bool) *batch {
	w.mu.Lock()
	defer w.mu.Unlock()
	if noOther && w.next != b {
		return nil
	}
	b, w.next = w.next, nil
	return b
}

func (b *batch) answer(err error) {
	b.end()
	for _, one := range b.writes {
		one.answered <- err
	}
}

func (b *batch) send(conn *pgxpool.Conn) error {
	slices.SortStableFunc(b.writes, func(one, other *waiting) int {
		return cmp.Or(cmp.Compare(one.Table, other.Table), cmp.Compare(one.Session, other.Session))
	})
	writes := []Write{{SQL: boundTheLocks, Read: func(results pgx.BatchResults) error {
		_, err := results.Exec()
		return err
	}}}
	for _, one := range b.writes {
		writes = append(writes, one.Write)
	}
	return finish(conn.SendBatch(b.ctx, together(writes...)), writes...)
}

func together(writes ...Write) *pgx.Batch {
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
