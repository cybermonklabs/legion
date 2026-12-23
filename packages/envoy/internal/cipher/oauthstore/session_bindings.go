package oauthstore

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ErrSessionHeld is a session name another principal holds and the claimant may not take, and is
// not admitted under: no account pair (SetSessionPairs), declared handover (SetSessionHandovers)
// or key the holder enrolled under the name (ExchangeClaim.Key) admits the claim, no acting
// machine (ExchangeClaim.Actor) holds the name, or the configuration fixes the name, which none of
// them reaches. A pair reads the claimant's own pairs and does not chain. Every refusal is a
// *SessionHeldError, which names the holder for the caller to describe; its text names the
// session alone.
var ErrSessionHeld = errors.New("oauthstore: another identity holds this session name")

// SessionHeldError is a claim refused because Holder, the principal read under the name's row
// lock, holds Session and the claimant may neither take it nor write under it. Fixed says the
// configuration holds the
// name: the holder's claim has no expiry, or the name is one Reserved fixes for an entry, which
// nothing but that entry's own claim takes. DeclaredFrom is set where a declared handover named
// the claimant and the session and was refused because Holder is not the handover's From. It is
// ErrSessionHeld (errors.Is), and its text names the session alone: the caller decides how much
// of the holder to say, and to whom.
type SessionHeldError struct {
	Session, Holder string
	Fixed           bool
	DeclaredFrom    string
}

func (e *SessionHeldError) Error() string {
	return ErrSessionHeld.Error() + ": " + e.Session
}

func (e *SessionHeldError) Unwrap() error { return ErrSessionHeld }

// SessionRetention is how long a session name stays its principal's after the last token minted
// under it expires: 90 days. Until then the name is refused to every other principal but an
// account paired with its principal (SetSessionPairs) and a registered pod a declared handover
// admits (SetSessionHandovers), which take it, and a person whose trade the principal, a machine,
// acted in (ExchangeClaim.Actor), which writes under it while the machine keeps it; none of them
// reaches a name the configuration fixes. A pair does not chain: an account paired only with the
// principal's pair is refused too. A trade proved with the key of the principal's own live
// enrollment of the name writes under it and leaves it the principal's (ExchangeClaim.Key). After
// the retention, the sweep deletes the row and the name is anyone's to claim.
//
// It bounds how many names the table keeps, and it is safe to state because a name moves to a
// principal not paired with its own, and given no declared handover, only once its principal has
// stopped using it for longer than any credential the exchange accepts can sit unused: the
// longest, a machine login, lapses at most 30 days after its last refresh
// (BROKER_LAUNCHER_CREDENTIAL_SECONDS' ceiling), a pod's
// projected token at most a day after it was minted, a workflow run's within the hour. A
// principal coming back after 90 days comes back through a new login approved by a person, a new
// pod or a new run, and nothing it held before is still spendable. It is far past how long a
// Legion role sits idle between assignments, which is hours or days.
//
// It is a constant rather than a setting because the bound follows from those ceilings, not from
// anything a deployment chooses: shorter would hand a name over while its principal could still
// return, and longer only keeps rows. An operator who must free a name sooner deletes its row
// from oauth_session_bindings.
const SessionRetention = 90 * 24 * time.Hour

// heldByConfiguration is the expires_at of a session name an entry fixes, which ReserveSessions
// and a fixed entry's own BindSession write and nothing lets lapse: the name is its entry's for as
// long as the configuration says so, and Sweep's expires_at <= now() never selects it.
const heldByConfiguration = "'infinity'::timestamptz"

// BindSession claims the session name for principal until SessionRetention past expires, the
// moment the token the claim is made for expires, and reports ErrSessionHeld when another
// principal holds it and principal may not take it. fixed says the configuration of the process
// making the claim fixes the name for principal; the claim then holds the name with no expiry and
// takes it from whoever holds it. BindSession answers the principal it took the name from, one
// whose claim had not run out, by a fixed claim or a pair's (below); it answers "" for a name
// that was unheld, run out or already principal's.
//
// The name is the principal's from its first claim: the same principal re-claiming it extends
// the claim and never shortens it, any other principal is refused for as long as the claim
// stands, and an unheld name, or one whose claim has run out, is claimed outright. A name an
// entry fixes is held by ReserveSessions before its entry's first claim, so a stranger is refused
// it by this same rule, and never runs out. Without this, any caller that may exchange could name
// any session string, and a token naming another principal's session would be believed by
// everything downstream that believes the token.
//
// Beside a fixed claim, an account paired with the holder takes a live name
// (SetSessionPairs, PairedWith; with none set, none is paired),
// so a deployment whose pods move to another account keeps each role's session name, which the
// role's new pod would otherwise be refused. A pair works both ways: pods moved back take the
// names back the same way. It does not chain: a claim reads the claimant's own pairs, and every
// pair works both ways, so with A paired with B and B with C, C takes a name B holds and never one
// A holds. And it never takes a name the configuration fixes: one held with no expiry
// (ReserveSessions, a fixed claim), nor one Reserved fixes for anyone, though another principal
// still holds it as an ordinary claim, since such a name goes to its entry at the entry's own
// claim and to nobody else. A take holds the name for the taker's own claim, SessionRetention past
// expires, not for what was left of the holder's; only a principal re-claiming its own name keeps
// the later of the two expiries.
//
// A token exchange may also take a live name by a declared handover (BindExchangeSession,
// SetSessionHandovers), after proving the declared registrar's registration of its pod, and a
// person's sign-in is admitted under a live name the machine it signed in on holds, which the
// machine keeps (ExchangeClaim.Actor). BindSession carries neither a registrar nor an actor and
// never admits either, so an enrollment gets neither. Like a pair, neither reaches a fixed or
// reserved name. A token exchange proved with the key of the holder's own live enrollment of the
// name writes under it without taking it (ExchangeClaim.Key); BindSession carries no key, so an
// enrollment never does.
//
// The configuration decides here, at the claim, rather than at ReserveSessions: two replicas
// started with configurations that disagree, as during a rollout that re-points a fixed name,
// each give the name to the principal their own configuration fixes it for when that principal
// asks, so the entry the configuration fixes a name for is never refused its own name, and a
// re-point takes effect at the new entry's first exchange.
//
// It runs in the transaction ctx carries (WithTx, BeginTX), so an enrollment's claim commits or
// rolls back with the enrollment and an exchange's with the token it is made for, and in one of
// its own when ctx carries none. It locks the name's row first (select ... for update), inserting
// the claim when there is none, and then one update writes the claim, or, for a claim the holder's
// own enrollment admits (ExchangeClaim.Key), one that extends the holder's hold and changes no
// holder; the first update's where is the only place a claim is refused. The lock is what makes
// two claims racing for one name end with one holder: the second waits on the row the first holds,
// and under read committed then reads and decides on the row the first committed, so a claimant
// not paired with the new holder is refused and one paired with it takes the name in turn; under
// repeatable read it fails with a serialization error instead and writes nothing. The holder it
// answers is the one the lock read, which is the holder the deciding update read, so a claim that
// committed while this one waited is the one named, and so is the holder a refusal names
// (SessionHeldError).
func (s *Store) BindSession(ctx context.Context, session, principal string, fixed bool, expires time.Time) (string, error) {
	take, err := s.BindExchangeSession(ctx, ExchangeClaim{Session: session, Principal: principal, Fixed: fixed, Expires: expires})
	return take.From, err
}

// ExchangeClaim is the claim a token exchange makes on the session name of the token it mints
// (BindExchangeSession): BindSession's session, principal, fixed and expires, and what the
// exchange proved beyond the subject token.
type ExchangeClaim struct {
	Session, Principal string
	Fixed              bool
	Expires            time.Time
	// Registrar is the registrar whose registration of the pod the exchange proved, "" for a
	// trade no registration gates. Only a non-fixed claim carrying one may take a name by a
	// declared handover.
	Registrar string
	// Actor is the principal of the machine that acted for Principal in the trade, or "" for a
	// trade with no actor or one whose machine's own trade under Session would not be granted now
	// (oauth.Provider.actingMachine).
	//
	// A claim carrying an actor is admitted under a live name that actor holds as an ordinary claim,
	// never a fixed or reserved one, and takes nothing: the actor keeps the name, its hold carried to
	// SessionRetention past Expires where that is later, so the name outlives the token the claim is
	// made for. The actor is the machine a person signed in on, which the trade proved by that
	// machine's own identity token: whoever presents that token could trade as the machine under this
	// name, so the admission lets nobody write under it who could not before, and since the holder
	// does not change, no person signed in on a machine of that account excludes the machine or
	// another such person, nor keeps the name once they no longer hold a machine's token. It is what
	// lets a session that traded as its machine before its person signed in keep writing under its
	// name once it trades as the person.
	Actor string
	// Key is the thumbprint of the key the trade's DPoP proof is signed with, and KeyHolder the
	// holder of the name whose enrollment of it the exchange found that key on before its
	// transaction (HolderEnrollment, read with no lock), both given only for a machine's own trade
	// the rule is offered to whose key matched (oauth's enrolledKeyHolder), and "" for every other.
	//
	// Where KeyHolder still holds the name when the claim locks it, its hold live or lapsed, and
	// Key is the key of the holder's own live session enrollment of that name, the trade writes
	// under the name and the name stays the holder's: the claim extends the holder's own hold, as
	// the holder's claim would, and changes no holder. Only the holder can have put such a key
	// there: a session enrollment binds its name to the principal that made it and is refused a
	// name any other principal holds (enroll.Service.Create), and the rule reads session
	// enrollments alone, since a pod's enrollment may take a name its paired account holds. The
	// key alone is the credential: the trading machine is not compared with anything the enrollment
	// records. A process that holds the subject token and not the key is refused by this rule, as
	// is a key enrolled under another name and one whose enrollment has ended or lapsed. It takes
	// no fixed or reserved name, and a fixed claim never reaches it. Ending the enrollment refuses
	// the next such trade and ends no token already minted, which lives to its own expiry.
	Key, KeyHolder string
}

// SessionHolder answers the principal the name's row records, its hold live or lapsed, or "" for a
// name no row holds. It takes no lock: the claim that follows locks the row and decides on what it
// reads then.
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

// CurrentBindingPrincipal reads one exact, proved and unexpired generation from the binding
// store. Use the pool directly so the read cannot inherit an older transaction snapshot. A
// reservation or an older writer's row can have an ID without a proved start and is not proof.
func (s *Store) CurrentBindingPrincipal(ctx context.Context, session, id string) (string, error) {
	var principal string
	err := s.pool.QueryRow(ctx, `select principal from oauth_session_bindings
		where session = $1 and binding_id = $2::text::uuid and binding_proved
			and bound_at is not null and expires_at > clock_timestamp()`, session, id).Scan(&principal)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read current delivery binding: %w", err)
	}
	return principal, nil
}

// SessionHandover declares the one session name a registered pod of To may take from From, after
// the exchange proves Registrar's registration of that pod. To is the pod provider's principal
// spelling, From is any principal spelling, and Registrar is a ServiceAccount subject.
type SessionHandover struct {
	Session, From, To, Registrar string
}

// SessionTake is what a name's claim replaced, or the holder and enrollment it wrote under. From
// is the principal of the live claim it replaced, or "" when the name was unheld, lapsed or
// already the claimant's, and when the claimant was admitted under the name its acting machine
// keeps (ExchangeClaim.Actor); HandedOver says a declared handover admitted the take, rather than
// a fixed claim or an account pair. Holder and Enrollment name the holder that keeps the name and
// its enrollment whose key admitted the write (ExchangeClaim.Key); both are "" for every other
// claim, and From is "" beside them, since nothing was taken.
// BoundAt and BindingID prove the claimant's own generation. They are absent when its start is
// unknown or when the claimant was admitted under a name someone else keeps.
type SessionTake struct {
	From       string
	HandedOver bool
	Holder     string
	Enrollment string
	BoundAt    *time.Time
	BindingID  string
}

// BindExchangeSession makes BindSession's claim for a token exchange (ExchangeClaim). It changes
// the name's binding alone, in the transaction ctx carries or one of its own when ctx carries
// none, and no token already minted under the name.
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

// bindSession is the shared claim of BindSession and BindExchangeSession, made in the transaction
// ctx carries. An admission under the acting machine's name is decided on the row its lock read;
// every other claim's update's where alone decides whether the locked name may be taken.
func (s *Store) bindSession(ctx context.Context, claim ExchangeClaim) (SessionTake, error) {
	session, principal, fixed := claim.Session, claim.Principal, claim.Fixed
	db, until := s.db(ctx), claim.Expires.Add(SessionRetention)
	handover, listed := s.sessionHandovers[session]
	declared := listed && claim.Registrar != "" && !fixed && handover.To == principal && handover.Registrar == claim.Registrar
	from := ""
	if declared {
		from = handover.From
	}
	// holder, live and held are the name's row as its lock read it: the principal holding it,
	// whether that hold had not run out, and whether the configuration holds it with no expiry.
	var holder string
	var live, held bool
	for {
		err := db.QueryRow(ctx, `select principal, expires_at > now(), expires_at = `+heldByConfiguration+` from oauth_session_bindings where session = $1 for update`,
			session).Scan(&holder, &live, &held)
		if err == nil {
			break
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return SessionTake{}, fmt.Errorf("bind session name: %w", err)
		}
		// No row: this is the name's first claim, unless another claim inserted the row since
		// the select read, in which case the insert writes nothing and the next pass locks and
		// reads that claim's row.
		var boundAt time.Time
		var bindingID string
		err = db.QueryRow(ctx, `insert into oauth_session_bindings (session, principal, expires_at, bound_at)
			values ($1, $2, case when $4 then `+heldByConfiguration+` else $3 end, clock_timestamp())
			on conflict (session) do nothing returning bound_at, binding_id::text`, session, principal, until, fixed).Scan(&boundAt, &bindingID)
		if err == nil {
			return SessionTake{BoundAt: &boundAt, BindingID: bindingID}, nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return SessionTake{}, fmt.Errorf("bind session name: %w", err)
		}
	}
	if live && strings.HasPrefix(holder, edgeDeliveryPrincipal) {
		return SessionTake{}, &SessionHeldError{Session: session, Holder: holder}
	}
	_, reserved := s.Reserved[session]
	if claim.Actor != "" && !fixed && holder == claim.Actor && holder != principal && live && !held && !reserved {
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
			// A name a fixed claim holds with no expiry is the configuration's: this update leaves
			// it as it is, and the claim below refuses it.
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
	var boundAt *time.Time
	var bindingID string
	err := db.QueryRow(ctx, `update oauth_session_bindings set principal = $2,
			expires_at = case when $4 then `+heldByConfiguration+` when principal = $2 then greatest(expires_at, $3) else $3 end,
			bound_at = case when principal <> $2 or expires_at <= now() then clock_timestamp() else bound_at end
		where session = $1 and ($4 or principal = $2 or expires_at <= now()
			or ((principal = any($5::text[]) or ($7 <> '' and principal = $7)) and expires_at <> `+heldByConfiguration+` and not $6))
		returning bound_at, case when bound_at is null then '' else binding_id::text end`,
		session, principal, until, fixed, s.PairedWith(principal), reserved, from).Scan(&boundAt, &bindingID)
	if errors.Is(err, pgx.ErrNoRows) {
		refused := &SessionHeldError{Session: session, Holder: holder, Fixed: held || reserved}
		if declared && holder != handover.From {
			refused.DeclaredFrom = handover.From
		}
		return SessionTake{}, refused
	}
	if err != nil {
		return SessionTake{}, fmt.Errorf("bind session name: %w", err)
	}
	if live && holder != principal {
		return SessionTake{From: holder, HandedOver: declared && holder == handover.From, BoundAt: boundAt, BindingID: bindingID}, nil
	}
	return SessionTake{BoundAt: boundAt, BindingID: bindingID}, nil
}

// MarkSessionBindingProved records a mint or grant's own claim while its transaction still
// holds the row lock. The ID comes from BindExchangeSession in that transaction, so it cannot
// have moved; a zero-row update on a repeated mint means the generation is already marked.
func (s *Store) MarkSessionBindingProved(ctx context.Context, session, bindingID string) error {
	state, err := txOf(ctx)
	if err != nil {
		return err
	}
	if _, err := state.tx.Exec(ctx, `update oauth_session_bindings set binding_proved = true
		where session = $1 and binding_id = $2::text::uuid and not binding_proved`, session, bindingID); err != nil {
		return fmt.Errorf("mark the session binding generation proved: %w", err)
	}
	return nil
}

// AdmittingHolder is the principal under whose name a claim carrying it as its actor would be
// admitted (BindExchangeSession): the holder of a live, ordinary claim on session, which no
// configuration fixes or reserves, or "" for a name unheld, run out, held with no expiry or
// reserved. It locks nothing and decides nothing: the exchange reads it before its transaction to
// tell whether its trade depends on the acting machine's authorization at all, and the claim
// decides again on the row it locks.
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

// HolderEnrollment answers the id of holder's live session enrollment of session whose key's
// thumbprint is thumbprint (ExchangeClaim.Key), or "" when there is none, read with no lock in the
// transaction ctx carries or none: a token exchange asks it before its transaction, to learn
// whether the trade's key matches before it asks Dispatch anything, and the claim asks it again
// under the name's lock, which is what decides. Live is the test enroll.Service.Lookup
// authenticates an enrollment's own requests by. carry_principal is the principal a session
// enrollment's name is bound under (enroll.Service.Create; an enrollment's carry and name
// principals differ for a pod alone), so it is the holder exactly when the holder enrolled the
// key. An end committed after the read refuses the next trade, not this one.
func (s *Store) HolderEnrollment(ctx context.Context, session, holder, thumbprint string) (string, error) {
	if thumbprint == "" {
		// No key proved: nothing to match, and no read.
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

// SetSessionHandovers replaces the declared handovers, keyed by session; nil or empty declares
// none. The token exchange alone supplies the proved registrar a claim needs to match an entry.
// It must be called before the store serves, since claims read the declarations with no lock.
func (s *Store) SetSessionHandovers(handovers []SessionHandover) {
	declared := make(map[string]SessionHandover, len(handovers))
	for _, handover := range handovers {
		declared[handover.Session] = handover
	}
	s.sessionHandovers = declared
}

// SetSessionPairs pairs the two principals of each of pairs for session names, each principal
// spelled as the kubernetes identity provider spells an account ("account:" and the ServiceAccount
// subject), and replaces whatever pairs were set before; nil or empty pairs nothing. Either
// principal of a pair takes a session name the other holds (BindSession), so it writes each pair
// both ways and the set is symmetric by construction. It is what lets an operator move a
// deployment's pods to another account without each role's new pod being refused its own session
// name, as cmd/cipherd reads BROKER_SESSION_ACCOUNT_PAIRS. It must be called before the store
// serves an enrollment or a token exchange, since the claims read the pairs with no lock.
func (s *Store) SetSessionPairs(pairs [][2]string) {
	paired := make(map[string][]string, 2*len(pairs))
	for _, pair := range pairs {
		paired[pair[0]] = append(paired[pair[0]], pair[1])
		paired[pair[1]] = append(paired[pair[1]], pair[0])
	}
	s.sessionPairs = paired
}

// PairedWith is every principal SetSessionPairs paired principal with, the pairs a claim by
// principal reads (BindSession): principal takes a session name any of them holds, and, since
// every pair works both ways, each of them takes one principal holds. A claim reads the
// claimant's own pairs alone, so a pair does not chain: with A paired with B and B with C, C takes
// a name B holds and never one A holds. It is nil for a principal in no pair, and the slice is the
// store's own, which the caller must not write to.
func (s *Store) PairedWith(principal string) []string {
	return s.sessionPairs[principal]
}

// ReserveSessions holds every session name reserved maps to a principal (the names the entries of
// the configuration fix, exchange.Set.Reservations) for that principal, with no expiry, unless
// another principal holds it, and answers each name it left with another principal mapped to that
// holder. A name an earlier configuration fixed and this one does not is handed back to the
// ordinary rule, its principal holding it for SessionRetention from now.
//
// It takes nothing: it is what refuses a stranger a fixed name before the entry's own caller has
// ever exchanged, and a name another principal holds already refuses strangers. Taking is
// BindSession's, at the fixed entry's own claim, so a replica started with an older configuration
// that reserves after a newer one cannot take back a name the newer one has re-pointed.
//
// It is one statement, so the names are reserved together or not at all, and a BindSession racing
// it waits on the row it is writing.
func (s *Store) ReserveSessions(ctx context.Context, reserved map[string]string) (map[string]string, error) {
	sessions, principals := make([]string, 0, len(reserved)), make([]string, 0, len(reserved))
	for session, principal := range reserved {
		sessions, principals = append(sessions, session), append(principals, principal)
	}
	rows, err := s.db(ctx).Query(ctx, `with released as (
			update oauth_session_bindings set expires_at = $3
			where expires_at = `+heldByConfiguration+` and session <> all($1)
		), held as (
			insert into oauth_session_bindings (session, principal, expires_at)
			select session, principal, `+heldByConfiguration+` from unnest($1::text[], $2::text[]) as r (session, principal)
			on conflict (session) do update set principal = excluded.principal, expires_at = excluded.expires_at
			where oauth_session_bindings.principal = excluded.principal or oauth_session_bindings.expires_at <= now()
			returning session
		)
		select session, principal from oauth_session_bindings
		where session = any($1) and session not in (select session from held)`,
		sessions, principals, time.Now().Add(SessionRetention))
	if err != nil {
		return nil, fmt.Errorf("reserve the session names the configuration fixes: %w", err)
	}
	defer rows.Close()
	left := map[string]string{}
	for rows.Next() {
		var session, holder string
		if err := rows.Scan(&session, &holder); err != nil {
			return nil, fmt.Errorf("reserve the session names the configuration fixes: %w", err)
		}
		left[session] = holder
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reserve the session names the configuration fixes: %w", err)
	}
	return left, nil
}
