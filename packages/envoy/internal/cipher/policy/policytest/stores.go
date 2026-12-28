package policytest

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

// ListLag is the five-minute anchor window the policy reread fixtures use.
const ListLag = 5 * time.Minute

// StaleStore can supply an earlier List and earlier Describe answers independently. Nil Listed
// forwards live listings; a non-nil empty slice supplies an empty listing. A Described entry with
// an empty ID answers absent. Held answers every List as the store's last result rather than what
// it lists now (secretstore.HeldLister), as 1Password's budget hold does, whatever it lists.
// Fetched runs on every List; FirstList runs once, when first set, so an overlap test
// supplies a channel gate without a timing-dependent sleep. These knobs are configured before use
// or while a channel gate holds the only reader.
type StaleStore struct {
	secretstore.Store
	Listed    []secretstore.Listing
	Described map[string]secretstore.Listing
	Lag       time.Duration
	Held      bool
	Fetched   func()
	FirstList func()
	ListCount atomic.Int64
	first     sync.Once
}

// Stale retains the current listing under Prefix, including an empty one, and leaves Describe
// and Read live. The policy package's revision tests share it.
func Stale(t testing.TB, store secretstore.Store) *StaleStore {
	t.Helper()
	listed, err := store.List(t.Context(), Prefix, secretstore.ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return &StaleStore{Store: store, Listed: append([]secretstore.Listing{}, listed...), Lag: ListLag}
}

func (s *StaleStore) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	s.ListCount.Add(1)
	listed := s.Listed
	if listed == nil {
		var err error
		listed, err = s.Store.List(ctx, prefix, opts)
		if err != nil {
			return nil, err
		}
	}
	if s.Fetched != nil {
		s.Fetched()
	}
	if s.FirstList != nil {
		s.first.Do(s.FirstList)
	}
	return listed, nil
}
func (s *StaleStore) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	if ls, ok := s.Described[id]; ok {
		if ls.ID == "" {
			return ls, secretstore.ErrNotFound
		}
		return ls, nil
	}
	return s.Store.Describe(ctx, id, opts)
}

// ListHeld is List, answering Held beside it (secretstore.HeldLister).
func (s *StaleStore) ListHeld(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, bool, error) {
	listed, err := s.List(ctx, prefix, opts)
	return listed, s.Held, err
}

func (s *StaleStore) ListLag() time.Duration { return s.Lag }
