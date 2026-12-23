package secrets_test

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"

	"github.com/sjawhar/envoy/internal/cipher/githubname"
	"github.com/sjawhar/envoy/internal/cipher/kmssign"
	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// kmsAppID is the App every github-app-kms test signs for.
const kmsAppID = "123456"

// kmsVersion is the name of version n of the test's Cloud KMS key.
func kmsVersion(n int) string {
	return fmt.Sprintf("projects/acme/locations/us-central1/keyRings/github-apps/cryptoKeys/widgets-app/cryptoKeyVersions/%d", n)
}

func kmsAppValue(t *testing.T, appID, version string) string {
	t.Helper()
	encoded, err := json.Marshal(map[string]string{"app_id": appID, "kms_key_version": version})
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

// testKMSKeys are the keys of versions 1 and 2 of the test's Cloud KMS key, made once for the test
// binary: making a 2048-bit key costs more than these tests do.
var testKMSKeys = sync.OnceValues(func() ([2]*rsa.PrivateKey, error) {
	var keys [2]*rsa.PrivateKey
	for i := range keys {
		key, err := rsa.GenerateKey(rand.Reader, 2048)
		if err != nil {
			return keys, err
		}
		keys[i] = key
	}
	return keys, nil
})

// kmsGitHub is a stub GitHub for App kmsAppID, which holds the public halves of both of the test's
// key versions, as an App holds each key generated for it. It answers a call whose JSON Web Token is
// not signed by one of them, names another iss, or is one a test revoked, 401, as GitHub answers a
// token it cannot verify, and a token request carrying a token a test refused at that route alone
// (refuseAtTokenRequest), or any token once a test refused them all (refuseEveryTokenRequest), 401
// too. GET /app answers the App id appID names (kmsAppID unless a test
// sets another), GET /app/installations one installation on acme, and the token request of that
// installation a token, of the repositories the request named where it named some, as GitHub
// selects them. It records each call it receives as "<method> <path>", and each JSON Web Token it
// accepted.
type kmsGitHub struct {
	server *httptest.Server
	keys   []*rsa.PublicKey

	mu                 sync.Mutex
	answerID           string
	revoked            map[string]bool
	refusedAtTokenReq  map[string]bool
	refuseTokenRequest bool
	calls              []string
	accepted           []string
}

func newKMSGitHub(t *testing.T) *kmsGitHub {
	t.Helper()
	keys, err := testKMSKeys()
	if err != nil {
		t.Fatal(err)
	}
	g := &kmsGitHub{keys: []*rsa.PublicKey{&keys[0].PublicKey, &keys[1].PublicKey}, answerID: kmsAppID, revoked: map[string]bool{}, refusedAtTokenReq: map[string]bool{}}
	g.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		jwt := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		g.mu.Lock()
		g.calls = append(g.calls, r.Method+" "+r.URL.Path)
		answerID, revoked := g.answerID, g.revoked[jwt]
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/access_tokens") && (g.refuseTokenRequest || g.refusedAtTokenReq[jwt]) {
			revoked = true
		}
		g.mu.Unlock()
		if revoked || !g.verifies(jwt) {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(map[string]string{"message": "A JSON web token could not be decoded"})
			return
		}
		g.mu.Lock()
		g.accepted = append(g.accepted, jwt)
		g.mu.Unlock()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app":
			_, _ = fmt.Fprintf(w, `{"id": %s, "slug": "widgets-app"}`, answerID)
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"id": 1, "account": map[string]string{"login": "acme"}, "permissions": listedHolding}})
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens":
			var body struct {
				Repositories []string `json:"repositories"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode token request: %v", err)
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			token := readToken("ghs_acme", time.Now().Add(time.Hour).Format(time.RFC3339))
			if len(body.Repositories) > 0 {
				token["repository_selection"] = "selected"
				repositories := make([]map[string]string, 0, len(body.Repositories))
				for _, name := range body.Repositories {
					repositories = append(repositories, map[string]string{"name": name})
				}
				token["repositories"] = repositories
			}
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(token)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(g.server.Close)
	return g
}

// verifies reports whether jwt is an RS256 JSON Web Token of iss kmsAppID whose signature one of
// the App's keys verifies.
func (g *kmsGitHub) verifies(jwt string) bool {
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return false
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return false
	}
	var claims struct {
		Issuer string `json:"iss"`
	}
	if json.Unmarshal(payload, &claims) != nil || claims.Issuer != kmsAppID {
		return false
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	for _, key := range g.keys {
		if rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], signature) == nil {
			return true
		}
	}
	return false
}

// revoke makes g answer every later call that carries jwt 401.
func (g *kmsGitHub) revoke(jwt string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.revoked[jwt] = true
}

// refuseAtTokenRequest makes g answer every later token request that carries jwt 401, and accept
// jwt at every other route.
func (g *kmsGitHub) refuseAtTokenRequest(jwt string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refusedAtTokenReq[jwt] = true
}

// refuseEveryTokenRequest makes g answer every later token request 401, whatever token it carries.
func (g *kmsGitHub) refuseEveryTokenRequest() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.refuseTokenRequest = true
}

// revokeEvery makes g answer every later call 401 whatever it carries.
func (g *kmsGitHub) revokeEvery() {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.keys = nil
}

// take is every call g received since the last take, and every JSON Web Token it accepted, and
// forgets them.
func (g *kmsGitHub) take() (calls, accepted []string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	calls, accepted = g.calls, g.accepted
	g.calls, g.accepted = nil, nil
	return calls, accepted
}

// kmsRig is a github-app-kms minter against a fake Cloud KMS holding both test key versions and a
// stub GitHub, on a clock the test moves. The deployment binds two secrets of the App, one to each
// version (kmsSecretOf).
type kmsRig struct {
	kms    *kmssigntest.Server
	github *kmsGitHub
	app    secrets.GitHubApp

	mu  sync.Mutex
	now time.Time
}

// kmsSecretOf is the name of the secret the rig's deployment binds to version.
func kmsSecretOf(version string) string {
	return "github.widgets-" + version[strings.LastIndex(version, "/")+1:]
}

func newKMSRig(t *testing.T) *kmsRig {
	t.Helper()
	keys, err := testKMSKeys()
	if err != nil {
		t.Fatal(err)
	}
	r := &kmsRig{kms: kmssigntest.Start(t), github: newKMSGitHub(t), now: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)}
	r.kms.AddVersion(kmsVersion(1), keys[0])
	r.kms.AddVersion(kmsVersion(2), keys[1])
	r.app = secrets.GitHubApp{
		Base: r.github.server.URL, HTTP: r.github.server.Client(), Now: r.clock, KMS: &secrets.KMS{Signers: r.kms.Client()},
		KMSKeyVersions: map[string]string{kmsSecretOf(kmsVersion(1)): kmsVersion(1), kmsSecretOf(kmsVersion(2)): kmsVersion(2)},
	}
	return r
}

func (r *kmsRig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *kmsRig) advance(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = r.now.Add(d)
}

// mint is a release of version's value, from the secret bound to version, for a profile of
// contents at read on acme.
func (r *kmsRig) mint(ctx context.Context, version string, t *testing.T) (secrets.Minted, error) {
	return r.mintFrom(ctx, kmsSecretOf(version), version, t)
}

// mintFrom is a release of version's value from the secret source, asked for by that name.
func (r *kmsRig) mintFrom(ctx context.Context, source, version string, t *testing.T) (secrets.Minted, error) {
	return r.mintAs(ctx, source, source, version, t)
}

// mintAs is a release of version's value from the secret source, asked for as name, such as a
// profile of source.
func (r *kmsRig) mintAs(ctx context.Context, name, source, version string, t *testing.T) (secrets.Minted, error) {
	return r.app.MintKMS(ctx, secrets.MintRequest{Name: name, Source: source, Type: policy.TypeGitHubAppKMS, Value: kmsAppValue(t, kmsAppID, version), GitHub: readScope("acme")})
}

// TestASecretTheDeploymentBindsToNoKeyVersionSignsNothing: anyone who may write a secret may write
// a github-app-kms value naming the App's key version, since neither field is secret, so the
// deployment's binding of each secret to its key version (GitHubApp.KMSKeyVersions), not the value,
// chooses what Cloud KMS signs. A second secret holding the bound secret's very value, and a bound
// secret whose value names another version than its binding, are each refused as the deployment's
// binding, by the release and by the load's check, with no call to Cloud KMS or GitHub; the bound
// secret, the control, mints. The binding is read from the stored secret a value came from, not the
// name asked for: once a bound secret's token is held, a release of the unbound secret asked for by
// the bound one's name is refused with nothing more asked of GitHub, and a profile of the bound
// secret, whose own name the setting does not list, mints. Named revert: sign on the stored value
// alone, and the second secret mints the App's installation token; read the binding by the name
// asked for, and the release under the bound name mints and the profile is refused.
func TestASecretTheDeploymentBindsToNoKeyVersionSignsNothing(t *testing.T) {
	t.Parallel()
	r := newKMSRig(t)
	for _, row := range []struct{ name, source, version string }{
		{"a second secret holding the bound value", "github.mallory", kmsVersion(1)},
		{"a bound secret naming another version", kmsSecretOf(kmsVersion(2)), kmsVersion(1)},
	} {
		minted, err := r.mintFrom(t.Context(), row.source, row.version, t)
		if minted.Value != "" || !errors.Is(err, secrets.ErrMintNotBound) || secrets.MintErrorClass(err) != "binding" || !strings.Contains(err.Error(), row.source) {
			t.Fatalf("%s: MintKMS = %q, %v; want no token and the deployment's binding refusal naming %s", row.name, minted.Value, err, row.source)
		}
		if err := r.app.CheckValue(t.Context(), row.source, policy.TypeGitHubAppKMS, kmsAppValue(t, kmsAppID, row.version)); !errors.Is(err, secrets.ErrMintNotBound) {
			t.Fatalf("%s: CheckValue = %v; want the deployment's binding refusal", row.name, err)
		}
	}
	if calls, _ := r.github.take(); len(calls) != 0 || len(r.kms.Asked()) != 0 {
		t.Fatalf("Cloud KMS was asked %q and GitHub %q; want neither asked for a secret the deployment does not bind to that version", r.kms.Asked(), calls)
	}
	minted, err := r.mint(t.Context(), kmsVersion(1), t)
	mintedAcme(t, minted, err)
	r.github.take()

	minted, err = r.mintAs(t.Context(), kmsSecretOf(kmsVersion(1)), "github.mallory", kmsVersion(1), t)
	if minted.Value != "" || !errors.Is(err, secrets.ErrMintNotBound) {
		t.Fatalf("a release of github.mallory asked for by the bound secret's name = %q, %v; want the deployment's binding refusal", minted.Value, err)
	}
	if calls, _ := r.github.take(); len(calls) != 0 || len(r.kms.Asked()) != 1 {
		t.Fatalf("that release asked Cloud KMS %d times in all and GitHub %q; want the bound secret's one signature and no call", len(r.kms.Asked()), calls)
	}
	minted, err = r.mintAs(t.Context(), "GITHUB_WIDGETS_READ", kmsSecretOf(kmsVersion(1)), kmsVersion(1), t)
	mintedAcme(t, minted, err)
}

// TestKMSMetadataKeepsTheBindingAndHandsItsListingToTheMint: MetadataKMS of a scope that names
// repositories answers acme's installation and CheckMints after one Cloud KMS signature, GET /app and
// the listing, and asks GitHub for no token. A second read answers from the held listing, and a
// secret the deployment does not bind to the value's key version is refused even then, with nothing
// signed or asked. MintKMS handed the listing (MintRequest.Listed) lists nothing, and still renews a
// cached token GitHub refuses at the token request once. Named revert: weigh the binding after the
// held listing, and the unbound reads answer metadata; ignore Listed, and the mint lists again.
func TestKMSMetadataKeepsTheBindingAndHandsItsListingToTheMint(t *testing.T) {
	t.Parallel()
	r := newKMSRig(t)
	r.app.Listings = &secrets.InstallationListings{}
	scope := readScope("acme")
	scope.Repositories = []string{"acme/widgets"}
	request := secrets.MintRequest{
		Name: "GITHUB_WIDGETS_READ", Source: kmsSecretOf(kmsVersion(1)), Type: policy.TypeGitHubAppKMS,
		Value: kmsAppValue(t, kmsAppID, kmsVersion(1)), GitHub: scope,
	}
	want := []secrets.Installation{{Account: "acme", ID: 1}}
	metadata, err := r.app.MetadataKMS(t.Context(), request)
	if err != nil || !slices.Equal(metadata.Installations, want) || !metadata.CheckMints || metadata.Listed == nil {
		t.Fatalf("MetadataKMS = %+v, %v; want acme's installation, a required mint and the listing", metadata, err)
	}
	calls, accepted := r.github.take()
	if !slices.Equal(calls, []string{"GET /app", "GET /app/installations"}) || len(r.kms.Asked()) != 1 {
		t.Fatalf("MetadataKMS asked Cloud KMS %q and GitHub %q; want one signature and the App check and listing, with no installation-token request", r.kms.Asked(), calls)
	}
	first := accepted[0]

	held, err := r.app.MetadataKMS(t.Context(), request)
	if err != nil || !slices.Equal(held.Installations, want) || !held.CheckMints || held.Listed != nil {
		t.Fatalf("MetadataKMS from a held listing = %+v, %v; want the same metadata and no new listing", held, err)
	}
	for _, row := range []struct{ name, source string }{
		{"an unbound copy of the value", "github.mallory"},
		{"a secret bound to another key version", kmsSecretOf(kmsVersion(2))},
	} {
		refused := request
		refused.Source = row.source
		metadata, err := r.app.MetadataKMS(t.Context(), refused)
		if !errors.Is(err, secrets.ErrMintNotBound) || metadata.Installations != nil || metadata.Listed != nil {
			t.Fatalf("MetadataKMS of %s = %+v, %v; want the binding refusal despite the held listing", row.name, metadata, err)
		}
	}
	if calls, _ := r.github.take(); len(calls) != 0 || len(r.kms.Asked()) != 1 {
		t.Fatalf("the held listing and binding refusals asked Cloud KMS %q and GitHub %q; want no new signature or request", r.kms.Asked(), calls)
	}

	request.Listed = metadata.Listed
	r.github.refuseAtTokenRequest(first)
	r.advance(time.Minute)
	minted, err := r.app.MintKMS(t.Context(), request)
	mintedAcme(t, minted, err)
	if !slices.Equal(minted.Installations, want) {
		t.Fatalf("MintKMS installations = %v; want the metadata's %v", minted.Installations, want)
	}
	if calls, _ := r.github.take(); !slices.Equal(calls, []string{"POST /app/installations/1/access_tokens", "POST /app/installations/1/access_tokens"}) || len(r.kms.Asked()) != 2 {
		t.Fatalf("MintKMS handed the listing asked Cloud KMS %q and GitHub %q; want no listing and the token request renewed once after its cached JWT was refused", r.kms.Asked(), calls)
	}
}

// TestKMSMetadataRenewsARefusedCachedJWTOnce: MetadataKMS lists the App's installations with a JSON
// Web Token Cloud KMS signed, and GitHub's 401 to a reused one has one new token signed and the
// listing sent again, which answers. A 401 to the new token too fails the read as GitHub's refusal
// after that one signature, and a 401 to a token the read has just signed is not sent again. Named
// revert: leave the renewal off the metadata listing, and the second read fails with the 401.
func TestKMSMetadataRenewsARefusedCachedJWTOnce(t *testing.T) {
	t.Parallel()
	r := newKMSRig(t)
	request := secrets.MintRequest{
		Name: "GITHUB_WIDGETS_READ", Source: kmsSecretOf(kmsVersion(1)), Type: policy.TypeGitHubAppKMS,
		Value: kmsAppValue(t, kmsAppID, kmsVersion(1)), GitHub: readScope("acme"),
	}
	if _, err := r.app.MetadataKMS(t.Context(), request); err != nil {
		t.Fatalf("initial MetadataKMS: %v", err)
	}
	calls, accepted := r.github.take()
	if !slices.Equal(calls, []string{"GET /app", "GET /app/installations"}) || len(r.kms.Asked()) != 1 {
		t.Fatalf("initial MetadataKMS asked Cloud KMS %q and GitHub %q; want one signature and no installation-token request", r.kms.Asked(), calls)
	}
	r.github.revoke(accepted[0])
	r.advance(time.Minute)
	metadata, err := r.app.MetadataKMS(t.Context(), request)
	if err != nil || len(metadata.Installations) != 1 || metadata.Listed == nil {
		t.Fatalf("MetadataKMS after GitHub refused the cached JWT = %+v, %v; want the newly read installation listing", metadata, err)
	}
	if calls, _ := r.github.take(); !slices.Equal(calls, []string{"GET /app/installations", "GET /app/installations"}) || len(r.kms.Asked()) != 2 {
		t.Fatalf("MetadataKMS with a refused cached JWT asked Cloud KMS %q and GitHub %q; want one renewal and the listing sent twice", r.kms.Asked(), calls)
	}

	r.github.revokeEvery()
	for _, row := range []struct {
		name       string
		advance    time.Duration
		signatures int
		calls      int
	}{
		{"both the cached and renewed token refused", 0, 3, 2},
		{"a freshly signed token refused", 9 * time.Minute, 4, 1},
	} {
		r.advance(row.advance)
		metadata, err := r.app.MetadataKMS(t.Context(), request)
		if !errors.Is(err, secrets.ErrMintRefused) || metadata.Installations != nil || !strings.Contains(err.Error(), "HTTP 401") {
			t.Fatalf("%s: MetadataKMS = %+v, %v; want GitHub's 401 refusal and no metadata", row.name, metadata, err)
		}
		calls, _ := r.github.take()
		if len(calls) != row.calls || len(r.kms.Asked()) != row.signatures || slices.ContainsFunc(calls, func(call string) bool { return call != "GET /app/installations" }) {
			t.Fatalf("%s: Cloud KMS asked %q and GitHub %q; want %d signatures in all and %d listing calls", row.name, r.kms.Asked(), calls, row.signatures, row.calls)
		}
	}
}

// minted fails t unless minted is acme's token.
func mintedAcme(t *testing.T, minted secrets.Minted, err error) {
	t.Helper()
	var got mintedGitHubApp
	if err != nil || json.Unmarshal([]byte(minted.Value), &got) != nil || got.Installations["acme"].Token != "ghs_acme" {
		t.Fatalf("MintKMS = %q, %v; want acme's token", minted.Value, err)
	}
}

// TestKMSRefusalFailsTheMintWithNoFallback: Cloud KMS refusing the signature, failing it, or not
// answering within the signer's bound fails the release with an upstream error wrapping
// kmssign.ErrSign that names the key version and, for a failed call, its gRPC code, and nothing
// reaches GitHub: no call is made with a token signed some other way, since the value holds no key
// and the minter holds none. Once Cloud KMS signs again, the next release, on the default bound,
// mints. Named revert: answer a JSON Web Token signed by anything but the bound key version, and
// GitHub's call list is not empty.
func TestKMSRefusalFailsTheMintWithNoFallback(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		refusal codes.Code
		fault   kmssigntest.Fault
		timeout time.Duration
		code    string
	}{
		{"refused", codes.PermissionDenied, kmssigntest.NoFault, 0, codes.PermissionDenied.String()},
		{"failed", codes.Internal, kmssigntest.NoFault, 0, "Internal"},
		{"late", codes.OK, kmssigntest.Hang, 300 * time.Millisecond, codes.DeadlineExceeded.String()},
		{"a signature the integrity checks refuse", codes.OK, kmssigntest.OtherVersion, 0, ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newKMSRig(t)
			signers := r.app.KMS.Signers.(*kmssign.Client)
			signers.Timeout = row.timeout
			r.kms.Refuse(row.refusal)
			r.kms.SetFault(row.fault)
			minted, err := r.mint(t.Context(), kmsVersion(1), t)
			// A short bound can end while the Cloud KMS client is still being made, before any call
			// has a gRPC code to name; that is the same bound, read as the context's deadline.
			namesWhy := func(err error) bool {
				return strings.Contains(err.Error(), row.code) || row.timeout > 0 && errors.Is(err, context.DeadlineExceeded)
			}
			if minted.Value != "" || !errors.Is(err, secrets.ErrMintUpstream) || !errors.Is(err, kmssign.ErrSign) || !strings.Contains(err.Error(), kmsVersion(1)) || !namesWhy(err) {
				t.Fatalf("MintKMS = %q, %v; want no token and an upstream error wrapping kmssign.ErrSign that names %s and %q", minted.Value, err, kmsVersion(1), row.code)
			}
			if calls, _ := r.github.take(); len(calls) != 0 {
				t.Fatalf("GitHub received %q; want no call when Cloud KMS signed nothing", calls)
			}
			signers.Timeout = 0
			r.kms.Refuse(codes.OK)
			r.kms.SetFault(kmssigntest.NoFault)
			minted, err = r.mint(t.Context(), kmsVersion(1), t)
			mintedAcme(t, minted, err)
		})
	}
}

// TestABindingChangeDiscardsTheCachedJWT: a release signs one JSON Web Token with the bound key
// version, after GET /app has answered the value's App, and the releases after it within eight
// minutes reuse that token; a value naming another key version discards it at once, signs with the
// new version and asks GET /app again, and the old version's token is not used again even when the
// value names that version once more. A token is reused for at most eight minutes. Named revert: key
// the cache by App alone and keep the token across a version change, and the release after the
// change carries the old version's token; keep it past eight minutes, and the last release signs
// nothing.
func TestABindingChangeDiscardsTheCachedJWT(t *testing.T) {
	t.Parallel()
	r := newKMSRig(t)
	keys, err := testKMSKeys()
	if err != nil {
		t.Fatal(err)
	}
	minted, err := r.mint(t.Context(), kmsVersion(1), t)
	mintedAcme(t, minted, err)
	calls, accepted := r.github.take()
	if !slices.Equal(r.kms.Asked(), []string{kmsVersion(1)}) || calls[0] != "GET /app" || !signedBy(t, accepted[0], keys[0]) {
		t.Fatalf("the first release asked Cloud KMS %q and GitHub %q; want version 1 once, then GET /app first with its token", r.kms.Asked(), calls)
	}
	first := accepted[0]
	r.advance(7 * time.Minute)
	minted, err = r.mint(t.Context(), kmsVersion(1), t)
	mintedAcme(t, minted, err)
	calls, accepted = r.github.take()
	if len(r.kms.Asked()) != 1 || slices.Contains(calls, "GET /app") || !allEqual(accepted, first) {
		t.Fatalf("a release seven minutes on asked Cloud KMS %q and GitHub %q; want the cached token and no new signature or GET /app", r.kms.Asked(), calls)
	}

	minted, err = r.mint(t.Context(), kmsVersion(2), t)
	mintedAcme(t, minted, err)
	calls, accepted = r.github.take()
	if !slices.Equal(r.kms.Asked(), []string{kmsVersion(1), kmsVersion(2)}) || calls[0] != "GET /app" || slices.Contains(accepted, first) || !signedBy(t, accepted[0], keys[1]) {
		t.Fatalf("a release of the new binding asked Cloud KMS %q and GitHub %q; want version 2 signed and checked at GET /app, and version 1's token not carried", r.kms.Asked(), calls)
	}
	minted, err = r.mint(t.Context(), kmsVersion(1), t)
	mintedAcme(t, minted, err)
	_, accepted = r.github.take()
	if !slices.Equal(r.kms.Asked(), []string{kmsVersion(1), kmsVersion(2), kmsVersion(1)}) || slices.Contains(accepted, first) {
		t.Fatalf("a release bound to version 1 again asked Cloud KMS %q; want a new signature, not the discarded token", r.kms.Asked())
	}

	r.advance(8 * time.Minute)
	minted, err = r.mint(t.Context(), kmsVersion(1), t)
	mintedAcme(t, minted, err)
	if asked := r.kms.Asked(); len(asked) != 4 {
		t.Fatalf("a release eight minutes after the last signature asked Cloud KMS %q; want a fourth signature", asked)
	}
}

// TestA401OnACachedJWTSignsAgainOnce: GitHub refusing the cached JSON Web Token with 401 makes the
// release sign one new token with the bound version and send the call again, which then mints; a
// 401 to the new token too fails the release as GitHub's refusal, after one new signature and no
// more. A 401 to a token the release has just signed is not sent again. Named revert: send the call
// again on every 401, and the last release signs until its budget runs out; send it never, and the
// second release fails.
func TestA401OnACachedJWTSignsAgainOnce(t *testing.T) {
	t.Parallel()
	r := newKMSRig(t)
	minted, err := r.mint(t.Context(), kmsVersion(1), t)
	mintedAcme(t, minted, err)
	_, accepted := r.github.take()
	r.github.revoke(accepted[0])
	// A minute on, so the new token's iat, and with it its signature, differs from the refused one.
	r.advance(time.Minute)
	minted, err = r.mint(t.Context(), kmsVersion(1), t)
	mintedAcme(t, minted, err)
	if asked := r.kms.Asked(); len(asked) != 2 {
		t.Fatalf("a release whose cached token GitHub refused asked Cloud KMS %d times in all; want one new signature", len(asked))
	}
	r.github.take()

	r.github.revokeEvery()
	minted, err = r.mint(t.Context(), kmsVersion(1), t)
	if minted.Value != "" || !errors.Is(err, secrets.ErrMintRefused) || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("a release GitHub refuses every token of = %q, %v; want GitHub's 401 refusal", minted.Value, err)
	}
	if asked := r.kms.Asked(); len(asked) != 3 {
		t.Fatalf("a release GitHub refused the cached and the new token of asked Cloud KMS %d times in all; want one new signature, 3", len(asked))
	}
	if calls, _ := r.github.take(); len(calls) != 2 || calls[0] != "GET /app/installations" || calls[1] != "GET /app/installations" {
		t.Fatalf("GitHub received %q; want the installations listing with the cached token, then once with the new one", calls)
	}
	r.advance(9 * time.Minute)
	if _, err := r.mint(t.Context(), kmsVersion(1), t); !errors.Is(err, secrets.ErrMintRefused) {
		t.Fatalf("a release GitHub refuses the new token of = %v; want GitHub's refusal", err)
	}
	if asked := r.kms.Asked(); len(asked) != 4 {
		t.Fatalf("a release whose fresh token GitHub refused asked Cloud KMS %d times in all; want that one signature and no second, 4", len(asked))
	}
}

// TestTheKMSSourceServesNoAppValue: no JSON Web Token leaves Cipher. A release of a github-app-kms
// value under a scope whose value is app is refused before Cloud KMS signs or GitHub is asked
// anything, and the policy refuses a profile of a github-app-kms source whose github.value is app,
// while the same profile of a github-app source is served. Named revert: let MintKMS answer the
// signed token for the app value, and the release answers one; let the policy accept it, and the
// profile is served.
func TestTheKMSSourceServesNoAppValue(t *testing.T) {
	t.Parallel()
	r := newKMSRig(t)
	scope := &secrets.GitHubScope{Accounts: []string{"acme"}, Permissions: map[string]string{"metadata": "read"}, Value: githubname.ValueApp}
	for _, check := range []bool{false, true} {
		minted, err := r.app.MintKMS(t.Context(), secrets.MintRequest{Value: kmsAppValue(t, kmsAppID, kmsVersion(1)), GitHub: scope, Check: check})
		if minted.Value != "" || !errors.Is(err, secrets.ErrMintRefused) {
			t.Fatalf("MintKMS of the app value (check %t) = %q, %v; want a refusal", check, minted.Value, err)
		}
	}
	if calls, _ := r.github.take(); len(calls) != 0 || len(r.kms.Asked()) != 0 {
		t.Fatalf("Cloud KMS was asked %q and GitHub %q; want neither asked", r.kms.Asked(), calls)
	}

	const entry = `{"name": "GITHUB_APP_JWT", "source": "%s", "proxy": "github", "github": {"accounts": ["acme"], "permissions": {"metadata": "read"}, "value": "app"}}`
	kmsSource := policytest.TypeSecret("KMS_APP", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS))
	keySource := policytest.TypeSecret("KEY_APP", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
	for _, row := range []struct {
		name   string
		source memory.Secret
		served bool
	}{{"KMS_APP", kmsSource, false}, {"KEY_APP", keySource, true}} {
		set := policytest.ProfiledCurrent(t, memory.New(row.source), policytest.KindsFile(fmt.Sprintf(entry, row.name))).Get()
		_, served := set.Secrets["GITHUB_APP_JWT"]
		if served != row.served {
			t.Fatalf("the app-value profile of a %s source is served %t; want %t (refused: %+v)", policy.TypeFromTags(row.source.Tags), served, row.served, set.Refused)
		}
		if !row.served && !refusedFor(set, policy.ReasonProfileBlockMismatch) {
			t.Fatalf("the app-value profile of a github-app-kms source is refused as %+v; want %s", set.Refused, policy.ReasonProfileBlockMismatch)
		}
	}
}

// TestAKMSSourceValueWithAPrivateKeyIsRefused: a github-app-kms value that holds a private key,
// under whatever case of the name, is refused as a stored value by the decoder agent-secrets checks
// a write with (policy.DecodeValue) and by the minter, which asks neither Cloud KMS nor GitHub
// anything, and no refusal quotes the key. The same value less its key is the control and mints.
// Named revert: accept the field and leave it unread, and every row is served.
func TestAKMSSourceValueWithAPrivateKeyIsRefused(t *testing.T) {
	t.Parallel()
	r := newKMSRig(t)
	keys, err := testKMSKeys()
	if err != nil {
		t.Fatal(err)
	}
	pemKey := strings.TrimSpace(string(pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(keys[0])})))
	for _, field := range []string{"private_key", "PRIVATE_KEY", "privateKey"} {
		encoded, err := json.Marshal(map[string]string{"app_id": kmsAppID, "kms_key_version": kmsVersion(1), field: pemKey})
		if err != nil {
			t.Fatal(err)
		}
		value := string(encoded)
		for name, err := range map[string]error{
			"policy.DecodeValue": policy.DecodeValue(policy.TypeGitHubAppKMS, value),
			"MintKMS":            second(r.app.MintKMS(t.Context(), secrets.MintRequest{Value: value, GitHub: readScope("acme")})),
		} {
			if !errors.Is(err, secrets.ErrMintStoredValue) || strings.Contains(err.Error(), "BEGIN") || strings.Contains(err.Error(), pemKey[40:80]) {
				t.Fatalf("%s of a value holding %s = %v; want the stored value refused, quoting no key", name, field, err)
			}
		}
	}
	if calls, _ := r.github.take(); len(calls) != 0 || len(r.kms.Asked()) != 0 {
		t.Fatalf("Cloud KMS was asked %q and GitHub %q; want neither asked for a value holding a key", r.kms.Asked(), calls)
	}
	minted, err := r.mint(t.Context(), kmsVersion(1), t)
	mintedAcme(t, minted, err)
}

// TestA401ToATokenRequestOnACachedJWTSignsAgainOnce: GitHub accepting the cached JSON Web Token at
// the installations listing and refusing it 401 at the token request has the release sign one new
// token and send the token request again, which then mints. Named revert: leave the renewal off the
// token request alone, and the release fails with the 401.
func TestA401ToATokenRequestOnACachedJWTSignsAgainOnce(t *testing.T) {
	t.Parallel()
	r := newKMSRig(t)
	minted, err := r.mint(t.Context(), kmsVersion(1), t)
	mintedAcme(t, minted, err)
	_, accepted := r.github.take()
	r.github.refuseAtTokenRequest(accepted[0])
	r.advance(time.Minute)
	minted, err = r.mint(t.Context(), kmsVersion(1), t)
	mintedAcme(t, minted, err)
	calls, _ := r.github.take()
	if asked := r.kms.Asked(); len(asked) != 2 || !slices.Equal(calls, []string{"GET /app/installations", "POST /app/installations/1/access_tokens", "POST /app/installations/1/access_tokens"}) {
		t.Fatalf("a release whose cached token GitHub refused at the token request asked Cloud KMS %d times in all and GitHub %q; want one new signature and the token request sent again", len(asked), calls)
	}
}

// TestTheReleaseSignsAgainOnceAcrossItsCalls: a release whose reused token GitHub refuses at the
// installations listing signs one new token, and when GitHub refuses that one too at the token
// request, the release fails as GitHub's refusal with no further signature: the one new signature
// is the release's, not each call's. Named revert: leave appJWT.renewed's again in place after it
// signs, and the token request signs a third token.
func TestTheReleaseSignsAgainOnceAcrossItsCalls(t *testing.T) {
	t.Parallel()
	r := newKMSRig(t)
	minted, err := r.mint(t.Context(), kmsVersion(1), t)
	mintedAcme(t, minted, err)
	_, accepted := r.github.take()
	r.github.revoke(accepted[0])
	r.github.refuseEveryTokenRequest()
	r.advance(time.Minute)
	minted, err = r.mint(t.Context(), kmsVersion(1), t)
	if minted.Value != "" || !errors.Is(err, secrets.ErrMintRefused) || !strings.Contains(err.Error(), "HTTP 401") {
		t.Fatalf("a release GitHub refuses the new token of at the token request = %q, %v; want GitHub's 401 refusal", minted.Value, err)
	}
	if asked := r.kms.Asked(); len(asked) != 2 {
		t.Fatalf("Cloud KMS was asked %d times in all; want the first release's signature and one new one, 2", len(asked))
	}
	if calls, _ := r.github.take(); !slices.Equal(calls, []string{"GET /app/installations", "GET /app/installations", "POST /app/installations/1/access_tokens"}) {
		t.Fatalf("GitHub received %q; want the listing refused, the listing again with the new token, and one token request", calls)
	}
}

// TestAnOlderSignatureDoesNotReplaceANewBindingsToken: a release of the old binding whose signature
// is still in flight when a release of the new binding signs and keeps its token does not replace
// that token when it finishes, so the next release of the new binding reuses the token version 2
// signed. Both releases mint. Named revert: hold whatever token a signature makes as the App's,
// whatever binding came since, and the last release carries version 1's token, or signs again.
func TestAnOlderSignatureDoesNotReplaceANewBindingsToken(t *testing.T) {
	t.Parallel()
	r := newKMSRig(t)
	keys, err := testKMSKeys()
	if err != nil {
		t.Fatal(err)
	}
	arrived, release := r.kms.Hold(kmsVersion(1))
	defer release()
	type result struct {
		minted secrets.Minted
		err    error
	}
	older := make(chan result, 1)
	go func() {
		minted, err := r.mint(t.Context(), kmsVersion(1), t)
		older <- result{minted, err}
	}()
	<-arrived
	minted, err := r.mint(t.Context(), kmsVersion(2), t)
	mintedAcme(t, minted, err)
	release()
	done := <-older
	mintedAcme(t, done.minted, done.err)
	r.github.take()
	minted, err = r.mint(t.Context(), kmsVersion(2), t)
	mintedAcme(t, minted, err)
	_, accepted := r.github.take()
	if asked := r.kms.Asked(); len(asked) != 2 || len(accepted) == 0 || !signedBy(t, accepted[0], keys[1]) {
		t.Fatalf("Cloud KMS was asked %q, and the last release's token is version 2's: %t; want version 1 and version 2 once each, the new binding's token reused", asked, len(accepted) > 0 && signedBy(t, accepted[0], keys[1]))
	}
}

// TestAnOlderSignatureDoesNotReplaceTheSameVersionsNewerToken: a signature of version 1 still in
// flight while the App moves to version 2 and back to version 1, whose new binding signs and keeps
// a token of its own, does not replace that token when it finishes, though it names the same key
// version: the next release carries the newer binding's token. Named revert: compare the key
// version alone when a signature finishes, and the last release carries the older token.
func TestAnOlderSignatureDoesNotReplaceTheSameVersionsNewerToken(t *testing.T) {
	t.Parallel()
	r := newKMSRig(t)
	arrived, release := r.kms.Hold(kmsVersion(1))
	defer release()
	older := make(chan error, 1)
	go func() {
		_, err := r.mint(t.Context(), kmsVersion(1), t)
		older <- err
	}()
	<-arrived
	minted, err := r.mint(t.Context(), kmsVersion(2), t)
	mintedAcme(t, minted, err)
	r.advance(time.Minute)
	r.github.take()
	minted, err = r.mint(t.Context(), kmsVersion(1), t)
	mintedAcme(t, minted, err)
	_, accepted := r.github.take()
	newer := accepted[len(accepted)-1]
	release()
	if err := <-older; err != nil {
		t.Fatalf("the older release of version 1: %v", err)
	}
	r.github.take()
	minted, err = r.mint(t.Context(), kmsVersion(1), t)
	mintedAcme(t, minted, err)
	if _, accepted := r.github.take(); len(accepted) == 0 || !allEqual(accepted, newer) {
		t.Fatalf("the release after the older signature finished carried a token other than the newer binding's; want %d calls all with it", len(accepted))
	}
}

func second[T any](_ T, err error) error { return err }

// signedBy reports whether jwt's signature verifies against key's public half.
func signedBy(t *testing.T, jwt string, key *rsa.PrivateKey) bool {
	t.Helper()
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		return false
	}
	signature, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return false
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	return rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], signature) == nil
}

func allEqual(values []string, want string) bool {
	return len(values) > 0 && !slices.ContainsFunc(values, func(v string) bool { return v != want })
}

// refusedFor reports whether set refuses an entry for reason.
func refusedFor(set *policy.Set, reason string) bool {
	for _, refusal := range set.Refused {
		if refusal.Reason == reason {
			return true
		}
	}
	return false
}
