package memory_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/testwait"
)

func openCreateWriter(t *testing.T, opts memory.Options) (*memory.Writer, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "secrets.json")
	if err := os.WriteFile(path, []byte(`{"secrets": []}`), 0o600); err != nil {
		t.Fatal(err)
	}
	w, err := memory.Backend{}.OpenWriter(context.Background(), secretstore.Settings{
		Store: memory.Name, Prefix: "test/", Fields: map[string]string{"memory_secrets_file": path},
	}, secretstore.WriterOptions{Stores: []secretstore.StoreOptions{opts}})
	if err != nil {
		t.Fatal(err)
	}
	return w.(*memory.Writer), path
}

// An interrupted caller can identify the secret while its create has written the
// file but has not answered. A create that has finished successfully is settled.
func TestUnsettledNamesTheSecretWhileTheCreateIsInFlight(t *testing.T) {
	t.Parallel()
	applied, release := make(chan struct{}), make(chan struct{})
	w, path := openCreateWriter(t, memory.Options{Applied: func(call string) {
		if call == "create" {
			close(applied)
			<-release
		}
	}})
	c := w.PrepareCreate("test/in-flight", nil)
	if got := c.Unsettled(); got != "" {
		t.Fatalf("before Store, Unsettled = %q, want nothing", got)
	}
	done := make(chan error, 1)
	go func() { done <- c.Store(t.Context(), "in-flight-value") }()
	func() {
		defer close(release)
		testwait.Receive(t, "the create to replace the file", applied)
		store, err := memory.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok := store.Get("test/in-flight"); !ok || got.Value != "in-flight-value" {
			t.Fatal("the file did not hold the created secret before the create answered")
		}
		if got := c.Unsettled(); !strings.Contains(got, "IN_FLIGHT") {
			t.Errorf("Unsettled = %q; want the in-flight secret's name", got)
		}
	}()
	if err := testwait.Receive(t, "the create to finish", done); err != nil {
		t.Fatal(err)
	}
	if got := c.Unsettled(); got != "" {
		t.Errorf("after Store answered success, Unsettled = %q, want nothing", got)
	}
}

// A caller can read unsettled state concurrently with a create. If the create
// answer is lost after the file is written, that state still names the secret.
func TestUnsettledReadsAsStoreRuns(t *testing.T) {
	t.Parallel()
	applied, release := make(chan struct{}), make(chan struct{})
	w, _ := openCreateWriter(t, memory.Options{Applied: func(string) {
		close(applied)
		<-release
	}})
	w.LoseNext("create")
	c := w.PrepareCreate("test/race", nil)
	start, read := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		<-start
		_ = c.Unsettled()
		close(read)
	}()
	go func() {
		<-start
		done <- c.Store(t.Context(), "race-value")
	}()
	close(start)
	func() {
		defer close(release)
		testwait.Receive(t, "the concurrent caller to read unsettled state", read)
		testwait.Receive(t, "the create to write the file", applied)
	}()
	var failure secretstore.Failure
	if err := testwait.Receive(t, "the create with a lost answer to return", done); !errors.As(err, &failure) || failure.Call != "create" {
		t.Fatalf("Store = %v; want the planted create failure", err)
	}
	if got := c.Unsettled(); !strings.Contains(got, "RACE") {
		t.Errorf("Unsettled = %q after a lost answer; want the secret's name", got)
	}
}
