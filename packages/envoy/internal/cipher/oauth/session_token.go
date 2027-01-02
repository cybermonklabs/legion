package oauth

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"authelia.com/provider/oauth2"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/accesscount"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/oauthstore"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/sessionlist"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/login/people/rights"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The refusals of IssueSessionToken. An agent of somebody outside reads them, so none says who holds a
// session's name.
var (
	// ErrSessionTokenInvalid is a request that names no session, person, agent token or list of projects
	// that a token can name.
	ErrSessionTokenInvalid = errors.New("the request names no session, person, agent token or list of projects that a token can name")
	// ErrSessionProof is a proof that is not for this request, this session and this agent token, that is
	// too old, or that was used before.
	ErrSessionProof = errors.New("the DPoP proof is not for this request, this session and this agent token, or is too old, or was used before; sign a new one")
	// ErrSessionTaken is a session whose name belongs to somebody else, or to a pod or a pane, which get
	// their tokens in another way, or one that another key holds.
	ErrSessionTaken = errors.New("the session's name is not free for this person's agent token and this key; use the session's own id, and the key that it got its last token with")
	// ErrAgentTokenOver is an agent token that has ended.
	ErrAgentTokenOver = errors.New("the agent token has ended")
	// ErrNoNativePath is a session that cannot get its messages from the hub itself, and every session while
	// Config.AgentTokenSessions is off.
	ErrNoNativePath = errors.New("the session cannot get its messages from the hub: this stack does not offer that yet, or the session gets them from a listener")
	// ErrAccessUnread is an answer of Dispatch's that is missing.
	ErrAccessUnread = errors.New("Dispatch could not be asked what the person may see")
	// ErrSessionTokenLater is a request that a new one can follow at once.
	ErrSessionTokenLater = errors.New("what the token rests on changed or could not be read while this was decided; try again with a new proof")
)

const sessionTokenLifetime = time.Hour

// IssueSessionToken gives the session that asked names a token that the hub alone takes, bound to the key
// of its proof. The token acts for the person with the projects of the agent token, ends with the agent
// token, and is refused once Dispatch has told of the agent token's end (EndLost). It does not ask whether
// the person's credentials are held: the caller does, before.
func (p *Provider) IssueSessionToken(ctx context.Context, asked wire.SessionTokenRequest) (wire.SessionToken, error) {
	if !p.agentTokenSessions {
		return wire.SessionToken{}, ErrNoNativePath
	}
	claims, err := p.sessionTokenClaims(asked)
	if err != nil {
		return wire.SessionToken{}, err
	}
	now := p.exchange.lifetimeClock().Now()
	expires := now.Add(min(p.accessLifetime, sessionTokenLifetime))
	if end := asked.AgentTokenExpiresAt; end != nil && end.Before(expires) {
		expires = *end
	}
	expires = expires.UTC().Truncate(time.Second)
	if !expires.After(now) {
		return wire.SessionToken{}, ErrAgentTokenOver
	}
	ctx, err = p.pinIssuer(accesscount.Track(ctx))
	if err != nil {
		return wire.SessionToken{}, err
	}
	key, err := p.sessionKey(ctx, asked)
	if err != nil {
		return wire.SessionToken{}, err
	}
	if err := p.reserveSessions(ctx); err != nil {
		return wire.SessionToken{}, err
	}
	// The name is asked for twice. Here a taken one is answered as taken, whatever Dispatch or the path
	// says. Only storeSessionToken, under the name's lock, decides that it is free.
	if err := p.nameFree(ctx, claims); err != nil {
		return wire.SessionToken{}, err
	}
	if err := p.sessionRights(ctx, &claims); err != nil {
		return wire.SessionToken{}, err
	}
	told, differs, err := p.nativePath(ctx, claims)
	if err != nil {
		return wire.SessionToken{}, err
	}
	claims.Path, claims.PathProblem, claims.Programs = string(told.Path), string(told.Problem), []string{string(sessionpath.Native)}
	tx, err := p.beginUnder(ctx, "", nil, func(ctx context.Context) error { return p.sessionRights(ctx, &claims) })
	if errors.Is(err, oauth2.ErrTemporarilyUnavailable) {
		err = fmt.Errorf("%w: %w", ErrSessionTokenLater, err)
	}
	if err != nil {
		return wire.SessionToken{}, err
	}
	defer func() { _ = p.store.Rollback(tx) }()
	authority, err := oauthwire.Authority(claims, nil)
	if err != nil {
		return wire.SessionToken{}, err
	}
	token, err := p.storeSessionToken(tx, claims, key, expires)
	if err != nil {
		return wire.SessionToken{}, err
	}
	return wire.SessionToken{
		AccessToken: token, TokenType: "DPoP", ExpiresIn: int64(expires.Sub(now) / time.Second), Authority: authority,
		Path: claims.Path, PathPlace: told.Place, PathProblem: claims.PathProblem, ListDiffers: strings.Join(differs, " "),
	}, nil
}

func (p *Provider) sessionTokenClaims(asked wire.SessionTokenRequest) (oauthwire.Claims, error) {
	agentToken, err := uuid.Parse(asked.AgentToken)
	if err != nil {
		return oauthwire.Claims{}, fmt.Errorf("%w: agent_token is no UUID", ErrSessionTokenInvalid)
	}
	person := record.CanonicalLogin(asked.Person)
	if person == "" {
		return oauthwire.Claims{}, fmt.Errorf("%w: person is empty", ErrSessionTokenInvalid)
	}
	if !exchange.ValidSession(asked.Session) || !native.ValidNativeSessionID(asked.Session) || exchange.DaemonNamed(asked.Session) ||
		asked.Session == oauthwire.DispatchJudge {
		return oauthwire.Claims{}, fmt.Errorf("%w: session is no name that a session at the hub can have", ErrSessionTokenInvalid)
	}
	projects := append([]string{}, asked.Projects...)
	slices.Sort(projects)
	if err := oauthwire.ValidProjects(projects); err != nil {
		return oauthwire.Claims{}, fmt.Errorf("%w: %w", ErrSessionTokenInvalid, err)
	}
	return oauthwire.Claims{
		Session: asked.Session, Person: person, ProjectScope: oauthwire.ProjectScopePerson, Projects: projects,
		Introspectors: []string{introspectorName(p.paths.Hub)}, AgentToken: agentToken.String(),
	}, nil
}

// proofNames reports whether the request that a proof was signed for is the one with which session asks
// Dispatch for its token: POST /api/v2/agents/<session>/envoy-tokens. Any looser rule would let a proof for
// one session, or for another route, get the token of a session whose id stands elsewhere in the address.
func proofNames(method, address, session string) bool {
	at, err := url.Parse(address)
	if err != nil || method != http.MethodPost {
		return false
	}
	id, agents := strings.CutPrefix(at.EscapedPath(), "/api/v2/agents/")
	id, tokens := strings.CutSuffix(id, "/envoy-tokens")
	if !agents || !tokens || strings.Contains(id, "/") {
		return false
	}
	named, err := url.PathUnescape(id)
	return err == nil && named == session
}

// sessionKey answers the thumbprint of the key that signed the session's proof.
func (p *Provider) sessionKey(ctx context.Context, asked wire.SessionTokenRequest) (string, error) {
	if !proofNames(asked.ProofMethod, asked.ProofURL, asked.Session) {
		return "", ErrSessionProof
	}
	proof, err := p.holderProofs.ValidateDPoPProof(ctx, asked.ProofMethod, asked.ProofURL, asked.Proof, p.holderNonce)
	switch {
	case errors.Is(err, oauth2.ErrServerError) && !errors.Is(err, oauthstore.ErrUnstorableText):
		return "", err
	case err != nil, proof.AccessTokenHash == "", proof.AccessTokenHash != asked.AgentTokenHash:
		return "", ErrSessionProof
	}
	return proof.Thumbprint, nil
}

// nameFree refuses a name that an entry of the configuration fixes, that a pod or a pane registered, that
// anybody but the person enrolled, or that anybody but the person and their own sign-in holds.
func (p *Provider) nameFree(ctx context.Context, claims oauthwire.Claims) error {
	if p.fixedSession(claims.Session) {
		return ErrSessionTaken
	}
	principal := exchange.PersonPrincipal(claims.Person)
	registered, err := p.store.NameRegistered(ctx, claims.Session, principal)
	if err != nil {
		return err
	}
	held, err := p.store.LiveSessionHolder(ctx, claims.Session)
	if err != nil {
		return err
	}
	if registered || held.Holder != "" && held.Holder != principal && !oauthstore.SignInOfPerson(held.Holder, principal) {
		return ErrSessionTaken
	}
	return nil
}

// sessionRights asks Dispatch whether the person sees each project of claims, and what kind of member they
// are. It answers Dispatch's own refusals as they are: projectaccess.NotVisibleError and ErrListRequired.
func (p *Provider) sessionRights(ctx context.Context, claims *oauthwire.Claims) error {
	access, _, err := p.dispatch(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrSessionTokenLater, err)
	}
	memberOf := p.exchange.Member
	if under := p.exchange.MemberUnder; under != nil {
		memberOf = under(access)
	}
	if access == nil || memberOf == nil {
		return fmt.Errorf("%w: this broker has no Dispatch to ask", ErrAccessUnread)
	}
	expectProjects(ctx, claims.Projects)
	read, cancel := projectaccess.ReadContext(ctx, readLimit(p.exchange.DispatchReadLimit), exchangeReadReserve)
	defer cancel()
	err = projectaccess.ListAllowed(read, access, claims.Person, claims.Projects)
	if _, unseen := errors.AsType[*projectaccess.NotVisibleError](err); unseen || errors.Is(err, projectaccess.ErrListRequired) {
		return err
	}
	if err != nil {
		return fmt.Errorf("%w: %w", ErrAccessUnread, err)
	}
	member, err := memberOf(read, claims.Person)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrAccessUnread, err)
	}
	// Dispatch sees an address outside its Workspace as no member, which ListAllowed does not take for a
	// limited one.
	if member == rights.MemberLimited && len(claims.Projects) == 0 {
		return fmt.Errorf("%w: %s", projectaccess.ErrListRequired, claims.Person)
	}
	claims.Member = string(member)
	return nil
}

// nativePath stores nothing of the session: who holds it and what its program can run is noted at its first
// login (sessionpath.Store.Admit), since the token can still be refused.
func (p *Provider) nativePath(ctx context.Context, claims oauthwire.Claims) (sessionpath.Told, []string, error) {
	if p.paths.Tell == nil {
		return sessionpath.Told{}, nil, ErrNoNativePath
	}
	read, cancel := projectaccess.ReadContext(ctx, pathReadLimit, exchangeReadReserve)
	defer cancel()
	holder := sessionpath.HolderOf(claims.Person, "")
	told, err := p.paths.Tell(read, sessionpath.TokenRequest{
		Session: claims.Session, Holder: holder, Programs: []sessionpath.Path{sessionpath.Native}, NativeAlone: true, StoresNothing: true,
	})
	switch {
	case err != nil:
		return sessionpath.Told{}, nil, fmt.Errorf("%w: %w", ErrSessionTokenLater, err)
	case told.Problem == sessionpath.TryAgain:
		return sessionpath.Told{}, nil, ErrSessionTokenLater
	case told.Path != sessionpath.Native:
		return sessionpath.Told{}, nil, ErrNoNativePath
	case told.Problem != "":
		return told, nil, nil
	}
	problem, differs, err := p.listProblem(read, claims.Session, sessionlist.List{Access: claims.ProjectScope, Projects: claims.Projects, Identity: holder})
	if err != nil {
		return sessionpath.Told{}, nil, fmt.Errorf("%w: %w", ErrSessionTokenLater, err)
	}
	told.Problem = problem
	return told, differs, nil
}

// storeSessionToken makes the token and stores it in the transaction of tx, which it commits.
func (p *Provider) storeSessionToken(tx context.Context, claims oauthwire.Claims, key string, expires time.Time) (string, error) {
	principal := exchange.PersonPrincipal(claims.Person)
	session := oauthstore.NewExchangeSession()
	session.Subject, session.Username, session.Principal = claims.Session, principal, principal
	session.Origin = oauthstore.Origin{Own: oauthstore.OwnAgentToken}
	session.Decided = claims
	session.SetClaims(claims)
	err := p.store.HoldAccess(tx, claims)
	switch {
	case errors.Is(err, oauthstore.ErrAgentTokenEnded):
		return "", ErrAgentTokenOver
	case errors.Is(err, accesscount.ErrMoved):
		return "", ErrSessionTokenLater
	case err != nil:
		return "", err
	}
	if err := p.store.LockSessionName(tx, claims.Session); err != nil {
		return "", err
	}
	if err := p.nameFree(tx, claims); err != nil {
		return "", err
	}
	token, signature, request, err := p.boundToken(tx, session, key, expires, nil)
	if err != nil {
		return "", err
	}
	if err := p.store.CreateAccessTokenSession(tx, signature, request); err != nil {
		return "", err
	}
	taken, fixed, err := p.claimSession(tx, session, claims, "", "", "", false)
	if _, held := errors.AsType[*oauthstore.SessionHeldError](err); held {
		return "", ErrSessionTaken
	}
	if err != nil {
		return "", err
	}
	// After the claim, which waits for every other claim of the name, so that this sees their tokens.
	another, err := p.store.AnotherKeyHolds(tx, claims.Session, key)
	if err != nil {
		return "", err
	}
	if another {
		return "", ErrSessionTaken
	}
	if err := p.store.Commit(tx); err != nil {
		return "", err
	}
	logSessionClaim(claims.Session, principal, "", "", taken, fixed)
	sum := sha256.Sum256([]byte(token))
	slog.InfoContext(tx, "broker: gave a session a token for an agent token of its person", "session", claims.Session, "person", claims.Person,
		"agent_token", claims.AgentToken, "token_sha256", hex.EncodeToString(sum[:]), "jkt", key, "expires_at", expires.Format(time.RFC3339))
	return token, nil
}
