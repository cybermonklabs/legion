package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"
)

// refreshTimeout bounds one token read or refresh, which a request's own context does not reach:
// the SDK asks a token source for its token with no context.
const refreshTimeout = 30 * time.Second

func loginNeeded(server string) error {
	return fmt.Errorf("login needed: legion harness mcp login %s", server)
}

// oauthServer is what discovery found of an http server's authorization: the key its tokens are
// stored under, and the endpoints and client authentication its authorization server takes.
type oauthServer struct {
	key       TokenKey
	authURL   string
	tokenURL  string
	authStyle oauth2.AuthStyle
}

// discover reads s's protected resource metadata (RFC 9728), found through the server's
// WWW-Authenticate challenge or at its well-known URLs as the MCP authorization specification
// orders them, and its authorization server's metadata (RFC 8414). A server with neither is its own
// authorization server, with the endpoints the 2025-03-26 specification names.
func discover(ctx context.Context, client *http.Client, s ServerSpec) (*oauthServer, error) {
	prm, err := protectedResource(ctx, client, s.URL)
	if err != nil {
		return nil, fmt.Errorf("oauth discovery of %s: %w", s.Name, err)
	}
	if s.OAuth.Resource != "" && s.OAuth.Resource != prm.Resource {
		return nil, fmt.Errorf("oauth discovery of %s: the server's metadata names the resource %q, not the configured %q", s.Name, prm.Resource, s.OAuth.Resource)
	}
	issuer := prm.AuthorizationServers[0]
	asm, err := auth.GetAuthServerMetadata(ctx, issuer, client)
	if err != nil {
		return nil, fmt.Errorf("oauth discovery of %s: %w", s.Name, err)
	}
	if asm == nil {
		asm = &oauthex.AuthServerMeta{Issuer: issuer, AuthorizationEndpoint: issuer + "/authorize", TokenEndpoint: issuer + "/token"}
	}
	return &oauthServer{
		key:       TokenKey{Issuer: asm.Issuer, ClientID: s.OAuth.ClientID, Resource: prm.Resource},
		authURL:   asm.AuthorizationEndpoint,
		tokenURL:  asm.TokenEndpoint,
		authStyle: tokenAuthStyle(asm.TokenEndpointAuthMethodsSupported),
	}, nil
}

// tokenAuthStyle is how a client authenticates at a token endpoint that supports methods: in the
// body, as OAuth 2.1 prefers, else by basic authentication, else whichever the endpoint takes.
func tokenAuthStyle(methods []string) oauth2.AuthStyle {
	switch {
	case slices.Contains(methods, "client_secret_post"), slices.Contains(methods, "none"):
		return oauth2.AuthStyleInParams
	case slices.Contains(methods, "client_secret_basic"):
		return oauth2.AuthStyleInHeader
	}
	return oauth2.AuthStyleAutoDetect
}

type metadataURL struct{ url, resource string }

func protectedResource(ctx context.Context, client *http.Client, serverURL string) (*oauthex.ProtectedResourceMetadata, error) {
	var candidates []metadataURL
	if challenged := challengedMetadata(ctx, client, serverURL); challenged != "" {
		candidates = append(candidates, metadataURL{challenged, serverURL})
	}
	u, err := url.Parse(serverURL)
	if err != nil {
		return nil, err
	}
	atPath, atRoot, origin := *u, *u, *u
	atPath.Path, atPath.RawQuery = "/.well-known/oauth-protected-resource/"+strings.TrimLeft(u.Path, "/"), ""
	atRoot.Path, atRoot.RawQuery = "/.well-known/oauth-protected-resource", ""
	origin.Path, origin.RawQuery = "", ""
	candidates = append(candidates, metadataURL{atPath.String(), serverURL}, metadataURL{atRoot.String(), origin.String()})
	for _, c := range candidates {
		prm, err := oauthex.GetProtectedResourceMetadata(ctx, c.url, c.resource, client)
		if err != nil || prm == nil {
			continue
		}
		if len(prm.AuthorizationServers) == 0 {
			return nil, fmt.Errorf("the protected resource metadata at %s names no authorization server", c.url)
		}
		return prm, nil
	}
	return &oauthex.ProtectedResourceMetadata{Resource: serverURL, AuthorizationServers: []string{origin.String()}}, nil
}

// challengedMetadata is the resource metadata URL of the server's answer to a request without a
// token, "" when it names none.
func challengedMetadata(ctx context.Context, client *http.Client, serverURL string) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, serverURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("Accept", "text/event-stream")
	resp, err := client.Do(req)
	if err != nil {
		return ""
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		return ""
	}
	challenges, err := oauthex.ParseWWWAuthenticate(resp.Header.Values("WWW-Authenticate"))
	if err != nil {
		return ""
	}
	for _, c := range challenges {
		if c.Scheme == "bearer" && c.Params["resource_metadata"] != "" {
			return c.Params["resource_metadata"]
		}
	}
	return ""
}

// clientSecret is the client secret o's file holds, "" for a public client.
func clientSecret(o *OAuthSpec) (string, error) {
	if o.ClientSecretFile == "" {
		return "", nil
	}
	raw, err := os.ReadFile(o.ClientSecretFile)
	if err != nil {
		return "", fmt.Errorf("read the client secret file: %w", err)
	}
	return strings.TrimSpace(string(raw)), nil
}

// storedTokens is the OAuth handler of an http server whose tokens a login stored: each request
// reads the token from the store, so every driver uses the one current token, and an expired one
// is refreshed through the store's Refresh, under the row's lock. A token the server refuses
// before it expires is refreshed once through RefreshRejected. The SDK then sends the request once
// more, except a tools/call, which goes out once: the call fails unsent, and the next request
// carries the new token. A refusal of a token a refresh gave needs a person to run
// `legion harness mcp login`, as does a failed refresh.
type storedTokens struct {
	server string
	o      *oauthServer
	secret string
	tokens TokenStore
	client *http.Client

	mu          sync.Mutex
	refreshedTo string // The access token the last refresh of a refused token gave.
}

func (h *storedTokens) TokenSource(context.Context) (oauth2.TokenSource, error) { return h, nil }

func (h *storedTokens) Token() (*oauth2.Token, error) {
	ctx, cancel := context.WithTimeout(context.Background(), refreshTimeout)
	defer cancel()
	tok, err := h.tokens.Get(ctx, h.o.key)
	if err != nil {
		return nil, err
	}
	if tok == nil {
		return nil, loginNeeded(h.server)
	}
	if tok.Valid() {
		return tok, nil
	}
	tok, err = h.tokens.Refresh(ctx, h.o.key, h.refresh(ctx))
	if errors.Is(err, ErrNoToken) {
		return nil, loginNeeded(h.server)
	}
	return tok, err
}

// refresh spends a stored token's refresh token at the authorization server.
func (h *storedTokens) refresh(ctx context.Context) func(*oauth2.Token) (*oauth2.Token, error) {
	cfg := &oauth2.Config{ClientID: h.o.key.ClientID, ClientSecret: h.secret,
		Endpoint: oauth2.Endpoint{AuthURL: h.o.authURL, TokenURL: h.o.tokenURL, AuthStyle: h.o.authStyle}}
	return func(old *oauth2.Token) (*oauth2.Token, error) {
		if old.RefreshToken == "" {
			return nil, loginNeeded(h.server)
		}
		expired := &oauth2.Token{RefreshToken: old.RefreshToken, Expiry: time.Unix(1, 0)}
		return cfg.TokenSource(context.WithValue(ctx, oauth2.HTTPClient, h.client), expired).Token()
	}
}

func (h *storedTokens) Authorize(ctx context.Context, req *http.Request, resp *http.Response) error {
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	sent, ok := strings.CutPrefix(req.Header.Get("Authorization"), "Bearer ")
	if resp.StatusCode != http.StatusUnauthorized || !ok || sent == "" {
		return loginNeeded(h.server)
	}
	h.mu.Lock()
	again := sent == h.refreshedTo
	h.mu.Unlock()
	if again {
		return fmt.Errorf("%w (it refused the token a refresh gave)", loginNeeded(h.server))
	}
	ctx, cancel := context.WithTimeout(ctx, refreshTimeout)
	defer cancel()
	tok, err := h.tokens.RefreshRejected(ctx, h.o.key, sent, h.refresh(ctx))
	if err != nil {
		return fmt.Errorf("%w (its token was refused, and a refresh failed: %v)", loginNeeded(h.server), err)
	}
	h.mu.Lock()
	h.refreshedTo = tok.AccessToken
	h.mu.Unlock()
	if cp := captureOf(req.Context()); cp != nil {
		if _, call := toolsCall(req); call {
			cp.setRefreshed()
			return errRefreshedNotSent
		}
	}
	return nil
}

// errRefreshedNotSent stops the SDK's second attempt at a tools/call its server refused for its
// token: the refresh is stored, and the call is not sent again.
var errRefreshedNotSent = errors.New("the server refused the call's token; a refreshed token is stored for the next request, and the call is not sent again")

// watch is base, which records in the request's capture, when it has one, whether the answer was
// 401: per request, so a refusal of one call never names another call's error.
func (h *storedTokens) watch(base http.RoundTripper) http.RoundTripper {
	return roundTripper(func(r *http.Request) (*http.Response, error) {
		resp, err := base.RoundTrip(r)
		if cp := captureOf(r.Context()); cp != nil && err == nil {
			cp.setRefused(resp.StatusCode == http.StatusUnauthorized)
		}
		if err == nil && resp.StatusCode < 400 {
			// The server took the token a refresh gave, so a later refusal of it is refreshed again.
			token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			h.mu.Lock()
			if token != "" && token == h.refreshedTo {
				h.refreshedTo = ""
			}
			h.mu.Unlock()
		}
		return resp, err
	})
}

// named is err, named a login needed when the server refused the token of the request cp records
// and no refresh followed the refusal.
func (h *storedTokens) named(cp *capture, err error) error {
	if h != nil && err != nil && cp.wasRefused() && !cp.wasRefreshed() && !strings.Contains(err.Error(), "login needed") {
		return fmt.Errorf("%w: %w", loginNeeded(h.server), err)
	}
	return err
}

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// LoginOptions is how a login reaches its person. Open shows them the authorization URL: it opens
// a browser, or prints the URL for them to open, and returns; the login then waits for the
// authorization server's redirect to its loopback callback.
type LoginOptions struct {
	Open func(ctx context.Context, authURL string) error
}

// Login runs the authorization code flow with PKCE for s, an http server of Auth oauth, as its
// pre-registered client alone (no Client ID Metadata Document and no dynamic registration), and
// stores the token it gets in tokens under the key it returns. It connects to the server once, so
// the server's own refusal starts the flow and its acceptance proves the token.
func Login(ctx context.Context, s ServerSpec, tokens TokenStore, o LoginOptions) (TokenKey, error) {
	if s.Type != TypeHTTP || s.Auth != AuthOAuth {
		return TokenKey{}, fmt.Errorf("%s is not an http server of auth oauth", s.Name)
	}
	if p := serverProblems(s); len(p) > 0 {
		return TokenKey{}, errors.New(strings.Join(p, "; "))
	}
	base := http.DefaultTransport
	if t, ok := base.(*http.Transport); ok {
		base = t.Clone()
	}
	client := oauthClient(base)
	server, err := discover(ctx, client, s)
	if err != nil {
		return TokenKey{}, err
	}
	secret, err := clientSecret(s.OAuth)
	if err != nil {
		return TokenKey{}, err
	}
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(s.OAuth.CallbackPort)))
	if err != nil {
		return TokenKey{}, fmt.Errorf("listen for the authorization's callback: %w", err)
	}
	defer ln.Close()
	redirect := fmt.Sprintf("http://localhost:%d/callback", ln.Addr().(*net.TCPAddr).Port)
	callbacks := make(chan *auth.AuthorizationResult, 1)
	callbackServer := &http.Server{ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/callback" {
			http.NotFound(w, r)
			return
		}
		q := r.URL.Query()
		if q.Get("error") != "" {
			http.Error(w, "the authorization server refused: "+q.Get("error")+" "+q.Get("error_description"), http.StatusBadRequest)
			return
		}
		select {
		case callbacks <- &auth.AuthorizationResult{Code: q.Get("code"), State: q.Get("state"), Iss: q.Get("iss")}:
			_, _ = io.WriteString(w, "Legion has the authorization. You can close this window.\n")
		default:
			http.Error(w, "this login already has its authorization", http.StatusConflict)
		}
	})}
	go func() { _ = callbackServer.Serve(ln) }()
	defer callbackServer.Close()

	creds := &oauthex.ClientCredentials{ClientID: s.OAuth.ClientID, Issuer: server.key.Issuer}
	if secret != "" {
		creds.ClientSecretAuth = &oauthex.ClientSecretAuth{ClientSecret: secret}
	}
	var got *oauth2.Token
	cfg := &auth.AuthorizationCodeHandlerConfig{
		PreregisteredClient: creds,
		RedirectURL:         redirect,
		RequestRefreshToken: true,
		Client:              client,
		AuthorizationCodeFetcher: func(ctx context.Context, args *auth.AuthorizationArgs) (*auth.AuthorizationResult, error) {
			if err := o.Open(ctx, args.URL); err != nil {
				return nil, err
			}
			select {
			case r := <-callbacks:
				return r, nil
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		},
		NewTokenSource: func(ctx context.Context, c *oauth2.Config, t *oauth2.Token) (oauth2.TokenSource, error) {
			got = t
			return oauth2.StaticTokenSource(t), nil
		},
	}
	if len(s.OAuth.Scopes) > 0 {
		cfg.ScopeFilter = func([]string) []string { return s.OAuth.Scopes }
	}
	handler, err := auth.NewAuthorizationCodeHandler(cfg)
	if err != nil {
		return TokenKey{}, err
	}
	var rt http.RoundTripper = base
	if len(s.Headers) > 0 {
		rt = staticHeaders{headers: s.Headers, base: rt}
	}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "legion-harness", Version: "1"}, &mcp.ClientOptions{Capabilities: &mcp.ClientCapabilities{}}).
		Connect(ctx, &mcp.StreamableClientTransport{Endpoint: s.URL, HTTPClient: &http.Client{Transport: rt, CheckRedirect: refuseRedirect}, OAuthHandler: handler, DisableStandaloneSSE: true}, nil)
	if err != nil {
		return TokenKey{}, fmt.Errorf("log in to %s: %w", s.Name, err)
	}
	_ = cs.Close()
	if got == nil {
		return TokenKey{}, fmt.Errorf("%s took the connection without asking for authorization", s.Name)
	}
	if err := tokens.Put(ctx, server.key, got); err != nil {
		return TokenKey{}, err
	}
	return server.key, nil
}
