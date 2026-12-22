// Package outboxread locks candidate outbox rows and admits only those this build can read.
package outboxread

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

// Decode answers nil where this build reads the stored row, else why it cannot.
type Decode func(id int64, kind, issue string, payload []byte) error

type registration struct {
	decode   Decode
	readable string
	// statements is LockReadable's statement for each candidates text, built once: each holds the
	// whole predicate of readable rows, and each connection keeps the text of every statement it
	// prepares, so one shared string spares a copy per call and per connection.
	statements sync.Map
}

func (r *registration) statement(candidates string) string {
	if built, ok := r.statements.Load(candidates); ok {
		return built.(string)
	}
	built, _ := r.statements.LoadOrStore(candidates,
		`select id, kind, issue, payload from outbox where (`+candidates+`) and (`+r.readable+`) order by id for update`)
	return built.(string)
}

var registered atomic.Pointer[registration]

// ErrNoDecoder means that no outbox row can be changed until a decoder is registered.
var ErrNoDecoder = errors.New("no outbox decoder is registered, so no outbox row may be changed")

// Register installs the decoder and the predicate of readable rows. A second call panics.
func Register(decode Decode, readable string) {
	if !registered.CompareAndSwap(nil, &registration{decode: decode, readable: readable}) {
		panic("outbox decoder is already registered")
	}
}

// Locked identifies SQL-admitted candidates the decoder reads and refuses.
type Locked struct {
	IDs     []int64
	Refused []int64
}

// LockReadable locks candidates admitted by the registered predicate in ID order.
// Its row locks remain held by tx until the caller ends the transaction. candidates is a fixed SQL
// text whose values are args: LockReadable keeps a statement for each text it is given.
func LockReadable(ctx context.Context, tx pgx.Tx, candidates string, args ...any) (Locked, error) {
	reader := registered.Load()
	if reader == nil {
		return Locked{}, ErrNoDecoder
	}
	rows, err := tx.Query(ctx, reader.statement(candidates), args...)
	if err != nil {
		return Locked{}, fmt.Errorf("lock readable outbox rows: %w", err)
	}
	defer rows.Close()
	var result Locked
	for rows.Next() {
		var id int64
		var kind, issue string
		var payload []byte
		if err := rows.Scan(&id, &kind, &issue, &payload); err != nil {
			return Locked{}, fmt.Errorf("read a locked outbox row: %w", err)
		}
		if err := reader.decode(id, kind, issue, payload); err != nil {
			result.Refused = append(result.Refused, id)
		} else {
			result.IDs = append(result.IDs, id)
		}
	}
	if err := rows.Err(); err != nil {
		return Locked{}, fmt.Errorf("read locked outbox rows: %w", err)
	}
	return result, nil
}

// UpsertForIssue inserts one outbox row. The statement takes kind, issue, payload,
// due time, lane and readable IDs, in that order. Its conflict update must require
// both an admitted ID and the readable-row predicate.
func UpsertForIssue(ctx context.Context, tx pgx.Tx, statement, kind, issue, payload string, nextAt time.Time, lane string) (bool, error) {
	for retry := false; ; retry = true {
		locked, err := LockReadable(ctx, tx, "kind = $1 and issue = $2", kind, issue)
		if err != nil || len(locked.Refused) != 0 || retry && len(locked.IDs) == 0 {
			return false, err
		}
		tag, err := tx.Exec(ctx, statement, kind, issue, payload, nextAt, lane, locked.IDs)
		if err != nil {
			return false, err
		}
		if tag.RowsAffected() != 0 {
			return true, nil
		}
		if retry || len(locked.IDs) != 0 {
			return false, nil
		}
		// A concurrent insert won the unique key. PostgreSQL holds its row lock
		// even when DO UPDATE changes nothing. Read and decode that row now
		// before allowing this transaction's update to touch it.
	}
}
