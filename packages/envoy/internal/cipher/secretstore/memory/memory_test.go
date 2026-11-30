package memory_test

import (
	"context"
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
)

const prefix = "example/agent-secrets/"

func TestGetAnswersWhatPutHeld(t *testing.T) {
	store := memory.New(memory.Secret{Name: prefix + "deel-api-key", Tags: map[string]string{"owner": "shared", "tier": "agent"}, Value: "v"})
	got, ok := store.Get(prefix + "deel-api-key")
	if !ok || got.Value != "v" || got.Tags["owner"] != "shared" {
		t.Fatalf("Get = %+v, %t; want the secret Put held", got, ok)
	}
	got.Tags["owner"] = "changed"
	if again, _ := store.Get(prefix + "deel-api-key"); again.Tags["owner"] != "shared" {
		t.Fatalf("changing Get's tags changed the store's: %+v", again)
	}
	if _, ok := store.Get(prefix + "no-such-key"); ok {
		t.Fatal("Get of a name the store does not hold answered a secret")
	}
}

func TestFailNextFailsOneCall(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	store := memory.New(memory.Secret{Name: prefix + "deel-api-key", Tags: map[string]string{"owner": "shared", "tier": "agent"}, Value: "v"})
	for _, call := range []string{"list", "describe", "read"} {
		store.FailNext(call, boom)
	}
	do := map[string]func() error{
		"list": func() error { _, err := store.List(ctx, prefix, secretstore.ReadOptions{}); return err },
		"describe": func() error {
			_, err := store.Describe(ctx, prefix+"deel-api-key", secretstore.ReadOptions{})
			return err
		},
		"read": func() error {
			_, err := store.Read(ctx, memory.Source(prefix+"deel-api-key"), secretstore.ReadOptions{})
			return err
		},
	}
	for call, f := range do {
		if err := f(); !errors.Is(err, boom) {
			t.Errorf("the first %s after FailNext = %v, want boom", call, err)
		}
		if err := f(); err != nil {
			t.Errorf("the second %s after FailNext = %v, want it answered", call, err)
		}
	}
}

func TestFailHoldsUntilCleared(t *testing.T) {
	ctx := context.Background()
	boom := errors.New("boom")
	source := memory.Source(prefix + "deel-api-key")
	store := memory.New(memory.Secret{Name: prefix + "deel-api-key", Tags: map[string]string{"owner": "shared", "tier": "agent"}, Value: "v"})
	store.Fail("read", boom)
	for range 3 {
		if _, err := store.Read(ctx, source, secretstore.ReadOptions{}); !errors.Is(err, boom) {
			t.Fatalf("Read under Fail = %v, want boom", err)
		}
	}
	store.Fail("read", nil)
	if value, err := store.Read(ctx, source, secretstore.ReadOptions{}); err != nil || value != "v" {
		t.Fatalf("Read after Fail(read, nil) = %q, %v; want the value", value, err)
	}
	if got := store.Calls("read"); got != 4 {
		t.Fatalf("Calls(read) = %d, want 4: three refused and one answered", got)
	}
	if got := store.Calls(""); got != 4 {
		t.Fatalf("Calls(\"\") = %d, want every call, 4", got)
	}
}
