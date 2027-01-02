package oauthstore

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"time"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/handler/rfc8693"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

var (
	_ oauth2.Session          = (*ExchangeSession)(nil)
	_ rfc8693.Session         = (*ExchangeSession)(nil)
	_ oauth2.DPoPBoundSession = (*ExchangeSession)(nil)
)

var ErrUnsupportedActorClaim = errors.New("oauthstore: delegation act claim cannot be stored")

const PodSessionRetention = 24 * time.Hour

// ExchangeSession is the session an exchanged token's request runs on: the *oauth2.DefaultSession
// every other grant of this provider uses, with the subject and actor token claims the RFC 8693
// handlers deposit on it beside it. It is what rfc8693.Session asks of a session, and embedding
// the default one means a row written from either kind reads back into either kind, so the
// machine login's stored sessions keep working unchanged.
//
// Both claim maps are stored, not dropped as the library's own session drops them: an
// introspection of an exchanged token answers from the row, and the claims the exchange decided
// on are part of what the row has to say.
type ExchangeSession struct {
	*oauth2.DefaultSession

	// SubjectToken is the verified claims of the subject token the exchange was made against: a
	// pod's service-account token, a workflow run's GitHub token, a machine's Google identity
	// token, a person's own Google identity token, or a machine access token.
	SubjectToken map[string]any `json:"subject_token,omitempty"`

	// ActorToken is the verified claims of the actor token: a machine's Google identity token
	// beside a person's sign-in, or the daemon's own access token beside a registered session.
	// It is stored because an introspection of the issued token answers from the row.
	ActorToken map[string]any `json:"actor_token,omitempty"`

	Principal string `json:"-"`

	Instance string `json:"-"`

	IssueCreateEligible bool `json:"-"`

	Registrar string `json:"-"`

	ActorPrincipal string `json:"-"`

	AdmittedUntil time.Time `json:"-"`

	DelegatingSession string `json:"-"`

	VerifiedIssuer string `json:"-"`

	Fleet string `json:"-"`

	AccessLifetime time.Duration `json:"-"`

	AccessDeadline time.Time `json:"-"`

	SubjectSignature string `json:"-"`

	SubjectExpiresAt time.Time `json:"-"`

	// Origin is the authority that the token comes from. The store keeps it beside the session's
	// JSON, and a read answers what the row says of it.
	Origin Origin `json:"-"`

	// Decided holds the typed claims the exchange builds across its decision and issuance steps,
	// avoiding repeated decoding of Extra between steps. It is written to Extra once before
	// issuance (SetClaims) and is not serialized directly.
	Decided oauthwire.Claims `json:"-"`

	// actorErr records a failure of SetClaimActor, whose library interface returns no error:
	// ErrUnsupportedActorClaim for an act claim the typed schema cannot hold, or the failure to
	// read the session's own claims. Storage checks it in sessionOf before persisting any token
	// row.
	actorErr error
}

func NewExchangeSession() *ExchangeSession {
	return &ExchangeSession{DefaultSession: &oauth2.DefaultSession{Extra: map[string]any{}}}
}

func (s *ExchangeSession) StartAccessLifetime(checked time.Time) {
	if s.AccessLifetime > 0 {
		s.AccessDeadline = checked.UTC().Add(s.AccessLifetime)
	}
}

func (s *ExchangeSession) SetExpiresAt(key oauth2.TokenType, exp time.Time) {
	if s.DefaultSession == nil {
		s.DefaultSession = &oauth2.DefaultSession{}
	}
	if key == oauth2.AccessToken && s.AccessLifetime > 0 {
		latest := s.AccessDeadline
		if latest.IsZero() {
			latest = time.Now().UTC()
		}
		if exp.After(latest) {
			exp = latest
		}
	}
	if key == oauth2.AccessToken && !s.AdmittedUntil.IsZero() && exp.After(s.AdmittedUntil) {
		exp = s.AdmittedUntil
	}
	s.DefaultSession.SetExpiresAt(key, exp)
}

func (s *ExchangeSession) SetSubjectToken(token map[string]any) { s.SubjectToken = token }

func (s *ExchangeSession) GetSubjectToken() map[string]any { return s.SubjectToken }

func (s *ExchangeSession) SetActorToken(token map[string]any) { s.ActorToken = token }

func (s *ExchangeSession) GetActorToken() map[string]any { return s.ActorToken }

func (s *ExchangeSession) SetClaimActor(act map[string]any) {
	if s.DelegatingSession != "" {
		act = map[string]any{"sub": s.DelegatingSession}
	}
	actor, err := oauthwire.ActorFrom(act)
	if err != nil {
		s.actorErr = fmt.Errorf("%w: %w", ErrUnsupportedActorClaim, err)
		return
	}
	claims, err := s.Claims()
	if err != nil {
		s.actorErr = fmt.Errorf("oauthstore: session claims: %w", err)
		return
	}
	s.actorErr = nil
	claims.Act = actor
	s.SetClaims(claims)
}

// Claims are the session's claims, read through the one reader (oauthwire.ReadClaims), the zero
// Claims for a session that holds none.
func (s *ExchangeSession) Claims() (oauthwire.Claims, error) {
	if s.DefaultSession == nil {
		return oauthwire.Claims{}, nil
	}
	return oauthwire.ReadClaims(s.Extra)
}

// SetClaims writes claims onto the session through the one writer (oauthwire.Claims.WriteExtra),
// where the library stores them with the token and an introspection reads them back.
func (s *ExchangeSession) SetClaims(claims oauthwire.Claims) {
	if s.DefaultSession == nil {
		s.DefaultSession = &oauth2.DefaultSession{}
	}
	if s.Extra == nil {
		s.Extra = map[string]any{}
	}
	claims.WriteExtra(s.Extra)
}

func (s *ExchangeSession) AccessTokenClaimsMap() map[string]any {
	claims := map[string]any{"sub": s.GetSubject(), "username": s.GetUsername()}
	if s.DefaultSession != nil {
		maps.Copy(claims, s.Extra)
	}
	return claims
}

func (s *ExchangeSession) Clone() oauth2.Session {
	if s == nil {
		return nil
	}
	cloned := &ExchangeSession{
		SubjectToken:        maps.Clone(s.SubjectToken),
		ActorToken:          maps.Clone(s.ActorToken),
		Principal:           s.Principal,
		Instance:            s.Instance,
		IssueCreateEligible: s.IssueCreateEligible,
		Registrar:           s.Registrar,
		ActorPrincipal:      s.ActorPrincipal,
		AdmittedUntil:       s.AdmittedUntil,
		Fleet:               s.Fleet,
		DelegatingSession:   s.DelegatingSession,
		VerifiedIssuer:      s.VerifiedIssuer,
		AccessLifetime:      s.AccessLifetime,
		AccessDeadline:      s.AccessDeadline,
		SubjectSignature:    s.SubjectSignature,
		SubjectExpiresAt:    s.SubjectExpiresAt,
		Origin:              s.Origin,
		Decided:             s.Decided,
		actorErr:            s.actorErr,
	}
	if s.DefaultSession != nil {
		cloned.DefaultSession, _ = s.DefaultSession.Clone().(*oauth2.DefaultSession)
	}
	return cloned
}

var ErrPodSessionBoundToAnotherKey = errors.New("the pod's registration for this session is bound to another key")

type PodSessionBoundError struct{ Bound string }

func (e *PodSessionBoundError) Error() string {
	return ErrPodSessionBoundToAnotherKey.Error() + ": " + e.Bound
}

func (e *PodSessionBoundError) Unwrap() error { return ErrPodSessionBoundToAnotherKey }

var ErrPodSessionReleased = errors.New("the pod's registration for this session is released")

type PodSessionReleasedError struct{ Registrar string }

func (e *PodSessionReleasedError) Error() string {
	return ErrPodSessionReleased.Error() + " by its registrar, " + e.Registrar
}

func (e *PodSessionReleasedError) Unwrap() error { return ErrPodSessionReleased }

var ErrPodSessionHeld = errors.New("another registrar holds this session name")

type PodSessionHeldError struct{ Session, Holder string }

func (e *PodSessionHeldError) Error() string {
	return fmt.Sprintf("%s: %s holds %s", ErrPodSessionHeld, e.Holder, e.Session)
}

func (e *PodSessionHeldError) Unwrap() error { return ErrPodSessionHeld }

var ErrPodSessionNotThisRegistrars = errors.New("the pod's registration for this session is not the registrar's the name is bound to")

type PodSessionNotThisRegistrarsError struct{ Session, Registrar, Holder string }

func (e *PodSessionNotThisRegistrarsError) Error() string {
	holder := e.Holder
	if holder == "" {
		holder = "no registrar"
	}
	return fmt.Sprintf("%s: %s wrote it, and %s is bound to %s", ErrPodSessionNotThisRegistrars, e.Registrar, e.Session, holder)
}

func (e *PodSessionNotThisRegistrarsError) Unwrap() error { return ErrPodSessionNotThisRegistrars }

var ErrPodSessionSuperseded = errors.New("a later generation registered the session for another instance")

// PodSessionSupersededError refuses a write of session for Instance at Generation while the
// registrar's live registration of the session for another instance has the later generation
// Later: the session moved on from the write's instance, so the write would move it back.
type PodSessionSupersededError struct {
	Session, Instance string
	Generation, Later int64
}

func (e *PodSessionSupersededError) Error() string {
	return fmt.Sprintf("%s: %s registers %s at generation %d, and the registration of another instance has %d", ErrPodSessionSuperseded, e.Instance, e.Session, e.Generation, e.Later)
}

func (e *PodSessionSupersededError) Unwrap() error { return ErrPodSessionSuperseded }

type PodSessionRegistration struct {
	ExpiresAt  time.Time
	JKT        string
	Generation int64
	Applied    bool
	Replaced   string
}

type PodEvidence struct {
	Account, Issuer string
}

// RegisterPodSession writes the registrar's registration of session for the instance podUID in one
// read-committed transaction. from is the platform token of the registrar: the write is refused,
// serviceends.ErrEnded, once the operator has ended its pod, its account or the instance. Then it
// takes the name's row of pod_session_registrars
// (bindPodSessionName), so every registration of one session and its release
// (ReleasePodSessions) take turns, and then writes the instance's row.
//
// A write that moves the session (movesSession) is also compared with the registrar's live
// registrations of the session for other instances: one of a later generation refuses it,
// PodSessionSupersededError, and it writes nothing, so a late write of the instance the session
// left cannot move it back. Once applied, such a write fences the other instances
// (fenceOtherInstances).
//
// As with a pane's (RegisterPaneSession), a stored key outlives who stored it, so the write asks
// for the ends again right before it commits.
func (s *Store) RegisterPodSession(ctx context.Context, registrar string, from serviceends.Origin, verified PodEvidence, podUID, session, jkt string, generation int64) (PodSessionRegistration, error) {
	return s.RegisterPodSessionWithFence(ctx, registrar, from, verified, podUID, session, jkt, generation, nil)
}

// RegisterPodSessionWithFence runs fence after admitting both origins and before taking the
// session name's binding, in the same transaction as the registration.
func (s *Store) RegisterPodSessionWithFence(ctx context.Context, registrar string, from serviceends.Origin, verified PodEvidence, podUID, session, jkt string, generation int64, fence func(context.Context) error) (PodSessionRegistration, error) {
	if registrar == "" {
		return PodSessionRegistration{}, errors.New("register the pod's session name: the write names no registrar, and a registration naming none admits nothing")
	}
	if state, joined := ctx.Value(txKey{}).(txState); joined && !state.owned {
		return PodSessionRegistration{}, errors.New("register the pod's session name: the write needs a read-committed transaction this store began, and the context carries another")
	}
	txCtx, err := s.BeginTX(ctx)
	if err != nil {
		return PodSessionRegistration{}, fmt.Errorf("register the pod's session name: %w", err)
	}
	defer func() { _ = s.Rollback(txCtx) }()
	tx, _ := TxFrom(txCtx)
	target := serviceends.Origin{Pod: podUID}
	if err := serviceends.Admit(txCtx, tx, from, target); err != nil {
		return PodSessionRegistration{}, fmt.Errorf("register the pod's session name: %w", err)
	}
	if fence != nil {
		if err := fence(txCtx); err != nil {
			return PodSessionRegistration{}, err
		}
	}
	if err := s.LockSessionName(txCtx, session); err != nil {
		return PodSessionRegistration{}, fmt.Errorf("register the pod's session name: %w", err)
	}
	prior, err := s.bindPodSessionName(txCtx, registrar, session)
	moves := movesSession(verified.Account, prior)
	if err == nil && moves {
		err = s.laterInstance(txCtx, registrar, podUID, session, generation)
	}
	var stored PodSessionRegistration
	if err == nil {
		stored, err = s.writePodSession(txCtx, registrar, podUID, session, jkt, generation)
	}
	if err == nil && stored.Applied {
		var account, issuer *string
		if verified.Issuer != "" {
			account, issuer = &verified.Account, &verified.Issuer
		}
		_, err = s.db(txCtx).Exec(txCtx, `update pod_session_registrars set verified_account = $3, verified_issuer = $4
			where session_name = $1 and registrar = $2`, session, registrar, account, issuer)
	}
	if err == nil && stored.Applied && moves {
		err = s.fenceOtherInstances(txCtx, podUID, session, generation)
	}
	if err == nil {
		err = serviceends.RefuseEnded(txCtx, tx, from, target)
	}
	if err == nil {
		err = s.Commit(txCtx)
	}
	if err != nil {
		return PodSessionRegistration{}, fmt.Errorf("register the pod's session name: %w", err)
	}
	return stored, nil
}

// movesSession reports whether a registration of the verified account moves its session from one
// instance to another: the account, or prior, the account the name's last applied registration
// verified, is an OIDC workload's. A workload's session is one assignment at a time, and a move
// between a Kubernetes pod and a workload ends the one it left. A registration between two
// Kubernetes pods is a relaunch or a sibling role, and moves nothing.
func movesSession(account, prior string) bool {
	return OIDCWorkloadAccount(account) || OIDCWorkloadAccount(prior)
}

// bindPodSessionName binds session to registrar where no registrar holds it, locks the name's row
// and answers the account the name's last applied registration verified, "" for none. A name
// another registrar holds is PodSessionHeldError.
func (s *Store) bindPodSessionName(ctx context.Context, registrar, session string) (prior string, err error) {
	if _, err := s.db(ctx).Exec(ctx, `insert into pod_session_registrars (session_name, registrar) values ($1, $2) on conflict (session_name) do nothing`, session, registrar); err != nil {
		return "", fmt.Errorf("bind the session name: %w", err)
	}
	var holder string
	if err := s.db(ctx).QueryRow(ctx, `select registrar, coalesce(verified_account, '') from pod_session_registrars
		where session_name = $1 for update`, session).Scan(&holder, &prior); err != nil {
		return "", fmt.Errorf("lock the registrar the session name is bound to: %w", err)
	}
	if holder != registrar {
		return "", &PodSessionHeldError{Session: session, Holder: holder}
	}
	return prior, nil
}

// laterInstance refuses, PodSessionSupersededError, a write of session for podUID at generation
// while the registrar's live registration of the session for another instance has a later one.
// An equal generation is not refused: the registrar numbers its writes, and two writes of one
// number are its own to order.
func (s *Store) laterInstance(ctx context.Context, registrar, podUID, session string, generation int64) error {
	var later int64
	err := s.db(ctx).QueryRow(ctx, `select generation from oauth_pod_sessions
		where session = $1 and pod_uid <> $2 and registrar = $3 and released_at is null and expires_at > now() and generation > $4
		order by generation desc limit 1`, session, podUID, registrar, generation).Scan(&later)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read the session's registrations for other instances: %w", err)
	}
	return &PodSessionSupersededError{Session: session, Instance: podUID, Generation: generation, Later: later}
}

// fenceOtherInstances moves session to the instance podUID, in the registration's transaction,
// after the name's row is locked: it releases the session's live registrations for every other
// instance whose generation is not above this write's, and it ends every access token, plain and
// narrowed, that a registration of the session for another instance admitted (its
// session_registration claim names a pod or workload other than podUID), whoever released that
// registration and when. Each token it ends has an ended_rights row of cause session_moved, as
// RevokeAccessToken writes, so the copies of the broker cut its connections at the hub.
//
// A released row refuses its instance's next exchange (PodSessionRegistered), and an ended token
// introspects inactive, so the instance the session moved away from is refused before the new one
// can trade. A trade of that instance still open takes its row FOR SHARE, so the release waits for
// it and the statements after see its token. A token no registration admitted, a fixed-session
// entry's or a pane's, is not touched. The tokens end in the order of their signatures, plain ones
// first and then narrowed ones, as each statement does that ends several tokens (EndTokensSQL), so
// that the fence and a loss that end the same tokens never wait for each other.
func (s *Store) fenceOtherInstances(ctx context.Context, podUID, session string, generation int64) error {
	db := s.db(ctx)
	if _, err := db.Exec(ctx, `update oauth_pod_sessions set released_at = now()
		where session = $1 and pod_uid <> $2 and released_at is null and generation <= $3`, session, podUID, generation); err != nil {
		return fmt.Errorf("release the session's other instances: %w", err)
	}
	for _, table := range []string{"oauth_access_tokens", "oauth_narrowed_access_tokens"} {
		if _, err := db.Exec(ctx, endMovedTokens(table), session, podUID); err != nil {
			return fmt.Errorf("end the tokens of the session's other instances (%s): %w", table, err)
		}
	}
	return nil
}

// otherInstanceTokens names the tokens of session $1 that a registration of the session for an
// instance other than $2 admitted: the session_registration claim, ["pod", instance, session]
// (oauth.registrationRecord), names another.
const otherInstanceTokens = `request #>> '{session,extra,session}' = $1
	and (request #>> '{session,extra,session_registration}')::jsonb ->> 0 = 'pod'
	and (request #>> '{session,extra,session_registration}')::jsonb ->> 1 <> $2`

// endMovedTokens is EndTokensSQL(otherInstanceTokens) for table, which also writes the ended_rights
// row of each request whose token it ends.
func endMovedTokens(table string) string {
	return `with named as materialized (select signature from ` + table + `
			where active and ` + otherInstanceTokens + ` order by signature for no key update),
		ended as (update ` + table + ` t set active = false from named where t.signature = named.signature returning t.request_id)
	insert into ended_rights (kind, record, cause) select distinct 'token', request_id, 'session_moved' from ended`
}

func (s *Store) writePodSession(ctx context.Context, registrar, podUID, session, jkt string, generation int64) (PodSessionRegistration, error) {
	locked, found, err := s.lockPodSession(ctx, podUID, session)
	if err != nil {
		return PodSessionRegistration{}, err
	}
	expires := time.Now().Add(PodSessionRetention)
	if !found {
		stored := PodSessionRegistration{Applied: true}
		err := s.db(ctx).QueryRow(ctx, `insert into oauth_pod_sessions (pod_uid, session, expires_at, jkt, generation, registrar)
			values ($1, $2, $3, nullif($4, ''), $5, $6)
			on conflict (pod_uid, session) do nothing
			returning expires_at, coalesce(jkt, ''), generation`,
			podUID, session, expires, jkt, generation, registrar).Scan(&stored.ExpiresAt, &stored.JKT, &stored.Generation)
		switch {
		case err == nil:
			if s.testWriteHook != nil {
				s.testWriteHook(ctx)
			}
			return stored, nil
		case !errors.Is(err, pgx.ErrNoRows):
			return PodSessionRegistration{}, err
		}
		if locked, found, err = s.lockPodSession(ctx, podUID, session); err != nil {
			return PodSessionRegistration{}, err
		}
		if !found {
			return PodSessionRegistration{}, errors.New("the row another write inserted was deleted before this write read it")
		}
	}
	var row pgx.Row
	switch {
	case locked.released || locked.registrar != registrar:
		row = s.db(ctx).QueryRow(ctx, `update oauth_pod_sessions
			set registrar = $3, expires_at = $4, jkt = nullif($5, ''), generation = $6, released_at = null
			where pod_uid = $1 and session = $2
			returning expires_at, coalesce(jkt, ''), generation`,
			podUID, session, registrar, expires, jkt, generation)
	case generation < locked.Generation:
		return locked.PodSessionRegistration, nil
	default:
		row = s.db(ctx).QueryRow(ctx, `update oauth_pod_sessions
			set expires_at = greatest(expires_at, $3), jkt = coalesce(nullif($4, ''), jkt), generation = $5
			where pod_uid = $1 and session = $2
			returning expires_at, coalesce(jkt, ''), generation`,
			podUID, session, expires, jkt, generation)
	}
	stored := PodSessionRegistration{Applied: true}
	if err := row.Scan(&stored.ExpiresAt, &stored.JKT, &stored.Generation); err != nil {
		return PodSessionRegistration{}, err
	}
	if locked.JKT != "" && stored.JKT != locked.JKT {
		stored.Replaced = locked.JKT
	}
	return stored, nil
}

type lockedPodSession struct {
	PodSessionRegistration
	registrar string
	released  bool
}

func (s *Store) lockPodSession(ctx context.Context, podUID, session string) (locked lockedPodSession, found bool, err error) {
	err = s.db(ctx).QueryRow(ctx, `select expires_at, coalesce(jkt, ''), generation, coalesce(registrar, ''), released_at is not null
		from oauth_pod_sessions where pod_uid = $1 and session = $2 for update`, podUID, session).
		Scan(&locked.ExpiresAt, &locked.JKT, &locked.Generation, &locked.registrar, &locked.released)
	if errors.Is(err, pgx.ErrNoRows) {
		return lockedPodSession{}, false, nil
	}
	return locked, err == nil, err
}

// PodSessionRegistered reads the registration of session for podUID that a trade of podUID
// presents, and locks its row FOR SHARE in the trade's transaction: a registration that moves the
// session away from podUID releases the row, so it waits for the trade, and its fence then ends the
// token the trade wrote (fenceOtherInstances).
func (s *Store) PodSessionRegistered(ctx context.Context, podUID, session, jkt string) (string, bool, error) {
	var bound, registrar, holder string
	var released bool
	err := s.db(ctx).QueryRow(ctx, `select coalesce(p.jkt, ''), coalesce(p.registrar, ''), p.released_at is not null, coalesce(b.registrar, '')
		from oauth_pod_sessions p left join pod_session_registrars b on b.session_name = p.session
		where p.pod_uid = $1 and p.session = $2 and p.expires_at > now()
		for share of p`, podUID, session).Scan(&bound, &registrar, &released, &holder)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", false, nil
	case err != nil:
		return "", false, fmt.Errorf("read the pod's session registration: %w", err)
	case registrar == "":
		return "", false, nil
	case released:
		return "", false, &PodSessionReleasedError{Registrar: registrar}
	case registrar != holder:
		return "", false, &PodSessionNotThisRegistrarsError{Session: session, Registrar: registrar, Holder: holder}
	case bound != "" && bound != jkt:
		return "", false, &PodSessionBoundError{Bound: bound}
	}
	return registrar, bound != "", nil
}

type CredentialAccount struct {
	Issuer, Subject string
	CreatedAt       time.Time
}

func (s *Store) CredentialApprover(ctx context.Context, credentialID string) (CredentialAccount, error) {
	var read CredentialAccount
	err := s.db(ctx).QueryRow(ctx, `select coalesce(approver_issuer, ''), coalesce(approver_subject, ''), created_at
		from launcher_credentials where id = $1::uuid`, credentialID).Scan(&read.Issuer, &read.Subject, &read.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return CredentialAccount{}, nil
	}
	if err != nil {
		return CredentialAccount{}, fmt.Errorf("read what a token's credential records: %w", err)
	}
	return read, nil
}

// SignInRow answers the id and the creation time of person's live sign-in on a machine by the key of
// thumbprint, "" and the zero time where there is none.
func (s *Store) SignInRow(ctx context.Context, person, thumbprint string) (id string, createdAt time.Time, err error) {
	err = s.db(ctx).QueryRow(ctx, `select id::text, created_at from person_signins
		where person = $1 and thumbprint = $2 and revoked_at is null`, person, thumbprint).Scan(&id, &createdAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", time.Time{}, nil
	}
	if err != nil {
		return "", time.Time{}, fmt.Errorf("read what a token's credential records: %w", err)
	}
	return id, createdAt, nil
}

func (s *Store) ReleasePodSessions(ctx context.Context, registrar string, sessions []string) (released int, err error) {
	if _, joined := TxFrom(ctx); joined {
		return 0, errors.New("release the pod session names: the release opens a read-committed transaction of its own, and the context already carries one")
	}
	names := make([]string, 0, len(sessions))
	for _, session := range sessions {
		if exchange.ValidSession(session) {
			names = append(names, session)
		}
	}
	if len(names) == 0 {
		return 0, nil
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, fmt.Errorf("release the pod session names: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	_, err = tx.Exec(ctx, `select 1 from pod_session_registrars where session_name = any($1) order by session_name for update`, names)
	if err == nil {
		_, err = tx.Exec(ctx, `update oauth_pod_sessions set released_at = now()
			where registrar = $1 and session = any($2) and expires_at > now() and released_at is null`, registrar, names)
	}
	if err == nil {
		err = tx.QueryRow(ctx, `select count(*) from oauth_pod_sessions
			where registrar = $1 and session = any($2) and expires_at > now() and released_at is not null`, registrar, names).Scan(&released)
	}
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return 0, fmt.Errorf("release the pod session names: %w", err)
	}
	return released, nil
}

func (s *Store) SetTokenExchangeCustomJWT(ctx context.Context, jti string, exp time.Time) error {
	var recorded bool
	err := s.db(ctx).QueryRow(ctx, `insert into oauth_exchange_jtis (jti, expires_at) values ($1, $2)
		on conflict (jti) do update set expires_at = excluded.expires_at
		where oauth_exchange_jtis.expires_at <= now()
		returning true`, jti, exp.Add(jtiRetentionMargin)).Scan(&recorded)
	if errors.Is(err, pgx.ErrNoRows) {
		return errors.New("oauthstore: this subject token has been presented before")
	}
	if err != nil {
		return fmt.Errorf("record exchanged subject token: %w", err)
	}
	return nil
}

func (s *Store) GetSubjectForTokenExchange(ctx context.Context, request oauth2.Requester, subjectToken map[string]any) (string, error) {
	if s.ExchangeSubject == nil {
		return "", errors.New("oauthstore: the token exchange is composed without a subject decision (Store.ExchangeSubject)")
	}
	subject, err := s.ExchangeSubject(ctx, request, subjectToken)
	if err != nil {
		return "", fmt.Errorf("decide the subject token's subject: %w", err)
	}
	return subject, nil
}
