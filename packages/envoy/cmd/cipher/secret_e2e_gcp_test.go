package main

import (
	"maps"
	"strings"
	"testing"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/memory"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/settingsfields"
)

func gcpE2EName(t *testing.T, name string) string {
	t.Helper()
	slug, err := policy.NameToSlug(name)
	if err != nil {
		t.Fatal(err)
	}
	return testGCPPrefix + slug
}

func gcpE2EStored(s memory.Secret) gcptest.Stored {
	return gcptest.Stored{
		Annotations: maps.Clone(s.Tags), ReplicationKey: testKMSKeyName, VersionKey: testKMSKeyName,
		State: secretmanagerpb.SecretVersion_ENABLED, Value: []byte(s.Value), NoVersion: s.Value == "",
	}
}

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
