// Package signinlist holds what the login has applied of the list of ends that a sign-in service signs, in
// the login's own database (internal/cipher/logindb): each record that has ended, how far the list is read, and each
// position beyond that which the service has signed.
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
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/ends"
	"github.com/sjawhar/envoy/internal/cipher/logindb"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/signinends"
)

// Cause is the cause of each row that Apply writes. No other row may have it, since ends.Store.SweepCause deletes by
// it: each end itself stays in a table of the list, so such a row is needed no more once its connections are cut.
const Cause = "signin_list"

// LabelKind is the kind of the label that each connection carries which was let in by the list, with the list's source as
// its record. A row of nats_cuts with both has all of them cut.
const LabelKind = "signin_list"

// Margin is how much sooner than its real deadline a login by the list ends. The hub can end a login up to two seconds
// after the time that the auth service means: up to one second as the service rounds what is left up to a whole second,
// and up to one as the hub counts from the start of the current second while an answer takes that long. The rest is for a
// slower answer and the network. It does not bound how long the hub goes on sending to a slow reader what it had queued.
const Margin = 5 * time.Second

// Contact is how long a sign-in may rest on the last confirmation of the list, counted from the time of its
// request: ten minutes, less Margin.
const Contact = 10*time.Minute - Margin

// The database keeps these words, and a later release compares them.
const (
	caughtUp = "caught_up"
	inDoubt  = "doubt: "

	// doubtHistory is the history of two rows of signin_list_seen, with one number and two entries, doubtEntry and the
	// reason. They have a list in doubt before its first position is applied, as no row of signin_list_positions can
	// then. No service has such a history: signinclient refuses each one with a control character.
	doubtHistory = "\tdoubt"
	doubtEntry   = "doubt"

	contradiction = "the service has signed two entries of one number, or two histories"
)

// ErrNoDoubt is the error of a ClearDoubt where no stop of the source waits for somebody to look at it.
var ErrNoDoubt = errors.New("signinlist: no stop of this list waits for somebody to look at the service")

// ErrSuperseded is the error of a reply that is void, since another copy has applied a newer one. Nothing
// of it is stored.
var ErrSuperseded = errors.New("signinlist: another copy has applied a newer reply")

const person signinends.Kind = "person"

// Kinds are the kinds of records by whose end the login finds a connection, and each request names them. The service
// writes a kind only once every program that asks names it. Until then it ends the sign-ins and credentials of a
// registration or a binding in its place. A token names its registration by other parts than the service does, and no
// binding, so an end of either would be stored and find nothing, and the connection would stay.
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

func (s Store) seen() string { return s.table("signin_list_seen") }

// contradicted is the condition that two entries are stored for one number, or two histories, of which one can be that of
// the applied position. The two rows of doubtHistory meet it as well. It is for a statement whose $1 is the source.
func (s Store) contradicted() string {
	return `(select count(*) > count(distinct (history, number)) or count(distinct history) > 1 from (
		select history, number, entry from ` + s.seen() + ` where source = $1
		union select history, number, entry from ` + s.positions() + ` where source = $1) as stored)`
}

// doubted is the condition of a stop that only ClearDoubt ends. It is for a statement whose $1 is the source too.
func (s Store) doubted() string {
	return `(` + s.contradicted() + ` or exists (select from ` + s.positions() + ` where source = $1 and starts_with(stopped_why, '` + inDoubt + `')))`
}

// signedRow is the condition of a row of signin_list_seen that the service has signed.
const signedRow = `history <> '` + doubtHistory + `'`

// Start answers where the next read of the list begins, with the database's time, and when the request of the
// last confirmation was sent. That is the zero time where the list does not count as read.
func (s Store) Start(ctx context.Context) (start signinends.Start, confirmed time.Time, err error) {
	var history, entry, stopped *string
	var number *int64
	var sent *time.Time
	var contradicted bool
	if err := s.Pool.QueryRow(ctx, `select clock_timestamp(), held.history, held.number, held.entry,
			held.stopped_why, case when held.stopped_at is null then held.sent_at end,
			(select coalesce(jsonb_agg(jsonb_build_object('history', history, 'number', number, 'entry_id', entry) order by number, entry), '[]')
				from `+s.seen()+` where source = $1 and `+signedRow+`), `+s.contradicted()+`
		from (values (1)) as one left join `+s.positions()+` held on held.source = $1`, s.Source).
		Scan(&start.Asked, &history, &number, &entry, &stopped, &sent, &start.Seen, &contradicted); err != nil {
		return signinends.Start{}, time.Time{}, fmt.Errorf("signinlist: read how far the list is applied: %w", err)
	}
	if history != nil {
		start.Position = signinends.Position{History: *history, Number: *number, EntryID: *entry}
	}
	if stopped != nil && *stopped != caughtUp {
		start.Broken, start.Doubted = true, strings.HasPrefix(*stopped, inDoubt)
	}
	if contradicted {
		start.Broken, start.Doubted = true, true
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
	at, first := reply.Start.Position, reply.Start.Position == signinends.Position{}
	if err := s.hold(ctx, tx, reply.Start); err != nil {
		return err
	}
	switch reply.Step {
	case signinends.Broken:
		if first {
			return nil
		}
		return s.stop(ctx, tx, first, reply.Why)
	case signinends.Doubted:
		if first {
			fresh, err := s.keep(ctx, tx, doubtHistory, 1, doubtEntry, reply.Why)
			if err != nil || !fresh {
				return err
			}
		}
		return s.stop(ctx, tx, first, inDoubt+reply.Why)
	case signinends.Unknown:
		if len(reply.Ends) == 0 {
			return nil
		}
	}
	if err := s.undoubted(ctx, tx); err != nil {
		return err
	}
	switch reply.Step {
	case signinends.Seen:
		return s.see(ctx, tx, first, reply.Position)
	case signinends.Whole, signinends.Unknown:
		return nil
	case signinends.Current, signinends.CaughtUp:
	default:
		return fmt.Errorf("signinlist: no step %q of the list is known", reply.Step)
	}
	statement := `update ` + s.positions() + ` set history = $2, number = $3, entry = $4, state = $5, sent_at = $6, stopped_at = null, stopped_why = null
		where source = $1 and (stopped_why is null or stopped_why = $7)`
	switch {
	case reply.Step == signinends.CaughtUp && first:
		statement = `insert into ` + s.positions() + ` (source, history, number, entry, state, sent_at, stopped_at, stopped_why)
			values ($1, $2, $3, $4, $5, $6, clock_timestamp(), $7)`
	case reply.Step == signinends.CaughtUp:
		statement = `update ` + s.positions() + ` set history = $2, number = $3, entry = $4, state = $5, sent_at = $6,
			stopped_at = coalesce(stopped_at, clock_timestamp()), stopped_why = $7 where source = $1`
	}
	moved, err := tx.Exec(ctx, statement, s.Source, reply.Position.History, reply.Position.Number, reply.Position.EntryID, reply.Signed, reply.Start.Asked, caughtUp)
	switch {
	case err != nil:
		return fmt.Errorf("signinlist: store the position of the list: %w", err)
	case moved.RowsAffected() == 0:
		return ErrSuperseded
	case reply.Step == signinends.Current && reply.Position == at:
		return nil
	}
	return s.reach(ctx, tx, reply)
}

// hold has each other copy wait until the end of tx, and answers ErrSuperseded where one has moved the list on from start.
func (s Store) hold(ctx context.Context, tx pgx.Tx, start signinends.Start) error {
	statement := `select from ` + s.positions() + ` where source = $1 and history = $2 and number = $3 and entry = $4 and sent_at < $5 for no key update`
	args := []any{s.Source, start.Position.History, start.Position.Number, start.Position.EntryID, start.Asked}
	if start.Position == (signinends.Position{}) {
		if err := s.takeTurns(ctx, tx); err != nil {
			return err
		}
		statement, args = `select where not exists (select from `+s.positions()+` where source = $1)`, args[:1]
	}
	held, err := tx.Exec(ctx, statement, args...)
	switch {
	case err != nil:
		return fmt.Errorf("signinlist: read the position of the list: %w", err)
	case held.RowsAffected() == 0:
		return ErrSuperseded
	}
	return nil
}

// undoubted answers ErrSuperseded during a doubt: an end is for good, and such a list proves none. It asks in a statement
// of its own. The one of hold can have waited for another copy, and PostgreSQL answers it by what was stored before that
// wait. A later statement sees what that copy has stored only while the transaction is read committed, as that of Apply
// is.
func (s Store) undoubted(ctx context.Context, tx pgx.Tx) error {
	var doubted bool
	if err := tx.QueryRow(ctx, `select `+s.doubted(), s.Source).Scan(&doubted); err != nil {
		return fmt.Errorf("signinlist: read whether the list is in doubt: %w", err)
	}
	if doubted {
		return ErrSuperseded
	}
	return nil
}

// stop stores that the list stops for why, which takes the place of each other reason but a doubt. As the stop begins, it
// has each connection cut that was let in by the list. Nobody is let in until it is over, so a stop that goes on for
// another reason needs no second row, and the cut spares a connection that is younger than the row. Before the first
// position there is no row that could say when a stop begins.
func (s Store) stop(ctx context.Context, tx pgx.Tx, first bool, why string) error {
	if !first {
		begun, err := tx.Exec(ctx, `update `+s.positions()+` set stopped_at = clock_timestamp(), stopped_why = $2 where source = $1 and stopped_at is null`, s.Source, why)
		if err != nil {
			return fmt.Errorf("signinlist: stop the list: %w", err)
		}
		if begun.RowsAffected() == 0 {
			if _, err := tx.Exec(ctx, `update `+s.positions()+` set stopped_why = $2 where source = $1 and not starts_with(stopped_why, $3)`, s.Source, why, inDoubt); err != nil {
				return fmt.Errorf("signinlist: store why the list is stopped: %w", err)
			}
			return nil
		}
	}
	_, err := ends.Store{Schema: s.Schema}.Write(ctx, tx, LabelKind, s.Source, Cause)
	return err
}

// takeTurns has the copies wait for each other until the end of tx while no row of the source stands that they could
// wait at.
func (s Store) takeTurns(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, "signin_list_positions "+s.Source); err != nil {
		return fmt.Errorf("signinlist: wait for the other copies' first read of the list: %w", err)
	}
	return nil
}

// see stores at, and stops the list where another entry is stored for its number, or another history.
func (s Store) see(ctx context.Context, tx pgx.Tx, first bool, at signinends.Position) error {
	fresh, err := s.keep(ctx, tx, at.History, at.Number, at.EntryID)
	if err != nil || !fresh {
		return err
	}
	var contradicted bool
	if err := tx.QueryRow(ctx, `select `+s.contradicted(), s.Source).Scan(&contradicted); err != nil {
		return fmt.Errorf("signinlist: read whether the stored positions contradict each other: %w", err)
	}
	if !contradicted {
		return nil
	}
	return s.stop(ctx, tx, first, inDoubt+contradiction)
}

func (s Store) keep(ctx context.Context, tx pgx.Tx, history string, number int64, entries ...string) (fresh bool, err error) {
	kept, err := tx.Exec(ctx, `insert into `+s.seen()+` (source, history, number, entry) select $1::text, $2::text, $3::bigint, unnest($4::text[]) on conflict do nothing`,
		s.Source, history, number, entries)
	if err != nil {
		return false, fmt.Errorf("signinlist: store a position that the service has signed: %w", err)
	}
	return kept.RowsAffected() > 0, nil
}

// reach deletes each position up to the one of reply, which all have to be among those that its read has found in
// the list. Another copy can have stored one since that read began, and the next read then looks for it.
func (s Store) reach(ctx context.Context, tx pgx.Tx, reply signinends.Reply) error {
	rows, err := tx.Query(ctx, `delete from `+s.seen()+` where source = $1 and history = $2 and number <= $3 returning history, number, entry`,
		s.Source, reply.Position.History, reply.Position.Number)
	if err != nil {
		return fmt.Errorf("signinlist: delete the positions that are applied: %w", err)
	}
	reached, err := pgx.CollectRows(rows, pgx.RowToStructByPos[signinends.Position])
	if err != nil {
		return fmt.Errorf("signinlist: delete the positions that are applied: %w", err)
	}
	found := make(map[signinends.Position]bool, len(reply.Seen))
	for _, at := range reply.Seen {
		found[at] = true
	}
	if slices.ContainsFunc(reached, func(at signinends.Position) bool { return !found[at] }) {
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
		s.Source, reply.History, kinds, records, numbers, entries, times)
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

// Doubt is a stop that no reply ends: the list had gone back, contradicted itself or begun another history. At is
// the position that was applied before it, and zero where none was. Seen are the others that the service had signed.
// Since is zero where only rows of signin_list_seen have the list in doubt.
type Doubt struct {
	At    signinends.Position
	Seen  []signinends.Position
	Since time.Time
	Why   string
}

// ClearDoubt ends the doubt in the list and answers it. It forgets the position and each one that the service has
// signed, so nobody gets in by the list until it is read whole and confirmed. Each end that the list has named
// stays. Where the list has no such stop it changes nothing and answers ErrNoDoubt.
func (s Store) ClearDoubt(ctx context.Context) (Doubt, error) {
	var cleared Doubt
	var stands bool
	var history, entry, why, before *string
	var number *int64
	var since *time.Time
	err := s.Pool.QueryRow(ctx, `with doubt as materialized (
			select `+s.doubted()+` as stands
		), cleared as (
			delete from `+s.positions()+` where source = $1 and (select stands from doubt) returning history, number, entry, stopped_at, stopped_why
		), forgotten as (
			delete from `+s.seen()+` where source = $1 and (select stands from doubt) returning history, number, entry
		)
		select stands, cleared.*, (select min(entry) from forgotten where not (`+signedRow+`) and entry <> '`+doubtEntry+`'),
			(select coalesce(jsonb_agg(jsonb_build_object('history', history, 'number', number, 'entry_id', entry) order by number, entry), '[]')
				from forgotten where `+signedRow+`)
		from doubt left join cleared on true`, s.Source).
		Scan(&stands, &history, &number, &entry, &since, &why, &before, &cleared.Seen)
	switch {
	case err != nil:
		return Doubt{}, fmt.Errorf("signinlist: end the doubt in the list: %w", err)
	case !stands:
		return Doubt{}, ErrNoDoubt
	case history != nil:
		cleared.At = signinends.Position{History: *history, Number: *number, EntryID: *entry}
	}
	switch {
	case why != nil && strings.HasPrefix(*why, inDoubt):
		cleared.Since, cleared.Why = *since, strings.TrimPrefix(*why, inDoubt)
	case before != nil:
		cleared.Why = *before
	default:
		cleared.Why = contradiction
	}
	return cleared, nil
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
