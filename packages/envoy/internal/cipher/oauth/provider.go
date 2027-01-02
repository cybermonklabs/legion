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
	"authelia.com/provider/oauth2/token/jwt"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

type Config struct {
	DeviceLifetime time.Duration

	RefreshLifetime time.Duration

	AccessLifetime time.Duration

	// AccessTokenNow selects access-token issuance and validation time; nil keeps library time.
	AccessTokenNow func() time.Time

	IntrospectionNow func() time.Time

	VerificationURL string
	ProofSkew       time.Duration
	Exchange        ExchangeConfig
	Airlock         *AirlockSettings
	Approve         *ApproveSettings
	DispatchSignIn  bool

	// AgentTokenSessions has IssueSessionToken give tokens (BROKER_AGENT_TOKEN_SESSIONS). Off, it refuses
	// every request with ErrNoNativePath and spends no proof.
	AgentTokenSessions bool

	Paths PathSettings

	// Policy is the broker's policy, which says whether an exchange asks Dispatch about projects
	// and which entry each minted capability is granted under (policySet). nil decides as one
	// policy that never changes, which is a test's.
	Policy *policy.Current
}

type Provider struct {
	oauth    oauth2.Provider
	store    *oauthstore.Store
	strategy *codeStrategy

	exchange ExchangeConfig

	airlock        *AirlockSettings
	approve        *ApproveSettings
	accessLifetime time.Duration
	proofSkew      time.Duration
	policy         *policy.Current

	introspectionNow func() time.Time

	verificationURL string

	dispatchSignIn bool

	paths PathSettings

	agentTokenSessions bool

	grantTypes        []string
	subjectTokenTypes []string
	dpopAlgorithms    []string
	reservations      map[string]string
	holderProofs      *rfc9449.DefaultStrategy
	holderNonce       bool
	reserved          atomic.Bool
	reserving         sync.Mutex
}

func (p *Provider) DeviceGrant() bool { return p.verificationURL != "" }

func (p *Provider) ServesDispatchSignIn() bool { return p.dispatchSignIn }

func (p *Provider) DeviceScopes() []string {
	switch {
	case !p.DeviceGrant():
		return nil
	case p.dispatchSignIn:
		return []string{oauthwire.Scope, oauthwire.ScopeDispatch}
	}
	return []string{oauthwire.Scope}
}

func (p *Provider) VerificationURL() string { return p.verificationURL }

func (p *Provider) GrantTypes() []string { return slices.Clone(p.grantTypes) }

func (p *Provider) SubjectTokenTypes() []string { return slices.Clone(p.subjectTokenTypes) }

func (p *Provider) DPoPSigningAlgorithms() []string { return slices.Clone(p.dpopAlgorithms) }

const dpopAlgorithm = "ES256"

var ErrLoginEnded = errors.New("the machine login has ended")

var ErrMachineKeyTaken = errors.New("another live machine login holds this key")

var ErrMachineKeyBindsReadToken = errors.New("a live read token is bound to this key")

var (
	ErrSignInRevoked         = errors.New("the person's sign-in on this machine was revoked")
	ErrSignInMachineChanged  = errors.New("this sign-in was made on another machine")
	ErrSignInSubjectChanged  = errors.New("this sign-in was made by another account")
	ErrSignInSubjectReplaced = errors.New("another account holds this person's address now")
)

var ErrApproveNeedsNewSignIn = errors.New("this sign-in never opened an approve request")

type TokenHooks struct {
	Before func(ctx context.Context, grant oauth2.GrantType, extra map[string]any) error
	After  func(ctx context.Context, grant oauth2.GrantType, extra map[string]any) (map[string]any, error)
	Trade  func(ctx context.Context, subjectToken map[string]any) error
}

type Refusal struct {
	Status     int
	OAuthError string
	Code       string
	Message    string
	RetryAfter int
}

func (r *Refusal) Error() string { return r.Code + ": " + r.Message }

func DispatchSignInOff() *Refusal {
	return &Refusal{Status: http.StatusBadRequest, OAuthError: "invalid_scope", Code: "DISPATCH_SIGNIN_OFF",
		Message: "this broker serves no Dispatch sign-in: BROKER_DISPATCH_SIGNIN is off"}
}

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
		RevokeRefreshTokensExplicit: true,
		DPoPEnabled:                 true,
		DPoPEnforce:                 true,
		DPoPClockSkew:               c.ProofSkew,
		DPoPProofLifespan:           time.Second,
		DPoPAllowedJWSAlgorithms:    []string{dpopAlgorithm},
		RFC8693TokenTypes:           c.Exchange.tokenTypes(context.Background()),
		DefaultRequestedTokenType:   tokenTypeAccessToken,
	}
	cfg.ClientAuthenticationStrategy = newExchangeClientAuth(store, cfg)
	strategy := &codeStrategy{HMACCoreStrategy: compose.NewOAuth2HMACStrategy(&issuerConfig{cfg}), store: store, accessTokenNow: c.AccessTokenNow}
	var factories []compose.Factory
	grantTypes := []string{string(oauth2.GrantTypeRefreshToken), string(oauth2.GrantTypeTokenExchange)}
	if deviceGrant {
		factories = append(factories, compose.RFC8628DeviceAuthorizeFactory, compose.RFC8628UserAuthorizeFactory,
			accessTokenGrantFactory(compose.RFC8628DeviceAuthorizeTokenFactory, oauth2.GrantTypeDeviceCode, c.AccessTokenNow))
		grantTypes = append([]string{string(oauth2.GrantTypeDeviceCode)}, grantTypes...)
	}
	factories = append(factories, accessTokenGrantFactory(compose.OAuth2RefreshTokenGrantFactory, oauth2.GrantTypeRefreshToken, c.AccessTokenNow),
		compose.OAuth2TokenRevocationFactory, compose.OAuth2TokenIntrospectionFactory)
	if deviceGrant {
		factories = append(factories, compose.DPoPDeviceAuthorizeFactory)
	}
	factories = append(factories, compose.DPoPTokenFactory,
		compose.RFC8693TokenExchangeGrantFactory, exchangeAccessTokenTypeFactory,
		compose.RFC8693RefreshTokenTypeFactory, c.Exchange.customJWTTypeFactory,
		c.Exchange.registeredSessionTypeFactory, paneSessionTypeFactory, compose.RFC8693ActorTokenValidationFactory)
	provider := compose.Compose(cfg, store, strategy, factories...)
	reservations := map[string]string{}
	for _, reservation := range c.Exchange.Registry.Policy().Reservations() {
		reservations[reservation.Session] = reservation.Principal
	}
	p := &Provider{
		oauth: provider, store: store, strategy: strategy, exchange: c.Exchange,
		airlock: c.Airlock, approve: c.Approve, accessLifetime: c.AccessLifetime, proofSkew: c.ProofSkew, policy: c.Policy,
		introspectionNow: c.IntrospectionNow,
		verificationURL:  c.VerificationURL, dispatchSignIn: c.DispatchSignIn, grantTypes: grantTypes,
		subjectTokenTypes: subjectTokenTypes(cfg.RFC8693TokenTypes, c.Exchange.Registry),
		dpopAlgorithms:    cfg.GetDPoPAllowedJWSAlgorithms(context.Background()),
		reservations:      reservations,
		holderProofs:      rfc9449.NewDefaultStrategy(cfg, store),
		holderNonce:       cfg.GetDPoPNonceRequired(context.Background()),
		paths:             c.Paths,

		agentTokenSessions: c.AgentTokenSessions,
	}
	if store != nil {
		store.ExchangeSubject = func(ctx context.Context, request oauth2.Requester, subjectToken map[string]any) (string, error) {
			return p.decide(ctx, request, subjectToken, oauthwire.Claims{})
		}
		store.ExchangeTypes(c.Exchange.Registry.TokenTypeNames())
		store.Reserved = reservations
	}
	return p, nil
}

type accessTokenGrantHandler struct {
	oauth2.TokenEndpointHandler
	config oauth2.Configurator
	grant  oauth2.GrantType
	now    func() time.Time
}

type accessTokenDeviceGrantHandler struct {
	accessTokenGrantHandler
}

type accessTokenRefreshGrantHandler struct {
	accessTokenGrantHandler
}

func accessTokenGrantFactory(factory compose.Factory, grant oauth2.GrantType, now func() time.Time) compose.Factory {
	if now == nil {
		return factory
	}
	return func(config oauth2.Configurator, storage, strategy any) any {
		handler := accessTokenGrantHandler{
			TokenEndpointHandler: factory(config, storage, strategy).(oauth2.TokenEndpointHandler),
			config:               config, grant: grant, now: now,
		}
		if grant == oauth2.GrantTypeDeviceCode {
			return &accessTokenDeviceGrantHandler{accessTokenGrantHandler: handler}
		}
		return &accessTokenRefreshGrantHandler{accessTokenGrantHandler: handler}
	}
}

func (h *accessTokenGrantHandler) HandleTokenEndpointRequest(ctx context.Context, request oauth2.AccessRequester) error {
	if err := h.TokenEndpointHandler.HandleTokenEndpointRequest(ctx, request); err != nil {
		return err
	}
	if request.GetGrantTypes().ExactOne(string(h.grant)) {
		lifespan := oauth2.GetEffectiveLifespan(request.GetClient(), h.grant, oauth2.AccessToken, h.config.GetAccessTokenLifespan(ctx))
		request.GetSession().SetExpiresAt(oauth2.AccessToken, h.now().UTC().Add(lifespan).Truncate(jwt.TimePrecision))
	}
	return nil
}

func (h *accessTokenGrantHandler) PopulateTokenEndpointResponse(ctx context.Context, request oauth2.AccessRequester, response oauth2.AccessResponder) error {
	return h.TokenEndpointHandler.PopulateTokenEndpointResponse(ctx, request, accessTokenResponder{AccessResponder: response, request: request, now: h.now})
}

type accessTokenResponder struct {
	oauth2.AccessResponder
	request oauth2.AccessRequester
	now     func() time.Time
}

func (r accessTokenResponder) SetExpiresIn(lifespan time.Duration) {
	if expires := r.request.GetSession().GetExpiresAt(oauth2.AccessToken); !expires.IsZero() {
		lifespan = time.Duration(expires.UnixNano() - r.now().UTC().UnixNano())
	}
	r.AccessResponder.SetExpiresIn(lifespan)
}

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

func requestedDeviceScope(request oauth2.DeviceAuthorizeRequester) (string, error) {
	scope, ok := oauthwire.DeviceScope(strings.Join(request.GetRequestedScopes(), " "))
	if !ok {
		return "", fmt.Errorf("device authorization has neither exactly %q nor exactly %q", oauthwire.Scope, oauthwire.ScopeDispatch)
	}
	return scope, nil
}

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
	if stored, ok := request.GetSession().(*oauth2.DefaultSession); ok {
		session.ExpiresAt = maps.Clone(stored.ExpiresAt)
	}
	_, err = p.oauth.NewRFC8628UserAuthorizeResponse(ctx, request, session)
	return err
}

func (p *Provider) Token(w http.ResponseWriter, r *http.Request, hooks TokenHooks) {
	ctx, err := p.pinIssuer(r.Context())
	if err != nil {
		p.writeError(r.Context(), w, nil, err)
		return
	}
	r = r.WithContext(ctx)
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
	var txCtx context.Context
	if grant == oauth2.GrantTypeDeviceCode {
		login, err := oauthwire.ReadClaims(extra)
		var malformed *oauthwire.ClaimsError
		if err != nil && !errors.As(err, &malformed) {
			p.writeError(ctx, w, request, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
			return
		}
		ask := func(ctx context.Context) error {
			held = p.heldRefusal(ctx, login.Operator)
			return nil
		}
		_ = ask(ctx)
		if txCtx, err = p.beginUnder(ctx, "", nil, ask); err != nil {
			p.writeError(ctx, w, request, err)
			return
		}
	} else if txCtx, err = p.store.BeginTX(ctx); err != nil {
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

// Instances are the verifiers of the registration tokens of the OIDC issuers the provider's
// identity registry lists (identity.Registry.Instances), whose workloads RegisterPodSession
// registers by their providers' rule.
func (p *Provider) Instances() []identity.InstanceVerifier {
	return p.exchange.Registry.Instances()
}

// RegisterPodSession runs the verified issuer's registration rule, falling back to the Kubernetes
// provider for an issuer no provider names. It writes under the policy that admitted the registrar.
func (p *Provider) RegisterPodSession(ctx context.Context, under *policy.Set, registrar string, from serviceends.Origin, verified oauthstore.PodEvidence, podUID, session, jkt string, generation int64) (oauthstore.PodSessionRegistration, error) {
	pods := podsOf(p.exchange.Registry, verified.Issuer)
	if pods == nil {
		return oauthstore.PodSessionRegistration{}, fmt.Errorf("%w: this broker serves no pod provider, so it registers no pod", exchange.ErrNoEntry)
	}
	if err := pods.Registration(verified.Account, podUID, session); err != nil {
		return oauthstore.PodSessionRegistration{}, err
	}
	tx, err := p.store.BeginTX(ctx)
	if err != nil {
		return oauthstore.PodSessionRegistration{}, err
	}
	defer func() { _ = p.store.Rollback(tx) }()
	stored, err := p.store.RegisterPodSessionWithFence(tx, registrar, from, verified, podUID, session, jkt, generation, func(joined context.Context) error {
		return holdRegistrationPolicy(joined, under)
	})
	if err != nil {
		return oauthstore.PodSessionRegistration{}, err
	}
	return stored, p.store.Commit(tx)
}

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
// it refused on its refusal line (noteGrantRefusal). A trade that could not read how often access was
// lost (accesscount.Seen.Unread) is answered so, 503 temporarily_unavailable, whatever err became of it.
func (p *Provider) writeError(ctx context.Context, w http.ResponseWriter, request oauth2.AccessRequester, err error) {
	err = issuerRefusal(err)
	if unread := accesscount.From(ctx).Unread(); unread != nil {
		err = oauth2.ErrTemporarilyUnavailable.WithHint("How often access was lost could not be read; try again.").WithWrap(unread).WithDebugError(unread)
	}
	if errors.Is(err, oauthstore.ErrUnstorableText) {
		WriteRefusal(w, &Refusal{Status: http.StatusBadRequest, Code: "REQUEST_INVALID",
			Message: "the request holds a control character in a form parameter or a DPoP proof's jti, or the proof's jti and target URI are too long, which the broker does not store"})
		return
	}
	refusal := oauth2.ErrorToRFC6749Error(err)
	switch {
	case refusal.CodeField < http.StatusInternalServerError:
		answer.FromContext(ctx).NoteHint(strings.ReplaceAll(refusal.HintField, `"`, "'"))
	case errors.Is(ctx.Err(), context.Canceled):
		answer.FromContext(ctx).NoteCallerEnded()
	case errors.Is(err, policy.ErrPolicyStale):
		// The answer names no cause (temporarily_unavailable), so the two lines that a count of refusals
		// around an activation reads do: this one, as the API's routes write it, and the completion line.
		answer.PolicyAnswerOf(w).NoteUndecided()
		slog.Warn("broker: OAuth request: the policy is behind the committed revision", "error", oauth2.ErrorToDebugRFC6749Error(err))
	default:
		slog.Error("broker: OAuth request failed", "error", oauth2.ErrorToDebugRFC6749Error(err))
	}
	if refusal.ErrorField == oauth2.ErrInvalidGrant.ErrorField {
		noteGrantRefusal(ctx, request, err)
	}
	p.oauth.WriteAccessError(ctx, w, request, err)
}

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

const libraryGrantRefusal = "the OAuth library refused the grant"

type grantRefusal struct {
	cause   string
	refusal *oauth2.RFC6749Error
}

func (g *grantRefusal) Error() string { return g.refusal.Error() }
func (g *grantRefusal) Unwrap() error { return g.refusal }

func refusedGrant(cause string, refusal *oauth2.RFC6749Error) error {
	return &grantRefusal{cause: cause, refusal: refusal}
}

const (
	causeServiceEnded         = "the operator ended the pod or the account of the trade"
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

func noteClient(ctx context.Context, request oauth2.AccessRequester) {
	if request == nil || request.GetClient() == nil {
		return
	}
	answer.FromContext(ctx).NoteCaller(answer.CallerPublic, request.GetClient().GetID())
}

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

func writeOAuthJSON(w http.ResponseWriter, status int, body any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}
