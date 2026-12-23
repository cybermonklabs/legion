package memory_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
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

// If this test fails because it is brittle, delete it.
func TestAWriteNeverExposesAPartialFile(t *testing.T) {
	w, path := openWriter(t, memory.Options{})
	ctx := context.Background()
	var written sync.Map
	done := make(chan struct{})
	var problems []string
	var mu sync.Mutex
	go func() {
		defer close(done)
		for i := range 50 {
			id := fmt.Sprintf("%skey-%02d", prefix, i)
			c := w.PrepareCreate(id, map[string]string{"owner": "shared", "tier": "agent"})
			if _, err := c.Begin(ctx); err != nil {
				mu.Lock()
				problems = append(problems, err.Error())
				mu.Unlock()
				return
			}
			if err := c.Store(ctx, "v"); err != nil {
				mu.Lock()
				problems = append(problems, err.Error())
				mu.Unlock()
				return
			}
			written.Store(id, true)
		}
	}()
	reads := 0
	for {
		select {
		case <-done:
			mu.Lock()
			defer mu.Unlock()
			if len(problems) > 0 {
				t.Fatalf("a write failed: %v", problems)
			}
			if reads == 0 {
				t.Fatal("UNKNOWN: the reader read nothing beside the writes")
			}
			return
		default:
		}
		var before []string
		written.Range(func(k, _ any) bool { before = append(before, k.(string)); return true })
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var f struct {
			Secrets []memory.Secret `json:"secrets"`
		}
		if err := json.Unmarshal(data, &f); err != nil {
			t.Fatalf("a read beside the writes found a partial file (%d bytes): %v", len(data), err)
		}
		names := map[string]bool{}
		for _, s := range f.Secrets {
			names[s.Name] = true
		}
		for _, id := range before {
			if !names[id] {
				t.Fatalf("a read lost %s, which a write finished before it began", id)
			}
		}
		reads++
	}
}

// TestADeleteAnswersTheSharedRecoveryWindow: a memory delete answers the end of its recovery
// window secretstore.RecoveryWindowDays from the delete, the window every store's delete
// schedules, so a local run's `delete` prints the date a deployment's would.
// If this test fails because it is brittle, delete it.
func TestADeleteAnswersTheSharedRecoveryWindow(t *testing.T) {
	t.Parallel()
	w, _ := openWriter(t, memory.Options{})
	ctx := context.Background()
	id := prefix + "deleted-key"
	c := w.PrepareCreate(id, map[string]string{"owner": "ada@example.com", "tier": "agent"})
	if _, err := c.Begin(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.Store(ctx, "v1"); err != nil {
		t.Fatal(err)
	}
	before := time.Now().UTC()
	purge, err := w.Delete(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if lo, hi := before.AddDate(0, 0, secretstore.RecoveryWindowDays), time.Now().UTC().AddDate(0, 0, secretstore.RecoveryWindowDays); purge.Before(lo) || purge.After(hi) {
		t.Fatalf("Delete answered %v; want %d days after the delete, between %v and %v", purge, secretstore.RecoveryWindowDays, lo, hi)
	}
}
