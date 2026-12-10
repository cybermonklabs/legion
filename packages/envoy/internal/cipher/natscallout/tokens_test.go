//go:build unix

package natscallout

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/google"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// stubVerifier is a caller verifier of one kind and of the issuers it is given, which answers what
// it is told and counts how often it was asked.
type stubVerifier struct {
	kind    identity.Kind
	issuers []string
	caller  identity.Caller
	err     error
	asked   int
}

func (s *stubVerifier) Kind() identity.Kind         { return s.kind }
func (s *stubVerifier) TakesIssuer(iss string) bool { return slices.Contains(s.issuers, iss) }
func (s *stubVerifier) VerifyCaller(context.Context, string) (identity.Caller, error) {
	s.asked++
	return s.caller, s.err
}

// issuedBy is an unsigned token naming issuer, which only the choice of verifier reads.
func issuedBy(issuer string) string {
	raw, _ := json.Marshal(map[string]string{"iss": issuer})
	return "eyJhbGciOiJub25lIn0." + base64.RawURLEncoding.EncodeToString(raw) + ".unsigned"
}

// A service's platform token goes to the verifier that takes the issuer it names, unverified, and
// is answered with that verifier's account, issuer and times: a Kubernetes token's subject and the
// name of the issuer of BROKER_K8S_OIDC_ISSUER that signed it, whichever of the named issuers that
// is, or a Google token's verified email. A Google token whose email is not verified, a token of an
// issuer this broker verifies no NATS tokens for, and a token whose verifier refuses it are each
// refused. The kubernetes provider's own NATS verifier over two named issuers takes a token of
// each and answers its issuer's name.
func TestPlatformTokensVerifyWithTheIssuersVerifier(t *testing.T) {
	t.Parallel()
	now := time.Now()
	k8s := &stubVerifier{kind: kubernetes.Kind, issuers: []string{"https://first.example", "https://second.example"}, caller: identity.Caller{
		Account: identity.Account{Kind: kubernetes.Kind, Address: daemonAccount}, Issuer: "second", IssuedAt: now, Expiry: now.Add(time.Hour),
	}}
	googleTokens := &stubVerifier{kind: google.Kind, issuers: []string{"https://accounts.google.com"}, caller: identity.Caller{
		Account: identity.Account{Kind: google.Kind, Address: measureAccount}, IssuedAt: now, Expiry: now.Add(time.Hour),
	}}
	tokens := PlatformTokens{Verifiers: []identity.CallerVerifier{k8s, googleTokens}}

	caller, err := tokens.Verify(t.Context(), issuedBy("https://second.example"))
	require.NoError(t, err)
	require.Equal(t, identity.Account{Kind: kubernetes.Kind, Address: daemonAccount}, caller.Account)
	require.Equal(t, "second", caller.Issuer)
	require.Equal(t, now, caller.IssuedAt)
	require.Equal(t, now.Add(time.Hour), caller.Expiry)
	require.Equal(t, 1, k8s.asked)
	require.Equal(t, 0, googleTokens.asked)
	_, err = tokens.Verify(t.Context(), issuedBy("https://first.example"))
	require.NoError(t, err)
	require.Equal(t, 2, k8s.asked, "a token of the first named issuer goes to the Kubernetes verifier too")

	caller, err = tokens.Verify(t.Context(), issuedBy("https://accounts.google.com"))
	require.NoError(t, err)
	require.Equal(t, identity.Account{Kind: google.Kind, Address: measureAccount}, caller.Account)

	googleTokens.err = &identity.NoAccountError{Reason: "names no verified account", Brief: "carries no verified email"}
	_, err = tokens.Verify(t.Context(), issuedBy("https://accounts.google.com"))
	require.EqualError(t, err, "natscallout: carries no verified email")

	_, err = tokens.Verify(t.Context(), issuedBy("https://elsewhere.example"))
	require.Error(t, err)
	_, err = tokens.Verify(t.Context(), "not-a-jwt")
	require.Error(t, err)

	k8s.err = errors.New("signature")
	_, err = tokens.Verify(t.Context(), issuedBy("https://second.example"))
	require.Error(t, err)

	none := PlatformTokens{}
	_, err = none.Verify(t.Context(), issuedBy("https://first.example"))
	require.Error(t, err, "a broker with no NATS Kubernetes audience verifies no Kubernetes token")

	first, second := oidctest.New(t), oidctest.New(t)
	firstKey, secondKey := first.PublishKey(t, "first-key"), second.PublishKey(t, "second-key")
	provider, err := kubernetes.New(kubernetes.Config{
		Issuers:   []oidc.NamedIssuer{{Name: "first", URL: first.URL()}, {Name: "second", URL: second.URL()}},
		Audiences: []string{"broker-pods"},
		WaitArm:   testwait.BoundArm(t),
	})
	require.NoError(t, err)
	named := PlatformTokens{Verifiers: []identity.CallerVerifier{provider.CallerVerifier([]string{"envoy-nats"})}}
	for _, c := range []struct {
		name   string
		issuer *oidctest.Issuer
		key    *oidctest.Key
	}{{"first", first, firstKey}, {"second", second, secondKey}} {
		caller, err := named.Verify(t.Context(), c.issuer.Mint(t, c.key, c.issuer.Claims(daemonAccount, "envoy-nats")))
		require.NoError(t, err, "a token of the issuer named %s", c.name)
		require.Equal(t, identity.Account{Kind: kubernetes.Kind, Address: daemonAccount}, caller.Account)
		require.Equal(t, c.name, caller.Issuer)
	}
}

// TestNATSPicksTheVerifierByTheTokensExactIssuer: the token's own iss, read before it is verified,
// picks the one verifier whose issuer is exactly that string. A token naming neither verifier's
// issuer is refused naming the issuer, and neither verifier is asked, so no token is judged by a
// verifier of another kind; a Google token is verified by the Google verifier alone (Review focus
// 1: Google's tokens name accounts.google.com both with and without a scheme, and the auth service
// takes only the spelling its verifier holds).
func TestNATSPicksTheVerifierByTheTokensExactIssuer(t *testing.T) {
	t.Parallel()
	k8s := &stubVerifier{kind: kubernetes.Kind, issuers: []string{"https://cluster.example"}}
	googleTokens := &stubVerifier{kind: google.Kind, issuers: []string{"https://accounts.google.com"}, caller: identity.Caller{
		Account: identity.Account{Kind: google.Kind, Address: measureAccount}, Expiry: time.Now().Add(time.Hour),
	}}
	tokens := PlatformTokens{Verifiers: []identity.CallerVerifier{k8s, googleTokens}}

	for _, issuer := range []string{"accounts.google.com", "https://cluster.example/", "https://elsewhere.example"} {
		_, err := tokens.Verify(t.Context(), issuedBy(issuer))
		require.ErrorContains(t, err, `"`+issuer+`"`, "a token of %s must be refused naming its issuer", issuer)
	}
	require.Zero(t, k8s.asked, "the Kubernetes verifier was asked about a token of another issuer")
	require.Zero(t, googleTokens.asked, "the Google verifier was asked about a token of another issuer")

	caller, err := tokens.Verify(t.Context(), issuedBy("https://accounts.google.com"))
	require.NoError(t, err)
	require.Equal(t, measureAccount, caller.Account.Address)
	require.Equal(t, 1, googleTokens.asked)
	require.Zero(t, k8s.asked, "the Kubernetes verifier was asked about a Google token")
}

// TestAGoogleTokenNamingNoVerifiedEmailIsRefusedInTodaysWords pins the refusal the auth service
// logs for a sound Google identity token that names no verified account, byte for byte as it read
// before the identity registry, through the google provider's own verifier.
func TestAGoogleTokenNamingNoVerifiedEmailIsRefusedInTodaysWords(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "google-key")
	keys, err := oidc.NewKeys(ctx, issuer.URL(), oidc.WithWaitArm(testwait.BoundArm(t)))
	require.NoError(t, err)
	provider, err := google.New(google.Config{Issuer: issuer.URL(), Keys: keys, Audience: "envoy-nats-google"})
	require.NoError(t, err)
	tokens := PlatformTokens{Verifiers: []identity.CallerVerifier{provider.CallerVerifier([]string{"envoy-nats-google"})}}

	claims := issuer.Claims("1234567890", "envoy-nats-google")
	claims["email"], claims["email_verified"] = measureAccount, false
	_, err = tokens.Verify(ctx, issuer.Mint(t, key, claims))
	require.EqualError(t, err, "natscallout: the Google identity token carries no verified email")

	claims["email_verified"] = true
	caller, err := tokens.Verify(ctx, issuer.Mint(t, key, claims))
	require.NoError(t, err)
	require.Equal(t, identity.Account{Kind: google.Kind, Address: measureAccount}, caller.Account)
}
