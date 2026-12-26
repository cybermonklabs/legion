package jwkspublish_test

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"

	"github.com/sjawhar/envoy/internal/cipher/jwkspublish"
	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
)

const (
	secretName = "github.session"
	versionA   = "projects/acme/locations/us-central1/keyRings/sessions/cryptoKeys/verifier/cryptoKeyVersions/1"
	versionB   = "projects/acme/locations/us-central1/keyRings/sessions/cryptoKeys/verifier/cryptoKeyVersions/2"
	destSecret = "projects/000000000000/secrets/example-key-set"
)

// publisher is a Publisher on a fresh fake Cloud KMS holding versions, and on fake, which stands
// in for Secret Manager. One per start: a restart is a second publisher on the same fake.
func publisher(t *testing.T, fake *gcptest.FakeSecretManager, versions map[string]*rsa.PrivateKey) jwkspublish.Publisher {
	t.Helper()
	kms := kmssigntest.Start(t)
	for version, key := range versions {
		kms.AddVersion(version, key)
	}
	return jwkspublish.Publisher{Keys: kms.Client(), Secrets: gcptest.Start(t, fake)}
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

func one(pairs ...jwkspublish.Pair) jwkspublish.Publication {
	return jwkspublish.Publication{Name: secretName, Secret: destSecret, Pairs: pairs}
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
		jwkspublish.Pair{Kid: "a", KeyVersion: versionA},
		jwkspublish.Pair{Kid: "b", KeyVersion: versionB},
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
		if receipt.Keys[i].Thumbprint != entry.JWK.Thumbprint() || receipt.Keys[i].Thumbprint == "" {
			t.Fatalf("receipt key %d has thumbprint %q; want the stored key's own", i, receipt.Keys[i].Thumbprint)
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
	first := one(jwkspublish.Pair{Kid: "a", KeyVersion: versionA})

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

	rotating := one(jwkspublish.Pair{Kid: "a", KeyVersion: versionA}, jwkspublish.Pair{Kid: "b", KeyVersion: versionB})
	if receipt, err := restart.Publish(t.Context(), rotating); err != nil || receipt.Outcome != jwkspublish.Added || receipt.Number != "2" {
		t.Fatalf("the control's Publish = %v, %v at version %q; want the added key published", receipt.Outcome, err, receipt.Number)
	}
}

// TestAStaleLatestNeverDecidesTheReportedVersion: Secret Manager may answer the latest alias with
// an older version, so the receipt names a version read by its number, which is consistent.
func TestAStaleLatestNeverDecidesTheReportedVersion(t *testing.T) {
	t.Parallel()
	keyA, keyB := signingKey(t), signingKey(t)
	keys := map[string]*rsa.PrivateKey{versionA: keyA, versionB: keyB}
	fake := emptyDestination(t)
	publish := publisher(t, fake, keys)

	if _, err := publish.Publish(t.Context(), one(jwkspublish.Pair{Kid: "a", KeyVersion: versionA})); err != nil {
		t.Fatalf("the first publication: %v", err)
	}
	both := one(jwkspublish.Pair{Kid: "a", KeyVersion: versionA}, jwkspublish.Pair{Kid: "b", KeyVersion: versionB})
	receipt, err := publish.Publish(t.Context(), both)
	if err != nil || receipt.Number != "2" {
		t.Fatalf("the rotation's Publish = %v at %q; want version 2", err, receipt.Number)
	}

	fake.Mu.Lock()
	fake.StaleLatest = 1
	fake.Mu.Unlock()
	stale, err := publish.Publish(t.Context(), both)
	if err != nil {
		t.Fatalf("a publication whose alias reads stale: %v", err)
	}
	if stale.Number != "3" {
		t.Fatalf("the receipt names version %q; want the version it added and read by number", stale.Number)
	}
	if got := document(t, versions(fake)[2]); len(got.Keys) != 2 {
		t.Fatalf("version 3 holds %d keys; want both", len(got.Keys))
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
	receipt, err := publish.Publish(t.Context(), one(jwkspublish.Pair{Kid: "a", KeyVersion: versionA}))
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
	receipt, err := publish.Publish(t.Context(), one(jwkspublish.Pair{Kid: "a", KeyVersion: versionA}))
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
	receipt, err := publish.Publish(t.Context(), one(jwkspublish.Pair{Kid: "a", KeyVersion: versionA}))
	if !errors.Is(err, jwkspublish.ErrPublish) || receipt.Number != "" {
		t.Fatalf("Publish = %v, %v; want ErrPublish and no receipt", receipt.Number, err)
	}
	if !strings.Contains(err.Error(), "read") {
		t.Fatalf("error %q; want it to say the readback failed", err)
	}
}

// TestAKeyCloudKMSWillNotGiveWritesNothing: a key the deployment named that Cloud KMS refuses
// publishes no document at all, rather than one missing a key a verifier needs.
func TestAKeyCloudKMSWillNotGiveWritesNothing(t *testing.T) {
	t.Parallel()
	fake := emptyDestination(t)
	kms := kmssigntest.Start(t)
	kms.AddVersion(versionA, signingKey(t))
	publish := jwkspublish.Publisher{Keys: kms.Client(), Secrets: gcptest.Start(t, fake)}

	receipt, err := publish.Publish(t.Context(), one(
		jwkspublish.Pair{Kid: "a", KeyVersion: versionA},
		jwkspublish.Pair{Kid: "b", KeyVersion: versionB},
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
		{"no key", jwkspublish.Publication{Name: secretName, Secret: destSecret}},
		{"no destination", jwkspublish.Publication{Name: secretName, Pairs: []jwkspublish.Pair{{Kid: "a", KeyVersion: versionA}}}},
		{"no key id", one(jwkspublish.Pair{KeyVersion: versionA})},
		{"no key version", one(jwkspublish.Pair{Kid: "a"})},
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

// TestTheFixturesHoldThePublishedShape: the checked-in fixtures are what the publisher writes, so
// a reader coding against them codes against this broker, and a change to the shape fails here.
func TestTheFixturesHoldThePublishedShape(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"one-key.json", "two-key.json"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			raw, err := os.ReadFile("testdata/" + name)
			if err != nil {
				t.Fatal(err)
			}
			parsed := document(t, raw)
			want := map[string]int{"one-key.json": 1, "two-key.json": 2}[name]
			if len(parsed.Keys) != want {
				t.Fatalf("%s holds %d keys; want %d", name, len(parsed.Keys), want)
			}
			again, err := json.Marshal(parsed)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(again, raw) {
				t.Fatalf("%s is not what this package encodes; regenerate it", name)
			}
			for _, entry := range parsed.Keys {
				if entry.JWK.Thumbprint() == "" || entry.JWK.Kid == "" || entry.KeyVersion == "" {
					t.Fatalf("%s holds an entry with no key id, version or thumbprint: %+v", name, entry)
				}
			}
		})
	}
}
