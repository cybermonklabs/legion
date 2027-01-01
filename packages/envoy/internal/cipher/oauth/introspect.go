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

func (p *Provider) IntrospectAs(ctx context.Context, token string, reader identity.Account) (oauthwire.Introspection, error) {
	return p.introspectAs(ctx, token, reader, func(error) {}, noPath, false)
}

// IntrospectReading is IntrospectAs that says how the read of the token's record ended: read is
// called with its error, before the hold of the token's person is asked for. For a record that does
// not read that is ErrStoredClaimMalformed, also where the answer is another error or not live. It is
// not called for a token that no record can match.
func (p *Provider) IntrospectReading(ctx context.Context, token string, reader identity.Account, read func(error)) (oauthwire.Introspection, error) {
	return p.introspectAs(ctx, token, reader, read, noPath, false)
}

func (p *Provider) IntrospectForNATS(ctx context.Context, token string, reader identity.Account, read func(error)) (oauthwire.Introspection, error) {
	return p.introspectAs(ctx, token, reader, read, noPath, true)
}

func (p *Provider) introspectAs(ctx context.Context, token string, reader identity.Account, read func(error), asks pathAsked, limitPendingHold bool) (oauthwire.Introspection, error) {
	asked := p.validityNow()
	ctx, err := p.pinIssuer(ctx)
	if err != nil {
		read(err)
		return oauthwire.Introspection{}, err
	}
	answer, authorizedAt, err := p.introspect(ctx, token, reader, read, limitPendingHold)
	if err != nil || !answer.Active {
		return answer, err
	}
	if asks != noPath {
		answer = p.withStoredPath(ctx, answer, asks, asked)
	}
	answers := []IntrospectionResult{{Answer: answer, authorizedAt: authorizedAt}}
	p.mailProjects(ctx, answers)
	answer = answers[0].Answer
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
// every check of the token and of its person's hold: IntrospectAs takes one for its one answer, and
// IntrospectBatch one for every position of its call. A reading taken after the checks keeps the
// answer within oauthwire.MaxValidFor, the token's expiry less ValidForSkew and the not-held deadline from
// that reading, and the holder counts it from its own send, which came before any of them.
func withValidity(answer oauthwire.Introspection, now time.Time) oauthwire.Introspection {
	if !answer.Active {
		return answer
	}
	answer.ValidFor = new(validFor(answer, now))
	return answer
}

func validFor(answer oauthwire.Introspection, now time.Time) int64 {
	if answer.ExpiresAt == 0 || answer.NotHeldUntil == oauthwire.NotHeldUntilPassed {
		return 0
	}
	left := min(oauthwire.MaxValidFor, time.Unix(answer.ExpiresAt, 0).Add(-oauthwire.ValidForSkew).Sub(now))
	if answer.NotHeldUntil != 0 {
		left = min(left, time.Unix(answer.NotHeldUntil, 0).Sub(now))
	}
	if left <= 0 {
		return 0
	}
	return int64(left / time.Second)
}

func (p *Provider) introspect(ctx context.Context, token string, reader identity.Account, read func(error), limitPendingHold bool) (oauthwire.Introspection, time.Time, error) {
	if p.strategy.Enigma.Validate(ctx, token) != nil {
		return oauthwire.Introspection{}, time.Time{}, nil
	}
	kind, request, err := p.oauth.IntrospectToken(ctx, token, oauth2.AccessToken, oauthstore.NewExchangeSession())
	if err != nil {
		if notLive(err) {
			read(nil)
			return oauthwire.Introspection{}, time.Time{}, nil
		}
		err = brokerFailure(err)
		if errors.Is(err, oauthstore.ErrStoredRequestMalformed) {
			read(fmt.Errorf("%w: %w", ErrStoredClaimMalformed, err))
		} else {
			read(err)
		}
		return oauthwire.Introspection{}, time.Time{}, err
	}
	if kind != oauth2.AccessToken {
		read(nil)
		return oauthwire.Introspection{}, time.Time{}, nil
	}
	answer, person, elsewhere, err := introspectionAnswer(request, reader, p.exchange.SessionMoveLegacyAccount)
	unread := err
	if elsewhere != nil {
		elsewhere.log(1)
		if elsewhere.unread {
			unread = ErrStoredClaimMalformed
		}
	}
	read(unread)
	if err != nil || !answer.Active {
		return answer, time.Time{}, err
	}
	if namesPersonAndSession(answer) {
		held, err := p.store.LiveSessionHolder(ctx, answer.Session)
		if err != nil {
			return oauthwire.Introspection{}, time.Time{}, err
		}
		answer.SessionHeldByAnother = p.heldByAnother(held, answer, request.GetSession().GetUsername())
	}
	if limitPendingHold && person != "" {
		answer, err = NATSHoldAnswer(answer, p.exchange.Hold.DecideForNATS(ctx, person))
	} else {
		answer, err = p.withHold(ctx, answer, person)
	}
	return answer, request.GetRequestedAt(), err
}

func namesPersonAndSession(answer oauthwire.Introspection) bool {
	return answer.Person != "" && answer.Session != ""
}

func (p *Provider) heldByAnother(held oauthstore.SessionHolding, answer oauthwire.Introspection, principal string) bool {
	if held.Holder == principal || answer.Machine != "" && held.Holder == p.machinePrincipal(answer.Machine) {
		return false
	}
	return anotherPerson(p.holdingPerson(held), answer.Person)
}

func (p *Provider) machinePrincipal(account string) string {
	_, provider, ok := p.exchange.Registry.TokenType(oauthwire.SubjectTokenTypeGoogle)
	if !ok {
		return ""
	}
	return provider.Principal(account)
}

// boundElsewhere is a token introspectionAnswer answered not live to reader, because its entry
// binds it to other readers (oauthwire.Claims.Introspectors) or its binding claim does not read as
// one, which names no reader: the reader's account, the accounts the token is bound to and
// its session, never the token. malformed is why the binding claim did not read, empty where it
// did: the introspectors entry of the claims error alone, which names the type the claim holds and
// never its value, since the other claims' entries can quote a stored value. unread says that a claim
// of the token did not read, whichever it is.
type boundElsewhere struct {
	reader, bound, session, malformed string
	unread                            bool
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
// login's operator (oauthwire.Claims.Operator), or, for a machine's token traded under a person's
// session name by the enrolled-key rule, which names none either, that person
// (oauthwire.Claims.HeldFor). Batch introspection uses the same mapping. The
// token's claims are read through the one reader (oauthwire.ReadClaims): any *oauthwire.ClaimsError
// is ErrStoredClaimMalformed, naming the row (malformedClaimOwner). For reader, a listed caller or
// the NATS auth service's reader, a token whose entry is bound to other readers
// (oauthwire.Claims.Introspectors), or whose binding claim does not read as one, is answered not
// live before any of that, and the refusal is answered beside it for the caller to log
// (boundElsewhere). A prior registration is answered only on an attested pod's person token,
// and only while it still names legacyAccount, BROKER_SESSION_MOVE_LEGACY_ACCOUNT.
func introspectionAnswer(request oauth2.Requester, reader identity.Account, legacyAccount string) (oauthwire.Introspection, string, *boundElsewhere, error) {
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
	if unreadBinding || claims.Introspectors != nil && !slices.Contains(claims.Introspectors, introspectorName(reader)) {
		refused := &boundElsewhere{reader: introspectorName(reader), bound: strings.Join(claims.Introspectors, " "), session: claims.Session, unread: err != nil}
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
		if malformed != nil {
			return oauthwire.Introspection{}, "", nil, fmt.Errorf("%w: %s: %w", ErrStoredClaimMalformed, malformedClaimOwner(claims), err)
		}
		return oauthwire.Introspection{}, "", nil, fmt.Errorf("oauth: the token's claims: %w", err)
	}
	if claims.ProjectScope == oauthwire.ProjectScopeDelegated {
		answer.Subject = session.GetSubject()
		answer.Act = claims.Act
	}
	answer.Session, answer.Person, answer.Service, answer.Machine = claims.Session, claims.Person, claims.Service, claims.Machine
	answer.ActorUID, answer.Owner, answer.BindingGeneration = claims.ActorUID, claims.Owner, claims.BindingGeneration
	answer.PersonPod = claims.PersonPod
	if claims.PersonPod {
		answer.SandboxUID = claims.SandboxUID
	}
	answer.ProjectScope, answer.CI, answer.AsOf = claims.ProjectScope, claims.CI, claims.AsOf
	if prior := claims.PriorRegistration; prior != nil && legacyAccount != "" &&
		answer.ClientID == oauthwire.ExchangeClientID && answer.ProjectScope == oauthwire.ProjectScopePerson &&
		answer.PersonPod && answer.Person != "" && answer.Service == "" && answer.SandboxUID != "" && answer.Session != "" &&
		prior.Principal == "service:"+legacyAccount && prior.KeyThumbprint != "" {
		answer.PriorRegistration = &oauthwire.PriorRegistration{Principal: prior.Principal, KeyThumbprint: prior.KeyThumbprint}
	}
	if answer.ProjectScope == oauthwire.ProjectScopeConsented {
		answer.SignIn = claims.CredentialID
	}
	if answer.Person != "" {
		if claims.AccountIssuer != "" && claims.AccountSubject != "" {
			answer.AccountIssuer, answer.AccountSubject = claims.AccountIssuer, claims.AccountSubject
		}
		answer.CredentialCreatedAt = claims.CredentialCreatedAt
	}
	answer.Path = oauthwire.SessionPath{Path: claims.Path, Problem: claims.PathProblem, Programs: claims.Programs}
	answer.Records = oauthwire.TokenRecords{
		Request: request.GetID(), Credential: claims.CredentialID, SignIn: claims.PersonSignInID,
		Registration: claims.Registration, Binding: claims.BindingID,
	}
	if authority, err := oauthwire.Authority(claims, request.GetGrantedScopes()); err == nil {
		answer.Authority = authority
	}
	person := answer.Person
	if person == "" {
		person = claims.Operator
	}
	if person == "" {
		person = claims.HeldFor
	}
	if claims.Projects == nil {
		if oauthwire.BaseProjectScope(answer.ProjectScope) == oauthwire.ProjectScopeNamed {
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

func NATSHoldAnswer(answer oauthwire.Introspection, v hold.Verdict) (oauthwire.Introspection, error) {
	answer, err := HoldAnswer(answer, v)
	if err != nil || v.Kind != hold.Served || v.PendingUntil.IsZero() {
		return answer, err
	}
	expiry := v.PendingUntil.Truncate(time.Second)
	if expiry.Before(v.PendingUntil) {
		expiry = expiry.Add(time.Second)
	}
	if answer.NotHeldUntil == 0 || expiry.Unix() < answer.NotHeldUntil {
		answer.NotHeldUntil = expiry.Unix()
	}
	return answer, nil
}

type HoldUncheckableError struct {
	Verdict hold.Verdict
}

func (e *HoldUncheckableError) Error() string { return e.Verdict.Words() }

func (e *HoldUncheckableError) Unwrap() error { return e.Verdict.Err }

func malformedClaimOwner(claims oauthwire.Claims) string {
	owner := fmt.Sprintf("the token of the session %q", claims.Session)
	if claims.CredentialID != "" {
		owner += fmt.Sprintf(" under the launcher credential %s", claims.CredentialID)
	}
	return owner
}

var ErrStoredClaimMalformed = errors.New("oauth: a stored claim on the token is malformed")

var notLiveCauses = []error{
	oauth2.ErrNotFound, oauth2.ErrInactiveToken, oauth2.ErrTokenExpired,
	oauth2.ErrInvalidTokenFormat, oauth2.ErrTokenSignatureMismatch,
}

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

func brokerFailure(err error) error {
	rfc := oauth2.ErrorToRFC6749Error(err)
	if cause := errors.Unwrap(rfc); cause != nil {
		return cause
	}
	return fmt.Errorf("the provider failed the introspection with %s: %s", rfc.ErrorField, rfc.GetDescription())
}
