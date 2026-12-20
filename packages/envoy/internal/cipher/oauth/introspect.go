package oauth

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"authelia.com/provider/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// Introspect is what the broker knows about token, for a reader inside the broker that asks
// through no listed caller, the NATS auth service: IntrospectAs is the introspection route's, for
// the listed caller that asks there, and the one that holds a token to its entry's binding.
//
// It is built on the library's IntrospectToken rather than NewIntrospectionRequest: that one
// authenticates its caller as an OAuth client, and this route's caller is Dispatch, authenticated
// by its own Kubernetes service-account token before the provider is reached.
//
// A token the broker does not know, one it has revoked and one that has expired are all answered
// as simply not live, with no error and nothing else disclosed, which is what RFC 7662 Section
// 2.2 asks for. So is any token that is not an access token, a machine login's refresh token
// among them: the answer carries no token type, so a refresh token answered live — it outlives
// the access token issued beside it — would pass for a credential no request can present. The
// library takes oauth2.AccessToken only as a hint and falls through to the refresh-token store
// when the access lookup misses, so the kind it reports finding is checked here rather than
// trusted to the hint. An error is returned only where the broker itself failed — a storage
// outage, or a row it could not decode — because answering that as "not live" would both deny a
// sound token and hide the outage; notLive is how the two are told apart, and brokerFailure makes
// that error say which of the two it was. A row whose stored claims do not read in their typed
// form (oauthwire.ReadClaims) is ErrStoredClaimMalformed rather than an outage.
//
// A token whose HMAC is not the broker's is answered not live before anything is read: the
// provider's own HMAC strategy (codeStrategy, built in New) checks it, as ValidateAccessToken ends
// by doing (authelia strategy_hmac.go:125-141), with no prefix to trim since the broker's tokens
// carry none (compose.NewOAuth2HMACStrategy). The auth service introspects every session token a
// NATS connection presents, so a forged one must cost the broker no database query.
//
// A live token naming a person also answers the Google account the credential behind it records,
// which the token's trade wrote onto the token's own session when it minted it
// (oauthwire.Claims.AccountIssuer, AccountSubject), so the whole answer is the one row the library read.
// No other row is read for it: a sign-in's or a machine login's row could change, or be ended and
// replaced, while the token lives, and a second read could pair this token with another account.
// A token that records none, one minted before the broker recorded the account on the token among
// them, answers none, which a resource server reads as "the broker cannot say which account this
// is".
//
// A live token naming a person, as its person or, for a machine login's own token, as the login's
// operator, is answered held when the hold gate (ExchangeConfig.Hold) says Dispatch holds that
// person: still active, since a hold revokes nothing, and refused by the resource server after its
// own checks. A person the gate serves until a deadline is answered with that deadline
// (not_held_until, Unix seconds rounded down), past which the resource server keeps no such answer,
// and one whose deadline has passed is answered with a not_held_until every clock is past. Any other
// case the gate cannot tell is *HoldUncheckableError, never an answer.
//
// A token narrowed to reading is answered with its narrowed project scope, its scope (read, or
// read person) and its cut (AsOf), and its end is decided again at every introspection: the store
// reads it live only while its own row, the launcher credential it names and the machine login's
// token it was traded from are (oauthstore.Store.GetAccessTokenSession), so a revoke or a retire
// any broker build made ends it, and the library then reports it inactive.
//
// Every active answer, a held one included, says how long it holds (ValidFor, validFor), counted
// from one reading of the broker's clock (validityNow) taken once the token's checks and the
// hold's are done, so the not-held deadline the hold answered bounds it: at most
// oauthwire.MaxValidFor, no later than a second before the token expires or than that deadline,
// rounded down, and 0 for an answer that names no expiry. A hold revokes nothing, so a held answer
// is counted as any other. An answer that is not active, and a failure, carry none, and read no
// clock.
//
// It pins the issuer ring first (pinIssuer). An unreadable ring is
// *oauthstore.IssuerUnavailableError, never an answer: the library would answer a token it could
// not check as not active.
func (p *Provider) Introspect(ctx context.Context, token string) (oauthwire.Introspection, error) {
	return p.introspectFor(ctx, token, nil)
}

// IntrospectAs is Introspect for reader, the listed caller (BROKER_API_ACCOUNTS) that asks at the
// introspection route. A token whose entry BROKER_EXCHANGE_INTROSPECTORS binds is live to the
// accounts its entry names alone (oauthwire.Claims.Introspectors): to a reader that is not one of
// them it is answered not live, as a token the broker never issued is, before the hold is read,
// so that reader learns nothing more of it, and the answer is logged at WARN naming the reader,
// the accounts the token is bound to and its session, never the token. A token whose binding
// claim does not read is answered not live to reader, and logged, the same way, where Introspect
// answers it ErrStoredClaimMalformed. A token bound to none is answered as Introspect answers it.
func (p *Provider) IntrospectAs(ctx context.Context, token string, reader identity.Account) (oauthwire.Introspection, error) {
	return p.introspectFor(ctx, token, &reader)
}

// introspectFor is Introspect's answer for reader, nil for a reader inside the broker, which no
// binding holds, with its ValidFor, the issuer ring pinned first.
func (p *Provider) introspectFor(ctx context.Context, token string, reader *identity.Account) (oauthwire.Introspection, error) {
	ctx, err := p.pinIssuer(ctx)
	if err != nil {
		return oauthwire.Introspection{}, err
	}
	answer, err := p.introspect(ctx, token, reader)
	if err != nil || !answer.Active {
		return answer, err
	}
	return withValidity(answer, p.validityNow()), nil
}

// validityNow is one reading of the clock introspection counts validity on:
// Config.IntrospectionNow, or the system's where it is nil.
func (p *Provider) validityNow() time.Time {
	if p.introspectionNow != nil {
		return p.introspectionNow()
	}
	return time.Now()
}

// withValidity is answer with how long it holds from now (validFor) where it is active, and answer
// unchanged where it is not. now is a reading of the provider's clock (validityNow) taken after
// every check of the token and of its person's hold: Introspect takes one for its one answer, and
// IntrospectBatch one for every position of its call. A reading taken after the checks keeps the
// answer within MaxValidFor, the token's expiry less validForSkew and the not-held deadline from
// that reading, and the holder counts it from its own send, which came before any of them.
func withValidity(answer oauthwire.Introspection, now time.Time) oauthwire.Introspection {
	if !answer.Active {
		return answer
	}
	answer.ValidFor = new(validFor(answer, now))
	return answer
}

// validForSkew is the margin a live answer keeps under its token's expiry: it holds until one
// second before the token expires and no later.
const validForSkew = time.Second

// validFor is how long answer, an active answer every check has passed, holds from now, in whole
// seconds: until the soonest of oauthwire.MaxValidFor from now, validForSkew before the token's
// expiry, and the person's not-held deadline, rounded down and never below 0. It reads the expiry
// and the deadline as the answer writes them (exp and not_held_until, whole seconds rounded down),
// so it never runs past either of them. An absent expiry and the gate's passed-deadline sentinel
// each grant zero validity, regardless of now.
func validFor(answer oauthwire.Introspection, now time.Time) int64 {
	if answer.ExpiresAt == 0 || answer.NotHeldUntil == oauthwire.NotHeldUntilPassed {
		return 0
	}
	left := min(oauthwire.MaxValidFor, time.Unix(answer.ExpiresAt, 0).Add(-validForSkew).Sub(now))
	if answer.NotHeldUntil != 0 {
		left = min(left, time.Unix(answer.NotHeldUntil, 0).Sub(now))
	}
	if left <= 0 {
		return 0
	}
	return int64(left / time.Second)
}

// introspect is introspectFor's answer before its ValidFor: every check of the token, of its
// binding to reader and of its person's hold.
func (p *Provider) introspect(ctx context.Context, token string, reader *identity.Account) (oauthwire.Introspection, error) {
	if p.strategy.Enigma.Validate(ctx, token) != nil {
		return oauthwire.Introspection{}, nil
	}
	kind, request, err := p.oauth.IntrospectToken(ctx, token, oauth2.AccessToken, oauthstore.NewExchangeSession())
	if err != nil {
		if notLive(err) {
			return oauthwire.Introspection{}, nil
		}
		return oauthwire.Introspection{}, brokerFailure(err)
	}
	if kind != oauth2.AccessToken {
		return oauthwire.Introspection{}, nil
	}
	answer, person, elsewhere, err := introspectionAnswer(request, reader)
	if elsewhere != nil {
		elsewhere.log(1)
	}
	if err != nil || !answer.Active {
		return answer, err
	}
	return p.withHold(ctx, answer, person)
}

// boundElsewhere is a token introspectionAnswer answered not live to reader, because its entry
// binds it to other listed callers (oauthwire.Claims.Introspectors) or its binding claim does not
// read as one, which names no reader: the reader's account, the accounts the token is bound to and
// its session, never the token. malformed is why the binding claim did not read, empty where it
// did: the introspectors entry of the claims error alone, which names the type the claim holds and
// never its value, since the other claims' entries can quote a stored value.
type boundElsewhere struct {
	reader, bound, session, malformed string
}

// log writes the one WARN line of a call that answered positions such tokens not live: the
// scalar route's one, or a batch's first with the count of its positions so answered, so a batch
// of 50,000 bound tokens writes one line and not 50,000.
func (b *boundElsewhere) log(positions int) {
	attrs := []any{"account", b.reader, "bound", b.bound, "session", b.session, "positions", positions}
	if b.malformed != "" {
		attrs = append(attrs, "malformed", b.malformed)
	}
	slog.Warn("broker: introspection answered a token bound to other accounts as not live", attrs...)
}

// unreadBindingCause is the introspectors entry of bad, the claims error a binding claim that
// did not read is named in, as ClaimsError.Error writes each entry.
func unreadBindingCause(bad *oauthwire.ClaimsError) string {
	for _, claim := range bad.Claims {
		if claim.Claim == oauthwire.ClaimIntrospectors {
			return fmt.Sprintf("the %s claim %v", claim.Claim, claim.Err)
		}
	}
	return ""
}

// introspectionAnswer constructs the scalar answer from a validated access request, before
// applying the person's hold or counting validity, and answers the person the hold gate is asked
// about beside it: the answer's person or, for a machine login's own token, which names none, the
// login's operator (oauthwire.Claims.Operator). Batch introspection uses the same mapping. The
// token's claims are read through the one reader (oauthwire.ReadClaims): any *oauthwire.ClaimsError
// is ErrStoredClaimMalformed, naming the row (malformedClaimOwner). For reader, a listed caller,
// a token whose entry is bound to other accounts (oauthwire.Claims.Introspectors), or whose
// binding claim does not read as one, is answered not live before any of that, and the refusal is
// answered beside it for the caller to log (boundElsewhere); nil is a reader inside the broker,
// which no binding holds.
func introspectionAnswer(request oauth2.Requester, reader *identity.Account) (oauthwire.Introspection, string, *boundElsewhere, error) {
	answer := oauthwire.Introspection{Active: true, Scope: strings.Join(request.GetGrantedScopes(), " ")}
	if client := request.GetClient(); client != nil {
		answer.ClientID = client.GetID()
	}
	session, ok := request.GetSession().(*oauthstore.ExchangeSession)
	if !ok || session.DefaultSession == nil {
		return answer, "", nil, nil
	}
	claims, err := session.Claims()
	var malformed *oauthwire.ClaimsError
	unreadBinding := errors.As(err, &malformed) && malformed.Names(oauthwire.ClaimIntrospectors)
	if reader != nil && (unreadBinding || claims.Introspectors != nil && !slices.Contains(claims.Introspectors, introspectorName(*reader))) {
		refused := &boundElsewhere{reader: introspectorName(*reader), bound: strings.Join(claims.Introspectors, " "), session: claims.Session}
		if unreadBinding {
			refused.malformed = unreadBindingCause(malformed)
		}
		return oauthwire.Introspection{}, "", refused, nil
	}
	answer.Thumbprint = session.GetDPoPJWKThumbprint()
	if expires := session.GetExpiresAt(oauth2.AccessToken); !expires.IsZero() {
		answer.ExpiresAt = expires.Unix()
	}
	if err != nil {
		// Any stored claim that does not read in its typed form (*oauthwire.ClaimsError) is a
		// permanent row error, not a database outage: ErrStoredClaimMalformed, naming the row
		// (malformedClaimOwner) so an operator reads which row to look at rather than an outage.
		if malformed != nil {
			return oauthwire.Introspection{}, "", nil, fmt.Errorf("%w: %s: %w", ErrStoredClaimMalformed, malformedClaimOwner(claims), err)
		}
		return oauthwire.Introspection{}, "", nil, fmt.Errorf("oauth: the token's claims: %w", err)
	}
	// Ordinary answers stay wire-compatible; only the delegated shape needs these new fields.
	if claims.ProjectScope == oauthwire.ProjectScopeDelegated {
		answer.Subject = session.GetSubject()
		answer.Act = claims.Act
	}
	answer.Session, answer.Person, answer.Service, answer.Machine = claims.Session, claims.Person, claims.Service, claims.Machine
	answer.PersonPod = claims.PersonPod
	answer.ProjectScope, answer.CI, answer.AsOf = claims.ProjectScope, claims.CI, claims.AsOf
	if answer.ProjectScope == oauthwire.ProjectScopeConsented {
		// The sign-in the token was traded from, which its own row names as every token of the
		// login does (oauthstore.Store stores the credential its claims carry), so a verifier
		// reads the principal the exchange bound its name under (oauthwire.ConsentedPrincipal).
		answer.SignIn = claims.CredentialID
	}
	if answer.Person != "" {
		if claims.AccountIssuer != "" && claims.AccountSubject != "" {
			answer.AccountIssuer, answer.AccountSubject = claims.AccountIssuer, claims.AccountSubject
		}
		answer.CredentialCreatedAt = claims.CredentialCreatedAt
	}
	person := answer.Person
	if person == "" {
		person = claims.Operator
	}
	if claims.Projects == nil {
		if oauthwire.BaseProjectScope(answer.ProjectScope) == oauthwire.ProjectScopeNamed {
			// A named token an exchange decided before the list stored its one project under
			// another claim and none under this one. Read as no projects, it would pass as a named
			// token naming none, the public-session account's shape, which holds it to no project;
			// it is answered not live instead, so its holder trades again for a token of this
			// release. A narrowed named token is read as its base word, so one stored with no list
			// is not live either. A person token of that release stored no project claim at all,
			// which meant then what an empty list means now, so it reads as naming none; a machine
			// login's own token, which no exchange decided, carries neither claim.
			return oauthwire.Introspection{}, "", nil, nil
		}
		return answer, person, nil, nil
	}
	if len(claims.Projects) > 0 {
		answer.Projects = claims.Projects
	}
	return answer, person, nil, nil
}

// withHold is answer with the hold gate's Verdict on person, the person introspectionAnswer
// answered beside it, mapped onto it (HoldAnswer).
func (p *Provider) withHold(ctx context.Context, answer oauthwire.Introspection, person string) (oauthwire.Introspection, error) {
	if person == "" {
		return answer, nil
	}
	return HoldAnswer(answer, p.exchange.Hold.Decide(ctx, person))
}

// HoldAnswer is answer with v, the hold gate's verdict on the person it names, mapped onto it as
// the broker's introspection answers: Held set for hold.Held; for hold.Served, NotHeldUntil set to
// the deadline the gate serves the person until, in Unix seconds rounded down so no reader keeps
// the answer later than the gate serves it; and for hold.DeadlinePassed, active and not held with
// NotHeldUntil oauthwire.NotHeldUntilPassed, whose validity Introspect then counts as 0, so every
// reader refuses the token as a deadline passed: the Envoy listener 503 BROKER_UNAVAILABLE with
// Retry-After: 60, Dispatch 503 BROKER_UNAVAILABLE, and the NATS auth service under
// deadline_passed (ciphertoken.ErrStandingLapsed). Every other kind decides nothing, a held
// answer the gate could not keep among them, and is *HoldUncheckableError, with no answer. It is
// exported for the NATS auth service's tests, which introspect sessions no broker store holds.
func HoldAnswer(answer oauthwire.Introspection, v hold.Verdict) (oauthwire.Introspection, error) {
	switch v.Kind {
	case hold.Served:
		if !v.Until.IsZero() {
			answer.NotHeldUntil = v.Until.Unix()
		}
	case hold.Held:
		answer.Held = true
	case hold.DeadlinePassed:
		answer.NotHeldUntil = oauthwire.NotHeldUntilPassed
	default:
		return oauthwire.Introspection{}, &HoldUncheckableError{Verdict: v}
	}
	return answer, nil
}

// HoldUncheckableError is Introspect's failure when the hold gate cannot tell whether Dispatch
// holds the person a live token names (Verdict). Its text is the one the introspection route
// answers 503 HOLD_UNCHECKABLE with, naming the person and why in fixed words
// (hold.Verdict.Words); it wraps the gate's own error, which is for the log alone.
type HoldUncheckableError struct {
	Verdict hold.Verdict
}

func (e *HoldUncheckableError) Error() string { return e.Verdict.Words() }

func (e *HoldUncheckableError) Unwrap() error { return e.Verdict.Err }

// malformedClaimOwner names the row of a malformed stored claim: the token's session and the
// launcher credential it follows, if any, as far as its claims read.
func malformedClaimOwner(claims oauthwire.Claims) string {
	owner := fmt.Sprintf("the token of the session %q", claims.Session)
	if claims.CredentialID != "" {
		owner += fmt.Sprintf(" under the launcher credential %s", claims.CredentialID)
	}
	return owner
}

// ErrStoredClaimMalformed is a token row whose stored claims this broker could not have written.
// It is no outage, so the introspection routes answer it as what it is rather than as a database
// they could not reach.
var ErrStoredClaimMalformed = errors.New("oauth: a stored claim on the token is malformed")

// notLiveCauses are the library's own sentinels for a token it found wanting: a string with no
// signature to look up (oauth2.ErrNotFound, which the library wraps itself), a row the store
// answers revoked (oauth2.ErrInactiveToken), a token past its expiry, and one whose bytes do not
// check against the secret. errors.Is matches an *oauth2.RFC6749Error on its error code and
// status, and each of these has its own. A string with a half that is not base64url has no
// sentinel: notLive tells it apart by its decode error.
var notLiveCauses = []error{
	oauth2.ErrNotFound, oauth2.ErrInactiveToken, oauth2.ErrTokenExpired,
	oauth2.ErrInvalidTokenFormat, oauth2.ErrTokenSignatureMismatch,
}

// notLive reports whether err, an IntrospectToken failure, is the library deciding the token is
// not live, rather than the broker failing to read it.
//
// The library's status cannot tell them apart: it wraps every failed read of a token's row, a lost
// connection or a row that does not decode alike, in oauth2.ErrRequestUnauthorized, a 401, the
// same error it answers a revoked token with. So the failure is told apart by its cause. It is not
// live when the chain holds one of notLiveCauses, or when it is the library's own
// ErrRequestUnauthorized wrapping nothing at all: the store answers a row it does not have
// oauth2.ErrNotFound and nothing else does (oauthstore's hydrate keeps the sentinel out of a row
// it cannot decode), the library takes that as "not mine" from every introspector, and
// IntrospectToken then answers that bare error.
//
// Nor is it live when the chain holds a base64.CorruptInputError and no ErrRequestUnauthorized:
// that is a presented string with a half that is not base64url, a live token with a character
// added in front among them, which is a token the broker never minted. Its signature half can be
// a live token's own, so the store finds that token's row, and the library's HMAC check of the
// string then fails with no sentinel. In authelia.com/provider/oauth2@v0.3.3, validate decodes
// each half (token/hmac/hmacsha.go:165-173) and Validate returns the decode error as it is
// (:135); ValidateAccessToken (handler/oauth2/strategy_hmac.go:140, ValidateRefreshToken at
// :243-250) and the introspector (handler/oauth2/introspector.go:168-169) pass it up unwrapped,
// and IntrospectToken (introspect.go:65) wraps it as the library's unknown error
// (errors.go:389-395), a 500 that is no ErrRequestUnauthorized. That is the token being
// malformed, not the broker failing. A row fails with the same decode error: oauthstore's
// hydrate (store.go:350) reads the session's public_key_jwk, a []byte, with json.Unmarshal,
// which decodes it as base64, so a row holding one that does not decode fails with it. The
// library wraps that failed read, as it does every failed read of a row, in
// ErrRequestUnauthorized (handler/oauth2/introspector.go:165, 204), and that is what keeps an
// undecodable row the broker's failure.
//
// Anything else wraps an error of the store's own — a read that failed, or a row it could not
// decode — and is the broker's failure, never a confident "not live": a cause this does not
// recognise is answered as an outage rather than as a negative.
func notLive(err error) bool {
	for _, cause := range notLiveCauses {
		if errors.Is(err, cause) {
			return true
		}
	}
	if errors.Is(err, oauth2.ErrRequestUnauthorized) {
		return errors.Unwrap(oauth2.ErrorToRFC6749Error(err)) == nil
	}
	var corrupt base64.CorruptInputError
	return errors.As(err, &corrupt)
}

// brokerFailure is err, an IntrospectToken failure notLive does not recognise, as an error that
// says what failed, for the route to log beside its 503.
//
// The library's wrapper cannot say it: its text is only its error code, "request_unauthorized"
// whatever it wraps, so returned as it is, an outage and a row the store could not decode would
// both reach the log as an authorization failure naming neither. What failed is the store's own
// error beneath it — pgx's, or the row's decode error naming the client it found — and that is
// returned in its place. It names the broker's own state, never the token: the store is handed
// only the token's signature and puts that in no error it returns. A failure that wraps nothing
// is named by the library's code and description, which carry no token either.
func brokerFailure(err error) error {
	rfc := oauth2.ErrorToRFC6749Error(err)
	if cause := errors.Unwrap(rfc); cause != nil {
		return cause
	}
	return fmt.Errorf("the provider failed the introspection with %s: %s", rfc.ErrorField, rfc.GetDescription())
}
