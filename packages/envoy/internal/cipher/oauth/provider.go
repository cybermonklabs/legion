// Package oauth is the broker's OAuth 2.0 provider (authelia.com/provider/oauth2) for a machine
// login: a device authorization grant (RFC 8628) whose tokens are DPoP-bound (RFC 9449) to the
// machine's key, with rotating refresh tokens. A machine asks for a device code and the user code
// a person types into Dispatch, Dispatch's approval calls ApproveDevice, and the machine polls the
// token endpoint for its token pair, then refreshes it. Its storage is oauthstore.
//
// The same token endpoint runs the RFC 8693 token exchange: a pod, a continuous-integration
// workflow run or a dev box session presents the identity its platform already gave it and is
// answered a short-lived Dispatch access token, bound to its own key, saying which session is
// writing, which person it acts for and which project it names. Those tokens stay opaque, so
// Dispatch reads one back through IntrospectAs, the RFC 7662 answer.
package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/compose"
	"authelia.com/provider/oauth2/handler/rfc9449"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

// Config is what the provider is built with.
type Config struct {
	// DeviceLifetime is how long a device code and its user code wait for a person's decision.
	DeviceLifetime time.Duration
	// RefreshLifetime is how long a refresh token lasts; each rotation issues one with a fresh
	// lifetime, so a login lasts as long as it keeps refreshing within it.
	RefreshLifetime time.Duration
	// AccessLifetime is how long an issued access token lasts, a machine login's and an
	// exchanged one's alike. A caller renews within it rather than holding one token for a whole
	// run, so the setting is what lets a deployment trade how often a caller renews against how
	// long a revoked credential's last token stays spendable.
	AccessLifetime time.Duration
	// IntrospectionNow is the clock used only to calculate an answer's valid_for after its
	// checks. Nil uses time.Now. A test sets it to model a broker clock ahead of the holder.
	// The OAuth library's token-expiry checks still use the real clock.
	IntrospectionNow func() time.Time
	// VerificationURL is the page a person types the user code into. Empty is a broker that
	// serves no device grant at all (BROKER_MACHINE_LOGIN_URL unset, which is allowed): New then
	// composes none of the RFC 8628 factories, DeviceGrant answers false, the token endpoint
	// answers unsupported_grant_type for a device code, and the broker mounts no device
	// authorization route and names no device code in its metadata document.
	VerificationURL string
	// ProofSkew is BROKER_PROOF_SKEW_SECONDS: a DPoP proof is accepted while the broker's clock is
	// within this of its iat, as every other broker proof is (proof.Verifier.Skew), give or take
	// the one second the library's proof lifespan adds after it.
	ProofSkew time.Duration
	// Exchange is what the RFC 8693 token exchange decides and verifies with: the listed
	// identities, and the issuers whose tokens it accepts as a subject token.
	Exchange ExchangeConfig
	// Airlock is what a result entry's run is handed beside its placeholder (AirlockSettings), nil
	// for a broker whose proxy binds no DISPATCH_RESULTS_TOKEN: such a broker answers no run a
	// placeholder, and config.Load refuses a start that lists a result entry without one.
	Airlock *AirlockSettings
	// Approve is the approve capability a person's sign-in is traded for (ApproveSettings), nil for
	// a broker that serves none: such a broker refuses every approve trade that asks for a
	// placeholder.
	Approve *ApproveSettings
	// DispatchSignIn is BROKER_DISPATCH_SIGNIN: whether this provider serves a Dispatch sign-in,
	// a device login whose scope is oauthwire.ScopeDispatch. It needs the device grant
	// (VerificationURL), and New refuses it without one. Off, every step of a sign-in is refused
	// DispatchSignInOff, and the metadata's scopes_supported names no ScopeDispatch (DeviceScopes).
	DispatchSignIn bool
}

// Provider runs the machine login's device authorization and token endpoints, and the token
// exchange that mints a Dispatch access token from a caller's platform identity.
type Provider struct {
	oauth    oauth2.Provider
	store    *oauthstore.Store
	strategy *codeStrategy
	// exchange is Config.Exchange, which the exchange's own step decides by.
	exchange ExchangeConfig
	// airlock is Config.Airlock and approve Config.Approve, and accessLifetime
	// Config.AccessLifetime, which a result grant's and an approve grant's lifetimes are bounded by
	// (resultGrantLifetime, approveGrantLifetime).
	airlock        *AirlockSettings
	approve        *ApproveSettings
	accessLifetime time.Duration
	// introspectionNow is Config.IntrospectionNow, nil for the real clock.
	introspectionNow func() time.Time
	// verificationURL is Config.VerificationURL, and "" when it named no page, so the RFC 8628
	// factories are not composed: what the broker mounts its device authorization route on, what
	// its metadata document says, and the page a device authorization on the broker's own address
	// sends a person to.
	verificationURL string
	// dispatchSignIn is Config.DispatchSignIn (ServesDispatchSignIn).
	dispatchSignIn bool
	// grantTypes is every grant type composed below, subjectTokenTypes every token type the
	// exchange registered as a subject token, and dpopAlgorithms every algorithm a DPoP proof
	// may be signed with. All three are read where the provider is composed, so the metadata
	// document cannot name a grant, a token type or an algorithm this provider does not serve.
	grantTypes        []string
	subjectTokenTypes []string
	dpopAlgorithms    []string
	// reservations are the session names the exchange's entries fix, each mapped to the
	// principal it belongs to, which reserveSessions holds before this provider's first exchange.
	reservations map[string]string
	// holderProofs checks a read trade's DPoP-Holder proof (oauthwire.HeaderDPoPHolder) with the
	// library's own DPoP strategy on the provider's configuration and store: the DPoP skew and
	// lifespan the token endpoint's own proof check uses, and the same replay table
	// (oauth_dpop_proofs). holderNonce is whether that configuration asks a proof for the
	// server's nonce.
	holderProofs *rfc9449.DefaultStrategy
	holderNonce  bool
	// reserved says reserveSessions has held them; reserving serializes the first exchanges
	// while it does.
	reserved  atomic.Bool
	reserving sync.Mutex
}

// DeviceGrant reports whether this provider serves the device authorization grant (RFC 8628),
// which it does only when it was built with a verification URL. The broker mounts POST
// /v1/oauth/device_authorization only when it does.
func (p *Provider) DeviceGrant() bool { return p.verificationURL != "" }

// ServesDispatchSignIn reports whether this provider serves a Dispatch sign-in
// (oauthwire.ScopeDispatch): it was built with Config.DispatchSignIn, which New allows only beside
// the device grant. Every step of a sign-in on a provider that does not answers DispatchSignInOff.
func (p *Provider) ServesDispatchSignIn() bool { return p.dispatchSignIn }

// DeviceScopes is every scope a device login may ask this provider for, as the broker's metadata
// names them in scopes_supported: oauthwire.Scope, and oauthwire.ScopeDispatch beside it while the
// provider serves a Dispatch sign-in. A provider that serves no device grant answers nil.
func (p *Provider) DeviceScopes() []string {
	switch {
	case !p.DeviceGrant():
		return nil
	case p.dispatchSignIn:
		return []string{oauthwire.Scope, oauthwire.ScopeDispatch}
	}
	return []string{oauthwire.Scope}
}

// VerificationURL is the page this provider was built to send a person to (Config.VerificationURL),
// "" for one that serves no device grant: the verification_uri a device authorization on the
// broker's own address answers (DeviceAuthorize).
func (p *Provider) VerificationURL() string { return p.verificationURL }

// GrantTypes is every grant type this provider serves, as RFC 8414's grant_types_supported
// lists them, read off the factories New composed.
func (p *Provider) GrantTypes() []string { return slices.Clone(p.grantTypes) }

// SubjectTokenTypes is every token type this provider's RFC 8693 exchange takes as a subject
// token, sorted: the types it registered, less the machine's actor token type, which is an actor
// token and no subject. An issuer the broker was not told about registers no type, so this is
// what this deployment accepts rather than what the broker could accept.
func (p *Provider) SubjectTokenTypes() []string { return slices.Clone(p.subjectTokenTypes) }

// DPoPSigningAlgorithms is every algorithm a DPoP proof presented to this provider may be signed
// with (RFC 9449's dpop_signing_alg_values_supported), ES256 alone (dpopAlgorithm), read from the
// composed configuration, so a client told one of these is told what the proof check will
// actually take.
func (p *Provider) DPoPSigningAlgorithms() []string { return slices.Clone(p.dpopAlgorithms) }

// dpopAlgorithm is the one algorithm a DPoP proof, and a DPoP-Holder proof (holderKey), may be
// signed with: ES256, which both Cipher clients sign with alone, and the one the broker's reread
// of a trade's proof verifies (proofKey, jws.Verify). The library takes every asymmetric algorithm
// unless told otherwise, so a proof of another one would pass its check and then fail that reread,
// a server error; held to this one, the library refuses it 400 invalid_dpop_proof.
const dpopAlgorithm = "ES256"

// ErrLoginEnded is the TokenHooks.Before error (wrapped or not) that refuses a token request
// invalid_grant: the machine login has ended, so its client stops using it. Any other Before error
// is a 500 server_error, which a client retries.
var ErrLoginEnded = errors.New("the machine login has ended")

// ErrMachineKeyTaken is the ExchangeConfig.MachineCredentials error (wrapped or not) that
// refuses a machine's exchange invalid_grant: another live machine login already holds the key
// the request's DPoP proof presented, and a launcher credential's key is one credential's.
// Any other error from it is a 500 server_error.
var ErrMachineKeyTaken = errors.New("another live machine login holds this key")

// ErrMachineKeyBindsReadToken is the ExchangeConfig.MachineCredentials error (wrapped or not)
// that refuses a trade invalid_grant because a live read token is bound to the key the request's
// DPoP proof presented, and a read token's key signs no launcher proof
// (enroll.ErrKeyBindsReadToken). Its hint names the read token and the cure, a new key.
var ErrMachineKeyBindsReadToken = errors.New("a live read token is bound to this key")

// ErrSignInRevoked, ErrSignInMachineChanged, ErrSignInSubjectChanged and ErrSignInSubjectReplaced
// are the ExchangeConfig.PersonSignIns errors (wrapped or not) that refuse a person's trade
// invalid_grant: that person has revoked the sign-in this box key belongs to; the sign-in this box
// key belongs to was made on another machine, or by another account than the one the person's
// token names, and either way the box signs in again with a key of its own; or the account the
// person's token names no longer holds the person's address, which another account holds now.
// Except for ErrApproveNeedsNewSignIn, any other error from it is a 500 server_error.
var (
	ErrSignInRevoked         = errors.New("the person has revoked this machine's sign-in")
	ErrSignInMachineChanged  = errors.New("this sign-in was made on another machine")
	ErrSignInSubjectChanged  = errors.New("this sign-in was made by another account")
	ErrSignInSubjectReplaced = errors.New("another account holds this person's address now")
)

// ErrApproveNeedsNewSignIn refuses a trade that asks for approve on a sign-in made without it.
var ErrApproveNeedsNewSignIn = errors.New("this sign-in never opened an approve request")

// TokenHooks are the broker's own steps around a token request the library has validated.
type TokenHooks struct {
	// Before runs before either grant issues anything, with the grant type and the login's session
	// extra; ErrLoginEnded refuses the request invalid_grant, a *Refusal is answered as that
	// refusal (WriteRefusal), and any other error answers server_error.
	Before func(ctx context.Context, grant oauth2.GrantType, extra map[string]any) error
	// After runs once tokens are issued, with the grant type and the session extra; its map is
	// merged into the token response.
	After func(ctx context.Context, grant oauth2.GrantType, extra map[string]any) (map[string]any, error)
	// Trade runs on the RFC 8693 trade of one of the broker's own access tokens, once the library
	// has validated the request and before the exchange decides anything, with the subject token's
	// claims as the library read them from the stored token: its sub, its client_id and its
	// session extra. A *Refusal is answered as that refusal, and any other error answers
	// server_error. Nil runs nothing: the broker's own address trades every token the exchange
	// policy takes, and only its edge holds a trade to more (api.RegisterEdge).
	Trade func(ctx context.Context, subjectToken map[string]any) error
}

// Refusal is an error the broker answers as
// {"error": "invalid_request", "error_description": "<Code>: <Message>", "code": "<Code>"} with
// Status, and with Retry-After when RetryAfter (seconds) is set: an onRequest error of the device
// authorization endpoint, and a TokenHooks.Before or TokenHooks.Trade error of the token
// endpoint. Any other error of those is a 500 server_error. OAuthError names another of RFC
// 6749's error codes in place of invalid_request, for a refusal a client's OAuth library must
// read as that one: the broker's edge answers a grant it does not take unsupported_grant_type,
// and a refresh of a login it does not serve invalid_grant.
type Refusal struct {
	Status     int
	OAuthError string
	Code       string
	Message    string
	RetryAfter int
}

func (r *Refusal) Error() string { return r.Code + ": " + r.Message }

// DispatchSignInOff is the one refusal of every step of a Dispatch sign-in (oauthwire.ScopeDispatch)
// on a broker that serves none (Config.DispatchSignIn off): its device request, its device code
// grant and its refresh, its trade, and, as a 400 of the broker's own API with the same code and
// words, its approval (machine.Service.ApplyDecision). So turning BROKER_DISPATCH_SIGNIN off ends
// what every sign-in may do until it is turned on again, and a sign-in approved on a replica that
// still had it on reads nothing through one that does not.
func DispatchSignInOff() *Refusal {
	return &Refusal{Status: http.StatusBadRequest, OAuthError: "invalid_scope", Code: "DISPATCH_SIGNIN_OFF",
		Message: "this broker serves no Dispatch sign-in: BROKER_DISPATCH_SIGNIN is off"}
}

// New builds the provider on store: the device grant, the refresh grant, the RFC 8693 token
// exchange, token revocation, introspection and DPoP, with every token bound to the key the
// request's proof names. It is the exchange's wiring too, so it sets the decision the store's
// GetSubjectForTokenExchange calls (Store.ExchangeSubject): the store holds no policy of its
// own, and the grant is composed here whether or not any issuer is.
//
// The device grant is the one part a deployment may leave out: Config.VerificationURL is the
// page a person types the user code into, and with no page there is nowhere to send them, so a
// provider built without one composes none of the RFC 8628 factories. An empty URL is therefore
// accepted; any other URL that does not parse is still refused, since a page nobody can reach is
// worse than no page at all.
func New(c Config, store *oauthstore.Store) (*Provider, error) {
	deviceGrant := c.VerificationURL != ""
	if deviceGrant {
		if _, err := url.ParseRequestURI(c.VerificationURL); err != nil {
			return nil, fmt.Errorf("oauth: verification URL: %w", err)
		}
	}
	if c.DispatchSignIn && !deviceGrant {
		return nil, errors.New("oauth: a Dispatch sign-in is a device login, so a provider that serves one needs the device grant's verification URL")
	}
	if c.DeviceLifetime <= 0 || c.RefreshLifetime <= 0 || c.AccessLifetime <= 0 {
		return nil, fmt.Errorf("oauth: the device lifetime (%v), refresh lifetime (%v) and access lifetime (%v) must all be positive", c.DeviceLifetime, c.RefreshLifetime, c.AccessLifetime)
	}
	if c.ProofSkew <= 0 {
		return nil, fmt.Errorf("oauth: the proof skew (%v) must be positive", c.ProofSkew)
	}
	// A deployment that has listed no identity and trusts no issuer gets the empty registry
	// rather than a nil one, so the exchange composes and refuses every caller by name instead of
	// faulting on a map nobody built.
	if c.Exchange.Registry == nil {
		registry, err := identity.NewRegistry(nil, nil)
		if err != nil {
			return nil, fmt.Errorf("oauth: the empty identity registry: %w", err)
		}
		c.Exchange.Registry = registry
	}
	if err := c.Exchange.validate(); err != nil {
		return nil, err
	}
	cfg := &oauth2.Config{
		RFC8628CodeLifespan:         c.DeviceLifetime,
		RFC8628TokenPollingInterval: 5 * time.Second,
		RFC8628UserVerificationURL:  c.VerificationURL,
		AccessTokenLifespan:         c.AccessLifetime,
		RefreshTokenLifespan:        c.RefreshLifetime,
		RefreshTokenScopes:          []string{},
		// A revocation ends the token it was handed and no other (handler/oauth2/revocation.go).
		// The library's default is to end a request's refresh tokens as well as its access
		// tokens, whichever kind was presented, and the broker's own RevokeRefreshToken ends more
		// than tokens: it ends the launcher credential the refresh family names, as its answer to
		// a reused refresh token (oauthstore.Store.Reused). Revoking one of a dev box session's
		// access tokens would then end that machine's whole login, its sessions and its grants,
		// recorded against the reuse actor, which is not what ending one token asks for. RFC 7009
		// Section 2.1 makes revoking the refresh token beside an access token a MAY, so the
		// narrow reading is the conformant one; presenting the refresh token itself still ends
		// the family, which is what a caller asking for that presents.
		RevokeRefreshTokensExplicit: true,
		DPoPEnabled:                 true,
		DPoPEnforce:                 true,
		// The library accepts a proof from DPoPClockSkew before its iat until DPoPProofLifespan
		// plus DPoPClockSkew after it; a lifespan of one second (zero is its 10 s default) keeps
		// that window the broker's own.
		DPoPClockSkew:             c.ProofSkew,
		DPoPProofLifespan:         time.Second,
		DPoPAllowedJWSAlgorithms:  []string{dpopAlgorithm},
		RFC8693TokenTypes:         c.Exchange.tokenTypes(context.Background()),
		DefaultRequestedTokenType: tokenTypeAccessToken,
	}
	cfg.ClientAuthenticationStrategy = newExchangeClientAuth(store, cfg)
	strategy := &codeStrategy{HMACCoreStrategy: compose.NewOAuth2HMACStrategy(&issuerConfig{cfg}), store: store}
	// The RFC 8628 factories are composed only for a broker that serves the device grant, each
	// in the place the full list had it, so every other handler is composed in the order it was.
	//
	// The RFC 8693 factories run in the order compose/compose_rfc8693.go states: the grant
	// handler first, so the 'act' claim is on the session before a token-type handler issues
	// anything, and the actor-token validation last, so the token-type handlers have put an actor
	// token on the session for it to read. The ID token type is left out: this provider issues no
	// ID tokens, and that factory asserts the composed strategy to an issuing interface
	// codeStrategy has no reason to answer.
	var factories []compose.Factory
	grantTypes := []string{string(oauth2.GrantTypeRefreshToken), string(oauth2.GrantTypeTokenExchange)}
	if deviceGrant {
		factories = append(factories, compose.RFC8628DeviceAuthorizeFactory, compose.RFC8628UserAuthorizeFactory,
			compose.RFC8628DeviceAuthorizeTokenFactory)
		grantTypes = append([]string{string(oauth2.GrantTypeDeviceCode)}, grantTypes...)
	}
	factories = append(factories, compose.OAuth2RefreshTokenGrantFactory,
		compose.OAuth2TokenRevocationFactory, compose.OAuth2TokenIntrospectionFactory)
	if deviceGrant {
		factories = append(factories, compose.DPoPDeviceAuthorizeFactory)
	}
	factories = append(factories, compose.DPoPTokenFactory,
		compose.RFC8693TokenExchangeGrantFactory, exchangeAccessTokenTypeFactory,
		compose.RFC8693RefreshTokenTypeFactory, c.Exchange.customJWTTypeFactory,
		c.Exchange.registeredSessionTypeFactory, compose.RFC8693ActorTokenValidationFactory)
	provider := compose.Compose(cfg, store, strategy, factories...)
	reservations := map[string]string{}
	for _, reservation := range c.Exchange.Registry.Policy().Reservations() {
		reservations[reservation.Session] = reservation.Principal
	}
	p := &Provider{
		oauth: provider, store: store, strategy: strategy, exchange: c.Exchange,
		airlock: c.Airlock, approve: c.Approve, accessLifetime: c.AccessLifetime,
		introspectionNow: c.IntrospectionNow,
		verificationURL:  c.VerificationURL, dispatchSignIn: c.DispatchSignIn, grantTypes: grantTypes,
		subjectTokenTypes: subjectTokenTypes(cfg.RFC8693TokenTypes, c.Exchange.Registry),
		// Read from the configuration the provider was composed with rather than written down
		// again here, so the document names what the proof check will take. The library's own
		// configuration ignores the context this lookup takes.
		dpopAlgorithms: cfg.GetDPoPAllowedJWSAlgorithms(context.Background()),
		reservations:   reservations,
		holderProofs:   rfc9449.NewDefaultStrategy(cfg, store),
		holderNonce:    cfg.GetDPoPNonceRequired(context.Background()),
	}
	// A provider built with no store serves no request at all and is only ever inspected, as the
	// broker's route wiring test inspects it, so there is nothing there to give the decision, the
	// token types or the fixed names to.
	if store != nil {
		// The library asks for the subject only of the JWT subject types, whose tokens carry no
		// claims of the broker's own; exchangeGrant decides the machine access-token type itself.
		store.ExchangeSubject = func(ctx context.Context, request oauth2.Requester, subjectToken map[string]any) (string, error) {
			return p.decide(ctx, request, subjectToken, oauthwire.Claims{})
		}
		// The exchange client may present every type a provider registers, configured or not,
		// as the client always listed every kind the broker knows.
		store.ExchangeTypes(c.Exchange.Registry.TokenTypeNames())
		// The one derivation of the names the configuration fixes: the provider's fixed claim and
		// ReserveSessions read reservations, and the store's BindSession reads the same map to
		// refuse a pair any of those names, by an exchange's claim or an enrollment's.
		store.Reserved = reservations
	}
	return p, nil
}

// DeviceAuthorize is the device authorization endpoint. It validates the request, mints and stores
// the device code and user code, and hands onRequest the request's form and user code, all in one
// transaction (onRequest's ctx carries it: oauthstore.TxFrom), which commits only when onRequest
// succeeds. The answer's verification_uri is verificationURI, the page of the listener the request
// reached: VerificationURL on the broker's own address, and BROKER_EDGE_MACHINE_LOGIN_URL at its
// edge, since a person a machine reaches through the edge decides on a page they can reach. It
// omits verification_uri_complete: a person always types the code. It pins the issuer ring first
// (pinIssuer): an unreadable ring is answered 503 temporarily_unavailable, and a device code the
// generation fence refuses is answered 500 server_error with nothing stored (issuerRefusal).
func (p *Provider) DeviceAuthorize(w http.ResponseWriter, r *http.Request, verificationURI string, onRequest func(ctx context.Context, form url.Values, userCode string) error) {
	ctx, err := p.pinIssuer(r.Context())
	if err != nil {
		p.writeError(r.Context(), w, nil, err)
		return
	}
	r = r.WithContext(ctx)
	request, err := p.oauth.NewRFC862DeviceAuthorizeRequest(ctx, r)
	if err != nil {
		p.writeError(ctx, w, nil, err)
		return
	}
	txCtx, err := p.store.BeginTX(ctx)
	if err != nil {
		p.writeError(ctx, w, nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	committed := false
	defer func() {
		if !committed {
			_ = p.store.Rollback(txCtx)
		}
	}()
	resp, err := p.oauth.NewRFC862DeviceAuthorizeResponse(txCtx, request, &oauth2.DefaultSession{})
	if err != nil {
		p.writeError(ctx, w, nil, err)
		return
	}
	if err := onRequest(txCtx, request.GetRequestForm(), resp.GetUserCode()); err != nil {
		var refusal *Refusal
		if errors.As(err, &refusal) {
			WriteRefusal(w, refusal)
			return
		}
		p.writeError(ctx, w, nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	if err := p.store.Commit(txCtx); err != nil {
		p.writeError(ctx, w, nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	committed = true
	body := resp.ToMap()
	body["verification_uri"] = verificationURI
	delete(body, "verification_uri_complete")
	writeOAuthJSON(w, http.StatusOK, body)
}

// requestedDeviceScope reports the one device scope a stored authorization requested, read as
// the device route read it when the login was opened (oauthwire.DeviceScope), so a decision
// grants the scope its request actually named.
func requestedDeviceScope(request oauth2.DeviceAuthorizeRequester) (string, error) {
	scope, ok := oauthwire.DeviceScope(strings.Join(request.GetRequestedScopes(), " "))
	if !ok {
		return "", fmt.Errorf("device authorization has neither exactly %q nor exactly %q", oauthwire.Scope, oauthwire.ScopeDispatch)
	}
	return scope, nil
}

// ApproveDevice records a person's decision on the device login userCode names (as typed:
// NormalizeUserCode applies), in the transaction ctx carries when it carries one. An approval
// grants the requested device scope and gives the login's session claims, written through the one
// writer (oauthwire.Claims.WriteExtra), whose Operator is its subject and which every token the
// login is issued carries. A code no device login waits on (none was issued, or its machine
// already holds its tokens) is oauth2.ErrNotFound; one already decided or expired is
// oauth2.ErrInvalidGrant.
//
// It pins the issuer ring first, and answers an unreadable ring as
// *oauthstore.IssuerUnavailableError before any lookup. The typed code is matched under every key
// of the ring at once (oauthstore.Store.MatchUserCodeSignature), so a code issued under a key that
// a rotation has since replaced is still found. That one match is what both lookups read: the
// preliminary one here and the library's user authorization after it
// (codeStrategy.RFC8628UserCodeSignature). A code that matches two live authorizations approves
// neither. The matched key does not sign the login's tokens: the token request that redeems the
// code pins its own signer.
func (p *Provider) ApproveDevice(ctx context.Context, userCode string, approved bool, claims oauthwire.Claims) error {
	ctx, err := p.pinIssuer(ctx)
	if err != nil {
		return err
	}
	code := NormalizeUserCode(userCode)
	signatures, err := p.strategy.userCodeSignatures(ctx, code)
	if err != nil {
		return err
	}
	// The library answers an unknown code as it answers a decided one (invalid_grant); this
	// lookup tells the two apart, answering a code no row holds oauth2.ErrNotFound.
	signature, err := p.store.MatchUserCodeSignature(ctx, signatures)
	if err != nil {
		return err
	}
	ctx = context.WithValue(ctx, userCodeMatchKey{}, userCodeMatch{code: code, signature: signature})
	if _, err := p.store.GetDeviceCodeSessionByUserCode(ctx, signature, nil); err != nil {
		return err
	}
	form := url.Values{"user_code": {code}}
	r, err := http.NewRequestWithContext(ctx, http.MethodPost, "/", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request, err := p.oauth.NewRFC8628UserAuthorizeRequest(ctx, r)
	if err != nil {
		return err
	}
	scope, err := requestedDeviceScope(request)
	if err != nil {
		return err
	}
	status := oauth2.DeviceAuthorizeStatusDenied
	if approved {
		status = oauth2.DeviceAuthorizeStatusApproved
		request.GrantScope(scope)
	}
	request.SetStatus(status)
	session := &oauth2.DefaultSession{Subject: claims.Operator, Extra: claims.Extra()}
	// The decision's session replaces the stored one, so it keeps the stored codes' expiry.
	if stored, ok := request.GetSession().(*oauth2.DefaultSession); ok {
		session.ExpiresAt = maps.Clone(stored.ExpiresAt)
	}
	_, err = p.oauth.NewRFC8628UserAuthorizeResponse(ctx, request, session)
	return err
}

// Token is the token endpoint: the device code grant, the refresh grant and the RFC 8693 token
// exchange, each with a DPoP proof from the key the grant is bound to. An exchange is answered by
// exchange, which runs only hooks.Trade, on the trade of one of the broker's own access tokens:
// Before and After are the machine login's own steps, and an exchanged token follows no login.
// Either login grant runs hooks.Before first (ErrLoginEnded refuses it invalid_grant, a *Refusal
// is answered as that refusal, any other error is server_error); every issued pair
// runs hooks.After, whose fields the answer carries. The hooks and the issued tokens share one
// transaction (their ctx carries it: oauthstore.TxFrom), committed only once the answer is built,
// so a row Before locks stays locked until the new tokens are stored. Validating the request stays
// outside it: a reused refresh token's family revocation commits on its own though the request is
// refused.
//
// The device code grant asks the hold gate about the login's operator before the transaction
// begins (heldRefusal), and refuses a held person's grant once hooks.Before has found the login
// live, so a revoked login gets its own refusal first; the transaction rolls back, issuing
// nothing and leaving the device code to be redeemed once the hold ends. The refresh grant asks
// nothing: a machine login refreshes while Dispatch holds its person, so a hold lapses no login.
//
// Every grant pins the issuer ring before the library reads the request (pinIssuer), so an
// unreadable ring is answered 503 temporarily_unavailable and never as an invalid grant, and a
// pair the generation fence refuses is answered 500 server_error with the transaction, a refresh
// token's rotation included, rolled back (issuerRefusal). The request's DPoP proof is spent by
// then, and the provider does not retry it.
func (p *Provider) Token(w http.ResponseWriter, r *http.Request, hooks TokenHooks) {
	ctx, err := p.pinIssuer(r.Context())
	if err != nil {
		p.writeError(r.Context(), w, nil, err)
		return
	}
	r = r.WithContext(ctx)
	// Read before the library does, because the two kinds of request need different sessions and
	// the exchange needs its whole request in one transaction; a body the library cannot parse
	// is left for it to refuse in its own words.
	if err := r.ParseForm(); err == nil && r.PostForm.Get("grant_type") == string(oauth2.GrantTypeTokenExchange) {
		p.exchangeGrant(w, r, hooks.Trade)
		return
	}
	request, err := p.oauth.NewAccessRequest(ctx, r, &oauth2.DefaultSession{})
	noteClient(ctx, request)
	if err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	grant := oauth2.GrantType(request.GetGrantTypes()[0])
	var extra map[string]any
	if session, ok := request.GetSession().(*oauth2.DefaultSession); ok {
		extra = session.Extra
	}
	var held error
	if grant == oauth2.GrantTypeDeviceCode {
		// The login's operator (oauthwire.Claims.Operator), whom the device code grant asks the
		// hold of. ReadClaims answers every claim that reads beside any *oauthwire.ClaimsError,
		// so a malformed claim is left for hooks.Before to refuse on its own terms (the edge
		// hook's EDGE_WORKSPACE_LOGIN for a malformed operator, and the machine hook's
		// ErrLoginEnded for a malformed credential_id) rather than turned into server_error here.
		login, err := oauthwire.ReadClaims(extra)
		var malformed *oauthwire.ClaimsError
		if err != nil && !errors.As(err, &malformed) {
			p.writeError(ctx, w, request, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
			return
		}
		held = p.heldRefusal(ctx, login.Operator)
	}
	txCtx, err := p.store.BeginTX(ctx)
	if err != nil {
		p.writeError(ctx, w, request, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	committed := false
	defer func() {
		if !committed {
			_ = p.store.Rollback(txCtx)
		}
	}()
	if err := hooks.Before(txCtx, grant, extra); err != nil {
		var refused *Refusal
		if errors.As(err, &refused) {
			WriteRefusal(w, refused)
			return
		}
		if errors.Is(err, ErrLoginEnded) {
			p.writeError(ctx, w, request, refusedGrant(causeMachineLoginEnded, oauth2.ErrInvalidGrant.WithHint("The machine login has ended.").WithWrap(err).WithDebugError(err)))
			return
		}
		p.writeError(ctx, w, request, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	if held != nil {
		p.writeError(ctx, w, request, held)
		return
	}
	resp, err := p.oauth.NewAccessResponse(txCtx, request)
	if err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	fields, err := hooks.After(txCtx, grant, extra)
	if err != nil {
		p.writeError(ctx, w, request, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	if err := p.store.Commit(txCtx); err != nil {
		p.writeError(ctx, w, request, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	committed = true
	for k, v := range fields {
		resp.SetExtra(k, v)
	}
	p.oauth.WriteAccessResponse(ctx, w, request, resp)
}

// Revoke is the RFC 7009 revocation endpoint: it ends one of the tokens this broker issued, an
// exchanged access token included, which is the only way such a token stops being honoured
// before its own expiry. From the moment this commits, introspection answers active false for
// it.
//
// The library authenticates the client, looks the token up as a refresh token and then as an
// access token, refuses a token issued to another client than the one named
// (ErrUnauthorizedClient), and ends what it found. The whole of that runs in one transaction
// (oauthstore.TxFrom carries it) because the store's RevokeRefreshToken writes only through the
// transaction it is handed and fails outside one, and because a revocation that ended a family's
// refresh tokens and then failed to end its access tokens would leave a token live that the
// caller was told was gone.
//
// The answer is RFC 7009 Section 2.2's: 200 for a token this broker revoked and 200 for a token
// it has never heard of, since the client can do nothing with the difference and the request's
// purpose — that the token not work — holds either way. A token it cannot read for a storage
// failure is the library's 500, not a false 200. The ring is pinned first, as every entry pins it,
// and an unreadable one is answered 503 temporarily_unavailable before the library reads the
// token (writeRevocationError).
func (p *Provider) Revoke(w http.ResponseWriter, r *http.Request) {
	ctx, err := p.pinIssuer(r.Context())
	if err != nil {
		p.writeRevocationError(r.Context(), w, err)
		return
	}
	r = r.WithContext(ctx)
	txCtx, err := p.store.BeginTX(ctx)
	if err != nil {
		p.writeRevocationError(ctx, w, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	committed := false
	defer func() {
		if !committed {
			_ = p.store.Rollback(txCtx)
		}
	}()
	if err := p.oauth.NewRevocationRequest(txCtx, r); err != nil {
		p.writeRevocationError(ctx, w, err)
		return
	}
	if err := p.store.Commit(txCtx); err != nil {
		p.writeRevocationError(ctx, w, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	committed = true
	p.oauth.WriteRevocationResponse(ctx, w, nil)
}

// writeRevocationError answers err as RFC 7009's refusal, logging a server error's cause as
// writeError does: the library's own answer carries no body for a 500, so the log is the only
// record of what the broker failed at. A server error of a revocation whose caller went away
// (context.Canceled) is that leaving and no failure of the broker or its store, as for
// writeError: it is answered as the library answers it, writes no line and is counted cancelled
// (answer.Recorder.NoteCallerEnded). One that passed the request bound (context.DeadlineExceeded)
// waited on a store too slow to answer, which is a failure, and writes its line. An issuer ring
// error is mapped first (issuerRefusal). A ring that could not be read while the request still ran
// (*oauthstore.IssuerUnavailableError) is answered 503 temporarily_unavailable with its OAuth
// error body, as the token endpoint answers it. Every other server error is the library's 500 with
// no body: a token lookup that failed, which the library itself calls temporarily_unavailable, and
// a ring read the request's bound or its caller ended first. So a revocation whose store outlasts
// the route's bound answers 500, as every bounded route does.
func (p *Provider) writeRevocationError(ctx context.Context, w http.ResponseWriter, err error) {
	err = issuerRefusal(err)
	refusal := oauth2.ErrorToRFC6749Error(err)
	if refusal.CodeField >= http.StatusInternalServerError {
		if errors.Is(ctx.Err(), context.Canceled) {
			answer.FromContext(ctx).NoteCallerEnded()
		} else {
			slog.Error("broker: OAuth revocation failed", "error", oauth2.ErrorToDebugRFC6749Error(err))
		}
	}
	var unavailable *oauthstore.IssuerUnavailableError
	if errors.As(err, &unavailable) && ctx.Err() == nil {
		writeOAuthJSON(w, http.StatusServiceUnavailable, map[string]string{"error": refusal.ErrorField, "error_description": refusal.DescriptionField})
		return
	}
	p.oauth.WriteRevocationResponse(ctx, w, err)
}

// RegisterPodSession records that the registrar registrar, the login account of the caller,
// lets the pod podUID of the service account verified.Account exchange under the session name
// session, bound to the key whose thumbprint is jkt when jkt is set, as the registrar's write of
// the given generation, and keeps verified, the pod token's account and issuer URL, as the
// evidence a registered-session delegation reads (oauthstore.PodEvidence). It answers the
// registration as it stands after this write, with whether the write
// set it and the key it replaced (oauthstore.Store.RegisterPodSession): a write naming no key
// keeps the one a live row of the registrar's names, a write of a lower generation than such a
// row's changes nothing, and a name bound to another registrar, the one that first registered it
// and holds it for good, is refused with an *oauthstore.PodSessionHeldError
// (oauthstore.ErrPodSessionHeld) naming that registrar. It is what POST
// /v1/oauth/exchange/pod-sessions does once it has verified the pod's own token, and the only way
// a row the exchange's gate reads is written.
//
// The pod provider decides what may be registered, in the same words the exchange refuses a pod
// with (identity.PodProvider.Registration): a token bound to no pod, an account no entry lists and
// an entry that fixes a session are each refused, the last because the name such an entry's
// tokens carry is the configuration's and its pods need no registration at all. A broker with no
// pod provider refuses every registration as an account no entry lists. A caller maps those
// sentinels and the store's refusal of a held name onto its own refusals; anything else is the
// store's.
func (p *Provider) RegisterPodSession(ctx context.Context, registrar string, verified oauthstore.PodEvidence, podUID, session, jkt string, generation int64) (oauthstore.PodSessionRegistration, error) {
	pods := p.exchange.Registry.Pods()
	if pods == nil {
		return oauthstore.PodSessionRegistration{}, fmt.Errorf("%w: this broker serves no pod provider, so it registers no pod", exchange.ErrNoEntry)
	}
	if err := pods.Registration(verified.Account, podUID, session); err != nil {
		return oauthstore.PodSessionRegistration{}, err
	}
	return p.store.RegisterPodSession(ctx, registrar, verified, podUID, session, jkt, generation)
}

// ReleasePodSessions marks released every live registration of each of the session names
// sessions that the registrar registrar, the login account of the caller, wrote, and answers how
// many of the registrar's live registrations of those names are released after the call
// (oauthstore.Store.ReleasePodSessions). From its commit the exchange refuses a pod's trade under
// each such registration, and each name stays bound to the registrar, as it is for good. It is
// what POST /v1/oauth/exchange/pod-sessions/release does. The policy is not asked: a release
// admits nothing, and a name no registration could have taken matches no row, so there is nothing
// the configuration has to refuse.
func (p *Provider) ReleasePodSessions(ctx context.Context, registrar string, sessions []string) (int, error) {
	return p.store.ReleasePodSessions(ctx, registrar, sessions)
}

// writeError answers err as the library's OAuth error JSON, logging a server error's cause. A
// request the store refused to keep (oauthstore.ErrUnstorableText, however the library wrapped it:
// a control character in a form parameter or a DPoP proof's jti, or a proof's jti and target URI
// too long) is the caller's, not the broker's: it is answered 400 invalid_request REQUEST_INVALID
// and logs nothing. A server error of a request whose caller went away (context.Canceled) is that
// leaving and no failure of the broker or its store: it is answered as the library answers it,
// writes no line and is counted cancelled (answer.Recorder.NoteCallerEnded), as a reread and a
// held read are. One that passed the request bound (context.DeadlineExceeded) waited on a store
// too slow to answer, which is a failure, and writes its line. An issuer ring error is answered
// as issuerRefusal maps it, however the library wrapped it: 503 temporarily_unavailable for an
// unreadable ring and 500 server_error for an issuance the generation fence refused. Every other
// answer's hint is noted for its refusal line (answer.Recorder.NoteHint): the library answers
// invalid_request to dozens of malformed or refused requests, a trade the exchange refuses on
// policy among them, and only the hint says which. An invalid_grant also names its cause and whom
// it refused on its refusal line (noteGrantRefusal).
func (p *Provider) writeError(ctx context.Context, w http.ResponseWriter, request oauth2.AccessRequester, err error) {
	err = issuerRefusal(err)
	if errors.Is(err, oauthstore.ErrUnstorableText) {
		WriteRefusal(w, &Refusal{Status: http.StatusBadRequest, Code: "REQUEST_INVALID",
			Message: "the request holds a control character in a form parameter or a DPoP proof's jti, or the proof's jti and target URI are too long, which the broker does not store"})
		return
	}
	refusal := oauth2.ErrorToRFC6749Error(err)
	switch {
	case refusal.CodeField < http.StatusInternalServerError:
		// Spelled as the caller reads it: the library's error_description writes each '"' as "'".
		answer.FromContext(ctx).NoteHint(strings.ReplaceAll(refusal.HintField, `"`, "'"))
	case errors.Is(ctx.Err(), context.Canceled):
		answer.FromContext(ctx).NoteCallerEnded()
	default:
		slog.Error("broker: OAuth request failed", "error", oauth2.ErrorToDebugRFC6749Error(err))
	}
	if refusal.ErrorField == oauth2.ErrInvalidGrant.ErrorField {
		noteGrantRefusal(ctx, request, err)
	}
	p.oauth.WriteAccessError(ctx, w, request, err)
}

// noteGrantRefusal names on the answer's record (answer.Recorder.NoteRefusal) what an
// invalid_grant's refusal line needs and its code does not say: which of the broker's states
// refused the grant, and whom. invalid_grant is the code of every refusal of a sound subject token
// or refresh token that the broker's state refuses - a session name another identity holds, a
// machine login that ended, a revoked sign-in, a pod registration that was released - and an
// operator reading the line cannot tell those apart, nor find the client, without the cause and
// the session it asked for.
//
// The reason is the fixed cause the refusing site gave (refusedGrant), and libraryGrantRefusal
// for an invalid_grant the OAuth library made itself. It is never the answer's hint or
// description: those name the session, the person or another value the request carried, and an
// agent reads the line, so a value a caller chose would reach it as text to follow. The session
// is the name the exchange decided on (ExchangeSession.Decided), or, before a decision on the
// trade of one of the broker's own access tokens, that token's typed claims, which the library
// read into the session from its row; else the one the trade's form names. The subject is
// the session's subject: the principal the exchange decided on, or the refresh or device grant's
// own. Each is "" where the request names none. The holder is the principal a refused claim of the
// session name read as holding it (oauthstore.SessionHeldError), which the answer names by its kind
// alone, and by its person only to that person (heldNameHint): it is the broker's own record, not a
// value the caller chose, and it is the one thing an operator cannot read off the request.
func noteGrantRefusal(ctx context.Context, request oauth2.AccessRequester, err error) {
	note := answer.RefusalNote{Reason: libraryGrantRefusal}
	var refused *grantRefusal
	if errors.As(err, &refused) {
		note.Reason = refused.cause
	}
	var held *oauthstore.SessionHeldError
	if errors.As(err, &held) {
		note.Holder = held.Holder
	}
	if request != nil {
		if session := request.GetSession(); session != nil {
			note.Subject = session.GetSubject()
			if exchanged, ok := session.(*oauthstore.ExchangeSession); ok {
				note.Session = exchanged.Decided.Session
				if note.Session == "" {
					claims, _ := exchanged.Claims()
					note.Session = claims.Session
				}
			}
		}
		if note.Session == "" {
			note.Session = request.GetRequestForm().Get(oauthwire.FormSession)
		}
	}
	answer.FromContext(ctx).NoteRefusal(note)
}

// libraryGrantRefusal is the reason an invalid_grant the OAuth library made itself gives on its
// refusal line (noteGrantRefusal): the library's hint can repeat what the request sent.
const libraryGrantRefusal = "the OAuth library refused the grant"

// grantRefusal is an invalid_grant that the broker's own state refused, with cause, the fixed
// words its refusal line names as reason (noteGrantRefusal). The answer is refusal's, its hint
// naming whatever the client needs to act on; cause names no value of the request, since an agent
// reads the line. It unwraps to refusal, so the library writes it as it writes refusal.
type grantRefusal struct {
	cause   string
	refusal *oauth2.RFC6749Error
}

func (g *grantRefusal) Error() string { return g.refusal.Error() }
func (g *grantRefusal) Unwrap() error { return g.refusal }

// refusedGrant is refusal, an invalid_grant of the broker's own, with cause, one of the grant
// causes below, as its refusal line's reason.
func refusedGrant(cause string, refusal *oauth2.RFC6749Error) error {
	return &grantRefusal{cause: cause, refusal: refusal}
}

// The causes an invalid_grant of the broker's own names on its refusal line (refusedGrant): fixed
// words, one for each state that refuses a sound token, none naming a value of the request.
const (
	causeSessionHeld          = "the session name belongs to another identity"
	causeMachineLoginEnded    = "the machine login ended"
	causeMachineKeyTaken      = "another live machine login holds the key of the proof"
	causeKeyBindsReadToken    = "a live read token is bound to the key of the proof"
	causeApproveNeedsSignIn   = "a sign-in made without approve cannot ask for approve"
	causeSignInReplaced       = "another Google account now holds the address of the sign-in"
	causeSignInRevoked        = "the sign-in of the machine was revoked"
	causeSignInMachineChanged = "the sign-in was made on another machine"
	causeSignInSubjectChanged = "the sign-in was made by another Google account"
	causeNoCredentialHeld     = "the sign-in holds no launcher credential"
	causeCredentialLapsed     = "the launcher credential of the sign-in lapsed"
	causePodReleased          = "the registration of the pod for the session was released"
	causeSessionNoDaemon      = "the session name is bound to no daemon"
	causeSessionOtherDaemon   = "the session name belongs to another daemon"
	causePodKeyBound          = "the registration of the pod for the session is bound to another key"
	causePodNotRegistered     = "no registration lets the pod write under the session name"
)

// noteClient names, as the caller of the answer's record, the OAuth client the library
// authenticated for request, when it authenticated one (answer.Recorder.NoteCaller). It is one of
// the two clients this provider registers, never text the caller chose. The class stays public:
// the token route takes no credential of the broker's, and neither client presents a secret.
func noteClient(ctx context.Context, request oauth2.AccessRequester) {
	if request == nil || request.GetClient() == nil {
		return
	}
	answer.FromContext(ctx).NoteCaller(answer.CallerPublic, request.GetClient().GetID())
}

// WriteRefusal answers refusal as an OAuth error a client's OAuth library parses: invalid_request,
// or the refusal's own OAuthError, its description naming the broker's code, and that code again
// as the member code every other refusal of the broker carries, which the answer's record reads.
func WriteRefusal(w http.ResponseWriter, refusal *Refusal) {
	if refusal.RetryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(refusal.RetryAfter))
	}
	oauthError := refusal.OAuthError
	if oauthError == "" {
		oauthError = "invalid_request"
	}
	writeOAuthJSON(w, refusal.Status, map[string]string{"error": oauthError, "error_description": refusal.Error(), "code": refusal.Code})
}

// writeOAuthJSON answers status with body and the no-store headers RFC 6749 and RFC 8628 require.
func writeOAuthJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
