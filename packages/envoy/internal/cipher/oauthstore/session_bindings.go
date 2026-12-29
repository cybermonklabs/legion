package oauthstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/fold"
)

var ErrSessionHeld = errors.New("oauthstore: another identity holds this session name")

type SessionHeldError struct {
	Session, Holder string
	Fixed           bool
	DeclaredFrom    string
	// Registered says a live actor binding of the name names Holder, so the name stays with that
	// principal until the binding ends, whatever any broker's settings fix. Fixed is true with it,
	// since the hold it refuses is one no expiry ends, but the refusal is not this broker's
	// settings: they may fix the name for the claimant itself.
	Registered bool
}

func (e *SessionHeldError) Error() string {
	return ErrSessionHeld.Error() + ": " + e.Session
}

func (e *SessionHeldError) Unwrap() error { return ErrSessionHeld }

func (e *SessionHeldError) HolderKind(claimant string) string {
	if e.Registered && e.Holder == "" {
		return "the identity that registered the name, which the registration that holds it did not record"
	}
	if e.Registered {
		return "the identity a live actor binding registered it for"
	}
	if e.Fixed {
		return "the identity the broker's configuration fixes it for"
	}
	kind, person := KindOf(e.Holder)
	claimed, own := KindOf(claimant)
	same := person != "" && fold.Login(person) == fold.Login(own)
	switch {
	case kind == KindPerson && same:
		return "the same person's own identity"
	case kind == KindPerson:
		return "another person"
	case kind == KindSignIn && same && claimed == KindSignIn:
		return "another Dispatch sign-in of the same person"
	case kind == KindSignIn && same:
		return "a Dispatch sign-in of the same person"
	case kind == KindSignIn:
		return "another person's Dispatch sign-in"
	case kind == KindMachine:
		return "a machine's own Google identity"
	case kind == KindPod:
		return "a Kubernetes service account's pods"
	case kind == KindWorkflow:
		return "a GitHub Actions workflow"
	}
	return "another identity"
}

type PrincipalKind int

const (
	KindOther PrincipalKind = iota
	KindPerson
	KindSignIn
	KindMachine
	KindPod
	KindWorkflow
)

func KindOf(principal string) (PrincipalKind, string) {
	switch kind, rest, _ := strings.Cut(principal, ":"); kind {
	case "person":
		return KindPerson, rest
	case "consented":
		if at := strings.LastIndexByte(rest, ':'); at > 0 {
			return KindSignIn, rest[:at]
		}
	case "google":
		return KindMachine, ""
	case "account":
		return KindPod, ""
	case "workflow", "workflow-results":
		return KindWorkflow, ""
	}
	return KindOther, ""
}

func SignInOfPerson(holder, principal string) bool {
	held, of := KindOf(holder)
	claimant, person := KindOf(principal)
	return held == KindSignIn && claimant == KindPerson && of != "" && fold.Login(of) == fold.Login(person)
}

const SessionRetention = 90 * 24 * time.Hour

const heldByConfiguration = "'infinity'::timestamptz"

func (s *Store) BindSession(ctx context.Context, session, principal string, fixed bool, expires time.Time) (string, error) {
	take, err := s.BindExchangeSession(ctx, ExchangeClaim{Session: session, Principal: principal, Fixed: fixed, Expires: expires})
	return take.From, err
}

type ExchangeClaim struct {
	Session, Principal string
	Fixed              bool
	Expires            time.Time
	Registrar          string
	Actor              string
	Key, KeyHolder     string
	SamePerson         string
	Pane               bool
}

func (s *Store) SessionHolder(ctx context.Context, session string) (string, error) {
	var principal string
	err := s.db(ctx).QueryRow(ctx, `select principal from oauth_session_bindings where session = $1`, session).Scan(&principal)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the holder of the session name: %w", err)
	}
	return principal, nil
}

// LiveSessionHolding is a session name's live binding as LiveSessionHolder reads it: Holder the
// principal it names, Pane whether that principal last claimed it through a pane's trade, Fixed
// whether it has no expiry, as a hold the configuration or an actor binding makes (its
// registration, or a reservation pass while the binding is live), and Registrar and Person the
// machine and person the name's pane registration records (pane_session_registrars), "" for none.
type LiveSessionHolding struct {
	Holder, Registrar, Person string
	Pane, Fixed               bool
}

func (s *Store) LiveSessionHolder(ctx context.Context, session string) (LiveSessionHolding, error) {
	var held LiveSessionHolding
	err := s.db(ctx).QueryRow(ctx, `select binding.principal, binding.pane, binding.expires_at = `+heldByConfiguration+`,
			coalesce(registrar.machine, ''), coalesce(registrar.person, '')
		from oauth_session_bindings binding left join pane_session_registrars registrar on registrar.session_name = binding.session
		where binding.session = $1 and binding.expires_at > now()`, session).Scan(&held.Holder, &held.Pane, &held.Fixed, &held.Registrar, &held.Person)
	if errors.Is(err, pgx.ErrNoRows) {
		return LiveSessionHolding{}, nil
	}
	if err != nil {
		return LiveSessionHolding{}, fmt.Errorf("read the live holder of the session name: %w", err)
	}
	return held, nil
}

// PaneSessionHold is who holds a session name as the write of a pane's registration reads it,
// in its own transaction once it holds the name's hold lock (RegisterPaneSession): the name's live
// binding (LiveSessionHolding), and ActorBound, whether a live actor binding holds the name (a row
// of oauth_actor_bindings that has not ended). While one does, the name's binding counts as held
// whatever its expiry, the expiry an older broker's reservation pass gave the binding's hold and
// one that has passed too, and a name with no binding row is held by "".
type PaneSessionHold struct {
	LiveSessionHolding
	ActorBound bool
}

// lockSessionHold takes session's hold lock, a transaction-level advisory lock, in the transaction
// ctx carries. An actor binding's registration (RegisterActorBinding) takes it before it holds the
// name, and the write of a pane's registration (RegisterPaneSession) before it reads who holds the
// name, so that write reads the hold of a registration that committed while it waited, or the
// registration waits for the write to commit.
func (s *Store) lockSessionHold(ctx context.Context, session string) error {
	if _, err := s.db(ctx).Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('oauthstore.sessionHold:' || $1::text, 0))`, session); err != nil {
		return fmt.Errorf("wait for the session name's hold lock: %w", err)
	}
	return nil
}

// paneSessionHold reads who holds session (PaneSessionHold) in the transaction ctx carries. Its
// caller holds the name's hold lock (lockSessionHold) and reads this in a statement of its own
// after that lock, so the statement's snapshot holds what a registration it waited on committed.
func (s *Store) paneSessionHold(ctx context.Context, session string) (PaneSessionHold, error) {
	var held PaneSessionHold
	var live bool
	err := s.db(ctx).QueryRow(ctx, `select coalesce(binding.principal, ''), coalesce(binding.pane, false),
			coalesce(binding.expires_at = `+heldByConfiguration+`, false), coalesce(binding.expires_at > now(), false),
			coalesce(registrar.machine, ''), coalesce(registrar.person, ''),
			exists (select 1 from oauth_actor_bindings actor where actor.session = wanted.session and actor.ended_at is null)
		from (select $1::text as session) wanted
			left join oauth_session_bindings binding on binding.session = wanted.session
			left join pane_session_registrars registrar on registrar.session_name = wanted.session`,
		session).Scan(&held.Holder, &held.Pane, &held.Fixed, &live, &held.Registrar, &held.Person, &held.ActorBound)
	if err != nil {
		return PaneSessionHold{}, fmt.Errorf("read who holds the session name: %w", err)
	}
	if !live && !held.ActorBound {
		return PaneSessionHold{}, nil
	}
	return held, nil
}

type SessionHandover struct {
	Session, From, To, Registrar string
}

type SessionTake struct {
	From       string
	HandedOver bool
	SamePerson bool
	Holder     string
	Enrollment string
}

func (s *Store) BindExchangeSession(ctx context.Context, claim ExchangeClaim) (SessionTake, error) {
	ctx, err := s.BeginTX(ctx)
	if err != nil {
		return SessionTake{}, fmt.Errorf("bind session name: %w", err)
	}
	defer s.Rollback(ctx)
	take, err := s.bindSession(ctx, claim)
	if err != nil {
		return SessionTake{}, err
	}
	if err := s.Commit(ctx); err != nil {
		return SessionTake{}, fmt.Errorf("bind session name: %w", err)
	}
	return take, nil
}

// registeredFor answers the live actor binding of session that does not name principal: named is
// true where there is one, and holder the principal it names, "" for a binding that names none
// (migration 0075). While such a binding is live no claim takes the name, whatever the hold's
// expiry says, since a registration took the name for its own holder and a binding that names
// none cannot say the name is the claimant's. A claim of the principal the hold already names
// keeps it, and the registrar's own registration again (RegisterActorBinding) names the holder,
// which is the one claim that can prove the name is that account's.
func (s *Store) registeredFor(ctx context.Context, session, principal string) (string, bool, error) {
	var holder string
	err := s.db(ctx).QueryRow(ctx, `select coalesce(actor.holder, '') from oauth_actor_bindings actor
		where actor.session = $1 and actor.ended_at is null and actor.holder is distinct from $2`,
		session, principal).Scan(&holder)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("bind session name: read the name's actor binding: %w", err)
	}
	return holder, true, nil
}

// bindSession takes the name for claim's principal in the transaction ctx carries, as the claim's
// kind allows: a claim the settings fix (Fixed) takes it whatever holds it, every other claim only
// where the name is free, has lapsed, or the pair, hand-over, sign-in or same-person rules below
// allow the take. No claim of any kind takes the name while a live actor binding of it names a
// holder other than the claimant, a binding that names none among them (registeredFor), whatever
// the hold's expiry says: a registration took the name for its own holder, and neither a hold that
// has lapsed nor a name whose hold the sweep deleted is anyone else's to take while that binding
// is live. The principal the hold already names keeps it, and the registrar's own registration
// again (RegisterActorBinding) names the holder and is the repair of a binding an earlier release
// registered. A claim the settings fix is refused before the write as well, where the binding
// names another holder, since the settings do not take a registered name even from the identity
// that already holds it.
func (s *Store) bindSession(ctx context.Context, claim ExchangeClaim) (SessionTake, error) {
	session, principal, fixed := claim.Session, claim.Principal, claim.Fixed
	db, until := s.db(ctx), claim.Expires.Add(SessionRetention)
	if fixed {
		registered, named, err := s.registeredFor(ctx, session, principal)
		if err != nil {
			return SessionTake{}, err
		}
		if named && registered != "" {
			return SessionTake{}, &SessionHeldError{Session: session, Holder: registered, Fixed: true, Registered: true}
		}
	}
	handover, listed := s.sessionHandovers[session]
	declared := listed && !fixed && handover.To == principal && (handover.Registrar == "" || handover.Registrar == claim.Registrar)
	from := ""
	if declared {
		from = handover.From
	}
	var holder string
	var live, held, pane bool
	for {
		err := db.QueryRow(ctx, `select principal, expires_at > now(), expires_at = `+heldByConfiguration+`, pane from oauth_session_bindings where session = $1 for update`,
			session).Scan(&holder, &live, &held, &pane)
		if err == nil {
			break
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return SessionTake{}, fmt.Errorf("bind session name: %w", err)
		}
		inserted, err := db.Exec(ctx, `insert into oauth_session_bindings (session, principal, expires_at, pane)
			select $1, $2, case when $4 then `+heldByConfiguration+` else $3 end, $5 and not $4
			where not exists (select 1 from oauth_actor_bindings actor
				where actor.session = $1 and actor.ended_at is null and actor.holder is distinct from $2)
			on conflict (session) do nothing`, session, principal, until, fixed, claim.Pane)
		if err != nil {
			return SessionTake{}, fmt.Errorf("bind session name: %w", err)
		}
		if inserted.RowsAffected() == 1 {
			return SessionTake{}, nil
		}
		registered, named, err := s.registeredFor(ctx, session, principal)
		if err != nil {
			return SessionTake{}, err
		}
		if named {
			return SessionTake{}, &SessionHeldError{Session: session, Holder: registered, Fixed: true, Registered: true}
		}
	}
	_, reserved := s.Reserved[session]
	handOver := declared && holder == handover.From
	if claim.Actor != "" && !fixed && holder == claim.Actor && holder != principal && live && !held && !reserved && !handOver {
		if _, err := db.Exec(ctx, `update oauth_session_bindings set expires_at = greatest(expires_at, $2) where session = $1`, session, until); err != nil {
			return SessionTake{}, fmt.Errorf("bind session name: %w", err)
		}
		return SessionTake{}, nil
	}
	if claim.Key != "" && holder == claim.KeyHolder && holder != principal && !fixed && !reserved {
		enrollment, err := s.HolderEnrollment(ctx, session, holder, claim.Key)
		if err != nil {
			return SessionTake{}, err
		}
		if enrollment != "" {
			extended, err := db.Exec(ctx, `update oauth_session_bindings set expires_at = greatest(expires_at, $2)
				where session = $1 and expires_at <> `+heldByConfiguration, session, until)
			if err != nil {
				return SessionTake{}, fmt.Errorf("bind session name: %w", err)
			}
			if extended.RowsAffected() == 1 {
				return SessionTake{Holder: holder, Enrollment: enrollment}, nil
			}
		}
	}
	ownSignIn := ""
	if SignInOfPerson(holder, principal) {
		ownSignIn = holder
	}
	updated, err := db.Exec(ctx, `update oauth_session_bindings set principal = $2,
			expires_at = case
				when $4 and not exists (select 1 from oauth_actor_bindings actor
					where actor.session = $1 and actor.ended_at is null and actor.holder is distinct from $2) then `+heldByConfiguration+`
				when principal = $2 then greatest(expires_at, $3) else $3 end,
			pane = $10 and not $4
		where session = $1 and (principal = $2
			or (not exists (select 1 from oauth_actor_bindings actor
					where actor.session = $1 and actor.ended_at is null and actor.holder is distinct from $2)
				and ($4 or expires_at <= now()
					or ((principal = any($5::text[]) or ($7 <> '' and principal = $7) or ($8 <> '' and principal = $8) or ($9 <> '' and principal = $9 and pane))
						and expires_at <> `+heldByConfiguration+` and not $6))))`,
		session, principal, until, fixed, s.PairedWith(principal), reserved, from, ownSignIn, claim.SamePerson, claim.Pane)
	if err != nil {
		return SessionTake{}, fmt.Errorf("bind session name: %w", err)
	}
	if updated.RowsAffected() == 0 {
		refused := &SessionHeldError{Session: session, Holder: holder, Fixed: held || reserved}
		registered, named, err := s.registeredFor(ctx, session, principal)
		if err != nil {
			return SessionTake{}, err
		}
		if named {
			return SessionTake{}, &SessionHeldError{Session: session, Holder: registered, Fixed: true, Registered: true}
		}
		if declared && holder != handover.From {
			refused.DeclaredFrom = handover.From
		}
		return SessionTake{}, refused
	}
	if live && holder != principal {
		return SessionTake{From: holder, HandedOver: handOver, SamePerson: claim.SamePerson != "" && holder == claim.SamePerson && pane}, nil
	}
	return SessionTake{}, nil
}

func (s *Store) AdmittingHolder(ctx context.Context, session string) (string, error) {
	if _, reserved := s.Reserved[session]; reserved {
		return "", nil
	}
	var holder string
	err := s.db(ctx).QueryRow(ctx, `select principal from oauth_session_bindings
		where session = $1 and expires_at > now() and expires_at <> `+heldByConfiguration, session).Scan(&holder)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the holder of a session name: %w", err)
	}
	return holder, nil
}

func (s *Store) HolderEnrollment(ctx context.Context, session, holder, thumbprint string) (string, error) {
	if thumbprint == "" {
		return "", nil
	}
	var enrollment string
	err := s.db(ctx).QueryRow(ctx, `select id::text from enrollments
		where kind = 'session' and session_id = $1 and carry_principal = $2 and thumbprint = $3
			and revoked_at is null and enrollment_lease_live(lease_expires_at)
		order by created_at desc, id limit 1`, session, holder, thumbprint).Scan(&enrollment)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("bind session name: read the holder's enrollment of the name: %w", err)
	}
	return enrollment, nil
}

func (s *Store) SetSessionHandovers(handovers []SessionHandover) {
	declared := make(map[string]SessionHandover, len(handovers))
	for _, handover := range handovers {
		declared[handover.Session] = handover
	}
	s.sessionHandovers = declared
}

func (s *Store) DeclaresHandover(session, from, to string) bool {
	handover, listed := s.sessionHandovers[session]
	return listed && handover.From == from && handover.To == to && handover.Registrar == ""
}

func (s *Store) SetSessionPairs(pairs [][2]string) {
	paired := make(map[string][]string, 2*len(pairs))
	for _, pair := range pairs {
		paired[pair[0]] = append(paired[pair[0]], pair[1])
		paired[pair[1]] = append(paired[pair[1]], pair[0])
	}
	s.sessionPairs = paired
}

func (s *Store) PairedWith(principal string) []string {
	return s.sessionPairs[principal]
}

// ReserveSessions holds each session name reserved maps to its principal with no expiry, unless
// another principal holds it live, or a live actor binding of the name names another holder than
// the principal it is reserved for, a binding that names none among them: a registration took such
// a name for its own holder, and no settings may take it away while that binding is live, however
// the hold itself stands, lapsed or deleted by the sweep. It answers the names it left, with the
// holder it read for each, "" for a name whose hold row is gone. It gives every other hold with no expiry a SessionRetention expiry, so a name
// an earlier configuration fixed lapses in time, but not a hold of a session a live actor binding
// holds: the binding's registration made that hold, and a replica whose settings do not name the
// actor pilot, during a rollout of those settings, must not shorten it. For the same reason it
// gives a live hold with an expiry of a session a live actor binding holds no expiry again, as the
// pass of a broker from before that rule gave such a hold a SessionRetention expiry; a name
// reserved maps is left to the hold above. It gives no expiry back to a hold another principal
// took, which it reads from the holder the registration named (RegisterActorBinding), so a hold
// traded away while the registration's hold had an expiry keeps its own. A hold that has lapsed
// holds nothing, and keeps its expiry.
//
// It is one read-committed transaction of its own, so a ctx already carrying a transaction is
// refused; no caller passes one. It first takes a transaction-level advisory lock that every pass
// takes, so passes run one at a time: a pass locks the holds its settings do not fix, then the
// ones they fix, so two passes of brokers whose settings fix different names could each wait on a
// hold the other locked. The statement after the lock then locks the holds with no expiry that
// its settings do not fix, in session order, and so waits for a registration that holds the lock
// of one to commit. Its next statement takes a new snapshot, which includes the binding that
// registration committed, and gives an expiry only to the holds it locked. One statement would
// read the bindings from a snapshot taken before that wait: PostgreSQL rechecks the updated row
// after the wait, but no other table. A registration that locks one of the holds this pass
// locked, after that statement, waits for this transaction, then holds the name with no expiry
// again. A hold that statement did not lock, as one a registration makes after its snapshot, gets
// no expiry from this pass.
func (s *Store) ReserveSessions(ctx context.Context, reserved map[string]string) (map[string]string, error) {
	if _, joined := TxFrom(ctx); joined {
		return nil, errors.New("reserve the session names the configuration fixes: the pass opens a read-committed transaction of its own, and the context already carries one")
	}
	sessions, principals := make([]string, 0, len(reserved)), make([]string, 0, len(reserved))
	for session, principal := range reserved {
		sessions, principals = append(sessions, session), append(principals, principal)
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return nil, fmt.Errorf("reserve the session names the configuration fixes: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('oauthstore.ReserveSessions', 0))`); err != nil {
		return nil, fmt.Errorf("reserve the session names the configuration fixes: wait for another broker's pass: %w", err)
	}
	rows, err := tx.Query(ctx, `select session from oauth_session_bindings
		where expires_at = `+heldByConfiguration+` and session <> all($1) order by session for update`, sessions)
	if err != nil {
		return nil, fmt.Errorf("reserve the session names the configuration fixes: lock the other holds: %w", err)
	}
	locked, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("reserve the session names the configuration fixes: lock the other holds: %w", err)
	}
	rows, err = tx.Query(ctx, `with released as (
			update oauth_session_bindings set expires_at = $3
			where session = any($4)
				and not exists (select 1 from oauth_actor_bindings actor
					where actor.session = oauth_session_bindings.session and actor.ended_at is null)
		), restored as (
			update oauth_session_bindings set expires_at = `+heldByConfiguration+`
			where expires_at <> `+heldByConfiguration+` and expires_at > now() and session <> all($1)
				and exists (select 1 from oauth_actor_bindings actor
					where actor.session = oauth_session_bindings.session and actor.ended_at is null
						and actor.holder = oauth_session_bindings.principal)
		), held as (
			insert into oauth_session_bindings (session, principal, expires_at)
			select r.session, r.principal, `+heldByConfiguration+` from unnest($1::text[], $2::text[]) as r (session, principal)
			where not exists (select 1 from oauth_actor_bindings actor
				where actor.session = r.session and actor.ended_at is null
					and actor.holder is distinct from r.principal)
			on conflict (session) do update set principal = excluded.principal, expires_at = excluded.expires_at, pane = false
			where oauth_session_bindings.principal = excluded.principal or oauth_session_bindings.expires_at <= now()
			returning session
		)
		select r.session, coalesce(hold.principal, '') from unnest($1::text[]) as r (session)
		left join oauth_session_bindings hold on hold.session = r.session
		where r.session not in (select session from held)`,
		sessions, principals, time.Now().Add(SessionRetention), locked)
	if err != nil {
		return nil, fmt.Errorf("reserve the session names the configuration fixes: %w", err)
	}
	pairs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) ([2]string, error) {
		var pair [2]string
		err := row.Scan(&pair[0], &pair[1])
		return pair, err
	})
	if err != nil {
		return nil, fmt.Errorf("reserve the session names the configuration fixes: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("reserve the session names the configuration fixes: %w", err)
	}
	left := make(map[string]string, len(pairs))
	for _, pair := range pairs {
		left[pair[0]] = pair[1]
	}
	return left, nil
}
