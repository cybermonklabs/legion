// Package ends holds the records that have ended and whose connections at the NATS hub have to go, in the
// login's own database (internal/cipher/logindb), and the pods and accounts that the operator ended.
//
// The transaction that ends a record writes a row with Write. The row is open until a look over the hub
// has found none of the record's connections, or until every login from before it is over. Each end is a
// row of its own, also of a record whose last row is still open, since a connection can begin between two
// ends. A kind is spelled as natscallout spells it on a connection's label, and nothing here asks the hub.
package ends

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
)

const (
	kindPod     = "pod"
	kindAccount = "service"

	causePod     = "pod_ended"
	causeAccount = "account_ended"
)

// Store holds the rows in the tables of Schema, which logindb makes.
type Store struct {
	Pool   *pgxpool.Pool
	Schema string
}

// Row is one open row. Age is the time since a look first found it, by the database's clock.
type Row struct {
	Number              int64
	Kind, Record, Cause string
	Age                 time.Duration
}

// Ended is one end that the operator asked for: the time that it counts from, by the database's clock, and
// the number of the row that has its connections cut.
type Ended struct {
	At     time.Time
	Number int64
}

func (s Store) table(name string) string { return pgx.Identifier{s.Schema, name}.Sanitize() }

// Write writes the row of a record that ends in tx, and answers its number. The cause goes to the log
// alone.
func (s Store) Write(ctx context.Context, tx pgx.Tx, kind, record, cause string) (number int64, err error) {
	if err := tx.QueryRow(ctx, `insert into `+s.table("nats_cuts")+` (kind, record, cause) values ($1, $2, $3) returning number`,
		kind, record, cause).Scan(&number); err != nil {
		return 0, fmt.Errorf("ends: write the row of an ended %s: %w", kind, err)
	}
	return number, nil
}

// WasCut is the SQL condition that the row whose number is the SQL expression number was finished as cut:
// no connection from before its end is left.
func (s Store) WasCut(number string) string {
	return `exists (select from ` + s.table("nats_cuts") + ` cut where cut.number = ` + number + ` and cut.outcome = 'cut')`
}

// Open answers each open row by its number, once it has written down when the new ones were found and has
// closed those that were found 15 minutes ago: that is natsgrant.CalloutUserLife, after which no login
// from before the end is left.
//
// Of two processes the first one's time of the find stands. It is the clock's time in a statement that
// reads the row, so it is later than the commit of the end.
func (s Store) Open(ctx context.Context) ([]Row, error) {
	for _, step := range []struct{ what, statement string }{
		{"find the new rows", `update ` + s.table("nats_cuts") + ` set found_at = clock_timestamp()
			where finished_at is null and found_at is null`},
		{"close the rows that outlived every login", `update ` + s.table("nats_cuts") + ` set finished_at = clock_timestamp(), outcome = 'login ended'
			where finished_at is null and found_at <= clock_timestamp() - interval '15 minutes'`},
	} {
		if _, err := s.Pool.Exec(ctx, step.statement); err != nil {
			return nil, fmt.Errorf("ends: %s: %w", step.what, err)
		}
	}
	rows, err := s.Pool.Query(ctx, `select number, kind, record, cause, clock_timestamp() - found_at from `+s.table("nats_cuts")+`
		where finished_at is null and found_at is not null order by number`)
	if err != nil {
		return nil, fmt.Errorf("ends: read the open rows: %w", err)
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Row, error) {
		var r Row
		err := row.Scan(&r.Number, &r.Kind, &r.Record, &r.Cause, &r.Age)
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("ends: read the open rows: %w", err)
	}
	return open, nil
}

// Finish closes those of the rows that are open as cut.
func (s Store) Finish(ctx context.Context, numbers []int64) error {
	if _, err := s.Pool.Exec(ctx, `update `+s.table("nats_cuts")+` set finished_at = clock_timestamp(), outcome = 'cut'
		where number = any($1) and finished_at is null`, numbers); err != nil {
		return fmt.Errorf("ends: finish the rows without a connection: %w", err)
	}
	return nil
}

// LastLook answers when any process was last done with part of the looks and how long ago that is, both by
// the database's clock, and the zero of each where none ever was.
func (s Store) LastLook(ctx context.Context, part string) (at time.Time, since time.Duration, err error) {
	err = s.Pool.QueryRow(ctx, `select done_at, clock_timestamp() - done_at from `+s.table("nats_cut_looks")+` where part = $1`, part).Scan(&at, &since)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return time.Time{}, 0, nil
	case err != nil:
		return time.Time{}, 0, fmt.Errorf("ends: read when the last look was done: %w", err)
	}
	return at, since, nil
}

// Looked stores that this process is done with part of the looks now.
func (s Store) Looked(ctx context.Context, part string) error {
	if _, err := s.Pool.Exec(ctx, `insert into `+s.table("nats_cut_looks")+` (part, done_at) values ($1, clock_timestamp())
		on conflict (part) do update set done_at = excluded.done_at`, part); err != nil {
		return fmt.Errorf("ends: store that a look is done: %w", err)
	}
	return nil
}

const sweepBatch = 1000

// Sweep deletes the rows of tokens and of paths that finished a day ago, the oldest first and at most
// 10,000. A row of another kind stays for ever: a restore of the broker's own database can bring back a
// credential that has ended, and the row still names it.
func (s Store) Sweep(ctx context.Context) error {
	for range 10 {
		tag, err := s.Pool.Exec(ctx, `delete from `+s.table("nats_cuts")+` where number in (select number from `+s.table("nats_cuts")+`
			where finished_at <= clock_timestamp() - interval '1 day' and kind in ('token', 'path') order by finished_at limit $1)`, sweepBatch)
		if err != nil {
			return fmt.Errorf("ends: delete the finished rows of tokens and paths: %w", err)
		}
		if tag.RowsAffected() < sweepBatch {
			return nil
		}
	}
	return nil
}

// EndPod stores that no token of the pod uid is taken any more, with the row that has its connections cut.
// A pod that has ended before keeps the time of its first end, and gets one more row.
func (s Store) EndPod(ctx context.Context, uid, reason, by string) (Ended, error) {
	return s.end(ctx, kindPod, uid, reason, by, causePod)
}

// EndAccount stores that no token of the Google account that was made by now is taken any more, with the
// row that has its connections cut. A later end counts from its own time.
func (s Store) EndAccount(ctx context.Context, account, reason, by string) (Ended, error) {
	return s.end(ctx, kindAccount, account, reason, by, causeAccount)
}

func (s Store) end(ctx context.Context, kind, record, reason, by, cause string) (Ended, error) {
	var ended Ended
	err := logindb.InTx(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
		err := tx.QueryRow(ctx, `insert into `+s.table("nats_ended")+` as e (kind, record, ended_at, reason, ended_by)
			values ($1, $2, clock_timestamp(), $3, $4)
			on conflict (kind, record) do update set ended_at = greatest(e.ended_at, excluded.ended_at), reason = excluded.reason, ended_by = excluded.ended_by
				where e.kind <> 'pod'
			returning ended_at`, kind, record, reason, by).Scan(&ended.At)
		if errors.Is(err, pgx.ErrNoRows) {
			err = tx.QueryRow(ctx, `select ended_at from `+s.table("nats_ended")+` where kind = $1 and record = $2`, kind, record).Scan(&ended.At)
		}
		if err != nil {
			return false, fmt.Errorf("ends: store the end of a %s: %w", kind, err)
		}
		ended.Number, err = s.Write(ctx, tx, kind, record, cause)
		return err == nil, err
	})
	if err != nil {
		return Ended{}, err
	}
	return ended, nil
}

func (s Store) selectIsEnded() string {
	return `select exists (select from ` + s.table("nats_ended") + ` where kind = 'pod' and record = $1)
		or exists (select from ` + s.table("nats_ended") + ` where kind = 'service' and record = $2 and ended_at >= $3)`
}

// PrepareIsEnded prepares the statement of IsEnded on conn, so that a login waits for one answer on it: pgx
// finds a statement again that was prepared with its text as its name.
func (s Store) PrepareIsEnded(ctx context.Context, conn *pgx.Conn) error {
	statement := s.selectIsEnded()
	if _, err := conn.Prepare(ctx, statement, statement); err != nil {
		return fmt.Errorf("ends: prepare the read of the ended pods and accounts: %w", err)
	}
	return nil
}

// IsEnded says whether a service's token is refused: one of an ended pod whenever it was made, and one of
// an ended account that was made at or before the account's end.
func (s Store) IsEnded(ctx context.Context, pod, account string, issued time.Time) (bool, error) {
	var ended bool
	if err := s.Pool.QueryRow(ctx, s.selectIsEnded(), pod, account, issued).Scan(&ended); err != nil {
		return false, fmt.Errorf("ends: read whether a pod or an account has ended: %w", err)
	}
	return ended, nil
}
