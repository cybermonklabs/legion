// Package ends holds the records that have ended and whose connections at the NATS hub have to go, in the
// login's own database (internal/cipher/logindb), and the pods and accounts that the operator ended.
//
// The transaction that ends a record writes a row with Write. A token, a credential and a binding stand in
// the broker's own database, so the broker copies theirs with WriteAll. The row is open until each
// server of the hub has answered that it holds none of the record's connections, however long that takes.
// Each end is a row of its own, also of a record whose last row is still open, since a connection can
// begin between two ends. A kind is spelled as natscallout spells it on a connection's label, and nothing
// here asks the hub.
package ends

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/natsgrant"
)

const (
	kindPod     = "pod"
	kindAccount = "service"
	kindPath    = "path"

	causePod     = "pod_ended"
	causeAccount = "account_ended"
	causePath    = "path_changed"

	portion = 20_000
)

// The parts of the cut that Looked and LastLook keep apart. PartHub is a look: it reads the open rows and asks the
// hub's servers about them. PartCopy is the broker's copying of the ends that stand in its own database.
const (
	PartHub  = "hub"
	PartCopy = "copy"
)

// The notes that the copies of the two programs leave for each other beside the parts of the cut, each written by every
// copy of which it holds. NoteProgram is a copy of envoy-login that answers and has passed its looks, also while the hub
// is away. NoteProgramAtHub and NoteProgramAtNewHub are one that stands in the queue of today's servers or of the new
// ones. NoteBroker is a broker that has stood in the queue of today's servers since its start, also while they are away,
// and NoteBrokerAtNewHub one that stands in the queue of the new ones. NoteInTime is a copy of envoy-login to which the
// broker has answered a question in the time of a sign-in.
const (
	NoteProgram         = "login-program"
	NoteProgramAtHub    = "login-program-at-hub"
	NoteProgramAtNewHub = "login-program-at-new-hub"
	NoteBroker          = "login-cipher"
	NoteBrokerAtNewHub  = "login-cipher-at-new-hub"
	NoteInTime          = "login-in-time"
)

// Store holds the rows in the tables of Schema, which logindb makes.
type Store struct {
	Pool   *pgxpool.Pool
	Schema string
	// OtherServers says that the auth service also lets logins in on servers that no look asks. The answer of
	// the servers that are asked is then written down, and finishes nothing: the row stays open until each login
	// from before its end is over there too, and no look asks about it again.
	OtherServers bool
}

// LastsElsewhere is how long an ended record can still have a connection on a server that no look asks: the
// longest login that the auth service gives, and a reserve.
const LastsElsewhere = natsgrant.CalloutUserLife + time.Minute

var lastsElsewhereBuild string

var lastsElsewhere = spanElsewhere(lastsElsewhereBuild)

func spanElsewhere(build string) time.Duration {
	if build == "" {
		return LastsElsewhere
	}
	span, err := time.ParseDuration(build)
	if err != nil || span <= 0 {
		panic("ends.lastsElsewhereBuild is " + strconv.Quote(build) + ", which is no positive duration")
	}
	return span
}

// Row is one open row. Age is the time since a look first found it, by the database's clock.
type Row struct {
	Number              int64
	Kind, Record, Cause string
	Age                 time.Duration
	// Answered is whether a Store with OtherServers has written down that the servers that it asked hold no
	// connection of the record. Only a Store without OtherServers reads such a row.
	Answered bool
}

// End is one record that ends, as WriteAll takes it: what Write takes for each.
type End struct{ Kind, Record, Cause string }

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

// WriteAll writes the row of each of ends in tx with one statement, however many there are. Each of them
// was committed before this call, in the broker's own database, so its row counts as found from now on. It
// never waits for Open to find it, and a backlog of them holds up no end that Write wrote.
func (s Store) WriteAll(ctx context.Context, tx pgx.Tx, ends []End) error {
	kinds, records, causes := make([]string, len(ends)), make([]string, len(ends)), make([]string, len(ends))
	for i, end := range ends {
		kinds[i], records[i], causes[i] = end.Kind, end.Record, end.Cause
	}
	if _, err := tx.Exec(ctx, `insert into `+s.table("nats_cuts")+` (kind, record, cause, found_at)
		select kind, record, cause, clock_timestamp() from unnest($1::text[], $2::text[], $3::text[]) as ended (kind, record, cause)`, kinds, records, causes); err != nil {
		return fmt.Errorf("ends: write the rows of %d ends: %w", len(ends), err)
	}
	return nil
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

// Open answers each open row that a look has found, by its number. First it writes down when it found the
// new ones, of a large backlog only the newest, and the next looks find the rest. So a backlog takes more
// looks and not a longer one, and a fresh end does not wait for it.
//
// Of two processes the first one's time of the find stands. It is the clock's time in a statement that
// reads the row, so it is later than the commit of the end.
//
// With OtherServers it finishes answered rows whose time is over, as many as it finds new ones, and leaves
// out the others.
func (s Store) Open(ctx context.Context) ([]Row, error) {
	asked := ""
	if s.OtherServers {
		if err := s.setNewest(ctx, "finished_at", "answered_at is not null and found_at <= clock_timestamp() - $2::interval", lastsElsewhere); err != nil {
			return nil, fmt.Errorf("ends: finish the answered rows: %w", err)
		}
		asked = " and answered_at is null"
	}
	if err := s.setNewest(ctx, "found_at", "found_at is null"); err != nil {
		return nil, fmt.Errorf("ends: find the new rows: %w", err)
	}
	rows, err := s.Pool.Query(ctx, `select number, kind, record, cause, clock_timestamp() - found_at, answered_at is not null from `+s.table("nats_cuts")+`
		where finished_at is null and found_at is not null`+asked+` order by number`)
	if err != nil {
		return nil, fmt.Errorf("ends: read the open rows: %w", err)
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Row, error) {
		var r Row
		err := row.Scan(&r.Number, &r.Kind, &r.Record, &r.Cause, &r.Age, &r.Answered)
		return r, err
	})
	if err != nil {
		return nil, fmt.Errorf("ends: read the open rows: %w", err)
	}
	return open, nil
}

func (s Store) setNewest(ctx context.Context, column, condition string, args ...any) error {
	_, err := s.Pool.Exec(ctx, `with newest as materialized (select number from `+s.table("nats_cuts")+`
		where finished_at is null and `+condition+` order by number desc limit $1 for no key update)
		update `+s.table("nats_cuts")+` cut set `+column+` = clock_timestamp() from newest where cut.number = newest.number`, append([]any{portion}, args...)...)
	return err
}

// Finish closes those of the rows that are open. With OtherServers it writes down that they are answered.
// It goes from the newest down in portions, and a portion that is closed stays closed when ctx ends. Open
// locks rows in that order too, so two processes that write the same rows never wait for each other in a
// circle.
func (s Store) Finish(ctx context.Context, numbers []int64) error {
	done := "finished_at"
	if s.OtherServers {
		done = "answered_at"
	}
	newest := slices.Sorted(slices.Values(numbers))
	slices.Reverse(newest)
	for some := range slices.Chunk(newest, portion) {
		if err := s.setNewest(ctx, done, "number = any($2)", some); err != nil {
			return fmt.Errorf("ends: finish the rows without a connection: %w", err)
		}
	}
	return nil
}

// LastLook answers when any process was last done with part of the cut and how long ago that is, both by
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

// Looked stores that this process is done with part of the cut now.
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
	err := logindb.DeleteInBatches(ctx, s.Pool, `with over as materialized (select number from `+s.table("nats_cuts")+`
		where finished_at <= clock_timestamp() - interval '1 day' and kind in ('token', 'path') order by finished_at limit $1 for update skip locked)
		delete from `+s.table("nats_cuts")+` held using over where held.number = over.number`)
	if err != nil {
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

type token struct {
	pod, account string
	issued       time.Time
}

func (s Store) selectIsEnded() string {
	return `select coalesce((select true from ` + s.table("nats_ended") + ` where kind = 'pod' and record = asked.pod), false)
		or coalesce((select ended_at >= asked.issued from ` + s.table("nats_ended") + ` where kind = 'service' and record = asked.account), false)
		from unnest($1::text[], $2::text[], $3::timestamptz[]) with ordinality as asked (pod, account, issued, place) order by place`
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
	ended, err := s.areEnded(ctx, s.Pool, []token{{pod, account, issued}})
	if err != nil {
		return false, err
	}
	return ended[0], nil
}

// IsEndedTogether is IsEnded for the logins of one process: those that ask at the same moment share one
// read (logindb.Together), and at most atOnce reads are under way at a time.
func (s Store) IsEndedTogether(atOnce int) func(ctx context.Context, pod, account string, issued time.Time) (bool, error) {
	tokens := logindb.NewTogether(s.Pool, atOnce, func(ctx context.Context, conn *pgxpool.Conn, tokens []token) ([]bool, error) {
		return s.areEnded(ctx, conn, tokens)
	})
	return func(ctx context.Context, pod, account string, issued time.Time) (bool, error) {
		return tokens.Ask(ctx, token{pod, account, issued})
	}
}

func (s Store) areEnded(ctx context.Context, from interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, tokens []token) ([]bool, error) {
	pods, accounts, issued := make([]string, len(tokens)), make([]string, len(tokens)), make([]time.Time, len(tokens))
	for i, one := range tokens {
		pods[i], accounts[i], issued[i] = one.pod, one.account, one.issued
	}
	rows, err := from.Query(ctx, s.selectIsEnded(), pods, accounts, issued)
	if err != nil {
		return nil, fmt.Errorf("ends: read whether a pod or an account has ended: %w", err)
	}
	ended, err := pgx.CollectRows(rows, pgx.RowTo[bool])
	if err != nil {
		return nil, fmt.Errorf("ends: read whether a pod or an account has ended: %w", err)
	}
	return ended, nil
}
