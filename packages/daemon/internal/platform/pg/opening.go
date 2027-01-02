package pg

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

const currentXid = `select pg_current_xact_id()::text`

func (p *Pool) beginOn(ctx context.Context, conn *pgxpool.Conn, options pgx.TxOptions, first []Statement) (*storeTx, error) {
	if options.AccessMode == pgx.ReadOnly {
		tx, err := conn.BeginTx(ctx, options)
		if err != nil {
			return nil, err
		}
		return &storeTx{Tx: tx, readOnly: true}, nil
	}
	options.IsoLevel = pgx.ReadCommitted
	project := p.gate.Project
	gated := project != ""
	row := firstRowOf(ctx)
	size := len(first) + 2
	if gated {
		size += 2
	}
	if row != nil {
		size++
	}
	batch := pgx.Batch{QueuedQueries: make([]*pgx.QueuedQuery, 0, size)}
	batch.BeginTx(options)
	if gated {
		batch.Queue(takeLeaderShared, project)
		batch.Queue(readEpoch, project)
	}
	for _, s := range first {
		batch.Queue(s.sql, s.args...)
	}
	if row != nil {
		batch.Queue(row.statement.sql, row.statement.args...)
	}
	batch.Queue(currentXid)
	storableBatch(&batch)
	results := conn.SendBatch(ctx, &batch)
	read := readOpening(results, gated, len(first), row)
	ended := results.Close()
	tx := results.Tx()
	if read.epochRead {
		if epoch := p.epoch.Load(); !read.found || read.epoch != epoch {
			rollback(ctx, tx)
			return nil, p.depose(&DeposedError{Project: project, Epoch: epoch, StoredEpoch: read.epoch, StoredBoot: read.boot})
		}
	}
	if err := openingError(read.err, ended); err != nil {
		rollback(ctx, tx)
		return nil, err
	}
	return &storeTx{Tx: tx, xid: read.xid, opened: read.opened}, nil
}

// openingError is the opening's read error and the batch's close error together, each once: the
// close repeats a statement's error that the read already returned, and a lone error comes back as
// itself, so a caller compares it as it would the same statement's error inside Write.
func openingError(read, ended error) error {
	switch {
	case ended == nil || errors.Is(read, ended):
		return read
	case read == nil:
		return ended
	}
	return errors.Join(read, ended)
}

type opening struct {
	epochRead   bool
	found       bool
	epoch, boot int64
	opened      []CommandTag
	xid         string
	err         error
}

func readOpening(results pgx.BatchResults, gated bool, declared int, row *firstRow) (read opening) {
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
		read.epochRead = true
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
	if row != nil {
		// The row's error is the statement's own, unwrapped, as a Scan inside Write returns it:
		// pgx.ErrNoRows included.
		if read.err = results.QueryRow().Scan(row.dest...); read.err != nil {
			return read
		}
	}
	if read.err = results.QueryRow().Scan(&read.xid); read.err != nil {
		read.err = fmt.Errorf("read the transaction's id: %w", read.err)
	}
	return read
}

func rollback(ctx context.Context, tx pgx.Tx) {
	if tx == nil {
		return
	}
	ending, stop := commitContext(ctx)
	defer stop()
	_ = tx.Rollback(ending)
}
