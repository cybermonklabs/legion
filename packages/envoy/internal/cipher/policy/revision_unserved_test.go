package policy_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

// TestAMissPathRereadCommitsOrCatchesUpAsEveryRereadDoes: RefreshUnserved, the miss path's reread
// from the store's last List, changes the served set only through a committed revision, as
// RefreshOne does. A new secret NEW that pod P is asked for is committed by P's reread where P
// publishes the head (at_head). Where a peer moved the head past P, P adopts the head that holds
// exactly what its reread found (adopts_equal_head), or runs its one catch-up load and publishes
// the head that load confirms (catches_up), writing no revision either way. A head P's
// configuration cannot reach is POLICY_STALE, and P serves nothing new (immutable_configuration).
// If this test fails because it is brittle, delete it.
func TestAMissPathRereadCommitsOrCatchesUpAsEveryRereadDoes(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"at_head", "adopts_equal_head", "catches_up", "immutable_configuration"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			p := r.current()
			peer := r.current()
			r.secrets.Put(policytest.Secret("NEW", "ada@example.com", policy.TierAgent, "new"))
			switch row {
			case "adopts_equal_head":
				mustReread(t, peer, "NEW")
			case "catches_up":
				mustReread(t, peer, "NEW")
				r.retag("OTHER", policy.TagOwner, "bob@example.com")
				mustReread(t, peer, "OTHER")
			case "immutable_configuration":
				configured := r.loader.Configuration
				configured.SignInOff = true
				if err := policy.SetPublicationConfigurationForTest(p, r.loader.Profiles, configured); err != nil {
					t.Fatal(err)
				}
			}
			published := p.Get()
			revisions, rows := r.counts()
			_, err := p.RefreshUnserved(t.Context(), "NEW")
			if row == "immutable_configuration" {
				if !errors.Is(err, policy.ErrPolicyStale) || p.Get() != published {
					t.Fatalf("an unreachable head = %v, published moved %t; want ErrPolicyStale and the set as it was", err, p.Get() != published)
				}
				if _, served := p.Get().Secrets["NEW"]; served {
					t.Fatal("P serves NEW with no revision that holds it")
				}
				requireCounts(t, r, revisions, rows)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if _, served := p.Get().Secrets["NEW"]; !served {
				t.Fatal("P does not serve NEW after its miss-path reread")
			}
			if row == "at_head" {
				requireCounts(t, r, revisions+1, rows+1)
			} else {
				requireCounts(t, r, revisions, rows)
			}
			if row == "catches_up" && p.Get().Secrets["OTHER"].Owner != "bob@example.com" {
				t.Fatal("the catch-up lost the peer's committed change to OTHER")
			}
			if digest, err := policy.RevisionDigestForTest(r.loader, p.Get()); err != nil || digest != p.Get().Head.SnapshotDigest || p.Get().Head.Revision != r.head().Revision {
				t.Errorf("P published a set that no revision holds: its identity %s %v, its revision %d %s, the head %d", digest, err, p.Get().Head.Revision, p.Get().Head.SnapshotDigest, r.head().Revision)
			}
		})
	}
}

// duplicatedStore answers each name it marks as more than one secret of the store holds it, as a
// 1Password vault with two active items of one title does: the listing's Duplicates names its own
// source and a second one, on List and on Describe alike.
type duplicatedStore struct {
	secretstore.Store
	mu     sync.Mutex
	marked map[string]bool
}

func (s *duplicatedStore) mark(id string, duplicated bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.marked[id] = duplicated
}

func (s *duplicatedStore) duplicates(ls secretstore.Listing) secretstore.Listing {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.marked[ls.ID] {
		ls.Duplicates = []string{ls.Source, ls.Source + "-second"}
	}
	return ls
}

func (s *duplicatedStore) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	listed, err := s.Store.List(ctx, prefix, opts)
	for i := range listed {
		listed[i] = s.duplicates(listed[i])
	}
	return listed, err
}

func (s *duplicatedStore) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	ls, err := s.Store.Describe(ctx, id, opts)
	if err != nil {
		return ls, err
	}
	return s.duplicates(ls), nil
}

// TestADuplicatedNameIsACommittedRefusal: a second secret taking KEY's name refuses KEY
// (policy.ReasonNameDuplicated) in the revision that the load or the reread commits, on the list
// path (a reload) and on the describe path (a reread of KEY), as every other refusal is, with one
// policy.changed row, KEY's, recording each served field gone. The second secret leaving serves KEY
// again in the next revision, with one more row.
func TestADuplicatedNameIsACommittedRefusal(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"list", "describe"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			store := &duplicatedStore{Store: r.secrets, marked: map[string]bool{}}
			loader := r.loader
			loader.Store = store
			c, err := r.start(loader)
			if err != nil {
				t.Fatal(err)
			}
			requireCounts(t, r, 1, 0)
			load := func() {
				t.Helper()
				if path == "list" {
					mustRefresh(t, c)
				} else {
					mustReread(t, c, "KEY")
				}
			}
			committedRefusal := func() policy.Refusal {
				t.Helper()
				var snapshot struct {
					Refused map[string]policy.Refusal `json:"refused"`
				}
				if err := json.Unmarshal(r.head().Snapshot, &snapshot); err != nil {
					t.Fatal(err)
				}
				return snapshot.Refused[policytest.ID("KEY")]
			}

			store.mark(policytest.ID("KEY"), true)
			load()
			requireCounts(t, r, 2, 1)
			if got := committedRefusal(); got.Reason != policy.ReasonNameDuplicated {
				t.Fatalf("the committed refusal of KEY is %+v, want %s", got, policy.ReasonNameDuplicated)
			}
			if _, served := c.Get().Secrets["KEY"]; served || c.Get().Head.Revision != r.head().Revision {
				t.Fatalf("after the duplicate the policy serves KEY %t at revision %d; want KEY refused at the head's revision %d", served, c.Get().Head.Revision, r.head().Revision)
			}
			rows := changeRows(t, r)["KEY"]
			if len(rows) != 1 || rows[0]["owner"].Old != "ada@example.com" || rows[0]["owner"].New != nil {
				t.Fatalf("KEY's change rows are %+v; want one recording its owner gone", rows)
			}

			store.mark(policytest.ID("KEY"), false)
			load()
			requireCounts(t, r, 3, 2)
			if got := committedRefusal(); got.Reason != "" {
				t.Fatalf("after the second secret left, the committed refusal of KEY is %+v, want none", got)
			}
			if _, served := c.Get().Secrets["KEY"]; !served {
				t.Fatal("after the second secret left the policy does not serve KEY")
			}
		})
	}
}

// TestAListThatReadTheStoreStandsOverAHeldDescribe: KEY and OTHER are served at revision 1, and
// then the store's List answers no listing while its Describe of each answers its last result,
// held, as 1Password's Describe cap holds it. Where that empty List read the store
// (fresh_empty_list), it is the store's answer that no source is under the prefix: the held
// Describes are no evidence against it, so the load commits revision 2 serving neither, with a
// policy.changed row for each, and validates it. Where the empty List is held as well
// (held_empty_list), nothing read the store: each source keeps the head's entry, nothing commits,
// and the head's validation does not move.
func TestAListThatReadTheStoreStandsOverAHeldDescribe(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"fresh_empty_list", "held_empty_list"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			view := &policytest.StaleStore{Store: r.secrets, Lag: policytest.ListLag}
			loader := r.loader
			loader.Store = view
			c, err := r.start(loader)
			if err != nil {
				t.Fatal(err)
			}
			requireCounts(t, r, 1, 0)
			validated := r.head()
			view.Described = map[string]secretstore.Listing{}
			for _, name := range []string{"KEY", "OTHER"} {
				ls, err := r.secrets.Describe(t.Context(), policytest.ID(name), secretstore.ReadOptions{})
				if err != nil {
					t.Fatal(err)
				}
				ls.Held = true
				view.Described[policytest.ID(name)] = ls
			}
			view.Listed, view.Held = []secretstore.Listing{}, row == "held_empty_list"
			r.clock.Advance(5 * time.Minute)
			mustRefresh(t, c)
			head := r.head()
			if row == "held_empty_list" {
				requireCounts(t, r, 1, 0)
				if head.ValidatedRevision != validated.ValidatedRevision || !head.ValidatedAt.Equal(validated.ValidatedAt) {
					t.Fatalf("the held load moved the observation from revision %d at %s to revision %d at %s", validated.ValidatedRevision, validated.ValidatedAt, head.ValidatedRevision, head.ValidatedAt)
				}
				for _, name := range []string{"KEY", "OTHER"} {
					if _, served := c.Get().Secrets[name]; !served {
						t.Fatalf("after the held load the policy does not serve %s; want the head's entry kept", name)
					}
				}
				return
			}
			requireCounts(t, r, 2, 2)
			if head.ValidatedRevision != head.Revision || !head.ValidatedAt.After(validated.ValidatedAt) {
				t.Fatalf("the load whose List read the store left the observation of revision %d at %s; want the head, revision %d, validated after %s", head.ValidatedRevision, head.ValidatedAt, head.Revision, validated.ValidatedAt)
			}
			for _, name := range []string{"KEY", "OTHER"} {
				if _, served := c.Get().Secrets[name]; served {
					t.Fatalf("after a List that read the store and listed nothing, the policy still serves %s", name)
				}
			}
		})
	}
}
