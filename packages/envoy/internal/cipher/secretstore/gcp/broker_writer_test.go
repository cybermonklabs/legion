package gcp_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
)

// TestTheBrokersOwnWriterMakesAContainerOnTheAgentSecretsKey: the broker's own writer, over its
// own Secret Manager client, makes a person's container under the agent secrets' prefix with its
// tags as annotations and its value as the first version, encrypted with the agent-secrets key
// every secret the broker serves must carry, and then gives it a new value and a changed tag.
func TestTheBrokersOwnWriterMakesAContainerOnTheAgentSecretsKey(t *testing.T) {
	const (
		prefix = "projects/123456789/secrets/agent-secrets-"
		key    = "projects/123456789/locations/global/keyRings/agent-secrets/cryptoKeys/agent-secrets"
		id     = prefix + "githubtoken_ada"
	)
	fake := gcptest.NewFake(nil)
	writer := gcp.NewBrokerWriterForTest(gcp.New(gcptest.Start(t, fake), key), prefix)
	tags := map[string]string{"owner": "ada@example.com", "tier": "agent", "proxy": "githubtoken"}

	create := writer.PrepareCreate(id, tags)
	if _, err := create.Begin(t.Context()); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if err := create.Store(t.Context(), "token-one"); err != nil {
		t.Fatalf("Store: %v", err)
	}
	fake.Mu.Lock()
	made := fake.Secrets[id]
	fake.Mu.Unlock()
	if made == nil {
		t.Fatalf("the fake holds no %s after the create", id)
	}
	if got := made.Secret.GetReplication().GetAutomatic().GetCustomerManagedEncryption().GetKmsKeyName(); got != key {
		t.Fatalf("the container is encrypted with %q, want the agent-secrets key %q", got, key)
	}
	if got := made.Secret.GetAnnotations(); got["owner"] != "ada@example.com" || got["proxy"] != "githubtoken" || got["tier"] != "agent" {
		t.Fatalf("the container's annotations are %v, want the tags it was made with", got)
	}
	if string(made.Value()) != "token-one" {
		t.Fatalf("the container holds %q, want token-one", made.Value())
	}

	listing, err := writer.Describe(t.Context(), id, secretstore.ReadOptions{IncludeDeleted: true})
	if err != nil || listing.Tags["owner"] != "ada@example.com" {
		t.Fatalf("Describe = %+v, %v; want the container owned by ada@example.com", listing, err)
	}
	held, err := writer.CurrentTags(t.Context(), id)
	if err != nil {
		t.Fatalf("CurrentTags: %v", err)
	}
	if err := writer.SetTags(t.Context(), id, held, map[string]string{"tier": "human"}, secretstore.TagCheck{}); err != nil {
		t.Fatalf("SetTags: %v", err)
	}
	if err := writer.Set(t.Context(), id, "token-two"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	fake.Mu.Lock()
	tier, value := fake.Secrets[id].Secret.GetAnnotations()["tier"], string(fake.Secrets[id].Value())
	fake.Mu.Unlock()
	if tier != "human" || value != "token-two" {
		t.Fatalf("after the update the container is at %q holding %q, want human holding token-two", tier, value)
	}
}
