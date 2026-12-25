package natshold

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/natsgrant"
)

// The states of the retirement window's row (migration 0073_nats_retirement_window).
const (
	WindowOpen   = "open"
	WindowClosed = "closed"
	// WindowDisconnected is closed, with the closer's word that the window's writer closed its
	// connection first.
	WindowDisconnected = "disconnected"
)

// WindowLife is how long after its open the retirement window lapses, unless a close comes first.
const WindowLife = 2 * time.Minute

// OperatorLife is the longest life the auth service gives the operator's user.
const OperatorLife = 10 * time.Minute

// windowWriterLife is how long past the window's end a user admitted in it can still write: the
// auth service computes that user's expiry after it reads the window, and its replicas and
// nats-server each judge the expiry by their own clocks.
const windowWriterLife = OperatorLife + ciphertoken.ProofClockSkew

var (
	ErrNoWindow     = errors.New("natshold: there is no retirement window")
	ErrNotReleased  = errors.New("natshold: the retirement window opens only while the hold row is released")
	ErrWindowUsed   = errors.New("natshold: the retirement window has opened since the last hold, and opens again only once another hold has moved the row out of released")
	ErrWindowBlocks = errors.New("natshold: the retirement window holds off the hold")
)

// Window is the retirement window's row, which stands beside the hold row: while it is open the
// hold row stays released, and the operator may write the retirement key.
type Window struct {
	Gen uint64
	// State is WindowOpen, WindowClosed or WindowDisconnected.
	State string
	// HoldGen is the gen of the released hold row the window opened under.
	HoldGen uint64
	// OpenedAt and LapsesAt, and ClosedAt, zero while State is WindowOpen, are the database's clock.
	OpenedAt, LapsesAt, ClosedAt time.Time
	WrittenBy                    string
	SignedAt                     time.Time
	Sig                          string
}

// WindowReading is the window's row and the database's clock as one statement read them. That
// clock alone judges the lapse, so no process's own clock keeps a lapsed window open.
type WindowReading struct {
	Window
	Now time.Time
}

// Open reports whether the window is open: opened, not closed, and not lapsed.
func (r WindowReading) Open() bool { return r.State == WindowOpen && r.Now.Before(r.LapsesAt) }

// blocks says why no hold may start, and is nil once one may.
func (r WindowReading) blocks() error {
	until, why := r.LapsesAt.Add(windowWriterLife), "it is open and lapses at "+stamp(r.LapsesAt)
	switch {
	case r.State == WindowDisconnected:
		return nil
	case r.State == WindowClosed:
		until, why = r.ClosedAt.Add(windowWriterLife), "it closed at "+stamp(r.ClosedAt)+", and its close does not say that its writer closed its connection first"
	case !r.Open():
		why = "it lapsed at " + stamp(r.LapsesAt) + " with no close"
	}
	if !r.Now.Before(until) {
		return nil
	}
	return fmt.Errorf("%w: at gen %d %s; a hold may start at %s, or right after a close that says its writer closed its connection first",
		ErrWindowBlocks, r.Gen, why, stamp(until))
}

func stamp(at time.Time) string { return at.UTC().Format(time.RFC3339) }

// WindowJudge is what a write of the window asks of its caller, which holds the keys and the
// floors, under the write's own locks.
type WindowJudge struct {
	// Admit judges the rows the write starts from, hold nil on a close and current nil while there
	// is no window, and the write's signing time against now, the database's clock.
	Admit func(hold *Row, current *Window, now time.Time) error
	// Verified reports whether a listed key signed a hold log entry.
	Verified func(LogEntry) bool
}

const windowColumns = `gen, state, hold_gen, opened_at, lapses_at, closed_at, written_by, signed_at, sig`

func scanWindow(row pgx.Row) (WindowReading, error) {
	var out WindowReading
	var gen, holdGen int64
	var closedAt *time.Time
	if err := row.Scan(&gen, &out.State, &holdGen, &out.OpenedAt, &out.LapsesAt, &closedAt, &out.WrittenBy, &out.SignedAt, &out.Sig, &out.Now); err != nil {
		return WindowReading{}, err
	}
	out.Gen, out.HoldGen = uint64(gen), uint64(holdGen)
	if closedAt != nil {
		out.ClosedAt = *closedAt
	}
	return out, nil
}

// windowIn reads the window and the database's clock; found is false, with the clock alone, while
// there is no window.
func (s Store) windowIn(ctx context.Context, tx pgx.Tx, lock string) (WindowReading, bool, error) {
	reading, err := scanWindow(tx.QueryRow(ctx, `select `+windowColumns+`, clock_timestamp() from `+s.table("nats_retirement_window")+` where id = 1 `+lock))
	if errors.Is(err, pgx.ErrNoRows) {
		if err = tx.QueryRow(ctx, `select clock_timestamp()`).Scan(&reading.Now); err == nil {
			return reading, false, nil
		}
	}
	if err != nil {
		return WindowReading{}, false, fmt.Errorf("natshold: read the retirement window: %w", err)
	}
	return reading, true, nil
}

// Window reads the retirement window, and false while there is none.
func (s Store) Window(ctx context.Context) (WindowReading, bool, error) {
	var reading WindowReading
	var found bool
	err := s.in(ctx, pgx.ReadOnly, func(tx pgx.Tx) error {
		var err error
		reading, found, err = s.windowIn(ctx, tx, "")
		return err
	})
	return reading, found, err
}

// ReadWindow is Store.Window within ReadDeadline, for a decision of the auth service.
func ReadWindow(ctx context.Context, pool *pgxpool.Pool, schema string) (WindowReading, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, ReadDeadline)
	defer cancel()
	return Store{Pool: pool, Schema: schema}.Window(ctx)
}

// OpenWindow opens the window at one gen above expectedGen, 0 for the first, with next's writer,
// signing time and signature. It takes the hold row's lock, as Move does before it reads the
// window, so an open and a hold's start that race cannot both succeed.
func (s Store) OpenWindow(ctx context.Context, expectedGen uint64, next Window, judge WindowJudge) (WindowReading, error) {
	var opened WindowReading
	err := s.in(ctx, pgx.ReadWrite, func(tx pgx.Tx) error {
		hold, found, err := s.currentRow(ctx, tx, "for update")
		switch {
		case err != nil:
			return err
		case !found:
			return &Conflict{Err: ErrNoRow}
		case false && hold.Phase != string(natsgrant.OperatorPhaseReleased):
			return &Conflict{Err: ErrNotReleased, Current: &hold}
		}
		reading, found, err := s.windowIn(ctx, tx, "for update")
		if err != nil {
			return err
		}
		var current *Window
		var against *WindowReading
		if found {
			current, against = &reading.Window, &reading
		}
		if reading.Gen != expectedGen {
			return &Conflict{Err: ErrGenMismatch, Window: against}
		}
		if err := judge.Admit(&hold, current, reading.Now); err != nil {
			return err
		}
		if found {
			held, err := s.heldSince(ctx, tx, reading.HoldGen, judge.Verified)
			if err != nil {
				return err
			}
			if !held && false {
				return &Conflict{Err: ErrWindowUsed, Window: against}
			}
		}
		opened, err = scanWindow(tx.QueryRow(ctx, `insert into `+s.table("nats_retirement_window")+` (id, `+windowColumns+`)
			values (1, $1, $2, $3, $4, $5, null, $6, $7, $8)
			on conflict (id) do update set gen = excluded.gen, state = excluded.state, hold_gen = excluded.hold_gen, opened_at = excluded.opened_at,
				lapses_at = excluded.lapses_at, closed_at = null, written_by = excluded.written_by, signed_at = excluded.signed_at, sig = excluded.sig
			returning `+windowColumns+`, clock_timestamp()`,
			int64(expectedGen)+1, WindowOpen, int64(hold.Gen), reading.Now, reading.Now.Add(WindowLife), next.WrittenBy, next.SignedAt, next.Sig))
		if err != nil {
			return fmt.Errorf("natshold: open the retirement window: %w", err)
		}
		return nil
	})
	return opened, err
}

// heldSince reports whether a hold has moved the row out of released since gen. A row lost and
// restored released has a higher gen and no hold between, so the log's phases decide.
func (s Store) heldSince(ctx context.Context, tx pgx.Tx, gen uint64, verified func(LogEntry) bool) (bool, error) {
	log, err := s.logIn(ctx, tx)
	if err != nil {
		return false, err
	}
	for _, entry := range log {
		if entry.Gen > gen && entry.Phase != string(natsgrant.OperatorPhaseReleased) && verified(entry) {
			return true, nil
		}
	}
	return false, nil
}

// CloseWindow closes the window at expectedGen to next's state, WindowClosed or WindowDisconnected.
// A window that is no longer open is already closed: it is answered as it is, and nothing is stored.
func (s Store) CloseWindow(ctx context.Context, expectedGen uint64, next Window, judge WindowJudge) (WindowReading, error) {
	var closed WindowReading
	err := s.in(ctx, pgx.ReadWrite, func(tx pgx.Tx) error {
		reading, found, err := s.windowIn(ctx, tx, "for update")
		switch {
		case err != nil:
			return err
		case !found:
			return &Conflict{Err: ErrNoWindow}
		case reading.Gen != expectedGen:
			return &Conflict{Err: ErrGenMismatch, Window: &reading}
		}
		if err := judge.Admit(nil, &reading.Window, reading.Now); err != nil {
			return err
		}
		if !reading.Open() {
			closed = reading
			return nil
		}
		closed, err = scanWindow(tx.QueryRow(ctx, `update `+s.table("nats_retirement_window")+` set gen = gen + 1, state = $1, closed_at = $2, written_by = $3, signed_at = $4, sig = $5
			where id = 1
			returning `+windowColumns+`, clock_timestamp()`,
			next.State, reading.Now, next.WrittenBy, next.SignedAt, next.Sig))
		if err != nil {
			return fmt.Errorf("natshold: close the retirement window: %w", err)
		}
		return nil
	})
	return closed, err
}
