package gcp_test

import (
	"testing"

	"cloud.google.com/go/secretmanager/apiv1/secretmanagerpb"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/gcp/gcptest"
)

func TestProviderSourcesSurviveLoadAndReread(t *testing.T) {
	const prefix = "projects/123456789012/secrets/agent-secrets-"
	const key = "projects/example/locations/global/keyRings/agent-secrets/cryptoKeys/agent-secrets"
	rows := []struct {
		id, name, source, value string
		tags                    map[string]string
	}{
		{
			id:     "projects/123456789012/secrets/agent-secrets-deel-api-key",
			name:   "DEEL_API_KEY",
			source: "projects/123456789012/secrets/agent-secrets-deel-api-key",
			value:  "deel-value",
			tags:   map[string]string{"owner": "ada@example.com", "tier": "agent"},
		},
		{
			id:     "projects/123456789012/secrets/agent-secrets-google-login",
			name:   "GOOGLE_LOGIN",
			source: "mint:google-login:projects/123456789012/secrets/agent-secrets-google-login",
			value:  `{"type":"authorized_user","client_id":"c","client_secret":"s","refresh_token":"r"}`,
			tags:   map[string]string{"owner": "ada@example.com", "tier": "human", "type": "google-login"},
		},
	}
	fake := gcptest.NewFake(map[string]gcptest.Stored{})
	for _, row := range rows {
		fake.Secrets[row.id] = gcptest.Stored{
			Annotations: row.tags, ReplicationKey: key, VersionKey: key,
			State: secretmanagerpb.SecretVersion_ENABLED, Value: []byte(row.value),
		}.Secret(row.id)
	}
	store := gcp.New(gcptest.Start(t, fake), key)
	loader := policy.Loader{Store: store, Configuration: policy.Configuration{Prefix: prefix}}
	ctx := t.Context()
	list, err := store.List(ctx, prefix, secretstore.ReadOptions{})
	if err != nil || len(list) != len(rows) {
		t.Fatalf("List returned %d secrets, %v; want %d secrets", len(list), err, len(rows))
	}
	sources := make(map[string]string, len(list))
	for _, listing := range list {
		sources[listing.ID] = listing.Source
	}
	set, err := loader.Load(ctx)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	for _, row := range rows {
		if got := sources[row.id]; got != row.id {
			t.Errorf("List source of %s = %q, want the original ID", row.id, got)
		}
		if got, ok := set.Secrets[row.name]; !ok || got.Source != row.source {
			t.Errorf("Load did not serve %s from %q", row.name, row.source)
		}
		described, err := store.Describe(ctx, row.id, secretstore.ReadOptions{})
		if err != nil || described.Source != row.id {
			t.Fatalf("Describe source of %s = %q, %v; want the original ID", row.id, described.Source, err)
		}
		lookup, err := loader.LoadOne(ctx, row.name)
		if err != nil || !lookup.Served || lookup.Secret.Source != row.source {
			t.Errorf("LoadOne did not serve %s from %q: %v", row.name, row.source, err)
		}
		if got, err := store.Read(ctx, described.Source, secretstore.ReadOptions{}); err != nil || got != row.value {
			t.Errorf("Read from Describe source of %s did not return its value: %v", row.id, err)
		}
	}
}
