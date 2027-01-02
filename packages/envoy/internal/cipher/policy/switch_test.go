package policy_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/testwait"
)

// headInMemory is a policy.Revisions with no database: one committed head, which activate moves as
// another process would. A load commits over it wherever its base is the head's, without the store's
// refusals of another generation, profiles file or configuration (store.CommitPolicyRevision).
type headInMemory struct {
	mu   sync.Mutex
	head policyrev.Head
}

func (h *headInMemory) PolicyHead(context.Context) (policyrev.Head, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.head, nil
}

func (h *headInMemory) PolicyIdentity(ctx context.Context) (policyrev.Head, error) {
	head, err := h.PolicyHead(ctx)
	head.Snapshot = nil
	return head, err
}

func (h *headInMemory) PolicyIdentityBeside(ctx context.Context) (policyrev.Head, error) {
	return h.PolicyIdentity(ctx)
}

func (h *headInMemory) CommitPolicyRevision(_ context.Context, candidate policyrev.Candidate) (policyrev.Head, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if candidate.Base != h.head.Revision {
		return policyrev.Head{}, policyrev.ErrHeadMoved
	}
	if candidate.SnapshotDigest != h.head.SnapshotDigest {
		h.commit(candidate)
	}
	if candidate.Full {
		h.head.ValidatedRevision, h.head.ValidatedAt = h.head.Revision, candidate.Started
	}
	return h.head, nil
}

// commit makes candidate the next revision. The caller holds mu.
func (h *headInMemory) commit(candidate policyrev.Candidate) {
	h.head.Revision++
	h.head.SnapshotDigest, h.head.Snapshot = candidate.SnapshotDigest, candidate.Snapshot
	h.head.ProfileGeneration, h.head.ProfileFileDigest = candidate.ProfileGeneration, candidate.ProfileFileDigest
	h.head.ConfigurationDigest, h.head.DescriptorVersion = candidate.ConfigurationDigest, candidate.DescriptorVersion
}

// recordOtherwise gives the head a digest that no load of this image makes of the sources it records.
func (h *headInMemory) recordOtherwise() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.head.SnapshotDigest = "sha256:counted-by-another-image"
}

func (h *headInMemory) activate(candidate policyrev.Candidate) { h.activateAt(candidate, time.Now()) }

// activateAt is activate of a candidate whose own load began at validated.
func (h *headInMemory) activateAt(candidate policyrev.Candidate, validated time.Time) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.commit(candidate)
	h.head.ValidatedRevision, h.head.ValidatedAt = h.head.Revision, validated
}

// heldStore is a secret store whose List, while hold is set, says it was entered and answers only
// once its context ends or release is closed. reading runs once, during the next Read. While reads is
// set, each Read waits for its context's end or for the channel's close.
type heldStore struct {
	secretstore.Store
	hold    atomic.Bool
	entered chan struct{}
	release chan struct{}
	reading atomic.Pointer[func()]
	reads   atomic.Pointer[chan struct{}]
}

func (s *heldStore) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	if s.hold.Load() {
		select {
		case s.entered <- struct{}{}:
		default:
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-s.release:
		}
	}
	return s.Store.List(ctx, prefix, opts)
}

func (s *heldStore) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	if reading := s.reading.Swap(nil); reading != nil {
		(*reading)()
	}
	if answers := s.reads.Load(); answers != nil {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-*answers:
		}
	}
	return s.Store.Read(ctx, source, opts)
}

// switchRig is a process that serves profile generation 1 from old and holds generation 2 prepared
// from next, a store of its own, with the head in memory. prepared is what it holds.
type switchRig struct {
	revisions          *headInMemory
	old                *heldStore
	oldSecrets, next   *memory.Store
	serving, candidate *policy.Current
	prepared           policyrev.Candidate
}

// newSwitchRig is the rig whose serving policy reloads every every on clk, the real clock for nil,
// and whose offer of the candidate withdraw takes back.
func newSwitchRig(t *testing.T, every time.Duration, clk clock.Clock, withdraw func(context.Context) error) *switchRig {
	t.Helper()
	r := &switchRig{revisions: &headInMemory{}}
	r.oldSecrets = memory.New(policytest.Secret("KEY", policy.OwnerShared, policy.TierAgent, "old"))
	r.next = memory.New(policytest.Secret("KEY", policy.OwnerShared, policy.TierAgent, "next"), policytest.Secret("OTHER", policy.OwnerShared, policy.TierAgent, "other"))
	r.old = &heldStore{Store: r.oldSecrets, entered: make(chan struct{}, 1), release: make(chan struct{})}
	var err error
	if r.serving, err = policy.NewCurrentOn(t.Context(), r.loader(t, 1, r.old), every, clk); err != nil {
		t.Fatalf("load the served policy: %v", err)
	}
	if r.candidate, err = policy.NewCandidateOn(t.Context(), r.loader(t, 2, r.next), nil); err != nil {
		t.Fatalf("load the candidate policy: %v", err)
	}
	r.prepared, _, _ = r.candidate.PreparedCandidate()
	r.serving.HoldCandidate(t.Context(), r.candidate, withdraw)
	return r
}

func (r *switchRig) loader(t *testing.T, generation int, store secretstore.Store) policy.Loader {
	t.Helper()
	loader := policytest.Loader(store)
	loader.Revisions = r.revisions
	loader.Configuration.StoreProvider, loader.Configuration.SourcePrefix = memory.Name, "memory:"+policytest.Prefix
	loader.Profiles = policytest.Profiles(t, fmt.Sprintf(`{"generation":%d,"profiles":[]}`, generation))
	return loader
}

// requireNext fails t unless set is of generation 2 and its values are read from that
// generation's own store.
func (r *switchRig) requireNext(t *testing.T, set *policy.Set, err error) {
	t.Helper()
	if err != nil || set.Head.ProfileGeneration != 2 {
		t.Fatalf("the operation after the activation = %+v, %v; want a set of generation 2", set, err)
	}
	if value, err := set.Store().Read(t.Context(), set.Secrets["KEY"].Source, secretstore.ReadOptions{}); err != nil || value != "next" {
		t.Fatalf("KEY read from the set's store = %q, %v; want the next generation's own value", value, err)
	}
}

// TestASwitchToAnOldActivationLoadsAtOnce: the activation stamps a validation as old as the reload's
// period, so a reload was late or this switch ended it. The process renews that validation with one
// full load, without the operation that switched waiting for it.
//
// Control: let the switch ask for no load, and the validation stays as the activation stamped it.
func TestASwitchToAnOldActivationLoadsAtOnce(t *testing.T) {
	t.Parallel()
	const every = 5 * time.Minute
	r := newSwitchRig(t, every, nil, nil)
	stamped := time.Now().Add(-every)
	lists := r.next.Calls("list")
	r.revisions.activateAt(r.prepared, stamped)
	set, err := r.serving.AtHeadGeneration(t.Context())
	r.requireNext(t, set, err)
	testwait.Until(t, "the switch's load to renew the validation", func() (int, bool) {
		head, _ := r.revisions.PolicyIdentity(t.Context())
		return r.next.Calls("list") - lists, head.ValidatedAt.After(stamped)
	})
	if listed := r.next.Calls("list") - lists; listed != 1 {
		t.Errorf("the switch listed the store %d times; want once", listed)
	}
}

// TestASwitchAddsNoLoadWhereTheReloadIsOnTime: a validation younger than the reload's period is
// renewed by the next reload in time, so the switch asks for no load beside it.
//
// Control: ask for one at a younger age, and the store is listed twice.
func TestASwitchAddsNoLoadWhereTheReloadIsOnTime(t *testing.T) {
	t.Parallel()
	const every = 5 * time.Minute
	clk := clocktest.New(time.Now())
	r := newSwitchRig(t, every, clk, nil)
	next := clk.Now().Add(every)
	clk.AwaitArmedAt(t, "the served policy's first reload", next)
	lists := r.next.Calls("list")
	r.revisions.activateAt(r.prepared, clk.Now().Add(time.Second-every))
	set, err := r.serving.AtHeadGeneration(t.Context())
	r.requireNext(t, set, err)
	clk.Advance(every)
	clk.AwaitArmedAt(t, "the reload after it", next.Add(every))
	if listed := r.next.Calls("list") - lists; listed != 1 {
		t.Errorf("the switch and the reload after it listed the store %d times; want the reload's one", listed)
	}
}

// fleet is the service that owns TEAM_KEY, which generation 2 of a besideRig registers and
// generation 1 does not, so generation 1 refuses the secret before it checks its key.
const fleet = "example-fleet"

// besideRig is a process that serves profile generation 1 and prepares generation 2 beside it from
// the one store both read, old, on clk. withdrawn counts what it took back of its offer.
type besideRig struct {
	*switchRig
	clk       *clocktest.Fake
	withdrawn atomic.Int64
}

func newBesideRig(t *testing.T) *besideRig {
	t.Helper()
	r := &besideRig{switchRig: &switchRig{revisions: &headInMemory{}}, clk: clocktest.New(time.Now())}
	r.oldSecrets = memory.New(policytest.Secret("KEY", policy.OwnerShared, policy.TierAgent, "key"), policytest.Secret("TEAM_KEY", fleet, policy.TierAgent, "team"))
	r.old = &heldStore{Store: r.oldSecrets, entered: make(chan struct{}, 1), release: make(chan struct{})}
	var err error
	if r.serving, err = policy.NewCurrentOn(t.Context(), r.loader(t, 1, r.old), 24*time.Hour, r.clk); err != nil {
		t.Fatalf("load the served policy: %v", err)
	}
	return r
}

// candidateBeside builds generation 2 beside served, or by a listing of its own for nil.
func (r *besideRig) candidateBeside(t *testing.T, served *policy.Current) *policy.Current {
	t.Helper()
	loader := r.loader(t, 2, r.old)
	loader.Configuration.RegisteredServices, loader.Beside = []string{fleet}, served
	candidate, err := policy.NewCandidateOn(testwait.Context(t), loader, r.clk)
	if err != nil {
		t.Fatalf("prepare the candidate: %v", err)
	}
	return candidate
}

func (r *besideRig) hold(t *testing.T) {
	t.Helper()
	r.serving.HoldCandidate(t.Context(), r.candidateBeside(t, r.serving), func(context.Context) error {
		r.withdrawn.Add(1)
		return nil
	})
}

// look runs the held candidate's next look and returns once it has ended.
func (r *besideRig) look(t *testing.T) {
	t.Helper()
	r.clk.AwaitArmedAt(t, "the candidate's next look", r.clk.Now().Add(policy.CandidateLook))
	r.clk.Advance(policy.CandidateLook)
	r.clk.AwaitArmedAt(t, "that look to end", r.clk.Now().Add(policy.CandidateLook))
}

func (r *besideRig) calls() (lists, describes int) {
	return r.oldSecrets.Calls("list"), r.oldSecrets.Calls("describe")
}

// TestAMountedCandidateListsNothing: a candidate beside the served policy is the one a listing of its
// own would make, with the head's own validation, and it is made with no List. It describes only the
// one source whose key the served policy never had to check. While neither the head nor its
// validation moves it asks the store nothing and its own validation stays where it was, however long
// it is mounted, and a later validation is taken over with no call.
//
// Control: have the candidate load instead of prepareBeside, and the store is listed at each look;
// date it at the look, and its validation moves with nothing listed.
func TestAMountedCandidateListsNothing(t *testing.T) {
	t.Parallel()
	r := newBesideRig(t)
	want, _, _ := r.candidateBeside(t, nil).PreparedCandidate()
	lists, describes := r.calls()
	r.hold(t)
	head, _ := r.revisions.PolicyIdentity(t.Context())
	held, at, _ := r.serving.CandidateIdentity()
	if held.SnapshotDigest != want.SnapshotDigest || held.Base != head.Revision || !held.Full || !held.Started.Equal(head.ValidatedAt) || !at.Equal(head.ValidatedAt) {
		t.Fatalf("the candidate = %+v prepared at %s; want the snapshot %s that a listing makes, over revision %d and with its validation of %s", held, at, want.SnapshotDigest, head.Revision, head.ValidatedAt)
	}
	for range 3 {
		r.look(t)
	}
	if listed, described := r.calls(); listed != lists || described != describes+1 {
		t.Fatalf("the mounted candidate listed the store %d times and described %d secrets; want none and TEAM_KEY alone", listed-lists, described-describes)
	}
	if _, again, _ := r.serving.CandidateIdentity(); !again.Equal(at) {
		t.Fatalf("after three looks at an unmoved head the candidate is validated at %s; want %s still", again, at)
	}

	if err := r.serving.Refresh(t.Context()); err != nil {
		t.Fatalf("the served policy's reload: %v", err)
	}
	lists, describes = r.calls()
	r.look(t)
	head, _ = r.revisions.PolicyIdentity(t.Context())
	if _, again, _ := r.serving.CandidateIdentity(); !again.After(at) || !again.Equal(head.ValidatedAt) {
		t.Errorf("after the reload the candidate is validated at %s; want the head's new %s", again, head.ValidatedAt)
	}
	if listed, described := r.calls(); listed != lists || described != describes || r.withdrawn.Load() != 0 {
		t.Errorf("a later validation cost %d lists and %d describes, and the offer was withdrawn %d times; want none of them", listed-lists, described-describes, r.withdrawn.Load())
	}
}

// TestAFailedLoadValidatesNoCandidate: a full load of the served policy that fails leaves the head's
// validation as old as it was, and the candidate's with it, so an activation is refused at the same
// age as an approval or a release is (policyrev.ValidationLimit; requests' own tests hold the refusal).
// The candidate stays offered, since what it was prepared from still stands.
//
// Control: date the candidate at its look, and it is younger than anything that listed the store.
func TestAFailedLoadValidatesNoCandidate(t *testing.T) {
	t.Parallel()
	r := newBesideRig(t)
	r.hold(t)
	r.look(t)
	before, at, _ := r.serving.CandidateIdentity()
	unanswered := errors.New("the store does not answer")
	r.oldSecrets.Fail("list", unanswered)
	if err := r.serving.Refresh(t.Context()); !errors.Is(err, unanswered) {
		t.Fatalf("the reload = %v; want the store's own failure", err)
	}
	r.look(t)
	head, _ := r.revisions.PolicyIdentity(t.Context())
	after, again, offered := r.serving.CandidateIdentity()
	if !head.ValidatedAt.Equal(at) || !again.Equal(at) || !after.Started.Equal(before.Started) {
		t.Errorf("after a failed load the head is validated at %s and the candidate at %s (started %s); want both at %s still", head.ValidatedAt, again, after.Started, at)
	}
	if !offered || after.SnapshotDigest != before.SnapshotDigest || r.withdrawn.Load() != 0 {
		t.Errorf("after a failed load the candidate = %+v, offered %t, withdrawn %d times; want the same one offered", after, offered, r.withdrawn.Load())
	}
}

// TestAValueCorrectedBesideAWaitingCandidateIsServedAfterTheSwitch: the candidate was prepared while
// APP_KEY held a value that does not decode, and its owner corrects the value while the candidate
// waits. A value moves no revision, so nothing prepares the candidate again. The process serves the
// corrected value under the policy it has, and goes on serving it once it switches. A value broken in
// the wait is refused after the switch, as it is before it.
//
// Control: have the switch take the candidate's own values (leave withOwnValues out), and the
// corrected value is refused and the broken one served.
func TestAValueCorrectedBesideAWaitingCandidateIsServedAfterTheSwitch(t *testing.T) {
	t.Parallel()
	decodes := policytest.TypeValue(policy.TypeGoogleLogin)
	for _, row := range []struct {
		name          string
		first, second string
		served        bool
	}{
		{"corrected", undecodable, decodes, true},
		{"broken", decodes, undecodable, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newBesideRig(t)
			requireAnswer := func(set *policy.Set, served bool) {
				t.Helper()
				if _, serves := set.Secrets["APP_KEY"]; serves != served {
					t.Fatalf("generation %d serves APP_KEY: %t; want %t (refused: %+v)", set.Head.ProfileGeneration, serves, served, set.Refused)
				}
				if !served {
					refusedAs(t, set, "APP_KEY", policy.ReasonValueMalformed)
				}
			}
			r.oldSecrets.Put(typeSecret("APP_KEY", policy.TypeGoogleLogin, row.first))
			if err := r.serving.Refresh(t.Context()); err != nil {
				t.Fatalf("the load that lists APP_KEY: %v", err)
			}
			requireAnswer(r.serving.Get(), !row.served)
			r.hold(t)

			r.oldSecrets.Put(typeSecret("APP_KEY", policy.TypeGoogleLogin, row.second))
			if _, err := r.serving.RefreshOne(t.Context(), "APP_KEY"); err != nil {
				t.Fatalf("the reread of APP_KEY: %v", err)
			}
			requireAnswer(r.serving.Get(), row.served)

			prepared, _, _ := r.serving.CandidateIdentity()
			r.revisions.activate(prepared)
			set, err := r.serving.AtHeadGeneration(t.Context())
			if err != nil || set.Head.ProfileGeneration != 2 {
				t.Fatalf("the operation after the activation = %+v, %v; want a set of generation 2", set, err)
			}
			requireAnswer(set, row.served)
		})
	}
}

// TestAValueCorrectedForTheCandidateAloneIsReadAtTheSwitch: APP_KEY belongs to a service that only
// generation 2 registers, so generation 1 refuses the secret and reads no value of it. The candidate was
// prepared while the value did not decode, and its owner corrects it while the candidate waits. Neither
// the head nor its validation moves for that. The process reads it again as it switches, and not first at
// its next reload, which is a day away here.
//
// Control: testdata/mutants/policy-switch-leaves-a-refused-value.patch.
func TestAValueCorrectedForTheCandidateAloneIsReadAtTheSwitch(t *testing.T) {
	t.Parallel()
	r := newBesideRig(t)
	stored := func(value string) memory.Secret {
		return policytest.TypeSecret("APP_KEY", fleet, policy.TierAgent, policy.TypeGoogleLogin, value)
	}
	r.oldSecrets.Put(stored(undecodable))
	if err := r.serving.Refresh(t.Context()); err != nil {
		t.Fatalf("the load that lists APP_KEY: %v", err)
	}
	r.hold(t)
	r.oldSecrets.Put(stored(policytest.TypeValue(policy.TypeGoogleLogin)))
	lists, _ := r.calls()
	prepared, _, _ := r.serving.CandidateIdentity()
	r.revisions.activate(prepared)
	if set, err := r.serving.AtHeadGeneration(t.Context()); err != nil || set.Head.ProfileGeneration != 2 {
		t.Fatalf("the operation after the activation = %+v, %v; want a set of generation 2", set, err)
	}
	testwait.Until(t, "the process to serve the corrected value", func() (map[string]policy.Refusal, bool) {
		set := r.serving.Get()
		_, serves := set.Secrets["APP_KEY"]
		return set.Refused, serves
	})
	if listed, _ := r.calls(); listed-lists != 1 {
		t.Errorf("the switch listed the store %d times; want once", listed-lists)
	}
}

// TestACandidateIsPreparedOnlyFromTheVeryPolicyTheHeadNames: a revision's number alone does not say
// that the served policy is the head's. Where the head is of another snapshot, generation, profile
// file or configuration than the served policy at that number, as after a database restored from a
// copy, no candidate is prepared from what the served policy observed, and the store is not asked.
//
// Control: compare the revision alone, and each such row prepares a candidate.
func TestACandidateIsPreparedOnlyFromTheVeryPolicyTheHeadNames(t *testing.T) {
	t.Parallel()
	r := newBesideRig(t)
	served, _ := r.revisions.PolicyHead(t.Context())
	loader := r.loader(t, 2, r.old)
	loader.Configuration.RegisteredServices, loader.Beside = []string{fleet}, r.serving
	for _, row := range []struct {
		name     string
		change   func(*policyrev.Head)
		prepares bool
	}{
		{"another snapshot", func(h *policyrev.Head) { h.SnapshotDigest = "sha256:other" }, false},
		{"another generation", func(h *policyrev.Head) { h.ProfileGeneration = 7 }, false},
		{"another profile file", func(h *policyrev.Head) { h.ProfileFileDigest = "sha256:other" }, false},
		{"another configuration", func(h *policyrev.Head) { h.ConfigurationDigest = "sha256:other" }, false},
		{"the served policy's own", func(*policyrev.Head) {}, true},
	} {
		head := served
		row.change(&head)
		r.revisions.mu.Lock()
		r.revisions.head = head
		r.revisions.mu.Unlock()
		lists, describes := r.calls()
		candidate, err := policy.NewCandidateOn(t.Context(), loader, r.clk)
		if (err == nil) != row.prepares || (candidate != nil) != row.prepares {
			t.Errorf("%s: a candidate beside the served policy = %v, %v; want one prepared: %t", row.name, candidate, err, row.prepares)
		}
		listed, described := r.calls()
		if listed != lists || !row.prepares && described != describes {
			t.Errorf("%s: preparing listed the store %d times and described %d secrets; want no list, and no secret where none is prepared", row.name, listed-lists, described-describes)
		}
	}
}

// TestACandidateIsPreparedAndSwitchedToWhileTheStoreStalls: a reload of the served policy holds the
// writer lock for a List that does not answer. The process goes on serving the old policy, prepares
// the next one all the same, and switches to it with no List.
//
// Control: have the candidate read the served policy under its writer lock, or list, and its
// preparation waits until the test gives up.
func TestACandidateIsPreparedAndSwitchedToWhileTheStoreStalls(t *testing.T) {
	t.Parallel()
	r := newBesideRig(t)
	ctx := testwait.Context(t)
	r.old.hold.Store(true)
	reloaded := make(chan error, 1)
	go func() { reloaded <- r.serving.Refresh(ctx) }()
	testwait.Receive(t, "the served policy's reload to list its store", r.old.entered)
	lists, _ := r.calls()

	r.hold(t)
	if set, err := r.serving.AtHeadGeneration(ctx); err != nil || set.Head.ProfileGeneration != 1 || set.Secrets["KEY"].Tier != policy.TierAgent {
		t.Fatalf("before the activation an operation is decided by %+v, %v; want the served policy", set, err)
	}
	prepared, _, _ := r.serving.CandidateIdentity()
	r.revisions.activateAt(prepared, r.clk.Now())
	set, err := r.serving.AtHeadGeneration(ctx)
	if err != nil || set.Head.ProfileGeneration != 2 {
		t.Fatalf("after it an operation is decided by %+v, %v; want generation 2", set, err)
	}
	if _, served := set.Secrets["TEAM_KEY"]; !served {
		t.Error("the policy switched to does not serve TEAM_KEY, whose owner only it registers")
	}
	if listed, _ := r.calls(); listed != lists {
		t.Errorf("the switch listed the store %d times; want none", listed-lists)
	}
	if err := testwait.Receive(t, "the ended reload to answer", reloaded); !errors.Is(err, policy.ErrPolicyStale) {
		t.Errorf("the reload the switch ended = %v; want policy.ErrPolicyStale", err)
	}
}

func TestOperationRefusesTheServedGenerationAfterTheHeadIsRestored(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r := newSwitchRig(t, time.Hour, nil, nil)
	first, err := r.revisions.PolicyHead(ctx)
	if err != nil || first.ProfileGeneration != 1 || first.Revision == 0 {
		t.Fatalf("initial committed head = %+v, %v; want generation 1", first, err)
	}
	r.revisions.activate(r.prepared)
	second, err := r.serving.AtHeadGeneration(ctx)
	r.requireNext(t, second, err)
	if holds, err := r.serving.HoldsGeneration(ctx, second.Head); err != nil || !holds {
		t.Fatalf("generation 2 still holds after activation = %t, %v; want true", holds, err)
	}

	r.revisions.mu.Lock()
	r.revisions.head = first
	r.revisions.mu.Unlock()
	if got, err := r.serving.AtHeadGeneration(ctx); got != nil || !errors.Is(err, policy.ErrPolicyStale) {
		t.Errorf("decision with restored generation 1 and served generation 2 = %v, %v; want ErrPolicyStale", got != nil, err)
	}
	if holds, err := r.serving.HoldsGeneration(ctx, second.Head); err != nil || holds {
		t.Errorf("a decision under generation 2 still holds after restore = %t, %v; want false", holds, err)
	}
	if got := r.serving.Get(); got != second {
		t.Errorf("the process switched back to generation %d; want its published generation 2", got.Head.ProfileGeneration)
	}
}

// TestAnOwnersChangeSupersedesThePreparedCandidate: a reread of a changed secret moves the head to a
// revision no full load has validated. The candidate is not prepared from it: it stays the one of the
// revision before, which an activation refuses (policyrev.ErrHeadMoved). Once a reload has validated
// the head, the offer is withdrawn and the candidate of the new revision takes its place.
//
// Control: prepare from an unvalidated head, and the first look already replaces the candidate.
func TestAnOwnersChangeSupersedesThePreparedCandidate(t *testing.T) {
	t.Parallel()
	r := newBesideRig(t)
	r.hold(t)
	first, _, _ := r.serving.CandidateIdentity()
	r.oldSecrets.Put(policytest.Secret("KEY", policy.OwnerShared, policy.TierHuman, "key"))
	if _, err := r.serving.RefreshOne(t.Context(), "KEY"); err != nil {
		t.Fatalf("the reread of KEY: %v", err)
	}
	head, _ := r.revisions.PolicyIdentity(t.Context())
	if head.Revision == first.Base || head.ValidatedRevision == head.Revision {
		t.Fatalf("the reread left the head %+v; want a later revision, not validated", head)
	}
	r.look(t)
	if held, _, offered := r.serving.CandidateIdentity(); !offered || held.SnapshotDigest != first.SnapshotDigest || held.Base != first.Base || r.withdrawn.Load() != 0 {
		t.Fatalf("over an unvalidated head the candidate = %+v, offered %t, withdrawn %d times; want the one of revision %d kept", held, offered, r.withdrawn.Load(), first.Base)
	}

	if err := r.serving.Refresh(t.Context()); err != nil {
		t.Fatalf("the served policy's reload: %v", err)
	}
	r.look(t)
	second, _, offered := r.serving.CandidateIdentity()
	if !offered || second.Base != head.Revision || second.SnapshotDigest == first.SnapshotDigest || r.withdrawn.Load() != 1 {
		t.Fatalf("over the validated head the candidate = %+v, offered %t, withdrawn %d times; want the one of revision %d, offered once the first was withdrawn", second, offered, r.withdrawn.Load(), head.Revision)
	}
	r.revisions.activateAt(second, r.clk.Now())
	if set, err := r.serving.AtHeadGeneration(t.Context()); err != nil || set.Head.ProfileGeneration != 2 || set.Secrets["KEY"].Tier != policy.TierHuman {
		t.Errorf("after the activation an operation is decided by %+v, %v; want generation 2 with the owner's change", set, err)
	}
}

// TestACandidateOfItsOwnStoreListsAgainOnlyWhenAsked: nothing else lists the store of such a
// candidate, so it lists it again for an activation that needs it, and no sooner than PrepareEvery
// after the last time.
//
// Control: list again whether or not it is asked, and the first look past PrepareEvery lists.
func TestACandidateOfItsOwnStoreListsAgainOnlyWhenAsked(t *testing.T) {
	t.Parallel()
	r := newSwitchRig(t, 24*time.Hour, nil, nil)
	clk := clocktest.New(time.Now())
	var asked atomic.Bool
	loader := r.loader(t, 2, r.next)
	loader.ListAgain = func(context.Context) bool { return asked.Load() }
	candidate, err := policy.NewCandidateOn(t.Context(), loader, clk)
	if err != nil {
		t.Fatalf("load the candidate policy: %v", err)
	}
	r.serving.HoldCandidate(t.Context(), candidate, nil)
	lists := r.next.Calls("list")
	after := func(when string, d time.Duration, want int) {
		t.Helper()
		clk.AwaitArmedAt(t, "the candidate's next look", clk.Now().Add(policy.CandidateLook))
		clk.Advance(d)
		clk.AwaitArmedAt(t, "that look to end", clk.Now().Add(policy.CandidateLook))
		if listed := r.next.Calls("list") - lists; listed != want {
			t.Fatalf("%s the candidate had listed its store %d times again; want %d", when, listed, want)
		}
	}
	after("with nothing asking for it", 2*policy.PrepareEvery, 0)
	asked.Store(true)
	after("once an activation asked", policy.CandidateLook, 1)
	after("at the next look", policy.CandidateLook, 1)
	after("a further PrepareEvery on", policy.PrepareEvery, 2)
}

// TestTriesCountAfreshUnderEachPolicy: an operation is decided a bounded number of times under one
// policy, and afresh under the one this process switches to, so the decision an activation overtook
// counts for nothing.
func TestTriesCountAfreshUnderEachPolicy(t *testing.T) {
	t.Parallel()
	r := newSwitchRig(t, 24*time.Hour, nil, nil)
	first := r.serving.Get()
	r.revisions.activate(r.prepared)
	second, err := r.serving.AtHeadGeneration(t.Context())
	r.requireNext(t, second, err)
	var tries policy.Tries
	for i, row := range []struct {
		set  *policy.Set
		want bool
	}{{first, true}, {first, true}, {first, true}, {second, true}, {second, true}, {second, true}, {second, false}} {
		if got := tries.Under(row.set); got != row.want {
			t.Fatalf("decision %d, under generation %d = %t; want %t", i+1, row.set.Head.ProfileGeneration, got, row.want)
		}
	}
}

// TestASwitchEndsALoadOfThePolicyItLeaves: a reload of the served policy holds the writer lock for
// a List that does not answer when the next generation activates. An operation that meets the new
// head ends that List and switches, the set before it learns that its policy passed, and the reload
// answers that its policy is stale and not that its caller went away.
//
// Control: take endPassed out of SelectPrepared, and the operation waits for the List until the
// test gives up.
func TestASwitchEndsALoadOfThePolicyItLeaves(t *testing.T) {
	t.Parallel()
	r := newSwitchRig(t, 24*time.Hour, nil, nil)
	ctx, before := testwait.Context(t), r.serving.Get()
	r.old.hold.Store(true)
	reloaded := make(chan error, 1)
	go func() { reloaded <- r.serving.Refresh(ctx) }()
	testwait.Receive(t, "the served policy's reload to list its store", r.old.entered)

	r.revisions.activate(r.prepared)
	set, err := r.serving.AtHeadGeneration(ctx)
	r.requireNext(t, set, err)
	select {
	case <-before.Passed():
	default:
		t.Error("the set before the switch does not say its policy passed")
	}
	if err := testwait.Receive(t, "the ended reload to answer", reloaded); !errors.Is(err, policy.ErrPolicyStale) || errors.Is(err, context.Canceled) {
		t.Errorf("the ended reload answered %v; want policy.ErrPolicyStale and no cancelled context", err)
	}
}

// TestAReloadASwitchEndedLogsNoFailure: the background reload a switch ends is no failed load, so
// it writes no LoadFailedMessage, and the next tick loads the store of the policy switched to.
//
//nolint:paralleltest // it captures the process's default logger, whose records are every test's that logs meanwhile (policytest.CaptureLog, log.SetFlags).
func TestAReloadASwitchEndedLogsNoFailure(t *testing.T) {
	logged := policytest.CaptureLog(t)
	clk := clocktest.New(time.Now())
	r := newSwitchRig(t, time.Minute, clk, nil)
	clk.AwaitArmedAt(t, "the served policy's first reload", clk.Now().Add(time.Minute))
	r.old.hold.Store(true)
	clk.Advance(time.Minute)
	testwait.Receive(t, "the background reload to list its store", r.old.entered)
	armed := clk.Arms()

	r.revisions.activate(r.prepared)
	set, err := r.serving.AtHeadGeneration(testwait.Context(t))
	r.requireNext(t, set, err)
	clk.AwaitArmedWhere(t, "the ended reload to arm its next tick alone", func(pending []time.Time) bool {
		return clk.Arms() > armed && len(pending) == 1
	})
	lists := r.next.Calls("list")
	clk.Advance(time.Minute)
	testwait.Until(t, "the next reload to list the store of the policy switched to", func() (int, bool) {
		n := r.next.Calls("list")
		return n, n > lists
	})
	if strings.Contains(logged.String(), policy.LoadFailedMessage) {
		t.Errorf("the switch logged %q for the reload it ended:\n%s", policy.LoadFailedMessage, logged)
	}
}

// TestASwitchToALaterRevisionAsksTheStoreNothing: another process reread one changed secret of the new
// generation before this one switched, so the head is a later revision than the candidate this process
// holds, and the secret store is down. The switch takes that secret as the head recorded it, asks the
// store nothing and spends no catch-up, so an operation that needs no value goes on under the policy at the
// head. Where the record does not make the head's own digest, as one another image wrote, the switch
// describes that one secret and commits what it finds. Neither validates anything: an operation that needs
// the head's full validation takes its one List.
//
// Control: testdata/mutants/policy-switch-asks-the-store.patch.
func TestASwitchToALaterRevisionAsksTheStoreNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		// otherwise is whether the head's digest is not the one this image makes of its record, and
		// describes how many secrets the switch then asks the store for.
		otherwise bool
		describes int
	}{
		{"the store is down", false, 0},
		{"another image counted the record", true, 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newSwitchRig(t, 24*time.Hour, nil, nil)
			r.revisions.activate(r.prepared)
			peer, err := policy.NewCurrentOn(t.Context(), r.loader(t, 2, r.next), 24*time.Hour, nil)
			if err != nil {
				t.Fatalf("load the peer's policy: %v", err)
			}
			r.next.Put(policytest.Secret("KEY", policy.OwnerShared, policy.TierHuman, "next"))
			if _, err := peer.RefreshOne(t.Context(), "KEY"); err != nil {
				t.Fatalf("the peer's reread of KEY: %v", err)
			}
			head, _ := r.revisions.PolicyIdentity(t.Context())
			if head.SnapshotDigest == r.prepared.SnapshotDigest || head.ValidatedRevision == head.Revision {
				t.Fatalf("the peer's reread left the head %+v; want a later revision, not validated", head)
			}
			want := head.Revision
			if row.otherwise {
				r.revisions.recordOtherwise()
				want++
			} else {
				for _, call := range []string{"list", "describe", "read"} {
					r.next.Fail(call, errors.New("the secret store is down"))
				}
			}

			ctx := policy.OneCatchUp(t.Context())
			lists, describes := r.next.Calls("list"), r.next.Calls("describe")
			set, err := r.serving.AtHeadGeneration(ctx)
			if err != nil || set.Head.ProfileGeneration != 2 || set.Head.Revision != want || set.Secrets["KEY"].Tier != policy.TierHuman {
				t.Fatalf("the operation after the activation = %+v, %v; want revision %d of generation 2, with KEY at tier %q", set, err, want, policy.TierHuman)
			}
			if listed, described := r.next.Calls("list")-lists, r.next.Calls("describe")-describes; listed != 0 || described != row.describes {
				t.Fatalf("the switch listed the store %d times and described %d secrets; want none and %d", listed, described, row.describes)
			}
			for _, call := range []string{"list", "describe", "read"} {
				r.next.Fail(call, nil)
			}
			r.requireNext(t, set, err)
			lists = r.next.Calls("list")
			if err := r.serving.CatchUp(ctx); err != nil {
				t.Fatalf("the catch-up of an operation that needs a full validation = %v; want its budget unspent", err)
			}
			if listed := r.next.Calls("list") - lists; listed != 1 {
				t.Fatalf("that catch-up listed the store %d times; want once", listed)
			}
		})
	}
}

// TestASwitchWaitsForNoStoreThatDoesNotAnswer: the revision this process switches to has a new secret
// whose value the store does not answer. The operation that switches waits for it two seconds, and goes on
// under the policy at the head. The value is read once the store answers again, by the load that the switch
// asks for, and not first at the next reload, which is a day away here.
//
// Control: testdata/mutants/policy-switch-waits-for-a-value.patch.
func TestASwitchWaitsForNoStoreThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	r := newBesideRig(t)
	r.hold(t)
	prepared, _, _ := r.serving.CandidateIdentity()
	r.revisions.activateAt(prepared, r.clk.Now())
	loader := r.loader(t, 2, r.oldSecrets)
	loader.Configuration.RegisteredServices = []string{fleet}
	peer, err := policy.NewCurrentOn(t.Context(), loader, 24*time.Hour, nil)
	if err != nil {
		t.Fatalf("load the peer's policy: %v", err)
	}
	r.oldSecrets.Put(policytest.TypeSecret("APP_KEY", fleet, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
	if _, err := peer.RefreshOne(t.Context(), "APP_KEY"); err != nil {
		t.Fatalf("the peer's reread of APP_KEY: %v", err)
	}
	head, _ := r.revisions.PolicyIdentity(t.Context())

	answers := make(chan struct{})
	r.old.reads.Store(&answers)
	ctx := testwait.Context(t)
	type answered struct {
		set *policy.Set
		err error
	}
	operation := make(chan answered, 1)
	begun := r.clk.Now()
	go func() {
		set, err := r.serving.AtHeadGeneration(ctx)
		operation <- answered{set, err}
	}()
	r.clk.AwaitArmedAt(t, "the end of the time the switch waits for the value", begun.Add(2*time.Second))
	r.clk.Advance(2 * time.Second)
	got := testwait.Receive(t, "the operation to go on", operation)
	if got.err != nil || got.set.Head.Revision != head.Revision {
		t.Fatalf("the operation after the activation = %+v, %v; want revision %d", got.set, got.err, head.Revision)
	}
	close(answers)
	testwait.Until(t, "the process to serve the new secret", func() (map[string]policy.Refusal, bool) {
		set := r.serving.Get()
		_, serves := set.Secrets["APP_KEY"]
		return set.Refused, serves
	})
}

// TestAReplacedCandidateIsWithdrawnFirst: a load of the held candidate that finds another snapshot
// takes back the process's offer before it replaces the candidate, and the process offers nothing
// meanwhile. Where an activation had counted the offer, the load replaces nothing, and the process
// switches to the candidate it still holds with no List.
//
// Control: replace the candidate before withdraw runs, and an activation that counted it finds a
// process that no longer holds it.
func TestAReplacedCandidateIsWithdrawnFirst(t *testing.T) {
	t.Parallel()
	for _, counted := range []bool{false, true} {
		t.Run(fmt.Sprintf("an activation counted it=%t", counted), func(t *testing.T) {
			t.Parallel()
			var r *switchRig
			withdrawn := 0
			r = newSwitchRig(t, 24*time.Hour, nil, func(context.Context) error {
				withdrawn++
				if _, _, offered := r.serving.CandidateIdentity(); offered {
					t.Error("the process offers its candidate while a load replaces it")
				}
				if held, _, _ := r.candidate.PreparedCandidate(); held.SnapshotDigest != r.prepared.SnapshotDigest {
					t.Error("the load replaced the candidate before it was withdrawn")
				}
				if counted {
					r.revisions.activate(r.prepared)
				}
				return nil
			})
			r.next.Put(policytest.Secret("ADDED", policy.OwnerShared, policy.TierAgent, "added"))
			err := r.candidate.Refresh(t.Context())
			held, _, offered := r.serving.CandidateIdentity()
			if withdrawn != 1 || !offered {
				t.Fatalf("the load withdrew the offer %d times and left it offered=%t; want once, and offered again", withdrawn, offered)
			}
			if !counted {
				if err != nil || held.SnapshotDigest == r.prepared.SnapshotDigest {
					t.Fatalf("the load = %v, holding snapshot %s; want the new one held", err, held.SnapshotDigest)
				}
				return
			}
			if err == nil || held.SnapshotDigest != r.prepared.SnapshotDigest {
				t.Fatalf("the load = %v, holding snapshot %s; want it refused and the activated one held", err, held.SnapshotDigest)
			}
			lists := r.next.Calls("list")
			set, err := r.serving.AtHeadGeneration(t.Context())
			r.requireNext(t, set, err)
			if listed := r.next.Calls("list") - lists; listed != 0 {
				t.Fatalf("the switch listed the store %d times; want none", listed)
			}
		})
	}
}

// TestACatchUpDoesNotWaitToRecordTheValuesItRead: an operation's catch-up load has published its
// set when it reads the values the set calls for, so where a reload takes the writer lock meanwhile
// and sits on a store that does not answer, the operation goes on and leaves the values unrecorded.
//
// Control: have CatchUp wait for the lock to record them, and it answers only once the reload does.
func TestACatchUpDoesNotWaitToRecordTheValuesItRead(t *testing.T) {
	t.Parallel()
	r := newSwitchRig(t, 24*time.Hour, nil, nil)
	peer, err := policy.NewCurrentOn(t.Context(), r.loader(t, 1, r.oldSecrets), 24*time.Hour, nil)
	if err != nil {
		t.Fatalf("load the peer's policy: %v", err)
	}
	r.oldSecrets.Put(policytest.TypeSecret("LOGIN_KEY", "ada@example.com", policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
	if err := peer.Refresh(t.Context()); err != nil {
		t.Fatalf("the peer's load: %v", err)
	}

	ctx := testwait.Context(t)
	reloaded := make(chan error, 1)
	reading := func() {
		r.old.hold.Store(true)
		go func() { reloaded <- r.serving.Refresh(ctx) }()
		testwait.Receive(t, "the reload to list its store with the writer lock held", r.old.entered)
	}
	r.old.reading.Store(&reading)
	testwait.Returns(t, "the catch-up while a reload holds the writer lock", func() {
		if err := r.serving.CatchUp(policy.OneCatchUp(ctx)); err != nil {
			t.Errorf("the catch-up = %v; want the head published", err)
		}
	})
	if r.old.reading.Load() != nil {
		t.Fatal("the catch-up read no value, so nothing held the writer lock against it")
	}
	if _, served := r.serving.Get().Secrets["LOGIN_KEY"]; !served {
		t.Error("the catch-up did not publish the secret the peer's revision added")
	}
	close(r.old.release)
	if err := testwait.Receive(t, "the reload to answer", reloaded); err != nil {
		t.Errorf("the reload once its store answered = %v", err)
	}
}
