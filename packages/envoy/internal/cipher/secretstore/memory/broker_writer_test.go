package memory_test

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

// TestTheBrokersWriterWritesAStoreThatFollowsNoFile: the broker's own writer of a store New made,
// which follows no file, makes a secret with its tags and value, refuses to make one of a name the
// store holds, and changes the tags and value of one it holds, each read back through the store
// as the policy reads it.
func TestTheBrokersWriterWritesAStoreThatFollowsNoFile(t *testing.T) {
	store := memory.New(memory.Secret{Name: "example/agent-secrets/held", Tags: map[string]string{"owner": "shared", "tier": "agent"}, Value: "theirs"})
	writer := memory.NewWriter(store, "example/agent-secrets/")
	const id = "example/agent-secrets/githubtoken_ada"

	create := writer.PrepareCreate(id, map[string]string{"owner": "ada@example.com", "tier": "agent"})
	if _, err := create.Begin(t.Context()); err != nil {
		t.Fatalf("Begin: %v", err)
	}
	if err := create.Store(t.Context(), "token-one"); err != nil {
		t.Fatalf("Store: %v", err)
	}
	if made, ok := store.Get(id); !ok || made.Value != "token-one" || made.Tags["owner"] != "ada@example.com" {
		t.Fatalf("the store holds %+v, %t after the create, want token-one owned by ada@example.com", made, ok)
	}
	if _, err := writer.PrepareCreate("example/agent-secrets/held", nil).Begin(t.Context()); err == nil {
		t.Fatal("a create of a name the store holds began, want it refused")
	}

	held, err := writer.CurrentTags(t.Context(), id)
	if err != nil {
		t.Fatalf("CurrentTags: %v", err)
	}
	if err := writer.SetTags(t.Context(), id, held, map[string]string{"tier": "human"}, secretstore.TagCheck{}); err != nil {
		t.Fatalf("SetTags: %v", err)
	}
	if err := writer.SetTags(t.Context(), id, held, map[string]string{"tier": "agent"}, secretstore.TagCheck{}); !errors.Is(err, secretstore.ErrTagsChanged) {
		t.Fatalf("a tag write against tags read before another write = %v, want ErrTagsChanged", err)
	}
	if err := writer.Set(t.Context(), id, "token-two"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	listing, err := store.Describe(t.Context(), id, secretstore.ReadOptions{})
	if err != nil || listing.Tags["tier"] != "human" {
		t.Fatalf("Describe = %+v, %v; want the container at human tier", listing, err)
	}
	if value, _ := store.Read(t.Context(), listing.Source, secretstore.ReadOptions{}); value != "token-two" {
		t.Fatalf("the store reads %q, want token-two", value)
	}
	if other, _ := store.Get("example/agent-secrets/held"); other.Value != "theirs" {
		t.Fatalf("the other secret holds %q after the writes, want it as it was", other.Value)
	}
}
