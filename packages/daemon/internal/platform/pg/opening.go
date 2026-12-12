package pg

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// currentXid reads the transaction's id, assigning one: the last statement of a write's opening
// batch, so a lost commit reply always settles by an id (settleLostReply).
const currentXid = `select pg_current_xact_id()::text`

// beginOn begins a transaction with options on conn, which the pool handed out. A read-only
// transaction sends BEGIN READ ONLY, as pgx's BeginTx does. A write sends one batch, in one round
// trip: BEGIN at READ COMMITTED; on a gated pool the gate's shared lock and the read of the
// project's epoch; each declared first statement (WithFirst); and the read of the transaction's
// id. It reads the batch's results in that order. A write that reads another epoch than the
// pool's, or none, is rolled back, and the pool is deposed (depose): it returns the
// *DeposedError. Any other failure of the batch rolls back what began and returns the failure;
// the caller tells a closed connection from it, as it tells a failed BEGIN (Pool.BeginRaw).
func (p *Pool) beginOn(ctx context.Context, conn *pgxpool.Conn, options pgx.TxOptions, first []Statement) (*storeTx, error) {
	if options.AccessMode == pgx.ReadOnly {
		tx, err := conn.BeginTx(ctx, options)
		if err != nil {
			return nil, err
		}
		return &storeTx{Tx: tx, readOnly: true}, nil
	}
	options.IsoLevel = pgx.ReadCommitted
	var batch pgx.Batch
	batch.BeginTx(options)
	project := p.gate.Project
	if project != "" {
		batch.Queue(takeLeaderShared, project)
		batch.Queue(readEpoch, project)
	}
	for _, s := range first {
		s.send(ctx, opQueue, nil, &batch)
	}
	batch.Queue(currentXid)
	for _, query := range batch.QueuedQueries {
		query.Arguments = storableArgs(query.Arguments)
	}
	results := conn.SendBatch(ctx, &batch)
	read := readOpening(results, project != "", len(first))
	ended := results.Close()
	tx := results.Tx()
	if err := errors.Join(read.err, ended); err != nil {
		rollback(ctx, tx)
		return nil, err
	}
	if project != "" {
		if epoch := p.epoch.Load(); !read.found || read.epoch != epoch {
			rollback(ctx, tx)
			return nil, p.depose(&DeposedError{Project: project, Epoch: epoch, StoredEpoch: read.epoch, StoredBoot: read.boot})
		}
	}
	return &storeTx{Tx: tx, xid: read.xid, opened: read.opened}, nil
}

// opening is what a write's opening batch read: the project's epoch and boot where the pool is
// gated (found false where the project has no row), the tag of each declared first statement, and
// the transaction's id.
type opening struct {
	found       bool
	epoch, boot int64
	opened      []CommandTag
	xid         string
	err         error
}

// readOpening reads an opening batch's results in the order beginOn queued them, and stops at the
// first that failed.
func readOpening(results pgx.BatchResults, gated bool, declared int) (read opening) {
	if _, read.err = results.Exec(); read.err != nil {
		return read
	}
	if gated {
		if _, read.err = results.Exec(); read.err != nil {
			return read
		}
		switch err := results.QueryRow().Scan(&read.epoch, &read.boot); {
		case err == nil:
			read.found = true
		case !errors.Is(err, pgx.ErrNoRows):
			read.err = fmt.Errorf("read the leader epoch: %w", err)
			return read
		}
	}
	if declared > 0 {
		read.opened = make([]CommandTag, declared)
		for i := range read.opened {
			if read.opened[i], read.err = results.Exec(); read.err != nil {
				read.err = fmt.Errorf("declared first statement %d: %w", i+1, read.err)
				return read
			}
		}
	}
	if read.err = results.QueryRow().Scan(&read.xid); read.err != nil {
		read.err = fmt.Errorf("read the transaction's id: %w", read.err)
	}
	return read
}

// rollback ends tx, a transaction an opening batch began, on the commit's context: a nil tx, or
// one the batch's failure already closed, is nothing.
func rollback(ctx context.Context, tx pgx.Tx) {
	if tx == nil {
		return
	}
	ending, stop := commitContext(ctx)
	defer stop()
	_ = tx.Rollback(ending)
}
