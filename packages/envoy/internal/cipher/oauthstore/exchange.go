package oauthstore

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"regexp"
	"time"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/handler/rfc8693"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
)

// What the exchange's handlers ask of the session they run on: the token exchange's own
// interface, the provider's, and the DPoP binding the broker enforces, which the embedded
// *oauth2.DefaultSession answers so a session that carries a binding keeps it through an
// exchange.
var (
	_ oauth2.Session          = (*ExchangeSession)(nil)
	_ rfc8693.Session         = (*ExchangeSession)(nil)
	_ oauth2.DPoPBoundSession = (*ExchangeSession)(nil)
)

// PodSessionRetention is how long a pod's registration to write under a session name
// (RegisterPodSession) is kept past the last write of it: 24 hours.
//
// It is the longest a subject token the exchange accepts from a pod can live (the kubernetes
// identity provider's token-type tolerance, which admits a projected service-account token's
// whole life, Kubernetes bounding one at 24 hours), so a registration outlives every token the
// pod it was written for can still present. Shorter would refuse a pod still holding a token the
// exchange accepts; longer would let a pod write under the name after every token naming it had
// been refused for age anyway.
//
// It is a constant rather than a setting because the bound follows from that tolerance and from
// nothing a deployment chooses. What it means for an operator: the authority is the registrar's,
// so a daemon that stops registering costs its pods their writes within this window, and a
// registration is renewed by writing it again.
const PodSessionRetention = 24 * time.Hour

// claimActor is the RFC 8693 Section 4.1 'act' claim, which names the party acting for the
// subject in a delegation. The library spells it in a package its users cannot import.
const claimActor = "act"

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

	// Principal is who the session name the exchange decided on belongs to
	// (exchange.Claims.Principal). The exchange's decision sets it while the library validates
	// the request, and the provider claims the name for it once the library has set the issued
	// token's expiry. It is not a claim of the token and is not stored: the row the claim is
	// recorded in is oauth_session_bindings.
	Principal string `json:"-"`

	// Instance is the pod uid the exchange decided this token's writes come from
	// (exchange.Claims.Instance), empty for a caller no registration separates from the others of
	// its principal: a fixed-session entry, a workflow run or a dev box. The provider reads it
	// against oauth_pod_sessions in the exchange's own transaction, so a pod writes under a
	// session name only while a registration says it may. Like Principal it is no claim of the
	// token and is not stored.
	Instance string `json:"-"`

	// IssueCreateEligible marks the pod whose signed name gives it a claim to issue-create.
	// The provider grants the scope only if the trade proves the live registration's key.
	// It is not stored.
	IssueCreateEligible bool `json:"-"`

	// Registrar is the registrar whose registration of the pod the exchange proved
	// (oauth.Provider.registeredPodSession), empty for a trade no registration gates. The name's
	// claim reads it to match a declared handover. Like Instance it is no claim of the token and
	// is not stored.
	Registrar string `json:"-"`

	// ChildOf is the session whose registration admitted the pod's trade as a child session of
	// its own (Store.PodSessionChild), empty for every other trade, and ChildBound says this trade
	// bound the child's name, so the provider logs a child's first trade once it commits. Like
	// Registrar neither is a claim of the token or stored.
	ChildOf    string `json:"-"`
	ChildBound bool   `json:"-"`

	// DelegatingSession is set only by the checked registered-session trade. The library builds
	// act from the account principal, but this profile attributes the act to the daemon session.
	DelegatingSession string `json:"-"`

	// VerifiedIssuer is the issuer URL of the permanent registration the registered-session trade
	// checked (PodEvidence). Issuance compares it with the registration it locks, so a
	// registration whose provenance changed meanwhile issues nothing. Like Principal it is no
	// claim of the token and is not stored.
	VerifiedIssuer string `json:"-"`

	// Fleet is the service the machine's Google account is listed for
	// (exchange.Claims.Fleet), empty for every other kind of caller. The provider records it on
	// the launcher credential it mints for that machine in the exchange's own transaction, which
	// is what lets the machine enroll afterwards. Like Principal it is no claim of the token and
	// is not stored.
	Fleet string `json:"-"`

	// AccessLifetime bounds an exchanged token: a restricted member's machine login is held to
	// exchange.RestrictedLifetime and a registered-session delegation to its own cap, and zero
	// leaves every other token the provider's own lifetime. The library sets the issued token's
	// expiry through SetExpiresAt below, before it stores the token or answers expires_in, so the
	// row, the introspection's exp and the answer all carry the shorter expiry. Like Principal it
	// is no claim of the token and is not stored.
	AccessLifetime time.Duration `json:"-"`

	// AccessDeadline is the latest the access token may expire: AccessLifetime counted from the
	// moment the exchange's check of the token's projects against Dispatch returned
	// (StartAccessLifetime), not from the mint, which waits on the exchange's transaction after it.
	// So a token held to AccessLifetime ends that long after the last answer that admitted it,
	// however long the transaction took. Zero with a lifetime decided is a start that never ran, and
	// its token expires at once (SetExpiresAt). Like Principal it is not stored.
	AccessDeadline time.Time `json:"-"`

	// SubjectSignature is the signature of the machine login's access token a narrowed token is
	// traded from (the access-token subject type), and empty for every other trade, whose subject
	// is a JWT the broker keeps no row of. CreateAccessTokenSession stores it beside a narrowed
	// token (oauth_narrowed_access_tokens.subject_signature), so the narrowed token ends when that
	// row is revoked, retired or expired. Like Principal it is no claim of the token and is not
	// stored in the session's JSON.
	SubjectSignature string `json:"-"`

	// SubjectExpiresAt is when the subject token a narrowed token is traded from expires: a JWT
	// subject's `exp`, or the stored expiry of a machine login's access token. The zero time is
	// none. CreateAccessTokenSession clamps a narrowed token's expiry to it, so a narrowed token
	// never outlives its subject. It is not stored either.
	SubjectExpiresAt time.Time `json:"-"`
}

// NewExchangeSession is an empty exchange session with its extra claims ready to be written, the
// shape the provider's session factory hands every request.
func NewExchangeSession() *ExchangeSession {
	return &ExchangeSession{DefaultSession: &oauth2.DefaultSession{Extra: map[string]any{}}}
}

// StartAccessLifetime sets AccessDeadline, AccessLifetime from checked, the moment the exchange's
// project check returned, when the exchange decided a lifetime; it leaves every other token's alone.
func (s *ExchangeSession) StartAccessLifetime(checked time.Time) {
	if s.AccessLifetime > 0 {
		s.AccessDeadline = checked.UTC().Add(s.AccessLifetime)
	}
}

// SetExpiresAt sets the expiry of the token of kind key, as the embedded session does, except that
// an access token's is held to AccessDeadline when the expiry asked for is later: the library asks
// for its own lifetime, and a shorter one the exchange decided wins. It never lengthens an expiry,
// so a token's lifetime is the lesser of the two. An exchange that decided a lifetime and never
// started it (StartAccessLifetime) has no moment to count it from, so its token expires at once:
// a trade that skipped the start mints a token that lives no time, which every caller and row
// reading its expires_in sees, rather than one living the lifetime from its mint, past the bound.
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
	s.DefaultSession.SetExpiresAt(key, exp)
}

// SetSubjectToken records the subject token's verified claims.
func (s *ExchangeSession) SetSubjectToken(token map[string]any) { s.SubjectToken = token }

// GetSubjectToken is the subject token's verified claims, nil when none were set.
func (s *ExchangeSession) GetSubjectToken() map[string]any { return s.SubjectToken }

// SetActorToken records the actor token's verified claims.
func (s *ExchangeSession) SetActorToken(token map[string]any) { s.ActorToken = token }

// GetActorToken is the actor token's verified claims, nil when none were set.
func (s *ExchangeSession) GetActorToken() map[string]any { return s.ActorToken }

// SetClaimActor records the 'act' claim of a delegation among the session's extra claims, which
// is where this provider's opaque access tokens carry everything an introspection answers.
func (s *ExchangeSession) SetClaimActor(act map[string]any) {
	if s.DefaultSession == nil {
		s.DefaultSession = &oauth2.DefaultSession{}
	}
	if s.Extra == nil {
		s.Extra = map[string]any{}
	}
	if s.DelegatingSession != "" {
		act = map[string]any{"sub": s.DelegatingSession}
	}
	s.Extra[claimActor] = act
}

// AccessTokenClaimsMap is what an exchanged access token says about itself: its subject, its
// username and every extra claim the exchange wrote, which is what an introspection answer is
// built from.
func (s *ExchangeSession) AccessTokenClaimsMap() map[string]any {
	claims := map[string]any{"sub": s.GetSubject(), "username": s.GetUsername()}
	if s.DefaultSession != nil {
		maps.Copy(claims, s.Extra)
	}
	return claims
}

// Clone is a copy of the session that shares nothing the caller can write through, which the
// library relies on when it carries one request's session onto another. The two claim maps are
// copied one level deep: they are a verified token's claims, which nothing changes once the
// handler that read them has set them.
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
		ChildOf:             s.ChildOf,
		ChildBound:          s.ChildBound,
		Fleet:               s.Fleet,
		DelegatingSession:   s.DelegatingSession,
		VerifiedIssuer:      s.VerifiedIssuer,
		AccessLifetime:      s.AccessLifetime,
		AccessDeadline:      s.AccessDeadline,
		SubjectSignature:    s.SubjectSignature,
		SubjectExpiresAt:    s.SubjectExpiresAt,
	}
	if s.DefaultSession != nil {
		cloned.DefaultSession, _ = s.DefaultSession.Clone().(*oauth2.DefaultSession)
	}
	return cloned
}

// ErrPodSessionBoundToAnotherKey is what PodSessionRegistered's refusal (*PodSessionBoundError)
// is: a live registration of the pod and session that is bound to a key other than the one the
// exchange's proof presented.
var ErrPodSessionBoundToAnotherKey = errors.New("the pod's registration for this session is bound to another key")

// PodSessionBoundError is PodSessionRegistered's refusal of a key other than the one the pod's
// live registration for the session is bound to. It is ErrPodSessionBoundToAnotherKey
// (errors.Is), and Bound is the thumbprint of the key the registration is bound to, which the
// exchange logs beside the one the refused trade proved.
type PodSessionBoundError struct{ Bound string }

func (e *PodSessionBoundError) Error() string {
	return ErrPodSessionBoundToAnotherKey.Error() + ": " + e.Bound
}

// Unwrap is ErrPodSessionBoundToAnotherKey.
func (e *PodSessionBoundError) Unwrap() error { return ErrPodSessionBoundToAnotherKey }

// ErrPodSessionReleased is what PodSessionRegistered's refusal (*PodSessionReleasedError) is: the
// pod's live registration for the session is one its registrar released.
var ErrPodSessionReleased = errors.New("the pod's registration for this session is released")

// PodSessionReleasedError is PodSessionRegistered's refusal of a live registration its registrar
// released. It is ErrPodSessionReleased (errors.Is), and Registrar is the registrar that wrote and
// released it, which the exchange logs and never answers: the pod asking is not that registrar's
// to tell about.
type PodSessionReleasedError struct{ Registrar string }

func (e *PodSessionReleasedError) Error() string {
	return ErrPodSessionReleased.Error() + " by its registrar, " + e.Registrar
}

// Unwrap is ErrPodSessionReleased.
func (e *PodSessionReleasedError) Unwrap() error { return ErrPodSessionReleased }

// ErrPodSessionHeld is what RegisterPodSession's refusal (*PodSessionHeldError) is: the session
// name is bound to another registrar, the daemon that first registered it, which holds it for
// good, whatever the name's live rows.
var ErrPodSessionHeld = errors.New("another registrar holds this session name")

// PodSessionHeldError is RegisterPodSession's refusal of a session name bound to another
// registrar: the one that first registered it, which holds it for good, whether its rows are
// live, lapsed, released or swept. It is ErrPodSessionHeld (errors.Is); Session is the name and
// Holder the registrar it is bound to, which the registration route names to the registrar it
// refuses.
type PodSessionHeldError struct{ Session, Holder string }

func (e *PodSessionHeldError) Error() string {
	return fmt.Sprintf("%s: %s holds %s", ErrPodSessionHeld, e.Holder, e.Session)
}

// Unwrap is ErrPodSessionHeld.
func (e *PodSessionHeldError) Unwrap() error { return ErrPodSessionHeld }

// ErrPodSessionNotThisRegistrars is what PodSessionRegistered's refusal
// (*PodSessionNotThisRegistrarsError) is: the pod's live registration for the session was written
// by a registrar other than the one the session name is bound to.
var ErrPodSessionNotThisRegistrars = errors.New("the pod's registration for this session is not the registrar's the name is bound to")

// PodSessionNotThisRegistrarsError is PodSessionRegistered's refusal of a live registration whose
// registrar is not the one its session name is bound to, or of a name bound to none. It is
// ErrPodSessionNotThisRegistrars (errors.Is). Session is the name, Registrar the registrar that
// wrote the registration, and Holder the registrar the name is bound to, "" when it is bound to
// none. The exchange logs each of them, Holder only when the name is bound, and answers only
// Session: neither daemon is the pod's to be told about.
type PodSessionNotThisRegistrarsError struct{ Session, Registrar, Holder string }

func (e *PodSessionNotThisRegistrarsError) Error() string {
	holder := e.Holder
	if holder == "" {
		holder = "no registrar"
	}
	return fmt.Sprintf("%s: %s wrote it, and %s is bound to %s", ErrPodSessionNotThisRegistrars, e.Registrar, e.Session, holder)
}

// Unwrap is ErrPodSessionNotThisRegistrars.
func (e *PodSessionNotThisRegistrarsError) Unwrap() error { return ErrPodSessionNotThisRegistrars }

// PodSessionRegistration is one pod's registration for one session name as the broker holds it
// after a write (RegisterPodSession), and what that write did to it.
type PodSessionRegistration struct {
	// When the broker stops honouring it unless it is written again.
	ExpiresAt time.Time
	// The thumbprint of the key it is bound to; empty for one bound to the pod alone.
	JKT string
	// The generation of the write that last set it; 0 for a registrar that sends none.
	Generation int64
	// Whether the write set it: false for a write of a lower generation than the row's, which
	// changed nothing.
	Applied bool
	// The thumbprint of the key the write took off the row: the key it held before this write
	// bound it to another, or before a write that took the row whole (RegisterPodSession) left it
	// bound to another key or to the pod alone. Empty when the write created the row, was not
	// applied, kept the key the row held (naming it, or naming no key of a row it did not take
	// whole), or bound a row that was bound to the pod alone.
	Replaced string
}

// PodEvidence is what a registration's verified pod token proved, kept with the session name's
// permanent binding (pod_session_registrars) for a registered-session delegation: the pod's
// account, and the URL of the issuer whose token proved it, as BROKER_K8S_OIDC_ISSUER spells it
// and as a launcher credential or an enrollment records its issuer. A reader takes the URL back to
// the issuer's current name (oidc.IssuerName), so renaming an issuer keeps what it proved, and an
// issuer the broker no longer trusts names nothing. An empty Issuer is a token whose issuer the
// broker could not name, which RegisterPodSession records as no evidence at all.
type PodEvidence struct {
	Account, Issuer string
}

// RegisterPodSession records that the registrar registrar lets the pod podUID exchange under the
// session name session, until PodSessionRetention from now, and answers the registration as it
// now stands, with whether this write set it and the key it replaced. A pod uid already
// registered for the name has its registration extended rather than duplicated, so a registrar
// that writes the same row each time a pod starts, or renews it while the pod runs, keeps the pod
// writing and never shortens what another write left.
//
// It is what separates two pods of one listed account, which the exchange reads as one principal:
// the name belongs to the account, so nothing in the claim on the name can tell them apart, and
// without this row either pod could mint a token naming the other's session. A registration says
// only that this deployment started this pod under this name; who the name belongs to stays the
// claim's answer (BindSession).
//
// registrar is the login account of the daemon writing (the registration route's serviceAuth
// caller), and a session name is bound to the registrar that first registered it, for good,
// whatever its live rows: the write binds the name to registrar when no registrar is bound to it
// yet (bindPodSessionName, a row of pod_session_registrars), and a write of a name bound to
// another registrar is refused with a *PodSessionHeldError naming the name and that registrar,
// and writes nothing. No sweep deletes a binding and no route removes one, so the name stays its
// registrar's while its rows are live, once they have lapsed or been swept, and after its
// registrar released them. So two daemons listed for one pod account cannot each register a pod
// under one name, at once or one after the other, and the exchange, which admits a trade only
// for a live row that is not released and whose registrar is the one the name is bound to
// (PodSessionRegistered), admits under a name only the pods its registrar registered. The same
// registrar registering another pod for the name, as a relaunch does, is admitted. An empty
// registrar is refused, since a row naming none would admit nothing.
//
// A row of the pod and name that is released, that names another registrar, or that names none
// (one a broker of a build before registrars wrote: before this registrar bound the name, or after
// it, from a replica of that build while the broker rolls or from a broker rolled back to that
// build) is taken whole: its registrar, key, generation and expiry become this write's and its
// release mark is cleared. A release ends a registration, so neither its key nor its generation
// carries over to the next, whose claim may count its generations from lower; nor does another
// registrar's. A row of this registrar's own that it has not released, live or lapsed, keeps the
// rules below.
//
// jkt, when set, binds the registration to the key the session's own role proves, which is what
// separates the roles of one pod: they read one exchange token and are registered for one pod
// uid, so only the key tells a role's trade from a sibling's (PodSessionRegistered). A write that
// names a key replaces the one the row names, and one that names none keeps it, so a write
// without a thumbprint never removes a binding while the row is its registrar's; once the row
// lapses and the sweep deletes it, or a write takes it whole, that write stores what it names.
// Empty is a registration bound to the pod alone, as a session watch registers a session pod's
// one session, which runs no sibling role.
//
// generation is the registrar's own order of its writes for this pod and session: a write sets
// the expiry, the key and the generation only when its generation is at least the row's, and a
// write of a lower one changes nothing and is answered the row as it stands. The Legion daemon
// sends a role's launch generation, so a write its old incarnation sent, which the broker commits
// only after the new incarnation's, cannot put the old key back for a renewal interval. A
// registrar that sends none writes 0, as a session watch does, so its writes apply as before
// against rows that are 0 too. A registrar's generation for one pod and session must never go
// down: a lower one is not applied until the row has lapsed and the sweep has deleted it, or the
// registrar has released it.
//
// The write is one transaction. It first binds the name (bindPodSessionName), and its insert of
// the name's binding conflicts, on that table's primary key, with every other write's insert of
// it: of two registrars' first writes of one name, the second's insert waits for the first to
// commit, then does nothing, and the read that follows finds the first's registrar. Two first
// writes of two pods touch no row of oauth_pod_sessions in common, so that key is the one thing
// that keeps both from being admitted. It then holds the row from its read to its update
// (writePodSession), so the key it answers it replaced is the key the row held when this write
// changed it, and a write that waits on another reads the row as that one committed it. One
// insert ... on conflict do update statement keeps the generation rule as well, but the key it
// can read beside it is the statement's snapshot's, which a concurrent write's commit postdates:
// two writes changing one row's key at once name the key both started from. The transaction is
// its own and names read committed rather than taking default_transaction_isolation: the
// binding's read must see the binding the write it waited on committed, and two first writes of
// one pod under a bound name can both read no row, the second to insert waiting on the first's
// insert and then reading that row in a statement of its own; only read committed's snapshot per
// statement sees either. Under repeatable read each insert that waited fails to serialize instead
// (SQLSTATE 40001) once the write it waited on commits, as the one statement's update of a row
// committed after its snapshot does. So a ctx already carrying a transaction, whose level and
// lifetime the write would not choose, is refused; no caller passes one.
// verified is the verified pod's account and issuer, recorded with the permanent name binding,
// in one statement, only when the transient write applies: both columns are written, or, for a
// verified with no Issuer, both are cleared, so no earlier pod's evidence outlives a write of a
// pod whose issuer the broker could not name. Old broker writers omit those columns and neither
// require nor erase them. The row's write itself clears the binding's child pod and parent session
// (migration 0068's trigger, PodSessionChild): a registrar's registration of a name a session
// pod's child bound makes it an ordinary binding of that registrar's, so the registration alone
// decides which pods write under it.
func (s *Store) RegisterPodSession(ctx context.Context, registrar string, verified PodEvidence, podUID, session, jkt string, generation int64) (PodSessionRegistration, error) {
	if registrar == "" {
		return PodSessionRegistration{}, errors.New("register the pod's session name: the write names no registrar, and a registration naming none admits nothing")
	}
	if _, joined := TxFrom(ctx); joined {
		return PodSessionRegistration{}, errors.New("register the pod's session name: the write opens a read-committed transaction of its own, and the context already carries one")
	}
	tx, err := s.pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return PodSessionRegistration{}, fmt.Errorf("register the pod's session name: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	txCtx := WithTx(ctx, tx)
	err = s.bindPodSessionName(txCtx, registrar, session)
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
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return PodSessionRegistration{}, fmt.Errorf("register the pod's session name: %w", err)
	}
	return stored, nil
}

// bindPodSessionName binds the session name to registrar, in the transaction ctx carries, when no
// registrar is bound to it yet, and refuses with a *PodSessionHeldError a name bound to another.
// The insert does nothing for a name already bound, so a binding never moves once written, and
// registered_at is the moment of the name's first registration. A first binding of the name that
// another write has inserted and not yet committed makes this insert wait on the primary key until
// that write commits or rolls back, and under read committed the read that follows, a statement
// of its own, sees what that write committed.
func (s *Store) bindPodSessionName(ctx context.Context, registrar, session string) error {
	if _, err := s.db(ctx).Exec(ctx, `insert into pod_session_registrars (session_name, registrar) values ($1, $2) on conflict (session_name) do nothing`, session, registrar); err != nil {
		return fmt.Errorf("bind the session name: %w", err)
	}
	var holder string
	err := s.db(ctx).QueryRow(ctx, `select registrar from pod_session_registrars where session_name = $1 and registrar <> $2`, session, registrar).Scan(&holder)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return nil
	case err != nil:
		return fmt.Errorf("read the registrar the session name is bound to: %w", err)
	}
	return &PodSessionHeldError{Session: session, Holder: holder}
}

// writePodSession is RegisterPodSession's write, in the transaction ctx carries, once
// bindPodSessionName has found the name bound to registrar. It locks the row and reads it,
// inserts it when there is none, takes it whole when it is released or not registrar's, and
// otherwise applies the generation rule to the row it locked and updates it. A row another write
// inserts after the read began is invisible to that read, but the insert waits for that write to
// commit and then finds the row, which is read again, locked, as that write left it.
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
		// Another write inserted the row after the read above began.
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
		// A release ended the row's registration, or it is another registrar's or no registrar's
		// (RegisterPodSession says where a row of none comes from): nothing of it carries over, so
		// the write sets it as a first write would.
		row = s.db(ctx).QueryRow(ctx, `update oauth_pod_sessions
			set registrar = $3, expires_at = $4, jkt = nullif($5, ''), generation = $6, released_at = null
			where pod_uid = $1 and session = $2
			returning expires_at, coalesce(jkt, ''), generation`,
			podUID, session, registrar, expires, jkt, generation)
	case generation < locked.Generation:
		// The row's generation is higher, so the write changes nothing: answer the row as it is.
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

// lockedPodSession is a pod's registration for a session as writePodSession locked it: the
// registration, the registrar that wrote it ("" for a row that names none), and whether that
// registrar released it.
type lockedPodSession struct {
	PodSessionRegistration
	registrar string
	released  bool
}

// lockPodSession reads the pod's registration for session and locks it until the transaction ctx
// carries ends, first waiting for any write that holds it and reading the row as that write
// committed it; found is false when there is none.
func (s *Store) lockPodSession(ctx context.Context, podUID, session string) (locked lockedPodSession, found bool, err error) {
	err = s.db(ctx).QueryRow(ctx, `select expires_at, coalesce(jkt, ''), generation, coalesce(registrar, ''), released_at is not null
		from oauth_pod_sessions where pod_uid = $1 and session = $2 for update`, podUID, session).
		Scan(&locked.ExpiresAt, &locked.JKT, &locked.Generation, &locked.registrar, &locked.released)
	if errors.Is(err, pgx.ErrNoRows) {
		return lockedPodSession{}, false, nil
	}
	return locked, err == nil, err
}

// PodSessionRegistered answers the registrar whose live registration admits the pod podUID to
// exchange under session with a DPoP proof of the key whose thumbprint is jkt, or "" when none
// admits it. It reads the pod's live row of the name beside the name's binding
// (pod_session_registrars, RegisterPodSession) and answers, in this order: "" when no live row
// exists; "" when the live row names no registrar, which a broker of the build before registrars
// wrote, so it is answered as no row is; a *PodSessionReleasedError naming the registrar when
// that registrar released the live row; a *PodSessionNotThisRegistrarsError when the live row's
// registrar is not the one the name is bound to, or the name is bound to none; a
// *PodSessionBoundError naming the row's key when it names another; and the registrar for a row
// that names no key or this one. The second result reports whether the row names the proved key.
// An error answers no registrar or key match. It reads through s.db(ctx) in the exchange's own
// transaction. It asks the cluster nothing: a pod that no longer runs stays registered until its
// row expires, and its token can still verify until the token expires.
func (s *Store) PodSessionRegistered(ctx context.Context, podUID, session, jkt string) (string, bool, error) {
	var bound, registrar, holder string
	var released bool
	err := s.db(ctx).QueryRow(ctx, `select coalesce(p.jkt, ''), coalesce(p.registrar, ''), p.released_at is not null, coalesce(b.registrar, '')
		from oauth_pod_sessions p left join pod_session_registrars b on b.session_name = p.session
		where p.pod_uid = $1 and p.session = $2 and p.expires_at > now()`, podUID, session).Scan(&bound, &registrar, &released, &holder)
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

// PodSessionChild answers the registrar and the parent session under which the pod podUID may
// exchange under session as a child session of its own, or "" for both when it may not. A child
// session is an Oh My Pi a session pod's agent starts, a subagent's process or an `omp -p` review:
// a session of its own, whose id no registrar registered, since a registrar registers the pod's one
// session at the pod's creation and knows nothing of what runs in it. PodSessionRegistered has
// found no live registration of the pod for the name; this is the exchange's second reading, in
// the exchange's own transaction.
//
// The parent is the pod's one live registration that its registrar has not released, that names
// no key and whose registrar the name is bound to: the registration a session watch writes for a
// session pod's one session (RegisterPodSession: "the pod's", admitting any key of the pod). A pod
// with no such registration, or with two, has no parent: a role of a Legion issue pod is
// registered with its key, and its sibling roles share the pod, so no role's registration admits a
// child.
//
// A child's name has the shape of an id Oh My Pi mints for a session, a lowercase UUID
// (childSessionShape). Such an id is random, so no pod can name it before its minter uses it: a pod
// cannot bind as its child, and so take for good, a name another registrar or a person will use. A
// name of any other shape, which can be known in advance (a role name such as `implementer-g1`, a
// name a person types), is no child. Nor is a name a declared handover names
// (SetSessionHandovers), which is a moving session's id and so known in advance: a child carries
// its parent's registrar, which could match the declaration's and hand the child a name its target
// was declared to take.
//
// A name whose binding (pod_session_registrars) records it as a child of this pod and this parent
// is admitted under the parent's registrar. A name with any other binding is refused: it belongs to
// the registrar that bound it, and only that registrar's registration of a pod admits the pod. Any
// write of a registration of the name, of any pod and by a broker of any build, clears the child
// marks (migration 0068's trigger on oauth_pod_sessions), so a name a registrar has registered is
// no child again, also once that registration lapses and is swept. A name with no binding is
// admitted only when nothing has used it: no principal holds it, live or lapsed
// (oauth_session_bindings, which a box's and every other trade's claim writes), and no pod has a
// registration of it, which a broker of a build before registrars wrote without binding the name.
// Its first trade then binds it to the parent's registrar as this pod's child, so it is that pod's
// for good: another pod of the same account, which the claim reads as the same principal, is
// refused it, and the pod trades under it only while its parent's registration is live. That
// binding's insert conflicts, on the table's primary key, with any other write's first binding of
// the name, so of two first trades of one name the second finds the first's binding and is
// refused. A child writes no registration row: nothing renews one, and its parent's row is what
// the registrar renews.
//
// first reports whether this trade wrote the name's binding, so the exchange logs a child's first
// trade once it commits.
//
// The reads above take no lock on the name's claim, so a principal can claim the name between
// them and the claim that follows in the same transaction (BindExchangeSession). The exchange
// therefore makes a child's claim with ExchangeClaim.Own, which takes only a name no principal
// holds or one the pod's own principal holds, and never one by an account pair or a declared
// handover. A name the configuration fixes or reserves is refused there; the provider asks nothing
// of this for such a name.
//
// The trade takes its locks in one order, held until the exchange's transaction ends: the parent
// registration's row (oauth_pod_sessions, a share lock), then the child's binding
// (pod_session_registrars, a share lock, childBinding; a first trade holds the row it inserts the
// same way), then the claim (oauth_session_bindings, BindExchangeSession's row lock). A release or a
// renewal of the parent updates the parent's row, so it waits for a trade in flight, and a trade
// that reads the row after a release committed finds it released and is refused: no release lands
// between a trade's check of its parent and its mint. A registration of the name updates the
// binding in its trigger, so it waits for the trade to commit and then frees the claim the trade
// wrote; a trade that reads the binding after a registration committed finds no child marks and is
// refused, so no child trade claims the name again after a registration freed it. A registration's
// trigger locks the name's binding and then its claim, the same order, and a registration or a
// release of another name locks none of a trade's rows. principal is the pod's principal; the
// binding records it, and the trigger frees only a claim of that principal.
func (s *Store) PodSessionChild(ctx context.Context, principal, podUID, session string) (registrar, parent string, first bool, err error) {
	if !childSessionShape.MatchString(session) || principal == "" {
		return "", "", false, nil
	}
	if _, declared := s.sessionHandovers[session]; declared {
		return "", "", false, nil
	}
	rows, err := s.db(ctx).Query(ctx, `select p.session, p.registrar
		from oauth_pod_sessions p join pod_session_registrars b on b.session_name = p.session and b.registrar = p.registrar
		where p.pod_uid = $1 and p.expires_at > now() and p.released_at is null and p.jkt is null and b.child_pod_uid is null`, podUID)
	if err != nil {
		return "", "", false, fmt.Errorf("read the pod's own session registration: %w", err)
	}
	var parents [][2]string
	for rows.Next() {
		var row [2]string
		if err := rows.Scan(&row[0], &row[1]); err != nil {
			rows.Close()
			return "", "", false, fmt.Errorf("read the pod's own session registration: %w", err)
		}
		parents = append(parents, row)
	}
	if err := rows.Err(); err != nil {
		return "", "", false, fmt.Errorf("read the pod's own session registration: %w", err)
	}
	if len(parents) != 1 || parents[0][0] == session {
		return "", "", false, nil
	}
	parent, registrar = parents[0][0], parents[0][1]
	// The one parent's row alone is locked, so a pod with two candidates, which has no children,
	// locks nothing a batch release could take in the other order. The lock waits for a release
	// or a renewal in flight and reads the row again as it committed.
	var held int
	err = s.db(ctx).QueryRow(ctx, `select 1 from oauth_pod_sessions
		where pod_uid = $1 and session = $2 and registrar = $3 and expires_at > now() and released_at is null and jkt is null
		for share`, podUID, parent, registrar).Scan(&held)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return "", "", false, nil
	case err != nil:
		return "", "", false, fmt.Errorf("lock the pod's own session registration: %w", err)
	}
	ours := childMarks{pod: podUID, parent: parent, principal: principal}
	bound, child, err := s.childBinding(ctx, session)
	switch {
	case err != nil:
		return "", "", false, err
	case bound == registrar && child == ours:
		return registrar, parent, false, nil
	case bound != "":
		return "", "", false, nil
	}
	var used bool
	if err := s.db(ctx).QueryRow(ctx, `select exists (select 1 from oauth_session_bindings where session = $1)
		or exists (select 1 from oauth_pod_sessions where session = $1)`, session).Scan(&used); err != nil {
		return "", "", false, fmt.Errorf("read whether the session name was used: %w", err)
	}
	if used {
		return "", "", false, nil
	}
	inserted, err := s.db(ctx).Exec(ctx, `insert into pod_session_registrars (session_name, registrar, child_pod_uid, parent_session, child_principal)
		values ($1, $2, $3, $4, $5) on conflict (session_name) do nothing`, session, registrar, podUID, parent, principal)
	if err != nil {
		return "", "", false, fmt.Errorf("bind the child session name: %w", err)
	}
	if inserted.RowsAffected() == 1 {
		return registrar, parent, true, nil
	}
	// Another write bound the name after the read above: it is that write's now, unless it was
	// this pod's own trade of the same child.
	if bound, child, err = s.childBinding(ctx, session); err != nil {
		return "", "", false, err
	}
	if bound != registrar || child != ours {
		return "", "", false, nil
	}
	return registrar, parent, false, nil
}

// childSessionShape is the shape of a child session's name (PodSessionChild): a UUID in canonical
// lowercase form, as Oh My Pi mints each session's id.
var childSessionShape = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// childMarks is what a binding records of the child it is: the pod and the parent session it is a
// child of, and the pod's principal, all "" for a binding a registration wrote.
type childMarks struct{ pod, parent, principal string }

// childBinding reads the name's binding with a share lock held until the transaction ctx carries
// ends: the registrar it is bound to, "" for none, and its child marks. The lock is what a
// registration's trigger, which updates the row, waits on (PodSessionChild).
func (s *Store) childBinding(ctx context.Context, session string) (registrar string, child childMarks, err error) {
	err = s.db(ctx).QueryRow(ctx, `select registrar, coalesce(child_pod_uid, ''), coalesce(parent_session, ''), coalesce(child_principal, '')
		from pod_session_registrars where session_name = $1 for share`, session).Scan(&registrar, &child.pod, &child.parent, &child.principal)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", childMarks{}, nil
	}
	if err != nil {
		return "", childMarks{}, fmt.Errorf("read the session name's binding: %w", err)
	}
	return registrar, child, nil
}

// CredentialAccount is what a token minted from a credential records about it: the Google account
// it records, issuer then `sub`, empty for none, and when the credential was made, read from the
// broker database's own clock (the row's created_at, which its insert's default wrote). The
// exchange writes the time to oauth.ClaimCredentialCreatedAt; no resource server in this tree
// reads it yet.
type CredentialAccount struct {
	Issuer, Subject string
	CreatedAt       time.Time
}

// CredentialApprover is what a token exchanged from the machine login credentialID names records
// about it: the Google account that approved the login (launcher_credentials' approver_issuer and
// approver_subject, migration 0047), as the approval Dispatch relayed named it, written once when
// the login was approved, and the login's created_at. The exchange reads it once, when it mints a
// token from that login's own, and writes it onto the token (oauth.Provider.approverAccount). The
// account is empty for a credential that records none, which is one made before 0047, one an older
// Dispatch approved, and every credential no person approved (a machine's own, a pod's); all of it
// is empty for a credential there is no row of.
func (s *Store) CredentialApprover(ctx context.Context, credentialID string) (CredentialAccount, error) {
	return s.credentialAccount(ctx, `select coalesce(approver_issuer, ''), coalesce(approver_subject, ''), created_at
		from launcher_credentials where id = $1::uuid`, credentialID)
}

// SignInCreatedAt is when the live sign-in of person on the box key thumbprint was made (the
// person_signins row's created_at), read in the trade's own transaction just after the trade wrote
// it (oauth.Provider.personSignIn), so a token the trade mints records it. The zero time for no
// live row.
func (s *Store) SignInCreatedAt(ctx context.Context, person, thumbprint string) (time.Time, error) {
	read, err := s.credentialAccount(ctx, `select '', '', created_at from person_signins
		where person = $1 and thumbprint = $2 and revoked_at is null`, person, thumbprint)
	return read.CreatedAt, err
}

// credentialAccount reads the one row query selects, issuer, subject and created_at, answering the
// zero CredentialAccount for no row.
func (s *Store) credentialAccount(ctx context.Context, query string, args ...any) (CredentialAccount, error) {
	var read CredentialAccount
	err := s.db(ctx).QueryRow(ctx, query, args...).Scan(&read.Issuer, &read.Subject, &read.CreatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return CredentialAccount{}, nil
	}
	if err != nil {
		return CredentialAccount{}, fmt.Errorf("read what a token's credential records: %w", err)
	}
	return read, nil
}

// ReleasePodSessions marks released every live registration of each name in sessions that the
// registrar registrar wrote, and answers released: how many of registrar's live registrations of
// those names are released once it commits, by this call or an earlier one. It is what POST
// /v1/oauth/exchange/pod-sessions/release does for the daemon logged in as registrar, once that
// daemon has stopped writing the names it releases.
//
// The exchange refuses a released registration (PodSessionRegistered answers a
// *PodSessionReleasedError), and the name stays bound to registrar, as every name stays bound to
// the registrar that first registered it (RegisterPodSession), so no other registrar registers it
// after the release either. Nothing is deleted and no expiry moves, and the sweep deletes the row
// when it would have anyway. A row released before keeps the moment of its first release, so a
// repeat changes nothing and answers the same, and a retry after a lost answer is safe. Only
// registrar's own rows are released or counted: a row of the same name that another registrar,
// or none, wrote is neither touched nor revealed. registrar's next write of a released row's pod
// and name takes the row whole and makes that one registration live again (writePodSession).
//
// A name exchange.ValidSession refuses is one the registration route never wrote a row of, so it
// is dropped as matching nothing rather than refused, and a name given twice matches the same
// rows. (A row a build before ValidSession refused '*' and '>' wrote under such a name is not
// released here; its registrar's next renewal of it is refused, and it ends at its expiry.) With
// no name left it reads nothing and answers 0. The filter is also what keeps a NUL
// byte out of the query: JSON's \u0000 decodes to one, ValidSession refuses it as unprintable,
// and Postgres refuses it in text (invalid byte sequence for encoding "UTF8": 0x00), so without
// the filter a release naming it would fail, and the route would answer 500.
//
// It is one transaction of its own, the update then the count, and touches no binding: it inserts
// no row and moves no name, so it cannot race another registrar's first write of a name as two
// inserts of its binding can (bindPodSessionName), and a write of a row it updates locks that row
// (lockPodSession), so it waits for the release to commit and then finds the row released. The
// transaction names read committed, as RegisterPodSession's does, so that two releases of one
// name by one registrar both commit: the second's update waits on the first's rows, then finds
// them released and leaves them, and its count, a statement of its own, reads them as the first
// committed them; under repeatable read that update would fail to serialize instead (SQLSTATE
// 40001). So a ctx already carrying a transaction is refused; no caller passes one.
func (s *Store) ReleasePodSessions(ctx context.Context, registrar string, sessions []string) (released int, err error) {
	if _, joined := TxFrom(ctx); joined {
		return 0, errors.New("release the pod session names: the release opens a read-committed transaction of its own, and the context already carries one")
	}
	names := make([]string, 0, len(sessions))
	for _, session := range sessions {
		// More than a shortcut: it keeps a NUL byte, which Postgres refuses in text, out of the
		// query below, where it would fail the release.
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
	_, err = tx.Exec(ctx, `update oauth_pod_sessions set released_at = now()
		where registrar = $1 and session = any($2) and expires_at > now() and released_at is null`, registrar, names)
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

// SetTokenExchangeCustomJWT remembers a subject token's jti until exp plus jtiRetentionMargin and
// fails when it is already remembered, which is how the library is told a token is being
// presented a second time: it reads any error from here as a replay. The insert, or the takeover
// of a record whose token has expired, is one statement, so two exchanges presenting one token
// cannot both see it unused.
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

// GetSubjectForTokenExchange answers who the holder of a verified subject token is, for the token
// types whose subject the library cannot read off the token itself. The store decides nothing
// here: it calls ExchangeSubject, which the provider wiring sets to the exchange's own decision,
// and names it in whatever it refuses.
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
