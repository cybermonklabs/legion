package jwkspublish_test

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"
	gax "github.com/googleapis/gax-go/v2"
	"google.golang.org/grpc/codes"

	"github.com/sjawhar/envoy/googlesessionkeys"
	"github.com/sjawhar/envoy/internal/cipher/jwkspublish"
	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
)

const (
	secretName = "github.session"
	versionA   = "projects/acme/locations/us-central1/keyRings/sessions/cryptoKeys/verifier/cryptoKeyVersions/1"
	versionB   = "projects/acme/locations/us-central1/keyRings/sessions/cryptoKeys/verifier/cryptoKeyVersions/2"
	destSecret = "projects/000000000000/secrets/example-key-set"
	// deployedCommit is the commit the deployment that configured these keys was rendered from,
	// which every receipt names.
	deployedCommit = "6ff6f1c8f8d9af90a3a0f2e4b1c70d9a52e8b3c7"
)

// memoryState stands in for the broker's database. One destination's row is one entry, and two
// publishers on one fake share one state, as two replicas share one database.
type memoryState struct {
	mu   sync.Mutex
	held map[string]jwkspublish.Held
}

func (m *memoryState) Publication(_ context.Context, secret string) (jwkspublish.Held, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.held[secret], nil
}

func (m *memoryState) Claim(ctx context.Context, secret, by, claim string, digest []byte, verified int64, _ time.Time, recheck func(context.Context) error) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := recheck(ctx); err != nil {
		return false, err
	}
	held := m.held[secret]
	if len(held.Intent) > 0 || held.Verified != verified {
		return false, nil
	}
	m.held[secret] = jwkspublish.Held{Verified: held.Verified, Intent: digest, Claim: claim, Against: verified}
	return true, nil
}

func (m *memoryState) Resolve(_ context.Context, secret, claim string, against, verified int64, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	held := m.held[secret]
	next := jwkspublish.Held{Verified: max(held.Verified, verified), Intent: held.Intent, Claim: held.Claim, Against: held.Against}
	if claim != "" && held.Claim == claim && held.Against == against {
		next.Intent, next.Claim, next.Against = nil, "", 0
	}
	m.held[secret] = next
	return nil
}

func (m *memoryState) Refuse(_ context.Context, secret, claim string, against int64, _ time.Time) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if held := m.held[secret]; held.Claim == claim && held.Against == against {
		m.held[secret] = jwkspublish.Held{Verified: held.Verified}
	}
	return nil
}

var states struct {
	mu sync.Mutex
	by map[*gcptest.FakeSecretManager]*memoryState
}

// stateFor is the one state a fake's publishers share, so a restart reads what the start wrote.
func stateFor(fake *gcptest.FakeSecretManager) *memoryState {
	states.mu.Lock()
	defer states.mu.Unlock()
	if states.by == nil {
		states.by = map[*gcptest.FakeSecretManager]*memoryState{}
	}
	if states.by[fake] == nil {
		states.by[fake] = &memoryState{held: map[string]jwkspublish.Held{}}
	}
	return states.by[fake]
}

// publisher is a Publisher on a fresh fake Cloud KMS holding versions, and on fake, which stands
// in for Secret Manager. One per start: a restart is a second publisher on the same fake, sharing
// its state as two replicas share one database.
func publisher(t *testing.T, fake *gcptest.FakeSecretManager, versions map[string]*rsa.PrivateKey) jwkspublish.Publisher {
	t.Helper()
	kms := kmssigntest.Start(t)
	for version, key := range versions {
		kms.AddVersion(version, key)
	}
	return jwkspublish.Publisher{Keys: kms.Client(), Secrets: gcptest.Start(t, fake), State: stateFor(fake), Replica: t.Name()}
}

func signingKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func emptyDestination(t *testing.T) *gcptest.FakeSecretManager {
	t.Helper()
	fake := gcptest.NewFake(map[string]gcptest.Stored{destSecret: {NoVersion: true}})
	if stored := versions(fake); len(stored) != 0 {
		t.Fatalf("the destination holds %d versions before any publication; want none", len(stored))
	}
	return fake
}

func one(pairs ...googlesessionkeys.Pair) jwkspublish.Publication {
	return jwkspublish.Publication{Name: secretName, Secret: destSecret, Pairs: pairs, Revision: deployedCommit}
}

func versions(fake *gcptest.FakeSecretManager) [][]byte {
	fake.Mu.Lock()
	defer fake.Mu.Unlock()
	return fake.Secrets[destSecret].Payloads
}

func adds(fake *gcptest.FakeSecretManager) int {
	n := 0
	for _, method := range fake.Called() {
		if method == "AddSecretVersion" {
			n++
		}
	}
	return n
}

func document(t *testing.T, raw []byte) jwkspublish.Document {
	t.Helper()
	var parsed jwkspublish.Document
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("the stored document is no JSON: %v", err)
	}
	return parsed
}

func refuse(fake *gcptest.FakeSecretManager, method string, code codes.Code) {
	fake.Mu.Lock()
	defer fake.Mu.Unlock()
	if fake.RefuseMethods == nil {
		fake.RefuseMethods = map[string]codes.Code{}
	}
	fake.RefuseMethods[method] = code
}

// TestAFirstStartPublishesEveryConfiguredKey: a start whose destination holds no version adds one
// holding one entry per configured pair, in the configured order, and reports the number it read
// back with a thumbprint for each key.
func TestAFirstStartPublishesEveryConfiguredKey(t *testing.T) {
	t.Parallel()
	keyA, keyB := signingKey(t), signingKey(t)
	fake := emptyDestination(t)
	publish := publisher(t, fake, map[string]*rsa.PrivateKey{versionA: keyA, versionB: keyB})

	receipt, err := publish.Publish(t.Context(), one(
		googlesessionkeys.Pair{Kid: "a", KeyVersion: versionA},
		googlesessionkeys.Pair{Kid: "b", KeyVersion: versionB},
	))
	if err != nil || receipt.Outcome != jwkspublish.Added {
		t.Fatalf("Publish = %v, %v; want one version added", receipt.Outcome, err)
	}
	if n := adds(fake); n != 1 {
		t.Fatalf("AddSecretVersion called %d times; want once", n)
	}
	if receipt.Number != "1" || receipt.Version != destSecret+"/versions/1" {
		t.Fatalf("receipt names version %q, number %q; want the first version of the destination", receipt.Version, receipt.Number)
	}
	if receipt.Revision != deployedCommit {
		t.Fatalf("receipt names the deployment %q; want %q, the commit the publication carried", receipt.Revision, deployedCommit)
	}
	stored := versions(fake)
	parsed := document(t, stored[len(stored)-1])
	if len(parsed.Keys) != 2 {
		t.Fatalf("%d keys stored; want one per configured pair", len(parsed.Keys))
	}
	if parsed.Keys[0].JWK.Kid != "a" || parsed.Keys[1].JWK.Kid != "b" {
		t.Fatalf("stored key ids %q and %q; want them in the configured order", parsed.Keys[0].JWK.Kid, parsed.Keys[1].JWK.Kid)
	}
	if parsed.Keys[0].KeyVersion != versionA || parsed.Keys[1].KeyVersion != versionB {
		t.Fatalf("stored key versions %q and %q; want the configured ones", parsed.Keys[0].KeyVersion, parsed.Keys[1].KeyVersion)
	}
	for i, entry := range parsed.Keys {
		if entry.JWK.Alg != "RS256" || entry.JWK.Use != "sig" || entry.JWK.Kty != "RSA" {
			t.Fatalf("key %d is %+v; want an RS256 RSA signing key", i, entry.JWK)
		}
		if want := thumbprint(t, &[]*rsa.PrivateKey{keyA, keyB}[i].PublicKey); receipt.Keys[i].Thumbprint != want {
			t.Fatalf("receipt key %d has thumbprint %q; want %q", i, receipt.Keys[i].Thumbprint, want)
		}
	}
	if bytes.Contains(stored[len(stored)-1], []byte(`"kms_key_version":"`+versionA+`","kid"`)) {
		t.Fatal("the document carries a top-level kid beside the key version; the reviewed shape nests each key under jwk")
	}
}

// TestARestartWithTheSameKeysPublishesNothing: a restart reads what is stored and adds no second
// version of the same keys. The control is the same publisher adding a key, which must publish.
func TestARestartWithTheSameKeysPublishesNothing(t *testing.T) {
	t.Parallel()
	keyA, keyB := signingKey(t), signingKey(t)
	keys := map[string]*rsa.PrivateKey{versionA: keyA, versionB: keyB}
	fake := emptyDestination(t)
	first := one(googlesessionkeys.Pair{Kid: "a", KeyVersion: versionA})

	if receipt, err := publisher(t, fake, keys).Publish(t.Context(), first); err != nil || receipt.Outcome != jwkspublish.Added {
		t.Fatalf("the first start's Publish = %v, %v; want one version added", receipt.Outcome, err)
	}
	restart := publisher(t, fake, keys)
	receipt, err := restart.Publish(t.Context(), first)
	if err != nil || receipt.Outcome != jwkspublish.Unchanged {
		t.Fatalf("the restart's Publish = %v, %v; want unchanged", receipt.Outcome, err)
	}
	if n := adds(fake); n != 1 {
		t.Fatalf("AddSecretVersion called %d times across both starts; want once", n)
	}
	if receipt.Number != "1" {
		t.Fatalf("the restart reports version %q; want the stored one it verified", receipt.Number)
	}

	rotating := one(googlesessionkeys.Pair{Kid: "a", KeyVersion: versionA}, googlesessionkeys.Pair{Kid: "b", KeyVersion: versionB})
	if receipt, err := restart.Publish(t.Context(), rotating); err != nil || receipt.Outcome != jwkspublish.Added || receipt.Number != "2" {
		t.Fatalf("the control's Publish = %v, %v at version %q; want the added key published", receipt.Outcome, err, receipt.Number)
	}
}

// TestAStaleLatestAddsNoDuplicate: Secret Manager may answer the latest alias with an older
// version, and a publisher that believed it would add a version holding keys already stored, at
// every attempt, for as long as the alias lagged. The versions after the alias are read by their
// numbers, which is consistent, so the keys compare equal and nothing is added.
func TestAStaleLatestAddsNoDuplicate(t *testing.T) {
	t.Parallel()
	keyA, keyB := signingKey(t), signingKey(t)
	keys := map[string]*rsa.PrivateKey{versionA: keyA, versionB: keyB}
	fake := emptyDestination(t)
	publish := publisher(t, fake, keys)

	if _, err := publish.Publish(t.Context(), one(googlesessionkeys.Pair{Kid: "a", KeyVersion: versionA})); err != nil {
		t.Fatalf("the first publication: %v", err)
	}
	both := one(googlesessionkeys.Pair{Kid: "a", KeyVersion: versionA}, googlesessionkeys.Pair{Kid: "b", KeyVersion: versionB})
	receipt, err := publish.Publish(t.Context(), both)
	if err != nil || receipt.Number != "2" {
		t.Fatalf("the rotation's Publish = %v at %q; want version 2", err, receipt.Number)
	}

	fake.Mu.Lock()
	fake.StaleLatest = 1
	fake.Mu.Unlock()
	stale, err := publish.Publish(t.Context(), both)
	if err != nil || stale.Outcome != jwkspublish.Unchanged {
		t.Fatalf("a publication whose alias reads stale = %v, %v; want unchanged", stale.Outcome, err)
	}
	if stale.Number != "2" {
		t.Fatalf("the receipt names version %q; want the version that holds these keys, found by number past the stale alias", stale.Number)
	}
	if n := adds(fake); n != 2 {
		t.Fatalf("AddSecretVersion called %d times; want two, with no duplicate of keys already stored", n)
	}

	// Control: the alias alone would have decided this. Reading it directly answers version 1,
	// whose keys differ from both, which is what would have driven a third add.
	alias, err := publish.Secrets.AccessSecretVersion(t.Context(), &secretmanagerpb.AccessSecretVersionRequest{Name: destSecret + "/versions/latest"})
	if err != nil {
		t.Fatal(err)
	}
	if alias.GetName() != destSecret+"/versions/1" {
		t.Fatalf("the stale alias answered %q; want version 1, so the control holds", alias.GetName())
	}
	if got := document(t, alias.GetPayload().GetData()); len(got.Keys) != 1 {
		t.Fatalf("the stale alias holds %d keys; want the single key of version 1", len(got.Keys))
	}
}

// TestALostAddAnswerPublishesNoSecondVersion: an add whose answer is lost is reconciled against
// what is stored, never repeated. A second add is how a destination collects one version per
// attempt until nothing can tell which version a reviewer approved.
func TestALostAddAnswerPublishesNoSecondVersion(t *testing.T) {
	t.Parallel()
	keys := map[string]*rsa.PrivateKey{versionA: signingKey(t)}
	fake := emptyDestination(t)
	fake.Mu.Lock()
	fake.AnswerAfter = map[string]codes.Code{"AddSecretVersion": codes.Unavailable}
	fake.Mu.Unlock()

	publish := publisher(t, fake, keys)
	receipt, err := publish.Publish(t.Context(), one(googlesessionkeys.Pair{Kid: "a", KeyVersion: versionA}))
	if err != nil {
		t.Fatalf("a lost answer for an add that landed: %v; want the publication reconciled", err)
	}
	if receipt.Number != "1" || receipt.Outcome != jwkspublish.Added {
		t.Fatalf("receipt = %v at %q; want the version the lost add made", receipt.Outcome, receipt.Number)
	}
	if n := adds(fake); n != 1 {
		t.Fatalf("AddSecretVersion called %d times; want once, with no repeat after the lost answer", n)
	}
	if lost := fake.LostAnswers; len(lost) != 1 {
		t.Fatalf("the fake lost %d answers; want the one it was asked to lose", len(lost))
	}
}

// TestALostAddThatDidNotLandReportsUncertainty: where the stored keys do not show the add landed,
// the publication reports uncertainty rather than adding again or issuing a receipt.
func TestALostAddThatDidNotLandReportsUncertainty(t *testing.T) {
	t.Parallel()
	keys := map[string]*rsa.PrivateKey{versionA: signingKey(t)}
	fake := emptyDestination(t)
	fake.Mu.Lock()
	fake.RefuseMethods = map[string]codes.Code{"AddSecretVersion": codes.Unavailable}
	fake.Mu.Unlock()

	publish := publisher(t, fake, keys)
	receipt, err := publish.Publish(t.Context(), one(googlesessionkeys.Pair{Kid: "a", KeyVersion: versionA}))
	if !errors.Is(err, jwkspublish.ErrUncertain) || receipt.Number != "" {
		t.Fatalf("Publish = %v, %v; want ErrUncertain and no receipt", receipt.Number, err)
	}
	if n := adds(fake); n != 1 {
		t.Fatalf("AddSecretVersion called %d times; want one attempt and no blind retry", n)
	}
	if stored := versions(fake); len(stored) != 0 {
		t.Fatalf("the destination holds %d versions; want none from a refused add", len(stored))
	}
}

// TestAFailedReadbackIssuesNoReceipt: a version that cannot be read back by number is published
// but unverified, so no receipt names it and nothing may be pinned to it.
func TestAFailedReadbackIssuesNoReceipt(t *testing.T) {
	t.Parallel()
	keys := map[string]*rsa.PrivateKey{versionA: signingKey(t)}
	fake := emptyDestination(t)
	calls := 0
	// Intercept reads RefuseMethods before it calls BeforeCall, so arming on the first read is
	// what refuses the second: the readback by number, after the add has landed.
	fake.BeforeCall = func(method string) {
		if method != "AccessSecretVersion" {
			return
		}
		if calls++; calls == 1 {
			refuse(fake, "AccessSecretVersion", codes.PermissionDenied)
		}
	}

	publish := publisher(t, fake, keys)
	receipt, err := publish.Publish(t.Context(), one(googlesessionkeys.Pair{Kid: "a", KeyVersion: versionA}))
	if !errors.Is(err, jwkspublish.ErrPublish) || receipt.Number != "" {
		t.Fatalf("Publish = %v, %v; want ErrPublish and no receipt", receipt.Number, err)
	}
	if !strings.Contains(err.Error(), "read") {
		t.Fatalf("error %q; want it to say the readback failed", err)
	}
}

// TestAReadbackHoldingOtherBytesIssuesNoReceipt: a readback that answers is not enough; it must
// hold the bytes published. A version holding anything else is a failure of the publication, not
// an uncertainty, because the add landed and what it landed is wrong. The other readback test
// refuses the read itself, which is the arm above this one.
func TestAReadbackHoldingOtherBytesIssuesNoReceipt(t *testing.T) {
	t.Parallel()
	keys := map[string]*rsa.PrivateKey{versionA: signingKey(t)}
	fake := emptyDestination(t)
	// Replace what the add stored, after it is stored and before it is read back by number.
	fake.BeforeCall = func(method string) {
		if method != "AccessSecretVersion" {
			return
		}
		fake.Mu.Lock()
		defer fake.Mu.Unlock()
		for _, entry := range fake.Secrets {
			for i := range entry.Payloads {
				entry.Payloads[i] = []byte(`{"keys":[]}`)
			}
		}
	}

	publish := publisher(t, fake, keys)
	receipt, err := publish.Publish(t.Context(), one(googlesessionkeys.Pair{Kid: "a", KeyVersion: versionA}))
	if !errors.Is(err, jwkspublish.ErrPublish) || errors.Is(err, jwkspublish.ErrUncertain) || receipt.Number != "" {
		t.Fatalf("Publish = %q, %v; want a publication failure that is no uncertainty, and no receipt", receipt.Number, err)
	}
	if !strings.Contains(err.Error(), "holds keys other than") {
		t.Fatalf("error %q; want it to say the version holds other keys", err)
	}
}

// TestAKeyCloudKMSWillNotGiveWritesNothing: a key the deployment named that Cloud KMS refuses
// publishes no document at all, rather than one missing a key a verifier needs.
func TestAKeyCloudKMSWillNotGiveWritesNothing(t *testing.T) {
	t.Parallel()
	fake := emptyDestination(t)
	kms := kmssigntest.Start(t)
	kms.AddVersion(versionA, signingKey(t))
	publish := jwkspublish.Publisher{Keys: kms.Client(), Secrets: gcptest.Start(t, fake), State: stateFor(fake), Replica: t.Name()}

	receipt, err := publish.Publish(t.Context(), one(
		googlesessionkeys.Pair{Kid: "a", KeyVersion: versionA},
		googlesessionkeys.Pair{Kid: "b", KeyVersion: versionB},
	))
	if !errors.Is(err, jwkspublish.ErrPublish) || receipt.Number != "" {
		t.Fatalf("Publish = %v, %v; want ErrPublish and no receipt", receipt.Number, err)
	}
	if n := adds(fake); n != 0 {
		t.Fatalf("AddSecretVersion called %d times; want none", n)
	}
	if stored := versions(fake); len(stored) != 0 {
		t.Fatalf("the destination holds %d versions; want none", len(stored))
	}
}

// TestAPublicationNamingNoKeyIsRefused: the publisher writes nothing for a configuration that
// names no destination or no key, so an empty document can never reach a verifier.
func TestAPublicationNamingNoKeyIsRefused(t *testing.T) {
	t.Parallel()
	fake := emptyDestination(t)
	publish := publisher(t, fake, map[string]*rsa.PrivateKey{versionA: signingKey(t)})
	for _, row := range []struct {
		name string
		pub  jwkspublish.Publication
	}{
		{"no key", jwkspublish.Publication{Name: secretName, Secret: destSecret, Revision: deployedCommit}},
		{"no destination", jwkspublish.Publication{Name: secretName, Revision: deployedCommit, Pairs: []googlesessionkeys.Pair{{Kid: "a", KeyVersion: versionA}}}},
		{"no key id", one(googlesessionkeys.Pair{KeyVersion: versionA})},
		{"no key version", one(googlesessionkeys.Pair{Kid: "a"})},
		{"no deployment revision", jwkspublish.Publication{Name: secretName, Secret: destSecret, Pairs: []googlesessionkeys.Pair{{Kid: "a", KeyVersion: versionA}}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if _, err := publish.Publish(t.Context(), row.pub); !errors.Is(err, jwkspublish.ErrPublish) {
				t.Fatalf("Publish = %v; want ErrPublish", err)
			}
		})
	}
	if n := adds(fake); n != 0 {
		t.Fatalf("AddSecretVersion called %d times; want none", n)
	}
}

// fixedKeys answers for the key versions the fixtures name, standing in for Cloud KMS with the
// public halves the fixtures carry. The private halves do not exist, which is the point: a
// verification key is public material and the publisher never needs more.
type fixedKeys map[string]crypto.PublicKey

func (k fixedKeys) PublicKey(_ context.Context, version string) (crypto.PublicKey, error) {
	public, ok := k[version]
	if !ok {
		return nil, errors.New("no such key version")
	}
	return public, nil
}

// fixture is the pairs and public keys a fixture names, read as a deployment would configure them.
func fixture(t *testing.T, name string) ([]byte, []googlesessionkeys.Pair, fixedKeys) {
	t.Helper()
	raw, err := os.ReadFile("testdata/" + name)
	if err != nil {
		t.Fatal(err)
	}
	parsed := document(t, raw)
	pairs := make([]googlesessionkeys.Pair, 0, len(parsed.Keys))
	keys := fixedKeys{}
	for _, entry := range parsed.Keys {
		modulus, err := base64.RawURLEncoding.DecodeString(entry.JWK.N)
		if err != nil {
			t.Fatalf("%s: modulus: %v", name, err)
		}
		exponent, err := base64.RawURLEncoding.DecodeString(entry.JWK.E)
		if err != nil {
			t.Fatalf("%s: exponent: %v", name, err)
		}
		pairs = append(pairs, googlesessionkeys.Pair{Kid: entry.JWK.Kid, KeyVersion: entry.KeyVersion})
		keys[entry.KeyVersion] = &rsa.PublicKey{
			N: new(big.Int).SetBytes(modulus),
			E: int(new(big.Int).SetBytes(exponent).Int64()),
		}
	}
	return raw, pairs, keys
}

// thumbprint is RFC 7638 computed here rather than by the code under test, so the receipt's
// thumbprint is checked against an independent value.
func thumbprint(t *testing.T, public *rsa.PublicKey) string {
	t.Helper()
	canonical := map[string]string{
		"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(public.E)).Bytes()),
		"kty": "RSA",
		"n":   base64.RawURLEncoding.EncodeToString(public.N.Bytes()),
	}
	encoded, err := json.Marshal(canonical)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(encoded)
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// TestTheFixturesAreWhatThePublisherWrites: a reader coding against the fixtures codes against
// this broker, so the publisher is run over the keys and pairs each fixture names and the bytes it
// stores are compared with the fixture.
func TestTheFixturesAreWhatThePublisherWrites(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"one-key.json", "two-key.json"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			raw, pairs, keys := fixture(t, name)
			want := map[string]int{"one-key.json": 1, "two-key.json": 2}[name]
			if len(pairs) != want {
				t.Fatalf("%s names %d keys; want %d", name, len(pairs), want)
			}
			fake := emptyDestination(t)
			publish := jwkspublish.Publisher{Keys: keys, Secrets: gcptest.Start(t, fake), State: stateFor(fake), Replica: t.Name()}
			receipt, err := publish.Publish(t.Context(), one(pairs...))
			if err != nil || receipt.Outcome != jwkspublish.Added {
				t.Fatalf("publishing %s = %v, %v; want it added", name, receipt.Outcome, err)
			}
			if stored := versions(fake); len(stored) != 1 || !bytes.Equal(stored[0], raw) {
				t.Fatalf("the publisher wrote %q for %s; want the fixture's own bytes", stored, name)
			}
			for i, pair := range pairs {
				public, _ := keys[pair.KeyVersion].(*rsa.PublicKey)
				if got, independent := receipt.Keys[i].Thumbprint, thumbprint(t, public); got != independent {
					t.Fatalf("%s key %d thumbprint %q; want %q", name, i, got, independent)
				}
				if receipt.Keys[i].Kid != pair.Kid || receipt.Keys[i].KeyVersion != pair.KeyVersion {
					t.Fatalf("%s key %d receipt names %q at %q; want %q at %q", name, i, receipt.Keys[i].Kid, receipt.Keys[i].KeyVersion, pair.Kid, pair.KeyVersion)
				}
			}
		})
	}
}

// TestDroppingAKeyFailsTheFixtureComparison is the control for the test above: the publisher run
// over one pair of the two-key fixture must not produce that fixture's bytes.
func TestDroppingAKeyFailsTheFixtureComparison(t *testing.T) {
	t.Parallel()
	raw, pairs, keys := fixture(t, "two-key.json")
	fake := emptyDestination(t)
	publish := jwkspublish.Publisher{Keys: keys, Secrets: gcptest.Start(t, fake), State: stateFor(fake), Replica: t.Name()}
	if _, err := publish.Publish(t.Context(), one(pairs[:1]...)); err != nil {
		t.Fatalf("publishing one of two keys: %v", err)
	}
	stored := versions(fake)
	if len(stored) != 1 {
		t.Fatalf("%d versions stored; want one", len(stored))
	}
	if bytes.Equal(stored[0], raw) {
		t.Fatal("a publication missing a key matched the two-key fixture, so the comparison cannot see an omitted key")
	}
	if got := document(t, stored[0]); len(got.Keys) != 1 || got.Keys[0].JWK.Kid != pairs[0].Kid {
		t.Fatalf("the shortened publication holds %+v; want the first pair alone", got.Keys)
	}
}

// endingAdds ends the publication's context once the service has answered an add.
type endingAdds struct {
	jwkspublish.Versions
	end func()
}

func (e endingAdds) AddSecretVersion(ctx context.Context, req *secretmanagerpb.AddSecretVersionRequest, opts ...gax.CallOption) (*secretmanagerpb.SecretVersion, error) {
	defer e.end()
	return e.Versions.AddSecretVersion(ctx, req, opts...)
}

// failingRefusals is a memoryState that, as a database does, fails a call whose context has ended,
// and that also fails the first failures calls of Refuse.
type failingRefusals struct {
	*memoryState
	failures int
}

func (s *failingRefusals) Refuse(ctx context.Context, secret, claim string, against int64, now time.Time) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if s.failures > 0 {
		s.failures--
		return errors.New("the database is away")
	}
	return s.memoryState.Refuse(ctx, secret, claim, against, now)
}

// TestARefusedAddLeavesNoRecordStanding: a refused add made no version, so no later read can clear
// its record. The record is cleared though the publication's context has ended or the database
// failed once. Where it cannot be, the error is no uncertainty and names the claim to clear.
func TestARefusedAddLeavesNoRecordStanding(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name     string
		ends     bool
		failures int
		stands   bool
	}{
		{"the publication's context ended with the refusal", true, 0, false},
		{"the database failed once", false, 1, false},
		{"the database stayed away", false, 1000, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fake := emptyDestination(t)
			refuse(fake, "AddSecretVersion", codes.PermissionDenied)
			state := &failingRefusals{memoryState: stateFor(fake), failures: row.failures}
			publish := publisher(t, fake, map[string]*rsa.PrivateKey{versionA: signingKey(t)})
			publish.State = state
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if row.ends {
				publish.Secrets = endingAdds{Versions: publish.Secrets, end: cancel}
			}

			_, err := publish.Publish(ctx, one(googlesessionkeys.Pair{Kid: "a", KeyVersion: versionA}))
			if !errors.Is(err, jwkspublish.ErrPublish) || errors.Is(err, jwkspublish.ErrUncertain) {
				t.Fatalf("Publish = %v; want a failure that is no uncertainty, since the add was refused", err)
			}
			if n := adds(fake); n != 1 {
				t.Fatalf("AddSecretVersion called %d times; want the one the service refused", n)
			}
			held, readErr := state.Publication(t.Context(), destSecret)
			if readErr != nil {
				t.Fatal(readErr)
			}
			if stands := len(held.Intent) > 0; stands != row.stands {
				t.Fatalf("the record is %+v; want it standing %t", held, row.stands)
			}
			if row.stands && !strings.Contains(err.Error(), held.Claim) {
				t.Fatalf("Publish = %v; want it to name the claim %s, which a person must clear", err, held.Claim)
			}
		})
	}
}
