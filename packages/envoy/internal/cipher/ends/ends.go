// Package ends holds the records that have ended and whose connections at the NATS hub have to go, in the
// login's own database (internal/cipher/logindb), and the pods and accounts that the operator ended.
//
// The transaction that ends a record writes a row with Write. The row is open until each server of the hub
// has answered that it holds none of the record's connections, however long that takes. Each end is a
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
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

const (
	kindPod     = "pod"
	kindAccount = "service"
	kindPath    = "path"

	causePod     = "pod_ended"
	causeAccount = "account_ended"
	causePath    = "path_changed"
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
	return s.write(ctx, tx, kind, record, cause, nil)
}

// WritePath is Write for a link of session's path that is replaced. The row names the session for
// PathIsCut alone: a look finds the connections by the link.
func (s Store) WritePath(ctx context.Context, tx pgx.Tx, session, link string) (number int64, err error) {
	return s.write(ctx, tx, kindPath, link, causePath, &session)
}

func (s Store) write(ctx context.Context, tx pgx.Tx, kind, record, cause string, session *string) (number int64, err error) {
	if err := tx.QueryRow(ctx, `insert into `+s.table("nats_cuts")+` (kind, record, cause, session) values ($1, $2, $3, $4) returning number`,
		kind, record, cause, session).Scan(&number); err != nil {
		return 0, fmt.Errorf("ends: write the row of an ended %s: %w", kind, err)
	}
	return number, nil
}

// PathIsCut is the SQL condition that no connection by a path of session is left from before the row number
// was written, where session and number are SQL expressions: that row is finished, and so is each earlier
// one of the session, since a path can have had other links before its last one.
func (s Store) PathIsCut(session, number string) string {
	cuts := s.table("nats_cuts")
	return `(exists (select from ` + cuts + ` cut where cut.number = ` + number + ` and cut.finished_at is not null)
		and not exists (select from ` + cuts + ` cut where cut.session = ` + session + ` and cut.number < ` + number + ` and cut.finished_at is null))`
}

// Open answers each open row by its number, once it has written down when the new ones were found.
//
// Of two processes the first one's time of the find stands. It is the clock's time in a statement that
// reads the row, so it is later than the commit of the end.
func (s Store) Open(ctx context.Context) ([]Row, error) {
	if _, err := s.Pool.Exec(ctx, `update `+s.table("nats_cuts")+` set found_at = clock_timestamp()
		where finished_at is null and found_at is null`); err != nil {
		return nil, fmt.Errorf("ends: find the new rows: %w", err)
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

// Finish closes those of the rows that are open.
func (s Store) Finish(ctx context.Context, numbers []int64) error {
	if _, err := s.Pool.Exec(ctx, `update `+s.table("nats_cuts")+` set finished_at = clock_timestamp()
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

// Sweep deletes the rows of tokens and of paths that finished a day ago, the oldest first and at most
// 10,000. A row of another kind stays for ever: a restore of the broker's own database can bring back a
// credential that has ended, and the row still names it.
func (s Store) Sweep(ctx context.Context) error {
	if err := logindb.DeleteInBatches(ctx, s.Pool, `delete from `+s.table("nats_cuts")+` where number in (select number from `+s.table("nats_cuts")+`
		where finished_at <= clock_timestamp() - interval '1 day' and kind in ('token', 'path') order by finished_at limit $1)`); err != nil {
		return fmt.Errorf("ends: delete the finished rows of tokens and paths: %w", err)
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

// Ends answers each pod and each account that has ended.
func (s Store) Ends(ctx context.Context) ([]serviceends.End, error) {
	rows, err := s.Pool.Query(ctx, `select kind, record, reason, ended_by, ended_at from `+s.table("nats_ended")+` order by kind, record`)
	if err != nil {
		return nil, fmt.Errorf("ends: read the ended pods and accounts: %w", err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[serviceends.End])
	if err != nil {
		return nil, fmt.Errorf("ends: read the ended pods and accounts: %w", err)
	}
	return stored, nil
}

// Take stores an end that the broker's own database has, with the time that it counts from there, and answers
// whether this database had none or another one. A pod keeps its earliest end and an account its latest. The
// row that has the connections cut is written only where a connection can be left: for a pod that had not ended
// here, and for an account whose tokens end later than before.
func (s Store) Take(ctx context.Context, end serviceends.End) (changed bool, err error) {
	cause := causePod
	if end.Kind == kindAccount {
		cause = causeAccount
	}
	err = logindb.InTx(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
		stored, err := tx.Exec(ctx, `insert into `+s.table("nats_ended")+` (kind, record, ended_at, reason, ended_by)
			values ($1, $2, $3, $4, $5) on conflict (kind, record) do nothing`, end.Kind, end.Record, end.At, end.Reason, end.By)
		if err != nil {
			return false, fmt.Errorf("ends: take the end of a %s: %w", end.Kind, err)
		}
		first := stored.RowsAffected() == 1
		if !first {
			stored, err = tx.Exec(ctx, `update `+s.table("nats_ended")+` set ended_at = $3, reason = $4, ended_by = $5
				where kind = $1 and record = $2 and case kind when 'pod' then ended_at > $3 else ended_at < $3 end`,
				end.Kind, end.Record, end.At, end.Reason, end.By)
			if err != nil {
				return false, fmt.Errorf("ends: take the end of a %s: %w", end.Kind, err)
			}
		}
		changed = stored.RowsAffected() == 1
		if first || changed && end.Kind == kindAccount {
			_, err = s.Write(ctx, tx, end.Kind, end.Record, cause)
		}
		return err == nil, err
	})
	return changed && err == nil, err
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
