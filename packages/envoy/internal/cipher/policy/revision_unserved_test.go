package policy_test

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/testwait"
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

// TestARereadAfterAnOwnersChangeListsNothing: an owner's change moves the head past pod P in the policy
// rows alone. P's first reread after it takes those rows and weighs what it found over them. It lists
// nothing, and its operation has already spent its one catch-up load. Where it finds what P holds, P is at
// the head. A tag it is the first to find it commits over the head, and one that a peer has committed it
// adopts.
//
// Its controls, in testdata/mutants, are policy-reread-loads-for-the-rows.patch and
// policy-recorded-rows-left-out.patch.
func TestARereadAfterAnOwnersChangeListsNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// retagged is whether KEY is made human tier after the owner's change, peer whether another pod
		// rereads it first, and commits how many revisions P's reread writes.
		retagged, peer bool
		commits        int
	}{
		{"it finds what the pod holds", false, false, 0},
		{"it is the first to find a tag", true, false, 1},
		{"a peer has committed the tag", true, true, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			p, peer := convertedPair(t, r)
			ctx := policy.OneCatchUp(t.Context())
			if err := p.CatchUp(ctx); err != nil {
				t.Fatalf("spend the catch-up budget at the head: %v", err)
			}
			removeUsePermits(t, r)
			tier := policy.TierAgent
			if row.retagged {
				tier = policy.TierHuman
				r.retag("KEY", policy.TagTier, tier)
			}
			if row.peer {
				mustReread(t, peer, "KEY")
			}
			revisions, _ := r.counts()
			lists := r.secrets.Calls("list")
			if _, err := p.RefreshOne(ctx, "KEY"); err != nil {
				t.Fatalf("the first reread after the owner's change = %v; want it answered", err)
			}
			if listed := r.secrets.Calls("list") - lists; listed != 0 {
				t.Errorf("the reread listed the store %d times; want none", listed)
			}
			if after, _ := r.counts(); after != revisions+row.commits {
				t.Errorf("the reread left %d revisions after %d; want %d more", after, revisions, row.commits)
			}
			requireAtHead(t, r, p)
			if got := p.Get().Secrets["KEY"].Tier; got != tier {
				t.Errorf("after the reread KEY is at tier %q; want %q", got, tier)
			}
		})
	}
}

// convertedPair is two processes of one converted policy, at the head.
func convertedPair(t *testing.T, r *revisionRig) (p, peer *policy.Current) {
	t.Helper()
	r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	file := converting(t, 1, policytest.AppProfile(convertedApp), convertedApp)
	return storeBroker(t, r, file), storeBroker(t, r, file)
}

// requireAtHead fails t unless p publishes the head's revision and decides by the head's own policy rows.
func requireAtHead(t *testing.T, r *revisionRig, p *policy.Current) {
	t.Helper()
	set, head := p.Get(), r.head()
	if set.Head.Revision != head.Revision {
		t.Fatalf("the process publishes revision %d; want the head's, %d", set.Head.Revision, head.Revision)
	}
	if got, want := set.Policies().Digest(), heldDigest(t, r, head.Revision); got != want {
		t.Errorf("at revision %d the process decides by the rows %s; want the head's, %s", head.Revision, got, want)
	}
}

// laterStore is a secret store whose next Describe, once later is set, runs later after it has read its
// answer and before it gives it.
type laterStore struct {
	secretstore.Store
	later atomic.Pointer[func()]
}

func (s *laterStore) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	ls, err := s.Store.Describe(ctx, id, opts)
	if later := s.later.Swap(nil); later != nil {
		(*later)()
	}
	return ls, err
}

// TestARereadCommitsNoAnswerOlderThanTheHead: pod P's reread has the store's answer for KEY, and before P
// weighs it a peer commits what KEY has become since. P takes that head and asks the store again. It never
// writes its older answer over the peer's later one, also where the head records KEY as P held it before,
// since the tag has come and gone.
//
// Control: testdata/mutants/policy-reread-writes-its-older-answer.patch.
func TestARereadCommitsNoAnswerOlderThanTheHead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// found is KEY's tier when P asks for it, and since each tier the peer commits after that.
		found string
		since []string
	}{
		{"the peer commits a stricter tier", policy.TierAgent, []string{policy.TierHuman}},
		{"the peer commits the tier P found and then its end", policy.TierHuman, []string{policy.TierHuman, policy.TierAgent}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
			file := converting(t, 1, policytest.AppProfile(convertedApp), convertedApp)
			loader := storeBrokerLoader(t, r, file)
			view := &laterStore{Store: loader.Store}
			loader.Store = view
			p, err := r.start(loader)
			if err != nil {
				t.Fatalf("P's first load: %v", err)
			}
			peer := storeBroker(t, r, file)
			r.retag("KEY", policy.TagTier, row.found)
			later := func() {
				for _, tier := range row.since {
					r.retag("KEY", policy.TagTier, tier)
					mustReread(t, peer, "KEY")
				}
			}
			view.later.Store(&later)
			revisions, _ := r.counts()
			lists := r.secrets.Calls("list")
			if _, err := p.RefreshOne(t.Context(), "KEY"); err != nil {
				t.Fatalf("P's reread = %v; want it answered", err)
			}
			if view.later.Load() != nil {
				t.Fatal("P did not ask the store for KEY, so no peer committed after its answer")
			}
			if after, _ := r.counts(); after != revisions+len(row.since) {
				t.Errorf("P's reread and the peer's left %d revisions after %d; want the peer's %d alone", after, revisions, len(row.since))
			}
			requireAtHead(t, r, p)
			want := row.since[len(row.since)-1]
			if got := p.Get().Secrets["KEY"].Tier; got != want {
				t.Errorf("after the reread KEY is at tier %q; want the store's %q", got, want)
			}
			if listed := r.secrets.Calls("list") - lists; listed != 0 {
				t.Errorf("the reread listed the store %d times; want none", listed)
			}
		})
	}
}

// TestACatchUpAfterAnOwnersChangeLoadsOnlyForAValidation: an owner's change keeps the full validation of the
// revision it replaces. While an approval or a release can use that validation, the catch-up of an operation
// behind the change takes the new rows, lists nothing and leaves the operation its one load. A head with no
// validation, or with one past its limit, needs a new one, which only that load gives.
//
// Its controls, in testdata/mutants, are policy-catch-up-loads-for-the-rows.patch and
// policy-catch-up-takes-a-validation-past-its-limit.patch.
func TestACatchUpAfterAnOwnersChangeLoadsOnlyForAValidation(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		ages  func(*testing.T, *revisionRig)
		lists int
	}{
		{"a validation in time", func(*testing.T, *revisionRig) {}, 0},
		{"no validation", func(t *testing.T, r *revisionRig) {
			t.Helper()
			if _, err := r.st.Pool.Exec(t.Context(), `update policy_head set validated_revision = null, validated_at = null where singleton`); err != nil {
				t.Fatal(err)
			}
		}, 1},
		{"a validation past its limit", func(_ *testing.T, r *revisionRig) { r.clock.Advance(policyrev.ValidationLimit) }, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			p, _ := convertedPair(t, r)
			removeUsePermits(t, r)
			row.ages(t, r)
			lists := r.secrets.Calls("list")
			if err := p.CatchUp(policy.OneCatchUp(t.Context())); err != nil {
				t.Fatalf("the catch-up after the owner's change = %v; want this process at the head", err)
			}
			if listed := r.secrets.Calls("list") - lists; listed != row.lists {
				t.Errorf("the catch-up listed the store %d times; want %d", listed, row.lists)
			}
			requireAtHead(t, r, p)
			if head := r.head(); head.ValidatedRevision != head.Revision || r.clock.Now().Sub(head.ValidatedAt) >= policyrev.ValidationLimit {
				t.Errorf("after the catch-up the head is revision %d, validated at %d on %s; want a validation of it in time", head.Revision, head.ValidatedRevision, head.ValidatedAt)
			}
		})
	}
}

// TestNoOperationWaitsForALoadOfTheHeadItNeeds: an owner's change moves the head past this process, whose own
// load begins at that head, takes the writer lock and waits for a store that does not answer. A call that
// needs the head, and a catch-up (CatchUp), which is what an approval or a release behind the head runs, go on
// under it all the same, since the load took it as it was recorded before
// it listed. The load is not ended: it validates the head once the store answers. One that is given up leaves
// this process at the head, and not at the revision before.
//
// Control: testdata/mutants/policy-load-lists-before-it-takes-the-head.patch, under which each operation waits
// until the test gives up.
func TestNoOperationWaitsForALoadOfTheHeadItNeeds(t *testing.T) {
	t.Parallel()
	call := func(ctx context.Context, p *policy.Current) error {
		_, err := p.AtHeadRevision(ctx)
		return err
	}
	catchUp := func(ctx context.Context, p *policy.Current) error { return p.CatchUp(policy.OneCatchUp(ctx)) }
	for _, row := range []struct {
		name    string
		operate func(context.Context, *policy.Current) error
		answers bool
	}{
		{"a call, and the store answers later", call, true},
		{"a call, and the store never answers", call, false},
		{"a catch-up, and the store answers later", catchUp, true},
		{"a catch-up, and the store never answers", catchUp, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
			loader := storeBrokerLoader(t, r, converting(t, 1, policytest.AppProfile(convertedApp), convertedApp))
			held := &heldStore{Store: loader.Store, entered: make(chan struct{}, 1), release: make(chan struct{})}
			loader.Store = held
			p, err := r.start(loader)
			if err != nil {
				t.Fatalf("the first load: %v", err)
			}
			removeUsePermits(t, r)
			r.clock.Advance(time.Minute)
			held.hold.Store(true)
			ctx := testwait.Context(t)
			loading, giveUp := context.WithCancel(ctx)
			defer giveUp()
			loaded := make(chan error, 1)
			go func() { loaded <- p.Refresh(loading) }()
			testwait.Receive(t, "the load to list the store with the writer lock held", held.entered)

			if err := row.operate(ctx, p); err != nil {
				t.Fatalf("the operation while the load waits for the store = %v; want it at the head", err)
			}
			requireAtHead(t, r, p)
			select {
			case err := <-loaded:
				t.Fatalf("the load answered %v before its store did; want it left to go on", err)
			default:
			}

			if !row.answers {
				giveUp()
				if err := testwait.Receive(t, "the load that was given up to answer", loaded); !errors.Is(err, context.Canceled) {
					t.Errorf("the load that was given up = %v; want its caller's own end", err)
				}
				requireAtHead(t, r, p)
				return
			}
			close(held.release)
			if err := testwait.Receive(t, "the load to answer", loaded); err != nil {
				t.Fatalf("the load once its store answered = %v", err)
			}
			requireAtHead(t, r, p)
			if head := r.head(); head.ValidatedRevision != head.Revision || !head.ValidatedAt.Equal(r.clock.Now()) {
				t.Errorf("after the load the head is revision %d, validated at %d on %s; want this load's own validation, at %s", head.Revision, head.ValidatedRevision, head.ValidatedAt, r.clock.Now())
			}
		})
	}
}

// loginRig is a process whose store holds the login LOGIN_KEY, with value stored in it, and a peer of it.
type loginRig struct {
	*revisionRig
	held    *heldStore
	later   *laterStore
	p, peer *policy.Current
}

const loginKey = "LOGIN_KEY"

func newLoginRig(t *testing.T, value string) *loginRig {
	t.Helper()
	r := &loginRig{revisionRig: newRevisionRig(t)}
	r.put(value)
	loader := r.loader
	r.later = &laterStore{Store: loader.Store}
	r.held = &heldStore{Store: r.later, entered: make(chan struct{}, 1), release: make(chan struct{})}
	loader.Store = r.held
	var err error
	if r.p, err = r.start(loader); err != nil {
		t.Fatalf("the first load: %v", err)
	}
	r.peer = r.current()
	r.clock.Advance(time.Minute)
	return r
}

// put stores a login made now, with value in it.
func (r *loginRig) put(value string) {
	stored := policytest.TypeSecret(loginKey, "ada@example.com", policy.TierAgent, policy.TypeGoogleLogin, value)
	created := r.clock.Now()
	stored.CreatedAt = &created
	r.secrets.Put(stored)
}

// remade has the peer commit a login made anew in place of the one before, with value in it.
func (r *loginRig) remade(t *testing.T, value string) {
	t.Helper()
	r.put(value)
	mustReread(t, r.peer, loginKey)
}

// TestALoadGivenUpAtTheHeadItTookIsMadeAgain: a peer commits a login made anew in place of one whose value
// did not decode. This process takes that head as it was recorded, in a load or in a reread that then fails,
// so nothing has read the new value and the name is still refused. No later operation reads it, since
// this process is at the head, so the process loads again at once and not a day later, at its next reload.
//
// Control: testdata/mutants/policy-failed-load-leaves-values-unread.patch.
func TestALoadGivenUpAtTheHeadItTookIsMadeAgain(t *testing.T) {
	t.Parallel()
	good := policytest.TypeValue(policy.TypeGoogleLogin)
	for _, row := range []struct {
		name string
		// fails has the process take the head the peer commits, in work that then fails.
		fails func(t *testing.T, r *loginRig)
	}{
		{"a load that is given up", func(t *testing.T, r *loginRig) {
			t.Helper()
			r.remade(t, good)
			r.held.hold.Store(true)
			ctx, giveUp := context.WithCancel(testwait.Context(t))
			defer giveUp()
			loaded := make(chan error, 1)
			go func() { loaded <- r.p.Refresh(ctx) }()
			testwait.Receive(t, "the load to list the store", r.held.entered)
			giveUp()
			if err := testwait.Receive(t, "the load that was given up to answer", loaded); !errors.Is(err, context.Canceled) {
				t.Fatalf("the load that was given up = %v; want its caller's own end", err)
			}
			testwait.Receive(t, "a second load to list the store", r.held.entered)
			close(r.held.release)
		}},
		{"a reread whose second description fails", func(t *testing.T, r *loginRig) {
			t.Helper()
			away := errors.New("fixture: the secret store does not answer")
			later := func() {
				r.remade(t, good)
				r.secrets.FailNext("describe", away)
			}
			r.later.later.Store(&later)
			if _, err := r.p.RefreshOne(t.Context(), loginKey); !errors.Is(err, away) {
				t.Fatalf("the reread = %v; want the store's own failure of its second description", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newLoginRig(t, undecodable)
			if _, serves := r.p.Get().Secrets[loginKey]; serves {
				t.Fatalf("the process serves %s, whose value does not decode; this test rests on it being refused", loginKey)
			}
			row.fails(t, r)
			if live, head := r.p.Get().Head.Revision, r.head().Revision; live != head {
				t.Fatalf("after the work that failed the process publishes revision %d; want the head's, %d", live, head)
			}
			testwait.Until(t, "the process to serve the login made anew", func() (map[string]policy.Refusal, bool) {
				set := r.p.Get()
				_, serves := set.Secrets[loginKey]
				return set.Refused, serves
			})
		})
	}
}

// TestACallGetsTheSetItsValueReadsLeave: a peer commits a login made anew, and a call of this process takes
// that head as it was recorded and then reads the new value. The set the call gets says of the login what
// that read found, as the set the process publishes then does.
//
// Control: testdata/mutants/policy-call-gets-the-set-before-its-values.patch.
func TestACallGetsTheSetItsValueReadsLeave(t *testing.T) {
	t.Parallel()
	good := policytest.TypeValue(policy.TypeGoogleLogin)
	for _, row := range []struct {
		name, was, is string
		serves        bool
	}{
		{"a value that decodes in place of one that did not", undecodable, good, true},
		{"a value that does not decode in place of one that did", good, undecodable, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newLoginRig(t, row.was)
			if _, serves := r.p.Get().Secrets[loginKey]; serves == row.serves {
				t.Fatalf("before the peer's commit the process serves %s: %t; this test rests on that changing", loginKey, serves)
			}
			r.remade(t, row.is)
			got, err := r.p.AtHeadRevision(t.Context())
			if err != nil {
				t.Fatalf("a call after the peer's commit: %v", err)
			}
			head := r.head().Revision
			for what, set := range map[string]*policy.Set{"the set the call got": got, "the set the process publishes": r.p.Get()} {
				if _, serves := set.Secrets[loginKey]; serves != row.serves || set.Head.Revision != head {
					t.Errorf("%s, at revision %d, serves %s: %t; want %t at the head's, %d", what, set.Head.Revision, loginKey, serves, row.serves, head)
				}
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
