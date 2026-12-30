package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/net/idna"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ctxlock"
)

// SessionCredentialConfig names the HTTP origin and the session to trade for. Origin is
// scheme://host[:port]. An empty Session follows the environment's rules. AsOf requires Read.
type SessionCredentialConfig struct {
	Getenv    func(string) string
	Origin    string
	Session   string
	Read      bool
	AsOf      string
	UserAgent string
	Log       *slog.Logger
}

// SessionCredential obtains a broker token and its proof key for one HTTP origin.
type SessionCredential struct {
	cfg         SessionCredentialConfig
	read        *ReadTrade
	newClient   func(context.Context, func(string) string, string, *ReadTrade, SessionClientOptions) (*SessionClient, error)
	principal   func(func(string) string) (string, error)
	brokerRoute func(func(string) string) error

	mu        ctxlock.Mutex
	client    *SessionClient
	clientKey sessionCacheKey
	held      *sessionAccess
	refused   string
}

// NewSessionCredential checks the config and defers file reads and network calls to the first
// request. Traded credentials are shared across processes only under an owner-only
// XDG_RUNTIME_DIR. A credential issued by the session runtime stays in its own token file.
func NewSessionCredential(cfg SessionCredentialConfig) (*SessionCredential, error) {
	u, err := url.Parse(cfg.Origin)
	origin := credentialOrigin(u)
	if err != nil || origin == "" || u.Path != "" || u.User != nil || strings.HasSuffix(u.Host, ":") || strings.ContainsAny(cfg.Origin, "?#") {
		return nil, errors.New("session credential origin must be scheme://host[:port] using http or https")
	}
	if cfg.AsOf != "" && !cfg.Read {
		return nil, errors.New("session credential AsOf requires Read")
	}
	if cfg.Getenv == nil {
		cfg.Getenv = os.Getenv
	}
	cfg.Origin = origin
	cfg.Session = strings.TrimSpace(cfg.Session)
	c := &SessionCredential{cfg: cfg, newClient: NewSessionClient, principal: SessionPrincipal, brokerRoute: BrokerRoute}
	if cfg.Read {
		c.read = &ReadTrade{AsOf: cfg.AsOf}
	}
	return c, nil
}

// Transport presents the credential only to the origin named by the config. Pass nil for
// http.DefaultTransport.
func (c *SessionCredential) Transport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &sessionCredentialTransport{credential: c, base: base}
}

func (c *SessionCredential) makeClient(ctx context.Context) (*SessionClient, error) {
	return c.newClient(ctx, c.cfg.Getenv, c.cfg.Session, c.read, SessionClientOptions{
		UserAgent: c.cfg.UserAgent, Log: c.cfg.Log,
	})
}

func (c *SessionCredential) access(ctx context.Context) (*sessionAccess, error) {
	if err := c.mu.LockContext(ctx); err != nil {
		return nil, err
	}
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	getenv := c.cfg.Getenv
	if err := c.brokerRoute(getenv); err != nil {
		return nil, err
	}
	if strings.TrimSpace(getenv(IdentityVar)) == IdentityTokenFile {
		client, err := c.makeClient(ctx)
		if err != nil {
			return nil, err
		}
		return sessionClientAccess(ctx, client, sessionCacheLookup{})
	}
	principal, err := c.principal(getenv)
	if err != nil {
		return nil, err
	}
	key := sessionCacheKey{
		Version: sessionCacheVersion, Broker: WithoutTrailingSlashes(strings.TrimSpace(getenv(BrokerURLVar))),
		Origin: c.cfg.Origin, Principal: principal, Session: c.cfg.Session, Cut: c.cfg.AsOf,
	}
	if c.read != nil {
		key.Scope = oauthwire.ScopeRead
	}
	if c.client == nil || c.clientKey != key {
		client, err := c.makeClient(ctx)
		if err != nil {
			return nil, err
		}
		c.client, c.clientKey, c.held, c.refused = client, key, nil, ""
	}
	if c.client.TokenFile {
		return sessionClientAccess(ctx, c.client, sessionCacheLookup{})
	}
	now := c.client.Client.Now()
	if c.held != nil && sessionTokenFresh(c.held.token, key.Scope, now) {
		return c.held, nil
	}
	lookup := sessionCacheLookup{dir: getenv("XDG_RUNTIME_DIR"), key: key}
	cache, err := lockSessionCache(ctx, lookup, true)
	if err != nil {
		return nil, err
	}
	if cache != nil {
		defer cache.close()
		if kept := cache.live(c.client.Client.Now(), c.refused); kept != nil {
			c.held = kept
			return kept, nil
		}
	}
	if key.Scope == oauthwire.ScopeRead {
		client := c.client.Client
		if held := client.held.Load(); held != nil && held.Expiry.Sub(client.Now()) < sessionReadLeastLife {
			client.drop(ctx, held)
		}
	}
	access, err := sessionClientAccess(ctx, c.client, lookup)
	if err != nil {
		return nil, err
	}
	c.held = access
	if cache != nil && sessionTokenFresh(access.token, key.Scope, c.client.Client.Now()) {
		cache.store(access)
	}
	return access, nil
}

func sessionClientAccess(ctx context.Context, client *SessionClient, lookup sessionCacheLookup) (*sessionAccess, error) {
	token, err := client.Client.Token(ctx)
	if err != nil {
		return nil, unquotedAnswer(err)
	}
	if !validFileAccessToken(token.AccessToken) {
		return nil, errors.New("the broker credential does not hold a usable DPoP access token")
	}
	return &sessionAccess{token: token, key: client.Client.Key(), session: client.Session, cache: lookup, tokenFile: client.TokenFile}, nil
}

func (c *SessionCredential) drop(ctx context.Context, access *sessionAccess) {
	if err := c.mu.LockContext(ctx); err != nil {
		return
	}
	defer c.mu.Unlock()
	token := access.token.AccessToken
	if c.client != nil && c.clientKey == access.cache.key {
		if c.held == nil || c.held.token.AccessToken == token {
			c.held = nil
			c.refused = token
		}
		c.client.Client.drop(ctx, access.token)
	}
	cache, err := lockSessionCache(ctx, access.cache, false)
	if err == nil && cache != nil {
		defer cache.close()
		cache.drop(token)
	}
}

type sessionCredentialTransport struct {
	credential *SessionCredential
	base       http.RoundTripper
	mu         sync.Mutex
	key        *ecdsa.PrivateKey
	signed     http.RoundTripper
}

func (t *sessionCredentialTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if credentialRequestOrigin(r) != t.credential.cfg.Origin {
		closeCredentialRequest(r)
		return nil, errors.New("session credential can be sent only to its configured HTTP origin")
	}
	resp, inactive, err := t.send(r)
	if !inactive || r.Body != nil && r.Body != http.NoBody && r.GetBody == nil {
		return resp, err
	}
	retry := r.Clone(r.Context())
	if r.Body != nil && r.Body != http.NoBody {
		body, err := r.GetBody()
		if err != nil {
			return resp, nil
		}
		retry.Body = body
	}
	_ = resp.Body.Close()
	resp, _, err = t.send(retry)
	return resp, err
}

func (t *sessionCredentialTransport) send(r *http.Request) (*http.Response, bool, error) {
	access, err := t.credential.access(r.Context())
	if err != nil {
		closeCredentialRequest(r)
		return nil, false, err
	}
	t.mu.Lock()
	if t.key != access.key {
		t.key = access.key
		t.signed = NewDPoPTransport(access.key, t.base)
	}
	signer := t.signed
	t.mu.Unlock()
	resp, err := signer.RoundTrip(authorizedCredentialRequest(r, access.token.AccessToken))
	inactive := !access.tokenFile && err == nil && resp.StatusCode == http.StatusUnauthorized &&
		resp.Body != nil && refusedAsNotActive(resp)
	if inactive {
		t.credential.drop(r.Context(), access)
	}
	return resp, inactive, err
}

func authorizedCredentialRequest(r *http.Request, token string) *http.Request {
	presented := r.Clone(r.Context())
	if presented.Header == nil {
		presented.Header = make(http.Header)
	}
	presented.Header.Set("Authorization", "DPoP "+token)
	return presented
}

func closeCredentialRequest(r *http.Request) {
	if r.Body != nil {
		_ = r.Body.Close()
	}
}

func credentialRequestOrigin(r *http.Request) string {
	origin := credentialOrigin(r.URL)
	if origin != "" && r.Host != "" && r.Host != r.URL.Host {
		if credentialOrigin(&url.URL{Scheme: r.URL.Scheme, Host: r.Host}) != origin {
			return ""
		}
	}
	return origin
}

func credentialOrigin(u *url.URL) string {
	if u == nil || u.Opaque != "" || u.Hostname() == "" {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return ""
	}
	host := u.Hostname()
	if strings.Contains(host, ":") {
		ip, err := netip.ParseAddr(host)
		if err != nil || ip.Zone() != "" || !strings.HasPrefix(u.Host, "[") {
			return ""
		}
		host = ip.String()
	} else {
		ascii, err := idna.Lookup.ToASCII(host)
		if err != nil || ascii == "" {
			return ""
		}
		host = strings.ToLower(ascii)
	}
	if port := u.Port(); port != "" {
		p, err := strconv.ParseUint(port, 10, 16)
		if err != nil {
			return ""
		}
		if !(scheme == "http" && p == 80 || scheme == "https" && p == 443) {
			return scheme + "://" + net.JoinHostPort(host, strconv.FormatUint(p, 10))
		}
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return scheme + "://" + host
}
