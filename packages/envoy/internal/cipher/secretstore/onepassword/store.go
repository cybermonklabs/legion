package onepassword

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/secretstore"
)

// Name is BROKER_SECRETS_STORE's value for the 1Password store.
const Name = "onepassword"

// sourcePrefix opens every source the 1Password store answers. No source starts with mint:.
const sourcePrefix = "onepassword:"

// Source is the source of the item item of vault vault: onepassword:<vault>/<item>.
func Source(vault, item string) string { return sourcePrefix + vault + "/" + item }

// maxNameLength is the longest title the store serves a secret under.
const maxNameLength = 255

// ReadLag is how long a value read trusts the store's last List: one five-minute policy
// reload and a minute. Within it, an unchanged item is read from the kept copy. After it,
// Read lists the vault and reads the item in full only when its UpdatedAt moved.
// A miss-path Describe (ReadOptions.FromLastList) always answers the last List, even
// during an outage: the policy's last good reload bounds its freshness, and
// policy.LoadFailedMessage reports failed reloads.
//
// What that means for revocation, in both cases, since the first is the one an operator counts
// on and the second is the one that surprises:
//
//   - While the budget is not held, an archive stops being served at the first reload after it,
//     as on a store that reads each value: revocation is bounded by one reload.
//   - While List holds, reloads answer the store's last list, so an archived secret
//     can remain listed and its grant can remain recorded. Its old value still
//     expires at this lag. The read then asks the vault if the budget has room,
//     or returns ErrBudgetSpent at the ceiling; neither serves the old value.
//     A successful read refreshes the listing too, so the archive can disappear
//     before the List hold ends. The hold ends when the moving count has room
//     under List's allowance. Value reads spend from the reserve during the hold,
//     but never past the deployment's whole ceiling.
//
// An operator revoking a leaked credential under a hold reads what to do in operate.md: the value
// stops within this lag whatever they do, and the grant ends at once only by raising
// BROKER_ONEPASSWORD_DAILY_REQUESTS above the count and restarting the broker, whose replicas then
// hold no earlier result and read the vault afresh. Deleting the 1Password service account ends
// neither sooner: a read inside this lag answers what the replica kept without a call, a held
// list answers its last result without a call, and a broker started after it cannot read the
// vault at all. TestAnArchiveUnderAHeldBudgetIsStillServed pins the split, and the resumption.
const ReadLag = 5*time.Minute + time.Minute

// Store is the 1Password store: the agent secrets are the items of one vault. Each List of the
// vault answers every item's title, state and UpdatedAt and no field (Client.List), so the store
// keeps every item it has read in full, by id, and at each List reads in full, in one Get, only
// the items whose UpdatedAt moved. Build it with New; it is safe for concurrent use.
type Store struct {
	client Client
	vault  string
	budget Budget
	now    func() time.Time

	// refreshing is held across each List of the vault and the Get that follows it, and across a
	// Describe's Get, so the kept items and the last List move together.
	refreshing sync.Mutex

	mu sync.Mutex
	// kept is every item the store has read in full and the last List still answered, by id.
	kept map[string]Item
	// listed is the last List's answer, by id, with what a later Get of an item said of its state.
	listed map[string]Overview
	// listedAt is when the last List answered, the zero time before the first.
	listedAt time.Time
	// Consecutive failed service refreshes back off from one minute to five.
	// refreshing protects these fields; waiting reads never extend their kept value's lag.
	listBackoff time.Duration
	retryListAt time.Time
	listErr     error
}

// New is the store over client on vault, spending from budget, on the clock now (time.Now where
// nil).
func New(client Client, vault string, budget Budget, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{client: client, vault: vault, budget: budget, now: now, kept: map[string]Item{}, listed: map[string]Overview{}}
}

// ListLag is none: the vault's own List shows a write at once as far as is measured, and a Describe
// merges what it reads into what the next List answers, so no List answers older than a Describe
// before it. A miss-path Describe answers the last List, even after a failed reload (Describe).
func (*Store) ListLag() time.Duration { return 0 }

// errNameRule is ValidName's refusal.
var errNameRule = errors.New("a 1Password secret's title is 1 to 255 bytes")

// ValidName refuses a title of no bytes or more than 255.
func (*Store) ValidName(id string) error {
	if len(id) == 0 || len(id) > maxNameLength {
		return fmt.Errorf("under the prefix it makes a %d-byte title: %w", len(id), errNameRule)
	}
	return nil
}

// spend spends n requests for call from the store's budget before a call of 1Password, in one
// Spend. A List's or a Describe's call on a store that holds no earlier result is spent as
// SpendFirst, from the reserve, and past the whole budget answers ErrBudgetSpent, so a held call
// never answers empty; held is such a call the budget holds on a store that holds an earlier
// result, which the store answers instead.
func (s *Store) spend(ctx context.Context, call Spending, n int) (held bool, err error) {
	if call != SpendRead {
		s.mu.Lock()
		first := s.listedAt.IsZero()
		s.mu.Unlock()
		if first {
			call = SpendFirst
		}
	}
	spent, err := s.budget.Spend(ctx, call, n)
	switch {
	case err != nil || spent:
		return false, err
	case call == SpendFirst:
		return false, ErrBudgetSpent
	}
	return true, nil
}

// list lists the vault and reads in full, in one Get, each active item want picks from that List,
// with the item the store keeps of it when it keeps one; then the List's answer is the store's
// last, each item read is kept, and an item the List no longer answers is dropped. It reads no
// archived item (Client.Get), which is known by its List overview alone (deletedListing). It
// spends each of the two calls as call before it makes it, and answers held, changing nothing,
// where the budget holds either. The caller holds s.refreshing.
func (s *Store) list(ctx context.Context, call Spending, want func(o Overview, kept Item, held bool) bool) (held bool, err error) {
	started := s.now()
	retryAt := s.retryListAt
	if call == SpendList && s.listBackoff == 5*time.Minute {
		// A reload's entry time varies with scheduling and policy work. At
		// the cap, let it retry within 30 seconds of due; value reads keep
		// the full delay so they cannot add attempts between reload ticks.
		retryAt = retryAt.Add(-30 * time.Second)
	}
	if started.Before(retryAt) {
		return false, s.listErr
	}
	// Only a failed service call starts the backoff, never a Postgres count failure
	// or a hold. Count from the refresh's start, before spending, so neither the
	// budget transaction nor the service call can push it past the next tick.
	var serviceErr error
	defer func() {
		if serviceErr != nil && !errors.Is(serviceErr, context.Canceled) {
			s.listBackoff = min(max(2*s.listBackoff, time.Minute), 5*time.Minute)
			s.retryListAt, s.listErr = started.Add(s.listBackoff), serviceErr
		}
	}()
	if held, err := s.spend(ctx, call, ListRequests); held || err != nil {
		return held, err
	}
	overviews, err := s.client.List(ctx)
	if err != nil {
		serviceErr = failure("list 1Password vault "+s.vault, err)
		return false, serviceErr
	}
	at := s.now()
	var ids []string
	s.mu.Lock()
	for _, o := range overviews {
		if kept, held := s.kept[o.ID]; o.State == StateActive && want(o, kept, held) {
			ids = append(ids, o.ID)
		}
	}
	s.mu.Unlock()
	var items []Item
	if len(ids) > 0 {
		if held, err := s.spend(ctx, call, GetRequests(len(ids))); held || err != nil {
			return held, err
		}
		items, err = s.client.Get(ctx, ids...)
		if errors.Is(err, secretstore.ErrNotFound) {
			return false, fmt.Errorf("an item of 1Password vault %s was deleted between its List and its read; a later read will retry the vault List", s.vault)
		}
		if err != nil {
			serviceErr = failure("read the changed items of 1Password vault "+s.vault, err)
			return false, serviceErr
		}
	}
	s.listBackoff, s.retryListAt, s.listErr = 0, time.Time{}, nil
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listed = make(map[string]Overview, len(overviews))
	for _, o := range overviews {
		s.listed[o.ID] = o
	}
	s.listedAt = at
	for _, item := range items {
		s.keep(item)
	}
	for id := range s.kept {
		if _, ok := s.listed[id]; !ok {
			delete(s.kept, id)
		}
	}
	return false, nil
}

// keep holds item, unless the store keeps a read of it that 1Password changed later. The caller
// holds s.mu.
func (s *Store) keep(item Item) {
	if held, ok := s.kept[item.ID]; ok && held.UpdatedAt.After(item.UpdatedAt) {
		return
	}
	s.kept[item.ID] = item
}

// overview is what the store knows of the item of o's id: o as the last List answered it, or, with
// the title and state the kept item names, where that read of it is later than the List. The
// caller holds s.mu.
func (s *Store) overview(o Overview) Overview {
	if item, held := s.kept[o.ID]; held && item.UpdatedAt.After(o.UpdatedAt) {
		o.Title = item.Title
		if item.State != "" {
			o.State = item.State
		}
	}
	return o
}

// onKey is every listing's OnKey: 1Password encrypts each item with its vault's key, so every
// item of the vault is on the store's key.
func onKey(context.Context) (bool, error) { return true, nil }

// listings answers one Listing for each title match accepts among the items the store knows: the
// active item of that title, the first by id where two or more are, with Duplicates naming each
// active one; or, with opts.IncludeDeleted and no active one, the archived item of that title that
// changed last, from its List overview alone (deletedListing). The caller holds s.mu.
func (s *Store) listings(match func(title string) bool, opts secretstore.ReadOptions) []secretstore.Listing {
	byTitle := map[string][]Overview{}
	for _, o := range s.listed {
		if o = s.overview(o); match(o.Title) {
			byTitle[o.Title] = append(byTitle[o.Title], o)
		}
	}
	var listings []secretstore.Listing
	for _, title := range slices.Sorted(maps.Keys(byTitle)) {
		group := byTitle[title]
		slices.SortFunc(group, func(a, b Overview) int { return cmp.Compare(a.ID, b.ID) })
		var active, archived []Overview
		for _, o := range group {
			if o.State == StateActive {
				active = append(active, o)
			} else {
				archived = append(archived, o)
			}
		}
		if len(active) == 0 {
			if opts.IncludeDeleted && len(archived) > 0 {
				last := slices.MaxFunc(archived, func(a, b Overview) int { return a.UpdatedAt.Compare(b.UpdatedAt) })
				listings = append(listings, s.deletedListing(title, last, opts))
			}
			continue
		}
		item, held := s.kept[active[0].ID]
		if !held {
			continue
		}
		ls := s.listing(title, item, opts)
		if len(active) > 1 {
			for _, o := range active {
				ls.Duplicates = append(ls.Duplicates, Source(s.vault, o.ID))
			}
		}
		listings = append(listings, ls)
	}
	return listings
}

// listing is the Listing of item, an active item, under title: its tags are its cipher fields but
// the create token, its value its credential, and its Version 1Password's count of its changes.
func (s *Store) listing(title string, item Item, opts secretstore.ReadOptions) secretstore.Listing {
	ls := secretstore.Listing{
		ID: title, Source: Source(s.vault, item.ID), Tags: tagsOf(item), OnKey: onKey, HasCurrentValue: item.Credential != "",
		Created: item.CreatedAt, LastChanged: item.UpdatedAt,
	}
	if ls.HasCurrentValue {
		ls.Version = strconv.FormatUint(uint64(item.Version), 10)
	}
	if opts.Versions {
		ls.Versions = map[string][]string{}
		if ls.Version != "" {
			ls.Versions[ls.Version] = []string{"CURRENT"}
		}
	}
	return ls
}

// deletedListing is the Listing of o, an archived item, under title, from its List overview alone
// (Client.Get): it carries no tags and no current value, and its Deleted and LastChanged are o's
// UpdatedAt. 1Password answers no time of the archive itself, and archiving an item does not move
// its UpdatedAt (measured against the test vault), so Deleted is the item's last change before it
// was archived.
func (s *Store) deletedListing(title string, o Overview, opts secretstore.ReadOptions) secretstore.Listing {
	ls := secretstore.Listing{
		ID: title, Source: Source(s.vault, o.ID), Tags: map[string]string{}, OnKey: onKey,
		LastChanged: o.UpdatedAt, Deleted: o.UpdatedAt,
	}
	if opts.Versions {
		ls.Versions = map[string][]string{}
	}
	return ls
}

// List lists the vault, reads in full each active item under prefix whose UpdatedAt moved since the store
// last read it, and answers one listing a title (listings), an archived one only with
// opts.IncludeDeleted. A metadata hold below the whole ceiling answers the last
// result as kept; a List or Get that would pass the ceiling returns ErrBudgetSpent.
func (s *Store) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	listings, _, err := s.ListHeld(ctx, prefix, opts)
	return listings, err
}

// ListHeld is List, answering beside the listings whether a metadata hold answered them from the
// last result as kept (secretstore.HeldLister).
func (s *Store) ListHeld(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, bool, error) {
	s.refreshing.Lock()
	defer s.refreshing.Unlock()
	held, err := s.list(ctx, SpendList, func(o Overview, kept Item, held bool) bool {
		return strings.HasPrefix(o.Title, prefix) && (!held || !kept.UpdatedAt.Equal(o.UpdatedAt))
	})
	if err != nil {
		return nil, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listings(func(title string) bool { return strings.HasPrefix(title, prefix) }, opts), held, nil
}

// Describe reads in full, in one Get, every active item the store knows to hold the title id, and
// merges what it reads into what the next List answers; where it knows none, or one of them is
// gone or archived since, it lists the vault first and reads the active items of that title it
// answers. An archived item of the title is answered from its List overview alone, and only with
// opts.IncludeDeleted. It answers ErrNotFound for a title no item holds, or, without
// opts.IncludeDeleted, only archived ones; a title two active items hold it answers with
// Duplicates set, as List does, so the policy refuses it by that mark rather than as absent. An
// item of the title that another writer makes after the store's last List is seen at the next
// List. Where the budget holds it, it answers from the store's last result, as kept, marked Held,
// an ErrNotFound beside a Listing with Held set.
//
// With opts.FromLastList, the miss path's reread never calls 1Password: it answers the
// last List and the items the store keeps, whatever their age, marked Held. New items are seen
// at the next good reload; a failed reload is reported by policy.LoadFailedMessage. This keeps
// any number of miss-path requests from spending the daily budget during a List outage.
func (s *Store) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	s.refreshing.Lock()
	defer s.refreshing.Unlock()
	if opts.FromLastList {
		s.mu.Lock()
		defer s.mu.Unlock()
		return heldAnswer(s.described(id, opts))
	}
	wanted := func(o Overview) bool { return o.Title == id && o.State == StateActive }
	var ids []string
	s.mu.Lock()
	for _, o := range s.listed {
		if wanted(s.overview(o)) {
			ids = append(ids, o.ID)
		}
	}
	s.mu.Unlock()
	held := false
	if len(ids) > 0 {
		var err error
		if held, err = s.spend(ctx, SpendDescribe, GetRequests(len(ids))); err != nil {
			return secretstore.Listing{}, err
		}
	}
	if len(ids) > 0 && !held {
		items, err := s.client.Get(ctx, ids...)
		switch {
		case errors.Is(err, secretstore.ErrNotFound):
			ids = nil
		case err != nil:
			return secretstore.Listing{}, failure("read "+id+" from 1Password vault "+s.vault, err)
		default:
			s.mu.Lock()
			for _, item := range items {
				s.keep(item)
				// A Get answers an archived item only where its client names the state (op), and the
				// SDK refuses one (Client.Get), so an item it answers with no State is active.
				state := item.State
				if state == "" {
					state = StateActive
				}
				s.listed[item.ID] = Overview{ID: item.ID, Title: item.Title, State: state, UpdatedAt: item.UpdatedAt}
			}
			s.mu.Unlock()
		}
	}
	if len(ids) == 0 {
		var err error
		if held, err = s.list(ctx, SpendDescribe, func(o Overview, _ Item, _ bool) bool { return wanted(o) }); err != nil {
			return secretstore.Listing{}, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if held {
		return heldAnswer(s.described(id, opts))
	}
	return s.described(id, opts)
}

// heldAnswer is a Describe's answer from the store's last result: its listing marked Held, and an
// ErrNotFound beside a Listing that carries only that mark.
func heldAnswer(ls secretstore.Listing, err error) (secretstore.Listing, error) {
	ls.Held = true
	return ls, err
}

// described is the listing of the title id among what the store knows (listings), or ErrNotFound.
// The caller holds s.mu.
func (s *Store) described(id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	listings := s.listings(func(title string) bool { return title == id }, opts)
	if len(listings) == 0 {
		return secretstore.Listing{}, fmt.Errorf("1Password vault %s holds no item %s: %w", s.vault, id, secretstore.ErrNotFound)
	}
	return listings[0], nil
}

// Read answers the credential of the item source names. Within ReadLag of the store's last
// List it answers the kept item, with no call, while its UpdatedAt is the one that List answered;
// otherwise it lists the vault, and reads the item in full only where its UpdatedAt moved.
// Each call spends from the reserve up to the whole budget; past that ceiling Read returns
// ErrBudgetSpent before calling 1Password. ErrNotFound names a source of another vault,
// an item the vault no longer holds, one in its Archive, or one with no credential.
//
// So a value the store kept is answered with no call to 1Password for up to ReadLag after the
// List that read it, whatever has happened since to the item or to the service account: an
// archived item, or a service account deleted or refused, is not seen until the kept copy
// expires. Expiry ends the kept value; it removes no grant record, which only the policy's
// reload does (TestAWarmStoreAnswersItsKeptValueWhileTheServiceRefusesEverything).
func (s *Store) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (secretstore.Value, error) {
	rest, ok := strings.CutPrefix(source, sourcePrefix)
	vault, id, cut := strings.Cut(rest, "/")
	if !ok || !cut || vault != s.vault {
		return secretstore.Value{}, fmt.Errorf("%s is no item of 1Password vault %s: %w", source, s.vault, secretstore.ErrNotFound)
	}
	if value, held, err := s.held(id, true); held {
		return value, err
	}
	s.refreshing.Lock()
	defer s.refreshing.Unlock()
	// Another read may have listed the vault while this one waited.
	if value, held, err := s.held(id, true); held {
		return value, err
	}
	_, err := s.list(ctx, SpendRead, func(o Overview, kept Item, held bool) bool {
		return o.ID == id && (!held || !kept.UpdatedAt.Equal(o.UpdatedAt))
	})
	if err != nil {
		return secretstore.Value{}, err
	}
	value, _, err := s.held(id, false)
	return value, err
}

// held answers the credential of item id, with the item's Version as its version, from what the
// store keeps, and whether it could: with fresh, only within ReadLag of the last List and while the
// kept item's UpdatedAt is that List's; without, from the kept item whatever its age, after a List that read it. ErrNotFound for
// an item that List did not answer, one archived, and one with no credential.
func (s *Store) held(id string, fresh bool) (secretstore.Value, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fresh && (s.listedAt.IsZero() || s.now().Sub(s.listedAt) >= ReadLag) {
		return secretstore.Value{}, false, nil
	}
	o, listed := s.listed[id]
	if !listed {
		return secretstore.Value{}, true, fmt.Errorf("1Password vault %s holds no item %s: %w", s.vault, id, secretstore.ErrNotFound)
	}
	if s.overview(o).State != StateActive {
		return secretstore.Value{}, true, fmt.Errorf("item %s of 1Password vault %s is in its Archive: %w", id, s.vault, secretstore.ErrNotFound)
	}
	item, kept := s.kept[id]
	if !kept || fresh && !item.UpdatedAt.Equal(o.UpdatedAt) {
		if fresh {
			return secretstore.Value{}, false, nil
		}
		return secretstore.Value{}, true, fmt.Errorf("1Password vault %s answered item %s in its List but not in its read: %w", s.vault, id, secretstore.ErrNotFound)
	}
	if item.Credential == "" {
		return secretstore.Value{}, true, fmt.Errorf("item %s of 1Password vault %s has no credential: %w", id, s.vault, secretstore.ErrNotFound)
	}
	return secretstore.Value{Text: item.Credential, Version: strconv.FormatUint(uint64(item.Version), 10)}, true, nil
}

// titled lists the vault and reads in full, in one Get, every active item titled title, and
// answers them, each with a cipher map of its own, in the order of their ids, and whether the vault
// holds an archived item of that title. It is the writer's read of one name, which it makes fresh
// for each write.
func (s *Store) titled(ctx context.Context, title string) (active []Item, archived bool, err error) {
	s.refreshing.Lock()
	defer s.refreshing.Unlock()
	if _, err := s.list(ctx, SpendRead, func(o Overview, _ Item, _ bool) bool { return o.Title == title }); err != nil {
		return nil, false, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, id := range slices.Sorted(maps.Keys(s.listed)) {
		o := s.overview(s.listed[id])
		switch {
		case o.Title != title:
		case o.State == StateArchived:
			archived = true
		default:
			if item, kept := s.kept[id]; kept {
				item.Cipher = maps.Clone(item.Cipher)
				active = append(active, item)
			}
		}
	}
	return active, archived, nil
}
