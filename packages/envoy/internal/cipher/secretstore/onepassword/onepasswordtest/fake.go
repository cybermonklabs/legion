package onepasswordtest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore/onepassword"
)

const (
	CallList    = "list"
	CallGet     = "get"
	CallCreate  = "create"
	CallPut     = "put"
	CallArchive = "archive"
)

type Fake struct {
	Cost       map[string]int
	Now        func() time.Time
	TakesStale bool

	mu       sync.Mutex
	items    map[string]onepassword.Item
	made     int
	calls    map[string]int
	requests int
	denyAll  string
}

func (f *Fake) Hold(item onepassword.Item) onepassword.Item {
	f.mu.Lock()
	defer f.mu.Unlock()
	if item.State == "" {
		item.State = onepassword.StateActive
	}
	return f.hold(item)
}

func (f *Fake) Remove(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.items, id)
}

func (f *Fake) Item(id string) (onepassword.Item, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	item, ok := f.items[id]
	return clone(item), ok
}

func (f *Fake) Items() []onepassword.Item {
	f.mu.Lock()
	defer f.mu.Unlock()
	items := make([]onepassword.Item, 0, len(f.items))
	for _, id := range slices.Sorted(maps.Keys(f.items)) {
		items = append(items, clone(f.items[id]))
	}
	return items
}

func (f *Fake) Calls() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.calls)
}

func (f *Fake) Requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

func (f *Fake) DenyAll(message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.denyAll = message
}

func (f *Fake) List(ctx context.Context) ([]onepassword.Overview, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin(ctx, CallList); err != nil {
		return nil, err
	}
	overviews := make([]onepassword.Overview, 0, len(f.items))
	for _, id := range slices.Sorted(maps.Keys(f.items)) {
		item := f.items[id]
		overviews = append(overviews, onepassword.Overview{ID: item.ID, Title: item.Title, State: item.State, UpdatedAt: item.UpdatedAt})
	}
	return overviews, nil
}

func (f *Fake) Get(ctx context.Context, ids ...string) ([]onepassword.Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin(ctx, CallGet); err != nil {
		return nil, err
	}
	items := make([]onepassword.Item, 0, len(ids))
	for _, id := range ids {
		item, ok := f.items[id]
		if !ok {
			return nil, fmt.Errorf("the fake vault holds no item %s: %w", id, secretstore.ErrNotFound)
		}
		if item.State == onepassword.StateArchived {
			return nil, fmt.Errorf("the fake vault holds item %s in its Archive, which a read refuses: %w", id, secretstore.ErrNotFound)
		}
		item = clone(item)
		item.State = ""
		items = append(items, item)
	}
	return items, nil
}

func (f *Fake) Create(ctx context.Context, item onepassword.Item) (onepassword.Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin(ctx, CallCreate); err != nil {
		return onepassword.Item{}, err
	}
	item.ID, item.State, item.Version = "", onepassword.StateActive, 0
	return f.hold(item), nil
}

func (f *Fake) Put(ctx context.Context, item onepassword.Item) (onepassword.Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if item.CreatedAt.IsZero() {
		return onepassword.Item{}, fmt.Errorf("the fake vault was given item %s with no reading of it: %w", item.ID, onepassword.ErrUnreadPut)
	}
	if err := f.begin(ctx, CallPut); err != nil {
		return onepassword.Item{}, err
	}
	held, ok := f.items[item.ID]
	if !ok {
		return onepassword.Item{}, fmt.Errorf("the fake vault holds no item %s: %w", item.ID, secretstore.ErrNotFound)
	}
	if err := f.stale(item, held); err != nil {
		return onepassword.Item{}, err
	}
	held.Title, held.Credential, held.Cipher = item.Title, item.Credential, item.Cipher
	return f.hold(held), nil
}

func (f *Fake) PutTags(ctx context.Context, item onepassword.Item, set map[string]string, removed []string) (onepassword.Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin(ctx, CallPut); err != nil {
		return onepassword.Item{}, err
	}
	held, ok := f.items[item.ID]
	if !ok {
		return onepassword.Item{}, fmt.Errorf("the fake vault holds no item %s: %w", item.ID, secretstore.ErrNotFound)
	}
	if err := f.stale(item, held); err != nil {
		return onepassword.Item{}, err
	}
	held.Cipher = maps.Clone(held.Cipher)
	if held.Cipher == nil {
		held.Cipher = map[string]string{}
	}
	maps.Copy(held.Cipher, set)
	for _, key := range removed {
		delete(held.Cipher, key)
	}
	return f.hold(held), nil
}

func (f *Fake) stale(item, held onepassword.Item) error {
	if f.TakesStale || item.Version >= held.Version {
		return nil
	}
	return fmt.Errorf("the fake vault holds item %s at Version %d, past the %d this write was read at: %w", item.ID, held.Version, item.Version, onepassword.ErrStale)
}

func (f *Fake) Archive(ctx context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin(ctx, CallArchive); err != nil {
		return err
	}
	held, ok := f.items[id]
	if !ok {
		return fmt.Errorf("the fake vault holds no item %s: %w", id, secretstore.ErrNotFound)
	}
	held.State = onepassword.StateArchived
	f.items[id] = held
	return nil
}

func (f *Fake) begin(ctx context.Context, call string) error {
	if f.calls == nil {
		f.calls = map[string]int{}
	}
	f.calls[call]++
	cost, ok := f.Cost[call]
	if !ok {
		cost = 1
	}
	f.requests += cost
	if f.denyAll != "" {
		return fmt.Errorf("%w: %s", onepassword.ErrDenied, f.denyAll)
	}
	return ctx.Err()
}

func (f *Fake) hold(item onepassword.Item) onepassword.Item {
	if f.items == nil {
		f.items = map[string]onepassword.Item{}
	}
	if held, ok := f.items[item.ID]; ok && item.ID != "" {
		item.CreatedAt, item.Version, item.UpdatedAt = held.CreatedAt, held.Version+1, f.next(held.UpdatedAt)
	} else {
		if item.ID == "" {
			f.made++
			item.ID = fmt.Sprintf("fakeitem%018d", f.made)
		}
		item.UpdatedAt = f.next(time.Time{})
		item.CreatedAt, item.Version = item.UpdatedAt, 1
	}
	f.items[item.ID] = clone(item)
	return clone(item)
}

func (f *Fake) next(last time.Time) time.Time {
	now := time.Now()
	if f.Now != nil {
		now = f.Now()
	}
	if after := last.Add(time.Nanosecond); !now.After(after) {
		return after
	}
	return now
}

func clone(item onepassword.Item) onepassword.Item {
	item.Cipher = maps.Clone(item.Cipher)
	return item
}
