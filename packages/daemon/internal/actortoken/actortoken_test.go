package actortoken

import (
	"context"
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
	"github.com/sjawhar/envoy/roundtrip"
)

const (
	launcherAudience = "https://launcher.legion.internal.theorem.dev"
	gatewayAudience  = "https://model-gateway.internal.theorem.dev"
	actorUID         = "4f9c3a1e-8d2b-4c77-9e0a-6b5f1d2c3e4a"
	errorPrefix      = "actor token: "
)

var start = time.Date(2026, time.December, 31, 12, 0, 0, 0, time.UTC)

func TestVerify(t *testing.T) {
	ca := newCA(t, "issuer-ca")
	es := newES256(t, "es-1")
	rs := newRS256(t, "rs-1")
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

	t.Run("no audience to check", func(t *testing.T) {
		f := setup(t)
		actor, err := f.verifier.Verify(t.Context(), mint(t, es, actorClaims(f.idp.url(), start)), "")
		if err == nil || actor != (Actor{}) {
			t.Fatalf("Verify with no audience returned %+v and %v; want a refusal", actor, err)
		}
		if !strings.HasPrefix(err.Error(), errorPrefix) {
			t.Fatalf("Verify refused with %q; want it to start with %q", err, errorPrefix)
		}
		f.idp.wantNoFetch(t)
	})

	t.Run("expired 61s ago, beyond the 60s leeway", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start.Add(-2*time.Hour))
		claims["exp"] = start.Add(-61 * time.Second).Unix()
		refused(t, f.verifier, mint(t, es, claims), launcherAudience, ErrExpired)
	})

	t.Run("expired 59s ago, within the 60s leeway", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start.Add(-2*time.Hour))
		claims["exp"] = start.Add(-59 * time.Second).Unix()
		accepted(t, f.verifier, mint(t, es, claims))
	})

	t.Run("expires 60s after exp as the clock moves on", func(t *testing.T) {
		f := setup(t)
		raw := mint(t, es, actorClaims(f.idp.url(), start))
		accepted(t, f.verifier, raw)
		f.clock.Advance(time.Hour + 59*time.Second)
		accepted(t, f.verifier, raw)
		f.clock.Advance(2 * time.Second)
		refused(t, f.verifier, raw, launcherAudience, ErrExpired)
	})

	t.Run("no expiry", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start)
		delete(claims, "exp")
		refused(t, f.verifier, mint(t, es, claims), launcherAudience, ErrClaims)
	})

	t.Run("not before 61s ahead, beyond the 60s leeway", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start)
		claims["nbf"] = start.Add(61 * time.Second).Unix()
		refused(t, f.verifier, mint(t, es, claims), launcherAudience, ErrNotYetValid)
	})

	t.Run("not before 59s ahead, within the 60s leeway", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start)
		claims["nbf"] = start.Add(59 * time.Second).Unix()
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

	t.Run("token bound to a certificate or a key by a cnf claim", func(t *testing.T) {
		f := setup(t)
		claims := actorClaims(f.idp.url(), start)
		accepted(t, f.verifier, mint(t, es, claims))
		claims["cnf"] = map[string]any{"x5t#S256": "bwcK0esc3ACC3DB2Y5_lESsXE8o9ltc05O89jdN-dg2"}
		refused(t, f.verifier, mint(t, es, claims), launcherAudience, ErrBound)
		claims["cnf"] = map[string]any{"jkt": "0ZcOCORZNYy-DWpqq30jZyJGHTN0d2HglBV3uiguA4I"}
		refused(t, f.verifier, mint(t, es, claims), launcherAudience, ErrBound)
	})

	t.Run("a key published after the first fetch verifies after a refetch 10s later", func(t *testing.T) {
		f := setup(t)
		accepted(t, f.verifier, mint(t, es, actorClaims(f.idp.url(), start)))
		es2 := newES256(t, "es-2")
		f.idp.publish(es, rs, es2)
		rotated := mint(t, es2, actorClaims(f.idp.url(), start))
		refused(t, f.verifier, rotated, launcherAudience, ErrUnknownKey)
		if fetches := f.idp.keySets.Load(); fetches != 1 {
			t.Fatalf("the issuer served its key set %d times inside the refetch spacing; want 1", fetches)
		}
		f.clock.Advance(9 * time.Second)
		refused(t, f.verifier, rotated, launcherAudience, ErrUnknownKey)
		if fetches := f.idp.keySets.Load(); fetches != 1 {
			t.Fatalf("the issuer served its key set %d times by 9s after the first fetch; want 1", fetches)
		}
		f.clock.Advance(time.Second)
		accepted(t, f.verifier, rotated)
		if fetches := f.idp.keySets.Load(); fetches != 2 {
			t.Fatalf("the issuer served its key set %d times by 10s after the first fetch; want 2", fetches)
		}
		accepted(t, f.verifier, mint(t, es, actorClaims(f.idp.url(), start)))
		if fetches := f.idp.keySets.Load(); fetches != 2 {
			t.Fatalf("the first key verified after %d key-set fetches; want 2, from the refetched set", fetches)
		}
	})

	t.Run("a flood of unknown key IDs causes a bounded number of fetches", func(t *testing.T) {
		f := setup(t)
		accepted(t, f.verifier, mint(t, es, actorClaims(f.idp.url(), start)))
		flood := make([]string, 50)
		for i := range flood {
			flood[i] = mint(t, stranger.withKID(rand.Text()), actorClaims(f.idp.url(), start))
		}

		f.clock.Advance(9 * time.Second)
		refused(t, f.verifier, flood[0], launcherAudience, ErrUnknownKey)
		if fetches := f.idp.keySets.Load(); fetches != 1 {
			t.Fatalf("the issuer served its key set %d times by 9s after the first fetch; want 1", fetches)
		}

		f.clock.Advance(time.Second)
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
		const bound = 5
		sequential := f.idp.keySets.Load() - before
		if sequential > bound || sequential < 1 {
			t.Fatalf("50 tokens with unknown key IDs, one a second, caused %d key-set fetches; want 1 to %d", sequential, bound)
		}
		t.Logf("key-set fetches: 1 for 50 concurrent unknown key IDs, %d for 50 sequential ones over 50s (bound %d)", sequential, bound)
	})

	t.Run("a cached key verifies while another token's unknown key waits for its fetch", func(t *testing.T) {
		f := setup(t)
		raw := mint(t, es, actorClaims(f.idp.url(), start))
		accepted(t, f.verifier, raw)
		entered, release := f.idp.holdKeySets(t)
		f.clock.Advance(keySetRefetchSpacing)
		unknown := mint(t, stranger.withKID("es-unknown"), actorClaims(f.idp.url(), start))
		waited := make(chan error, 1)
		go func() {
			_, err := f.verifier.Verify(t.Context(), unknown, launcherAudience)
			waited <- err
		}()
		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			t.Fatal("the unknown key's fetch has not reached the issuer after 10s")
		}
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		actor, err := f.verifier.Verify(ctx, raw, launcherAudience)
		if err != nil {
			t.Fatalf("a token whose key is cached waited for the fetch another token's unknown key started: %v", err)
		}
		if actor.UID != actorUID {
			t.Fatalf("Verify returned %+v; want the actor %s", actor, actorUID)
		}
		release()
		if err := <-waited; !errors.Is(err, ErrUnknownKey) {
			t.Fatalf("the token with the unknown key: Verify returned %v after its fetch; want %q", err, ErrUnknownKey)
		}
	})

	t.Run("a key the issuer removes stops verifying once the cached set is five minutes old", func(t *testing.T) {
		f := setup(t)
		raw := mint(t, es, actorClaims(f.idp.url(), start))
		accepted(t, f.verifier, raw)
		f.idp.publish(rs)
		f.clock.Advance(4*time.Minute + 59*time.Second)
		accepted(t, f.verifier, raw)
		f.clock.Advance(time.Second)
		refused(t, f.verifier, raw, launcherAudience, ErrUnknownKey)
		if fetches := f.idp.keySets.Load(); fetches != 2 {
			t.Fatalf("the issuer served its key set %d times; want 2", fetches)
		}
	})

	t.Run("an outage refuses every token once the cached set is five minutes old, until a fetch succeeds", func(t *testing.T) {
		f := setup(t)
		raw := mint(t, es, actorClaims(f.idp.url(), start))
		accepted(t, f.verifier, raw)
		f.idp.setDiscoveryStatus(http.StatusServiceUnavailable)
		f.clock.Advance(4*time.Minute + 59*time.Second)
		accepted(t, f.verifier, raw)
		f.clock.Advance(time.Second)
		refused(t, f.verifier, raw, launcherAudience, ErrKeySet)
		f.clock.Advance(10 * time.Second)
		refused(t, f.verifier, raw, launcherAudience, ErrKeySet)
		f.idp.setDiscoveryStatus(0)
		f.clock.Advance(10 * time.Second)
		accepted(t, f.verifier, raw)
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
		f.clock.Advance(9 * time.Second)
		refused(t, f.verifier, raw, launcherAudience, ErrKeySet)
		if fetches := f.idp.discoveries.Load(); fetches != 1 {
			t.Fatalf("the issuer served its discovery document %d times by 9s after the failed fetch; want 1", fetches)
		}
		f.clock.Advance(time.Second)
		accepted(t, f.verifier, raw)
		if fetches := f.idp.discoveries.Load(); fetches != 2 {
			t.Fatalf("the issuer served its discovery document %d times by 10s after the failed fetch; want 2", fetches)
		}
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

	t.Run("the CA file is read again before each fetch", func(t *testing.T) {
		f := setup(t)
		other := newCA(t, "other-ca")
		caFile := filepath.Join(t.TempDir(), "rotated-ca.pem")
		copyFile(t, ca.file, caFile)
		v := mustNew(t, []Issuer{{URL: f.idp.url(), CAFile: caFile}}, WithClock(f.clock))
		raw := mint(t, es, actorClaims(f.idp.url(), start))
		accepted(t, v, raw)
		copyFile(t, other.file, caFile)
		f.clock.Advance(5*time.Minute + time.Second)
		err := refused(t, v, raw, launcherAudience, ErrKeySet)
		var unknownAuthority x509.UnknownAuthorityError
		if !errors.As(err, &unknownAuthority) {
			t.Fatalf("Verify refused with %q after the CA file was replaced; want an unknown-authority error", err)
		}
		copyFile(t, ca.file, caFile)
		f.clock.Advance(10 * time.Second)
		accepted(t, v, raw)
		if fetches := f.idp.discoveries.Load(); fetches != 2 {
			t.Fatalf("the issuer served its discovery document %d times; want 2, since the fetch under the other CA fails in the TLS handshake", fetches)
		}
	})

	t.Run("a given client with the CA file", func(t *testing.T) {
		f := setup(t)
		v := mustNew(t, []Issuer{{URL: f.idp.url(), CAFile: ca.file}}, WithClock(f.clock), WithHTTPClient(&http.Client{Timeout: 5 * time.Second}))
		accepted(t, v, mint(t, es, actorClaims(f.idp.url(), start)))
	})

	t.Run("a redirect from the discovery path is not followed", func(t *testing.T) {
		f := setup(t)
		target := newIssuerServer(t, ca, es, rs)
		target.setDiscoveryIssuer(f.idp.url())
		f.idp.setDiscoveryRedirect(target.url() + "/.well-known/openid-configuration")
		refused(t, f.verifier, mint(t, es, actorClaims(f.idp.url(), start)), launcherAudience, ErrKeySet)
		if fetches := f.idp.discoveries.Load(); fetches != 1 {
			t.Fatalf("the issuer answered %d discovery requests; want 1", fetches)
		}
		target.wantNoFetch(t)

		follower := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca.pool}}}
		defer follower.CloseIdleConnections()
		response, err := follower.Get(f.idp.url() + "/.well-known/openid-configuration")
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		var document struct {
			Issuer string `json:"issuer"`
		}
		if err := json.NewDecoder(response.Body).Decode(&document); err != nil {
			t.Fatal(err)
		}
		if served := target.discoveries.Load(); document.Issuer != f.idp.url() || served != 1 {
			t.Fatalf("a client that follows redirects read issuer %q after %d requests to the target; want %q after 1", document.Issuer, served, f.idp.url())
		}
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
	opaque := &http.Client{Transport: roundtrip.Func(func(*http.Request) (*http.Response, error) {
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
			if !strings.HasPrefix(err.Error(), errorPrefix) {
				t.Fatalf("New refused with %q; want it to start with %q", err, errorPrefix)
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
	if !strings.HasPrefix(err.Error(), errorPrefix) {
		t.Fatalf("Verify refused with %q; want it to start with %q", err, errorPrefix)
	}
	if piece := tokenPiece(err.Error(), raw); piece != "" {
		t.Fatalf("the refusal %q repeats the token bytes %q", err, piece)
	}
	t.Logf("refused: %v", err)
	return err
}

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

func copyFile(t *testing.T, from, to string) {
	t.Helper()
	content, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, content, 0o600); err != nil {
		t.Fatal(err)
	}
}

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

type issuerServer struct {
	server *httptest.Server

	mu                sync.Mutex
	keys              []jose.JSONWebKey
	discoveryIssuer   string
	discoveryStatus   int
	discoveryRedirect string

	discoveries atomic.Int32
	keySets     atomic.Int32

	keySetHold    chan struct{}
	keySetEntered chan struct{}
}

func newIssuerServer(t *testing.T, ca *testCA, keys ...signingKey) *issuerServer {
	t.Helper()
	s := &issuerServer{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", s.serveDiscovery)
	mux.HandleFunc("GET /openid/v1/jwks", s.serveKeySet)
	s.server = httptest.NewUnstartedServer(mux)
	s.server.TLS = &tls.Config{Certificates: []tls.Certificate{ca.serverCertificate(t)}}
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

func (s *issuerServer) setDiscoveryRedirect(target string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.discoveryRedirect = target
}

func (s *issuerServer) wantNoFetch(t *testing.T) {
	t.Helper()
	if discoveries, keySets := s.discoveries.Load(), s.keySets.Load(); discoveries != 0 || keySets != 0 {
		t.Fatalf("the issuer served %d discovery documents and %d key sets; want none", discoveries, keySets)
	}
}

func (s *issuerServer) serveDiscovery(w http.ResponseWriter, r *http.Request) {
	s.discoveries.Add(1)
	s.mu.Lock()
	issuer, status, redirect := s.discoveryIssuer, s.discoveryStatus, s.discoveryRedirect
	s.mu.Unlock()
	if redirect != "" {
		http.Redirect(w, r, redirect, http.StatusFound)
		return
	}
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
	hold, entered := s.keySetHold, s.keySetEntered
	s.mu.Unlock()
	if hold != nil {
		select {
		case entered <- struct{}{}:
		default:
		}
		<-hold
	}
	writeJSON(w, set)
}

// holdKeySets makes each key-set request wait until release: entered gets a value when one
// arrives. The test's cleanup releases them, before the server closes.
func (s *issuerServer) holdKeySets(t *testing.T) (entered <-chan struct{}, release func()) {
	t.Helper()
	hold, arrived := make(chan struct{}), make(chan struct{}, 1)
	s.mu.Lock()
	s.keySetHold, s.keySetEntered = hold, arrived
	s.mu.Unlock()
	var once sync.Once
	release = func() { once.Do(func() { close(hold) }) }
	t.Cleanup(release)
	return arrived, release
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
