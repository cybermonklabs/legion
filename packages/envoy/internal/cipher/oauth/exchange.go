package oauth

import (
	"context"
	"crypto/ecdsa"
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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/answer"
	"github.com/sjawhar/envoy/internal/cipher/dispatchread"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/hold"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/jws"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/ratelimit"
)

const tokenTypeAccessToken = oauthwire.SubjectTokenTypeAccessToken

const (
	FormSubjectTokenType = "subject_token_type"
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
	// Logins tells Dispatch which projects an agent holds a login for. Nil tells it nothing.
	Logins        *projectaccess.Logins
	Hold          *hold.Gate
	Clock         clock.Clock
	Introspectors map[identity.Account][]identity.Account
	// Member tells for the word member of a token's rights whether its person is a full or a limited member
	// (projectaccess.Members). It is nil on a broker that has neither Dispatch to ask nor a Workspace domain,
	// whose tokens of a person have no word.
	Member func(context.Context, string) (rights.Member, error)
	// PaneRegistrars is BROKER_PANE_REGISTRARS: the machine identities whose daemons may register
	// pane sessions at POST /v1/oauth/exchange/pane-sessions (PaneRegistrar), each spelled as the
	// setting names it and compared by its own kind's provider's principal. Nil lists none, so
	// every registration is refused.
	PaneRegistrars []identity.Account
	// SessionMoveLegacyAccount is BROKER_LEGACY_SESSION_MOVE_ACCOUNT: the bare Kubernetes
	// service-account subject whose live session-name binding an attested person's pod may take,
	// and whose keyed Envoy registration that pod's write token may name. "" moves nothing.
	SessionMoveLegacyAccount string
	// KeysReadLimit and DispatchReadLimit replace exchangeReadLimit when positive, for a test of
	// the keys deadline or of a Dispatch read that must not wait 3 s; no deployment sets them.
	KeysReadLimit     time.Duration
	DispatchReadLimit time.Duration
	// ExchangeFromRoles is a broker whose role front decides the exchange family
	// (BROKER_ROLE_FRONT, BROKER_ROLE_FRONT_FAMILIES). The exchange entries that delegation and a
	// registered session's LegionOwner still read can then only refuse: a delegated token acts for
	// the person the daemon's token acts for, whom Dispatch named at the daemon's exchange, and a
	// registrar's entry names LegionOwner only for a session of that entry's project.
	ExchangeFromRoles bool
}

func (c *ExchangeConfig) lifetimeClock() clock.Clock {
	if c.Clock == nil {
		return clock.Real()
	}
	return c.Clock
}

func readLimit(limit time.Duration) time.Duration {
	if limit > 0 {
		return limit
	}
	return exchangeReadLimit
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

func (c ExchangeConfig) introspectorsOf(principal string) []string {
	for account, readers := range c.Introspectors {
		if provider, known := c.Registry.Provider(account.Kind); !known || provider.Principal(account.Address) != principal {
			continue
		}
		names := make([]string, len(readers))
		for i, reader := range readers {
			names[i] = introspectorName(reader)
		}
		return names
	}
	return nil
}

// introspectorName spells a reader as oauthwire.Claims.Introspectors holds it and the
// introspection's refusal line names it, a listed caller's account or the NATS auth service's
// reader alike: its kind, a colon and its address, so readers of two kinds never spell one string.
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
		if token.Claims != nil && endless(token.Claims.ToMapClaims()) {
			return nil, errors.New("oauth: a subject token whose exp is null, 0 or after the year 9999 is refused")
		}
		return keys.Key(ctx, token.KeyID, string(token.SignatureAlgorithm))
	}
}

// lastExpiry is the last second of the year 9999 in UTC, the last that RFC 3339 text in UTC can name.
const lastExpiry = 253402300799

// endless reports whether claims name an exp that the exchange refuses before it looks for a key. That is
// one that is null, that becomes 0 in whole seconds (as 0.5 does) or that is read as a time after
// lastExpiry. An exp that is absent, that is no number or that has passed is left to the checks that
// follow. So is a number such as 1e19 that overflows to a negative time, as it can on amd64.
func endless(claims jwt.MapClaims) bool {
	_, named := claims["exp"]
	exp, err := claims.GetExpirationTime()
	return named && err == nil && (exp.Int64() == 0 || exp.Int64() > lastExpiry)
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

func exchangeKeysContext(ctx context.Context, arm oidc.WaitArm, limit time.Duration) context.Context {
	var deadline context.Context
	var cancel context.CancelFunc
	if arm == nil {
		deadline, cancel = projectaccess.ReadContext(ctx, limit, exchangeReadReserve)
	} else {
		deadline, cancel = arm(ctx, limit)
	}
	context.AfterFunc(ctx, cancel)
	return oidc.WithKeysDeadline(ctx, deadline)
}

type exchangeTypes struct {
	oauth2.RFC8693ConfigProvider
	exchange ExchangeConfig
}

func (c exchangeTypes) GetRFC8693TokenTypes(ctx context.Context) map[string]oauth2.RFC8693TokenType {
	return c.exchange.tokenTypes(exchangeKeysContext(ctx, c.exchange.KeysWaitArm, readLimit(c.exchange.KeysReadLimit)))
}

func (c ExchangeConfig) customJWTTypeFactory(config oauth2.Configurator, storage, strategy any) any {
	handler := compose.RFC8693CustomJWTTypeFactory(config, storage, strategy).(*rfc8693.CustomJWTTypeHandler)
	handler.Config = exchangeTypes{RFC8693ConfigProvider: handler.Config, exchange: c}
	return handler
}

func (p *Provider) exchangeGrant(w http.ResponseWriter, r *http.Request, trade func(context.Context, map[string]any) error) {
	ctx := accesscount.Track(r.Context())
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
	var subjectClaims oauthwire.Claims
	if subjectTokenType == tokenTypeAccessToken {
		var readErr error
		subjectClaims, readErr = oauthwire.ReadClaims(session.GetSubjectToken())
		if readErr != nil {
			p.writeError(ctx, w, request, oauth2.ErrServerError.WithWrap(readErr).WithDebugError(readErr))
			return
		}
		if !p.dispatchSignIn && subjectClaims.DispatchScopes != nil {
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
		if _, err := p.decide(ctx, request, session.GetSubjectToken(), subjectClaims); err != nil {
			p.writeError(ctx, w, request, err)
			return
		}
	}
	decided := session.Decided
	holder, err := p.holderKey(ctx, r, subjectTokenType, session, read)
	if err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	expectProjects(ctx, decided.Projects)
	held := p.heldRefusal(ctx, decided.Person)
	asking := ctx
	if held == nil {
		asking = projectaccess.OrKeptPublic(ctx)
	}
	if p.exchange.Projects != nil && sharedLogin(subjectTokenType, decided) {
		decided.Projects = p.publicProjects(ctx, session.Principal, decided)
	} else if err := p.projectAccess(asking, subjectTokenType, session.Principal, decided); err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	if err := p.actingMachine(ctx, session, decided); err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	proved := session.GetDPoPJWKThumbprint()
	keyHolder, heldFor, err := p.enrolledKeyHolder(ctx, subjectTokenType, session.Principal, decided, proved)
	if err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	decided.HeldFor = heldFor
	var noWord string
	if !placeholderTrade {
		if decided.Member, noWord, err = p.memberWord(ctx, request.GetRequestForm(), decided, keyHolder); err != nil {
			p.writeError(ctx, w, request, err)
			return
		}
	}
	limited, err := p.limitedSignIn(ctx, subjectTokenType, decided)
	if err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	if limited && (read || placeholderTrade) {
		p.writeError(ctx, w, request, oauth2.ErrInvalidRequest.WithHintf("The sign-in names no project, and its person %s is a restricted member, who sees only the projects that name them: set AGENT_SECRETS_PROJECTS to those that this session works on, or send them as '%s'.", decided.Person, oauthwire.FormProjects))
		return
	}
	samePerson, err := p.samePersonHolder(ctx, subjectTokenType, session.Principal, decided)
	if err != nil {
		p.writeError(ctx, w, request, err)
		return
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
	if err := p.admitTrade(txCtx, subjectTokenType, session); err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	if err := p.holdAccess(txCtx, decided); err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	if subjectTokenType == tokenTypeAccessToken {
		if err := p.liveCredential(txCtx, subjectClaims.CredentialID); err != nil {
			p.writeError(ctx, w, request, err)
			return
		}
		if err := p.approverAccount(txCtx, &decided, subjectClaims.CredentialID); err != nil {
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
		credentialID, credential, err = p.machineCredential(txCtx, r, subjectTokenType, session, &decided)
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
		signIn, err = p.personSignIn(txCtx, subjectTokenType, session, &decided, approve)
		if err != nil {
			p.writeError(ctx, w, request, err)
			return
		}
		if read {
			err = p.signInCredential(txCtx, subjectTokenType, session, &decided)
		} else {
			credentialID, credential, err = p.personCredential(txCtx, r, subjectTokenType, session, &decided)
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
	if err := p.registeredPodSession(txCtx, request, session, decided.Session); err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	switch {
	case session.Instance != "":
		decided.Registration = registrationRecord("pod", session.Instance, decided.Session)
		decided.LegionOwner = legionOwnerOf(p.exchange, p.exchange.Registry.PodPrincipal(session.Registrar), decided.Projects)
	case subjectTokenType == oauthwire.SubjectTokenTypePaneSession:
		decided.Registration = registrationRecord("pane", session.Principal, decided.Session)
		decided.LegionOwner = legionOwnerOf(p.exchange, session.Principal, decided.Projects)
	}
	var placeholderAnswer map[string]any
	var resp oauth2.AccessResponder
	switch {
	case placeholderTrade && resultTrade(decided):
		placeholderAnswer, err = p.grantResult(txCtx, request, session, decided)
	case placeholderTrade:
		placeholderAnswer, err = p.grantApprove(txCtx, session, decided, subjectTokenType, credentialID)
	default:
		session.SetClaims(decided)
		if holder != "" {
			session.SetDPoPJWKThumbprint(holder)
		}
		resp, err = p.oauth.NewAccessResponse(txCtx, request)
	}
	if err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	if limited {
		if err := p.store.EndAccessTokens(txCtx, request.GetID()); err != nil {
			p.writeError(ctx, w, request, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
			return
		}
		resp.SetExtra(oauthwire.ExtraProjectsRequired, true)
	}
	taken, fixed, err := p.claimSession(txCtx, session, decided, keyHolder, proved, samePerson, subjectTokenType == oauthwire.SubjectTokenTypePaneSession)
	if err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	if err := p.store.Commit(txCtx); err != nil {
		p.writeError(ctx, w, request, oauth2.ErrServerError.WithWrap(err).WithDebugError(err))
		return
	}
	committed = true
	logSessionClaim(decided.Session, session.Principal, session.Registrar, decided.SandboxUID, taken, fixed)
	logNoWord(ctx, decided.Session, noWord)
	if placeholderTrade {
		if resultTrade(decided) {
			p.tellLogin(ctx, decided)
		}
		writeOAuthJSON(w, http.StatusOK, placeholderAnswer)
		return
	}
	stateAuthority(resp, request, decided)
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
	if asked := session.RequestedProjects; len(asked) > 0 && sharedLogin(subjectTokenType, decided) {
		resp.SetExtra(oauthwire.ExtraIssuedProjects, asked)
		resp.SetExtra(oauthwire.ExtraProjects, decided.Projects)
	}
	if err := p.tellPath(ctx, request, resp); err != nil {
		p.writeError(ctx, w, request, err)
		return
	}
	p.tellLogin(ctx, decided)
	p.oauth.WriteAccessResponse(ctx, w, request, resp)
}

// tellLogin tells Dispatch of the login that decided gives, once the broker has committed it and right before
// it hands it out: a trade that is refused is told to nobody, and no other holder can use the session's name.
// A trade for the approve placeholder is not told either, since its grant names no project (grantApprove).
func (p *Provider) tellLogin(ctx context.Context, decided oauthwire.Claims) {
	login, names := oauthwire.IssuedLoginOf(decided)
	if p.exchange.Logins == nil || !names {
		return
	}
	telling, cancel := projectaccess.ReadContext(ctx, 0, exchangeReadReserve)
	defer cancel()
	p.exchange.Logins.Tell(telling, login)
}

func stateAuthority(response oauth2.AccessResponder, request oauth2.Requester, claims oauthwire.Claims) {
	authority, err := oauthwire.Authority(claims, request.GetGrantedScopes())
	if err != nil {
		slog.Error("broker: a token was answered without its authority, so its session can send to no role", "session", claims.Session, "error", err)
		return
	}
	response.SetExtra(oauthwire.ExtraAuthority, authority)
}

// expectProjects has the decision of ctx read the counts of projects with the first one that it reads.
func expectProjects(ctx context.Context, projects []string) {
	for _, project := range projects {
		accesscount.From(ctx).Expect(accesscount.Project(project))
	}
}

// limitedSignIn says whether a person signs in for no project and Dispatch answers, or last answered,
// that they are a limited member. Such a trade gets a token that has ended, since one without a project
// is nothing for a limited member, and its answer says so (oauthwire.ExtraProjectsRequired). It is not
// refused: a client that names no project here uses only the launcher credential of the trade, and names
// the projects as it enrolls a session. It is refused where the kind that the broker keeps for the person
// cannot be read (projectaccess.ErrKeptUnread).
func (p *Provider) limitedSignIn(ctx context.Context, subjectTokenType string, decided oauthwire.Claims) (bool, error) {
	if !p.signIn(subjectTokenType) || len(decided.Projects) > 0 || p.exchange.Projects == nil {
		return false, nil
	}
	read, cancel := projectaccess.ReadContext(ctx, readLimit(p.exchange.DispatchReadLimit), exchangeReadReserve)
	defer cancel()
	err := projectaccess.ListAllowed(read, p.exchange.Projects, decided.Person, nil)
	if errors.Is(err, projectaccess.ErrKeptUnread) {
		return false, kindRefusal(oauth2.ErrTemporarilyUnavailable.WithHint("Dispatch could not be asked what kind of member the person who signs in is, so this broker cannot tell whether the token must name its projects; try again."), err)
	}
	return errors.Is(err, projectaccess.ErrListRequired) || errors.Is(err, projectaccess.ErrKeptLimited), nil
}

// holdAccess is the first statement of a trade's transaction after the lock of the ends
// (oauthstore.Store.HoldAccess).
func (p *Provider) holdAccess(tx context.Context, claims oauthwire.Claims) error {
	err := p.store.HoldAccess(tx, claims)
	if errors.Is(err, accesscount.ErrMoved) {
		return oauth2.ErrTemporarilyUnavailable.WithHint("Access to a project was lost while this request was decided; try again.").WithWrap(err).WithDebugError(err)
	}
	if err != nil {
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	return nil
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

func logSessionClaim(name, principal, registrar, sandbox string, take oauthstore.SessionTake, fixed bool) {
	switch {
	case take.Enrollment != "":
		slog.Info("broker: the token exchange wrote under a session name with the key of its holder's own enrollment of it",
			"session", name, "holder", take.Holder, "principal", principal, "enrollment", take.Enrollment)
	case take.HandedOver:
		slog.Info("broker: the token exchange handed a session name over as BROKER_SESSION_HANDOVERS declares",
			"session", name, "from", take.From, "to", principal, "registrar", registrar)
	case take.Moved && oauthstore.HeldByOIDCAccount(take.From) != oauthstore.HeldByOIDCAccount(principal):
		slog.Info("broker: a registered instance took its session name from the account its registrar moved the session from",
			"session", name, "from", take.From, "to", principal, "registrar", registrar)
	case take.Moved:
		slog.Info("broker: an attested person's pod took a legacy session name",
			"session", name, "from", take.From, "to", principal, "sandbox_uid", sandbox)
	case take.From != "" && fixed:
		slog.Warn("broker: the token exchange took a session name the configuration fixes from its holder",
			"session", name, "from", take.From, "to", principal)
	case take.From != "" && oauthstore.SignInOfPerson(take.From, principal):
		slog.Warn("broker: the token exchange took a session name from a Dispatch sign-in of its own person",
			"session", name, "from", take.From, "to", principal)
	case take.SamePerson:
		slog.Info("broker: the token exchange took a session name for a pane from another machine of the pane's person",
			"session", name, "from", take.From, "to", principal)
	case take.From != "":
		slog.Warn("broker: the token exchange took a session name from the account paired with its own",
			"session", name, "from", take.From, "to", principal)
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
	holder, err := p.holderProofs.ValidateDPoPProof(ctx, r.Method, oauth2.RequestURL(r), proofs[0], p.holderNonce)
	if errors.Is(err, oauth2.ErrServerError) {
		return "", err
	}
	if err != nil {
		return "", oauth2.ErrInvalidRequest.WithHint(holderProofRefused).WithWrap(err).WithDebugError(err)
	}
	if holder.Thumbprint == session.GetDPoPJWKThumbprint() {
		return "", oauth2.ErrInvalidRequest.WithHint("The DPoP-Holder proof is signed with the key the DPoP proof is signed with, and the holder's key is a key of its own.")
	}
	return holder.Thumbprint, nil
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
func (p *Provider) decide(ctx context.Context, request oauth2.Requester, subjectToken map[string]any, subjectClaims oauthwire.Claims) (string, error) {
	session, ok := request.GetSession().(*oauthstore.ExchangeSession)
	if !ok {
		return "", oauth2.ErrServerError.WithDebugf("the exchange ran on a %T session", request.GetSession())
	}
	form := request.GetRequestForm()
	projects, err := oauthwire.ParseProjects(form.Get(oauthwire.FormProjects))
	if err != nil {
		return "", oauth2.ErrInvalidRequest.WithHintf("The '%s' parameter was refused: %s.", oauthwire.FormProjects, err).WithWrap(err).WithDebugError(err)
	}
	session.RequestedProjects = projects
	expectProjects(ctx, projects)
	read := oauthstore.NarrowedRequest(request)
	cut, err := readCut(form, read, request.GetRequestedAt())
	if err != nil {
		return "", err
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
		session.Origin = oauthstore.Origin{Own: oauthstore.OwnPane}
	case tokenTypeAccessToken:
		approver, _ := subjectToken["sub"].(string)
		kind, refused := p.approverKind(ctx, approver)
		if refused != nil {
			return "", refused
		}
		claims, err = p.exchange.Registry.Policy().Machine(subjectClaims.CredentialID, approver, name, projects, kind, subjectClaims.DispatchScopes)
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
			session.Origin, err = p.platformOrigin(subjectTokenType, subjectToken)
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
	if errors.Is(err, identity.ErrRoleRefused) {
		return "", oauth2.ErrAccessDenied.WithHintf("The subject token was refused: %s.", err).WithWrap(err).WithDebugError(err)
	}
	if err != nil {
		return "", oauth2.ErrInvalidRequest.WithHintf("The subject token was refused: %s.", err).WithWrap(err).WithDebugError(err)
	}
	if claims.OwnerOf != "" {
		owner, refused := p.projectOwner(ctx, claims.OwnerOf)
		if refused != nil {
			return "", refused
		}
		claims.Person, claims.Service = owner, ""
	}
	if claims.Session == oauthwire.DispatchJudge || claims.Service == oauthwire.DispatchJudge {
		if subjectTokenType != oauthwire.SubjectTokenTypeKubernetes ||
			claims.Session != oauthwire.DispatchJudge || claims.Service != oauthwire.DispatchJudge ||
			claims.Scope != exchange.ProjectScopeNone || claims.Person != "" || len(claims.Projects) != 0 {
			return "", oauth2.ErrInvalidRequest.WithHint("The dispatch-judge session and service are reserved for the broker's Kubernetes read account.")
		}
	}
	expectProjects(ctx, claims.Projects)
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
	written := oauthwire.Claims{
		Session: claims.Session, Person: claims.Person, PersonPod: claims.PersonPod, Service: claims.Service, Machine: claims.Actor,
		Introspectors: p.exchange.introspectorsOf(claims.Principal),
		CredentialID:  subjectClaims.CredentialID, RecordID: subjectClaims.RecordID, Operator: subjectClaims.Operator, Host: subjectClaims.Host,
		DispatchScopes: subjectClaims.DispatchScopes, Act: subjectClaims.Act,
	}
	if claims.PersonPod {
		written.SandboxUID = claims.SandboxUID
	}
	// An OIDC issuer's token names the instance its session is registered for, which Dispatch
	// holds the session's current workload to; a Kubernetes pod's uid is no workload Dispatch
	// records, so the claim is that token type's alone.
	if subjectTokenType == oauthwire.SubjectTokenTypeJWT {
		written.Instance = claims.Instance
	}
	if claims.PersonPod && claims.SandboxUID != "" && !read && claims.Session == name {
		written.PriorRegistration = movePriorRegistration(claims.PriorRegistrationAnnotation, p.exchange.SessionMoveLegacyAccount)
	}
	if err := writeProjectScope(request, &written, claims, read); err != nil {
		return "", err
	}
	session.IssueCreateEligible = claims.IssueCreate && !read
	if !cut.IsZero() {
		written.AsOf = cut.UTC().Format(cutLayout)
	}
	session.Decided = written
	if err := placeholderDecision(request.GetRequestForm(), claims); err != nil {
		return "", err
	}
	return claims.Principal, nil
}

func sharedLogin(subjectTokenType string, decided oauthwire.Claims) bool {
	return (decided.PersonPod || subjectTokenType == tokenTypeAccessToken) &&
		(decided.ProjectScope == oauthwire.ProjectScopePerson || decided.ProjectScope == oauthwire.ProjectScopeReadPerson)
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

func writeProjectScope(request oauth2.Requester, written *oauthwire.Claims, claims exchange.Claims, read bool) error {
	if (claims.CI != nil) != (claims.Scope == exchange.ProjectScopeResults) {
		return oauth2.ErrServerError.WithDebugf("the exchange decided project scope %d (%s) with a run (%t), and a run goes beside the results scope alone", int(claims.Scope), claims.Scope, claims.CI != nil)
	}
	if claims.IssueCreate && (claims.Consented != nil || claims.Scope != exchange.ProjectScopeNamed || len(claims.Projects) != 1 || claims.Person == "" || claims.LegionStatus) {
		return oauth2.ErrServerError.WithDebugf("the exchange decided %s beside project scope %d (%s), %d projects, person %t, consented %t, %s %t for %s, and this broker grants %s to a named single-project person-backed token without %s alone",
			oauthwire.ScopeIssueCreate, int(claims.Scope), claims.Scope, len(claims.Projects), claims.Person != "", claims.Consented != nil, oauthwire.ScopeLegionStatus, claims.LegionStatus, claims.Principal, oauthwire.ScopeIssueCreate, oauthwire.ScopeLegionStatus)
	}
	if claims.Consented != nil {
		if claims.Scope != exchange.ProjectScopePerson || claims.Person == "" {
			return oauth2.ErrServerError.WithDebugf("a Dispatch sign-in claim is not person scoped for %s", claims.Principal)
		}
		written.ProjectScope = oauthwire.ProjectScopeConsented
		written.Projects = storedProjects(claims.Projects)
		written.LegacyProject, written.CI = "", nil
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
	var run *oauthwire.CIRun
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
		run = claims.CI
		request.GrantScope(oauthwire.ScopeResults)
	case exchange.ProjectScopePublic:
		word = oauthwire.ProjectScopePublic
	case exchange.ProjectScopeDeploys:
		if read {
			return oauth2.ErrInvalidScope.WithHintf("A deploy entry's run is granted the scope %s alone, and its trade may not ask for the scope %s.", oauthwire.ScopeDeploys, oauthwire.ScopeRead)
		}
		if len(claims.Projects) > 0 {
			return oauth2.ErrServerError.WithDebugf("the exchange decided project scope %s with the projects %s for %s, and a deploy token names no project", claims.Scope, oauthwire.JoinProjects(claims.Projects), claims.Principal)
		}
		word = oauthwire.ProjectScopeDeploys
		request.GrantScope(oauthwire.ScopeDeploys)
	default:
		return oauth2.ErrServerError.WithDebugf("the exchange decided project scope %d (%s) for %s, which this broker writes no word for", int(claims.Scope), claims.Scope, claims.Principal)
	}
	if read {
		if narrowed == "" {
			return oauth2.ErrServerError.WithDebugf("the exchange narrowed a token of project scope %s for %s, which has no narrowed word", claims.Scope, claims.Principal)
		}
		word = narrowed
	}
	written.ProjectScope, written.CI = word, run
	if read || claims.Scope == exchange.ProjectScopeNone {
		request.GrantScope(oauthwire.ScopeRead)
	}
	if read && claims.Scope == exchange.ProjectScopePerson && claims.Person != "" {
		request.GrantScope(oauthwire.ScopePerson)
	}
	if claims.LegionStatus && !read {
		request.GrantScope(oauthwire.ScopeLegionStatus)
	}
	written.Projects = storedProjects(claims.Projects)
	written.LegacyProject = ""
	if !read && claims.Scope == exchange.ProjectScopeNamed && len(claims.Projects) == 1 {
		written.LegacyProject = claims.Projects[0]
	}
	return nil
}

func storedProjects(projects []string) []string {
	if projects == nil {
		return []string{}
	}
	return projects
}

func refusedByDispatch(err error) error {
	return oauth2.ErrServerError.WithHint("Dispatch refused the broker's own account token (BROKER_PROJECT_ACCESS_TOKEN_FILE), or the broker could not read that file, so this broker cannot check the token's projects: its operator mounts the file and lists the broker's account as one Dispatch answers.").WithWrap(err).WithDebugError(err)
}

func unreadKind(refusal *oauth2.RFC6749Error, err error) error {
	unread := &projectaccess.UnreadKindError{Err: err}
	return refusal.WithWrap(unread).WithDebugError(unread)
}

func unknownMemberKind(err error) error {
	return unreadKind(oauth2.ErrServerError.WithHint("Dispatch answered a member kind this broker does not know for the token's person, so this broker cannot tell whether the token must name its projects: its operator runs a broker that knows that kind."), err)
}

// kindRefusal refuses a trade that needs a person's member kind, which err says could not be read.
// It answers with unreachable where a later try can end otherwise. That holds for a person whom Dispatch last
// called a restricted member, whatever it answers now (projectaccess.ErrKeptLimited).
func kindRefusal(unreachable *oauth2.RFC6749Error, err error) error {
	switch {
	case errors.Is(err, dispatchread.ErrBrokerRefused):
		return refusedByDispatch(err)
	case errors.Is(err, projectaccess.ErrUnknownMemberKind) && !errors.Is(err, projectaccess.ErrKeptLimited):
		return unknownMemberKind(err)
	}
	return unreadKind(unreachable, err)
}

func dispatchUnreachable(err error) error {
	return oauth2.ErrTemporarilyUnavailable.WithHint("Dispatch could not be asked whether the token's person sees the projects it names; try again.").WithWrap(err).WithDebugError(err)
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

func (p *Provider) approverKind(ctx context.Context, approver string) (exchange.ApproverKind, error) {
	if strings.TrimSpace(approver) == "" {
		return exchange.ApproverUnknown, nil
	}
	if p.exchange.Projects == nil {
		return exchange.ApproverUnrestricted, nil
	}
	read, cancel := projectaccess.ReadContext(ctx, readLimit(p.exchange.DispatchReadLimit), exchangeReadReserve)
	kind, err := p.exchange.Projects.MemberKind(read, approver)
	cancel()
	if err != nil {
		return exchange.ApproverUnknown, kindRefusal(oauth2.ErrTemporarilyUnavailable.WithHint("Dispatch could not be asked what kind of member the machine login's approver is, so this broker cannot tell whether the token is held to one project; try again."), err)
	}
	switch kind {
	case projectaccess.MemberRestricted:
		return exchange.ApproverRestricted, nil
	case projectaccess.MemberFull, projectaccess.MemberNone:
		return exchange.ApproverUnrestricted, nil
	}
	return exchange.ApproverUnknown, unknownMemberKind(projectaccess.ErrUnknownMemberKind)
}

// projectOwner is the owner Dispatch names for project (projectaccess.Answer.Owner), whom a pod's
// token acts for where its exchange-<project> role gives it its scope (exchange.Claims.OwnerOf). It
// fails closed: a broker that asks Dispatch nothing, a project Dispatch does not hold and a project
// it names no owner of are refused access_denied, and a Dispatch that does not answer in time
// temporarily_unavailable, since no list names the person any longer.
func (p *Provider) projectOwner(ctx context.Context, project string) (string, error) {
	if p.exchange.Projects == nil {
		return "", oauth2.ErrAccessDenied.WithHintf("This broker asks Dispatch nothing, so it cannot read the owner of %s, whom a token of its %s%s role acts for.", project, identity.ExchangeRolePrefix, strings.ToLower(project))
	}
	read, cancel := projectaccess.ReadContext(ctx, readLimit(p.exchange.DispatchReadLimit), exchangeReadReserve)
	answer, err := p.exchange.Projects.Access(read, project, "")
	cancel()
	var missing *projectaccess.ProjectNotFoundError
	switch {
	case errors.As(err, &missing):
		return "", oauth2.ErrAccessDenied.WithHintf("Dispatch holds no project %s, so no owner of it is a token's person.", project).WithWrap(err).WithDebugError(err)
	case err != nil:
		return "", oauth2.ErrTemporarilyUnavailable.WithHintf("Dispatch could not be asked who owns %s, whom the token acts for; try again.", project).WithWrap(err).WithDebugError(err)
	case strings.TrimSpace(answer.Owner) == "":
		return "", oauth2.ErrAccessDenied.WithHintf("Dispatch names no owner of %s, so the token acts for no one.", project)
	}
	return answer.Owner, nil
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

func (p *Provider) projectAccess(ctx context.Context, subjectTokenType, principal string, decided oauthwire.Claims) error {
	person, name, projects := decided.Person, decided.Session, decided.Projects
	scope := oauthwire.BaseProjectScope(decided.ProjectScope)
	if person == "" {
		return nil
	}
	if projects == nil {
		return oauth2.ErrServerError.WithDebug("the exchange decided no list of projects")
	}
	access := p.exchange.Projects
	if (scope == oauthwire.ProjectScopeNamed && subjectTokenType != tokenTypeAccessToken) || scope == oauthwire.ProjectScopeResults {
		if access == nil {
			return nil
		}
		read, cancel := projectaccess.ReadContext(ctx, readLimit(p.exchange.DispatchReadLimit), exchangeReadReserve)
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
		case errors.Is(err, projectaccess.ErrKeptLimited):
			return dispatchUnreachable(err)
		case errors.Is(err, projectaccess.ErrUnknownMemberKind):
			return unknownMemberKind(err)
		case errors.Is(err, projectaccess.ErrUnchecked):
			slog.WarnContext(ctx, "broker: the token exchange goes on to mint an entry's token naming no project unchecked, since Dispatch could not be asked what kind of member its person is",
				"principal", principal, "session", name, "person", person, "error", err)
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
	read, cancel := projectaccess.ReadContext(ctx, readLimit(p.exchange.DispatchReadLimit), exchangeReadReserve)
	check := projectaccess.Visible
	if scope == oauthwire.ProjectScopeNamed {
		read, check = projectaccess.Fresh(read), projectaccess.VisiblePublic
	}
	err := check(read, access, person, projects)
	cancel()
	var unseen *projectaccess.NotVisibleError
	var private *projectaccess.NotPublicError
	switch {
	case err == nil:
		return nil
	case errors.As(err, &unseen):
		return oauth2.ErrInvalidRequest.WithHintf("The token names a project its person cannot see: %s.", unseen.Project).WithWrap(err).WithDebugError(err)
	case errors.As(err, &private):
		return oauth2.ErrInvalidRequest.WithHintf("The token names the private project %s, and a restricted member's machine login names a public one; set AGENT_SECRETS_PROJECTS to a public project this session works on.", private.Project).WithWrap(err).WithDebugError(err)
	case errors.Is(err, dispatchread.ErrBrokerRefused):
		return refusedByDispatch(err)
	default:
		return dispatchUnreachable(err)
	}
}

func (p *Provider) publicProjects(ctx context.Context, principal string, decided oauthwire.Claims) []string {
	read, cancel := projectaccess.ReadContext(ctx, readLimit(p.exchange.DispatchReadLimit), exchangeReadReserve)
	defer cancel()
	public, err := projectaccess.PublicNow(read, p.exchange.Projects, decided.Person, decided.Projects)
	if err != nil {
		slog.WarnContext(ctx, "broker: the token exchange leaves each project out of an automatic login's token about which Dispatch gave no answer",
			"principal", principal, "session", decided.Session, "person", decided.Person, "error", err)
	}
	return public
}

const admittedLifetime = 5 * time.Minute

func (p *Provider) actingMachine(ctx context.Context, session *oauthstore.ExchangeSession, decided oauthwire.Claims) error {
	session.ActorPrincipal, session.AdmittedUntil = "", time.Time{}
	actor := session.GetActorToken()
	if decided.Machine == "" || actor == nil {
		return nil
	}
	name := decided.Session
	own := oauth2.NewAccessRequest(oauthstore.NewExchangeSession())
	own.Form = url.Values{FormSubjectTokenType: {oauthwire.SubjectTokenTypeGoogle}, oauthwire.FormSession: {name}}
	machine := own.GetSession().(*oauthstore.ExchangeSession)
	principal, err := p.decide(ctx, own, actor, oauthwire.Claims{})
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
	until, err := p.heldUntil(ctx, machine.Decided.Person)
	if err == nil {
		err = p.projectAccess(projectaccess.OrKeptPublic(ctx), oauthwire.SubjectTokenTypeGoogle, principal, machine.Decided)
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

func (p *Provider) claimSession(ctx context.Context, session *oauthstore.ExchangeSession, decided oauthwire.Claims, keyHolder, proved, samePerson string, pane bool) (take oauthstore.SessionTake, fixed bool, err error) {
	name := decided.Session
	expires := session.GetExpiresAt(oauth2.AccessToken)
	if name == "" || session.Principal == "" || expires.IsZero() {
		return take, false, oauth2.ErrServerError.WithDebugf("the exchange issued a token without deciding its session name (%t), principal (%t) and expiry (%t)",
			name != "", session.Principal != "", !expires.IsZero())
	}
	fixed = p.reservations[name] == session.Principal
	claim := oauthstore.ExchangeClaim{
		Session: name, Principal: session.Principal, Fixed: fixed, Expires: expires, Registrar: session.Registrar, Actor: session.ActorPrincipal,
		SamePerson: samePerson, Pane: pane,
	}
	if keyHolder != "" {
		claim.Key, claim.KeyHolder = proved, keyHolder
	}
	if legacy := p.exchange.SessionMoveLegacyAccount; legacy != "" && decided.PersonPod && decided.SandboxUID != "" &&
		decided.Person != "" && session.Principal == exchange.PersonPrincipal(decided.Person) {
		claim.MoveFrom, claim.LegacyMove = p.exchange.Registry.PodPrincipal(legacy), true
	}
	if claim.MoveFrom == "" && session.Instance != "" && !fixed {
		if claim.MoveFrom, err = p.instanceMoveFrom(ctx, session.Principal, name); err != nil {
			return take, false, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
		}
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
			refusedActor = session.Decided.Machine
		}
		return take, false, refusedGrant(causeSessionHeld, oauth2.ErrInvalidGrant.WithHint(heldNameHint(held, session.Principal, refusedActor)).WithWrap(err).WithDebugError(err))
	}
	if err != nil {
		return take, false, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	return take, fixed, nil
}

// instanceMoveFrom is the holder of the session name that a trade of principal, admitted by the
// registration of its instance (registeredPodSession), takes the name from: the account of a
// Kubernetes pod where principal is an OIDC workload's account, or the other way round, of the
// same person and the same projects (exchange.Set.MappedProjects). The name's registrar moved the
// session between the two when it registered it for principal's instance, and the registration
// fenced the instance it left (oauthstore.Store.RegisterPodSession). "" for every other holder:
// two accounts of one kind, or of another person or project, share no name this way.
func (p *Provider) instanceMoveFrom(ctx context.Context, principal, name string) (string, error) {
	holding, err := p.store.SessionHolder(ctx, name)
	if err != nil {
		return "", err
	}
	from := holding.Holder
	heldKind, _ := oauthstore.KindOf(from)
	ownKind, _ := oauthstore.KindOf(principal)
	if heldKind != oauthstore.KindPod || ownKind != oauthstore.KindPod || oauthstore.HeldByOIDCAccount(from) == oauthstore.HeldByOIDCAccount(principal) {
		return "", nil
	}
	policy := p.exchange.Registry.Policy()
	heldFor, heldProjects, heldListed := policy.MappedProjects(from)
	person, projects, listed := policy.MappedProjects(principal)
	slices.Sort(heldProjects)
	slices.Sort(projects)
	if !heldListed || !listed || fold.Login(heldFor) != fold.Login(person) || !slices.Equal(heldProjects, projects) || person == "" && len(projects) == 0 {
		return "", nil
	}
	return from, nil
}

func heldNameHint(held *oauthstore.SessionHeldError, claimant, refusedActor string) string {
	name, days := held.Session, int(oauthstore.SessionRetention/(24*time.Hour))
	if held.Fixed {
		return fmt.Sprintf("The session name '%s' belongs to another identity: the one the broker's configuration fixes it for. Ask under a name of your own.", name)
	}
	kind, person := oauthstore.KindOf(held.Holder)
	if _, own := oauthstore.KindOf(claimant); person != "" && fold.Login(person) == fold.Login(own) {
		if kind == oauthstore.KindSignIn {
			return fmt.Sprintf("The session name '%s' belongs to another identity of %s: one of their Dispatch sign-ins, which holds it until %d days after the last token minted under it expires. Trade under it with that sign-in, or ask under a name of your own.", name, person, days)
		}
		return fmt.Sprintf("The session name '%s' belongs to another identity of %s: their sign-in on a machine or their machine login, which holds it until %d days after the last token minted under it expires. Trade under it as that identity, or ask under a name of your own.", name, person, days)
	}
	switch kind {
	case oauthstore.KindPerson, oauthstore.KindSignIn:
		return fmt.Sprintf("The session name '%s' belongs to another identity: another person, who holds it until %d days after the last token minted under it expires. Ask under a name of your own.", name, days)
	case oauthstore.KindMachine:
		if account, _ := strings.CutPrefix(held.Holder, "google:"); refusedActor != "" && account == refusedActor {
			return fmt.Sprintf("The session name '%s' belongs to another identity: a machine's own Google identity, which holds it until %d days after the last token minted under it expires and may not trade under it now. Ask under a name of your own.", name, days)
		}
		return fmt.Sprintf("The session name '%s' belongs to another identity: a machine's own Google identity, which holds it until %d days after the last token minted under it expires. Trade under it as that machine, or as a person signed in on that machine with `agent-secrets login`, or ask under a name of your own.", name, days)
	case oauthstore.KindPod:
		if oauthstore.HeldByOIDCAccount(held.Holder) {
			return fmt.Sprintf("The session name '%s' belongs to another identity: the instances of an OIDC issuer's workload account, which hold it until %d days after the last token minted under it expires. Ask under a name of your own.", name, days)
		}
		return fmt.Sprintf("The session name '%s' belongs to another identity: a Kubernetes service account's pods, which hold it until %d days after the last token minted under it expires. Ask under a name of your own.", name, days)
	case oauthstore.KindWorkflow:
		return fmt.Sprintf("The session name '%s' belongs to another identity: a GitHub Actions workflow, which holds it until %d days after the last token minted under it expires. Ask under a name of your own.", name, days)
	}
	return fmt.Sprintf("The session name '%s' belongs to another identity, which holds it until %d days after the last token minted under it expires. Ask under a name of your own.", name, days)
}

func enrolledKeyOffered(subjectTokenType string, decided oauthwire.Claims) bool {
	return subjectTokenType == oauthwire.SubjectTokenTypeGoogle && decided.Person == "" &&
		decided.ProjectScope == oauthwire.ProjectScopePerson && len(decided.Projects) == 0
}

func (p *Provider) enrolledKeyHolder(ctx context.Context, subjectTokenType, principal string, decided oauthwire.Claims, proved string) (keyHolder, heldFor string, err error) {
	if !enrolledKeyOffered(subjectTokenType, decided) || proved == "" {
		return "", "", nil
	}
	name := decided.Session
	if _, fixed := p.reservations[name]; fixed {
		return "", "", nil
	}
	held, err := p.store.SessionHolder(ctx, name)
	if err != nil {
		return "", "", oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	holder := held.Holder
	if holder == "" || holder == principal {
		return "", "", nil
	}
	enrollment, err := p.store.HolderEnrollment(ctx, name, holder, proved)
	if err != nil {
		return "", "", oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	if enrollment == "" {
		return "", "", nil
	}
	person := p.holdingPerson(held)
	if person == "" {
		return holder, "", nil
	}
	switch v := p.exchange.Hold.Decide(ctx, person); v.Kind {
	case hold.Served:
		return holder, person, nil
	case hold.Held:
		slog.WarnContext(ctx, "broker: the token exchange offered no enrolled key's write under a session name whose holder Dispatch holds",
			"session", name, "holder", holder, "person", person, "principal", principal, "enrollment", enrollment)
		return "", "", nil
	case hold.BrokerRefused:
		return "", "", refusedByDispatch(v.Err)
	default:
		return "", "", oauth2.ErrTemporarilyUnavailable.WithHint("Dispatch could not be asked whether the holder of this session name is held; try again.").WithWrap(v.Err).WithDebugError(v.Err)
	}
}

func (p *Provider) liveCredential(ctx context.Context, credentialID string) error {
	err := oauthstore.LockCredential(ctx, credentialID)
	if errors.Is(err, oauthstore.ErrCredentialEnded) {
		return refusedGrant(causeMachineLoginEnded, oauth2.ErrInvalidGrant.WithHint("The machine login the subject token belongs to has ended.").WithWrap(err).WithDebugError(err))
	}
	if err != nil {
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	return nil
}

func (p *Provider) approverAccount(ctx context.Context, decided *oauthwire.Claims, credentialID string) error {
	if decided.Person == "" {
		return nil
	}
	read, err := p.store.CredentialApprover(ctx, credentialID)
	if err != nil {
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	if read.Issuer != "" && read.Subject != "" {
		decided.AccountIssuer, decided.AccountSubject = read.Issuer, read.Subject
	}
	recordCredentialCreatedAt(decided, read.CreatedAt)
	return nil
}

func recordCredentialCreatedAt(claims *oauthwire.Claims, createdAt time.Time) {
	if !createdAt.IsZero() {
		claims.CredentialCreatedAt = createdAt.Unix()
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

func (p *Provider) machineCredential(ctx context.Context, r *http.Request, subjectTokenType string, session *oauthstore.ExchangeSession, decided *oauthwire.Claims) (string, MachineCredential, error) {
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
	subject, host, err := p.launcherSubject(subjectTokenType, session, *decided, thumbprint)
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
		return "", MachineCredential{}, refusedByEnd(err)
	}
	decided.CredentialID = id
	return id, cred, nil
}

const keyBindsReadTokenHint = "A live read token is bound to the key this proof was signed with. Make a new key."

func (p *Provider) personSignIn(ctx context.Context, subjectTokenType string, session *oauthstore.ExchangeSession, decided *oauthwire.Claims, askApprove bool) (SignInState, error) {
	person, machine := decided.Person, decided.Machine
	thumbprint := session.GetDPoPJWKThumbprint()
	issuer, _ := session.GetSubjectToken()["iss"].(string)
	subject, _ := session.GetSubjectToken()["sub"].(string)
	if person == "" || machine == "" || thumbprint == "" || issuer == "" || subject == "" {
		return SignInState{}, oauth2.ErrServerError.WithDebugf("the exchange reached a person's sign-in with person (%t), machine (%t), bound key (%t), issuer (%t) and subject (%t)",
			person != "", machine != "", thumbprint != "", issuer != "", subject != "")
	}
	credentialSubject, _, err := p.launcherSubject(subjectTokenType, session, *decided, thumbprint)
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
		return SignInState{}, refusedGrant(causeSignInRevoked, oauth2.ErrInvalidGrant.WithHintf("%s's sign-in on this machine was revoked, so the key this proof was signed with trades nothing. Sign in again with `agent-secrets login`.", person).WithWrap(err).WithDebugError(err))
	case errors.Is(err, ErrSignInMachineChanged):
		return SignInState{}, refusedGrant(causeSignInMachineChanged, oauth2.ErrInvalidGrant.WithHintf("%s's sign-in on this box key was made on another machine, and a sign-in belongs to the machine it was made on. Sign in again with `agent-secrets login`.", person).WithWrap(err).WithDebugError(err))
	case errors.Is(err, ErrSignInSubjectChanged):
		return SignInState{}, refusedGrant(causeSignInSubjectChanged, oauth2.ErrInvalidGrant.WithHintf("%s's sign-in on this box key was made by another Google account, and a sign-in belongs to the account that made it. Sign in again with `agent-secrets login`.", person).WithWrap(err).WithDebugError(err))
	}
	if err != nil {
		return SignInState{}, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	signIn, createdAt, err := p.store.SignInRow(ctx, person, thumbprint)
	if err != nil {
		return SignInState{}, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	decided.AccountIssuer, decided.AccountSubject = oidc.CanonicalIssuer(issuer), subject
	decided.PersonSignInID = signIn
	recordCredentialCreatedAt(decided, createdAt)
	return state, nil
}

func (p *Provider) signInCredential(ctx context.Context, subjectTokenType string, session *oauthstore.ExchangeSession, decided *oauthwire.Claims) error {
	person := decided.Person
	subject, _, err := p.launcherSubject(subjectTokenType, session, *decided, session.GetDPoPJWKThumbprint())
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
	decided.CredentialID = id
	return nil
}

func (p *Provider) personCredential(ctx context.Context, r *http.Request, subjectTokenType string, session *oauthstore.ExchangeSession, decided *oauthwire.Claims) (string, MachineCredential, error) {
	person := decided.Person
	thumbprint := session.GetDPoPJWKThumbprint()
	key, err := proofKey(r, thumbprint)
	if err != nil {
		return "", MachineCredential{}, oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	expires, ok := expiryOf(session.GetSubjectToken())
	if !ok {
		return "", MachineCredential{}, oauth2.ErrInvalidRequest.WithHint("The subject token names no expiry, so there is nothing to expire the sign-in's credential with.")
	}
	subject, host, err := p.launcherSubject(subjectTokenType, session, *decided, thumbprint)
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
	decided.CredentialID = id
	return id, cred, nil
}

func (p *Provider) launcher(subjectTokenType string) identity.Launcher {
	tt, _, _ := p.exchange.Registry.TokenType(subjectTokenType)
	return tt.Launcher
}

func (p *Provider) launcherSubject(subjectTokenType string, session *oauthstore.ExchangeSession, decided oauthwire.Claims, thumbprint string) (subject, host string, err error) {
	_, registered, ok := p.exchange.Registry.TokenType(subjectTokenType)
	provider, writes := registered.(identity.LauncherProvider)
	if !ok || !writes {
		return "", "", fmt.Errorf("oauth: the token type %s mints a launcher credential and names no provider that writes its subject", subjectTokenType)
	}
	trade := identity.Trade{TokenType: subjectTokenType, Subject: session.GetSubjectToken(), Actor: session.GetActorToken()}
	subject, host = provider.LauncherSubject(trade, exchange.Claims{Person: decided.Person, Actor: decided.Machine}, thumbprint)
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
	var c struct {
		JTI string `json:"jti"`
	}
	key, err := jws.Verify(strings.TrimSpace(header), "dpop+jwt", &c, &c.JTI)
	if err != nil {
		return nil, fmt.Errorf("oauth: re-read the request's DPoP proof: %s", err)
	}
	sum, err := proof.Thumbprint(key.Key.(*ecdsa.PublicKey))
	if err != nil {
		return nil, errors.New("oauth: the DPoP proof's public key has no thumbprint")
	}
	if sum != thumbprint {
		return nil, errors.New("oauth: the DPoP proof's key does not match the bound key")
	}
	raw, err := key.MarshalJSON()
	if err != nil {
		return nil, errors.New("oauth: the DPoP proof's public key does not encode")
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
//
// A trade of an OIDC workload, and a trade under a workload's registration, is held to the
// account as well (otherAccountsRegistration): the name's registration must have verified the
// trade's own account, and a workload's also its issuer and a key, or the trade is refused as no
// registration is. The read locks the registration's row FOR SHARE, so a registration that moves
// the session away from the instance waits for this trade and then ends its token.
func (p *Provider) registeredPodSession(ctx context.Context, request oauth2.Requester, session *oauthstore.ExchangeSession, name string) error {
	if session.Instance == "" {
		return nil
	}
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
		return podNotRegistered(name)
	}
	if refused := p.otherAccountsRegistration(ctx, session, name, registered, keyBound); refused != nil {
		return refused
	}
	session.Registrar = registered
	if keyBound && session.IssueCreateEligible {
		request.GrantScope(oauthwire.ScopeIssueCreate)
	}
	return nil
}

func podNotRegistered(name string) error {
	return refusedGrant(causePodNotRegistered, oauth2.ErrInvalidGrant.WithDescription(oauthwire.PodSessionNotRegistered+":").
		WithHintf("No registration says this pod may write under the session name '%s'. A pod writes under a session name its deployment registered for it.", name))
}

// otherAccountsRegistration refuses, as no registration (podNotRegistered), a trade under a
// registration of another account, where the trade or the registration is an OIDC workload's: the
// account the name's registration verified (oauthstore.PodEvidence) must be the trade's principal,
// a workload's registration must have verified the issuer the trade's token names, and a
// workload's trade needs a registration bound to its key. An instance claim is its issuer's to
// sign, so without this a workload whose instance names a pod's uid would trade under that pod's
// registration, and a pod under a workload's. A trade between two Kubernetes accounts is not
// compared, as before OIDC issuers existed.
func (p *Provider) otherAccountsRegistration(ctx context.Context, session *oauthstore.ExchangeSession, name, registrar string, keyBound bool) error {
	evidence, _, err := p.store.ReadDelegationRegistration(ctx, name, registrar)
	if err != nil {
		return oauth2.ErrServerError.WithWrap(err).WithDebugError(err)
	}
	workload := oauthstore.HeldByOIDCAccount(session.Principal)
	if !workload && (evidence == nil || !oauthstore.OIDCWorkloadAccount(evidence.Account)) {
		return nil
	}
	var account, verifiedIssuer string
	if evidence != nil {
		account, verifiedIssuer = evidence.Account, evidence.Issuer
	}
	issuer, _ := session.GetSubjectToken()["iss"].(string)
	own := evidence != nil && p.exchange.Registry.PodPrincipal(account) == session.Principal
	if own && (!workload || verifiedIssuer == issuer && keyBound) {
		return nil
	}
	slog.Warn("broker: the token exchange refused a trade under a registration of another account, of another issuer or bound to no key",
		"principal", session.Principal, "pod", session.Instance, "session", name, "registrar", registrar,
		"registered_account", account, "registered_issuer", verifiedIssuer, "issuer", issuer, "key_bound", keyBound)
	return podNotRegistered(name)
}

// audience refuses a subject token not minted for the audience its type takes from its issuer
// (identity.TokenType.AudienceFor): the type's one audience, or, for a type whose issuers each
// name their own, the audience of the issuer its iss names, and a token of no such issuer.
func (p *Provider) audience(tt identity.TokenType, subjectToken map[string]any) error {
	iss, _ := subjectToken["iss"].(string)
	want := tt.AudienceFor(iss)
	if want != "" && hasAudience(subjectToken["aud"], want) {
		return nil
	}
	issuer := tt.Issuer
	if len(tt.Issuers) > 0 {
		issuer = iss
	}
	return fmt.Errorf("the subject token was not minted for %s, which is the audience this broker accepts from %s", want, issuer)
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
