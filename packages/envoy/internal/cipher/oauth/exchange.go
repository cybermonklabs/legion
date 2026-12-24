package oauth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"authelia.com/provider/oauth2"
	"authelia.com/provider/oauth2/compose"
	"authelia.com/provider/oauth2/handler/rfc8693"
	"authelia.com/provider/oauth2/token/jose"
	"authelia.com/provider/oauth2/token/jwt"

	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

const tokenTypeAccessToken = oauthwire.SubjectTokenTypeAccessToken

const (
	FormSubjectTokenType = "subject_token_type"
)

const (
	ClaimSession             = "session"
	ClaimPerson              = "person"
	ClaimPersonPod           = "person_pod"
	claimSandboxUID          = "sandbox_uid"
	ClaimService             = "service"
	ClaimMachine             = "machine"
	ClaimProjectScope        = "project_scope"
	ClaimProjects            = "projects"
	ClaimAccountIssuer       = "account_issuer"
	ClaimAccountSubject      = "account_subject"
	ClaimCredentialCreatedAt = "credential_created_at"
	ClaimAsOf                = "as_of"
	ClaimHeldFor             = "held_for"
	ClaimIntrospectors       = "introspectors"
)

var subjectTokenAlgorithms = []jose.SignatureAlgorithm{
	jose.RS256, jose.RS384, jose.RS512,
	jose.PS256, jose.PS384, jose.PS512,
	jose.ES256, jose.ES384, jose.ES512,
	jose.EdDSA,
}

const (
	exchangeReadLimit   = 3 * time.Second
	exchangeReadReserve = 2 * time.Second
)

type ExchangeConfig struct {
	Registry           *identity.Registry
	KeysWaitArm        oidc.WaitArm
	MachineCredentials MachineCredentials
	PersonSignIns      PersonSignIns
	Projects           projectaccess.Access
	Hold               *hold.Gate
	Clock              clock.Clock
	Introspectors      map[identity.Account][]identity.Account
	// PaneRegistrars is BROKER_PANE_REGISTRARS: the machine identities whose daemons may register
	// pane sessions at POST /v1/oauth/exchange/pane-sessions (PaneRegistrar), each spelled as the
	// setting names it and compared by its own kind's provider's principal. Nil lists none, so
	// every registration is refused.
	PaneRegistrars []identity.Account
}

func (c *ExchangeConfig) lifetimeClock() clock.Clock {
	if c.Clock == nil {
		return clock.Real()
	}
	return c.Clock
}

func (c ExchangeConfig) validate() error {
	for _, tt := range c.Registry.TokenTypes() {
		if tt.Launcher != identity.LauncherNone && c.MachineCredentials == nil {
			return errors.New("oauth: a broker that accepts a machine's Google identity token needs MachineCredentials: the exchange mints the machine's launcher credential, and without it no machine it answers could enroll or read a secret")
		}
		if tt.Launcher == identity.LauncherSignIn && c.PersonSignIns == nil {
			return errors.New("oauth: a broker that accepts a person's Google identity token needs PersonSignIns: the first trade records the sign-in the box key belongs to, and every later one is held to it")
		}
	}
	for account, readers := range c.Introspectors {
		provider, known := c.Registry.Provider(account.Kind)
		if !known {
			return fmt.Errorf("oauth: BROKER_EXCHANGE_INTROSPECTORS binds the tokens of %s, an account of no provider this broker runs", account.Address)
		}
		if _, listed := c.Registry.Policy().Listed(provider.Principal(account.Address)); !listed {
			return fmt.Errorf("oauth: BROKER_EXCHANGE_INTROSPECTORS binds the tokens of %s, which no exchange entry lists", account.Address)
		}
		if len(readers) == 0 {
			return fmt.Errorf("oauth: BROKER_EXCHANGE_INTROSPECTORS binds the tokens of %s to no account, so no caller could read them back", account.Address)
		}
	}
	return nil
}

func (c ExchangeConfig) introspectorsOf(principal string) string {
	for account, readers := range c.Introspectors {
		if provider, known := c.Registry.Provider(account.Kind); !known || provider.Principal(account.Address) != principal {
			continue
		}
		names := make([]string, len(readers))
		for i, reader := range readers {
			names[i] = introspectorName(reader)
		}
		return strings.Join(names, " ")
	}
	return ""
}

// introspectorName spells a reader as ClaimIntrospectors stores it and the introspection's refusal
// line names it, a listed caller's account or the NATS auth service's reader alike: its kind, a
// colon and its address, so readers of two kinds never spell one string.
func introspectorName(account identity.Account) string {
	return string(account.Kind) + ":" + account.Address
}

type MachineCredential struct {
	Subject    string
	Service    string
	Operator   string
	Host       string
	Thumbprint string
	JWK        json.RawMessage
	Expires    time.Time
}

type MachineCredentials func(ctx context.Context, cred MachineCredential) (string, error)

type PersonSignIn struct {
	Person            string
	Thumbprint        string
	Machine           string
	Issuer            string
	Subject           string
	AskApprove        bool
	CredentialSubject string
}

type PersonSignIns func(ctx context.Context, in PersonSignIn) (SignInState, error)

type SignInState struct {
	Approve bool
	Request *ApproveRequest
}

type ApproveRequest struct {
	State     string
	Code      string
	ExpiresAt time.Time
}

func subjectTokenTypes(types map[string]oauth2.RFC8693TokenType, registry *identity.Registry) []string {
	names := make([]string, 0, len(types))
	for name := range types {
		if name == oauthwire.TokenTypeProxyPlaceholder {
			continue
		}
		if tt, _, ok := registry.TokenType(name); !ok || !tt.ActorOnly {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func (c ExchangeConfig) tokenTypes(ctx context.Context) map[string]oauth2.RFC8693TokenType {
	types := map[string]oauth2.RFC8693TokenType{
		tokenTypeAccessToken:                        &rfc8693.DefaultTokenType{Name: tokenTypeAccessToken},
		oauthwire.SubjectTokenTypeRegisteredSession: &rfc8693.DefaultTokenType{Name: oauthwire.SubjectTokenTypeRegisteredSession},
		oauthwire.SubjectTokenTypePaneSession:       &rfc8693.DefaultTokenType{Name: oauthwire.SubjectTokenTypePaneSession},
		oauthwire.TokenTypeProxyPlaceholder:         &rfc8693.DefaultTokenType{Name: oauthwire.TokenTypeProxyPlaceholder},
	}
	for _, tt := range c.Registry.TokenTypes() {
		var validate jwt.Keyfunc
		if len(tt.Issuers) > 0 {
			validate = issuersKeyFunc(ctx, tt.Issuers)
		} else {
			validate = keyFunc(ctx, tt.Keys)
		}
		types[tt.Name] = &rfc8693.JWTType{
			Name:   tt.Name,
			Issuer: tt.Issuer,
			JWTValidationConfig: rfc8693.JWTValidationConfig{
				ValidateJTI:                tt.SingleUse,
				JWTLifetimeToleranceWindow: tt.Tolerance,
				ValidateFunc:               validate,
			},
		}
	}
	return types
}

func keyFunc(ctx context.Context, keys identity.KeySource) jwt.Keyfunc {
	return func(token *jwt.Token) (any, error) {
		if !slices.Contains(subjectTokenAlgorithms, token.SignatureAlgorithm) {
			return nil, fmt.Errorf("oauth: a subject token signed with %q is refused: its issuer signs with a published key", token.SignatureAlgorithm)
		}
		return keys.Key(ctx, token.KeyID, string(token.SignatureAlgorithm))
	}
}

var errIssuerNotTaken = errors.New("oauth: the subject token's iss names no issuer the exchange takes")

func issuersKeyFunc(ctx context.Context, issuers []identity.TypeIssuer) jwt.Keyfunc {
	return func(token *jwt.Token) (any, error) {
		iss, err := token.Claims.GetIssuer()
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errIssuerNotTaken, err)
		}
		for _, issuer := range issuers {
			if issuer.URL == iss {
				return keyFunc(ctx, issuer.Keys)(token)
			}
		}
		return nil, errIssuerNotTaken
	}
}

func issuerNotTakenRefusal(err error) error {
	var validation *jwt.ValidationError
	if !errors.As(err, &validation) || !errors.Is(validation.Inner, errIssuerNotTaken) {
		return nil
	}
	return oauth2.ErrInvalidRequest.WithHint("Claim 'iss' from token names no issuer this broker's exchange takes.").WithWrap(err).WithDebugError(err)
}

func keySetUnreadable(ctx context.Context, err error) *Refusal {
	var validation *jwt.ValidationError
	if !errors.As(err, &validation) || !errors.Is(validation.Inner, oidc.ErrKeySet) && !errors.Is(validation.Inner, oidc.ErrIssuerUnavailable) {
		return nil
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		answer.FromContext(ctx).NoteCallerEnded()
	} else {
		slog.Error("broker: OAuth request failed", "error", validation.Inner)
	}
	return &Refusal{
		Status: http.StatusServiceUnavailable, OAuthError: "temporarily_unavailable", Code: "ISSUER_UNAVAILABLE",
		Message:    "the broker could not check the subject or actor token, because its issuer's discovery document or key set could not be read: send it again after Retry-After",
		RetryAfter: ratelimit.RetryAfterSeconds(oidc.RetryAfterOrDefault(validation.Inner)),
	}
}

func exchangeKeysContext(ctx context.Context, arm oidc.WaitArm) context.Context {
	var deadline context.Context
	var cancel context.CancelFunc
	if arm == nil {
		deadline, cancel = projectaccess.ReadContext(ctx, exchangeReadLimit, exchangeReadReserve)
	} else {
		deadline, cancel = arm(ctx, exchangeReadLimit)
	}
	context.AfterFunc(ctx, cancel)
	return oidc.WithKeysDeadline(ctx, deadline)
}

type exchangeTypes struct {
	oauth2.RFC8693ConfigProvider
	exchange ExchangeConfig
}

func (c exchangeTypes) GetRFC8693TokenTypes(ctx context.Context) map[string]oauth2.RFC8693TokenType {
	return c.exchange.tokenTypes(exchangeKeysContext(ctx, c.exchange.KeysWaitArm))
}

func (c ExchangeConfig) customJWTTypeFactory(config oauth2.Configurator, storage, strategy any) any {
	handler := compose.RFC8693CustomJWTTypeFactory(config, storage, strategy).(*rfc8693.CustomJWTTypeHandler)
	handler.Config = exchangeTypes{RFC8693ConfigProvider: handler.Config, exchange: c}
	return handler
}

func (p *Provider) exchangeGrant(w http.ResponseWriter, r *http.Request, trade func(context.Context, map[string]any) error) {
	ctx := r.Context()
	if slices.Contains(r.PostForm[FormSubjectTokenType], oauthwire.SubjectTokenTypeRegisteredSession) {
		p.delegationGrant(w, r)
		return
	}
	approve, err := p.approveFlag(r.PostForm)
	if err != nil {
		p.writeError(ctx, w, nil, err)
		return
	}
	if err := p.reserveSessions(ctx); err != nil {
		p.writeError(ctx, w, nil, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	request, err := p.oauth.NewAccessRequest(ctx, r, oauthstore.NewExchangeSession())
	noteClient(ctx, request)
	if err != nil {
		if unreadable := keySetUnreadable(ctx, err); unreadable != nil {
			WriteRefusal(w, unreadable)
			return
		}
		if refused := issuerNotTakenRefusal(err); refused != nil {
			err = refused
		}
		p.writeError(ctx, w, request, err)
		return
	}
	session, ok := request.GetSession().(*oauthstore.ExchangeSession)
	if !ok {
		p.writeError(ctx, w, request, oauth2.ErrServerError.WithDebugf("the exchange ran on a %T session", request.GetSession()))
		return
	}
	subjectTokenType := request.GetRequestForm().Get(FormSubjectTokenType)
	if subjectTokenType == tokenTypeAccessToken && trade != nil {
		if err := trade(ctx, session.GetSubjectToken()); err != nil {
			var refused *Refusal
			if errors.As(err, &refused) {
				WriteRefusal(w, refused)
				return
			}
			p.writeError(ctx, w, request, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
			return
		}
	}
	if subjectTokenType == tokenTypeAccessToken && !p.dispatchSignIn {
		switch consented, err := SessionDispatchScopes(session.GetSubjectToken()); {
		case err != nil:
			p.writeError(ctx, w, request, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
			return
		case consented != nil:
			WriteRefusal(w, DispatchSignInOff())
			return
		}
	}
	read := oauthstore.NarrowedRequest(request)
	placeholderTrade := request.GetRequestForm().Get(formRequestedTokenType) == oauthwire.TokenTypeProxyPlaceholder
	if read && placeholderTrade {
		p.writeError(ctx, w, request, oauth2.ErrInvalidRequest.WithHintf(placeholderReadRefused, oauthwire.ScopeRead))
		return
	}
	if read {
		p.subjectBound(ctx, request, session, subjectTokenType)
	}
	if subjectTokenType == tokenTypeAccessToken || subjectTokenType == oauthwire.SubjectTokenTypePaneSession {
		if _, err := p.decide(ctx, request, session.GetSubjectToken()); err != nil {
			p.writeError(ctx, w, request, err)
			return
		}
	}
	held := p.heldRefusal(ctx, personOf(session))
	holder, err := p.holderKey(ctx, r, subjectTokenType, session, read)
	if err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	if err := p.projectAccess(ctx, subjectTokenType, session); err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	if err := p.actingMachine(ctx, session); err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	proved := session.GetDPoPJWKThumbprint()
	keyHolder, heldFor, err := p.enrolledKeyHolder(ctx, subjectTokenType, session, proved)
	if err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	if heldFor != "" {
		session.Extra[ClaimHeldFor] = heldFor
	}
	session.StartAccessLifetime(p.exchange.lifetimeClock().Now())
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
	if subjectTokenType == tokenTypeAccessToken {
		if err := p.liveCredential(txCtx, session.GetSubjectToken()); err != nil {
			p.writeError(ctx, w, request, err)
			return
		}
		if err := p.approverAccount(txCtx, session); err != nil {
			p.writeError(ctx, w, request, err)
			return
		}
	}
	asked, err := launcherCredentialAsked(request.GetRequestForm(), read)
	if err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	var credential MachineCredential
	var credentialID string
	var signIn SignInState
	launcher := p.launcher(subjectTokenType)
	if asked && launcher == identity.LauncherMachine {
		credentialID, credential, err = p.machineCredential(txCtx, r, subjectTokenType, session)
		if err != nil {
			p.writeError(ctx, w, request, err)
			return
		}
	}
	if launcher == identity.LauncherSignIn {
		if !asked && !read {
			p.writeError(ctx, w, request, personDeclinesNothing())
			return
		}
		signIn, err = p.personSignIn(txCtx, subjectTokenType, session, approve)
		if err != nil {
			p.writeError(ctx, w, request, err)
			return
		}
		if read {
			err = p.signInCredential(txCtx, subjectTokenType, session)
		} else {
			credentialID, credential, err = p.personCredential(txCtx, r, subjectTokenType, session)
			if signIn.Approve && !placeholderTrade {
				request.GrantScope(oauthwire.ScopePerson)
				request.GrantScope(oauthwire.ScopeApprove)
			}
		}
		if err != nil {
			p.writeError(ctx, w, request, err)
			return
		}
	}
	if held != nil {
		p.writeError(ctx, w, request, held)
		return
	}
	if err := p.registeredPodSession(txCtx, request, session); err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	var placeholderAnswer map[string]any
	var resp oauth2.AccessResponder
	switch {
	case placeholderTrade && resultTrade(session):
		placeholderAnswer, err = p.grantResult(txCtx, request, session)
	case placeholderTrade:
		placeholderAnswer, err = p.grantApprove(txCtx, session, subjectTokenType, credentialID)
	default:
		if holder != "" {
			session.SetDPoPJWKThumbprint(holder)
		}
		resp, err = p.oauth.NewAccessResponse(txCtx, request)
	}
	if err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	taken, fixed, err := p.claimSession(txCtx, session, keyHolder, proved)
	if err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	if err := p.store.Commit(txCtx); err != nil {
		p.writeError(ctx, w, request, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	committed = true
	logSessionClaim(session, taken, fixed)
	if placeholderTrade {
		writeOAuthJSON(w, http.StatusOK, placeholderAnswer)
		return
	}
	if credentialID != "" {
		resp.SetExtra(oauthwire.ExtraCredentialID, credentialID)
		resp.SetExtra(oauthwire.ExtraCredentialExpiresAt, credential.Expires.UTC().Format(time.RFC3339))
	}
	if pending := signIn.Request; pending != nil {
		answer := map[string]any{"state": pending.State}
		if pending.Code != "" {
			answer["code"] = pending.Code
			answer["expires_at"] = pending.ExpiresAt.UTC().Format(time.RFC3339)
			answer["verification_uri"] = p.VerificationURL()
			delete(resp.ToMap(), "scope")
		}
		resp.SetExtra(oauthwire.ExtraApproveRequest, answer)
	}
	p.oauth.WriteAccessResponse(ctx, w, request, resp)
}

func (p *Provider) approveFlag(form url.Values) (bool, error) {
	values, present := form[oauthwire.FormApprove]
	if !present {
		return false, nil
	}
	switch {
	case len(values) != 1 || values[0] != "true":
		return false, oauth2.ErrInvalidRequest.WithHint("Send approve=true exactly once to ask for approve.")
	case form.Get(FormSubjectTokenType) != oauthwire.SubjectTokenTypePerson:
		return false, oauth2.ErrInvalidRequest.WithHint("Only a person's sign-in trade may ask for approve.")
	case asksForPlaceholder(form):
		return false, oauth2.ErrInvalidRequest.WithHint("A placeholder trade cannot ask for approve.")
	}
	for scope := range strings.SplitSeq(form.Get("scope"), " ") {
		if scope == oauthwire.ScopeRead {
			return false, oauth2.ErrInvalidRequest.WithHint("A read trade cannot ask for approve.")
		}
	}
	if p.VerificationURL() == "" {
		return false, oauth2.ErrInvalidRequest.WithHint("This broker serves no device grant page where a person can decide the approve request.")
	}
	return true, nil
}

func SessionDispatchScopes(extra map[string]any) (*[]string, error) {
	value, named := extra[oauthwire.ExtraDispatchScopes]
	if !named || value == nil {
		return nil, nil
	}
	var scopes []string
	switch words := value.(type) {
	case []string:
		scopes = slices.Clone(words)
	case []any:
		scopes = make([]string, 0, len(words))
		for _, word := range words {
			text, ok := word.(string)
			if !ok {
				return nil, fmt.Errorf("oauth: the session's %s holds a %T, not a scope", oauthwire.ExtraDispatchScopes, word)
			}
			scopes = append(scopes, text)
		}
	default:
		return nil, fmt.Errorf("oauth: the session's %s is a %T, not a list of scopes", oauthwire.ExtraDispatchScopes, value)
	}
	if scopes == nil {
		scopes = []string{}
	}
	return &scopes, nil
}

func logSessionClaim(session *oauthstore.ExchangeSession, take oauthstore.SessionTake, fixed bool) {
	switch {
	case take.Enrollment != "":
		slog.Info("broker: the token exchange wrote under a session name with the key of its holder's own enrollment of it",
			"session", session.Extra[ClaimSession], "holder", take.Holder, "principal", session.Principal, "enrollment", take.Enrollment)
	case take.HandedOver:
		slog.Info("broker: the token exchange handed a session name over as BROKER_SESSION_HANDOVERS declares",
			"session", session.Extra[ClaimSession], "from", take.From, "to", session.Principal, "registrar", session.Registrar)
	case take.From != "" && fixed:
		slog.Warn("broker: the token exchange took a session name the configuration fixes from its holder",
			"session", session.Extra[ClaimSession], "from", take.From, "to", session.Principal)
	case take.From != "":
		slog.Warn("broker: the token exchange took a session name from the account paired with its own",
			"session", session.Extra[ClaimSession], "from", take.From, "to", session.Principal)
	}
}

func (p *Provider) subjectBound(ctx context.Context, request oauth2.Requester, session *oauthstore.ExchangeSession, subjectTokenType string) {
	if subjectTokenType == tokenTypeAccessToken {
		session.SubjectExpiresAt = session.GetExpiresAt(oauth2.AccessToken)
		session.SubjectSignature = p.strategy.AccessTokenSignature(ctx, request.GetRequestForm().Get("subject_token"))
		return
	}
	if expires, ok := expiryOf(session.GetSubjectToken()); ok {
		session.SubjectExpiresAt = expires
	}
}

const holderProofRefused = "The DPoP-Holder proof was refused: a trade sends one, a DPoP proof of this request signed with the key it embeds, spent nowhere before."

const placeholderReadRefused = "A trade for the approve capability's proxy placeholder asks for the scope %s, and a trade narrowed to reading approves nothing: trade for the placeholder without the scope, a cut or a DPoP-Holder proof."

func (p *Provider) signIn(subjectTokenType string) bool {
	tt, _, known := p.exchange.Registry.TokenType(subjectTokenType)
	return known && tt.Launcher == identity.LauncherSignIn
}

func (p *Provider) holderKey(ctx context.Context, r *http.Request, subjectTokenType string, session *oauthstore.ExchangeSession, read bool) (string, error) {
	proofs := r.Header.Values(oauthwire.HeaderDPoPHolder)
	switch {
	case len(proofs) == 0 && read && p.signIn(subjectTokenType):
		return "", oauth2.ErrInvalidRequest.WithHint("A person's read trade sends a DPoP-Holder proof: the box key proves the sign-in and is bound to no read token, so the token is bound to a key made for its holder.")
	case len(proofs) == 0:
		return "", nil
	case !read:
		return "", oauth2.ErrInvalidRequest.WithHint("The DPoP-Holder header binds a read token to its holder's key, and this trade does not ask for the scope read. Ask for it, or send no DPoP-Holder header.")
	case len(proofs) > 1:
		return "", oauth2.ErrInvalidRequest.WithHint(holderProofRefused)
	}
	proof, err := p.holderProofs.ValidateDPoPProof(ctx, r.Method, oauth2.RequestURL(r), proofs[0], p.holderNonce)
	if errors.Is(err, oauth2.ErrServerError) {
		return "", err
	}
	if err != nil {
		return "", oauth2.ErrInvalidRequest.WithHint(holderProofRefused).WithWrap(err).WithDebugError(err)
	}
	if proof.Thumbprint == session.GetDPoPJWKThumbprint() {
		return "", oauth2.ErrInvalidRequest.WithHint("The DPoP-Holder proof is signed with the key the DPoP proof is signed with, and the holder's key is a key of its own.")
	}
	return proof.Thumbprint, nil
}

func (p *Provider) reserveSessions(ctx context.Context) error {
	if p.reserved.Load() {
		return nil
	}
	p.reserving.Lock()
	defer p.reserving.Unlock()
	if p.reserved.Load() {
		return nil
	}
	left, err := p.store.ReserveSessions(ctx, p.reservations)
	if err != nil {
		return err
	}
	for session, holder := range left {
		slog.Warn("broker: the token exchange left a session name the configuration fixes with its holder until the entry claims it",
			"session", session, "holder", holder, "entry", p.reservations[session])
	}
	p.reserved.Store(true)
	return nil
}

// request, the machine access-token type and a pane's trade (paneDecision) from exchangeGrant once
// it has — so one function decides for all six. The one thing it asks outside the request is the machine access-token type's:
func (p *Provider) decide(ctx context.Context, request oauth2.Requester, subjectToken map[string]any) (string, error) {
	session, ok := request.GetSession().(*oauthstore.ExchangeSession)
	if !ok {
		return "", oauth2.ErrServerError.WithDebugf("the exchange ran on a %T session", request.GetSession())
	}
	form := request.GetRequestForm()
	projects, err := oauthwire.ParseProjects(form.Get(oauthwire.FormProjects))
	if err != nil {
		return "", oauth2.ErrInvalidRequest.WithHintf("The '%s' parameter was refused: %s.", oauthwire.FormProjects, err).WithWrap(err).WithDebugError(err)
	}
	subjectTokenType := form.Get(FormSubjectTokenType)
	name := form.Get(oauthwire.FormSession)
	var claims exchange.Claims
	switch subjectTokenType {
	case oauthwire.SubjectTokenTypePaneSession:
		var refused error
		if claims, refused = p.paneDecision(ctx, request, session.GetDPoPJWKThumbprint(), projects); refused != nil {
			return "", refused
		}
	case tokenTypeAccessToken:
		credential, _ := subjectToken[oauthwire.ExtraCredentialID].(string)
		approver, _ := subjectToken["sub"].(string)
		consented, scopesErr := SessionDispatchScopes(subjectToken)
		if scopesErr != nil {
			return "", oauth2.ErrServerError.WithWrap(scopesErr).WithDebugError(scopesErr)
		}
		kind, refused := p.approverKind(ctx, approver)
		if refused != nil {
			return "", refused
		}
		claims, err = p.exchange.Registry.Policy().Machine(credential, approver, name, projects, kind, consented)
	default:
		tt, provider, ok := p.exchange.Registry.TokenType(subjectTokenType)
		if !ok || tt.ActorOnly || !tt.Configured() {
			return "", oauth2.ErrInvalidRequest.WithHintf("The '%s' token type is not one this broker exchanges.", subjectTokenType)
		}
		err = p.audience(tt, subjectToken)
		var actor map[string]any
		if tt.Actor != "" {
			actor = session.GetActorToken()
			if actorType, _, known := p.exchange.Registry.TokenType(tt.Actor); err == nil && actor != nil && known {
				err = p.audience(actorType, actor)
			}
		}
		if err == nil {
			claims, err = provider.Decide(identity.Trade{
				TokenType: subjectTokenType, Subject: subjectToken, Actor: actor, Session: name, Projects: projects,
				Context: ctx, Token: form.Get("subject_token"),
			})
		}
	}
	if errors.Is(err, podperson.ErrClusterUnavailable) {
		return "", oauth2.ErrTemporarilyUnavailable.WithHint("The person pods' cluster could not be asked whom this pod acts for; try again.").WithWrap(err).WithDebugError(err)
	}
	if errors.Is(err, podperson.ErrRosterUnavailable) {
		return "", oauth2.ErrTemporarilyUnavailable.WithHint("The pod's roster is unavailable; try again.").WithWrap(err).WithDebugError(err)
	}
	if err != nil {
		return "", oauth2.ErrInvalidRequest.WithHintf("The subject token was refused: %s.", err).WithWrap(err).WithDebugError(err)
	}
	read := oauthstore.NarrowedRequest(request)
	if claims.LegionRuntime && read {
		request.SetRequestedScopes(slices.DeleteFunc(request.GetRequestedScopes(), func(scope string) bool {
			return scope == oauthwire.ScopeRead
		}))
		read = false
	}
	cut, err := readCut(form, read, request.GetRequestedAt())
	if err != nil {
		return "", err
	}
	if claims.Session == oauthwire.DispatchJudge || claims.Service == oauthwire.DispatchJudge {
		if subjectTokenType != oauthwire.SubjectTokenTypeKubernetes ||
			claims.Session != oauthwire.DispatchJudge || claims.Service != oauthwire.DispatchJudge ||
			claims.Scope != exchange.ProjectScopeNone || claims.Person != "" || len(claims.Projects) != 0 {
			return "", oauth2.ErrInvalidRequest.WithHint("The dispatch-judge session and service are reserved for the broker's Kubernetes read account.")
		}
	}
	if claims.PersonPod {
		if refused := p.personPodKind(ctx, claims.Person); refused != nil {
			return "", refused
		}
	}
	if read && claims.Job {
		return "", oauth2.ErrInvalidRequest.WithHintf("The scope '%s' narrows a token to reading, and a job entry's token is minted whole, with no scope: ask for it without that scope.", oauthwire.ScopeRead)
	}
	if read && claims.Consented != nil {
		return "", oauth2.ErrInvalidRequest.WithHintf("A Dispatch sign-in is minted whole with its approved scopes and cannot trade for '%s'.", oauthwire.ScopeRead)
	}
	session.Subject, session.Username = claims.Principal, claims.Principal
	session.Principal, session.Instance, session.Fleet = claims.Principal, claims.Instance, claims.Fleet
	session.AccessLifetime = claims.Lifetime
	if session.Extra == nil {
		session.Extra = map[string]any{}
	}
	session.Extra[ClaimSession] = claims.Session
	session.Extra[ClaimPerson] = claims.Person
	session.Extra[ClaimService] = claims.Service
	if claims.PersonPod {
		session.Extra[ClaimPersonPod] = true
	} else {
		delete(session.Extra, ClaimPersonPod)
	}
	if claims.PersonPod && claims.SandboxUID != "" {
		session.Extra[claimSandboxUID] = claims.SandboxUID
	} else {
		delete(session.Extra, claimSandboxUID)
	}
	if bound := p.exchange.introspectorsOf(claims.Principal); bound == "" {
		delete(session.Extra, ClaimIntrospectors)
	} else {
		session.Extra[ClaimIntrospectors] = bound
	}
	if claims.Actor == "" {
		delete(session.Extra, ClaimMachine)
	} else {
		session.Extra[ClaimMachine] = claims.Actor
	}
	delete(session.Extra, ClaimAccountIssuer)
	delete(session.Extra, ClaimAccountSubject)
	delete(session.Extra, ClaimCredentialCreatedAt)
	if err := writeProjectScope(request, session, claims, read); err != nil {
		return "", err
	}
	session.IssueCreateEligible = claims.IssueCreate && !read
	if cut.IsZero() {
		delete(session.Extra, ClaimAsOf)
	} else {
		session.Extra[ClaimAsOf] = cut.UTC().Format(cutLayout)
	}
	if err := placeholderDecision(request.GetRequestForm(), claims); err != nil {
		return "", err
	}
	return claims.Principal, nil
}

const cutLayout = "2006-01-02T15:04:05.000000Z"

var cutForm = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,6})?(Z|[+-][0-9]{2}:[0-9]{2})$`)

const cutFormRefused = "The '%s' parameter is not an RFC 3339 time with at most six fractional digits."

func readCut(form url.Values, read bool, now time.Time) (time.Time, error) {
	raw, named := form[oauthwire.FormAsOf]
	if !named {
		return time.Time{}, nil
	}
	if !read {
		return time.Time{}, oauth2.ErrInvalidRequest.WithHintf("The '%s' parameter names a cut, and only a trade that asks for the scope %s may name one.", oauthwire.FormAsOf, oauthwire.ScopeRead)
	}
	if len(raw) != 1 || !cutForm.MatchString(raw[0]) {
		return time.Time{}, oauth2.ErrInvalidRequest.WithHintf(cutFormRefused, oauthwire.FormAsOf)
	}
	cut, err := time.Parse(time.RFC3339Nano, raw[0])
	if err != nil {
		return time.Time{}, oauth2.ErrInvalidRequest.WithHintf(cutFormRefused, oauthwire.FormAsOf).WithWrap(err).WithDebugError(err)
	}
	if cut.IsZero() {
		return time.Time{}, oauth2.ErrInvalidRequest.WithHintf("The '%s' parameter names the zero time, which is no cut: a trade that reads the present names no cut.", oauthwire.FormAsOf)
	}
	if now.IsZero() {
		now = time.Now()
	}
	if cut.After(now) {
		return time.Time{}, oauth2.ErrInvalidRequest.WithHintf("The '%s' parameter names a time later than this trade, and a cut is a time that has passed.", oauthwire.FormAsOf)
	}
	return cut, nil
}

func writeProjectScope(request oauth2.Requester, session *oauthstore.ExchangeSession, claims exchange.Claims, read bool) error {
	if (claims.CI != nil) != (claims.Scope == exchange.ProjectScopeResults) {
		return oauth2.ErrServerError.WithDebugf("the exchange decided project scope %d (%s) with a run (%t), and a run goes beside the results scope alone", int(claims.Scope), claims.Scope, claims.CI != nil)
	}
	delete(session.Extra, oauthwire.ClaimCI)
	if claims.LegionRuntime && (claims.Consented != nil || claims.Scope != exchange.ProjectScopeNamed ||
		len(claims.Projects) != 1 || claims.Session != oauthwire.LegionRuntimeSessionPrefix+claims.Projects[0] ||
		claims.Person != "" || claims.Service == "" || claims.LegionStatus || claims.IssueCreate) {
		return oauth2.ErrServerError.WithDebug("invalid project runtime identity")
	}
	if claims.IssueCreate && (claims.Consented != nil || claims.Scope != exchange.ProjectScopeNamed || len(claims.Projects) != 1 || claims.Person == "" || claims.LegionStatus) {
		return oauth2.ErrServerError.WithDebugf("the exchange decided %s beside project scope %d (%s), %d projects, person %t, consented %t, %s %t for %s, and this broker grants %s to a named single-project person-backed token without %s alone",
			oauthwire.ScopeIssueCreate, int(claims.Scope), claims.Scope, len(claims.Projects), claims.Person != "", claims.Consented != nil, oauthwire.ScopeLegionStatus, claims.LegionStatus, claims.Principal, oauthwire.ScopeIssueCreate, oauthwire.ScopeLegionStatus)
	}
	if claims.Consented != nil {
		if claims.Scope != exchange.ProjectScopePerson || claims.Person == "" {
			return oauth2.ErrServerError.WithDebugf("a Dispatch sign-in claim is not person scoped for %s", claims.Principal)
		}
		session.Extra[ClaimProjectScope] = oauthwire.ProjectScopeConsented
		session.Extra[ClaimProjects] = oauthwire.JoinProjects(claims.Projects)
		delete(session.Extra, claimLegacyProject)
		for _, scope := range claims.Consented {
			request.GrantScope(scope)
		}
		return nil
	}
	if claims.LegionStatus && claims.Scope != exchange.ProjectScopeNamed {
		return oauth2.ErrServerError.WithDebugf("the exchange decided %s beside project scope %d (%s) for %s, and this broker grants %s to a named token alone",
			oauthwire.ScopeLegionStatus, int(claims.Scope), claims.Scope, claims.Principal, oauthwire.ScopeLegionStatus)
	}
	var word, narrowed string
	switch claims.Scope {
	case exchange.ProjectScopeNamed:
		word, narrowed = oauthwire.ProjectScopeNamed, oauthwire.ProjectScopeReadNamed
	case exchange.ProjectScopePerson:
		word, narrowed = oauthwire.ProjectScopePerson, oauthwire.ProjectScopeReadPerson
	case exchange.ProjectScopeNone:
		word, narrowed = oauthwire.ProjectScopeNone, oauthwire.ProjectScopeReadNone
	case exchange.ProjectScopeResults:
		if read {
			return oauth2.ErrInvalidScope.WithHintf("A result entry's run is granted the scope %s alone, and its trade may not ask for the scope %s.", oauthwire.ScopeResults, oauthwire.ScopeRead)
		}
		word = oauthwire.ProjectScopeResults
		session.Extra[oauthwire.ClaimCI] = *claims.CI
		request.GrantScope(oauthwire.ScopeResults)
	case exchange.ProjectScopePublic:
		word = oauthwire.ProjectScopePublic
	default:
		return oauth2.ErrServerError.WithDebugf("the exchange decided project scope %d (%s) for %s, which this broker writes no word for", int(claims.Scope), claims.Scope, claims.Principal)
	}
	if read {
		if narrowed == "" {
			return oauth2.ErrServerError.WithDebugf("the exchange narrowed a token of project scope %s for %s, which has no narrowed word", claims.Scope, claims.Principal)
		}
		word = narrowed
	}
	session.Extra[ClaimProjectScope] = word
	if read || claims.Scope == exchange.ProjectScopeNone {
		request.GrantScope(oauthwire.ScopeRead)
	}
	if read && claims.Scope == exchange.ProjectScopePerson && claims.Person != "" {
		request.GrantScope(oauthwire.ScopePerson)
	}
	if claims.LegionStatus && !read {
		request.GrantScope(oauthwire.ScopeLegionStatus)
	}
	if claims.LegionRuntime {
		request.GrantScope(oauthwire.ScopeLegionRuntime)
	}
	session.Extra[ClaimProjects] = oauthwire.JoinProjects(claims.Projects)
	if !read && claims.Scope == exchange.ProjectScopeNamed && len(claims.Projects) == 1 {
		session.Extra[claimLegacyProject] = claims.Projects[0]
	} else {
		delete(session.Extra, claimLegacyProject)
	}
	return nil
}

const claimLegacyProject = "project"

func refusedByDispatch(err error) error {
	return oauth2.ErrServerError.WithHint("Dispatch refused the broker's own account token (BROKER_PROJECT_ACCESS_TOKEN_FILE), or the broker could not read that file, so this broker cannot check the token's projects: its operator mounts the file and lists the broker's account as one Dispatch answers.").WithWrap(err).WithDebugError(err)
}

func unknownMemberKind(err error) error {
	return oauth2.ErrServerError.WithHint("Dispatch answered a member kind this broker does not know for the token's person, so this broker cannot tell whether the token must name its projects: its operator runs a broker that knows that kind.").WithWrap(err).WithDebugError(err)
}

func dispatchUnreachable(err error) error {
	return oauth2.ErrTemporarilyUnavailable.WithHint("Dispatch could not be asked whether the token's person sees the projects it names; try again.").WithWrap(err).WithDebugError(err)
}

func personOf(session *oauthstore.ExchangeSession) string {
	person, _ := session.Extra[ClaimPerson].(string)
	return person
}

func (p *Provider) heldRefusal(ctx context.Context, person string) error {
	_, err := p.heldUntil(ctx, person)
	return err
}

func (p *Provider) heldUntil(ctx context.Context, person string) (time.Time, error) {
	if person == "" {
		return time.Time{}, nil
	}
	switch v := p.exchange.Hold.Decide(ctx, person); v.Kind {
	case hold.Served:
		return v.Until, nil
	case hold.Held:
		return time.Time{}, (&oauth2.RFC6749Error{
			ErrorField:       oauthwire.MembershipHeld,
			DescriptionField: v.Words(),
			CodeField:        http.StatusBadRequest,
		}).WithWrap(v.Err).WithDebugError(v.Err)
	case hold.BrokerRefused:
		return time.Time{}, refusedByDispatch(v.Err)
	default:
		return time.Time{}, oauth2.ErrServerError.WithHint(v.Words()).WithWrap(v.Err).WithDebugError(v.Err)
	}
}

func approverUnreachable(err error) error {
	return oauth2.ErrTemporarilyUnavailable.WithHint("Dispatch could not be asked what kind of member the machine login's approver is, so this broker cannot tell whether the token is held to one project; try again.").WithWrap(err).WithDebugError(err)
}

func (p *Provider) approverKind(ctx context.Context, approver string) (exchange.ApproverKind, error) {
	if strings.TrimSpace(approver) == "" {
		return exchange.ApproverUnknown, nil
	}
	if p.exchange.Projects == nil {
		return exchange.ApproverUnrestricted, nil
	}
	read, cancel := projectaccess.ReadContext(ctx, exchangeReadLimit, exchangeReadReserve)
	kind, err := p.exchange.Projects.MemberKind(read, approver)
	cancel()
	switch {
	case errors.Is(err, dispatchread.ErrBrokerRefused):
		return exchange.ApproverUnknown, refusedByDispatch(err)
	case errors.Is(err, projectaccess.ErrUnknownMemberKind):
		return exchange.ApproverUnknown, unknownMemberKind(err)
	case err != nil:
		return exchange.ApproverUnknown, approverUnreachable(err)
	}
	switch kind {
	case projectaccess.MemberRestricted:
		return exchange.ApproverRestricted, nil
	case projectaccess.MemberFull, projectaccess.MemberNone:
		return exchange.ApproverUnrestricted, nil
	}
	err = fmt.Errorf("%w: %q for %s", projectaccess.ErrUnknownMemberKind, kind, approver)
	return exchange.ApproverUnknown, unknownMemberKind(err)
}

func (p *Provider) personPodKind(ctx context.Context, person string) error {
	kind, refused := p.approverKind(ctx, person)
	if errors.Is(refused, oauth2.ErrTemporarilyUnavailable) {
		return oauth2.ErrTemporarilyUnavailable.WithHint("Dispatch could not be asked what kind of member the person this pod acts for is, so this broker cannot tell whether a token acting as them may be minted; try again.").WithWrap(refused).WithDebugError(refused)
	}
	if refused != nil {
		return refused
	}
	if kind == exchange.ApproverRestricted {
		return oauth2.ErrInvalidRequest.WithHintf("The subject token was refused: the pod acts for %s, a restricted member, and a person's pod's token acts as its person, which a restricted member's token never does; run the restricted member's agents on their own machine login, held to one project.", person)
	}
	return nil
}

func (p *Provider) projectAccess(ctx context.Context, subjectTokenType string, session *oauthstore.ExchangeSession) error {
	person, _ := session.Extra[ClaimPerson].(string)
	word, _ := session.Extra[ClaimProjectScope].(string)
	scope := oauthwire.BaseProjectScope(word)
	name, _ := session.Extra[ClaimSession].(string)
	if person == "" {
		return nil
	}
	stored, ok := session.Extra[ClaimProjects].(string)
	if !ok {
		return oauth2.ErrServerError.WithDebugf("the decided projects are a %T, not their string", session.Extra[ClaimProjects])
	}
	projects, err := oauthwire.ParseProjects(stored)
	if err != nil {
		return oauth2.ErrServerError.WithWrap(err).WithDebugf("the decided projects %q do not parse: %v", stored, err)
	}
	access := p.exchange.Projects
	if (scope == oauthwire.ProjectScopeNamed && subjectTokenType != tokenTypeAccessToken) || scope == oauthwire.ProjectScopeResults {
		if access == nil {
			return nil
		}
		read, cancel := projectaccess.ReadContext(ctx, exchangeReadLimit, exchangeReadReserve)
		err := projectaccess.ListAllowed(read, access, person, projects)
		cancel()
		var unseen *projectaccess.NotVisibleError
		switch {
		case err == nil:
			return nil
		case errors.As(err, &unseen):
			return oauth2.ErrInvalidRequest.WithHintf("The subject token was refused: its entry names the project %s, which its person %s cannot see.", unseen.Project, person).WithWrap(err).WithDebugError(err)
		case errors.Is(err, projectaccess.ErrListRequired):
			return oauth2.ErrInvalidRequest.WithHintf("The subject token was refused: its entry names no project, and its person %s is a restricted member, who sees only the projects that name them.", person).WithWrap(err).WithDebugError(err)
		case errors.Is(err, dispatchread.ErrBrokerRefused):
			return refusedByDispatch(err)
		case errors.Is(err, projectaccess.ErrUnknownMemberKind):
			return unknownMemberKind(err)
		case errors.Is(err, projectaccess.ErrUnchecked):
			slog.WarnContext(ctx, "broker: the token exchange goes on to mint an entry's token naming no project unchecked, since Dispatch could not be asked what kind of member its person is",
				"principal", session.Principal, "session", name, "person", person, "error", err)
			return nil
		default:
			return dispatchUnreachable(err)
		}
	}
	if len(projects) == 0 {
		return nil
	}
	if access == nil {
		return oauth2.ErrInvalidRequest.WithHintf("The token names projects, and this broker checks no project against Dispatch: its operator sets BROKER_PROJECT_ACCESS_URL and BROKER_PROJECT_ACCESS_TOKEN_FILE to take a list of projects.")
	}
	read, cancel := projectaccess.ReadContext(ctx, exchangeReadLimit, exchangeReadReserve)
	err = projectaccess.Visible(read, access, person, projects)
	cancel()
	var unseen *projectaccess.NotVisibleError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &unseen):
		return oauth2.ErrInvalidRequest.WithHintf("The token names a project its person cannot see: %s.", unseen.Project).WithWrap(err).WithDebugError(err)
	case errors.Is(err, dispatchread.ErrBrokerRefused):
		return refusedByDispatch(err)
	default:
		return dispatchUnreachable(err)
	}
}

const admittedLifetime = 5 * time.Minute

func (p *Provider) actingMachine(ctx context.Context, session *oauthstore.ExchangeSession) error {
	session.ActorPrincipal, session.AdmittedUntil = "", time.Time{}
	actor := session.GetActorToken()
	if machine, _ := session.Extra[ClaimMachine].(string); machine == "" || actor == nil {
		return nil
	}
	name, _ := session.Extra[ClaimSession].(string)
	own := oauth2.NewAccessRequest(oauthstore.NewExchangeSession())
	own.Form = url.Values{FormSubjectTokenType: {oauthwire.SubjectTokenTypeGoogle}, oauthwire.FormSession: {name}}
	machine := own.GetSession().(*oauthstore.ExchangeSession)
	principal, err := p.decide(ctx, own, actor)
	if err != nil {
		return nil
	}
	holder, err := p.store.AdmittingHolder(ctx, name)
	if err != nil {
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	if holder != principal {
		return nil
	}
	until, err := p.heldUntil(ctx, personOf(machine))
	if err == nil {
		err = p.projectAccess(ctx, oauthwire.SubjectTokenTypeGoogle, machine)
	}
	if err != nil {
		if oauth2.ErrorToRFC6749Error(err).CodeField >= http.StatusInternalServerError {
			return machineUndecided(err)
		}
		return nil
	}
	now := p.exchange.lifetimeClock().Now()
	admitted := now.Add(admittedLifetime)
	if !until.IsZero() {
		if !until.After(now) {
			return machineUndecided(errors.New("the deadline the entry's person was served until has passed"))
		}
		if until.Before(admitted) {
			admitted = until
		}
	}
	session.ActorPrincipal, session.AdmittedUntil = principal, admitted.UTC()
	return nil
}

func machineUndecided(err error) error {
	return oauth2.ErrTemporarilyUnavailable.WithHint("Whether the machine this sign-in acts through may write under the session name could not be decided; try again.").WithWrap(err).WithDebugError(err)
}

func (p *Provider) claimSession(ctx context.Context, session *oauthstore.ExchangeSession, keyHolder, proved string) (take oauthstore.SessionTake, fixed bool, err error) {
	name, _ := session.Extra[ClaimSession].(string)
	expires := session.GetExpiresAt(oauth2.AccessToken)
	if name == "" || session.Principal == "" || expires.IsZero() {
		return take, false, oauth2.ErrServerError.WithDebugf("the exchange issued a token without deciding its session name (%t), principal (%t) and expiry (%t)",
			name != "", session.Principal != "", !expires.IsZero())
	}
	fixed = p.reservations[name] == session.Principal
	claim := oauthstore.ExchangeClaim{
		Session: name, Principal: session.Principal, Fixed: fixed, Expires: expires, Registrar: session.Registrar, Actor: session.ActorPrincipal,
	}
	if keyHolder != "" {
		claim.Key, claim.KeyHolder = proved, keyHolder
	}
	take, err = p.store.BindExchangeSession(ctx, claim)
	var held *oauthstore.SessionHeldError
	if errors.As(err, &held) {
		if held.DeclaredFrom != "" {
			slog.Warn("broker: the token exchange refused a declared session handover: the name's holder is not the one BROKER_SESSION_HANDOVERS declares",
				"session", name, "declared_from", held.DeclaredFrom, "holder", held.Holder, "to", session.Principal, "registrar", session.Registrar)
		}
		refusedActor := ""
		if session.ActorPrincipal == "" {
			refusedActor, _ = session.Extra[ClaimMachine].(string)
		}
		return take, false, refusedGrant(causeSessionHeld, oauth2.ErrInvalidGrant.WithHint(heldNameHint(held, session.Principal, refusedActor)).WithWrap(err).WithDebugError(err))
	}
	if err != nil {
		return take, false, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	return take, fixed, nil
}

func heldNameHint(held *oauthstore.SessionHeldError, claimant, refusedActor string) string {
	name, days := held.Session, int(oauthstore.SessionRetention/(24*time.Hour))
	if held.Fixed {
		return fmt.Sprintf("The session name '%s' belongs to another identity: the one the broker's configuration fixes it for. Ask under a name of your own.", name)
	}
	kind, person := principalKind(held.Holder)
	if _, own := principalKind(claimant); person != "" && fold.Login(person) == fold.Login(own) {
		if kind == kindSignIn {
			return fmt.Sprintf("The session name '%s' belongs to another identity of %s: one of their Dispatch sign-ins, which holds it until %d days after the last token minted under it expires. Trade under it with that sign-in, or ask under a name of your own.", name, person, days)
		}
		return fmt.Sprintf("The session name '%s' belongs to another identity of %s: their sign-in on a machine or their machine login, which holds it until %d days after the last token minted under it expires. Trade under it as that identity, or ask under a name of your own.", name, person, days)
	}
	switch kind {
	case kindPerson, kindSignIn:
		return fmt.Sprintf("The session name '%s' belongs to another identity: another person, who holds it until %d days after the last token minted under it expires. Ask under a name of your own.", name, days)
	case kindMachine:
		if account, _ := strings.CutPrefix(held.Holder, "google:"); refusedActor != "" && account == refusedActor {
			return fmt.Sprintf("The session name '%s' belongs to another identity: a machine's own Google identity, which holds it until %d days after the last token minted under it expires and may not trade under it now. Ask under a name of your own.", name, days)
		}
		return fmt.Sprintf("The session name '%s' belongs to another identity: a machine's own Google identity, which holds it until %d days after the last token minted under it expires. Trade under it as that machine, or as a person signed in on that machine with `agent-secrets login`, or ask under a name of your own.", name, days)
	case kindPod:
		return fmt.Sprintf("The session name '%s' belongs to another identity: a Kubernetes service account's pods, which hold it until %d days after the last token minted under it expires. Ask under a name of your own.", name, days)
	case kindWorkflow:
		return fmt.Sprintf("The session name '%s' belongs to another identity: a GitHub Actions workflow, which holds it until %d days after the last token minted under it expires. Ask under a name of your own.", name, days)
	}
	return fmt.Sprintf("The session name '%s' belongs to another identity, which holds it until %d days after the last token minted under it expires. Ask under a name of your own.", name, days)
}

type holderKind int

const (
	kindOther holderKind = iota
	kindPerson
	kindSignIn
	kindMachine
	kindPod
	kindWorkflow
)

func principalKind(principal string) (holderKind, string) {
	switch kind, rest, _ := strings.Cut(principal, ":"); kind {
	case "person":
		return kindPerson, rest
	case "consented":
		if at := strings.LastIndexByte(rest, ':'); at > 0 {
			return kindSignIn, rest[:at]
		}
	case "google":
		return kindMachine, ""
	case "account":
		return kindPod, ""
	case "workflow", "workflow-results":
		return kindWorkflow, ""
	}
	return kindOther, ""
}

func enrolledKeyOffered(subjectTokenType string, session *oauthstore.ExchangeSession) bool {
	scope, _ := session.Extra[ClaimProjectScope].(string)
	projects, _ := session.Extra[ClaimProjects].(string)
	return subjectTokenType == oauthwire.SubjectTokenTypeGoogle && personOf(session) == "" &&
		scope == oauthwire.ProjectScopePerson && projects == ""
}

func (p *Provider) enrolledKeyHolder(ctx context.Context, subjectTokenType string, session *oauthstore.ExchangeSession, proved string) (keyHolder, heldFor string, err error) {
	if !enrolledKeyOffered(subjectTokenType, session) || proved == "" {
		return "", "", nil
	}
	name, _ := session.Extra[ClaimSession].(string)
	if _, fixed := p.reservations[name]; fixed {
		return "", "", nil
	}
	holder, err := p.store.SessionHolder(ctx, name)
	if err != nil {
		return "", "", oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	if holder == "" || holder == session.Principal {
		return "", "", nil
	}
	enrollment, err := p.store.HolderEnrollment(ctx, name, holder, proved)
	if err != nil {
		return "", "", oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	if enrollment == "" {
		return "", "", nil
	}
	login, person := strings.CutPrefix(holder, exchange.PersonPrincipal(""))
	if !person || login == "" {
		return holder, "", nil
	}
	switch v := p.exchange.Hold.Decide(ctx, login); v.Kind {
	case hold.Served:
		return holder, login, nil
	case hold.Held:
		slog.WarnContext(ctx, "broker: the token exchange offered no enrolled key's write under a session name whose holder Dispatch holds",
			"session", name, "holder", holder, "principal", session.Principal, "enrollment", enrollment)
		return "", "", nil
	case hold.BrokerRefused:
		return "", "", refusedByDispatch(v.Err)
	default:
		return "", "", oauth2.ErrTemporarilyUnavailable.WithHint("Dispatch could not be asked whether the holder of this session name is held; try again.").WithWrap(v.Err).WithDebugError(v.Err)
	}
}

func (p *Provider) liveCredential(ctx context.Context, subjectToken map[string]any) error {
	credential, _ := subjectToken[oauthwire.ExtraCredentialID].(string)
	err := oauthstore.LockCredential(ctx, credential)
	if errors.Is(err, oauthstore.ErrCredentialEnded) {
		return refusedGrant(causeMachineLoginEnded, oauth2.ErrInvalidGrant.WithHint("The machine login the subject token belongs to has ended.").WithWrap(err).WithDebugError(err))
	}
	if err != nil {
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	return nil
}

func (p *Provider) approverAccount(ctx context.Context, session *oauthstore.ExchangeSession) error {
	if person, _ := session.Extra[ClaimPerson].(string); person == "" {
		return nil
	}
	credential, _ := session.GetSubjectToken()[oauthwire.ExtraCredentialID].(string)
	read, err := p.store.CredentialApprover(ctx, credential)
	if err != nil {
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	if read.Issuer != "" && read.Subject != "" {
		session.Extra[ClaimAccountIssuer] = read.Issuer
		session.Extra[ClaimAccountSubject] = read.Subject
	}
	recordCredentialCreatedAt(session, read.CreatedAt)
	return nil
}

func recordCredentialCreatedAt(session *oauthstore.ExchangeSession, createdAt time.Time) {
	if !createdAt.IsZero() {
		session.Extra[ClaimCredentialCreatedAt] = createdAt.Unix()
	}
}

func launcherCredentialAsked(form url.Values, read bool) (bool, error) {
	switch asked := form.Get(oauthwire.FormLauncherCredential); asked {
	case "":
		return !read, nil
	case "true":
		if read {
			return false, oauth2.ErrInvalidRequest.WithHintf("A read trade makes or moves no launcher credential, so it cannot send %s=true. Trade for read without the parameter.",
				oauthwire.FormLauncherCredential)
		}
		return true, nil
	case oauthwire.FormLauncherCredentialDeclined:
		return false, nil
	default:
		return false, oauth2.ErrInvalidRequest.WithHintf("The %s parameter takes 'true' or 'false', and this request sent '%s'. A request that sends none is asking for the launcher credential its identity holds.",
			oauthwire.FormLauncherCredential, asked)
	}
}

func personDeclinesNothing() error {
	return oauth2.ErrInvalidRequest.WithHintf("A sign-in holds its credential, so a person's trade cannot send %s=%s. Trade without the parameter, as `agent-secrets login` does.",
		oauthwire.FormLauncherCredential, oauthwire.FormLauncherCredentialDeclined)
}

func (p *Provider) machineCredential(ctx context.Context, r *http.Request, subjectTokenType string, session *oauthstore.ExchangeSession) (string, MachineCredential, error) {
	subjectToken := session.GetSubjectToken()
	thumbprint := session.GetDPoPJWKThumbprint()
	key, err := proofKey(r, thumbprint)
	if err != nil {
		return "", MachineCredential{}, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	expires, ok := expiryOf(subjectToken)
	if !ok {
		return "", MachineCredential{}, oauth2.ErrInvalidRequest.WithHint("The subject token names no expiry, so there is nothing to expire the machine's credential with.")
	}
	subject, host, err := p.launcherSubject(subjectTokenType, session, thumbprint)
	if err != nil {
		return "", MachineCredential{}, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	cred := MachineCredential{
		Subject:    subject,
		Service:    session.Fleet,
		Host:       host,
		Thumbprint: thumbprint,
		JWK:        key,
		Expires:    expires,
	}
	id, err := p.exchange.MachineCredentials(ctx, cred)
	if err != nil {
		if errors.Is(err, ErrMachineKeyTaken) {
			return "", MachineCredential{}, refusedGrant(causeMachineKeyTaken, oauth2.ErrInvalidGrant.WithHint("Another live machine login holds the key this proof was signed with. A machine makes a key of its own.").WithWrap(err).WithDebugError(err))
		}
		if errors.Is(err, ErrMachineKeyBindsReadToken) {
			return "", MachineCredential{}, refusedGrant(causeKeyBindsReadToken, oauth2.ErrInvalidGrant.WithHint(keyBindsReadTokenHint).WithWrap(err).WithDebugError(err))
		}
		return "", MachineCredential{}, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	if session.Extra == nil {
		session.Extra = map[string]any{}
	}
	session.Extra[oauthwire.ExtraCredentialID] = id
	return id, cred, nil
}

const keyBindsReadTokenHint = "A live read token is bound to the key this proof was signed with. Make a new key."

func (p *Provider) personSignIn(ctx context.Context, subjectTokenType string, session *oauthstore.ExchangeSession, askApprove bool) (SignInState, error) {
	person, _ := session.Extra[ClaimPerson].(string)
	machine, _ := session.Extra[ClaimMachine].(string)
	thumbprint := session.GetDPoPJWKThumbprint()
	issuer, _ := session.GetSubjectToken()["iss"].(string)
	subject, _ := session.GetSubjectToken()["sub"].(string)
	if person == "" || machine == "" || thumbprint == "" || issuer == "" || subject == "" {
		return SignInState{}, oauth2.ErrServerError.WithDebugf("the exchange reached a person's sign-in with person (%t), machine (%t), bound key (%t), issuer (%t) and subject (%t)",
			person != "", machine != "", thumbprint != "", issuer != "", subject != "")
	}
	credentialSubject, _, err := p.launcherSubject(subjectTokenType, session, thumbprint)
	if err != nil {
		return SignInState{}, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	state, err := p.exchange.PersonSignIns(ctx, PersonSignIn{
		Person: person, Thumbprint: thumbprint, Machine: machine,
		Issuer: oidc.CanonicalIssuer(issuer), Subject: subject, AskApprove: askApprove,
		CredentialSubject: credentialSubject,
	})
	switch {
	case errors.Is(err, ErrApproveNeedsNewSignIn):
		return SignInState{}, refusedGrant(causeApproveNeedsSignIn, oauth2.ErrInvalidGrant.
			WithHint("A sign-in made without --approve never asks for approve. Run `agent-secrets login --approve` to sign in with a new box key.").
			WithWrap(err).WithDebugError(err))
	case errors.Is(err, ErrSignInSubjectReplaced):
		return SignInState{}, refusedGrant(causeSignInReplaced, oauth2.ErrInvalidGrant.WithHintf("The Google account this token was minted for no longer holds %s: another account holds that address now, and the broker takes no sign-in of the account it replaced.", person).WithWrap(err).WithDebugError(err))
	case errors.Is(err, ErrSignInRevoked):
		return SignInState{}, refusedGrant(causeSignInRevoked, oauth2.ErrInvalidGrant.WithHintf("%s revoked this machine's sign-in, so the key this proof was signed with trades nothing. Sign in again with `agent-secrets login`.", person).WithWrap(err).WithDebugError(err))
	case errors.Is(err, ErrSignInMachineChanged):
		return SignInState{}, refusedGrant(causeSignInMachineChanged, oauth2.ErrInvalidGrant.WithHintf("%s's sign-in on this box key was made on another machine, and a sign-in belongs to the machine it was made on. Sign in again with `agent-secrets login`.", person).WithWrap(err).WithDebugError(err))
	case errors.Is(err, ErrSignInSubjectChanged):
		return SignInState{}, refusedGrant(causeSignInSubjectChanged, oauth2.ErrInvalidGrant.WithHintf("%s's sign-in on this box key was made by another Google account, and a sign-in belongs to the account that made it. Sign in again with `agent-secrets login`.", person).WithWrap(err).WithDebugError(err))
	}
	if err != nil {
		return SignInState{}, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	session.Extra[ClaimAccountIssuer] = oidc.CanonicalIssuer(issuer)
	session.Extra[ClaimAccountSubject] = subject
	createdAt, err := p.store.SignInCreatedAt(ctx, person, thumbprint)
	if err != nil {
		return SignInState{}, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	recordCredentialCreatedAt(session, createdAt)
	return state, nil
}

func (p *Provider) signInCredential(ctx context.Context, subjectTokenType string, session *oauthstore.ExchangeSession) error {
	person, _ := session.Extra[ClaimPerson].(string)
	subject, _, err := p.launcherSubject(subjectTokenType, session, session.GetDPoPJWKThumbprint())
	if err != nil {
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	id, err := oauthstore.LockHeldCredential(ctx, subject)
	switch {
	case errors.Is(err, oauthstore.ErrNoCredentialHeld):
		return refusedGrant(causeNoCredentialHeld, oauth2.ErrInvalidGrant.WithHintf("%s's sign-in on this machine holds no launcher credential yet, and a read trade makes none. Sign in with `agent-secrets login` first.", person).WithWrap(err).WithDebugError(err))
	case errors.Is(err, oauthstore.ErrCredentialEnded):
		return refusedGrant(causeCredentialLapsed, oauth2.ErrInvalidGrant.WithHintf("%s's sign-in on this machine holds a launcher credential that has lapsed, and a read trade renews none. One ordinary trade of the sign-in renews it, as `agent-secrets` makes; then trade for read again.", person).WithWrap(err).WithDebugError(err))
	case err != nil:
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	session.Extra[oauthwire.ExtraCredentialID] = id
	return nil
}

func (p *Provider) personCredential(ctx context.Context, r *http.Request, subjectTokenType string, session *oauthstore.ExchangeSession) (string, MachineCredential, error) {
	person, _ := session.Extra[ClaimPerson].(string)
	thumbprint := session.GetDPoPJWKThumbprint()
	key, err := proofKey(r, thumbprint)
	if err != nil {
		return "", MachineCredential{}, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	expires, ok := expiryOf(session.GetSubjectToken())
	if !ok {
		return "", MachineCredential{}, oauth2.ErrInvalidRequest.WithHint("The subject token names no expiry, so there is nothing to expire the sign-in's credential with.")
	}
	subject, host, err := p.launcherSubject(subjectTokenType, session, thumbprint)
	if err != nil {
		return "", MachineCredential{}, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	cred := MachineCredential{
		Subject:    subject,
		Service:    session.Fleet,
		Operator:   person,
		Host:       host,
		Thumbprint: thumbprint,
		JWK:        key,
		Expires:    expires,
	}
	id, err := p.exchange.MachineCredentials(ctx, cred)
	if err != nil {
		if errors.Is(err, ErrMachineKeyTaken) {
			return "", MachineCredential{}, refusedGrant(causeMachineKeyTaken, oauth2.ErrInvalidGrant.WithHint("Another live machine login holds the key this proof was signed with. A sign-in makes a box key of its own.").WithWrap(err).WithDebugError(err))
		}
		if errors.Is(err, ErrMachineKeyBindsReadToken) {
			return "", MachineCredential{}, refusedGrant(causeKeyBindsReadToken, oauth2.ErrInvalidGrant.WithHint(keyBindsReadTokenHint).WithWrap(err).WithDebugError(err))
		}
		return "", MachineCredential{}, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	if session.Extra == nil {
		session.Extra = map[string]any{}
	}
	session.Extra[oauthwire.ExtraCredentialID] = id
	return id, cred, nil
}

func (p *Provider) launcher(subjectTokenType string) identity.Launcher {
	tt, _, _ := p.exchange.Registry.TokenType(subjectTokenType)
	return tt.Launcher
}

func (p *Provider) launcherSubject(subjectTokenType string, session *oauthstore.ExchangeSession, thumbprint string) (subject, host string, err error) {
	_, registered, ok := p.exchange.Registry.TokenType(subjectTokenType)
	provider, writes := registered.(identity.LauncherProvider)
	if !ok || !writes {
		return "", "", fmt.Errorf("oauth: the token type %s mints a launcher credential and names no provider that writes its subject", subjectTokenType)
	}
	person, _ := session.Extra[ClaimPerson].(string)
	machine, _ := session.Extra[ClaimMachine].(string)
	trade := identity.Trade{TokenType: subjectTokenType, Subject: session.GetSubjectToken(), Actor: session.GetActorToken()}
	subject, host = provider.LauncherSubject(trade, exchange.Claims{Person: person, Actor: machine}, thumbprint)
	if subject == "" {
		return "", "", fmt.Errorf("oauth: the %s provider wrote no launcher subject for a trade of %s", registered.Kind(), subjectTokenType)
	}
	return subject, host, nil
}

func proofKey(r *http.Request, thumbprint string) (json.RawMessage, error) {
	header := r.Header.Get("DPoP")
	if header == "" || thumbprint == "" {
		return nil, fmt.Errorf("oauth: the exchange reached the machine's credential with no DPoP proof (%t) or no bound key (%t)", header != "", thumbprint != "")
	}
	proof, err := jose.ParseSigned(header, subjectTokenAlgorithms)
	if err != nil {
		return nil, fmt.Errorf("oauth: re-read the request's DPoP proof: %w", err)
	}
	if len(proof.Signatures) != 1 || proof.Signatures[0].Header.JSONWebKey == nil {
		return nil, fmt.Errorf("oauth: the request's DPoP proof carries %d signatures and no embedded key", len(proof.Signatures))
	}
	key := proof.Signatures[0].Header.JSONWebKey.Public()
	jkt, err := jwt.ThumbprintJWK(&key)
	if err != nil {
		return nil, fmt.Errorf("oauth: the thumbprint of the DPoP proof's key: %w", err)
	}
	if jkt != thumbprint {
		return nil, fmt.Errorf("oauth: the DPoP proof's key is %s and the request is bound to %s", jkt, thumbprint)
	}
	raw, err := json.Marshal(&key)
	if err != nil {
		return nil, fmt.Errorf("oauth: the DPoP proof's key as JSON: %w", err)
	}
	return raw, nil
}

func expiryOf(token map[string]any) (time.Time, bool) {
	switch value := token["exp"].(type) {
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

// registeredPodSession refuses an exchange whose claims name an instance (exchange.Claims.Instance,
// a pod uid) that no live registration names for the session the token would write under,
// reading oauthstore.Store.PodSessionRegistered in the exchange's own transaction. A registration
// counts only while it names a registrar, that registrar has not released it, and the session
// name is bound to that registrar: a name is bound for good to the daemon that first registered
// it (oauthstore.Store.RegisterPodSession refuses it to every other), so a pod trades under a name
// only when the daemon holding that name registered it. A row no registrar is named on, which a
// broker of the build before registrars wrote, is answered as no row is. An exchange whose claims
// carry no instance is not gated: a fixed-session entry's pod, a workflow run and a dev box each
// carry a name their configuration or their person decides, and nothing of theirs is registered.
//
// It is the second, independent rule beside the claim on the session name: the claim refuses
// another principal the name, an account pair, a declared handover or a key the holder enrolled
// under the name excepted (oauthstore.Store.SetSessionPairs, SetSessionHandovers,
// oauthstore.ExchangeClaim.Key), and this refuses another pod of the
// same principal, which the claim cannot tell apart because the name belongs to the account.
// A pod of a paired account or of a handover's target is held to it too. On admission it records
// the proved registrar on session, which a declared handover must match. It runs here rather
// than inside decide because a refusal raised through the
// library's store hook arrives as invalid_request, and this one is invalid_grant: the subject
// token is sound and it is the broker's state that refuses it, exactly as the claim refuses a
// session name another principal holds and the caller may not take.
//
// Its error_description begins oauthwire.PodSessionNotRegistered and a colon, in place of the
// library's stock invalid_grant text, because unlike every other invalid_grant a later trade can
// cure it: a pod's trade can reach the broker before its registration does (its daemon registers
// at the claim, a session's watch at the pod's creation, and either registrar can be down for
// minutes), so both clients read these words as a refusal to trade again on rather than a final
// one.
//
// A registration that names a key (the thumbprint the registrar sent, which the Legion daemon
// sends for each role's own agent-secrets key) admits only an exchange whose DPoP proof is of that
// key, and refuses one proved with another invalid_grant, naming the session. The roles of one
// issue pod read one exchange token and are registered for one pod uid, so this is what keeps a
// role holding the pod's token and a key of its own from trading for a sibling role's session. A
// registration that names none is the pod's, as a session watch registers a session pod's one
// session. Its token keeps the ordinary or read scope, but cannot gain issue-create.
//
// That refusal is the one trade here that is the attack the key exists to stop, so it logs a WARN
// line of its own naming the principal, the pod, the session, the key the registration is bound to
// and the key the trade proved: writeError logs only a server error, and without the line the
// refusal reads in the log as an expired grant or a registration not yet written does.
//
// A registration its registrar released is refused invalid_grant with the library's own
// description, never oauthwire.PodSessionNotRegistered: no later trade cures it, since only the
// registrar's own next write of that pod and name makes the registration live again. Its hint
// names the session and nothing of who released it, because no exchange refusal names another
// daemon: the pod asking is not that daemon's, and a private project's daemon account carries
// the project's name. It logs a WARN line naming the principal, the pod, the session and the
// registrar, which the operator reads and the pod does not.
//
// A live registration written by a daemon other than the one the session name is bound to, or of
// a name bound to none, is refused invalid_grant with a description beginning
// oauthwire.SessionNameNotThisRegistrars and a colon, never oauthwire.PodSessionNotRegistered: no
// later trade cures it, so both clients read it as final. A name another daemon holds is that
// daemon's for good, so only that daemon's registration of the pod would admit it. No route of
// this build writes a live row of a name bound to none, since the route binds the name in the
// transaction that writes the row; only a hand edit of the database, a row written or a binding
// deleted by hand, makes one, and only a registration that binds the name to the pod's registrar
// admits the pod. Each case logs a WARN line of its own and has a hint of its own. Each hint names
// the session and neither names a daemon, for the reason the released refusal names no daemon.
// Each WARN line names the principal, the pod, the session and the registrar that wrote the
// registration, and the line of a name another daemon holds names the holder too; the operator
// reads them and the pod does not.
func (p *Provider) registeredPodSession(ctx context.Context, request oauth2.Requester, session *oauthstore.ExchangeSession) error {
	if session.Instance == "" {
		return nil
	}
	name, _ := session.Extra[ClaimSession].(string)
	presented := session.GetDPoPJWKThumbprint()
	registered, keyBound, err := p.store.PodSessionRegistered(ctx, session.Instance, name, presented)
	var bound *oauthstore.PodSessionBoundError
	var released *oauthstore.PodSessionReleasedError
	var notThisRegistrars *oauthstore.PodSessionNotThisRegistrarsError
	switch {
	case errors.As(err, &released):
		slog.Warn("broker: the token exchange refused a pod's trade under a registration its registrar released",
			"principal", session.Principal, "pod", session.Instance, "session", name, "registrar", released.Registrar)
		return refusedGrant(causePodReleased, oauth2.ErrInvalidGrant.WithHintf("Refused: this pod's registration for session '%s' was released; a pod trades only under a registration its registrar has not released.", name))
	case errors.As(err, &notThisRegistrars):
		refused := oauth2.ErrInvalidGrant.WithDescription(oauthwire.SessionNameNotThisRegistrars + ":")
		if notThisRegistrars.Holder == "" {
			slog.Warn("broker: the token exchange refused a pod's trade under a session name bound to no daemon",
				"principal", session.Principal, "pod", session.Instance, "session", name,
				"registrar", notThisRegistrars.Registrar)
			return refusedGrant(causeSessionNoDaemon, refused.WithHintf("The session name '%s' is bound to no daemon: a pod trades only under a session name the daemon that registered it holds.", name))
		}
		slog.Warn("broker: the token exchange refused a pod's trade under a session name another daemon holds",
			"principal", session.Principal, "pod", session.Instance, "session", name,
			"registrar", notThisRegistrars.Registrar, "holder", notThisRegistrars.Holder)
		return refusedGrant(causeSessionOtherDaemon, refused.WithHintf("The session name '%s' belongs to another daemon: a pod trades only under a session name the daemon that registered it holds.", name))
	case errors.As(err, &bound):
		slog.Warn("broker: the token exchange refused a pod's trade proved with a key other than the one its registration for the session is bound to",
			"principal", session.Principal, "pod", session.Instance, "session", name,
			"bound_thumbprint", bound.Bound, "presented_thumbprint", presented)
		return refusedGrant(causePodKeyBound, oauth2.ErrInvalidGrant.WithHintf("Refused: this pod's registration for session '%s' is bound to another key; a role trades only for its own session.", name))
	case err != nil:
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	if registered == "" {
		return refusedGrant(causePodNotRegistered, oauth2.ErrInvalidGrant.WithDescription(oauthwire.PodSessionNotRegistered+":").
			WithHintf("No registration says this pod may write under the session name '%s'. A pod writes under a session name its deployment registered for it.", name))
	}
	session.Registrar = registered
	if keyBound && session.IssueCreateEligible {
		request.GrantScope(oauthwire.ScopeIssueCreate)
	}
	return nil
}

func (p *Provider) audience(tt identity.TokenType, subjectToken map[string]any) error {
	if hasAudience(subjectToken["aud"], tt.Audience) {
		return nil
	}
	issuer := tt.Issuer
	if len(tt.Issuers) > 0 {
		issuer, _ = subjectToken["iss"].(string)
	}
	return fmt.Errorf("the subject token was not minted for %s, which is the audience this broker accepts from %s", tt.Audience, issuer)
}

func hasAudience(claim any, want string) bool {
	switch audience := claim.(type) {
	case string:
		return audience == want
	case []string:
		return slices.Contains(audience, want)
	case []any:
		for _, entry := range audience {
			if text, ok := entry.(string); ok && text == want {
				return true
			}
		}
	}
	return false
}
