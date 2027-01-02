// Package signinlist holds what the login has applied of the list of ends that a sign-in service signs, in
// the login's own database (internal/cipher/logindb): each record that has ended, and how far the list is read.
//
// Each copy of the login reads the list with signinends, and applies each reply here. A reply counts only
// while the stored position is still the one that it follows on, so one of several copies stores it. An end is
// for good, and the transaction that stores it also writes the row that has the record's connections cut
// (internal/cipher/ends).
package signinlist

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/signinends"
)

// Cause is the cause of each row that Apply writes. No other row may have it, since Sweep deletes by it.
const Cause = "signin_list"

// Contact is how long a sign-in may rest on the last confirmation of the list, counted from the time of its
// request: ten minutes, less two seconds for the clocks and for the way of an answer.
const Contact = 10*time.Minute - 2*time.Second

const (
	caughtUp       = "the whole list is read, and no confirmation came after it"
	inDoubt        = "in doubt, in the history "
	unnamedHistory = "unnamed"
)

// ErrNoDoubt is the error of a ClearDoubt where no stop of the source waits for somebody to look at it.
var ErrNoDoubt = errors.New("signinlist: no stop of this list waits for somebody to look at the service")

// ErrSuperseded is the error of a reply that is void, since another copy has applied a newer one. Nothing
// of it is stored.
var ErrSuperseded = errors.New("signinlist: another copy has applied a newer reply")

const person signinends.Kind = "person"

// Kinds are the kinds of records by whose end the login finds a connection. The service also ends registrations and
// bindings. A token names its registration by other parts than the service does, and no binding, so an end of either
// is one of an unknown kind and stops the list: stored, it would find nothing, and the connection would stay.
func Kinds() []signinends.Kind {
	return []signinends.Kind{"token", "credential", "signin", person, "service"}
}

// Store holds the list of the service that signs as Source, in the tables of Schema, which logindb makes.
type Store struct {
	Pool   *pgxpool.Pool
	Schema string
	Source string
}

// Record is what a sign-in rests on, by a kind of Kinds and its ID.
type Record struct{ Kind, ID string }

// Standing is what the list says of a sign-in: whether any of its records has ended, and for how long from now
// the list counts as read. Left is zero or less where it does not: before the first confirmation, during a
// stop, and once Contact is over.
type Standing struct {
	Ended bool
	Left  time.Duration
}

func (s Store) table(name string) string { return pgx.Identifier{s.Schema, name}.Sanitize() }

func (s Store) positions() string { return s.table("signin_list_positions") }

func doubtOf(history string) string { return inDoubt + strconv.Quote(history) + ": " }

func doubted(stopped string) (history, why string) {
	rest, doubt := strings.CutPrefix(stopped, inDoubt)
	quoted, err := strconv.QuotedPrefix(rest)
	if !doubt || err != nil {
		return "", stopped
	}
	history, err = strconv.Unquote(quoted)
	if err != nil {
		return "", stopped
	}
	return history, strings.TrimPrefix(rest[len(quoted):], ": ")
}

// Start answers where the next read of the list begins, with the database's time, and when the request of the
// last confirmation was sent. That is the zero time where the list does not count as read.
func (s Store) Start(ctx context.Context) (start signinends.Start, confirmed time.Time, err error) {
	var history, entry, stopped *string
	var number *int64
	var sent *time.Time
	if err := s.Pool.QueryRow(ctx, `select clock_timestamp(), held.history, held.number, held.entry,
			held.stopped_why, case when held.stopped_at is null then held.sent_at end
		from (values (1)) as one left join `+s.positions()+` held on held.source = $1`, s.Source).
		Scan(&start.Asked, &history, &number, &entry, &stopped, &sent); err != nil {
		return signinends.Start{}, time.Time{}, fmt.Errorf("signinlist: read how far the list is applied: %w", err)
	}
	if history != nil {
		start.Position = signinends.Position{History: *history, Number: *number, EntryID: *entry}
	}
	if stopped != nil && *stopped != caughtUp {
		start.Broken = true
		start.Doubted, _ = doubted(*stopped)
	}
	if sent != nil {
		confirmed = *sent
	}
	return start, confirmed, nil
}

// Apply stores reply in one transaction, as the Steps of signinends say, or answers ErrSuperseded.
func (s Store) Apply(ctx context.Context, reply signinends.Reply) error {
	return logindb.InTx(ctx, s.Pool, pgx.TxOptions{IsoLevel: pgx.ReadCommitted}, func(tx pgx.Tx) (bool, error) {
		if err := s.move(ctx, tx, reply); err != nil {
			return false, err
		}
		fresh, err := s.end(ctx, tx, reply)
		if err != nil {
			return false, err
		}
		return true, ends.Store{Schema: s.Schema}.WriteAll(ctx, tx, fresh)
	})
}

func (s Store) move(ctx context.Context, tx pgx.Tx, reply signinends.Reply) error {
	const follows = ` where source = $1 and history = $2 and number = $3 and entry = $4 and sent_at < $5`
	at := reply.Start.Position
	from := []any{s.Source, at.History, at.Number, at.EntryID, reply.Start.Asked}
	to := []any{reply.Position.History, reply.Position.Number, reply.Position.EntryID, reply.Signed, caughtUp}
	first := at == signinends.Position{}
	var statement string
	var args []any
	switch reply.Step {
	case signinends.Current:
		statement = `update ` + s.positions() + ` set history = $6, number = $7, entry = $8, state = $9, sent_at = $5, stopped_at = null, stopped_why = null` +
			follows + ` and (stopped_why is null or stopped_why = $10)`
		args = append(from, to...)
	case signinends.CaughtUp:
		statement = `update ` + s.positions() + ` set history = $6, number = $7, entry = $8, state = $9, sent_at = $5,
			stopped_at = coalesce(stopped_at, clock_timestamp()), stopped_why = $10` + follows + `
			and (stopped_why is null or not starts_with(stopped_why, $11) or starts_with(stopped_why, $12))`
		args = append(append(from, to...), inDoubt, doubtOf(reply.Start.Doubted))
		if first {
			statement = `insert into ` + s.positions() + ` (source, sent_at, history, number, entry, state, stopped_at, stopped_why)
				values ($1, $2, $3, $4, $5, $6, clock_timestamp(), $7) on conflict (source) do nothing`
			args = append([]any{s.Source, reply.Start.Asked}, to...)
		}
	case signinends.Broken, signinends.Unknown:
		statement = `update ` + s.positions() + ` set stopped_at = coalesce(stopped_at, clock_timestamp()),
			stopped_why = case when starts_with(stopped_why, $7) then stopped_why else $6 end` + follows
		args = append(from, reply.Why, inDoubt)
	case signinends.Doubted:
		statement = `update ` + s.positions() + ` set stopped_at = coalesce(stopped_at, clock_timestamp()), stopped_why = $6` + follows
		args = append(from, doubtOf(reply.History)+reply.Why)
	case signinends.Whole:
		statement = `select from ` + s.positions() + follows + ` for no key update`
		args = from
	default:
		return fmt.Errorf("signinlist: no step %q of the list is known", reply.Step)
	}
	if first && reply.Step != signinends.CaughtUp && reply.Step != signinends.Current {
		statement = `select where not exists (select from ` + s.positions() + ` where source = $1)`
		args = []any{s.Source}
	}
	moved, err := tx.Exec(ctx, statement, args...)
	switch {
	case err != nil:
		return fmt.Errorf("signinlist: store the position of the list: %w", err)
	case moved.RowsAffected() == 0:
		return ErrSuperseded
	}
	return nil
}

func (s Store) end(ctx context.Context, tx pgx.Tx, reply signinends.Reply) ([]ends.End, error) {
	count := len(reply.Ends)
	kinds, records, entries := make([]string, count), make([]string, count), make([]string, count)
	numbers, times := make([]int64, count), make([]time.Time, count)
	for i, end := range reply.Ends {
		kinds[i], records[i], entries[i], numbers[i], times[i] = string(end.Kind), end.RecordID, end.ID, end.Number, end.Time
		if end.Kind == person {
			records[i] = cmp.Or(record.CanonicalLogin(end.RecordID), end.RecordID)
		}
	}
	rows, err := tx.Query(ctx, `insert into `+s.table("signin_list_ends")+` (kind, record, source, history, number, entry, ended_at)
		select kind, record, $1::text, $2::text, number, entry, ended_at
		from unnest($3::text[], $4::text[], $5::bigint[], $6::text[], $7::timestamptz[]) as ended (kind, record, number, entry, ended_at)
		order by number on conflict (kind, record) do nothing returning kind, record`,
		s.Source, cmp.Or(reply.History, unnamedHistory), kinds, records, numbers, entries, times)
	if err != nil {
		return nil, fmt.Errorf("signinlist: store %d ends: %w", count, err)
	}
	fresh, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (ends.End, error) {
		end := ends.End{Cause: Cause}
		err := row.Scan(&end.Kind, &end.Record)
		return end, err
	})
	if err != nil {
		return nil, fmt.Errorf("signinlist: store %d ends: %w", count, err)
	}
	return fresh, nil
}

// Doubt is a stop that no good reply ends: the list had gone back or contradicted itself. At is the position
// that was applied before it.
type Doubt struct {
	At           signinends.Position
	Since        time.Time
	History, Why string
}

// ClearDoubt ends the doubt in the list and answers it. It forgets the position, so nobody gets in by the list
// until it is read whole and confirmed. Each end that the list has named stays. Where the list has no such stop
// it changes nothing and answers ErrNoDoubt.
func (s Store) ClearDoubt(ctx context.Context) (Doubt, error) {
	var cleared Doubt
	var stopped string
	err := s.Pool.QueryRow(ctx, `delete from `+s.positions()+` where source = $1 and starts_with(stopped_why, $2)
		returning history, number, entry, stopped_at, stopped_why`, s.Source, inDoubt).
		Scan(&cleared.At.History, &cleared.At.Number, &cleared.At.EntryID, &cleared.Since, &stopped)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return Doubt{}, ErrNoDoubt
	case err != nil:
		return Doubt{}, fmt.Errorf("signinlist: end the doubt in the list: %w", err)
	}
	cleared.History, cleared.Why = doubted(stopped)
	return cleared, nil
}

// Sweep deletes the rows of the list's ends that had their connections cut a day ago, the oldest first and at
// most 10,000. Each end itself stays, so unlike a row that the broker wrote, such a row is needed no more. The
// rows of tokens and paths go with ends.Store.Sweep.
func (s Store) Sweep(ctx context.Context) error {
	err := logindb.DeleteInBatches(ctx, s.Pool, `with over as materialized (select number from `+s.table("nats_cuts")+`
		where cause = '`+Cause+`' and finished_at <= now() - interval '1 day' and kind not in ('token', 'path')
		order by finished_at limit $1 for update skip locked)
		delete from `+s.table("nats_cuts")+` held using over where held.number = over.number`)
	if err != nil {
		return fmt.Errorf("signinlist: delete the finished rows of the list's ends: %w", err)
	}
	return nil
}

func (s Store) selectStanding() string {
	return `select coalesce((select true from ` + s.table("signin_list_ends") + ` where kind = asked.kind and record = asked.record), false),
			coalesce((select sent_at + $3::interval - clock_timestamp() from ` + s.positions() + `
				where source = $4 and stopped_at is null and sent_at <= clock_timestamp()), '0')
		from unnest($1::text[], $2::text[]) with ordinality as asked (kind, record, place) order by place`
}

// PrepareStanding prepares the statement of StandingTogether on conn, so that a sign-in waits for one answer
// on it: pgx finds a statement again that was prepared with its text as its name.
func (s Store) PrepareStanding(ctx context.Context, conn *pgx.Conn) error {
	statement := s.selectStanding()
	if _, err := conn.Prepare(ctx, statement, statement); err != nil {
		return fmt.Errorf("signinlist: prepare the read of a sign-in's standing: %w", err)
	}
	return nil
}

// StandingTogether answers the Standing of sign-ins by their records, of which each names one at least. Those
// of one process that ask at the same moment share one read (logindb.Together), and at most atOnce reads are
// under way at a time.
func (s Store) StandingTogether(atOnce int) func(context.Context, []Record) (Standing, error) {
	return logindb.NewTogether(s.Pool, atOnce, s.standings).Ask
}

func (s Store) standings(ctx context.Context, conn *pgxpool.Conn, signIns [][]Record) ([]Standing, error) {
	var kinds, ids []string
	var of []int
	for i, records := range signIns {
		for _, record := range records {
			kinds, ids, of = append(kinds, record.Kind), append(ids, record.ID), append(of, i)
		}
	}
	rows, err := conn.Query(ctx, s.selectStanding(), kinds, ids, Contact, s.Source)
	if err != nil {
		return nil, fmt.Errorf("signinlist: read a sign-in's standing: %w", err)
	}
	defer rows.Close()
	standings := make([]Standing, len(signIns))
	for place := 0; rows.Next(); place++ {
		standing := &standings[of[place]]
		var ended bool
		if err := rows.Scan(&ended, &standing.Left); err != nil {
			return nil, fmt.Errorf("signinlist: read a sign-in's standing: %w", err)
		}
		standing.Ended = standing.Ended || ended
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("signinlist: read a sign-in's standing: %w", err)
	}
	return standings, nil
}
