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
}

func (e *SessionHeldError) Error() string {
	return ErrSessionHeld.Error() + ": " + e.Session
}

func (e *SessionHeldError) Unwrap() error { return ErrSessionHeld }

func (e *SessionHeldError) HolderKind(claimant string) string {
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
	case kind == KindPod && HeldByOIDCAccount(e.Holder):
		return "the instances of an OIDC issuer's workload account"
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

// HeldByOIDCAccount reports whether principal, a KindPod principal, is the account of a workload
// an OIDC issuer BROKER_OIDC_ISSUERS lists vouches for (account:oidc:<issuer name>:<account>),
// not a Kubernetes service account's: a refusal names the two kinds of holder apart.
func HeldByOIDCAccount(principal string) bool {
	return strings.HasPrefix(principal, "account:oidc:")
}

// OIDCWorkloadAccount reports whether account, the verified account of a registration
// (PodEvidence.Account), is a workload's of an OIDC issuer BROKER_OIDC_ISSUERS lists
// (oidc:<issuer name>:<account>), not a Kubernetes service account's.
func OIDCWorkloadAccount(account string) bool {
	return strings.HasPrefix(account, "oidc:")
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
	// MoveFrom is the one holder Session may be taken from: the legacy account, for a verified
	// person's pod, or the other instance of the same person's session (Provider.instanceMoveFrom).
	MoveFrom string
	// LegacyMove says MoveFrom is the legacy account (BROKER_LEGACY_SESSION_MOVE_ACCOUNT). The take
	// then ends the legacy account's tokens under Session (endLegacyHolderTokens). An instance move
	// ends no token here: the registration that moved the session fenced the instance it left
	// (fenceOtherInstances).
	LegacyMove bool
}

// SessionHolding is a session name's binding: Holder the principal it names, Pane whether that
// principal last claimed it through a pane's trade, and Registrar and Person the machine and person
// the name's pane registration records (pane_session_registrars), "" for none. A name nobody holds
// has the zero SessionHolding.
type SessionHolding struct {
	Holder, Registrar, Person string
	Pane                      bool
}

// SessionHolder reads session's binding, a lapsed one too: a trade with the holder's enrolled key
// extends that one for its holder (ExchangeClaim.Key).
func (s *Store) SessionHolder(ctx context.Context, session string) (SessionHolding, error) {
	return s.sessionHolding(ctx, session, "")
}

const stillHeld = ` and binding.expires_at > now()`

// LiveSessionHolder reads session's binding while it is live. It is no call of LiveSessionHolders with
// one name: over a full table PostgreSQL plans a read by a list anew each time, which takes longer than
// the read.
func (s *Store) LiveSessionHolder(ctx context.Context, session string) (SessionHolding, error) {
	return s.sessionHolding(ctx, session, stillHeld)
}

const holdingsOf = `binding.principal, binding.pane, coalesce(registrar.machine, ''), coalesce(registrar.person, '')
	from oauth_session_bindings binding left join pane_session_registrars registrar on registrar.session_name = binding.session
	where binding.session = `

func (s *Store) sessionHolding(ctx context.Context, session, condition string) (SessionHolding, error) {
	var held SessionHolding
	err := ReadByKey(ctx, s.db(ctx), `select `+holdingsOf+`$1`+condition, session, &held.Holder, &held.Pane, &held.Registrar, &held.Person)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return SessionHolding{}, fmt.Errorf("read the holder of the session name: %w", err)
	}
	return held, nil
}

// LiveSessionHolders reads the live binding of each of sessions in one statement. A name with no
// live binding has no entry in the answer.
func (s *Store) LiveSessionHolders(ctx context.Context, sessions []string) (map[string]SessionHolding, error) {
	holdings := make(map[string]SessionHolding)
	var both pgx.Batch
	both.Queue(findByKeys)
	both.Queue(`select binding.session, `+holdingsOf+`any($1::text[])`+stillHeld, sessions).Query(func(rows pgx.Rows) error {
		var session string
		var held SessionHolding
		_, err := pgx.ForEachRow(rows, []any{&session, &held.Holder, &held.Pane, &held.Registrar, &held.Person}, func() error {
			holdings[session] = held
			return nil
		})
		return err
	})
	if err := s.db(ctx).SendBatch(ctx, &both).Close(); err != nil {
		return nil, fmt.Errorf("read the holders of session names: %w", err)
	}
	return holdings, nil
}

type SessionHandover struct {
	Session, From, To, Registrar string
}

type SessionTake struct {
	From       string
	HandedOver bool
	Moved      bool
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

func (s *Store) bindSession(ctx context.Context, claim ExchangeClaim) (SessionTake, error) {
	session, principal, fixed := claim.Session, claim.Principal, claim.Fixed
	db, until := s.db(ctx), claim.Expires.Add(SessionRetention)
	reservedFor, reserved := s.Reserved[session]
	if claim.MoveFrom != "" && reserved && reservedFor != principal {
		return SessionTake{}, &SessionHeldError{Session: session, Holder: reservedFor, Fixed: true}
	}
	handover, listed := s.sessionHandovers[session]
	declared := listed && !fixed && handover.To == principal && (handover.Registrar == "" || handover.Registrar == claim.Registrar)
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
			values ($1, $2, case when $4 then `+heldByConfiguration+` else $3 end, $5 and not $4)
			on conflict (session) do nothing`, session, principal, until, fixed, claim.Pane)
		if err != nil {
			return SessionTake{}, fmt.Errorf("bind session name: %w", err)
		}
		if inserted.RowsAffected() == 1 {
			return SessionTake{}, nil
		}
	}
	handOver := declared && holder == handover.From
	from := ""
	if handOver {
		from = handover.From
	} else if !fixed {
		from = claim.MoveFrom
	}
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
			expires_at = case when $4 then `+heldByConfiguration+` when principal = $2 then greatest(expires_at, $3) else $3 end,
			pane = $10 and not $4
		where session = $1 and ($4 or principal = $2 or expires_at <= now()
			or ((principal = any($5::text[]) or ($7 <> '' and principal = $7) or ($8 <> '' and principal = $8) or ($9 <> '' and principal = $9 and pane))
				and expires_at <> `+heldByConfiguration+` and not $6))`,
		session, principal, until, fixed, s.PairedWith(principal), reserved, from, ownSignIn, claim.SamePerson, claim.Pane)
	if err != nil {
		return SessionTake{}, fmt.Errorf("bind session name: %w", err)
	}
	if updated.RowsAffected() == 0 {
		refused := &SessionHeldError{Session: session, Holder: holder, Fixed: held || reserved}
		if declared && holder != handover.From {
			refused.DeclaredFrom = handover.From
		}
		return SessionTake{}, refused
	}
	if live && holder != principal {
		moved := !handOver && from != "" && from == holder
		if moved && claim.LegacyMove {
			if _, err := db.Exec(ctx, endLegacyHolderTokens, session, holder); err != nil {
				return SessionTake{}, fmt.Errorf("end the tokens of the moved session name: %w", err)
			}
		}
		return SessionTake{From: holder, HandedOver: handOver, Moved: moved,
			SamePerson: claim.SamePerson != "" && holder == claim.SamePerson && pane}, nil
	}
	return SessionTake{}, nil
}

// legacyHolderTokenWhere selects a token stored under the session name $1 whose principal is $2.
const legacyHolderTokenWhere = `(request #>> '{session,extra,session}') = $1 and (request #>> '{session,username}') = $2`

// endLegacyHolderTokens ends, in the transaction of a legacy move's take, every token that the legacy
// account $2 holds under the moved name $1: its access tokens and its narrowed ones, so that no copy
// of one acts as the session once the person's pod holds it. The account gets its tokens by token
// exchange alone, which issues no refresh token. The request of each token it ends leaves an ended
// right, so the copies of the broker cut that token's connections at the hub (EndedRights). It locks
// the rows of each table in the order of their signatures, plain ones first, as LockTokensSQL and
// EndTokensSQL do.
var endLegacyHolderTokens = `with access as materialized (` + LockTokensSQL(legacyHolderTokenWhere) + `),
		ended_access as (update oauth_access_tokens t set active = false from access where t.signature = access.signature returning t.request_id),
		narrowed as materialized (select signature from oauth_narrowed_access_tokens
			where active and ` + legacyHolderTokenWhere + ` order by signature for no key update),
		ended_narrowed as (update oauth_narrowed_access_tokens t set active = false from narrowed where t.signature = narrowed.signature returning t.request_id)
	insert into ended_rights (kind, record, cause)
		select 'token', request_id, 'session_moved' from (select request_id from ended_access union select request_id from ended_narrowed) ended
		order by request_id`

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

// NameRegistered reports whether session is the name of a pod's or a pane's session, or of a session that
// anybody but the person principal ever enrolled. An enrollment from before carry_principal goes by the
// person that it acted for.
func (s *Store) NameRegistered(ctx context.Context, session, principal string) (registered bool, err error) {
	err = s.db(ctx).QueryRow(ctx, `select exists (select from pod_session_registrars where session_name = $1)
		or exists (select from pane_session_registrars where session_name = $1)
		or exists (select from enrollments where session_id = $1
			and coalesce(carry_principal, 'person:' || lower(operator collate "C"), '') <> $2)`,
		session, principal).Scan(&registered)
	if err != nil {
		return false, fmt.Errorf("read who registered a session name: %w", err)
	}
	return registered, nil
}

// AnotherKeyHolds reports whether a live enrollment or a live access token of session is bound to another
// key than the one whose thumbprint is jkt, or to none.
func (s *Store) AnotherKeyHolds(ctx context.Context, session, jkt string) (another bool, err error) {
	token := func(row, live string) string {
		return ` or exists (select from ` + row + ` where request #>> '{session,extra,session}' = $1
			and coalesce(request #>> '{session,jwk_thumbprint}', '') <> $2 and ` + live + `)`
	}
	err = s.db(ctx).QueryRow(ctx, `select exists (select from enrollments where session_id = $1 and thumbprint <> $2
			and revoked_at is null and enrollment_lease_live(lease_expires_at))`+
		token("oauth_access_tokens a", `a.active and a.expires_at > now() and (select origin.live from `+originSQL("a.request")+` origin)`)+
		token("oauth_narrowed_access_tokens n", NarrowedLive), session, jkt).Scan(&another)
	if err != nil {
		return false, fmt.Errorf("read the keys that hold a session name: %w", err)
	}
	return another, nil
}

// LockSessionName has each transaction that gives a session's name to somebody new take its turn: the
// registration of a pod and of a pane, an enrollment, and the token for a session that Dispatch asks for.
// They write different tables, so without it each could find the name free in the other's. A transaction
// takes it after the locks of serviceends and accesscount and before the name's rows.
func (s *Store) LockSessionName(ctx context.Context, session string) error {
	if _, err := s.db(ctx).Exec(ctx, `select pg_advisory_xact_lock(hashtextextended('session-name ' || $1, 0))`, session); err != nil {
		return fmt.Errorf("lock the session name: %w", err)
	}
	return nil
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
			on conflict (session) do update set principal = excluded.principal, expires_at = excluded.expires_at, pane = false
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
