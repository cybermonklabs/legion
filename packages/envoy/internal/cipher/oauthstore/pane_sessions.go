package oauthstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/fold"
)

// ErrPaneSessionHeld is what each *PaneSessionHeldError is: the refusal of a pane session name
// that the registering machine's person does not hold. The name belongs to another person, whatever
// the name's rows; or it was bound, before names were bound to a person, to another machine that no
// exchange entry lists now or whose entry names no person now, and no other machine registers it; or
// (Bound) an identity acting for another person holds its live session binding.
var ErrPaneSessionHeld = errors.New("the registering machine's person does not hold this pane session name")

// PaneSessionHeldError is RegisterPaneSession's refusal of a session name that belongs to another
// person than the registering machine's, whether the name's rows are live, lapsed, released or
// swept. It is ErrPaneSessionHeld (errors.Is). Session is the name, Holder the machine that first
// registered it, and Person the person the name belongs to, or "" for a name bound, before names
// were bound to a person, to a machine that no exchange entry lists now or whose entry names no
// person now, which no other machine registers. With Bound set it is instead the refusal of a name
// whose session binding (oauth_session_bindings) Holder holds (PaneSessionHold), which acts for
// Person, another person than the machine's, or, with Person "", of a name held with no expiry or
// for a live actor binding, where the broker cannot tell the person it is held for; Holder is then
// "" where no binding row of the name is left (oauth.Provider.RegisterPaneSession).
type PaneSessionHeldError struct {
	Session, Holder, Person string
	Bound                   bool
}

func (e *PaneSessionHeldError) Error() string {
	switch {
	case e.Bound && e.Person == "":
		return fmt.Sprintf("the pane session name %s is held with no expiry or for a live actor binding, and this broker cannot tell the person it is held for (session binding holder %q)", e.Session, e.Holder)
	case e.Bound:
		return fmt.Sprintf("%s: %s is held by %s, which acts for %s, under its session binding", ErrPaneSessionHeld, e.Session, e.Holder, e.Person)
	case e.Person == "":
		return fmt.Sprintf("%s: %s is bound to %s, which registered it first and which no exchange entry lists now or whose entry names no person now", ErrPaneSessionHeld, e.Session, e.Holder)
	}
	return fmt.Sprintf("%s: %s belongs to %s, the person of %s, which registered it first", ErrPaneSessionHeld, e.Session, e.Person, e.Holder)
}

// Unwrap is ErrPaneSessionHeld.
func (e *PaneSessionHeldError) Unwrap() error { return ErrPaneSessionHeld }

// PaneRegistrant is the machine whose daemon writes a pane's registration (RegisterPaneSession),
// and the person it acts for.
type PaneRegistrant struct {
	// The principal of the machine identity whose subject token authenticated the write: the
	// registrar, since a box registers its own panes.
	Machine string
	// The person the machine's exchange entry names, whom a name the write binds belongs to.
	Person string
	// PersonOf answers the person the exchange entry of a machine names now, or "" for none. It
	// decides whom a name bound before names were bound to a person (a row with no person) belongs
	// to: the person its machine's entry names now.
	PersonOf func(machine string) string
	// Hold judges who holds the name, as the write reads it in its transaction once it holds the
	// name's hold lock (PaneSessionHold): an error refuses the write, which then writes nothing.
	// With Hold nil the write takes no such lock and reads no holder.
	Hold func(PaneSessionHold) error
}

// PaneSessionRegistration is one machine's registration of one pane session name as the broker
// holds it after a write (RegisterPaneSession), and whether that write set it.
type PaneSessionRegistration struct {
	// When the broker stops honouring it unless it is written again.
	ExpiresAt time.Time
	// The thumbprint of the key the session's panes prove.
	JKT string
	// The generation of the write that last set it.
	Generation int64
	// Whether the write set it: false for a write of a lower generation than the live row's,
	// which left the row as it stood.
	Applied bool
	// The thumbprint of the key the write took off the row, empty when it kept the row's key,
	// created the row or was not applied.
	Replaced string
}

// RegisterPaneSession records that the pane of the machine registrant.Machine proving the key
// whose RFC 7638 thumbprint is jkt may trade under the session name session (a pane-session trade,
// which names the machine and carries no machine token), until PodSessionRetention from now, and
// answers the registration as it now stands. It is what POST /v1/oauth/exchange/pane-sessions
// writes for a box's daemon once the route has verified the machine's subject token and its
// exchange entry, which names registrant.Person.
//
// A session name belongs, for good, to the person the machine that first registered it acted for
// (a row of pane_session_registrars, which keeps that machine and that person), and any machine
// acting for that person registers it. A write by a machine acting for another person is refused
// with a *PaneSessionHeldError naming the name, the first machine and the person, and writes
// nothing. Persons are compared as fold.Login folds them. A name bound before names were bound to
// a person, a row with no person, belongs to the person its machine's entry names now
// (registrant.PersonOf), and the first write it lets through records registrant.Person on it; when
// no exchange entry lists that machine now or its entry names no person now, only that machine
// writes it. A write that read the name with no person, and whose record finds a person another
// write recorded since, as a broker whose settings map the name's machine to another person can,
// is judged by that person instead: it is refused for another person, and writes nothing. Each
// machine's own row of the name keeps the generation rule: a write of a lower generation than a
// live, unreleased row's leaves that row as it stands and is answered it, though it still records
// registrant.Person on a name that records none, so a write an old incarnation of a role sent that
// commits after the new incarnation's leaves the new key in place. Every other write sets the row
// whole: its key, its generation and an expiry PodSessionRetention from now, or the row's own
// expiry where that is later, and clears its release. A release moves no expiry, so a write over a
// released row keeps that row's expiry where it is the later one; nothing else of a lapsed or
// released row stays.
//
// With registrant.Hold set, the write first takes the name's hold lock (lockSessionHold), which an
// actor binding's registration takes too, then reads who holds the name (PaneSessionHold) in a
// statement of its own, and asks registrant.Hold; a refusal ends the write, which writes nothing.
// So the check of the hold and the write are one decision: the write reads the hold of a
// registration that committed while it waited on the lock, and a registration that comes later
// waits for the write to commit.
//
// It is one read-committed transaction of its own, for the reasons RegisterPodSession gives:
// the binding's read must see the binding a write it waited on committed. So a ctx already
// carrying a transaction is refused; no caller passes one.
func (s *Store) RegisterPaneSession(ctx context.Context, registrant PaneRegistrant, session, jkt string, generation int64) (PaneSessionRegistration, error) {
	if registrant.Machine == "" || registrant.Person == "" || jkt == "" {
		return PaneSessionRegistration{}, errors.New("register the pane's session name: the write names no machine, no person or no key, and a registration naming none admits nothing")
	}
	if _, joined := TxFrom(ctx); joined {
		return PaneSessionRegistration{}, errors.New("register the pane's session name: the write opens a read-committed transaction of its own, and the context already carries one")
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return PaneSessionRegistration{}, fmt.Errorf("register the pane's session name: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	stored, err := s.writePaneSession(WithTx(ctx, tx), registrant, session, jkt, generation)
	if err == nil {
		err = tx.Commit(ctx)
	}
	var held *PaneSessionHeldError
	switch {
	case errors.As(err, &held):
		return PaneSessionRegistration{}, err
	case err != nil:
		return PaneSessionRegistration{}, fmt.Errorf("register the pane's session name: %w", err)
	}
	return stored, nil
}

// writePaneSession is RegisterPaneSession's write, in the transaction ctx carries: it has
// registrant.Hold judge who holds the name under the name's hold lock; it binds the name to
// registrant's machine and person when nothing is bound to it yet, refuses a name that belongs to
// another person, and records registrant's person on a name bound with none. Where that record
// changes no row, another write recorded a person on the name after this one read it: a statement
// of its own then reads that person, and the write refuses the name where it is another person
// than registrant's. Then it locks the machine's row of the name and inserts it, applies the
// generation rule to a live, unreleased row, or sets a lapsed or released row whole.
func (s *Store) writePaneSession(ctx context.Context, registrant PaneRegistrant, session, jkt string, generation int64) (PaneSessionRegistration, error) {
	machine := registrant.Machine
	if registrant.Hold != nil {
		if err := s.lockSessionHold(ctx, session); err != nil {
			return PaneSessionRegistration{}, err
		}
		held, err := s.paneSessionHold(ctx, session)
		if err != nil {
			return PaneSessionRegistration{}, err
		}
		if err := registrant.Hold(held); err != nil {
			return PaneSessionRegistration{}, err
		}
	}
	if _, err := s.db(ctx).Exec(ctx, `insert into pane_session_registrars (session_name, machine, person) values ($1, $2, $3) on conflict (session_name) do nothing`,
		session, machine, registrant.Person); err != nil {
		return PaneSessionRegistration{}, fmt.Errorf("bind the session name: %w", err)
	}
	var holder, person string
	if err := s.db(ctx).QueryRow(ctx, `select machine, coalesce(person, '') from pane_session_registrars where session_name = $1`, session).Scan(&holder, &person); err != nil {
		return PaneSessionRegistration{}, fmt.Errorf("read the person the session name belongs to: %w", err)
	}
	owner := person
	switch {
	case owner != "":
	case holder == machine:
		owner = registrant.Person
	case registrant.PersonOf != nil:
		owner = registrant.PersonOf(holder)
	}
	if owner == "" || fold.Login(owner) != fold.Login(registrant.Person) {
		return PaneSessionRegistration{}, &PaneSessionHeldError{Session: session, Holder: holder, Person: owner}
	}
	if person == "" {
		recorded, err := s.db(ctx).Exec(ctx, `update pane_session_registrars set person = $2 where session_name = $1 and person is null`, session, registrant.Person)
		if err != nil {
			return PaneSessionRegistration{}, fmt.Errorf("record the person the session name belongs to: %w", err)
		}
		if recorded.RowsAffected() == 0 {
			if err := s.db(ctx).QueryRow(ctx, `select coalesce(person, '') from pane_session_registrars where session_name = $1`, session).Scan(&person); err != nil {
				return PaneSessionRegistration{}, fmt.Errorf("read the person the session name belongs to: %w", err)
			}
			if fold.Login(person) != fold.Login(registrant.Person) {
				return PaneSessionRegistration{}, &PaneSessionHeldError{Session: session, Holder: holder, Person: person}
			}
		}
	}
	var row PaneSessionRegistration
	var live bool
	err := s.db(ctx).QueryRow(ctx, `select expires_at, jkt, generation, expires_at > now() and released_at is null
		from oauth_pane_sessions where machine = $1 and session = $2 for update`, machine, session).Scan(&row.ExpiresAt, &row.JKT, &row.Generation, &live)
	found := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return PaneSessionRegistration{}, fmt.Errorf("read the pane's registration: %w", err)
	}
	if found && live && generation < row.Generation {
		return row, nil
	}
	stored := PaneSessionRegistration{Applied: true}
	err = s.db(ctx).QueryRow(ctx, `insert into oauth_pane_sessions (machine, session, jkt, generation, expires_at)
		values ($1, $2, $3, $4, $5)
		on conflict (machine, session) do update set jkt = excluded.jkt, generation = excluded.generation,
			expires_at = greatest(oauth_pane_sessions.expires_at, excluded.expires_at), released_at = null
		returning expires_at, jkt, generation`,
		machine, session, jkt, generation, time.Now().Add(PodSessionRetention)).Scan(&stored.ExpiresAt, &stored.JKT, &stored.Generation)
	if err != nil {
		return PaneSessionRegistration{}, fmt.Errorf("write the pane's registration: %w", err)
	}
	if found && live && row.JKT != stored.JKT {
		stored.Replaced = row.JKT
	}
	return stored, nil
}

// PaneSessionRegistered answers the thumbprint of the key the machine machine's live, unreleased
// registration of session is bound to, or "" when there is none, and the person the name belongs
// to (pane_session_registrars), or "" for a name bound before names were bound to a person, which
// records none. The exchange admits a trade of that machine naming session only when this is the
// key the trade's DPoP proof presented and, where a person is answered, that person is the one the
// machine's entry names now (oauth.Provider's pane admission). A name
// exchange.ValidSession refuses is one the registration route never wrote a row of, so it is
// answered "" without a query, which also keeps a NUL byte, which Postgres refuses in text, out of
// it.
func (s *Store) PaneSessionRegistered(ctx context.Context, machine, session string) (jkt, person string, err error) {
	if !exchange.ValidSession(session) {
		return "", "", nil
	}
	err = s.db(ctx).QueryRow(ctx, `select pane.jkt, coalesce(registrar.person, '') from oauth_pane_sessions pane
		left join pane_session_registrars registrar on registrar.session_name = pane.session
		where pane.machine = $1 and pane.session = $2 and pane.expires_at > now() and pane.released_at is null`, machine, session).Scan(&jkt, &person)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", "", nil
	case err != nil:
		return "", "", fmt.Errorf("read the pane's session registration: %w", err)
	}
	return jkt, person, nil
}

// ReleasePaneSession marks released the machine machine's live registration of session when its
// generation is at most generation, and answers released: 1 when the machine's live row of the
// name at a generation at most generation is released once it commits, by this call or an earlier
// one, and 0 otherwise. It is what POST /v1/oauth/exchange/pane-sessions/release does for a box's
// daemon as a pane ends. A row of a higher generation, which a later incarnation of the role
// wrote, stays live and counts 0, so an old incarnation's release never ends its successor's
// trades. Nothing is deleted, no expiry moves, the name stays bound to its person, and a row
// released before keeps the moment of its first release, so a repeat answers the same. A name
// exchange.ValidSession refuses matches no row and answers 0 without a query.
func (s *Store) ReleasePaneSession(ctx context.Context, machine, session string, generation int64) (int, error) {
	if !exchange.ValidSession(session) {
		return 0, nil
	}
	var released int
	err := s.db(ctx).QueryRow(ctx, `with marked as (
			update oauth_pane_sessions set released_at = coalesce(released_at, now())
			where machine = $1 and session = $2 and generation <= $3 and expires_at > now()
			returning 1)
		select count(*) from marked`, machine, session, generation).Scan(&released)
	if err != nil {
		return 0, fmt.Errorf("release the pane's session name: %w", err)
	}
	return released, nil
}
