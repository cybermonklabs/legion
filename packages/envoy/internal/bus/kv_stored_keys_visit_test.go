package bus

import (
	"context"
	"errors"
	"slices"
	"testing"
)

// The visitor must deliver the first page before asking for another, including
// when removals force the same overlap/backtracking used by StoredKeys.
func TestStoredKeysVisitsOnePageBeforeReadingTheNext(t *testing.T) {
	t.Parallel()
	const prefix = "$KV.b."
	store := newPagedStore(t, prefix, 2, "a", "b", "c", "d", "e")
	store.before = map[int]func(*pagedStore){1: func(s *pagedStore) { s.remove("a"); s.remove("b") }}
	var got []string
	err := visitStoredKeys(context.Background(), prefix, 3, store.read, func(key string) error {
		if len(got) == 0 && store.asks != 1 {
			t.Fatalf("first callback followed %d page reads, want exactly the first bounded page", store.asks)
		}
		got = append(got, key)
		return nil
	})
	if err != nil || !slices.Equal(got, []string{"a", "b", "c", "d", "e"}) {
		t.Fatalf("visitor after removing the complete overlap = %v, %v; want every continuously present key once", got, err)
	}
}

func TestStoredKeysStopsBeforeAnotherReadAfterAVisitorFailureOrCancellation(t *testing.T) {
	t.Parallel()
	stopped := errors.New("the visitor stopped")
	for _, cancelInstead := range []bool{false, true} {
		t.Run(map[bool]string{false: "callback failure", true: "cancellation"}[cancelInstead], func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			store := newPagedStore(t, "$KV.b.", 2, "a", "b", "c", "d")
			var got []string
			err := visitStoredKeys(ctx, "$KV.b.", 3, store.read, func(key string) error {
				got = append(got, key)
				if key != "b" {
					return nil
				}
				if cancelInstead {
					cancel()
					return nil
				}
				return stopped
			})
			wantErr := stopped
			if cancelInstead {
				wantErr = context.Canceled
			}
			if !errors.Is(err, wantErr) || store.asks != 1 || !slices.Equal(got, []string{"a", "b"}) {
				t.Fatalf("visitor = %v, %v after %d reads; want [a b], %v, one read", got, err, store.asks, wantErr)
			}
		})
	}
}

func TestStoredKeysVisitorDoesNotReadAnAlreadyCancelledContext(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	store := newPagedStore(t, "$KV.b.", 2, "a", "b", "c")
	err := visitStoredKeys(ctx, "$KV.b.", 0, store.read, func(string) error {
		t.Fatal("a cancelled visitor received a key")
		return nil
	})
	if !errors.Is(err, context.Canceled) || store.asks != 0 {
		t.Fatalf("cancelled visitor = %v after %d reads; want cancellation before any read", err, store.asks)
	}
}
