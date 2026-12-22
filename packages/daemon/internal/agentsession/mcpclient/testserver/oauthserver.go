package testserver

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
)

// OAuthServer is a local OAuth 2.1 authorization server: an authorization endpoint that approves
// every valid request at once and redirects with a code, a token endpoint for the authorization
// code grant with PKCE (S256), the refresh token grant and the client credentials grant, and its
// metadata (RFC 8414). Its refresh tokens rotate: a refresh token answers once, and its second use
// answers invalid_grant. Its access tokens are bound to the resource they were issued for.
type OAuthServer struct {
	// AdvertiseCIMD and AdvertiseDCR make its metadata advertise Client ID Metadata Documents and
	// a registration endpoint, which it records a request to and answers 400.
	AdvertiseCIMD, AdvertiseDCR bool
	// AccessTTL is how long an access token lasts, an hour when zero.
	AccessTTL time.Duration
	// RefreshDelay holds each refresh grant's answer this long, so two clients that refresh one token
	// at once both send it before either has the new one.
	RefreshDelay time.Duration
	// RefuseTokens makes the resource server refuse every access token, those issued later too.
	RefuseTokens atomic.Bool

	mu      sync.Mutex
	issuer  string
	clients map[string]string // client id to secret; "" for a public client
	codes   map[string]grant
	access  map[string]grant
	refresh map[string]*refreshGrant
	events  []string
}

type grant struct {
	client, resource, redirect, challenge string
	scopes                                []string
	expires                               time.Time
}

type refreshGrant struct {
	grant
	used bool
}

// The events an OAuthServer records, read with Events.
const (
	EventAuthorize        = "authorize"
	EventCode             = "token authorization_code"
	EventRefresh          = "token refresh_token"
	EventRefreshReused    = "token refresh_token reused"
	EventClientCredential = "token client_credentials"
	EventRegister         = "register"
	EventMetadataDocument = "client id metadata document"
	EventRefused          = "refused"
)

// NewOAuthServer is an authorization server whose pre-registered clients are clients, client id to
// secret ("" for a public client). Its issuer is set by SetIssuer once its listener is known.
func NewOAuthServer(clients map[string]string) *OAuthServer {
	return &OAuthServer{clients: clients, codes: map[string]grant{}, access: map[string]grant{}, refresh: map[string]*refreshGrant{}}
}

// SetIssuer sets the URL the server is reached at, which its metadata names as its issuer.
func (o *OAuthServer) SetIssuer(issuer string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.issuer = issuer
}

// Issuer is the server's issuer URL.
func (o *OAuthServer) Issuer() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.issuer
}

// Events is every event the server recorded, in order, each an Event constant, a refusal "refused
// <reason>", or EventMetadataDocument followed by the client id that named one.
func (o *OAuthServer) Events() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.events)
}

// Count is how many times the server recorded event.
func (o *OAuthServer) Count(event string) int {
	n := 0
	for _, e := range o.Events() {
		if e == event {
			n++
		}
	}
	return n
}

func (o *OAuthServer) record(event string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.events = append(o.events, event)
}

func token() string {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// Revoke forgets an access or a refresh token, as a person's revocation does: the resource server
// refuses the access token from then on, and the refresh token answers invalid_grant.
func (o *OAuthServer) Revoke(tok string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	delete(o.access, tok)
	delete(o.refresh, tok)
}

// Verify is the resource server's check of an access token: one this server issued, not expired,
// for the resource http://<host>/mcp the request reached, unless RefuseTokens is set.
func (o *OAuthServer) Verify(_ context.Context, tok string, req *http.Request) (*auth.TokenInfo, error) {
	o.mu.Lock()
	g, ok := o.access[tok]
	o.mu.Unlock()
	if !ok || g.resource != "http://"+req.Host+"/mcp" || o.RefuseTokens.Load() {
		return nil, fmt.Errorf("%w: unknown token or another resource's", auth.ErrInvalidToken)
	}
	return &auth.TokenInfo{Scopes: g.scopes, Expiration: g.expires}, nil
}

// ServeHTTP serves the metadata, authorization, token and registration endpoints.
func (o *OAuthServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/.well-known/oauth-authorization-server":
		o.metadata(w)
	case "/authorize":
		o.authorize(w, r)
	case "/token":
		o.token(w, r)
	case "/register":
		o.record(EventRegister)
		http.Error(w, `{"error":"invalid_client_metadata"}`, http.StatusBadRequest)
	default:
		http.NotFound(w, r)
	}
}

func (o *OAuthServer) metadata(w http.ResponseWriter) {
	issuer := o.Issuer()
	m := map[string]any{
		"issuer":                                issuer,
		"authorization_endpoint":                issuer + "/authorize",
		"token_endpoint":                        issuer + "/token",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token", "client_credentials"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post", "none"},
		"scopes_supported":                      []string{"tools", "offline_access"},
	}
	if o.AdvertiseDCR {
		m["registration_endpoint"] = issuer + "/register"
	}
	if o.AdvertiseCIMD {
		m["client_id_metadata_document_supported"] = true
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(m)
}

func (o *OAuthServer) refuse(w http.ResponseWriter, status int, code, why string) {
	o.record(EventRefused + " " + why)
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": why})
}

func (o *OAuthServer) authorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	client := q.Get("client_id")
	if strings.Contains(client, "://") {
		o.record(EventMetadataDocument + " " + client)
	}
	o.mu.Lock()
	_, known := o.clients[client]
	o.mu.Unlock()
	switch {
	case !known:
		o.refuse(w, http.StatusBadRequest, "invalid_client", "unknown client "+client)
		return
	case q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "":
		o.refuse(w, http.StatusBadRequest, "invalid_request", "authorization without code and S256 PKCE")
		return
	case q.Get("redirect_uri") == "":
		o.refuse(w, http.StatusBadRequest, "invalid_request", "no redirect_uri")
		return
	}
	o.record(EventAuthorize)
	code := token()
	o.mu.Lock()
	o.codes[code] = grant{client: client, resource: q.Get("resource"), redirect: q.Get("redirect_uri"), challenge: q.Get("code_challenge"),
		scopes: strings.Fields(q.Get("scope"))}
	o.mu.Unlock()
	to, err := url.Parse(q.Get("redirect_uri"))
	if err != nil {
		o.refuse(w, http.StatusBadRequest, "invalid_request", "redirect_uri is no URL")
		return
	}
	v := to.Query()
	v.Set("code", code)
	v.Set("state", q.Get("state"))
	to.RawQuery = v.Encode()
	http.Redirect(w, r, to.String(), http.StatusFound)
}

// client is the authenticated client of a token request: basic or post secret, or a public
// client's id alone.
func (o *OAuthServer) client(r *http.Request) (string, bool) {
	id, secret, basic := r.BasicAuth()
	if basic {
		id, _ = url.QueryUnescape(id)
		secret, _ = url.QueryUnescape(secret)
	} else {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	}
	o.mu.Lock()
	want, known := o.clients[id]
	o.mu.Unlock()
	return id, known && secret == want
}

func (o *OAuthServer) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		o.refuse(w, http.StatusBadRequest, "invalid_request", err.Error())
		return
	}
	client, ok := o.client(r)
	if !ok {
		o.refuse(w, http.StatusUnauthorized, "invalid_client", "client authentication failed for "+client)
		return
	}
	f := r.PostForm
	var g grant
	withRefresh := true
	switch f.Get("grant_type") {
	case "authorization_code":
		o.mu.Lock()
		c, ok := o.codes[f.Get("code")]
		delete(o.codes, f.Get("code"))
		o.mu.Unlock()
		sum := sha256.Sum256([]byte(f.Get("code_verifier")))
		switch {
		case !ok || c.client != client:
			o.refuse(w, http.StatusBadRequest, "invalid_grant", "unknown code")
			return
		case base64.RawURLEncoding.EncodeToString(sum[:]) != c.challenge:
			o.refuse(w, http.StatusBadRequest, "invalid_grant", "PKCE verifier does not match")
			return
		case f.Get("redirect_uri") != c.redirect:
			o.refuse(w, http.StatusBadRequest, "invalid_grant", "redirect_uri differs from the authorization's")
			return
		}
		o.record(EventCode)
		g = c
	case "refresh_token":
		o.mu.Lock()
		rg, ok := o.refresh[f.Get("refresh_token")]
		reused := ok && rg.used
		if ok {
			rg.used = true
		}
		o.mu.Unlock()
		switch {
		case !ok || rg.client != client:
			o.refuse(w, http.StatusBadRequest, "invalid_grant", "unknown refresh token")
			return
		case reused:
			o.record(EventRefreshReused)
			o.refuse(w, http.StatusBadRequest, "invalid_grant", "refresh token already used")
			return
		}
		o.record(EventRefresh)
		time.Sleep(o.RefreshDelay)
		g = rg.grant
	case "client_credentials":
		o.mu.Lock()
		secret := o.clients[client]
		o.mu.Unlock()
		if secret == "" {
			o.refuse(w, http.StatusUnauthorized, "unauthorized_client", "a public client has no client credentials")
			return
		}
		o.record(EventClientCredential)
		g = grant{client: client, resource: f.Get("resource"), scopes: strings.Fields(f.Get("scope"))}
		withRefresh = false
	default:
		o.refuse(w, http.StatusBadRequest, "unsupported_grant_type", f.Get("grant_type"))
		return
	}
	ttl := o.AccessTTL
	if ttl <= 0 {
		ttl = time.Hour
	}
	g.expires = time.Now().Add(ttl)
	access := token()
	answer := map[string]any{"access_token": access, "token_type": "Bearer", "expires_in": int(ttl.Seconds())}
	o.mu.Lock()
	o.access[access] = g
	if withRefresh {
		refresh := token()
		o.refresh[refresh] = &refreshGrant{grant: g}
		answer["refresh_token"] = refresh
	}
	o.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(answer)
}
