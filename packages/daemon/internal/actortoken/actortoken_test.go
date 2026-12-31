package actortoken

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"
	"github.com/sjawhar/envoy/clock/clocktest"
)

const (
	launcherAudience = "https://launcher.legion.internal.theorem.dev"
	gatewayAudience  = "https://model-gateway.internal.theorem.dev"
	actorUID         = "4f9c3a1e-8d2b-4c77-9e0a-6b5f1d2c3e4a"
)

var start = time.Date(2026, time.December, 31, 12, 0, 0, 0, time.UTC)

func TestVerify(t *testing.T) {
	ca := newCA(t, "issuer-ca")
	es := newES256(t, "es-1")
	rs := newRS256(t, "rs-1")
	// stranger has the key ID of a published key, and a private key the issuer never published.
	stranger := newES256(t, "es-1")

	type fixture struct {
		idp      *issuerServer
		clock    *clocktest.Fake
		verifier *Verifier
	}
	setup := func(t *testing.T) fixture {
		t.Helper()
		idp := newIssuerServer(t, ca, es, rs)
		clk := clocktest.New(start)
		return fixture{idp: idp, clock: clk, verifier: mustNew(t, []Issuer{{URL: idp.url(), CAFile: ca.file}}, WithClock(clk))}
	}

	t.Run("valid ES256 token returns the actor", func(t *testing.T) {
		f := setup(t)
		got := accepted(t, f.verifier, mint(t, es, actorClaims(f.idp.url(), start)))
		want := Actor{Issuer: f.idp.url(), Atespace: "team-a", Name: "agent-1", UID: actorUID}
		if got != want {
			t.Fatalf("Verify returned %+v; want %+v", got, want)
		}
		if fetches := f.idp.keySets.Load(); fetches != 1 {
			t.Fatalf("the issuer served its key set %d times; want 1", fetches)
		}
	})

	t.Run("valid RS256 token returns the actor", func(t *testing.T) {
		f := setup(t)
		got := accepted(t, f.verifier, mint(t, rs, actorClaims(f.idp.url(), start)))
		want := Actor{Issuer: f.idp.url(), Atespace: "team-a", Name: "agent-1", UID: actorUID}
		if got != want {
			t.Fatalf("Verify returned %+v; want %+v", got, want)
		}
	})

	t.Run("audience among several and as a single string", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start)
		claims["aud"] = []string{gatewayAudience, launcherAudience}
		accepted(t, f.verifier, mint(t, es, claims))
		claims["aud"] = launcherAudience
		accepted(t, f.verifier, mint(t, es, claims))
	})

	t.Run("empty token", func(t *testing.T) {
		f := setup(t)
		refused(t, f.verifier, "", launcherAudience, ErrEmpty)
		f.idp.wantNoFetch(t)
	})

	t.Run("not a compact JWS", func(t *testing.T) {
		f := setup(t)
		refused(t, f.verifier, "not-a-token-at-all", launcherAudience, ErrMalformed)
		refused(t, f.verifier, "eyJhbGciOiJFUzI1NiJ9.e30", launcherAudience, ErrMalformed)
		f.idp.wantNoFetch(t)
	})

	t.Run("unknown issuer", func(t *testing.T) {
		f := setup(t)
		refused(t, f.verifier, mint(t, es, actorClaims("https://idp.other.svc", start)), launcherAudience, ErrIssuer)
		f.idp.wantNoFetch(t)
	})

	t.Run("discovery document names another issuer", func(t *testing.T) {
		f := setup(t)
		f.idp.setDiscoveryIssuer("https://idp.ate-system.svc")
		err := refused(t, f.verifier, mint(t, es, actorClaims(f.idp.url(), start)), launcherAudience, ErrKeySet)
		if !errors.Is(err, ErrDiscoveryIssuer) {
			t.Fatalf("Verify refused with %q; want it to wrap %q", err, ErrDiscoveryIssuer)
		}
		if fetches := f.idp.keySets.Load(); fetches != 0 {
			t.Fatalf("the issuer served its key set %d times after a mismatched discovery document; want 0", fetches)
		}
	})

	t.Run("wrong signature from a key not in the set", func(t *testing.T) {
		f := setup(t)
		refused(t, f.verifier, mint(t, stranger, actorClaims(f.idp.url(), start)), launcherAudience, ErrSignature)
	})

	t.Run("key ID of a key for another algorithm", func(t *testing.T) {
		f := setup(t)
		// Signed RS256 with the RSA key, under the key ID of the published ES256 key.
		refused(t, f.verifier, mint(t, rs.withKID(es.kid), actorClaims(f.idp.url(), start)), launcherAudience, ErrSignature)
	})

	t.Run("alg none", func(t *testing.T) {
		f := setup(t)
		refused(t, f.verifier, unsigned(t, es.kid, actorClaims(f.idp.url(), start)), launcherAudience, ErrAlgorithm)
		f.idp.wantNoFetch(t)
	})

	t.Run("alg HS256", func(t *testing.T) {
		f := setup(t)
		refused(t, f.verifier, mintHS256(t, es.kid, actorClaims(f.idp.url(), start)), launcherAudience, ErrAlgorithm)
		f.idp.wantNoFetch(t)
	})

	t.Run("audience of the model gateway when the launcher audience is asked", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start)
		claims["aud"] = []string{gatewayAudience}
		refused(t, f.verifier, mint(t, es, claims), launcherAudience, ErrAudience)
	})

	t.Run("expired", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start.Add(-2*time.Hour))
		claims["exp"] = start.Add(-Leeway - time.Second).Unix()
		refused(t, f.verifier, mint(t, es, claims), launcherAudience, ErrExpired)
	})

	t.Run("expired within the leeway", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start.Add(-2*time.Hour))
		claims["exp"] = start.Add(-Leeway / 2).Unix()
		accepted(t, f.verifier, mint(t, es, claims))
	})

	t.Run("expires as the clock moves on", func(t *testing.T) {
		f := setup(t)
		raw := mint(t, es, actorClaims(f.idp.url(), start))
		accepted(t, f.verifier, raw)
		f.clock.Advance(time.Hour + Leeway)
		refused(t, f.verifier, raw, launcherAudience, ErrExpired)
	})

	t.Run("no expiry", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start)
		delete(claims, "exp")
		refused(t, f.verifier, mint(t, es, claims), launcherAudience, ErrClaims)
	})

	t.Run("not before in the future beyond the leeway", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start)
		claims["nbf"] = start.Add(Leeway + time.Second).Unix()
		refused(t, f.verifier, mint(t, es, claims), launcherAudience, ErrNotYetValid)
	})

	t.Run("not before in the future within the leeway", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start)
		claims["nbf"] = start.Add(Leeway / 2).Unix()
		accepted(t, f.verifier, mint(t, es, claims))
	})

	t.Run("worker-for-actor token", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start)
		delete(claims, actorClaim)
		claims["sub"] = "worker-for-actor/a/b"
		claims[workerClaim] = map[string]any{"atespace": "a", "actorName": "b", "actorUID": actorUID}
		refused(t, f.verifier, mint(t, es, claims), launcherAudience, ErrWorkerToken)
	})

	t.Run("actor subject with a worker-for-actor claim", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start)
		claims[workerClaim] = map[string]any{"atespace": "team-a", "actorName": "agent-1", "actorUID": actorUID}
		refused(t, f.verifier, mint(t, es, claims), launcherAudience, ErrWorkerToken)
	})

	t.Run("worker-for-actor subject without the worker claim", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start)
		claims["sub"] = "worker-for-actor/team-a/agent-1"
		refused(t, f.verifier, mint(t, es, claims), launcherAudience, ErrWorkerToken)
	})

	t.Run("subject that does not match the actor claim", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start)
		claims["sub"] = "actor/team-a/agent-2"
		refused(t, f.verifier, mint(t, es, claims), launcherAudience, ErrSubject)
		claims["sub"] = "team-a/agent-1"
		refused(t, f.verifier, mint(t, es, claims), launcherAudience, ErrSubject)
	})

	t.Run("missing actorUID", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start)
		claims[actorClaim] = map[string]any{"atespace": "team-a", "actorName": "agent-1"}
		refused(t, f.verifier, mint(t, es, claims), launcherAudience, ErrClaims)
	})

	t.Run("missing actor claim", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start)
		delete(claims, actorClaim)
		refused(t, f.verifier, mint(t, es, claims), launcherAudience, ErrClaims)
	})

	t.Run("a key published after the first fetch verifies after a refetch", func(t *testing.T) {
		f := setup(t)
		accepted(t, f.verifier, mint(t, es, actorClaims(f.idp.url(), start)))
		es2 := newES256(t, "es-2")
		f.idp.publish(es, rs, es2)
		rotated := mint(t, es2, actorClaims(f.idp.url(), start))
		// Inside the refetch spacing the verifier does not fetch again, so the new key ID is unknown.
		refused(t, f.verifier, rotated, launcherAudience, ErrUnknownKey)
		if fetches := f.idp.keySets.Load(); fetches != 1 {
			t.Fatalf("the issuer served its key set %d times inside the refetch spacing; want 1", fetches)
		}
		f.clock.Advance(keySetRefetchSpacing)
		accepted(t, f.verifier, rotated)
		if fetches := f.idp.keySets.Load(); fetches != 2 {
			t.Fatalf("the issuer served its key set %d times; want 2", fetches)
		}
		// The first key still verifies from the refetched set.
		accepted(t, f.verifier, mint(t, es, actorClaims(f.idp.url(), start)))
	})

	t.Run("a flood of unknown key IDs causes a bounded number of fetches", func(t *testing.T) {
		f := setup(t)
		accepted(t, f.verifier, mint(t, es, actorClaims(f.idp.url(), start)))
		flood := make([]string, 50)
		for i := range flood {
			flood[i] = mint(t, stranger.withKID(rand.Text()), actorClaims(f.idp.url(), start))
		}

		f.clock.Advance(keySetRefetchSpacing)
		before := f.idp.keySets.Load()
		errs := make([]error, len(flood))
		var wg sync.WaitGroup
		for i, raw := range flood {
			wg.Go(func() { _, errs[i] = f.verifier.Verify(t.Context(), raw, launcherAudience) })
		}
		wg.Wait()
		for i, err := range errs {
			if !errors.Is(err, ErrUnknownKey) {
				t.Fatalf("token %d of the concurrent flood: Verify returned %v; want %q", i, err, ErrUnknownKey)
			}
		}
		if concurrent := f.idp.keySets.Load() - before; concurrent != 1 {
			t.Fatalf("50 concurrent tokens with unknown key IDs caused %d key-set fetches; want 1", concurrent)
		}

		before = f.idp.keySets.Load()
		for _, raw := range flood {
			f.clock.Advance(time.Second)
			refused(t, f.verifier, raw, launcherAudience, ErrUnknownKey)
		}
		// At most one fetch in ten seconds: a fixed bound, so a shorter spacing fails here.
		const bound = 5
		sequential := f.idp.keySets.Load() - before
		if sequential > bound || sequential < 1 {
			t.Fatalf("50 tokens with unknown key IDs, one a second, caused %d key-set fetches; want 1 to %d", sequential, bound)
		}
		t.Logf("key-set fetches: 1 for 50 concurrent unknown key IDs, %d for 50 sequential ones over 50s (bound %d)", sequential, bound)
	})

	t.Run("a key the issuer removes stops verifying once the cached set is too old", func(t *testing.T) {
		f := setup(t)
		raw := mint(t, es, actorClaims(f.idp.url(), start))
		accepted(t, f.verifier, raw)
		f.idp.publish(rs)
		f.clock.Advance(keySetMaxAge - time.Second)
		accepted(t, f.verifier, raw)
		f.clock.Advance(time.Second)
		refused(t, f.verifier, raw, launcherAudience, ErrUnknownKey)
		if fetches := f.idp.keySets.Load(); fetches != 2 {
			t.Fatalf("the issuer served its key set %d times; want 2", fetches)
		}
	})

	t.Run("a failed fetch is reported and not retried inside the spacing", func(t *testing.T) {
		f := setup(t)
		raw := mint(t, es, actorClaims(f.idp.url(), start))
		f.idp.setDiscoveryStatus(http.StatusServiceUnavailable)
		refused(t, f.verifier, raw, launcherAudience, ErrKeySet)
		f.idp.setDiscoveryStatus(0)
		refused(t, f.verifier, raw, launcherAudience, ErrKeySet)
		if fetches := f.idp.discoveries.Load(); fetches != 1 {
			t.Fatalf("the issuer served its discovery document %d times inside the spacing; want 1", fetches)
		}
		f.clock.Advance(keySetRefetchSpacing)
		accepted(t, f.verifier, raw)
	})

	t.Run("without a CA file the system roots refuse the private CA", func(t *testing.T) {
		f := setup(t)
		v := mustNew(t, []Issuer{{URL: f.idp.url()}}, WithClock(f.clock))
		err := refused(t, v, mint(t, es, actorClaims(f.idp.url(), start)), launcherAudience, ErrKeySet)
		var unknownAuthority x509.UnknownAuthorityError
		if !errors.As(err, &unknownAuthority) {
			t.Fatalf("Verify refused with %q; want an unknown-authority error", err)
		}
	})

	t.Run("without a CA file the given client's roots apply", func(t *testing.T) {
		f := setup(t)
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca.pool}}}
		v := mustNew(t, []Issuer{{URL: f.idp.url()}}, WithClock(f.clock), WithHTTPClient(client))
		accepted(t, v, mint(t, es, actorClaims(f.idp.url(), start)))
	})

	t.Run("the CA file replaces the given client's roots", func(t *testing.T) {
		f := setup(t)
		other := newCA(t, "other-ca")
		client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca.pool}}}
		v := mustNew(t, []Issuer{{URL: f.idp.url(), CAFile: other.file}}, WithClock(f.clock), WithHTTPClient(client))
		err := refused(t, v, mint(t, es, actorClaims(f.idp.url(), start)), launcherAudience, ErrKeySet)
		var unknownAuthority x509.UnknownAuthorityError
		if !errors.As(err, &unknownAuthority) {
			t.Fatalf("Verify refused with %q; want an unknown-authority error", err)
		}
	})

	t.Run("a given client with the CA file", func(t *testing.T) {
		f := setup(t)
		v := mustNew(t, []Issuer{{URL: f.idp.url(), CAFile: ca.file}}, WithClock(f.clock), WithHTTPClient(&http.Client{Timeout: 5 * time.Second}))
		accepted(t, v, mint(t, es, actorClaims(f.idp.url(), start)))
	})
}

func TestNewRefusesBadConfiguration(t *testing.T) {
	ca := newCA(t, "issuer-ca")
	dir := t.TempDir()
	notPEM := filepath.Join(dir, "not-pem.txt")
	if err := os.WriteFile(notPEM, []byte("no certificate here\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	const good = "https://idp.ate-system.svc"
	opaque := &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		return nil, errors.New("unused")
	})}
	cases := []struct {
		name    string
		issuers []Issuer
		options []Option
		want    string
	}{
		{"no issuer", nil, nil, "no issuer"},
		{"http scheme", []Issuer{{URL: "http://idp.ate-system.svc"}}, nil, "not https"},
		{"no scheme", []Issuer{{URL: "idp.ate-system.svc"}}, nil, "not https"},
		{"empty URL", []Issuer{{URL: ""}}, nil, "not https"},
		{"no host", []Issuer{{URL: "https://"}}, nil, "no host"},
		{"trailing slash", []Issuer{{URL: good + "/"}}, nil, "has a path"},
		{"path", []Issuer{{URL: good + "/issuer"}}, nil, "has a path"},
		{"query", []Issuer{{URL: good + "?x=1"}}, nil, "has a query"},
		{"empty query", []Issuer{{URL: good + "?"}}, nil, "has a query"},
		{"fragment", []Issuer{{URL: good + "#f"}}, nil, "has a fragment"},
		{"user information", []Issuer{{URL: "https://user@idp.ate-system.svc"}}, nil, "user information"},
		{"uppercase scheme", []Issuer{{URL: "HTTPS://idp.ate-system.svc"}}, nil, "canonical"},
		{"issuer twice", []Issuer{{URL: good}, {URL: good}}, nil, "configured twice"},
		{"missing CA file", []Issuer{{URL: good, CAFile: filepath.Join(dir, "absent.pem")}}, nil, "CA file"},
		{"CA file without a certificate", []Issuer{{URL: good, CAFile: notPEM}}, nil, "holds no PEM certificate"},
		{"CA file and a transport that takes no roots", []Issuer{{URL: good, CAFile: ca.file}}, []Option{WithHTTPClient(opaque)}, "*http.Transport"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			v, err := New(c.issuers, c.options...)
			if err == nil {
				t.Fatalf("New accepted %+v", c.issuers)
			}
			if v != nil {
				t.Fatalf("New returned a verifier with its error %q", err)
			}
			if !strings.Contains(err.Error(), c.want) {
				t.Fatalf("New refused with %q; want it to say %q", err, c.want)
			}
		})
	}

	t.Run("an origin with a port", func(t *testing.T) {
		mustNew(t, []Issuer{{URL: good + ":8443"}, {URL: "https://cluster-a.idp.example.com", CAFile: ca.file}})
	})
}

func mustNew(t *testing.T, issuers []Issuer, options ...Option) *Verifier {
	t.Helper()
	v, err := New(issuers, options...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return v
}

func accepted(t *testing.T, v *Verifier, raw string) Actor {
	t.Helper()
	actor, err := v.Verify(t.Context(), raw, launcherAudience)
	if err != nil {
		t.Fatalf("Verify refused a valid token: %v", err)
	}
	return actor
}

// refused checks that Verify refuses raw for want, returns no actor, and repeats no part of the
// token in its error.
func refused(t *testing.T, v *Verifier, raw, audience string, want error) error {
	t.Helper()
	actor, err := v.Verify(t.Context(), raw, audience)
	if err == nil {
		t.Fatalf("Verify accepted the token as %+v; want a refusal for %q", actor, want)
	}
	if !errors.Is(err, want) {
		t.Fatalf("Verify refused with %q; want %q", err, want)
	}
	if actor != (Actor{}) {
		t.Fatalf("Verify returned %+v with its refusal", actor)
	}
	if piece := tokenPiece(err.Error(), raw); piece != "" {
		t.Fatalf("the refusal %q repeats the token bytes %q", err, piece)
	}
	t.Logf("refused: %v", err)
	return err
}

// tokenPiece returns a run of 12 bytes of raw that message holds, or "" when it holds none.
func tokenPiece(message, raw string) string {
	const run = 12
	for i := 0; i+run <= len(raw); i++ {
		if strings.Contains(message, raw[i:i+run]) {
			return raw[i : i+run]
		}
	}
	return ""
}

func actorClaims(issuer string, issued time.Time) map[string]any {
	return map[string]any{
		"iss": issuer,
		"sub": "actor/team-a/agent-1",
		"aud": []string{launcherAudience},
		"exp": issued.Add(time.Hour).Unix(),
		"nbf": issued.Add(-5 * time.Minute).Unix(),
		"iat": issued.Unix(),
		"jti": "MZ4RHTOXLJ6GSVNQ2YAKE7WB3C",
		actorClaim: map[string]any{
			"atespace":  "team-a",
			"actorName": "agent-1",
			"actorUID":  actorUID,
		},
	}
}

type signingKey struct {
	kid     string
	alg     jose.SignatureAlgorithm
	private crypto.Signer
}

func newES256(t *testing.T, kid string) signingKey {
	t.Helper()
	private, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return signingKey{kid: kid, alg: jose.ES256, private: private}
}

func newRS256(t *testing.T, kid string) signingKey {
	t.Helper()
	private, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return signingKey{kid: kid, alg: jose.RS256, private: private}
}

func (k signingKey) withKID(kid string) signingKey {
	k.kid = kid
	return k
}

func (k signingKey) public() jose.JSONWebKey {
	return jose.JSONWebKey{Key: k.private.Public(), KeyID: k.kid, Algorithm: string(k.alg), Use: "sig"}
}

func mint(t *testing.T, key signingKey, claims map[string]any) string {
	t.Helper()
	options := (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", key.kid)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: key.alg, Key: key.private}, options)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func mintHS256(t *testing.T, kid string, claims map[string]any) string {
	t.Helper()
	options := (&jose.SignerOptions{}).WithType("JWT").WithHeader("kid", kid)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.HS256, Key: []byte("a shared secret of thirty-two b.")}, options)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := jwt.Signed(signer).Claims(claims).Serialize()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func unsigned(t *testing.T, kid string, claims map[string]any) string {
	t.Helper()
	header, err := json.Marshal(map[string]string{"alg": "none", "typ": "JWT", "kid": kid})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(header) + "." + base64.RawURLEncoding.EncodeToString(payload) + "."
}

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pool *x509.CertPool
	file string
}

func newCA(t *testing.T, name string) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: name},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), name+".pem")
	if err := os.WriteFile(file, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	return &testCA{cert: cert, key: key, pool: pool, file: file}
}

// serverCertificate is a leaf for 127.0.0.1 that the CA signs.
func (ca *testCA) serverCertificate(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "127.0.0.1"},
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

// issuerServer serves an issuer's discovery document and key set over TLS, at the paths Agent
// Substrate's issuer uses, and counts the requests for each.
type issuerServer struct {
	server *httptest.Server

	mu              sync.Mutex
	keys            []jose.JSONWebKey
	discoveryIssuer string
	discoveryStatus int

	discoveries atomic.Int32
	keySets     atomic.Int32
}

func newIssuerServer(t *testing.T, ca *testCA, keys ...signingKey) *issuerServer {
	t.Helper()
	s := &issuerServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", s.serveDiscovery)
	mux.HandleFunc("GET /openid/v1/jwks", s.serveKeySet)
	s.server = httptest.NewUnstartedServer(mux)
	s.server.TLS = &tls.Config{Certificates: []tls.Certificate{ca.serverCertificate(t)}}
	// The subtests that withhold the CA make the server log refused handshakes; they are expected.
	s.server.Config.ErrorLog = log.New(io.Discard, "", 0)
	s.server.StartTLS()
	t.Cleanup(s.server.Close)
	s.publish(keys...)
	return s
}

func (s *issuerServer) url() string { return s.server.URL }

func (s *issuerServer) publish(keys ...signingKey) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keys = s.keys[:0]
	for _, key := range keys {
		s.keys = append(s.keys, key.public())
	}
}

func (s *issuerServer) setDiscoveryIssuer(issuer string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.discoveryIssuer = issuer
}

func (s *issuerServer) setDiscoveryStatus(status int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.discoveryStatus = status
}

func (s *issuerServer) wantNoFetch(t *testing.T) {
	t.Helper()
	if discoveries, keySets := s.discoveries.Load(), s.keySets.Load(); discoveries != 0 || keySets != 0 {
		t.Fatalf("the issuer served %d discovery documents and %d key sets; want none", discoveries, keySets)
	}
}

func (s *issuerServer) serveDiscovery(w http.ResponseWriter, _ *http.Request) {
	s.discoveries.Add(1)
	s.mu.Lock()
	issuer, status := s.discoveryIssuer, s.discoveryStatus
	s.mu.Unlock()
	if status != 0 {
		http.Error(w, http.StatusText(status), status)
		return
	}
	if issuer == "" {
		issuer = s.server.URL
	}
	writeJSON(w, map[string]any{
		"issuer":                                issuer,
		"jwks_uri":                              s.server.URL + "/openid/v1/jwks",
		"response_types_supported":              []string{"id_token"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"ES256", "RS256"},
	})
}

func (s *issuerServer) serveKeySet(w http.ResponseWriter, _ *http.Request) {
	s.keySets.Add(1)
	s.mu.Lock()
	set := jose.JSONWebKeySet{Keys: append([]jose.JSONWebKey(nil), s.keys...)}
	s.mu.Unlock()
	writeJSON(w, set)
}

func writeJSON(w http.ResponseWriter, value any) {
	body, err := json.Marshal(value)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(body)
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
