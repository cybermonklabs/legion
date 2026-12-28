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
	"github.com/sjawhar/envoy/internal/cipher/cedarsource"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/testwait"
)

// headInMemory is a policy.Revisions with no database: one committed head, which activate moves as
// another process would, and the receipt of the last activation. A load commits over it wherever its
// base is the head's, without the store's refusals of another generation, profiles file or
// configuration (store.CommitPolicyRevision).
type headInMemory struct {
	mu              sync.Mutex
	head, activated policyrev.Head
	unreceipted     atomic.Pointer[error]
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
	h.activated = h.head
	h.activated.Snapshot, h.activated.ValidatedRevision, h.activated.ValidatedAt = nil, 0, time.Time{}
}

// ActivatedRevision answers the last activation where it is generation's, or fails with what unreceipted
// holds.
func (h *headInMemory) ActivatedRevision(_ context.Context, generation int64) (policyrev.Head, bool, error) {
	if unreceipted := h.unreceipted.Load(); unreceipted != nil {
		return policyrev.Head{}, false, *unreceipted
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.activated, h.activated.Revision != 0 && h.activated.ProfileGeneration == generation, nil
}

// heldStore is a secret store whose List, while hold is set, says it was entered and answers only
// once its context ends or release is closed, and whose Describe does the same while describes is set.
// reading runs once, during the next Read, and describing once, during the next Describe, which answers its
// error. While reads is set, each Read waits for its context's end or for the channel's close.
type heldStore struct {
	secretstore.Store
	hold       atomic.Bool
	describes  atomic.Bool
	entered    chan struct{}
	release    chan struct{}
	reading    atomic.Pointer[func()]
	describing atomic.Pointer[func() error]
	reads      atomic.Pointer[chan struct{}]
}

// wait says that a call was entered, and answers once release is closed, or ctx's error once it ends.
func (s *heldStore) wait(ctx context.Context) error {
	select {
	case s.entered <- struct{}{}:
	default:
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.release:
		return nil
	}
}

func (s *heldStore) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	if s.hold.Load() {
		if err := s.wait(ctx); err != nil {
			return nil, err
		}
	}
	return s.Store.List(ctx, prefix, opts)
}

func (s *heldStore) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	if describing := s.describing.Swap(nil); describing != nil {
		if err := (*describing)(); err != nil {
			return secretstore.Listing{}, err
		}
	}
	if s.describes.Load() {
		if err := s.wait(ctx); err != nil {
			return secretstore.Listing{}, err
		}
	}
	return s.Store.Describe(ctx, id, opts)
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
// from next, a store of its own that it reads through nextHeld, with the head in memory. prepared is
// what it holds. rows is the policy store every process of the rig reads, and nil where they read none.
type switchRig struct {
	revisions          *headInMemory
	old, nextHeld      *heldStore
	oldSecrets, next   *memory.Store
	serving, candidate *policy.Current
	prepared           policyrev.Candidate
	rows               *comparedPolicies
}

// newSwitchRig is the rig whose serving policy reloads every every on clk, the real clock for nil,
// and whose offer of the candidate withdraw takes back.
func newSwitchRig(t *testing.T, every time.Duration, clk clock.Clock, withdraw func(context.Context) error) *switchRig {
	t.Helper()
	return newSwitchRigOver(t, nil, every, clk, withdraw)
}

// newSwitchRigOver is newSwitchRig whose processes read the policy store rows.
func newSwitchRigOver(t *testing.T, rows *comparedPolicies, every time.Duration, clk clock.Clock, withdraw func(context.Context) error) *switchRig {
	t.Helper()
	r := &switchRig{revisions: &headInMemory{}, rows: rows}
	r.oldSecrets = memory.New(policytest.Secret("KEY", policy.OwnerShared, policy.TierAgent, "old"))
	r.next = memory.New(policytest.Secret("KEY", policy.OwnerShared, policy.TierAgent, "next"), policytest.Secret("OTHER", policy.OwnerShared, policy.TierAgent, "other"))
	r.old = &heldStore{Store: r.oldSecrets, entered: make(chan struct{}, 1), release: make(chan struct{})}
	r.nextHeld = &heldStore{Store: r.next, entered: make(chan struct{}, 1), release: make(chan struct{})}
	var err error
	if r.serving, err = policy.NewCurrentOn(t.Context(), r.loader(t, 1, r.old), every, clk); err != nil {
		t.Fatalf("load the served policy: %v", err)
	}
	if r.candidate, err = policy.NewCandidateOn(t.Context(), r.loader(t, 2, r.nextHeld), nil); err != nil {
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
	if r.rows != nil {
		loader.Policies, loader.Converted = r.rows, r.rows.Converted
	}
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

// TestALateReportOfABadValueRefusesNothingAfterASwitch: a release under the old policy read APP_KEY, and its
// mint refused the value. The process switches to a policy of another secret store before the report is
// weighed, whether before the release sent it or while it waited for the writer lock. The new store keeps a
// good APP_KEY at the same source and the same version, which is served on. A report from under the new
// policy does refuse it, so the first report was weighed.
//
// Control: testdata/mutants/policy-switch-takes-a-report-of-the-old-store.patch.
func TestALateReportOfABadValueRefusesNothingAfterASwitch(t *testing.T) {
	t.Parallel()
	r := &switchRig{revisions: &headInMemory{}}
	storeOf := func(key string) *memory.Store {
		return memory.New(policytest.Secret("KEY", policy.OwnerShared, policy.TierAgent, key),
			policytest.TypeSecret("APP_KEY", "ada@example.com", policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
	}
	r.oldSecrets, r.next = storeOf("old"), storeOf("next")
	var err error
	if r.serving, err = policy.NewCurrentOn(t.Context(), r.loader(t, 1, r.oldSecrets), 24*time.Hour, nil); err != nil {
		t.Fatalf("load the served policy: %v", err)
	}
	if r.candidate, err = policy.NewCandidateOn(t.Context(), r.loader(t, 2, r.next), nil); err != nil {
		t.Fatalf("load the candidate policy: %v", err)
	}
	r.prepared, _, _ = r.candidate.PreparedCandidate()
	r.serving.HoldCandidate(t.Context(), r.candidate, nil)
	late := valueUnder(r.serving.Get(), "APP_KEY")
	r.revisions.activate(r.prepared)
	set, err := r.serving.AtHeadGeneration(t.Context())
	r.requireNext(t, set, err)
	now := valueUnder(set, "APP_KEY")
	if now.Source != late.Source || now.Version != late.Version || set.SharesInputs(late.Set) {
		t.Fatalf("APP_KEY is served from %q at version %q after %q at %q; want the same two, of another store", now.Source, now.Version, late.Source, late.Version)
	}

	bad := errors.New("the stored value does not parse")
	r.serving.RefuseValue(t.Context(), late, bad)
	if _, serves := r.serving.Get().Secrets["APP_KEY"]; !serves {
		t.Error("a late report of the old store's APP_KEY took the new store's out of service")
	}
	r.serving.RefuseValue(t.Context(), now, bad)
	if _, serves := r.serving.Get().Secrets["APP_KEY"]; serves {
		t.Error("a report of the APP_KEY served now left it served")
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

// comparedPolicies is the policy source of a store that holds no row and records no conversion. Its
// Convert, the comparison every conversion rests on, fails with the error fails holds, and moves nothing
// where it holds none. Its At and its Converted fail with what unread and unrecorded hold.
type comparedPolicies struct {
	cedarsource.Source
	fails, unread, unrecorded atomic.Pointer[error]
}

func (p *comparedPolicies) At(_ context.Context, revision int64) (policy.CredentialPolicies, error) {
	if unread := p.unread.Load(); unread != nil {
		return nil, *unread
	}
	return p.Of(revision, policyrev.Rows{})
}

func (p *comparedPolicies) Converted(context.Context) (bool, error) {
	if unrecorded := p.unrecorded.Load(); unrecorded != nil {
		return false, *unrecorded
	}
	return false, nil
}

func (p *comparedPolicies) Convert(context.Context, *policy.Set) (*policyrev.PolicyChange, error) {
	if failed := p.fails.Load(); failed != nil {
		return nil, *failed
	}
	return &policyrev.PolicyChange{Name: cedarsource.ConversionName}, nil
}

// TestACandidateIsOfferedAgainAfterAFailedComparison: a comparison that fails takes back the offer of a
// candidate of its own store. A request for the candidate then finds none, and no activation asks for a
// listing on its behalf, so the process lists again by itself, no sooner than PrepareEvery after the
// listing that failed, and offers the candidate once the comparison holds.
//
// Control: testdata/mutants/policy-withdrawn-candidate-never-listed.patch.
func TestACandidateIsOfferedAgainAfterAFailedComparison(t *testing.T) {
	t.Parallel()
	r := newSwitchRig(t, 24*time.Hour, nil, nil)
	clk := clocktest.New(time.Now())
	source := &comparedPolicies{}
	loader := r.loader(t, 2, r.next)
	loader.Profiles = policytest.Profiles(t, policytest.PolicyStore(`{"generation":2,"profiles":[]}`))
	loader.Policies, loader.Converted = source, func(context.Context) (bool, error) { return false, nil }
	// As the process answers it: for a request that finds the candidate, which it does while it is offered.
	loader.ListAgain = func(context.Context) bool {
		_, _, offered := r.serving.CandidateIdentity()
		return offered
	}
	candidate, err := policy.NewCandidateOn(t.Context(), loader, clk)
	if err != nil {
		t.Fatalf("load the candidate that converts: %v", err)
	}
	var withdrawn atomic.Int64
	r.serving.HoldCandidate(t.Context(), candidate, func(context.Context) error {
		withdrawn.Add(1)
		return nil
	})
	lists := r.next.Calls("list")
	after := func(when string, d time.Duration, listed int, offered bool) {
		t.Helper()
		clk.AwaitArmedAt(t, "the candidate's next look", clk.Now().Add(policy.CandidateLook))
		clk.Advance(d)
		clk.AwaitArmedAt(t, "that look to end", clk.Now().Add(policy.CandidateLook))
		if got := r.next.Calls("list") - lists; got != listed {
			t.Fatalf("%s the candidate had listed its store %d times again; want %d", when, got, listed)
		}
		if _, _, got := r.serving.CandidateIdentity(); got != offered {
			t.Fatalf("%s the candidate is offered: %t; want %t", when, got, offered)
		}
	}
	differs := errors.New("fixture: a decision differs")
	source.fails.Store(&differs)
	after("once a comparison failed", policy.PrepareEvery, 1, false)
	if got := withdrawn.Load(); got != 1 {
		t.Fatalf("the failed comparison withdrew the offer %d times; want once", got)
	}
	source.fails.Store(nil)
	after("at the next look", policy.CandidateLook, 1, false)
	after("a further PrepareEvery on", policy.PrepareEvery, 2, true)
}

// laterRig is a process that serves profile generation 1 from old, a store a test can hold, and a peer of
// the same policy that reads the same secrets and is never held. revisions is the head as the process
// reads and commits it.
type laterRig struct {
	revisions *steeredHead
	secrets   *memory.Store
	old       *heldStore
	serving   *policy.Current
	peer      *policy.Current
}

// steeredHead is a headInMemory. leave, where it is set, runs once during the next PolicyIdentity, so a
// caller whose context it ends has read the head and waits for nothing after it. committed, where it is
// set, runs once after a commit has landed and before its caller is answered, and that answer is then
// ctx's error where ctx has ended, as it is for a caller of a database.
type steeredHead struct {
	*headInMemory
	leave     atomic.Pointer[context.CancelFunc]
	committed atomic.Pointer[func()]
}

func (h *steeredHead) PolicyIdentity(ctx context.Context) (policyrev.Head, error) {
	head, err := h.headInMemory.PolicyIdentity(ctx)
	if leave := h.leave.Swap(nil); leave != nil {
		(*leave)()
	}
	return head, err
}

func (h *steeredHead) CommitPolicyRevision(ctx context.Context, candidate policyrev.Candidate) (policyrev.Head, error) {
	head, err := h.headInMemory.CommitPolicyRevision(ctx, candidate)
	if committed := h.committed.Swap(nil); committed != nil && err == nil {
		(*committed)()
		err = ctx.Err()
	}
	return head, err
}

func newLaterRig(t *testing.T) *laterRig {
	t.Helper()
	r := &laterRig{revisions: &steeredHead{headInMemory: &headInMemory{}}}
	r.secrets = memory.New(policytest.Secret("KEY", policy.OwnerShared, policy.TierAgent, "key"), policytest.Secret("OTHER", policy.OwnerShared, policy.TierAgent, "other"))
	r.old = &heldStore{Store: r.secrets, entered: make(chan struct{}, 1), release: make(chan struct{})}
	start := func(store secretstore.Store, revisions policy.Revisions) *policy.Current {
		loader := (&switchRig{revisions: r.revisions.headInMemory}).loader(t, 1, store)
		loader.Revisions = revisions
		current, err := policy.NewCurrentOn(t.Context(), loader, 24*time.Hour, nil)
		if err != nil {
			t.Fatalf("load the policy: %v", err)
		}
		return current
	}
	r.serving, r.peer = start(r.old, r.revisions), start(r.secrets, r.revisions.headInMemory)
	return r
}

// ownerChanges makes KEY human tier and has the peer commit that, and answers the head it left.
func (r *laterRig) ownerChanges(t *testing.T) policyrev.Head {
	t.Helper()
	r.secrets.Put(policytest.Secret("KEY", policy.OwnerShared, policy.TierHuman, "key"))
	if _, err := r.peer.RefreshOne(t.Context(), "KEY"); err != nil {
		t.Fatalf("the peer's reread of KEY: %v", err)
	}
	head, _ := r.revisions.headInMemory.PolicyIdentity(t.Context())
	if live := r.serving.Get().Head.Revision; head.Revision <= live {
		t.Fatalf("the peer left the head at revision %d and the process serves %d; want a later head", head.Revision, live)
	}
	return head
}

// asksAndLeaves is an operation that asks for the policy at the head and whose caller leaves once it has
// read the head: it tries to end what holds the writer lock, and does not wait for the lock.
func (r *laterRig) asksAndLeaves(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	r.revisions.leave.Store(&cancel)
	if set, err := r.serving.AtHeadRevision(ctx); set != nil || !errors.Is(err, context.Canceled) {
		t.Errorf("the operation whose caller left = a set: %t, %v; want no set and its caller's own end", set != nil, err)
	}
}

// TestAnAdoptionWaitsForNoStoreThatDoesNotAnswer: the store does not answer, and a load or a reread that
// began at the revision before holds the writer lock for it. An operation that needs the policy at the
// committed head ends that work, which could commit nothing any more, and goes on under the head as it
// was recorded, asking the store nothing. The load answers what its commit would have. The reread runs
// again, and its caller gets the store's answer.
//
// Control: testdata/mutants/policy-adoption-waits-for-the-store.patch, under which the operation waits
// until the test gives up.
func TestAnAdoptionWaitsForNoStoreThatDoesNotAnswer(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		held func(*heldStore) *atomic.Bool
		work func(context.Context, *policy.Current) error
		want error
	}{
		{"a load", func(s *heldStore) *atomic.Bool { return &s.hold },
			func(ctx context.Context, c *policy.Current) error { return c.Refresh(ctx) }, policyrev.ErrHeadMoved},
		{"a reread", func(s *heldStore) *atomic.Bool { return &s.describes },
			func(ctx context.Context, c *policy.Current) error {
				_, err := c.RefreshOne(ctx, "OTHER")
				return err
			}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newLaterRig(t)
			ctx := testwait.Context(t)
			row.held(r.old).Store(true)
			worked := make(chan error, 1)
			go func() { worked <- row.work(ctx, r.serving) }()
			testwait.Receive(t, "the work to ask the store with the writer lock held", r.old.entered)
			head := r.ownerChanges(t)
			lists := r.secrets.Calls("list")

			set, err := r.serving.AtHeadRevision(ctx)
			if err != nil || set.Head.Revision != head.Revision || set.Secrets["KEY"].Tier != policy.TierHuman {
				t.Fatalf("the operation while the store does not answer = %+v, %v; want revision %d, with KEY at tier %q", set, err, head.Revision, policy.TierHuman)
			}
			close(r.old.release)
			if err := testwait.Receive(t, "the ended work to answer", worked); !errors.Is(err, row.want) || errors.Is(err, context.Canceled) {
				t.Errorf("the ended work = %v; want %v and no cancelled context", err, row.want)
			}
			if listed := r.secrets.Calls("list") - lists; listed != 0 {
				t.Errorf("the operation and the work it ended listed the store %d times; want none", listed)
			}
			if live := r.serving.Get(); live.Head.Revision != head.Revision {
				t.Errorf("after the ended work the process serves revision %d; want %d still", live.Head.Revision, head.Revision)
			}
		})
	}
}

// TestAnAdoptionEndsNoLoadWhoseResultIsWanted: an operation that needs the committed head ends no load
// that can still commit. One that began at that head goes on, here where its record alone does not bring
// this process to it, so that the operation has to wait. One that has just committed the head
// itself has not been answered yet, and the operation reads that very commit.
//
// Its controls, in testdata/mutants, are policy-adoption-ends-a-load-of-the-head.patch and
// policy-adoption-ends-a-committed-load.patch.
func TestAnAdoptionEndsNoLoadWhoseResultIsWanted(t *testing.T) {
	t.Parallel()
	t.Run("a load that began at the head", func(t *testing.T) {
		t.Parallel()
		r := newLaterRig(t)
		r.ownerChanges(t)
		r.revisions.recordOtherwise()
		head := r.revisions.headInMemory.head
		r.old.hold.Store(true)
		loaded := make(chan error, 1)
		ctx := testwait.Context(t)
		go func() { loaded <- r.serving.Refresh(ctx) }()
		testwait.Receive(t, "the load to list the store", r.old.entered)
		r.asksAndLeaves(t)
		close(r.old.release)
		if err := testwait.Receive(t, "the load to answer", loaded); err != nil {
			t.Fatalf("the load that began at the head = %v; want it to commit over the head", err)
		}
		if live := r.serving.Get().Head; live.Revision != head.Revision+1 || live.ValidatedRevision != live.Revision {
			t.Errorf("after the load the process serves %+v; want the revision it committed over %d, validated", live, head.Revision)
		}
	})
	t.Run("a load that has committed the head", func(t *testing.T) {
		t.Parallel()
		r := newLaterRig(t)
		was := r.serving.Get().Head.Revision
		r.secrets.Put(policytest.Secret("KEY", policy.OwnerShared, policy.TierHuman, "key"))
		asks := func() { r.asksAndLeaves(t) }
		r.revisions.committed.Store(&asks)
		if err := r.serving.Refresh(t.Context()); err != nil {
			t.Fatalf("the load whose commit the operation read = %v; want it answered", err)
		}
		if r.revisions.committed.Load() != nil {
			t.Fatal("the load committed nothing, so no operation read its commit")
		}
		if live := r.serving.Get(); live.Head.Revision <= was || live.Secrets["KEY"].Tier != policy.TierHuman {
			t.Errorf("after the load the process serves revision %d with KEY at tier %q; want the revision it committed over %d", live.Head.Revision, live.Secrets["KEY"].Tier, was)
		}
	})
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

// TestASwitchJudgesByTheSettingsItSwitchedTo: whether a decision may ask for the judge kind, and which hosts
// this process's proxy can sign for, come with the profiles file of a policy. A process that switches in
// place answers both by the policy it switched to, in the set of the switch and in each later one.
//
// Its controls, in testdata/mutants, are policy-switch-keeps-the-old-judge.patch and
// policy-switch-keeps-the-old-certificate.patch.
func TestASwitchJudgesByTheSettingsItSwitchedTo(t *testing.T) {
	t.Parallel()
	r := &switchRig{revisions: &headInMemory{}}
	secrets := memory.New(policytest.Proxied(policytest.Secret("KEY", policy.OwnerShared, policy.TierAgent, "key"), "example"))
	loader := func(generation int, judges, signs bool) policy.Loader {
		loader := r.loader(t, generation, secrets)
		loader.Profiles = policytest.Profiles(t, fmt.Sprintf(`{"generation":%d,"kinds":%s,"profiles":[]}`, generation, policytest.Kinds))
		loader.Policies, loader.Converted = &comparedPolicies{}, func(context.Context) (bool, error) { return false, nil }
		loader.JudgeEnabled, loader.SignsHost = judges, func(string) bool { return signs }
		return loader
	}
	serving, err := policy.NewCurrentOn(t.Context(), loader(1, true, false), 24*time.Hour, nil)
	if err != nil {
		t.Fatalf("load the served policy: %v", err)
	}
	candidate, err := policy.NewCandidateOn(t.Context(), loader(2, false, true), nil)
	if err != nil {
		t.Fatalf("load the candidate policy: %v", err)
	}
	requires := func(when string, set *policy.Set, generation int64, judges, serves bool) {
		t.Helper()
		_, served := set.Secrets["KEY"]
		if set.Head.ProfileGeneration != generation || set.JudgeDecides() != judges || served != serves {
			t.Errorf("%s the process serves generation %d, asks for the judge: %t, serves the name on its proxy's host: %t; want generation %d, %t, %t",
				when, set.Head.ProfileGeneration, set.JudgeDecides(), served, generation, judges, serves)
		}
	}
	requires("before the switch", serving.Get(), 1, true, false)
	serving.HoldCandidate(t.Context(), candidate, nil)
	prepared, _, _ := candidate.PreparedCandidate()
	r.revisions.activate(prepared)
	set, err := serving.AtHeadGeneration(t.Context())
	if err != nil {
		t.Fatalf("the operation after the activation: %v", err)
	}
	requires("after the switch", set, 2, false, true)
	if err := serving.Refresh(t.Context()); err != nil {
		t.Fatalf("the load after the switch: %v", err)
	}
	requires("after a load of the policy it switched to", serving.Get(), 2, false, true)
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

// peerRereads commits, as another process of generation 2 does after the activation, a reread that
// found KEY moved to tier human, and answers the head it left.
func (r *switchRig) peerRereads(t *testing.T) policyrev.Head {
	t.Helper()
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
	return head
}

// failNext has every call of the next generation's store fail with err, or answer again for nil.
func (r *switchRig) failNext(err error) {
	for _, call := range []string{"list", "describe", "read"} {
		r.next.Fail(call, err)
	}
}

// requireAt fails t unless set is of revision and serves KEY at tier.
func requireAt(t *testing.T, what string, set *policy.Set, err error, revision int64, tier string) {
	t.Helper()
	if err != nil {
		t.Fatalf("%s = %v; want revision %d", what, err, revision)
	}
	if set.Head.ProfileGeneration != 2 || set.Head.Revision != revision || set.Secrets["KEY"].Tier != tier {
		t.Fatalf("%s = revision %d of generation %d with KEY at tier %q; want revision %d of generation 2 with KEY at %q",
			what, set.Head.Revision, set.Head.ProfileGeneration, set.Secrets["KEY"].Tier, revision, tier)
	}
}

// TestASwitchToALaterRevisionAsksTheStoreNothing: another process reread one changed secret of the new
// generation before this one switched, so the head is a later revision than the candidate this process
// holds, and the secret store is down. The switch takes that secret as the head recorded it, asks the
// store nothing and spends no catch-up, so an operation that needs no value goes on under the policy at the
// head. It validates nothing: an operation that needs the head's full validation takes its one List.
//
// Control: testdata/mutants/policy-switch-asks-the-store.patch.
func TestASwitchToALaterRevisionAsksTheStoreNothing(t *testing.T) {
	t.Parallel()
	r := newSwitchRig(t, 24*time.Hour, nil, nil)
	r.revisions.activate(r.prepared)
	head := r.peerRereads(t)
	r.failNext(errors.New("the secret store is down"))

	ctx := policy.OneCatchUp(t.Context())
	lists, describes := r.next.Calls("list"), r.next.Calls("describe")
	set, err := r.serving.AtHeadGeneration(ctx)
	requireAt(t, "the operation after the activation", set, err, head.Revision, policy.TierHuman)
	if listed, described := r.next.Calls("list")-lists, r.next.Calls("describe")-describes; listed != 0 || described != 0 {
		t.Fatalf("the switch listed the store %d times and described %d secrets; want neither", listed, described)
	}
	if r.serving.SeekHead() {
		t.Fatal("the process owes a head it already publishes")
	}
	r.failNext(nil)
	r.requireNext(t, set, err)
	lists = r.next.Calls("list")
	if err := r.serving.CatchUp(ctx); err != nil {
		t.Fatalf("the catch-up of an operation that needs a full validation = %v; want its budget unspent", err)
	}
	if listed := r.next.Calls("list") - lists; listed != 1 {
		t.Fatalf("that catch-up listed the store %d times; want once", listed)
	}
}

// TestASwitchPastARecordItCannotMakeServesTheActivatedRevision: the head is a later revision whose record
// does not make its digest here, as one another image wrote, and the store is down or silent. The switch
// asks the store nothing: it publishes the revision that the activation bound, which this process prepared
// whole, with that revision's own validation. An operation that needs the head itself gets no set of the
// activated revision. Once the store answers, the process describes the one secret that differs, commits
// what it finds and lists nothing.
//
// Control: testdata/mutants/policy-switch-waits-for-the-description.patch, and
// testdata/mutants/policy-activated-revision-counts-as-the-head.patch.
func TestASwitchPastARecordItCannotMakeServesTheActivatedRevision(t *testing.T) {
	t.Parallel()
	for _, hangs := range []bool{false, true} {
		t.Run(fmt.Sprintf("the store hangs=%t", hangs), func(t *testing.T) {
			t.Parallel()
			r := newSwitchRig(t, 24*time.Hour, nil, nil)
			r.revisions.activate(r.prepared)
			activated, _ := r.revisions.PolicyIdentity(t.Context())
			head := r.peerRereads(t)
			r.revisions.recordOtherwise()
			lists, describes := r.next.Calls("list"), r.next.Calls("describe")
			if hangs {
				r.nextHeld.describes.Store(true)
				r.nextHeld.hold.Store(true)
			} else {
				r.failNext(errors.New("the secret store is down"))
			}

			ctx := testwait.Context(t)
			set, err := r.serving.AtHeadGeneration(ctx)
			requireAt(t, "the operation after the activation", set, err, activated.Revision, policy.TierAgent)
			if got := set.Head; got.SnapshotDigest != r.prepared.SnapshotDigest || got.ValidatedRevision != activated.Revision || !got.ValidatedAt.Equal(r.prepared.Started) {
				t.Fatalf("the published head = %+v; want the activated snapshot %s, validated at %s", got, r.prepared.SnapshotDigest, r.prepared.Started)
			}
			if !r.serving.SeekHead() {
				t.Fatal("the process does not say that it owes the head")
			}

			if hangs {
				type answered struct {
					set *policy.Set
					err error
				}
				waiting := make(chan answered, 1)
				go func() {
					set, err := r.serving.AtReachedHead(ctx)
					waiting <- answered{set, err}
				}()
				left, leave := context.WithCancel(ctx)
				leave()
				if set, err := r.serving.AtReachedHead(left); set != nil || !errors.Is(err, context.Canceled) {
					t.Fatalf("an operation whose caller left = %+v, %v; want no set", set, err)
				}
				close(r.nextHeld.release)
				got := testwait.Receive(t, "the operation that needs the head", waiting)
				requireAt(t, "the operation that needs the head", got.set, got.err, head.Revision+1, policy.TierHuman)
			} else {
				if set, err := r.serving.AtReachedHead(ctx); set != nil || !errors.Is(err, policy.ErrPolicyStale) {
					t.Fatalf("an operation that needs the head, with the store down = %+v, %v; want policy.ErrPolicyStale", set, err)
				}
				left, leave := context.WithCancel(ctx)
				leave()
				// The try has failed by now too, and a select takes either at random.
				for range 64 {
					if _, err := r.serving.Reached(left); !errors.Is(err, context.Canceled) {
						t.Fatalf("an operation whose caller left, once the try had failed = %v; want its caller's own end", err)
					}
				}
				r.failNext(nil)
				lists, describes = r.next.Calls("list"), r.next.Calls("describe")
				r.serving.SeekHead()
				testwait.Until(t, "the process to reach the head", func() (int64, bool) {
					at := r.serving.Get().Head.Revision
					return at, at == head.Revision+1
				})
			}
			if listed, described := r.next.Calls("list")-lists, r.next.Calls("describe")-describes; listed != 0 || described != 1 {
				t.Fatalf("reaching the head listed the store %d times and described %d secrets; want none and one", listed, described)
			}
			if r.serving.SeekHead() {
				t.Fatal("the process still says that it owes the head it reached")
			}
		})
	}
}

// TestARolloutWithAStoreThatAnswersRefusesNothing: the head is a later revision whose record does not make
// its digest here, and the store answers. Every operation goes on: one that needs the generation alone,
// one that needs the head, and, where the one description fails, one that then takes the full load.
//
// Control: testdata/mutants/policy-one-failed-description-refuses.patch.
func TestARolloutWithAStoreThatAnswersRefusesNothing(t *testing.T) {
	t.Parallel()
	for _, fails := range []bool{false, true} {
		t.Run(fmt.Sprintf("one description fails=%t", fails), func(t *testing.T) {
			t.Parallel()
			r := newSwitchRig(t, 24*time.Hour, nil, nil)
			r.revisions.activate(r.prepared)
			head := r.peerRereads(t)
			r.revisions.recordOtherwise()
			if fails {
				r.next.FailNext("describe", errors.New("one call failed"))
			}
			ctx := policy.OneCatchUp(testwait.Context(t))
			if set, err := r.serving.AtHeadGeneration(ctx); err != nil || set.Head.ProfileGeneration != 2 {
				t.Fatalf("an operation held to the generation = %+v, %v; want it to go on", set, err)
			}
			set, err := r.serving.AtReachedHead(ctx)
			requireAt(t, "an operation that needs the head", set, err, head.Revision+1, policy.TierHuman)
			if err := r.serving.CatchUp(ctx); err != nil {
				t.Fatalf("the catch-up of an approval after it = %v; want its budget unspent", err)
			}
			if at, _ := r.revisions.PolicyIdentity(ctx); at.ValidatedRevision != at.Revision {
				t.Fatalf("the approval's catch-up left the head %+v; want it validated", at)
			}
		})
	}
}

// TestAHeadThatMovesUnderTheTryRefusesNobody: the reload's one description fails, and while the full load
// that follows lists the store, another process brings the head further. The reload starts again from that
// head, so the operation that waits for it goes on.
//
// Control: testdata/mutants/policy-moved-head-ends-the-try.patch.
func TestAHeadThatMovesUnderTheTryRefusesNobody(t *testing.T) {
	t.Parallel()
	r := newSwitchRig(t, 24*time.Hour, nil, nil)
	r.revisions.activate(r.prepared)
	met := r.peerRereads(t)
	r.revisions.recordOtherwise()
	r.next.FailNext("describe", errors.New("one call failed"))
	r.nextHeld.hold.Store(true)
	ctx := testwait.Context(t)
	if set, err := r.serving.AtHeadGeneration(ctx); err != nil || set.Head.ProfileGeneration != 2 {
		t.Fatalf("an operation held to the generation = %+v, %v; want it to go on", set, err)
	}
	testwait.Receive(t, "the full load's List", r.nextHeld.entered)
	if _, err := policy.NewCurrentOn(t.Context(), r.loader(t, 2, r.next), 24*time.Hour, nil); err != nil {
		t.Fatalf("another process's load: %v", err)
	}
	head, _ := r.revisions.PolicyIdentity(ctx)
	if head.Revision <= met.Revision {
		t.Fatalf("the other process left the head at revision %d; want it past %d, or nothing moved", head.Revision, met.Revision)
	}
	close(r.nextHeld.release)
	set, err := r.serving.AtReachedHead(ctx)
	requireAt(t, "an operation that needs the head", set, err, head.Revision, policy.TierHuman)
}

// waitedOn is a context that says, on waiting, that a call has begun to wait for its end.
type waitedOn struct {
	context.Context
	waiting chan struct{}
}

func (c waitedOn) Done() <-chan struct{} {
	select {
	case c.waiting <- struct{}{}:
	default:
	}
	return c.Context.Done()
}

// TestAHeadTheTryTookAnswersBeforeItsLoad: an operation waits for the head this process owes. The reload's one
// description fails, and by then another process has committed a later head, whose record makes its digest
// here. The full load that follows takes that head as it was recorded and then waits for a store that does not
// answer. The operation goes on under that head, and does not wait for the load.
//
// Control: testdata/mutants/policy-reached-head-waits-for-the-load.patch, under which the operation waits until
// the test gives up.
func TestAHeadTheTryTookAnswersBeforeItsLoad(t *testing.T) {
	t.Parallel()
	r := newSwitchRig(t, 24*time.Hour, nil, nil)
	r.revisions.activate(r.prepared)
	met := r.peerRereads(t)
	r.revisions.recordOtherwise()
	ctx := testwait.Context(t)
	described, waits := make(chan struct{}, 1), make(chan struct{})
	fails := func() error {
		described <- struct{}{}
		select {
		case <-waits:
		case <-ctx.Done():
		}
		return errors.New("one call failed")
	}
	r.nextHeld.describing.Store(&fails)
	r.nextHeld.hold.Store(true)
	if set, err := r.serving.AtHeadGeneration(ctx); err != nil || set.Head.Revision >= met.Revision {
		t.Fatalf("an operation held to the generation = %+v, %v; want it to go on below revision %d", set, err, met.Revision)
	}
	testwait.Receive(t, "the description of what differs", described)
	if _, err := policy.NewCurrentOn(t.Context(), r.loader(t, 2, r.next), 24*time.Hour, nil); err != nil {
		t.Fatalf("another process's load: %v", err)
	}
	head, _ := r.revisions.PolicyIdentity(ctx)
	if head.Revision <= met.Revision {
		t.Fatalf("the other process left the head at revision %d; want it past %d", head.Revision, met.Revision)
	}

	type answered struct {
		set *policy.Set
		err error
	}
	waiting, answers := waitedOn{ctx, make(chan struct{}, 1)}, make(chan answered, 1)
	go func() {
		set, err := r.serving.Reached(waiting)
		answers <- answered{set, err}
	}()
	testwait.Receive(t, "the operation to wait", waiting.waiting)
	close(waits)
	testwait.Receive(t, "the full load's List", r.nextHeld.entered)
	got := testwait.Receive(t, "the operation that needs the head", answers)
	requireAt(t, "the operation while the store does not answer", got.set, got.err, head.Revision, policy.TierHuman)
}

// TestALaterHeadIsNotHeldUpByTheTry: the store does not answer the description that is to bring this
// process to the head it owes, and another process commits a later head whose record makes its digest here.
// An operation that needs the head ends that description, which could commit nothing any more, and goes on
// under the later head as it was recorded, asking the store nothing.
//
// Control: testdata/mutants/policy-later-head-waits-for-the-try.patch, under which the operation waits until
// the test gives up.
func TestALaterHeadIsNotHeldUpByTheTry(t *testing.T) {
	t.Parallel()
	r := newSwitchRig(t, 24*time.Hour, nil, nil)
	r.revisions.activate(r.prepared)
	met := r.peerRereads(t)
	r.revisions.recordOtherwise()
	r.nextHeld.describes.Store(true)
	r.nextHeld.hold.Store(true)
	ctx := testwait.Context(t)
	if set, err := r.serving.AtHeadGeneration(ctx); err != nil || set.Head.Revision >= met.Revision {
		t.Fatalf("an operation held to the generation = %+v, %v; want it to go on below revision %d", set, err, met.Revision)
	}
	testwait.Receive(t, "the description of what differs", r.nextHeld.entered)
	if _, err := policy.NewCurrentOn(t.Context(), r.loader(t, 2, r.next), 24*time.Hour, nil); err != nil {
		t.Fatalf("another process's load: %v", err)
	}
	head, _ := r.revisions.PolicyIdentity(ctx)
	if head.Revision <= met.Revision {
		t.Fatalf("the other process left the head at revision %d; want it past %d", head.Revision, met.Revision)
	}
	lists, describes := r.next.Calls("list"), r.next.Calls("describe")
	set, err := r.serving.AtHeadRevision(ctx)
	requireAt(t, "the operation while the store does not answer", set, err, head.Revision, policy.TierHuman)
	if listed, described := r.next.Calls("list")-lists, r.next.Calls("describe")-describes; listed != 0 || described != 0 {
		t.Errorf("reaching the later head listed the store %d times and described %d secrets; want neither", listed, described)
	}
	if r.serving.SeekHead() {
		t.Error("the process still says that it owes a head, with a later one published")
	}
}

// TestASwitchPastRowsItCannotReadPublishesNothing: the head is a later revision whose record does not make
// its digest here, and its policy rows, or the record of the store's conversions, cannot be read or used by
// this process. It then knows nothing of what that head says, so it does not publish the activated revision
// either: the operation gets no set, and the process still serves the generation before. The same holds where
// the receipt of the activation cannot be read. Once all are read the switch publishes the activated revision.
//
// Control: testdata/mutants/policy-switch-past-unread-rows.patch, and
// testdata/mutants/policy-unread-receipt-is-stale.patch.
func TestASwitchPastRowsItCannotReadPublishesNothing(t *testing.T) {
	t.Parallel()
	down := errors.New("fixture: the database does not answer")
	for name, c := range map[string]struct{ rows, record, receipt, want error }{
		"rows that were not read":                    {rows: fmt.Errorf("%w: its policy rows: %w", policy.ErrHeadUnread, down), want: policy.ErrHeadUnread},
		"rows that this build cannot use":            {rows: errors.New("fixture: no such action"), want: policy.ErrPolicyStale},
		"a conversion record that was not read":      {record: down, want: policy.ErrHeadUnread},
		"a conversion that this build does not know": {record: fmt.Errorf("%w: a later one", policy.ErrConversionUnknown), want: policy.ErrPolicyStale},
		"an activation receipt that was not read":    {receipt: down, want: policy.ErrHeadUnread},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newSwitchRigOver(t, &comparedPolicies{}, 24*time.Hour, nil, nil)
			r.revisions.activate(r.prepared)
			activated, _ := r.revisions.PolicyIdentity(t.Context())
			r.peerRereads(t)
			r.revisions.recordOtherwise()
			if c.rows != nil {
				r.rows.unread.Store(&c.rows)
			}
			if c.record != nil {
				r.rows.unrecorded.Store(&c.record)
			}
			if c.receipt != nil {
				r.revisions.unreceipted.Store(&c.receipt)
			}
			if set, err := r.serving.AtHeadGeneration(t.Context()); set != nil || !errors.Is(err, c.want) {
				t.Fatalf("the operation after the activation = a set: %t, %v; want no set and %v", set != nil, err, c.want)
			}
			if at := r.serving.Get().Head; at.ProfileGeneration != 1 {
				t.Fatalf("the process publishes %+v; want the generation it served before", at)
			}
			r.rows.unread.Store(nil)
			r.rows.unrecorded.Store(nil)
			r.revisions.unreceipted.Store(nil)
			set, err := r.serving.AtHeadGeneration(t.Context())
			requireAt(t, "the operation once all are read", set, err, activated.Revision, policy.TierAgent)
		})
	}
}

// TestAnAdoptionASwitchOvertookAnswersNothingBelowTheHead: an operation adopts a later revision of generation
// 1 and reads its one new value. Meanwhile generation 2 activates, another process commits a head whose record
// does not make its digest here, and a second operation switches this process below that head, with the store
// down. The first operation then finds the activated revision published. That is not the head it asked for, so
// it gets no set.
//
// Control: testdata/mutants/policy-overtaken-adoption-answers-below-the-head.patch.
func TestAnAdoptionASwitchOvertookAnswersNothingBelowTheHead(t *testing.T) {
	t.Parallel()
	r := newSwitchRig(t, 24*time.Hour, nil, nil)
	r.oldSecrets.Put(policytest.TypeSecret("LOGIN_KEY", policy.OwnerShared, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
	if _, err := policy.NewCurrentOn(t.Context(), r.loader(t, 1, r.oldSecrets), 24*time.Hour, nil); err != nil {
		t.Fatalf("another process's load of generation 1: %v", err)
	}
	ctx := testwait.Context(t)
	reads, goesOn := make(chan struct{}, 1), make(chan struct{})
	reading := func() {
		reads <- struct{}{}
		select {
		case <-goesOn:
		case <-ctx.Done():
		}
	}
	r.old.reading.Store(&reading)
	type answered struct {
		set *policy.Set
		err error
	}
	adopts := make(chan answered, 1)
	go func() {
		set, err := r.serving.AtHeadRevision(ctx)
		adopts <- answered{set, err}
	}()
	testwait.Receive(t, "the first operation to read the new value", reads)

	r.revisions.activate(r.prepared)
	head := r.peerRereads(t)
	r.revisions.recordOtherwise()
	r.failNext(errors.New("the secret store is down"))
	if set, err := r.serving.AtHeadGeneration(ctx); err != nil || set.Head.ProfileGeneration != 2 || set.Head.Revision >= head.Revision {
		t.Fatalf("the second operation = %+v, %v; want it to go on at generation 2, below revision %d", set, err, head.Revision)
	}
	close(goesOn)
	if got := testwait.Receive(t, "the first operation", adopts); got.set != nil || !errors.Is(got.err, policy.ErrPolicyStale) {
		t.Fatalf("the first operation = %+v, %v; want no set and policy.ErrPolicyStale", got.set, got.err)
	}
}

// TestACandidateTheActivationDidNotBindAsksTheStore: this process holds another snapshot of the generation
// than the one the activation bound, as one that registered after it can. No revision certifies that
// snapshot, so the switch does not publish it: it describes what differs, and fails while the store is down.
//
// Control: testdata/mutants/policy-uncounted-candidate-is-published.patch.
func TestACandidateTheActivationDidNotBindAsksTheStore(t *testing.T) {
	t.Parallel()
	r := newSwitchRig(t, 24*time.Hour, nil, nil)
	other, err := policy.NewCandidateOn(t.Context(), r.loader(t, 2, memory.New(
		policytest.Secret("KEY", policy.OwnerShared, policy.TierHuman, "next"), policytest.Secret("OTHER", policy.OwnerShared, policy.TierAgent, "other"))), nil)
	if err != nil {
		t.Fatalf("load the candidate of the counted process: %v", err)
	}
	bound, _, _ := other.PreparedCandidate()
	r.revisions.activate(bound)
	r.revisions.recordOtherwise()
	r.failNext(errors.New("the secret store is down"))
	if set, err := r.serving.AtHeadGeneration(t.Context()); set != nil || !errors.Is(err, policy.ErrPolicyStale) {
		t.Fatalf("the operation with the store down = %+v, %v; want policy.ErrPolicyStale", set, err)
	}
	r.failNext(nil)
	set, err := r.serving.AtHeadGeneration(t.Context())
	r.requireNext(t, set, err)
	if set.Head.SnapshotDigest == r.prepared.SnapshotDigest && set.Head.Revision == 2 {
		t.Fatalf("the process published its own snapshot %s as the activated revision", r.prepared.SnapshotDigest)
	}
}

// TestAHeldOperationReadsTheHeadsProjects: another process recorded that KEY and an App belong to PRIV, this
// one publishes the revision before, and the store is down. An operation that shows a row or ends access
// reads PRIV for the name, for a profile of it and for an access word of the App, and everything else from
// this process's own set. What it says a session may have of KEY rests on PRIV too.
//
// Control: testdata/mutants/policy-held-operation-reads-its-own-projects.patch and
// testdata/mutants/policy-evaluation-reads-its-own-project.patch.
func TestAHeldOperationReadsTheHeadsProjects(t *testing.T) {
	t.Parallel()
	secrets, revisions := memory.New(policytest.Secret("KEY", policy.OwnerShared, policy.TierAgent, "v"), aliceApp(policy.TierAgent)), &headInMemory{}
	current := func() *policy.Current {
		loader := policytest.Loader(secrets, accessTestServices...)
		loader.Revisions = revisions
		loader.Configuration.StoreProvider, loader.Configuration.SourcePrefix = memory.Name, "memory:"+policytest.Prefix
		loader.Configuration.ProjectChecks = true
		loader.Profiles = policytest.Profiles(t, policytest.KindsFile(`{"name": "KEY", "proxy": "example"}`, `{"name": "KEY_READ", "source": "KEY", "proxy": "example"}`), accessTestServices...)
		c, err := policy.NewCurrentOn(t.Context(), loader, 24*time.Hour, nil)
		if err != nil {
			t.Fatalf("load the policy: %v", err)
		}
		return c
	}
	behind, peer := current(), current()
	before := behind.Get().Head
	for _, secret := range []memory.Secret{policytest.Secret("KEY", policy.OwnerShared, policy.TierAgent, "v"), aliceApp(policy.TierAgent)} {
		secret.Tags[policy.TagProject] = "PRIV"
		secrets.Put(secret)
	}
	if err := peer.Refresh(t.Context()); err != nil {
		t.Fatalf("the peer's load: %v", err)
	}
	head, _ := revisions.PolicyIdentity(t.Context())
	for _, call := range []string{"list", "describe", "read"} {
		secrets.Fail(call, errors.New("the secret store is down"))
	}

	set, err := behind.AtHeadProjects(t.Context())
	if err != nil || set.Head.Revision != before.Revision || head.Revision == before.Revision || set.ProjectsRevision() != head.Revision {
		t.Fatalf("the held set = %+v, %v; want revision %d with the projects of the later head %d", set, err, before.Revision, head.Revision)
	}
	for _, name := range []string{"KEY", "KEY_READ", "github.alice.push"} {
		if own, serves := set.Secrets[name]; !serves || own.Project != "" {
			t.Errorf("%s in the process's own set = %+v, served=%t; want it served with no project", name, own, serves)
		}
		if got := set.ProjectOf(name); got != "PRIV" {
			t.Errorf("ProjectOf(%s) = %q; want the head's PRIV", name, got)
		}
	}
	outside := policy.Requester{ProjectStates: map[string]policy.ProjectState{"PRIV": policy.ProjectPrivate}}
	if got, err := set.Evaluate("KEY", outside, policy.Lifetime{}); err != nil || got.Outcome != policy.Deny || got.Reason != policy.ReasonProjectNotNamed {
		t.Errorf("Evaluate(KEY) for a session outside PRIV = %+v, %v; want it denied for the project", got, err)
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
