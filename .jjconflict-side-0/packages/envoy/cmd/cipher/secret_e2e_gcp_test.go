package main

import (
	"maps"
	"strings"
	"testing"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/settingsfields"
)

// gcpE2EName is the resource name of the secret a session asks for as name, under the e2e rig's
// prefix: Secret Manager holds each secret by its full name, where the other stores hold a slug.
func gcpE2EName(t *testing.T, name string) string {
	t.Helper()
	slug, err := policy.NameToSlug(name)
	if err != nil {
		t.Fatal(err)
	}
	return testGCPPrefix + slug
}

// gcpE2EStored is s, a secret under policytest.Prefix, as the fake Secret Manager holds it: its
// tags the secret's annotations, its value the one enabled version, both on the deployment's key.
func gcpE2EStored(s memory.Secret) gcptest.Stored {
	return gcptest.Stored{
		Annotations: maps.Clone(s.Tags), ReplicationKey: testKMSKeyName, VersionKey: testKMSKeyName,
		State: secretmanagerpb.SecretVersion_ENABLED, Value: []byte(s.Value), NoVersion: s.Value == "",
	}
}

// gcpE2ERig is an e2e rig whose broker reads the GCP store over a fake Secret Manager, which holds
// the rig's two fixtures under testGCPPrefix, with the CLI's GCP writer dialled to the same fake
// and signed in as rigOperator. Secret Manager restores a secret it holds for its recovery window,
// so every form runs as it does on AWS and the memory file.
//
// The broker has a client of the fake of its own, and the CLI another: the two are two processes
// against one Secret Manager, and each dials the fake the test serves.
func gcpE2ERig(t *testing.T, options ...ciphertest.Option) (*ciphertest.Rig, e2eStore, *testStores) {
	t.Helper()
	fake := gcptest.NewFakeSecretManager()
	put := func(s memory.Secret) {
		name := testGCPPrefix + strings.TrimPrefix(s.Name, policytest.Prefix)
		fake.Mu.Lock()
		defer fake.Mu.Unlock()
		fake.Secrets[name] = gcpE2EStored(s).Secret(name)
	}
	for _, s := range e2eFixtures() {
		put(s)
	}
	fields := settingsfields.Of(gcp.SettingsFields{GCPProject: testGCPProject, KMSKeyName: testKMSKeyName})
	store := gcp.New(gcptest.Start(t, fake), testKMSKeyName)
	rig := ciphertest.NewRig(t, append(options, ciphertest.WithSecretStore(gcp.Name, store, fields),
		ciphertest.WithSecretsPrefix(testGCPPrefix))...)
	stores := newTestStores(t)
	gcptest.UseFake(t, &stores.gcp, fake)
	gcptest.UseIdentity(t, &stores.gcp, "authorized_user", rigOperator)
	held := func(name string) (*gcptest.FakeSecret, bool) {
		fake.Mu.Lock()
		defer fake.Mu.Unlock()
		secret, ok := fake.Secrets[gcpE2EName(t, name)]
		return secret, ok
	}
	return rig, e2eStore{
		put: put,
		remove: func(name string) {
			fake.Mu.Lock()
			defer fake.Mu.Unlock()
			delete(fake.Secrets, gcpE2EName(t, name))
		},
		listed: func(name string) bool { _, ok := held(name); return ok },
		value: func(name string) string {
			secret, ok := held(name)
			if !ok {
				t.Fatalf("the fake Secret Manager holds no secret of %s", name)
			}
			fake.Mu.Lock()
			defer fake.Mu.Unlock()
			if len(secret.Payloads) == 0 {
				t.Fatalf("the fake Secret Manager holds %s with no version", name)
			}
			return string(secret.Payloads[len(secret.Payloads)-1])
		},
		restores: true,
	}, stores
}
