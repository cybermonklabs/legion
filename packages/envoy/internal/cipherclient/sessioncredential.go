package cipherclient

import (
	"context"
	"crypto/ecdsa"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/net/idna"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ctxlock"
	"github.com/sjawhar/envoy/internal/googleidentity"
)

// SessionCredentialConfig names the HTTP origin and the session to trade for. Getenv is
// required: the credential reads each setting through it, and none from the process environment
// itself. Origin is scheme://host[:port]. An empty Session follows the environment's rules. AsOf
// requires Read.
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
	cfg       SessionCredentialConfig
	read      *ReadTrade
	newClient func(context.Context, func(string) string, string, *ReadTrade, SessionClientOptions) (*SessionClient, error)

	attemptRead sync.Once
	attempt     time.Duration

	mu        ctxlock.Mutex
	client    *SessionClient
	clientKey sessionCacheKey
	held      *sessionAccess
	refused   string
	trading   atomic.Pointer[Client]

	device             deviceLoginHeld
	deviceNeedsRefresh bool
}

type deviceLoginHeld struct {
	thumbprint, credentialID string
}

// NewSessionCredential checks the config and defers file reads and network calls to the first
// request. Traded credentials are shared across processes only under an owner-only
// XDG_RUNTIME_DIR. A credential issued by the session runtime stays in its own token file.
// Cache failures go to cfg.Log, or to standard error when cfg.Log is nil.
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
		return nil, errors.New("session credential Getenv is required: pass the function that reads each setting, such as os.Getenv")
	}
	cfg.Origin = origin
	cfg.Session = strings.TrimSpace(cfg.Session)
	c := &SessionCredential{cfg: cfg}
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

func (c *SessionCredential) makeClient(ctx context.Context, getenv func(string) string) (*SessionClient, error) {
	opts := SessionClientOptions{UserAgent: c.cfg.UserAgent, Log: c.cfg.Log}
	if c.newClient != nil {
		return c.newClient(ctx, getenv, c.cfg.Session, c.read, opts)
	}
	client, err := NewSessionClient(ctx, getenv, c.cfg.Session, c.read, opts)
	if err != nil {
		return nil, err
	}
	return client, client.bindPrincipal(ctx)
}

func sessionEnvironment(getenv func(string) string) func(string) string {
	values := make(map[string]string)
	return func(name string) string {
		if value, read := values[name]; read {
			return value
		}
		value := getenv(name)
		values[name] = value
		return value
	}
}

func (c *SessionCredential) attemptBudget() time.Duration {
	c.attemptRead.Do(func() { c.attempt = deviceLoginTradeAttempt(c.cfg.Getenv(tradeAttemptVar)) })
	return c.attempt
}

func (c *SessionCredential) freshHeldToken() bool {
	return c.held != nil && sessionTokenFresh(c.held.token, c.clientKey.Scope, c.client.Client.Now())
}

func (c *SessionCredential) cacheKey(client *SessionClient) sessionCacheKey {
	key := sessionCacheKey{
		Version: sessionCacheVersion, Broker: sessionDigest(client.Client.brokerURL.Raw()),
		Origin: c.cfg.Origin, Principal: client.cachePrincipal, Session: client.Session, Cut: c.cfg.AsOf,
	}
	if c.read != nil {
		key.Scope = oauthwire.ScopeRead
	}
	return key
}

func (c *SessionCredential) heldThroughIdentityOutage(ctx context.Context, client *SessionClient, err error) bool {
	if ctx.Err() != nil || !retryableIdentityRead(err) || client == nil || client.selection == "" ||
		c.held == nil || c.client == nil || client.selection != c.client.selection {
		return false
	}
	key := c.cacheKey(client)
	key.Principal = c.clientKey.Principal
	now := c.client.Client.Now()
	left := c.held.token.Expiry.Sub(now)
	if key != c.clientKey || left <= 0 || key.Scope == oauthwire.ScopeRead && left < sessionReadLeastLife {
		return false
	}
	c.client.Client.logf(ctx, "the identity could not be read to refill the session's broker token; the live token in hand serves until it can")
	return true
}

func retryableIdentityRead(err error) bool {
	var status *googleidentity.StatusError
	if errors.As(err, &status) {
		return status.Status/100 == 5
	}
	var request *url.Error
	if errors.As(err, &request) && request.Op == "parse" {
		return false
	}
	var network net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &network)
}

func (c *SessionCredential) access(ctx context.Context) (*sessionAccess, error) {
	ctx = withLockWaitDeadline(ctx, c.attemptBudget())
	waits, stop := lockWaitContext(ctx)
	defer stop()
	if err := c.mu.LockContext(waits); err != nil {
		if outage := c.tradingOutage(ctx, err); outage != nil {
			return nil, unquotedAnswer(outage)
		}
		return nil, attemptWaitError(ctx, err, "this process's other request for the session's broker token")
	}
	defer c.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if c.freshHeldToken() {
		return c.held, nil
	}
	getenv := sessionEnvironment(c.cfg.Getenv)
	client, err := c.makeClient(ctx, getenv)
	if err != nil {
		if c.heldThroughIdentityOutage(ctx, client, err) {
			return c.held, nil
		}
		return nil, err
	}
	if c.device != (deviceLoginHeld{}) && client.device != (deviceLoginHeld{}) && c.device.thumbprint != client.device.thumbprint {
		return nil, ErrDeviceLoginReplaced
	}
	if client.TokenFile {
		return sessionClientAccess(ctx, client, sessionCacheLookup{})
	}
	key := c.cacheKey(client)
	if c.client != nil && c.clientKey == key {
		previous := c.client.Client
		client.Client.key, client.Client.holderKey = previous.key, previous.holderKey
		client.Client.held.Store(previous.held.Load())
		client.Client.gate.Store(previous.gate.Load())
	} else {
		c.held, c.refused = nil, ""
	}
	c.client, c.clientKey = client, key
	now := client.Client.Now()
	lookup := sessionCacheLookup{dir: getenv("XDG_RUNTIME_DIR"), key: key, log: c.cfg.Log}
	cache, err := lockSessionCache(waits, lookup, true)
	if err != nil {
		return nil, attemptWaitError(ctx, err, "another process's trade of this session's broker token, which holds the session cache lock")
	}
	if cache != nil {
		defer cache.close()
		cache.reclaim(now)
		if kept := cache.live(c.client.Client.Now(), c.refused); kept != nil {
			c.held = kept
			if client.device != (deviceLoginHeld{}) {
				c.device = client.device
			}
			return kept, nil
		}
	}
	if login, ok := client.Client.subject.(*DeviceLoginIdentity); ok && c.deviceNeedsRefresh {
		login.refreshBeforeTrade = true
		client.Client.held.Store(nil)
	}
	if key.Scope == oauthwire.ScopeRead {
		client := c.client.Client
		if held := client.held.Load(); held != nil && held.Expiry.Sub(client.Now()) < sessionReadLeastLife {
			client.drop(ctx, held)
		}
	}
	c.trading.Store(c.client.Client)
	access, err := sessionClientAccess(ctx, c.client, lookup)
	c.trading.Store(nil)
	if err != nil {
		if held := c.held; held != nil && IsFinalRefusal(err) {
			c.forget(held.token.AccessToken)
			if cache != nil {
				cache.drop(held.token.AccessToken)
			}
		}
		return nil, err
	}
	c.held = access
	if client.device != (deviceLoginHeld{}) {
		c.device = client.device
		c.deviceNeedsRefresh = false
	}
	if cache != nil && sessionTokenFresh(access.token, key.Scope, c.client.Client.Now()) {
		cache.store(access)
	}
	return access, nil
}

func (c *SessionCredential) tradingOutage(ctx context.Context, err error) *UnavailableError {
	client := c.trading.Load()
	if client == nil || ctx.Err() != nil || !errors.Is(err, context.DeadlineExceeded) {
		return nil
	}
	_, outage := client.outageLeft(client.Now())
	return outage
}

func (c *SessionCredential) forget(token string) {
	if c.held == nil || c.held.token.AccessToken == token {
		c.held, c.refused = nil, token
		if c.client.device != (deviceLoginHeld{}) {
			c.deviceNeedsRefresh = true
		}
	}
}

func attemptWaitError(ctx context.Context, err error, holder string) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	wait, _ := ctx.Value(lockWaitDeadline{}).(lockWait)
	return fmt.Errorf("wait for %s: it ran past the %s trade attempt budget (%s): %w", holder, wait.budget, tradeAttemptVar, err)
}

type lockWaitDeadline struct{}

type lockWait struct {
	deadline time.Time
	budget   time.Duration
}

func withLockWaitDeadline(ctx context.Context, budget time.Duration) context.Context {
	wait := lockWait{deadline: time.Now().Add(budget), budget: budget}
	if earlier, ok := ctx.Value(lockWaitDeadline{}).(lockWait); ok && earlier.deadline.Before(wait.deadline) {
		return ctx
	}
	return context.WithValue(ctx, lockWaitDeadline{}, wait)
}

func lockWaitContext(ctx context.Context) (context.Context, context.CancelFunc) {
	if wait, ok := ctx.Value(lockWaitDeadline{}).(lockWait); ok {
		return context.WithDeadline(ctx, wait.deadline)
	}
	return context.WithCancel(ctx)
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
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := c.mu.LockContext(ctx); err != nil {
		access.cache.failed("drop rejected credential", err)
		return
	}
	defer c.mu.Unlock()
	token := access.token.AccessToken
	if c.client != nil && c.clientKey == access.cache.key {
		c.forget(token)
		c.client.Client.drop(ctx, access.token)
	}
	cache, _ := lockSessionCache(ctx, access.cache, false)
	if cache != nil {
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
	access, err := t.credential.access(r.Context())
	if err != nil {
		closeCredentialRequest(r)
		return nil, err
	}
	resp, inactive, err := t.send(r, access)
	if !inactive || r.Body != nil && r.Body != http.NoBody && r.GetBody == nil {
		return resp, err
	}
	next, err := t.credential.access(r.Context())
	if err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	if next.token.AccessToken == access.token.AccessToken {
		return resp, nil
	}
	retry := r.Clone(r.Context())
	if r.Body != nil && r.Body != http.NoBody {
		body, err := r.GetBody()
		if err != nil {
			_ = resp.Body.Close()
			return nil, errors.New("could not reopen the request body for credential replay")
		}
		retry.Body = body
	}
	_ = resp.Body.Close()
	resp, _, err = t.send(retry, next)
	return resp, err
}

func (t *sessionCredentialTransport) send(r *http.Request, access *sessionAccess) (*http.Response, bool, error) {
	t.mu.Lock()
	if t.key == nil || !t.key.Equal(access.key) {
		t.key = access.key
		t.signed = NewDPoPTransport(access.key, t.base)
	}
	signer := t.signed
	t.mu.Unlock()
	resp, err := signer.RoundTrip(authorizedCredentialRequest(r, access.token.AccessToken))
	inactive := err == nil && refusedAsNotActive(resp)
	if inactive && !access.tokenFile {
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
