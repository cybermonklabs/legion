package actortoken

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"
	jjson "github.com/go-jose/go-jose/v4/json"
	"github.com/sjawhar/envoy/clock"
)

const (
	discoveryPath = "/.well-known/openid-configuration"
	// keySetMaxAge is how long a fetched key set verifies tokens. After it, the next verification
	// fetches the set again, so a key the issuer removes stops verifying within this time.
	keySetMaxAge = 5 * time.Minute
	// keySetRefetchSpacing is the least time between the end of one fetch for an issuer and the start
	// of the next. A token with a key ID the set lacks waits for it, so invented key IDs cost the
	// issuer at most one fetch in this time.
	keySetRefetchSpacing = 10 * time.Second
	fetchTimeout         = 10 * time.Second
	maxDocumentBytes     = 1 << 20
	minRSABits           = 2048
)

// issuerKeys holds one issuer's key set and fetches it from the issuer's discovery document.
type issuerKeys struct {
	url    string
	caFile string
	client *http.Client
	clock  clock.Clock

	mu sync.Mutex
	// keys is the set from the last fetch that succeeded, fetched at fetchedAt.
	keys      []jose.JSONWebKey
	fetched   bool
	fetchedAt time.Time
	// attemptedAt is when the last fetch ended, and failure is its error when it failed.
	attempted   bool
	attemptedAt time.Time
	failure     error
	// inflight is closed when the running fetch ends; nil when none runs.
	inflight chan struct{}
}

func newIssuerKeys(issuer Issuer, client *http.Client, c clock.Clock) (*issuerKeys, error) {
	keys := &issuerKeys{url: issuer.URL, caFile: issuer.CAFile, client: client, clock: c}
	if issuer.CAFile != "" {
		if _, _, err := keys.httpClient(); err != nil {
			return nil, err
		}
	}
	return keys, nil
}

// key returns the public key for kid in the issuer's key set, checked against alg. It fetches the
// set when it has none, when it is older than keySetMaxAge, or when it lacks kid, but never sooner
// than keySetRefetchSpacing after the last fetch ended.
func (k *issuerKeys) key(ctx context.Context, kid string, alg jose.SignatureAlgorithm) (crypto.PublicKey, error) {
	for {
		k.mu.Lock()
		if inflight := k.inflight; inflight != nil {
			k.mu.Unlock()
			select {
			case <-inflight:
				continue
			case <-ctx.Done():
				return nil, fmt.Errorf("%w: waiting for its fetch: %w", ErrKeySet, context.Cause(ctx))
			}
		}
		now := k.clock.Now()
		if k.fetched && now.Sub(k.fetchedAt) < keySetMaxAge {
			if key, found, err := usableKey(k.keys, kid, alg); found {
				k.mu.Unlock()
				if err != nil {
					return nil, fmt.Errorf("%w: %w", ErrSignature, err)
				}
				return key, nil
			}
		}
		if k.attempted && now.Sub(k.attemptedAt) < keySetRefetchSpacing {
			failure := k.failure
			k.mu.Unlock()
			if failure != nil {
				return nil, fmt.Errorf("%w: %w", ErrKeySet, failure)
			}
			return nil, fmt.Errorf("%w: the set was fetched less than %s ago", ErrUnknownKey, keySetRefetchSpacing)
		}
		inflight := make(chan struct{})
		k.inflight = inflight
		k.mu.Unlock()
		// The fetch runs apart from the caller, so a caller that gives up neither stops it nor records
		// its own cancellation as the issuer's failure.
		go k.refresh(context.WithoutCancel(ctx), inflight)
	}
}

func (k *issuerKeys) refresh(ctx context.Context, inflight chan struct{}) {
	ctx, cancel := k.clock.WithTimeout(ctx, fetchTimeout)
	defer cancel()
	keys, err := k.fetch(ctx)
	k.mu.Lock()
	defer k.mu.Unlock()
	now := k.clock.Now()
	k.attempted, k.attemptedAt, k.failure = true, now, err
	if err == nil {
		k.keys, k.fetched, k.fetchedAt = keys, true, now
	}
	k.inflight = nil
	close(inflight)
}

// fetch reads the issuer's discovery document, checks that it names the issuer, and reads the key
// set at its jwks_uri. It keeps the public signing keys it can parse and ignores the rest, as RFC
// 7517 section 5 asks.
func (k *issuerKeys) fetch(ctx context.Context) ([]jose.JSONWebKey, error) {
	client, closeIdle, err := k.httpClient()
	if err != nil {
		return nil, err
	}
	defer closeIdle()
	var discovery struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	if err := getJSON(ctx, client, k.url+discoveryPath, &discovery); err != nil {
		return nil, fmt.Errorf("discovery document: %w", err)
	}
	if discovery.Issuer != k.url {
		return nil, fmt.Errorf("%w: %s names %q, not %s", ErrDiscoveryIssuer, k.url+discoveryPath, discovery.Issuer, k.url)
	}
	jwksURI, err := url.Parse(discovery.JWKSURI)
	if err != nil || jwksURI.Scheme != "https" || jwksURI.Host == "" {
		return nil, fmt.Errorf("discovery document at %s names jwks_uri %q, which is not an https URL", k.url+discoveryPath, discovery.JWKSURI)
	}
	var set struct {
		Keys []jjson.RawMessage `json:"keys"`
	}
	if err := getJSON(ctx, client, discovery.JWKSURI, &set); err != nil {
		return nil, fmt.Errorf("key set: %w", err)
	}
	keys := make([]jose.JSONWebKey, 0, len(set.Keys))
	for _, raw := range set.Keys {
		var key jose.JSONWebKey
		if err := key.UnmarshalJSON(raw); err != nil {
			continue
		}
		if !key.IsPublic() || (key.Use != "" && key.Use != "sig") {
			continue
		}
		keys = append(keys, key)
	}
	return keys, nil
}

// httpClient returns the client for one fetch and a function that closes its idle connections. With
// a CA file, the client's transport is a clone that trusts only the file's roots, read now.
func (k *issuerKeys) httpClient() (*http.Client, func(), error) {
	client := *k.client
	client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if k.caFile == "" {
		return &client, func() {}, nil
	}
	roots, err := readRoots(k.caFile)
	if err != nil {
		return nil, nil, err
	}
	transport, err := transportWithRoots(client.Transport, roots)
	if err != nil {
		return nil, nil, err
	}
	client.Transport = transport
	return &client, transport.CloseIdleConnections, nil
}

func readRoots(path string) (*x509.CertPool, error) {
	bundle, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("CA file: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(bundle) {
		return nil, fmt.Errorf("CA file %s holds no PEM certificate", path)
	}
	return roots, nil
}

func transportWithRoots(base http.RoundTripper, roots *x509.CertPool) (*http.Transport, error) {
	var transport *http.Transport
	switch t := base.(type) {
	case nil:
		if defaultTransport, ok := http.DefaultTransport.(*http.Transport); ok {
			transport = defaultTransport.Clone()
		} else {
			transport = &http.Transport{Proxy: http.ProxyFromEnvironment}
		}
	case *http.Transport:
		transport = t.Clone()
	default:
		return nil, fmt.Errorf("an issuer with a CA file needs the HTTP client's transport to be an *http.Transport, not %T", base)
	}
	config := &tls.Config{MinVersion: tls.VersionTLS12}
	if transport.TLSClientConfig != nil {
		config = transport.TLSClientConfig.Clone()
	}
	config.RootCAs = roots
	config.InsecureSkipVerify = false
	transport.TLSClientConfig = config
	return transport, nil
}

func getJSON(ctx context.Context, client *http.Client, target string, into any) error {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/json")
	response, err := client.Do(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s: status %s", target, response.Status)
	}
	body, err := io.ReadAll(io.LimitReader(response.Body, maxDocumentBytes+1))
	if err != nil {
		return fmt.Errorf("GET %s: %w", target, err)
	}
	if len(body) > maxDocumentBytes {
		return fmt.Errorf("GET %s: the body is longer than %d bytes", target, maxDocumentBytes)
	}
	if err := jjson.Unmarshal(body, into); err != nil {
		return fmt.Errorf("GET %s: %w", target, err)
	}
	return nil
}

// usableKey returns the key with kid that can check an alg signature. found says whether the set has
// any key with kid; err says why none of them fits alg.
func usableKey(keys []jose.JSONWebKey, kid string, alg jose.SignatureAlgorithm) (key crypto.PublicKey, found bool, err error) {
	for _, candidate := range keys {
		if candidate.KeyID != kid {
			continue
		}
		found = true
		if key, err = keyFor(candidate, alg); err == nil {
			return key, true, nil
		}
	}
	return nil, found, err
}

func keyFor(key jose.JSONWebKey, alg jose.SignatureAlgorithm) (crypto.PublicKey, error) {
	if key.Algorithm != "" && key.Algorithm != string(alg) {
		return nil, fmt.Errorf("the key set marks the key for %s, and the token is signed with %s", algorithmName(key.Algorithm), alg)
	}
	switch alg {
	case jose.ES256:
		public, ok := key.Key.(*ecdsa.PublicKey)
		if !ok || public.Curve == nil || public.Curve.Params().Name != "P-256" {
			return nil, errors.New("the key is not a P-256 key, and the token is signed with ES256")
		}
		return public, nil
	case jose.RS256:
		public, ok := key.Key.(*rsa.PublicKey)
		if !ok {
			return nil, errors.New("the key is not an RSA key, and the token is signed with RS256")
		}
		if public.N.BitLen() < minRSABits {
			return nil, fmt.Errorf("the RSA key has %d bits, fewer than %d", public.N.BitLen(), minRSABits)
		}
		return public, nil
	}
	return nil, fmt.Errorf("%w: %s", ErrAlgorithm, algorithmName(string(alg)))
}
