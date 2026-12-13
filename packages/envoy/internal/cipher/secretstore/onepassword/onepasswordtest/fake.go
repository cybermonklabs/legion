// Package onepasswordtest is the 1Password store's test support: Fake, one vault in memory behind
// onepassword.Client, which counts the requests each call spends; Faults, which fails or loses a
// call's answer on purpose in front of any client; StoreRig, the store contract's rig over any
// client, which the registry runs over the fake and the live run over a real vault; and the
// options a writer reaches a fake through (Use, Failing).
package onepasswordtest

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/onepassword"
)

// The calls of onepassword.Client, as Cost, Calls and Faults name them.
const (
	CallList    = "list"
	CallGet     = "get"
	CallCreate  = "create"
	CallPut     = "put"
	CallArchive = "archive"
)

// Fake is one 1Password vault in memory, safe for concurrent use. Its zero value is an empty vault
// whose every call spends one request.
type Fake struct {
	// Cost is the requests each call spends, by call (CallList and the others); a call it does not
	// name spends one. Set it before the first call.
	Cost map[string]int
	// Now is the clock of the items' CreatedAt and UpdatedAt, time.Now where nil. Set it before the
	// first call.
	Now func() time.Time
	// TakesStale makes the fake take a write naming an older Version than the item's, as op
	// 2.41.1 does (measured against the test vault), where the SDK client answers 1Password's
	// refusal of it (onepassword.ErrStale). Set it before the first call.
	TakesStale bool

	mu       sync.Mutex
	items    map[string]onepassword.Item
	made     int
	calls    map[string]int
	requests int
	// denyAll, when set, refuses every call (DenyAll).
	denyAll     string
	dropSection bool
}

// Hold makes item an item of the vault, or replaces the one of its ID, as another writer, such
// as the 1Password app, makes or changes it, and answers it as the vault holds it: an item with no
// ID gets a new one, every Hold moves Version and UpdatedAt, and an item with no State is active.
// It spends no request.
func (f *Fake) Hold(item onepassword.Item) onepassword.Item {
	f.mu.Lock()
	defer f.mu.Unlock()
	if item.State == "" {
		item.State = onepassword.StateActive
	}
	return f.hold(item)
}

// Remove deletes the item for good, as a person does from the Archive. It spends no request.
func (f *Fake) Remove(id string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.items, id)
}

// Item answers the item of id as the vault holds it, and false where it holds none.
func (f *Fake) Item(id string) (onepassword.Item, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	item, ok := f.items[id]
	return clone(item), ok
}

// Items is every item of the vault, in the order of their ids.
func (f *Fake) Items() []onepassword.Item {
	f.mu.Lock()
	defer f.mu.Unlock()
	items := make([]onepassword.Item, 0, len(f.items))
	for _, id := range slices.Sorted(maps.Keys(f.items)) {
		items = append(items, clone(f.items[id]))
	}
	return items
}

// Calls is how many calls of each kind the fake has been asked, those DenyAll refused included.
func (f *Fake) Calls() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.calls)
}

// Requests is how many requests every call so far has spent (Cost).
func (f *Fake) Requests() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.requests
}

// DenyAll makes every call the fake is asked from now on refused as onepassword.ErrDenied, with
// message as 1Password's own words, as a deleted or revoked service account would be refused.
func (f *Fake) DenyAll(message string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.denyAll = message
}

// DropSection makes every later Get answer each item without its cipher section's fields, as a
// GetAll that dropped the section would: the store contract's control.
func (f *Fake) DropSection() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.dropSection = true
}

// List answers every item of the vault, active and archived, in the order of their ids.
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

// Get answers the items of ids, in their order, each with no State, as the SDK's item names none
// (onepassword.Item.State), and an error wrapping secretstore.ErrNotFound for an id the vault does
// not hold, or holds in its Archive, as the SDK client refuses it (onepassword.Client.Get).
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
		if f.dropSection {
			item.Cipher = nil
		}
		items = append(items, item)
	}
	return items, nil
}

// Create makes item a new active item of the vault, at Version 1.
func (f *Fake) Create(ctx context.Context, item onepassword.Item) (onepassword.Item, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.begin(ctx, CallCreate); err != nil {
		return onepassword.Item{}, err
	}
	item.ID, item.State, item.Version = "", onepassword.StateActive, 0
	return f.hold(item), nil
}

// Put writes item's title, credential and cipher fields onto the item of its ID, which keeps its
// state, and moves its Version and UpdatedAt. An item no Get or Create answered, which carries no
// CreatedAt, is onepassword.ErrUnreadPut before any call, as both real clients refuse it. A Put
// naming an older Version than the item's is onepassword.ErrStale, writing nothing, as the SDK
// client answers 1Password's refusal of it; with TakesStale it writes the whole item, as op does.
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

// PutTags writes set, and removes removed, among the cipher fields of the item of item's ID, and
// keeps every other field as the vault holds it, as op's field assignments do; a write naming an
// older Version than the item's is onepassword.ErrStale, writing nothing, as the SDK client
// answers it, unless the fake TakesStale.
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

// stale is onepassword.ErrStale where item, a write, names an older Version than held, the item
// the vault holds, and the fake does not TakesStale.
func (f *Fake) stale(item, held onepassword.Item) error {
	if f.TakesStale || item.Version >= held.Version {
		return nil
	}
	return fmt.Errorf("the fake vault holds item %s at Version %d, past the %d this write was read at: %w", item.ID, held.Version, item.Version, onepassword.ErrStale)
}

// Archive moves the item to the Archive, and changes its state alone: archiving an item does not
// move its UpdatedAt (measured against the test vault), so a store that keyed a change on
// UpdatedAt alone would not see an archive here either.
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

// begin counts one call of kind call and the requests it spends, and answers DenyAll's refusal, or
// ctx's error. The caller holds f.mu.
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

// hold stores item. One the vault holds by its ID keeps that item's CreatedAt, and its Version
// and UpdatedAt move; any other is a new item at Version 1, with a new ID where it has none. The
// caller holds f.mu.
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

// next is the clock's time, or a nanosecond after last where the clock has not passed it, so each
// change moves an item's UpdatedAt.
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

// clone is item with a map of its own.
func clone(item onepassword.Item) onepassword.Item {
	item.Cipher = maps.Clone(item.Cipher)
	return item
}
