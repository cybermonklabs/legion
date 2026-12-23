package oauth

import (
	"context"
	"encoding/base64"
	"encoding/json"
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
	answer, err := p.introspect(ctx, token, reader)
	if err != nil || !answer.Active {
		return answer, err
	}
	answer.ValidFor = new(validFor(answer, time.Now()))
	return answer, nil
}

const validForSkew = time.Second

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

func (p *Provider) introspect(ctx context.Context, token string, reader identity.Account) (oauthwire.Introspection, error) {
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
	answer := oauthwire.Introspection{Active: true, Scope: strings.Join(request.GetGrantedScopes(), " ")}
	if client := request.GetClient(); client != nil {
		answer.ClientID = client.GetID()
	}
	session, ok := request.GetSession().(*oauthstore.ExchangeSession)
	if !ok || session.DefaultSession == nil {
		return answer, nil
	}
	if bound, recorded := session.Extra[ClaimIntrospectors]; recorded {
		names, _ := bound.(string)
		if !slices.Contains(strings.Fields(names), introspectorName(reader)) {
			sessionName, _ := session.Extra[ClaimSession].(string)
			slog.Warn("broker: introspection answered a token bound to other accounts as not live",
				"account", introspectorName(reader), "bound", bound, "session", sessionName)
			return oauthwire.Introspection{}, nil
		}
	}
	if session.Extra[ClaimProjectScope] == oauthwire.ProjectScopeDelegated {
		answer.Subject = session.GetSubject()
		answer.Act, err = storedTokenActor(session.Extra["act"])
		if err != nil {
			return oauthwire.Introspection{}, fmt.Errorf("%w: the delegated token's actor: %w", ErrStoredClaimMalformed, err)
		}
	}
	answer.Thumbprint = session.GetDPoPJWKThumbprint()
	if expires := session.GetExpiresAt(oauth2.AccessToken); !expires.IsZero() {
		answer.ExpiresAt = expires.Unix()
	}
	answer.Session, _ = session.Extra[ClaimSession].(string)
	answer.Person, _ = session.Extra[ClaimPerson].(string)
	answer.PersonPod, _ = session.Extra[ClaimPersonPod].(bool)
	if answer.PersonPod {
		answer.SandboxUID, _ = session.Extra[claimSandboxUID].(string)
	}
	answer.Service, _ = session.Extra[ClaimService].(string)
	answer.Machine, _ = session.Extra[ClaimMachine].(string)
	answer.ProjectScope, _ = session.Extra[ClaimProjectScope].(string)
	run, err := oauthwire.CIRunOf(session.Extra[oauthwire.ClaimCI])
	if err != nil {
		return oauthwire.Introspection{}, fmt.Errorf("oauth: the token's run: %w", err)
	}
	answer.CI = run
	if answer.ProjectScope == oauthwire.ProjectScopeConsented {
		answer.SignIn, _ = session.Extra[oauthwire.ExtraCredentialID].(string)
	}
	if answer.Person != "" {
		issuer, _ := session.Extra[ClaimAccountIssuer].(string)
		subject, _ := session.Extra[ClaimAccountSubject].(string)
		if issuer != "" && subject != "" {
			answer.AccountIssuer, answer.AccountSubject = issuer, subject
		}
		answer.CredentialCreatedAt = unixSeconds(session.Extra[ClaimCredentialCreatedAt])
	}
	answer.AsOf, _ = session.Extra[ClaimAsOf].(string)
	stored, present := session.Extra[ClaimProjects]
	if !present {
		if oauthwire.BaseProjectScope(answer.ProjectScope) == oauthwire.ProjectScopeNamed {
			return oauthwire.Introspection{}, nil
		}
		return p.withHold(ctx, answer, session)
	}
	text, ok := stored.(string)
	if !ok {
		return oauthwire.Introspection{}, fmt.Errorf("%w: %s stores its projects as a %T, not their string", ErrStoredClaimMalformed, malformedClaimOwner(session, answer.Session), stored)
	}
	projects, err := oauthwire.ParseProjects(text)
	if err != nil {
		return oauthwire.Introspection{}, fmt.Errorf("%w: %s stores projects that do not parse: %w", ErrStoredClaimMalformed, malformedClaimOwner(session, answer.Session), err)
	}
	answer.Projects = projects
	return p.withHold(ctx, answer, session)
}

func (p *Provider) withHold(ctx context.Context, answer oauthwire.Introspection, session *oauthstore.ExchangeSession) (oauthwire.Introspection, error) {
	person := answer.Person
	if person == "" {
		person, _ = session.Extra[extraOperator].(string)
	}
	if person == "" {
		person, _ = session.Extra[ClaimHeldFor].(string)
	}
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

type HoldUncheckableError struct {
	Verdict hold.Verdict
}

func (e *HoldUncheckableError) Error() string { return e.Verdict.Words() }

func (e *HoldUncheckableError) Unwrap() error { return e.Verdict.Err }

func unixSeconds(value any) int64 {
	switch v := value.(type) {
	case int64:
		return v
	case float64:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}

func malformedClaimOwner(session *oauthstore.ExchangeSession, name string) string {
	owner := fmt.Sprintf("the token of the session %q", name)
	if credential, _ := session.Extra[oauthwire.ExtraCredentialID].(string); credential != "" {
		owner += fmt.Sprintf(" under the launcher credential %s", credential)
	}
	return owner
}

var ErrStoredClaimMalformed = errors.New("oauth: the token's stored project claim is malformed")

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

func storedTokenActor(value any) (*oauthwire.Actor, error) {
	if value == nil {
		return nil, nil
	}
	claims, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("act is not an object")
	}
	actor := &oauthwire.Actor{}
	for _, field := range []struct {
		name string
		into *string
	}{{"sub", &actor.Subject}, {"client_id", &actor.ClientID}} {
		if value, present := claims[field.name]; present {
			text, ok := value.(string)
			if !ok {
				return nil, fmt.Errorf("%s is not a string", field.name)
			}
			*field.into = text
		}
	}
	if nested, present := claims["act"]; present {
		raw, err := json.Marshal(nested)
		if err != nil {
			return nil, err
		}
		actor.Act = raw
	}
	return actor, nil
}
