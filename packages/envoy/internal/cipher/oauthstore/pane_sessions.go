package oauthstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
)

// ErrPaneSessionHeld is what RegisterPaneSession's refusal (*PaneSessionHeldError) is: the session
// name is bound to another machine, the one whose daemon first registered it, which holds it for
// good, whatever the name's rows.
var ErrPaneSessionHeld = errors.New("another machine holds this pane session name")

// PaneSessionHeldError is RegisterPaneSession's refusal of a session name bound to another
// machine: the one that first registered it, which holds it for good, whether its rows are live,
// lapsed, released or swept. It is ErrPaneSessionHeld (errors.Is); Session is the name and Holder
// the machine it is bound to, which the registration route names to the machine it refuses.
type PaneSessionHeldError struct{ Session, Holder string }

func (e *PaneSessionHeldError) Error() string {
	return fmt.Sprintf("%s: %s holds %s", ErrPaneSessionHeld, e.Holder, e.Session)
}

// Unwrap is ErrPaneSessionHeld.
func (e *PaneSessionHeldError) Unwrap() error { return ErrPaneSessionHeld }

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
	// which changed nothing.
	Applied bool
	// The thumbprint of the key the write took off the row, empty when it kept the row's key,
	// created the row or was not applied.
	Replaced string
}

// RegisterPaneSession records that the pane of the machine machine proving the key whose RFC 7638
// thumbprint is jkt may trade under the session name session (a pane-session trade, which names
// the machine and carries no machine token), until
// PodSessionRetention from now, and answers the registration as it now stands. It is what POST
// /v1/oauth/exchange/pane-sessions writes for a box's daemon once the route has verified the
// machine's subject token; machine is that identity's principal, which is the registrar, since a
// box registers its own panes.
//
// A session name is bound to the machine that first registered it, for good (a row of
// pane_session_registrars), and a write of a name bound to another machine is refused with a
// *PaneSessionHeldError naming the name and that machine, and writes nothing, as
// RegisterPodSession binds a pod session name to its registrar. The machine's own row of the name
// keeps the generation rule: a write of a lower generation than a live, unreleased row's changes
// nothing and is answered the row as it stands, so a write an old incarnation of a role sent that
// commits after the new incarnation's leaves the new key in place. Every other write sets the row
// whole: its key, its generation and an expiry PodSessionRetention from now, never earlier than
// the row's, and clears its release. A row that lapsed or was released carries nothing over.
//
// It is one read-committed transaction of its own, for the reasons RegisterPodSession gives:
// the binding's read must see the binding a write it waited on committed. So a ctx already
// carrying a transaction is refused; no caller passes one.
func (s *Store) RegisterPaneSession(ctx context.Context, machine, session, jkt string, generation int64) (PaneSessionRegistration, error) {
	if machine == "" || jkt == "" {
		return PaneSessionRegistration{}, errors.New("register the pane's session name: the write names no machine or no key, and a registration naming neither admits nothing")
	}
	if _, joined := TxFrom(ctx); joined {
		return PaneSessionRegistration{}, errors.New("register the pane's session name: the write opens a read-committed transaction of its own, and the context already carries one")
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return PaneSessionRegistration{}, fmt.Errorf("register the pane's session name: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	stored, err := s.writePaneSession(WithTx(ctx, tx), machine, session, jkt, generation)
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

// writePaneSession is RegisterPaneSession's write, in the transaction ctx carries: it binds the
// name to machine when no machine is bound to it yet and refuses a name bound to another, then
// locks the machine's row of the name and inserts it, applies the generation rule to a live,
// unreleased row, or sets a lapsed or released row whole.
func (s *Store) writePaneSession(ctx context.Context, machine, session, jkt string, generation int64) (PaneSessionRegistration, error) {
	if _, err := s.db(ctx).Exec(ctx, `insert into pane_session_registrars (session_name, machine) values ($1, $2) on conflict (session_name) do nothing`, session, machine); err != nil {
		return PaneSessionRegistration{}, fmt.Errorf("bind the session name: %w", err)
	}
	var holder string
	err := s.db(ctx).QueryRow(ctx, `select machine from pane_session_registrars where session_name = $1 and machine <> $2`, session, machine).Scan(&holder)
	switch {
	case err == nil:
		return PaneSessionRegistration{}, &PaneSessionHeldError{Session: session, Holder: holder}
	case !errors.Is(err, pgx.ErrNoRows):
		return PaneSessionRegistration{}, fmt.Errorf("read the machine the session name is bound to: %w", err)
	}
	var row PaneSessionRegistration
	var live bool
	err = s.db(ctx).QueryRow(ctx, `select expires_at, jkt, generation, expires_at > now() and released_at is null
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
// registration of session is bound to, or "" when there is none, and the generation of the write
// that last set the registration. The exchange admits a trade of that machine naming session only
// when this is the key the trade's DPoP proof presented (oauth.Provider's pane admission). A name
// exchange.ValidSession refuses is one the registration route never wrote a row of, so it is
// answered "" without a query, which also keeps a NUL byte, which Postgres refuses in text, out of
// it.
func (s *Store) PaneSessionRegistered(ctx context.Context, machine, session string) (jkt string, generation int64, err error) {
	if !exchange.ValidSession(session) {
		return "", 0, nil
	}
	err = s.db(ctx).QueryRow(ctx, `select jkt, generation from oauth_pane_sessions
		where machine = $1 and session = $2 and expires_at > now() and released_at is null`, machine, session).Scan(&jkt, &generation)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", 0, nil
	case err != nil:
		return "", 0, fmt.Errorf("read the pane's session registration: %w", err)
	}
	return jkt, generation, nil
}

// ReleasePaneSession marks released the machine machine's live registration of session when its
// generation is at most generation, and answers released: 1 when the machine's live row of the
// name at a generation at most generation is released once it commits, by this call or an earlier
// one, and 0 otherwise. It is what POST /v1/oauth/exchange/pane-sessions/release does for a box's
// daemon as a pane ends. A row of a higher generation, which a later incarnation of the role
// wrote, stays live and counts 0, so an old incarnation's release never ends its successor's
// trades. Nothing is deleted, no expiry moves, the name stays bound to the machine, and a row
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
