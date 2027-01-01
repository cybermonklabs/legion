package holdnative

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/infra/seed"
)

// Concurrent first writers must publish exactly one complete value; a second open
// must serve that version, not an in-memory copy or the losing writer's value.
func TestKeyFirstVersionIsAtomicAndPersistent(t *testing.T) {
	run := testRun(t)
	ctx := context.Background()
	store, err := run.Keys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const name = "projects/example/secrets/operator-signing"
	if _, _, err := store.Current(ctx, name); !errors.Is(err, seed.ErrNotServed) {
		t.Fatalf("Current before Put: %v", err)
	}
	if holds, err := store.HoldsFirst(ctx, name); err != nil || holds {
		t.Fatalf("HoldsFirst before Put: %v, %v", holds, err)
	}
	type result struct {
		value   []byte
		version string
		err     error
	}
	const writers = 8
	results := make(chan result, writers)
	start := make(chan struct{})
	var wait sync.WaitGroup
	for i := range writers {
		wait.Add(1)
		go func() {
			defer wait.Done()
			value := bytes.Repeat([]byte(fmt.Sprintf("writer-%d/", i)), 8192)
			<-start
			version, err := store.Put(ctx, name, value)
			results <- result{value: value, version: version, err: err}
		}()
	}
	close(start)
	wait.Wait()
	close(results)
	var winner []byte
	for result := range results {
		if result.err == nil {
			if winner != nil || result.version != "1" {
				t.Fatalf("second winner or wrong version %q", result.version)
			}
			winner = result.value
		} else if !errors.Is(result.err, seed.ErrRefused) || result.version != "" {
			t.Fatalf("losing Put: version %q, error %v", result.version, result.err)
		}
	}
	if winner == nil {
		t.Fatal("no first writer published its value")
	}
	reopened, err := run.Keys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	version, current, err := reopened.Current(ctx, name)
	if err != nil || version != "1" || !bytes.Equal(current, winner) {
		t.Fatalf("reopened Current: version %q, length %d, error %v", version, len(current), err)
	}
	if holds, err := reopened.HoldsFirst(ctx, name); err != nil || !holds {
		t.Fatalf("reopened HoldsFirst: %v, %v", holds, err)
	}
	current[0] ^= 1
	_, current, err = reopened.Current(ctx, name)
	if err != nil || !bytes.Equal(current, winner) {
		t.Fatal("Current did not return caller-owned bytes")
	}
	path, err := (fileKeys{dir: filepath.Join(run.Dir(), "keys")}).path(name)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("key permissions: %v, %v", info, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := store.Put(cancelled, "unused", []byte("not-published")); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled Put: %v", err)
	}
	if _, _, err := store.Current(ctx, "unused"); !errors.Is(err, seed.ErrNotServed) {
		t.Fatalf("cancelled Put published a version: %v", err)
	}
}

// A keygen that lost the race to record its half must be refused, and a second open must read the
// record that won.
func TestKeyAnnotationsRefuseAnEtagAnotherWriteFollowed(t *testing.T) {
	run := testRun(t)
	ctx := context.Background()
	store, err := run.Keys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	const name = "projects/example/secrets/operator-signing"
	none, err := store.Annotations(ctx, name)
	if err != nil || len(none.Values) != 0 {
		t.Fatalf("annotations before a write: %v, %v", none.Values, err)
	}
	first := map[string]string{"half": "first"}
	if err := store.SetAnnotations(ctx, name, seed.Annotations{Values: first, ETag: none.ETag}); err != nil {
		t.Fatal(err)
	}
	late := seed.Annotations{Values: map[string]string{"half": "late"}, ETag: none.ETag}
	if err := store.SetAnnotations(ctx, name, late); !errors.Is(err, seed.ErrRefused) {
		t.Fatalf("a write under an etag that another write followed: %v", err)
	}
	reopened, err := run.Keys(ctx)
	if err != nil {
		t.Fatal(err)
	}
	held, err := reopened.Annotations(ctx, name)
	if err != nil || !maps.Equal(held.Values, first) {
		t.Fatalf("reopened annotations: %v, %v", held.Values, err)
	}
	second := map[string]string{"half": "second", "owner": "example"}
	if err := reopened.SetAnnotations(ctx, name, seed.Annotations{Values: second, ETag: held.ETag}); err != nil {
		t.Fatal(err)
	}
	if held, err = store.Annotations(ctx, name); err != nil || !maps.Equal(held.Values, second) {
		t.Fatalf("annotations after the second write: %v, %v", held.Values, err)
	}
	if _, _, err := store.Current(ctx, name); !errors.Is(err, seed.ErrNotServed) {
		t.Fatalf("a record alone reads as a version: %v", err)
	}
}
