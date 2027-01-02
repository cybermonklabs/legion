package cipherfake

import (
	"cmp"
	"crypto"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/google/uuid"

	"github.com/sjawhar/envoy/cipheroauth"
	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Token is what introspection answers of an access token. The broker works out valid_for and held
// when it answers, and authority for a token that carries none.
type Token = ciphertoken.Introspection

const (
	// SubjectTokenTypeRegisteredSession is the subject token type of a trade in which a Legion
	// daemon asks for the token of a session that was registered with the broker. Its subject token
	// is the session's name.
	SubjectTokenTypeRegisteredSession = "urn:envoy:params:oauth:token-type:registered-session"

	tokenTypeAccess   = "urn:ietf:params:oauth:token-type:access_token"
	grantTypeRefresh  = "refresh_token"
	grantTypeExchange = "urn:ietf:params:oauth:grant-type:token-exchange"

	projectScopeDelegated = "delegated"

	accessLifetime  = 15 * time.Minute
	refreshLifetime = 7 * 24 * time.Hour
	refreshGrace    = 5 * time.Minute
	proofSkew       = time.Minute
)

// tokenPrefix starts an access token. The rest is its introspection answer, which the browser
// suite's own scripts also write, so a token that the broker did not mint is live too.
const tokenPrefix = "fake-broker-token."

type tokenState int

const (
	tokenMinted tokenState = iota + 1
	tokenRevoked
)

type subject struct {
	tokenType, token string
}

type refreshToken struct {
	token             Token
	credentialID      string
	credentialEnds    time.Time
	refreshableBefore time.Time
}

// Trade is a token exchange whose client and DPoP proof the broker has checked.
type Trade struct {
	Form url.Values
	// Thumbprint is that of the key that the proof is signed with.
	Thumbprint string
}

// OAuthError is a refusal of the token endpoint's, in the form of RFC 6749 section 5.2.
type OAuthError struct {
	Error       string `json:"error"`
	Description string `json:"error_description"`
	// Code is the broker's own word for the refusal, where it has one.
	Code string `json:"code,omitempty"`
}

func (e *OAuthError) status() int {
	if e.Error == "invalid_client" {
		return http.StatusUnauthorized
	}
	return http.StatusBadRequest
}

// MintToken returns an access token that introspection answers token for: a person's, or an agent
// session's where it names a Session. A token with no ExpiresAt lives fifteen minutes, one with no
// ClientID is the token exchange's, and one whose ProjectScope is named and has no Projects has
// those of its Person (SetProjects).
func (b *Broker) MintToken(token Token) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.mint(token)
}

func (b *Broker) mint(token Token) string {
	token.Active = true
	token.ClientID = cmp.Or(token.ClientID, cipheroauth.ExchangeClientID)
	token.ExpiresAt = cmp.Or(token.ExpiresAt, time.Now().Add(accessLifetime).Unix())
	if token.ProjectScope == cipheroauth.ProjectScopeNamed && token.Projects == nil {
		token.Projects = b.projects[fold.Login(token.Person)]
	}
	encoded, err := json.Marshal(struct {
		Token
		ID string `json:"jti"`
	}{token, uuid.NewString()})
	if err != nil {
		panic("cipherfake: encode a token: " + err.Error())
	}
	accessToken := tokenPrefix + base64.RawURLEncoding.EncodeToString(encoded)
	b.tokens[accessToken] = tokenMinted
	return accessToken
}

// MintDelegatedToken returns the access token that a Legion daemon's trade gives for the registered
// session as.Session, in the daemon's own project: daemonToken is the daemon's live access token, and
// as names the session's person or service.
func (b *Broker) MintDelegatedToken(daemonToken string, as Token) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	daemon, live := b.live(daemonToken)
	if !live || len(daemon.Projects) != 1 {
		panic("cipherfake: the daemon's token is not live, or is not for one project")
	}
	return b.mint(delegated(daemon, as))
}

// RevokeToken ends an access token.
func (b *Broker) RevokeToken(accessToken string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.tokens[accessToken] = tokenRevoked
}

// MintRefreshToken returns the refresh token of a machine login whose access tokens are token. A
// refresh is proved with the key that token.Thumbprint names, and is answered with the next refresh
// token. A refresh token is good for five minutes from its first use, so that a caller whose answer
// was lost can ask again.
func (b *Broker) MintRefreshToken(token Token) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	token.ClientID = cipheroauth.ClientID
	return b.keepRefresh(refreshToken{token: token, credentialID: cmp.Or(token.SignIn, uuid.NewString()), credentialEnds: time.Now().Add(refreshLifetime)})
}

func (b *Broker) keepRefresh(refresh refreshToken) string {
	name := "fake-broker-refresh." + uuid.NewString()
	refresh.refreshableBefore = refresh.credentialEnds
	b.refreshTokens[name] = refresh
	return name
}

// PutSubject makes a trade of the subject token, or of the registered session, answer an access
// token for as. The trade may name as's own Session or none; where as has none, the trade names it.
func (b *Broker) PutSubject(subjectTokenType, subjectToken string, as Token) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.subjects[subject{subjectTokenType, subjectToken}] = as
}

// ExchangeWith has exchange decide each trade in place of what PutSubject put in, except a
// registered session's. It is called with no lock held.
func (b *Broker) ExchangeWith(exchange func(Trade) (Token, *OAuthError)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.exchange = exchange
}

// live is what introspection answers of an access token, and false for one that is not active.
func (b *Broker) live(accessToken string) (Token, bool) {
	encoded, ours := strings.CutPrefix(accessToken, tokenPrefix)
	if !ours || b.tokens[accessToken] == tokenRevoked {
		return Token{}, false
	}
	answer, err := base64.RawURLEncoding.DecodeString(encoded)
	if err != nil {
		return Token{}, false
	}
	var token Token
	if json.Unmarshal(answer, &token) != nil || !token.Active || token.ExpiresAt != 0 && token.ExpiresAt <= time.Now().Unix() {
		return Token{}, false
	}
	token.Held = token.Held || token.Person != "" && b.held[fold.Login(token.Person)]
	token.ValidFor = new(int64)
	if token.ExpiresAt != 0 {
		validFor := min(cipheroauth.MaxValidFor, time.Until(time.Unix(token.ExpiresAt-1, 0)))
		if token.NotHeldUntil != 0 {
			validFor = min(validFor, time.Until(time.Unix(token.NotHeldUntil, 0)))
		}
		*token.ValidFor = int64(max(validFor, 0) / time.Second)
	}
	if token.Authority == nil {
		token.Authority = authorityOf(token, token.Owner)
	}
	return token, true
}

// authorityOf is nil for a token of no project scope, and for one that the encoder refuses.
func authorityOf(token Token, owner string) json.RawMessage {
	if token.ProjectScope == "" {
		return nil
	}
	scope := strings.TrimPrefix(token.ProjectScope, "read-")
	behind := "person:" + token.Person
	switch {
	case token.Person == "":
		behind = "service:" + token.Service
	case scope == cipheroauth.ProjectScopeConsented:
		scope, behind = cipheroauth.ProjectScopePerson, "consented:"+token.Person+":"+token.SignIn
	}
	if scope == projectScopeDelegated {
		scope = cipheroauth.ProjectScopeNamed
	}
	scopes := strings.Fields(token.Scope)
	authority, err := native.EncodeTokenAnswer(native.TokenAnswer{
		Scope:             scope,
		ReadOnly:          slices.Contains(scopes, cipheroauth.ScopeRead),
		ApproveOnly:       slices.Contains(scopes, cipheroauth.ScopeApprove) && !slices.Contains(scopes, cipheroauth.ScopePerson),
		Projects:          append([]string{}, token.Projects...),
		Owner:             owner,
		BindingGeneration: uint64(token.BindingGeneration),
		OnBehalfOf:        behind,
	})
	if err != nil {
		return nil
	}
	return authority
}

func (b *Broker) introspect(r *http.Request) (any, error) {
	if err := r.ParseForm(); err != nil {
		return nil, refuse(http.StatusBadRequest, "INVALID_REQUEST", "the form must parse")
	}
	accessToken := r.PostForm.Get("token")
	if accessToken == "" {
		return nil, refuse(http.StatusBadRequest, "TOKEN_REQUIRED", "token is required")
	}
	token, _ := b.live(accessToken)
	if token.ProjectScope != "" && r.PostForm.Get("envoy_projects") == "current" {
		token.IssuedProjects = append([]string{}, token.Projects...)
		token.Projects = append([]string{}, token.IssuedProjects...)
		current, set := b.projects[fold.Login(token.Person)]
		set = set && token.Person != ""
		if set {
			token.Projects = slices.DeleteFunc(token.Projects, func(project string) bool { return !slices.Contains(current, project) })
		}
		if set || token.Person == "" || len(token.IssuedProjects) == 0 {
			token.ProjectsCheckedAt = time.Now().UnixMilli()
		}
	}
	return token, nil
}

func (b *Broker) token(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	answer, refused := b.grantToken(r)
	if refused != nil {
		writeJSON(w, refused.status(), refused)
		return
	}
	writeJSON(w, http.StatusOK, answer)
}

func invalidRequest(description string) *OAuthError {
	return &OAuthError{Error: "invalid_request", Description: description}
}

func invalidGrant(description string) *OAuthError {
	return &OAuthError{Error: "invalid_grant", Description: description}
}

func (b *Broker) grantToken(r *http.Request) (map[string]any, *OAuthError) {
	if err := r.ParseForm(); err != nil {
		return nil, &OAuthError{Error: "invalid_request", Description: "the form must parse", Code: "REQUEST_INVALID"}
	}
	form := r.PostForm
	client := map[string]string{grantTypeExchange: cipheroauth.ExchangeClientID, grantTypeRefresh: cipheroauth.ClientID}[form.Get("grant_type")]
	if client == "" {
		return nil, invalidRequest("the grant type is not one this server serves")
	}
	if client == cipheroauth.ExchangeClientID && form.Get("subject_token_type") == SubjectTokenTypeRegisteredSession {
		token, refused := b.delegate(r)
		if refused != nil {
			return nil, refused
		}
		return b.exchanged(token)
	}
	if form.Get("client_id") != client {
		return nil, &OAuthError{Error: "invalid_client", Description: "the client may not use this grant type"}
	}
	thumbprint, refused := b.proofKey(r)
	if refused != nil {
		return nil, refused
	}
	if client == cipheroauth.ClientID {
		return b.refresh(form.Get("refresh_token"), thumbprint)
	}
	if form.Get("subject_token") == "" {
		return nil, invalidRequest("the trade carries no subject token")
	}
	b.mu.Lock()
	exchange := b.exchange
	b.mu.Unlock()
	if exchange == nil {
		exchange = b.exchangeSubject
	}
	token, refused := exchange(Trade{Form: form, Thumbprint: thumbprint})
	if refused != nil {
		return nil, refused
	}
	token.Thumbprint = thumbprint
	return b.exchanged(token)
}

func (b *Broker) exchanged(token Token) (map[string]any, *OAuthError) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.held[fold.Login(token.Person)] {
		return nil, &OAuthError{Error: "membership_held", Description: "Dispatch holds this person until they sign in to Dispatch again"}
	}
	answer := b.grant(token)
	answer["issued_token_type"] = tokenTypeAccess
	return answer, nil
}

// grant is the token endpoint's answer that gives an access token for token.
func (b *Broker) grant(token Token) map[string]any {
	accessToken := b.mint(token)
	minted, _ := b.live(accessToken)
	answer := map[string]any{
		"access_token": accessToken, "token_type": "DPoP", "expires_in": minted.ExpiresAt - time.Now().Unix(), "scope": minted.Scope,
	}
	if minted.Authority != nil {
		answer["authority"] = minted.Authority
	}
	return answer
}

func (b *Broker) exchangeSubject(trade Trade) (Token, *OAuthError) {
	b.mu.Lock()
	defer b.mu.Unlock()
	token, known := b.subjects[subject{trade.Form.Get("subject_token_type"), trade.Form.Get("subject_token")}]
	if !known {
		return Token{}, invalidRequest("The subject token was refused: it does not verify.")
	}
	asked := trade.Form.Get("session")
	token.Session = cmp.Or(token.Session, asked)
	if asked != "" && asked != token.Session {
		return Token{}, invalidRequest(fmt.Sprintf("The subject token was refused: its session is not %q.", asked))
	}
	return token, nil
}

func delegationInvalid(description string) *OAuthError {
	return &OAuthError{Error: "invalid_request", Description: description, Code: "DELEGATION_REQUEST_INVALID"}
}

func delegationRefused(code, description string) *OAuthError {
	return &OAuthError{Error: "invalid_grant", Description: description, Code: code}
}

// delegate is a Legion daemon's trade for the token of a registered session, in the daemon's own
// project. The daemon's token is the actor, and the token is bound to the actor's key. The proof is
// judged before anything else is refused, and only where the actor is live.
func (b *Broker) delegate(r *http.Request) (Token, *OAuthError) {
	form := r.PostForm
	b.mu.Lock()
	actor, live := b.live(form.Get("actor_token"))
	b.mu.Unlock()
	if live {
		thumbprint, refused := b.proofKey(r)
		if refused == nil && thumbprint != actor.Thumbprint {
			refused = invalidProof("the DPoP proof's key is not the actor token's")
		}
		if refused != nil {
			return Token{}, refused
		}
	}
	session, actorType := form.Get("subject_token"), form.Get("actor_token_type")
	switch {
	case form.Get("client_id") != cipheroauth.ExchangeClientID, session == "", form.Has("session") && form.Get("session") != session,
		actorType != "" && actorType != tokenTypeAccess:
		return Token{}, delegationInvalid("the form is not that of a registered session's trade")
	case !strings.HasPrefix(actor.Session, cipheroauth.LegionDaemonSessionPrefix) || len(actor.Projects) != 1:
		return Token{}, delegationRefused("DELEGATION_ACTOR_NOT_A_DAEMON", "the actor token is not a live Legion daemon's")
	case actorType == "":
		return Token{}, delegationInvalid("actor_token_type names an access token beside an actor_token")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	token, registered := b.subjects[subject{SubjectTokenTypeRegisteredSession, session}]
	switch {
	case !registered:
		return Token{}, delegationRefused("DELEGATION_SUBJECT_NOT_REGISTERED", "this daemon has no registration of the session")
	case b.held[fold.Login(token.Person)]:
		return Token{}, delegationRefused("DELEGATION_SUBJECT_HELD", "Dispatch holds the session's person")
	}
	token.Session = session
	return delegated(actor, token), nil
}

// delegated is the token of the registered session token.Session, held with the key of the daemon.
func delegated(daemon, token Token) Token {
	token.Subject, token.Thumbprint = token.Session, daemon.Thumbprint
	token.ProjectScope, token.Projects, token.Scope = projectScopeDelegated, daemon.Projects, ""
	token.Act = &cipheroauth.Actor{Subject: daemon.Session}
	token.Authority = authorityOf(token, "legion-"+legionclaim.ProjectToken(daemon.Projects[0]))
	return token
}

func (b *Broker) refresh(name, thumbprint string) (map[string]any, *OAuthError) {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := time.Now()
	held, known := b.refreshTokens[name]
	switch {
	case !known || !held.refreshableBefore.After(now):
		return nil, invalidGrant("The refresh token is invalid, expired or used.")
	case held.token.Thumbprint != thumbprint:
		return nil, invalidProof("the DPoP proof's key is not the refresh token's")
	}
	if grace := now.Add(refreshGrace); grace.Before(held.refreshableBefore) {
		held.refreshableBefore = grace
		b.refreshTokens[name] = held
	}
	answer := b.grant(held.token)
	answer["refresh_token"] = b.keepRefresh(held)
	answer["credential_id"] = held.credentialID
	answer["credential_expires_at"] = held.credentialEnds.UTC().Format(time.RFC3339)
	if scopes := strings.Fields(held.token.Scope); !slices.Contains(scopes, cipheroauth.Scope) {
		answer["dispatch_scopes"] = scopes
	}
	return answer, nil
}

func invalidProof(description string) *OAuthError {
	return &OAuthError{Error: "invalid_dpop_proof", Description: description}
}

// ReadSigned reads into claims what a compact ES256 JWS of the type typ says, and returns the RFC 7638
// thumbprint of the key that signed it. The key is the one that the JWS carries in its own header, as a
// DPoP proof does.
func ReadSigned(compact, typ string, claims any) (thumbprint string, err error) {
	signed, err := jose.ParseSignedCompact(compact, []jose.SignatureAlgorithm{jose.ES256})
	if err != nil {
		return "", err
	}
	header := signed.Signatures[0].Protected
	if header.JSONWebKey == nil || header.ExtraHeaders[jose.HeaderType] != typ {
		return "", fmt.Errorf("the header is not that of a %s that carries its key", typ)
	}
	payload, err := signed.Verify(header.JSONWebKey)
	if err != nil {
		return "", err
	}
	if err := json.Unmarshal(payload, claims); err != nil {
		return "", err
	}
	sum, err := header.JSONWebKey.Thumbprint(crypto.SHA256)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(sum), nil
}

// proofKey is the thumbprint of the key that signed r's DPoP proof (RFC 9449 section 4.3).
func (b *Broker) proofKey(r *http.Request) (string, *OAuthError) {
	proofs := r.Header.Values("DPoP")
	if len(proofs) != 1 {
		return "", invalidProof("the request carries one DPoP proof")
	}
	var claims struct {
		ID       string `json:"jti"`
		Method   string `json:"htm"`
		URL      string `json:"htu"`
		IssuedAt int64  `json:"iat"`
	}
	thumbprint, err := ReadSigned(proofs[0], "dpop+jwt", &claims)
	now := time.Now()
	switch {
	case err != nil:
		return "", invalidProof("the DPoP proof does not verify: " + err.Error())
	case claims.ID == "":
		return "", invalidProof("the DPoP proof has no jti")
	case claims.Method != r.Method || claims.URL != origin(r)+r.URL.Path:
		return "", invalidProof("the DPoP proof is for another request")
	case now.Sub(time.Unix(claims.IssuedAt, 0)).Abs() > proofSkew:
		return "", invalidProof("the DPoP proof was not made now")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for id, usedAt := range b.usedProofs {
		if now.Sub(usedAt) > 2*proofSkew {
			delete(b.usedProofs, id)
		}
	}
	if _, used := b.usedProofs[claims.ID]; used {
		return "", invalidProof("the DPoP proof was used before")
	}
	b.usedProofs[claims.ID] = now
	return thumbprint, nil
}
