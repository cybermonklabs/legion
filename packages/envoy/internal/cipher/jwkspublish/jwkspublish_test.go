package jwkspublish_test

import (
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"

	"github.com/sjawhar/envoy/internal/cipher/jwkspublish"
	"github.com/sjawhar/envoy/internal/cipher/kmssign/kmssigntest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
)

const (
	secretName = "github.session"
	versionOne = "projects/acme/locations/us-central1/keyRings/sessions/cryptoKeys/legion/cryptoKeyVersions/1"
	versionTwo = "projects/acme/locations/us-central1/keyRings/sessions/cryptoKeys/legion/cryptoKeyVersions/2"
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

func binding(version, kid string) jwkspublish.Binding {
	return jwkspublish.Binding{Name: secretName, KeyVersion: version, Kid: kid, Secret: destSecret}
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

func latest(t *testing.T, fake *gcptest.FakeSecretManager) jwkspublish.Document {
	t.Helper()
	stored := versions(fake)
	if len(stored) == 0 {
		t.Fatal("the destination secret holds no version")
	}
	var document jwkspublish.Document
	if err := json.Unmarshal(stored[len(stored)-1], &document); err != nil {
		t.Fatalf("the stored document is no JSON: %v", err)
	}
	return document
}

// TestAFirstStartPublishesTheBoundKeyOnce: a start whose destination holds no version adds one,
// holding the bound key version, the key id, and that key version's own public key.
func TestAFirstStartPublishesTheBoundKeyOnce(t *testing.T) {
	t.Parallel()
	key := signingKey(t)
	fake := emptyDestination(t)
	publish := publisher(t, fake, map[string]*rsa.PrivateKey{versionOne: key})

	outcome, err := publish.Publish(t.Context(), binding(versionOne, "k1"))
	if err != nil || outcome != jwkspublish.Added {
		t.Fatalf("Publish = %v, %v; want one version added", outcome, err)
	}
	if n := adds(fake); n != 1 {
		t.Fatalf("AddSecretVersion called %d times; want once", n)
	}
	document := latest(t, fake)
	if document.KeyVersion != versionOne || document.Kid != "k1" {
		t.Fatalf("document names %q and %q; want %q and k1", document.KeyVersion, document.Kid, versionOne)
	}
	if len(document.JWKS.Keys) != 1 {
		t.Fatalf("%d keys in the set; want the bound key alone", len(document.JWKS.Keys))
	}
	jwk := document.JWKS.Keys[0]
	if jwk.Kty != "RSA" || jwk.Use != "sig" || jwk.Alg != "RS256" || jwk.Kid != "k1" {
		t.Fatalf("key %+v; want an RS256 RSA signing key under k1", jwk)
	}
	modulus, exponent := publicKey(t, jwk)
	if modulus.Cmp(key.N) != 0 || exponent != key.E {
		t.Fatalf("the published key is not the key version's own: %d bits, exponent %d", modulus.BitLen(), exponent)
	}
}

// TestARestartWithTheSameKeyPublishesNothing: a restart reads back what it published and adds no
// second version of the same document. The control is the same restart publishing a document that
// differs, which rules out a Publish that can only answer unchanged.
func TestARestartWithTheSameKeyPublishesNothing(t *testing.T) {
	t.Parallel()
	key := signingKey(t)
	fake := emptyDestination(t)
	keys := map[string]*rsa.PrivateKey{versionOne: key}

	if outcome, err := publisher(t, fake, keys).Publish(t.Context(), binding(versionOne, "k1")); err != nil || outcome != jwkspublish.Added {
		t.Fatalf("the first start's Publish = %v, %v; want one version added", outcome, err)
	}
	restart := publisher(t, fake, keys)
	outcome, err := restart.Publish(t.Context(), binding(versionOne, "k1"))
	if err != nil || outcome != jwkspublish.Unchanged {
		t.Fatalf("the restart's Publish = %v, %v; want unchanged", outcome, err)
	}
	if n := adds(fake); n != 1 {
		t.Fatalf("AddSecretVersion called %d times across both starts; want once", n)
	}

	if outcome, err := restart.Publish(t.Context(), binding(versionOne, "k2")); err != nil || outcome != jwkspublish.Added {
		t.Fatalf("the control's Publish = %v, %v; want a changed key id added", outcome, err)
	}
}

// TestAKeyVersionChangePublishesOnce: a start bound to another key version adds one version, which
// names it.
func TestAKeyVersionChangePublishesOnce(t *testing.T) {
	t.Parallel()
	keys := map[string]*rsa.PrivateKey{versionOne: signingKey(t), versionTwo: signingKey(t)}
	fake := emptyDestination(t)

	if _, err := publisher(t, fake, keys).Publish(t.Context(), binding(versionOne, "k1")); err != nil {
		t.Fatalf("the first start's Publish: %v", err)
	}
	outcome, err := publisher(t, fake, keys).Publish(t.Context(), binding(versionTwo, "k2"))
	if err != nil || outcome != jwkspublish.Added {
		t.Fatalf("the rotated start's Publish = %v, %v; want one version added", outcome, err)
	}
	if n := adds(fake); n != 2 {
		t.Fatalf("AddSecretVersion called %d times; want once for each key version", n)
	}
	document := latest(t, fake)
	modulus, _ := publicKey(t, document.JWKS.Keys[0])
	if document.KeyVersion != versionTwo || modulus.Cmp(keys[versionTwo].N) != 0 {
		t.Fatalf("document names %q and another key; want %q and its own key", document.KeyVersion, versionTwo)
	}
}

// TestAChangedPublicKeyAtTheSameVersionPublishesOnce: the key version's name alone does not decide
// what is published, so a key version whose public key differs from the published one is published
// again.
func TestAChangedPublicKeyAtTheSameVersionPublishesOnce(t *testing.T) {
	t.Parallel()
	first, second := signingKey(t), signingKey(t)
	fake := emptyDestination(t)

	if _, err := publisher(t, fake, map[string]*rsa.PrivateKey{versionOne: first}).Publish(t.Context(), binding(versionOne, "k1")); err != nil {
		t.Fatalf("the first start's Publish: %v", err)
	}
	outcome, err := publisher(t, fake, map[string]*rsa.PrivateKey{versionOne: second}).Publish(t.Context(), binding(versionOne, "k1"))
	if err != nil || outcome != jwkspublish.Added {
		t.Fatalf("Publish = %v, %v; want the changed public key added", outcome, err)
	}
	modulus, _ := publicKey(t, latest(t, fake).JWKS.Keys[0])
	if modulus.Cmp(second.N) != 0 {
		t.Fatalf("the newest document holds another key; want the key version's current one")
	}
}

// TestAFailedAddLeavesThePreviousDocument: an add Secret Manager refuses fails the publication and
// leaves the newest version as it was. The control is the same publication once the refusal is
// lifted, which rules out a binding that could never publish.
func TestAFailedAddLeavesThePreviousDocument(t *testing.T) {
	t.Parallel()
	keys := map[string]*rsa.PrivateKey{versionOne: signingKey(t), versionTwo: signingKey(t)}
	fake := emptyDestination(t)

	if _, err := publisher(t, fake, keys).Publish(t.Context(), binding(versionOne, "k1")); err != nil {
		t.Fatalf("the first start's Publish: %v", err)
	}
	before := latest(t, fake)

	refuse(fake, "AddSecretVersion", codes.PermissionDenied)
	rotated := publisher(t, fake, keys)
	outcome, err := rotated.Publish(t.Context(), binding(versionTwo, "k2"))
	if outcome != jwkspublish.Unchanged || !errors.Is(err, jwkspublish.ErrPublish) {
		t.Fatalf("Publish = %v, %v; want no change and ErrPublish", outcome, err)
	}
	if !strings.Contains(err.Error(), secretName) || !strings.Contains(err.Error(), "PermissionDenied") {
		t.Fatalf("error %q; want it to name the secret and what Secret Manager answered", err)
	}
	if after := latest(t, fake); after.KeyVersion != before.KeyVersion || after.Kid != before.Kid {
		t.Fatalf("the newest document names %q and %q; want %q and %q left in place", after.KeyVersion, after.Kid, before.KeyVersion, before.Kid)
	}
	if stored := versions(fake); len(stored) != 1 {
		t.Fatalf("the destination holds %d versions; want the one the failed add did not replace", len(stored))
	}

	refuse(fake, "AddSecretVersion", codes.OK)
	if outcome, err := rotated.Publish(t.Context(), binding(versionTwo, "k2")); err != nil || outcome != jwkspublish.Added {
		t.Fatalf("the control's Publish = %v, %v; want it added once the refusal is lifted", outcome, err)
	}
}

// TestAFailedReadBackAddsNothing: a publication that cannot read the newest version adds none,
// since adding one without that read would add a version at every start.
func TestAFailedReadBackAddsNothing(t *testing.T) {
	t.Parallel()
	keys := map[string]*rsa.PrivateKey{versionOne: signingKey(t)}
	fake := emptyDestination(t)

	if _, err := publisher(t, fake, keys).Publish(t.Context(), binding(versionOne, "k1")); err != nil {
		t.Fatalf("the first start's Publish: %v", err)
	}
	refuse(fake, "AccessSecretVersion", codes.Unavailable)
	outcome, err := publisher(t, fake, keys).Publish(t.Context(), binding(versionOne, "k1"))
	if outcome != jwkspublish.Unchanged || !errors.Is(err, jwkspublish.ErrPublish) {
		t.Fatalf("Publish = %v, %v; want no change and ErrPublish", outcome, err)
	}
	if n := adds(fake); n != 1 {
		t.Fatalf("AddSecretVersion called %d times; want the first start's alone", n)
	}
}

// TestAKeyCloudKMSWillNotGiveAddsNothing: a public key Cloud KMS refuses writes no document at
// all, rather than one with no key in it.
func TestAKeyCloudKMSWillNotGiveAddsNothing(t *testing.T) {
	t.Parallel()
	fake := emptyDestination(t)
	kms := kmssigntest.Start(t)
	kms.RefusePublicKey(codes.PermissionDenied)
	publish := jwkspublish.Publisher{Keys: kms.Client(), Secrets: gcptest.Start(t, fake)}

	outcome, err := publish.Publish(t.Context(), binding(versionOne, "k1"))
	if outcome != jwkspublish.Unchanged || !errors.Is(err, jwkspublish.ErrPublish) {
		t.Fatalf("Publish = %v, %v; want no change and ErrPublish", outcome, err)
	}
	if n := adds(fake); n != 0 {
		t.Fatalf("AddSecretVersion called %d times; want none", n)
	}
}

func refuse(fake *gcptest.FakeSecretManager, method string, code codes.Code) {
	fake.Mu.Lock()
	defer fake.Mu.Unlock()
	if fake.RefuseMethods == nil {
		fake.RefuseMethods = map[string]codes.Code{}
	}
	fake.RefuseMethods[method] = code
}

func publicKey(t *testing.T, jwk jwkspublish.JWK) (*big.Int, int) {
	t.Helper()
	modulus, err := base64.RawURLEncoding.DecodeString(jwk.N)
	if err != nil {
		t.Fatalf("the key's modulus is no base64url: %v", err)
	}
	exponent, err := base64.RawURLEncoding.DecodeString(jwk.E)
	if err != nil {
		t.Fatalf("the key's exponent is no base64url: %v", err)
	}
	return new(big.Int).SetBytes(modulus), int(new(big.Int).SetBytes(exponent).Int64())
}
