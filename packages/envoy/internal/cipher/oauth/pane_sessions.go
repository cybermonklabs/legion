package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"authelia.com/provider/oauth2/token/jwt"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/oidc"
)

// A tmux pane has no identity of its own to trade: the box's daemon trades the box's machine
// identity for its own session, which that identity's entry fixes (legion-daemon:<project>), and
// a pane holding the same machine subject token may trade it under no other session. A pane
// session registration (POST /v1/oauth/exchange/pane-sessions, written by the box's daemon as it
// starts the pane) is what lets one pane trade it under its role's session: the exchange admits a
// trade of machine identity M naming session S, proved with key K, as S's own when a live,
// unreleased registration of M names S and K's thumbprint (paneSession).

var (
	// ErrMachineTokenInvalid is a machine subject token the pane routes refuse: of a type this
	// broker does not exchange, unparseable, of another issuer or audience, badly signed, outside
	// its type's lifetime window, or a single-use token presented again.
	ErrMachineTokenInvalid = errors.New("the machine subject token does not verify")
	// ErrMachineTokenExpired is a machine subject token past its expiry, which the daemon
	// replaces and sends again.
	ErrMachineTokenExpired = errors.New("the machine subject token has expired")
	// ErrMachineRefused is a verified machine subject token the exchange's own decision refuses
	// for its trade naming no session: an identity no entry lists, or one its entry refuses.
	ErrMachineRefused = errors.New("the exchange refuses the machine subject token")
	// ErrPaneRegistrarNotListed is a machine BROKER_PANE_REGISTRARS does not list.
	ErrPaneRegistrarNotListed = errors.New("the machine is not listed to register pane sessions")
)

// VerifyMachineToken verifies raw, a subject token of the type tokenType, exactly as the token
// exchange verifies a subject token (tokenTypes and the library's check of a JWT subject token):
// its signature against the keys of its type's issuer, or of the issuer its iss names for a type
// of several, with an algorithm an issuer publishes keys for; its expiry; its issue time and
// expiry within its type's lifetime window; its issuer; its jti, spent, for a single-use type;
// and its audience (audience). It then answers the exchange's own decision of the token's trade
// naming no session, whose Principal is the machine identity the token proves: the pane routes'
// caller and registrar. A token of an issuer whose key set or discovery document could not be read
// is answered an error wrapping oidc.ErrIssuerUnavailable, which decided nothing.
func (p *Provider) VerifyMachineToken(ctx context.Context, tokenType, raw string) (exchange.Claims, error) {
	tt, provider, ok := p.exchange.Registry.TokenType(tokenType)
	if !ok || tt.ActorOnly || !tt.Configured() {
		return exchange.Claims{}, fmt.Errorf("%w: the token type %q is not one this broker exchanges", ErrMachineTokenInvalid, tokenType)
	}
	keysCtx := exchangeKeysContext(ctx)
	validate := keyFunc(keysCtx, tt.Keys)
	if len(tt.Issuers) > 0 {
		validate = issuersKeyFunc(keysCtx, tt.Issuers)
	}
	parsed, err := jwt.ParseWithClaims(raw, jwt.MapClaims{}, validate)
	var validation *jwt.ValidationError
	switch {
	case errors.As(err, &validation) && (errors.Is(validation.Inner, oidc.ErrKeySet) || errors.Is(validation.Inner, oidc.ErrIssuerUnavailable)):
		return exchange.Claims{}, fmt.Errorf("%w: %w", oidc.ErrIssuerUnavailable, validation.Inner)
	case errors.As(err, &validation) && validation.Has(jwt.ValidationErrorExpired):
		return exchange.Claims{}, ErrMachineTokenExpired
	case err != nil:
		return exchange.Claims{}, fmt.Errorf("%w: %w", ErrMachineTokenInvalid, err)
	}
	token := parsed.Claims.ToMapClaims()
	window := tt.Tolerance
	if window == 0 {
		// The library's own default for a type that sets none.
		window = time.Hour
	}
	now := time.Now()
	if issued, named := numericDate(token, "iat"); named && issued.Add(window).Before(now) {
		return exchange.Claims{}, fmt.Errorf("%w: its iat is too far in the past", ErrMachineTokenInvalid)
	}
	expiry, named := numericDate(token, "exp")
	switch {
	case !named:
		return exchange.Claims{}, fmt.Errorf("%w: it carries no exp", ErrMachineTokenInvalid)
	case now.Add(window).Before(expiry):
		return exchange.Claims{}, fmt.Errorf("%w: its exp is too far in the future", ErrMachineTokenInvalid)
	}
	if iss, _ := token["iss"].(string); tt.Issuer != "" && iss != tt.Issuer {
		return exchange.Claims{}, fmt.Errorf("%w: its iss is not %s", ErrMachineTokenInvalid, tt.Issuer)
	}
	if tt.SingleUse {
		jti, _ := token["jti"].(string)
		if jti == "" || p.store.SetTokenExchangeCustomJWT(ctx, jti, expiry) != nil {
			return exchange.Claims{}, fmt.Errorf("%w: its jti is missing or was presented before", ErrMachineTokenInvalid)
		}
	}
	if err := p.audience(tt, token); err != nil {
		return exchange.Claims{}, fmt.Errorf("%w: %w", ErrMachineTokenInvalid, err)
	}
	claims, err := provider.Decide(identity.Trade{TokenType: tokenType, Subject: token, Context: ctx, Token: raw})
	if err != nil {
		return exchange.Claims{}, fmt.Errorf("%w: %w", ErrMachineRefused, err)
	}
	return claims, nil
}

// numericDate reads the NumericDate claim name of token, as a claim map decoded from JSON holds
// it, and false for a claim that is absent or no number.
func numericDate(token map[string]any, name string) (time.Time, bool) {
	switch value := token[name].(type) {
	case float64:
		return time.Unix(int64(value), 0), true
	case int64:
		return time.Unix(value, 0), true
	case json.Number:
		seconds, err := value.Int64()
		return time.Unix(seconds, 0), err == nil
	}
	return time.Time{}, false
}

// PaneRegistrar reports whether BROKER_PANE_REGISTRARS (ExchangeConfig.PaneRegistrars) lists the
// machine identity whose principal is principal, spelled by its own kind's provider as the
// exchange's decision spells it.
func (p *Provider) PaneRegistrar(principal string) bool {
	for _, account := range p.exchange.PaneRegistrars {
		if provider, known := p.exchange.Registry.Provider(account.Kind); known && provider.Principal(account.Address) == principal {
			return true
		}
	}
	return false
}

// RegisterPaneSession records that the panes of the machine identity machine, a principal
// VerifyMachineToken answered, proving the key whose thumbprint is jkt may trade that identity
// under session, as the machine's write of generation (oauthstore.Store.RegisterPaneSession). A
// machine BROKER_PANE_REGISTRARS does not list is refused ErrPaneRegistrarNotListed, and a session
// name no trade could name, or a Legion daemon's, or a person's pod's, exchange.ErrSessionInvalid,
// in the words the pod-session registration refuses it in. A name bound to another machine is the
// store's *oauthstore.PaneSessionHeldError.
func (p *Provider) RegisterPaneSession(ctx context.Context, machine, session, jkt string, generation int64) (oauthstore.PaneSessionRegistration, error) {
	if !p.PaneRegistrar(machine) {
		return oauthstore.PaneSessionRegistration{}, fmt.Errorf("%w: %s is not listed to register pane sessions (BROKER_PANE_REGISTRARS)", ErrPaneRegistrarNotListed, machine)
	}
	switch {
	case !exchange.ValidSession(session):
		return oauthstore.PaneSessionRegistration{}, fmt.Errorf("%w: the registration of %s names a session of %d bytes; %s", exchange.ErrSessionInvalid, machine, len(session), exchange.SessionRule)
	case exchange.DaemonNamed(session):
		return oauthstore.PaneSessionRegistration{}, fmt.Errorf("%w: the registration of %s names a session %s", exchange.ErrSessionInvalid, machine, exchange.DaemonSessionRule)
	case exchange.PersonPodNamed(session):
		return oauthstore.PaneSessionRegistration{}, fmt.Errorf("%w: the registration of %s names a session %s", exchange.ErrSessionInvalid, machine, exchange.PersonPodSessionRule)
	}
	return p.store.RegisterPaneSession(ctx, machine, session, jkt, generation)
}

// ReleasePaneSession marks released the machine identity machine's live registration of session
// at a generation at most generation, and answers 1 when such a registration is released after the
// call and 0 otherwise (oauthstore.Store.ReleasePaneSession). From its commit the exchange admits
// no pane's trade under it. BROKER_PANE_REGISTRARS is not asked: a release admits nothing, so a
// machine taken off the list still releases what it registered.
func (p *Provider) ReleasePaneSession(ctx context.Context, machine, session string, generation int64) (int, error) {
	return p.store.ReleasePaneSession(ctx, machine, session, generation)
}

// paneSession answers the claims of a pane's trade, trade, whose decision provider refused
// because it names a session other than the one the identity's entry fixes
// (exchange.ErrSessionMismatch), and true when a registration admits it: the decision of the same
// trade naming no session, the identity's own, whose principal names a live, unreleased pane
// registration of trade's session bound to presented, the thumbprint of the key the trade's DPoP
// proof presented (oauthstore.Store.PaneSessionRegistered). Such claims are a sandbox session's:
// the session the trade names, held under the identity's principal, the entry's person or service,
// scope and projects, and never LegionStatus or IssueCreate, which only the identity's own session
// carries, nor an Instance, which only a pod's registration reads. Every other trade answers
// false, and decide refuses it with the refusal provider answered, so a trade naming a session no
// registration names, or proved with another key, is refused exactly as it was before pane
// registrations existed. A trade proved with a key other than the registration's logs a WARN
// line naming the principal, the session and both thumbprints, since that refusal is the one the
// key exists to make. The error is the store's, a server error.
func (p *Provider) paneSession(ctx context.Context, provider identity.Provider, trade identity.Trade, presented string) (exchange.Claims, bool, error) {
	if presented == "" || !exchange.ValidSession(trade.Session) || exchange.DaemonNamed(trade.Session) {
		return exchange.Claims{}, false, nil
	}
	own := trade
	own.Session = ""
	claims, err := provider.Decide(own)
	if err != nil {
		return exchange.Claims{}, false, nil
	}
	bound, err := p.store.PaneSessionRegistered(ctx, claims.Principal, trade.Session)
	switch {
	case err != nil:
		return exchange.Claims{}, false, err
	case bound == "":
		return exchange.Claims{}, false, nil
	case bound != presented:
		slog.Warn("broker: the token exchange refused a pane's trade proved with a key other than the one its registration is bound to",
			"principal", claims.Principal, "session", trade.Session, "bound_thumbprint", bound, "presented_thumbprint", presented)
		return exchange.Claims{}, false, nil
	}
	claims.Session = trade.Session
	claims.LegionStatus, claims.IssueCreate, claims.Instance = false, false, ""
	return claims, true, nil
}
