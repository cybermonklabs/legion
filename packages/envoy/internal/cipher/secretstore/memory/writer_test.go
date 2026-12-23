package memory_test

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openWriter(t *testing.T, opts memory.Options) (*memory.Writer, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "memory-secrets.json")
	writeFile(t, path, `{"secrets": []}`)
	w, err := memory.Backend{}.OpenWriter(context.Background(), secretstore.Settings{
		Store: memory.Name, Prefix: prefix, Fields: map[string]string{"memory_secrets_file": path},
	}, secretstore.WriterOptions{Stores: []secretstore.StoreOptions{opts}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = w.Close() })
	return w.(*memory.Writer), path
}

func TestAWriteNeverExposesAPartialFile(t *testing.T) {
	replaced, release := make(chan struct{}), make(chan struct{})
	w, path := openWriter(t, memory.Options{AfterReplace: func() {
		close(replaced)
		<-release
	}})
	const initial = `{"secrets":[{"name":"example/agent-secrets/changed","value":"old"},{"name":"example/agent-secrets/kept","value":"kept"}]}`
	writeFile(t, path, initial)
	old, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer old.Close()

	done := make(chan error, 1)
	go func() { done <- w.Set(t.Context(), prefix+"changed", "new") }()
	func() {
		defer close(release)
		testwait.Receive(t, "the new file to replace the old one", replaced)
		data, err := io.ReadAll(old)
		if err != nil {
			t.Fatal(err)
		}
		if string(data) != initial {
			t.Error("an open reader of the old file did not keep its original complete contents")
		}
		fresh, err := memory.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range []struct{ name, want string }{{"changed", "new"}, {"kept", "kept"}} {
			if got, ok := fresh.Get(prefix + key.name); !ok || got.Value != key.want {
				t.Errorf("a new reader did not get the complete value for %s", key.name)
			}
		}
	}()
	if err := testwait.Receive(t, "the writer to report its result", done); err != nil {
		t.Fatal(err)
	}
}

// A memory delete reports the end of the 30-day recovery window.
func TestADeleteAnswersTheSharedRecoveryWindow(t *testing.T) {
	t.Parallel()
	w, path := openWriter(t, memory.Options{})
	ctx := context.Background()
	id := prefix + "deleted-key"
	c := w.PrepareCreate(id, map[string]string{"owner": "ada@example.com", "tier": "agent"})
	if _, err := c.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Store(ctx, "v1"); err != nil {
		t.Fatal(err)
	}
	purge, err := w.Delete(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	fresh, err := memory.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	deleted, ok := fresh.Get(id)
	if !ok || deleted.DeletedAt == nil || deleted.DeletedAt.IsZero() {
		t.Fatal("the file did not record the deletion")
	}
	if want := deleted.DeletedAt.AddDate(0, 0, 30); !purge.Equal(want) {
		t.Errorf("Delete returned %v; want %v (30 days after stored deletion)", purge, want)
	}
}
