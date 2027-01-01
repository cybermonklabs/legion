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

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

const Name = "onepassword"

const sourcePrefix = "onepassword:"

func Source(vault, item string) string { return sourcePrefix + vault + "/" + item }

const maxNameLength = 255

const ReadLag = 5*time.Minute + time.Minute

type Store struct {
	client Client
	vault  string
	budget Budget
	now    func() time.Time

	refreshing sync.Mutex

	mu          sync.Mutex
	kept        map[string]Item
	listed      map[string]Overview
	listedAt    time.Time
	listBackoff time.Duration
	retryListAt time.Time
	listErr     error
}

func New(client Client, vault string, budget Budget, now func() time.Time) *Store {
	if now == nil {
		now = time.Now
	}
	return &Store{client: client, vault: vault, budget: budget, now: now, kept: map[string]Item{}, listed: map[string]Overview{}}
}

func (*Store) ListLag() time.Duration { return 0 }

var errNameRule = errors.New("a 1Password secret's title is 1 to 255 bytes")

func (*Store) ValidName(id string) error {
	if len(id) == 0 || len(id) > maxNameLength {
		return fmt.Errorf("under the prefix it makes a %d-byte title: %w", len(id), errNameRule)
	}
	return nil
}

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

func (s *Store) list(ctx context.Context, call Spending, want func(o Overview, kept Item, held bool) bool) (held bool, err error) {
	started := s.now()
	retryAt := s.retryListAt
	if call == SpendList && s.listBackoff == 5*time.Minute {
		retryAt = retryAt.Add(-30 * time.Second)
	}
	if started.Before(retryAt) {
		return false, s.listErr
	}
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

func (s *Store) keep(item Item) {
	if held, ok := s.kept[item.ID]; ok && held.UpdatedAt.After(item.UpdatedAt) {
		return
	}
	s.kept[item.ID] = item
}

func (s *Store) overview(o Overview) Overview {
	if item, held := s.kept[o.ID]; held && item.UpdatedAt.After(o.UpdatedAt) {
		o.Title = item.Title
		if item.State != "" {
			o.State = item.State
		}
	}
	return o
}

func onKey(context.Context) (bool, error) { return true, nil }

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
			ls.DuplicateTags = make(map[string]map[string]string, len(active))
			for _, o := range active {
				source := Source(s.vault, o.ID)
				ls.Duplicates = append(ls.Duplicates, source)
				ls.DuplicateTags[source] = tagsOf(s.kept[o.ID])
			}
		}
		listings = append(listings, ls)
	}
	return listings
}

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

func (s *Store) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	listings, _, err := s.ListHeld(ctx, prefix, opts)
	return listings, err
}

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

func heldAnswer(ls secretstore.Listing, err error) (secretstore.Listing, error) {
	ls.Held = true
	return ls, err
}

func (s *Store) described(id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	listings := s.listings(func(title string) bool { return title == id }, opts)
	if len(listings) == 0 {
		return secretstore.Listing{}, fmt.Errorf("1Password vault %s holds no item %s: %w", s.vault, id, secretstore.ErrNotFound)
	}
	return listings[0], nil
}

func (s *Store) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	rest, ok := strings.CutPrefix(source, sourcePrefix)
	vault, id, cut := strings.Cut(rest, "/")
	if !ok || !cut || vault != s.vault {
		return "", fmt.Errorf("%s is no item of 1Password vault %s: %w", source, s.vault, secretstore.ErrNotFound)
	}
	if value, held, err := s.held(id, true); held {
		return value, err
	}
	s.refreshing.Lock()
	defer s.refreshing.Unlock()
	if value, held, err := s.held(id, true); held {
		return value, err
	}
	_, err := s.list(ctx, SpendRead, func(o Overview, kept Item, held bool) bool {
		return o.ID == id && (!held || !kept.UpdatedAt.Equal(o.UpdatedAt))
	})
	if err != nil {
		return "", err
	}
	value, _, err := s.held(id, false)
	return value, err
}

func (s *Store) held(id string, fresh bool) (string, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fresh && (s.listedAt.IsZero() || s.now().Sub(s.listedAt) >= ReadLag) {
		return "", false, nil
	}
	o, listed := s.listed[id]
	if !listed {
		return "", true, fmt.Errorf("1Password vault %s holds no item %s: %w", s.vault, id, secretstore.ErrNotFound)
	}
	if s.overview(o).State != StateActive {
		return "", true, fmt.Errorf("item %s of 1Password vault %s is in its Archive: %w", id, s.vault, secretstore.ErrNotFound)
	}
	item, kept := s.kept[id]
	if !kept || fresh && !item.UpdatedAt.Equal(o.UpdatedAt) {
		if fresh {
			return "", false, nil
		}
		return "", true, fmt.Errorf("1Password vault %s answered item %s in its List but not in its read: %w", s.vault, id, secretstore.ErrNotFound)
	}
	if item.Credential == "" {
		return "", true, fmt.Errorf("item %s of 1Password vault %s has no credential: %w", id, s.vault, secretstore.ErrNotFound)
	}
	return item.Credential, true, nil
}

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
