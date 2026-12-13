package policy_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestRefreshKeepsWhatARecentRereadSettled(t *testing.T) {
	store := memory.New(policytest.Secret("OLD_KEY", "ada@example.com", policy.TierAgent, "v1"))
	loader := policytest.Loader(stale(t, store)) // the listing predates everything below
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { policytest.WaitEffects(t, cur) })
	store.Put(policytest.Secret("NEW_KEY", "ada@example.com", policy.TierAgent, "v1"))
	if lk, _ := cur.RefreshOne(context.Background(), "NEW_KEY"); !lk.Served {
		t.Fatal("reread must serve NEW_KEY")
	}
	store.Delete(policytest.ID("OLD_KEY"))
	if lk, _ := cur.RefreshOne(context.Background(), "OLD_KEY"); lk.Served {
		t.Fatal("reread must drop OLD_KEY")
	}
	if err := cur.Refresh(context.Background()); err != nil { // the stale listing still lists OLD_KEY and not NEW_KEY
		t.Fatal(err)
	}
	set := cur.Get()
	if _, ok := set.Secrets["NEW_KEY"]; !ok {
		t.Fatal("a full reload from a lagging listing dropped NEW_KEY")
	}
	if _, ok := set.Secrets["OLD_KEY"]; ok {
		t.Fatal("a full reload from a lagging listing resurrected deleted OLD_KEY")
	}
}

// TestRecentNamesExpireAfterListLag pins that the window is bounded: a reread outlives a lagging
// listing until listLag has passed since it, and after that the listing wins again.
func TestRecentNamesExpireAfterListLag(t *testing.T) {
	store := memory.New()
	loader := policytest.Loader(stale(t, store)) // never lists NEW_KEY
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { policytest.WaitEffects(t, cur) })
	reread := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	now := reread
	policy.SetNow(cur, func() time.Time { return now })
	store.Put(policytest.Secret("NEW_KEY", "ada@example.com", policy.TierAgent, "v1"))
	if lk, _ := cur.RefreshOne(context.Background(), "NEW_KEY"); !lk.Served {
		t.Fatal("reread must serve NEW_KEY")
	}

	now = reread.Add(listLag - time.Second)
	if err := cur.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := cur.Get().Secrets["NEW_KEY"]; !ok {
		t.Fatal("a full reload inside listLag of the reread dropped NEW_KEY")
	}

	now = reread.Add(listLag + time.Second)
	if err := cur.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := cur.Get().Secrets["NEW_KEY"]; ok {
		t.Fatal("a full reload listLag after the reread still kept NEW_KEY over the listing")
	}
}

// TestAnchorsLastTheStoresOwnLag pins that the window is the store's: on a store whose metadata
// may lag a write for hours, a reread that stopped serving a secret still holds past AWS's five
// minutes against a listing that has not caught up, so a stale listing cannot reinstate it.
func TestAnchorsLastTheStoresOwnLag(t *testing.T) {
	store := memory.New(policytest.Secret("OLD_KEY", "ada@example.com", policy.TierAgent, "v1"))
	lagging := stale(t, store)  // still lists OLD_KEY as agent tier
	lagging.lag = 6 * time.Hour // a store whose metadata may lag a write for hours, as Secret Manager's
	loader := policytest.Loader(lagging)
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { policytest.WaitEffects(t, cur) })
	reread := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	now := reread
	policy.SetNow(cur, func() time.Time { return now })
	store.Put(policytest.Secret("OLD_KEY", "ada@example.com", policy.TierHuman, "v1"))
	if lk, _ := cur.RefreshOne(context.Background(), "OLD_KEY"); lk.Secret.Tier != policy.TierHuman {
		t.Fatalf("reread = %+v; want OLD_KEY human tier", lk)
	}
	now = reread.Add(time.Hour)
	if err := cur.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := cur.Get().Secrets["OLD_KEY"].Tier; got != policy.TierHuman {
		t.Fatalf("a reload an hour after the reread, inside the store's lag, served OLD_KEY as %s from the stale listing", got)
	}
}

// TestARefreshStraddlingListLagStillRereadsTheName pins that the window is measured from when the
// listing was fetched: a reload whose lagging listing was read inside listLag of a reread, but
// whose Load returns after it ran out, still rereads that name rather than trusting the listing.
func TestARefreshStraddlingListLagStillRereadsTheName(t *testing.T) {
	store := memory.New(policytest.Secret("OLD_KEY", "ada@example.com", policy.TierAgent, "v1"))
	lister := stale(t, store) // lists OLD_KEY and never NEW_KEY
	loader := policytest.Loader(lister)
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { policytest.WaitEffects(t, cur) })
	reread := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	now := reread
	policy.SetNow(cur, func() time.Time { return now })
	store.Put(policytest.Secret("NEW_KEY", "ada@example.com", policy.TierAgent, "v1"))
	if lk, _ := cur.RefreshOne(context.Background(), "NEW_KEY"); !lk.Served {
		t.Fatal("reread must serve NEW_KEY")
	}
	store.Delete(policytest.ID("OLD_KEY"))
	if lk, _ := cur.RefreshOne(context.Background(), "OLD_KEY"); lk.Served {
		t.Fatal("reread must drop OLD_KEY")
	}

	// The listing is fetched inside listLag of the rereads, and Load returns after it ran out.
	now = reread.Add(listLag - time.Second)
	lister.fetched = func() { now = reread.Add(listLag + time.Second) }
	if err := cur.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	set := cur.Get()
	if _, ok := set.Secrets["NEW_KEY"]; !ok {
		t.Fatal("a reload whose listing predates listLag's end dropped NEW_KEY")
	}
	if _, ok := set.Secrets["OLD_KEY"]; ok {
		t.Fatal("a reload whose listing predates listLag's end resurrected deleted OLD_KEY")
	}
}

// TestAReloadThatCatchesAChangeKeepsItForListLag pins that a reload which, rereading a recent
// name, finds an answer the live policy did not hold re-anchors that name: a secret deleted after
// a reread changed its answer, with no reread of its own, is dropped by the next reload's
// re-describe, and a reload listLag after the reread, from a listing that still predates the
// delete, keeps it out rather than serving it again.
func TestAReloadThatCatchesAChangeKeepsItForListLag(t *testing.T) {
	store := memory.New(policytest.Secret("OLD_KEY", "ada@example.com", policy.TierAgent, "v1"))
	lister := stale(t, store) // lists OLD_KEY, agent tier, throughout
	loader := policytest.Loader(lister)
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { policytest.WaitEffects(t, cur) })
	reread := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	now := reread
	policy.SetNow(cur, func() time.Time { return now })
	store.Put(policytest.Secret("OLD_KEY", "ada@example.com", policy.TierHuman, "v1"))
	if lk, _ := cur.RefreshOne(context.Background(), "OLD_KEY"); lk.Secret.Tier != policy.TierHuman {
		t.Fatalf("reread = %+v; want OLD_KEY served at human tier", lk)
	}

	// Deleted (from the console, say) while the next reload lists: its listing still shows OLD_KEY,
	// and its own re-describe finds it gone.
	now = reread.Add(listLag / 2)
	lister.fetched = func() { store.Delete(policytest.ID("OLD_KEY")) }
	if err := cur.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := cur.Get().Secrets["OLD_KEY"]; ok {
		t.Fatal("the reload whose own re-describe found OLD_KEY deleted still served it")
	}

	lister.fetched = nil
	now = reread.Add(listLag + time.Second)
	if err := cur.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := cur.Get().Secrets["OLD_KEY"]; ok {
		t.Fatal("a reload listLag after the reread, but not after the reload that found OLD_KEY deleted, served it again from a lagging listing")
	}
}

// TestARereadOfANameThatExistsNowhereCostsNoReload pins that a reread finding absent a name the
// live policy did not serve is not kept for the next reload: anyone may ask for a reread, so
// otherwise every name a caller invents would cost each reload in the next listLag one more
// DescribeSecret call. TestRefreshKeepsWhatARecentRereadSettled pins the other
// side: a served name a reread finds gone is still kept, so a lagging listing cannot bring it back.
func TestARereadOfANameThatExistsNowhereCostsNoReload(t *testing.T) {
	store := memory.New(policytest.Secret("OLD_KEY", "ada@example.com", policy.TierAgent, "v1"))
	count := &secretstoretest.Counting{Store: store}
	loader := policytest.Loader(count)
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { policytest.WaitEffects(t, cur) })
	if lk, err := cur.RefreshOne(context.Background(), "NO_SUCH_KEY"); err != nil || lk.Served || lk.Reason != policy.ReasonAbsent {
		t.Fatalf("RefreshOne(NO_SUCH_KEY) = %+v, %v; want absent", lk, err)
	}
	before := count.Describes.Load()
	if err := cur.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := count.Describes.Load() - before; got != 0 {
		t.Fatalf("the reload after a reread of a name that exists nowhere made %d DescribeSecret calls; want 0", got)
	}
}

// TestARereadThatConfirmsTheLiveAnswerCostsNoReload pins that a reread finding a served secret as
// the live policy already serves it records nothing: anyone may reread an existing name, and on a
// store whose ListLag is hours each anchor would cost every reload in it a describe.
func TestARereadThatConfirmsTheLiveAnswerCostsNoReload(t *testing.T) {
	store := memory.New(policytest.Secret("OLD_KEY", "ada@example.com", policy.TierAgent, "v1"))
	count := &secretstoretest.Counting{Store: store}
	loader := policytest.Loader(count)
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { policytest.WaitEffects(t, cur) })
	for range 3 {
		if lk, err := cur.RefreshOne(context.Background(), "OLD_KEY"); err != nil || !lk.Served {
			t.Fatalf("RefreshOne(OLD_KEY) = %+v, %v; want served", lk, err)
		}
	}
	before := count.Describes.Load()
	if err := cur.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := count.Describes.Load() - before; got != 0 {
		t.Fatalf("the reload after rereads that confirmed the live answer made %d DescribeSecret calls; want 0", got)
	}
}

// describedOptions is Store with the ReadOptions of each Describe recorded.
type describedOptions struct {
	secretstore.Store
	mu   sync.Mutex
	seen []secretstore.ReadOptions
}

func (d *describedOptions) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	d.mu.Lock()
	d.seen = append(d.seen, opts)
	d.mu.Unlock()
	return d.Store.Describe(ctx, id, opts)
}

// take is the ReadOptions of every Describe since the last take.
func (d *describedOptions) take() []secretstore.ReadOptions {
	d.mu.Lock()
	defer d.mu.Unlock()
	seen := d.seen
	d.seen = nil
	return seen
}

// TestAnUnservedNamesRereadLetsTheStoreAnswerItsLastList pins the two rereads apart:
// RefreshUnserved, the miss path's reread of a name a session asked for, asks the store's
// Describe with FromLastList and merges what it answers as RefreshOne does; RefreshOne, the
// reread that follows a write, never sets it, since its caller must see that write.
func TestAnUnservedNamesRereadLetsTheStoreAnswerItsLastList(t *testing.T) {
	store := memory.New(policytest.Secret("OLD_KEY", "ada@example.com", policy.TierAgent, "v1"))
	described := &describedOptions{Store: store}
	cur, err := policy.NewCurrent(t.Context(), policytest.Loader(described), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	store.Put(policytest.Secret("NEW_KEY", "ada@example.com", policy.TierAgent, "v1"))
	if lk, err := cur.RefreshUnserved(context.Background(), "NEW_KEY"); err != nil || !lk.Served {
		t.Fatalf("RefreshUnserved(NEW_KEY) = %+v, %v; want served", lk, err)
	}
	if got := described.take(); len(got) != 1 || !got[0].FromLastList {
		t.Errorf("RefreshUnserved asked Describe with %+v; want one Describe with FromLastList", got)
	}
	if _, served := cur.Get().Secrets["NEW_KEY"]; !served {
		t.Error("RefreshUnserved did not merge NEW_KEY into the live policy")
	}
	if lk, err := cur.RefreshOne(context.Background(), "OLD_KEY"); err != nil || !lk.Served {
		t.Fatalf("RefreshOne(OLD_KEY) = %+v, %v; want served", lk, err)
	}
	if got := described.take(); len(got) != 1 || got[0].FromLastList {
		t.Errorf("RefreshOne asked Describe with %+v; want one Describe without FromLastList", got)
	}
}

// TestARereadThatConfirmsAMaxGrantSecretCostsNoReload is the same for a secret with a max-grant
// tag: a Secret compares equal to itself by value, so a reread that finds it unchanged anchors
// nothing and the next reload describes nothing.
func TestARereadThatConfirmsAMaxGrantSecretCostsNoReload(t *testing.T) {
	limited := policytest.TypeSecret("LIMITED_KEY", "ada@example.com", policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin))
	limited.Tags[policy.TagMaxGrant] = "1h"
	store := memory.New(limited)
	count := &secretstoretest.Counting{Store: store}
	loader := policytest.Loader(count)
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { policytest.WaitEffects(t, cur) })
	for range 3 {
		if lk, err := cur.RefreshOne(context.Background(), "LIMITED_KEY"); err != nil || !lk.Served {
			t.Fatalf("RefreshOne(LIMITED_KEY) = %+v, %v; want served", lk, err)
		}
	}
	before := count.Describes.Load()
	if err := cur.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := count.Describes.Load() - before; got != 0 {
		t.Fatalf("the reload after rereads that confirmed a max-grant secret made %d DescribeSecret calls; want 0", got)
	}
}

// heldCurrent starts a full listing that waits until cleanup releases it.
func heldCurrent(t *testing.T) *policy.Current {
	t.Helper()
	store := memory.New()
	lister := stale(t, store)
	loader := policytest.Loader(lister)
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { policytest.WaitEffects(t, cur) })
	listing, release := make(chan struct{}), make(chan struct{})
	lister.fetched = func() { close(listing); <-release }
	refreshed := make(chan error, 1)
	go func() { refreshed <- cur.Refresh(context.Background()) }()
	<-listing
	t.Cleanup(func() { close(release); <-refreshed })
	return cur
}

// reread requires a reread to finish before the unrelated full listing is released.
func reread(t *testing.T, cur *policy.Current, ctx context.Context, name string) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := cur.RefreshOne(ctx, name)
		done <- err
	}()
	return testwait.Receive(t, "RefreshOne("+name+") while a full listing is blocked", done)
}

// TestARereadOfANameNoSecretCanCarryWaitsOnNoReload pins that RefreshOne refuses such a name
// before any store read: free text and overlong store ids are refused during a blocked listing.
func TestARereadOfANameNoSecretCanCarryWaitsOnNoReload(t *testing.T) {
	cur := heldCurrent(t)
	for _, name := range []string{"not a secret name", "A" + strings.Repeat("B", 512-len(policytest.Prefix))} {
		if err := reread(t, cur, context.Background(), name); !errors.Is(err, policy.ErrNameInvalid) {
			t.Fatalf("RefreshOne(%.20s...) = %v, want ErrNameInvalid", name, err)
		}
	}
}

// A reread's own metadata deadline still ends it while an unrelated full listing is blocked.
func TestARereadMetadataReadEndsWithItsCaller(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &capturedRead{Store: memory.New()}
		cur := policytest.Current(t, store)
		g := store.hold(t, "list")
		full := make(chan error, 1)
		go func() { full <- cur.Refresh(t.Context()) }()
		<-g.entered
		done, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := cur.RefreshOne(done, "NEW_KEY"); !errors.Is(err, context.Canceled) {
			t.Fatalf("already canceled reread = %v; want context.Canceled", err)
		}
		metadata := store.hold(t, "describe")
		expiring, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		answered := make(chan error, 1)
		go func() { _, err := cur.RefreshOne(expiring, "NEW_KEY"); answered <- err }()
		<-metadata.entered
		synctest.Wait()
		time.Sleep(time.Minute)
		if err := <-answered; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("metadata deadline = %v; want context.DeadlineExceeded", err)
		}
		g.open()
		if err := <-full; err != nil {
			t.Fatal(err)
		}
	})
}

// abandonedRead is a memory store whose Read, once hold arms it, answers the reads hold lets pass
// as the store does, and from then on waits for each caller's context to end and answers that
// context's error, as a store's client does: a value read its caller's deadline cuts short.
type abandonedRead struct {
	*memory.Store
	mu      sync.Mutex
	holding bool
	pass    int
}

// hold arms it: the next pass reads answer, and each read after them waits for its context.
func (s *abandonedRead) hold(pass int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holding, s.pass = true, pass
}

// release disarms it: every read answers again.
func (s *abandonedRead) release() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.holding = false
}

func (s *abandonedRead) Read(ctx context.Context, source string, _ secretstore.ReadOptions) (string, error) {
	s.mu.Lock()
	held := s.holding && s.pass == 0
	if s.holding && s.pass > 0 {
		s.pass--
	}
	s.mu.Unlock()
	if held {
		<-ctx.Done()
		return "", ctx.Err()
	}
	return s.Store.Read(ctx, source, secretstore.ReadOptions{})
}

// TestAReloadWhoseContextEndsDuringItsValueReadsRecordsTheReadsItFinished: a reload whose context
// ends while it reads values - the background reload's interval passing, or the broker shutting
// down - records the reads it finished before then, publishing without the read context's
// cancellation: here a value the decoder refuses, with its one
// RefusedMessage line. The read the context cut short records nothing, and the next load reads
// that version alone again, since the version the reload finished reading is decoded. It runs in
// a synctest bubble, whose clock moves only once every goroutine of it is blocked, so the reload's
// deadline passes while its second read waits for it and never during its first.
//
// The named revert: record nothing once the reload's context has ended (answer at the first read
// ctx cut short, or record completed outcomes on that ctx); FIRST_KEY is then still served after the
// reload and this test fails.
func TestAReloadWhoseContextEndsDuringItsValueReadsRecordsTheReadsItFinished(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		local := memory.New(
			typeSecret("FIRST_KEY", policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			typeSecret("SECOND_KEY", policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
		)
		store := &abandonedRead{Store: local}
		cur, registry, logged := bootThrough(t, store)
		gained := logChecker(t, cur, logged)
		// Begin the per-refresh audit after boot's effects.
		gained()

		// A new version of each that no decoder reads. The reload reads them in name order:
		// FIRST_KEY's answers, and its context ends during SECOND_KEY's.
		local.Put(typeSecret("FIRST_KEY", policy.TypeGoogleLogin, undecodable))
		local.Put(typeSecret("SECOND_KEY", policy.TypeGoogleLogin, undecodable))
		store.hold(1)
		ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
		defer cancel()
		err := cur.Refresh(ctx)
		store.release()
		if err != nil {
			t.Fatalf("a reload whose context ended during its value reads = %v, want nil: a value read fails no reload", err)
		}
		if n := valueReads(t, registry); n != 4 {
			t.Fatalf("the policy has read %d values; want 4, the boot's two and the reload's two", n)
		}
		refusedAs(t, cur.Get(), "FIRST_KEY", policy.ReasonValueMalformed)
		if _, served := cur.Get().Secrets["SECOND_KEY"]; !served {
			t.Fatal("the reload refused SECOND_KEY, whose value read its context cut short")
		}
		if got, want := gained(), valueRefusedLine(policytest.ID("FIRST_KEY"), typeOwner, false, decodeWhy(t, policy.TypeGoogleLogin, undecodable)); got != want {
			t.Fatalf("the reload whose context ended during its second value read logged:\n%s\nwant:\n%s", got, want)
		}

		refresh(t, cur)
		if n := valueReads(t, registry); n != 5 {
			t.Fatalf("the policy has read %d values; want 5, the next load reading SECOND_KEY's version alone again", n)
		}
		refusedAs(t, cur.Get(), "FIRST_KEY", policy.ReasonValueMalformed)
		refusedAs(t, cur.Get(), "SECOND_KEY", policy.ReasonValueMalformed)
		if got, want := gained(), valueRefusedLine(policytest.ID("SECOND_KEY"), typeOwner, false, decodeWhy(t, policy.TypeGoogleLogin, undecodable)); got != want {
			t.Fatalf("the next load logged:\n%s\nwant:\n%s", got, want)
		}
	})
}

// TestARereadWhoseContextEndsBeforeItRecordsItsValueReadAnswersThatError: a reread that lists a
// version of a type secret this pod has not decoded, and whose context ends before it records that
// version's value read, including a store that returns completed bytes after cancellation
// while an unrelated full listing is blocked, has merged metadata but has not finished. It answers
// ErrValueUnchecked wrapping its context's error, not the Lookup of a reread that did, so the
// reread route answers 503 REQUEST_ENDED rather than a 200 for a value nobody checked, and can
// tell it from a reread that merged nothing. It records nothing: it writes no line, the secret is
// still served, and the next load reads that version again and refuses it. Each half runs in a
// synctest bubble, whose clock moves only once every goroutine of it is blocked, so the reread's
// deadline passes at the step the half is about and at no other.
//
// The named revert: RefreshOne drops readValues' answer (c.readValues(ctx, ctx, reads, false),
// then return lk, nil); each reread then answers a nil error and this test fails.
func TestARereadWhoseContextEndsBeforeItRecordsItsValueReadAnswersThatError(t *testing.T) {
	const deadline = 300 * time.Millisecond
	// endedUnrecorded checks what a reread of APP_KEY whose deadline passed left: its error is
	// ErrValueUnchecked and that deadline's, nothing was written and APP_KEY is still served; and,
	// once load has run, the version was read again - the boot's read, the reread's and the
	// load's - and refused.
	endedUnrecorded := func(t *testing.T, cur *policy.Current, registry *metrics.Registry, gained func() string, err error, load func()) {
		t.Helper()
		if !errors.Is(err, policy.ErrValueUnchecked) || !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("RefreshOne(APP_KEY) whose deadline passed before it recorded its value read = %v, want ErrValueUnchecked and context.DeadlineExceeded", err)
		}
		if got := gained(); got != "" {
			t.Fatalf("a reread whose deadline passed before it recorded its value read logged:\n%s", got)
		}
		if _, served := cur.Get().Secrets["APP_KEY"]; !served {
			t.Fatal("a reread that recorded nothing refused APP_KEY")
		}
		load()
		if n := valueReads(t, registry); n != 3 {
			t.Fatalf("the policy has read %d values; want 3, the boot's, the reread's and the next load's read of the same version again", n)
		}
		refusedAs(t, cur.Get(), "APP_KEY", policy.ReasonValueMalformed)
		if got, want := gained(), valueRefusedLine(policytest.ID("APP_KEY"), typeOwner, false, decodeWhy(t, policy.TypeGoogleLogin, undecodable)); got != want {
			t.Fatalf("the load that read the version again logged:\n%s\nwant:\n%s", got, want)
		}
	}

	t.Run("while its value read is out", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			local := memory.New(typeSecret("APP_KEY", policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
			store := &abandonedRead{Store: local}
			cur, registry, logged := bootThrough(t, store)
			gained := logChecker(t, cur, logged)
			if got := gained(); got != noProfilesLine {
				t.Fatalf("the first load logged:\n%s", got)
			}
			local.Put(typeSecret("APP_KEY", policy.TypeGoogleLogin, undecodable))
			store.hold(0)
			ctx, cancel := context.WithTimeout(context.Background(), deadline)
			defer cancel()
			_, err := cur.RefreshOne(ctx, "APP_KEY")
			store.release()
			endedUnrecorded(t, cur, registry, gained, err, func() { refresh(t, cur) })
		})
	})

	t.Run("after a completed read returns past its deadline", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			local := memory.New(typeSecret("APP_KEY", policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
			store := &lockedOutRead{Store: local}
			cur, registry, logged := bootThrough(t, store)
			gained := logChecker(t, cur, logged)
			if got := gained(); got != noProfilesLine {
				t.Fatalf("the first load logged:\n%s", got)
			}
			local.Put(typeSecret("APP_KEY", policy.TypeGoogleLogin, undecodable))
			readEntered, readRelease := store.armRead()
			ctx, cancel := context.WithTimeout(context.Background(), deadline)
			defer cancel()
			rereadDone := make(chan struct{})
			var rereadErr error
			go func() {
				defer close(rereadDone)
				_, rereadErr = cur.RefreshOne(ctx, "APP_KEY")
			}()
			<-readEntered

			// A full listing can overlap without holding any reread publication lock.
			listEntered, listRelease := store.holdList()
			reloadDone := make(chan struct{})
			var reloadErr error
			go func() {
				defer close(reloadDone)
				reloadErr = cur.Refresh(context.Background())
			}()
			<-listEntered
			released := false
			letGo := func() {
				if !released {
					released = true
					close(listRelease)
				}
			}
			t.Cleanup(func() { letGo(); <-reloadDone; <-rereadDone })

			// Let the caller's deadline pass before the store returns completed bytes,
			// then verify the canceled outcome is not recorded.
			synctest.Wait()
			time.Sleep(deadline)
			synctest.Wait()
			close(readRelease)
			synctest.Wait()
			select {
			case <-rereadDone:
			default:
				t.Fatalf("RefreshOne(APP_KEY) did not answer after the canceled value read returned")
			}
			endedUnrecorded(t, cur, registry, gained, rereadErr, func() {
				letGo()
				<-reloadDone
				if reloadErr != nil {
					t.Fatalf("Refresh: %v", reloadErr)
				}
			})
		})
	})
}

// hangingLister answers page until hang; from then on it holds each call until unhang releases
// every held call with page, or until the call's context ends and it answers that context's error,
// as the SDK does: a Secrets Manager that stops answering, then answers again. heldCalls counts the
// calls it has held. hang and unhang pair: a repeated hang keeps holding, and an unhang with
// nothing held does nothing.
type hangingLister struct {
	*memory.Store
	listed    []secretstore.Listing
	heldCalls atomic.Int64
	mu        sync.Mutex
	held      chan struct{} // closed by unhang; nil while it answers
}

func (h *hangingLister) hang() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held == nil {
		h.held = make(chan struct{})
	}
}

func (h *hangingLister) unhang() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.held != nil {
		close(h.held)
		h.held = nil
	}
}

func (h *hangingLister) List(ctx context.Context, prefix string, _ secretstore.ReadOptions) ([]secretstore.Listing, error) {
	h.mu.Lock()
	held := h.held
	h.mu.Unlock()
	if held != nil {
		h.heldCalls.Add(1)
		select {
		case <-held:
		case <-ctx.Done():
			// Worded as the AWS store words a listing that failed.
			return nil, fmt.Errorf("list secrets under %s: %w", prefix, ctx.Err())
		}
	}
	return h.listed, nil
}

// hangingLoader is the loader of an empty namespace whose listing lister answers.
func hangingLoader(t testing.TB) (*hangingLister, policy.Loader) {
	t.Helper()
	store := memory.New()
	listed, err := store.List(context.Background(), policytest.Prefix, secretstore.ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	lister := &hangingLister{Store: store, listed: listed}
	loader := policytest.Loader(lister)
	return lister, loader
}

// TestAReloadGivesUpWithinItsInterval pins that a periodic reload whose Secrets Manager stops
// answering fails once its interval has passed and logs LoadFailedMessage rather than
// leaving that full-load attempt running indefinitely. It runs in a synctest
// bubble (testwait.Bubble), which waits for the reload goroutine to return, so none of its lines
// reach a later test's capture.
func TestAReloadGivesUpWithinItsInterval(t *testing.T) {
	testwait.Bubble(t, func(t testing.TB) {
		lister, loader := hangingLoader(t)
		logged := policytest.CaptureLog(t)
		cur, err := policy.NewCurrent(t.Context(), loader, 50*time.Millisecond)
		if err != nil {
			t.Fatal(err)
		}
		lister.hang()
		const failed = "ERROR " + policy.LoadFailedMessage + " error=\"list secrets under " + policytest.Prefix + ": context deadline exceeded\"\n"
		awaitQuiet(t, "the hung reload's failure line", func() (string, bool) {
			log := logged.String()
			return log, strings.Contains(log, failed)
		})
		lister.unhang()
		// The explicit reread remains usable after a full-load failure.
		if _, err := cur.RefreshOne(context.Background(), "NEW_KEY"); err != nil {
			t.Fatalf("RefreshOne after the hung reload gave up = %v", err)
		}
	})
}

// TestAReloadItsShutdownEndsLogsNothing pins that a reload cut short because NewCurrent's context
// ended, the broker shutting down, is no failed load: LoadFailedMessage says a reload failed while
// the broker was serving, so a reload in flight when that context ends logs nothing.
func TestAReloadItsShutdownEndsLogsNothing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		lister, loader := hangingLoader(t)
		logged := policytest.CaptureLog(t)
		ctx, shutdown := context.WithCancel(t.Context())
		cur, err := policy.NewCurrent(ctx, loader, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		lister.hang()
		time.Sleep(time.Minute + time.Second)
		synctest.Wait()
		if held := lister.heldCalls.Load(); held != 1 {
			t.Fatalf("%d reloads held on the listing a minute in, want the first", held)
		}
		shutdown()
		synctest.Wait() // the reload has returned, and its goroutine with it
		policytest.WaitEffects(t, cur)
		if logged.String() != noProfilesLine {
			t.Fatalf("a reload the shutdown ended logged:\n%s", logged)
		}
	})
}

// TestANilReloadClockIsTheRealClock pins NewCurrentOn's nil clock: it is clock.Real, as
// NewCurrent's is, so the reload ticker and each reload's bound run on the time the process reads.
// The row runs in a synctest bubble, whose time is what clock.Real reads inside it, so the hour to
// the first reload passes at no cost, and synctest.Wait returns once that reload has returned.
//
// The named revert: drop NewCurrentOn's default; the reload goroutine then reads the nil clock in
// clock.NewTicker and panics, which ends the test binary inside this row.
func TestANilReloadClockIsTheRealClock(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := memory.New()
		policytest.CaptureLog(t)
		cur, err := policy.NewCurrentOn(t.Context(), policytest.Loader(store), time.Hour, nil)
		if err != nil {
			t.Fatal(err)
		}
		store.Put(policytest.Secret("LATER_KEY", "ada@example.com", policy.TierAgent, "v1"))
		time.Sleep(time.Hour + time.Second)
		synctest.Wait()
		if _, served := cur.Get().Secrets["LATER_KEY"]; !served {
			t.Fatalf("an hour after NewCurrentOn with a nil clock the policy serves %v, want LATER_KEY: its reload ran on no clock", cur.Get().Secrets)
		}
	})
}

// refusedLine is the exact RefusedMessage line Current writes, as CaptureLog reads it, for the
// secret whose whole name in the store is id: refused for reason, its owner tag owner, first_load
// on the pod's first load, and was the reason before on a change of reason ("" for none).
func refusedLine(id, reason, owner string, firstLoad bool, was string) string {
	line := "ERROR " + policy.RefusedMessage + " name=" + id + " reason=" + reason + " owner=" + textValue(owner) + " first_load=" + strconv.FormatBool(firstLoad)
	if was != "" {
		line += " was=" + was
	}
	return line + "\n"
}

// valueRefusedLine is the RefusedMessage line of a ReasonValueMalformed refusal: refusedLine with
// the refusal's detail after it, the decoder's or the mint's words ("" for none), quoted as slog's
// text output quotes a value that holds a space.
func valueRefusedLine(id, owner string, firstLoad bool, detail string) string {
	line := strings.TrimSuffix(refusedLine(id, policy.ReasonValueMalformed, owner, firstLoad, ""), "\n")
	if detail != "" {
		line += " detail=" + strconv.Quote(detail)
	}
	return line + "\n"
}

// decodeWhy is policy.DecodeValue's refusal of value read as secretType, which a value refusal
// carries as its detail. A value the decoder reads is a test bug.
func decodeWhy(t *testing.T, secretType, value string) string {
	t.Helper()
	err := policy.DecodeValue(secretType, value)
	if err == nil {
		t.Fatalf("the decoder reads the %s value the test calls undecodable", secretType)
	}
	return err.Error()
}

// noProfilesLine is the exact ProfilesAppliedMessage line a policy with no profiles file writes
// at its first publish, after the lines of the secrets that publish refuses. Its message is
// written out rather than read from the constant: it is a text the operate page documents and
// scripts/github-profile-check.sh reads, so a change to the constant has to fail here, and it
// begins "broker:" as every other line of the broker does.
const noProfilesLine = `INFO broker: profiles applied served=0 refused=0 file_digest=""` + "\n"

// servableLine is the exact ServableMessage line Current writes, as CaptureLog reads it, for the
// secret whose whole name in the store is id, which was refused for reason with owner: now is
// servable or absent.
func servableLine(id, reason, owner, now string) string {
	return "INFO " + policy.ServableMessage + " name=" + id + " reason=" + reason + " owner=" + textValue(owner) + " now=" + now + "\n"
}

// textValue is a fixture's value as slog's text output writes it: as it is, and quoted when it is
// empty. No fixture value holds a space, a quote or an equals sign, which it would quote too.
func textValue(value string) string {
	if value == "" {
		return `""`
	}
	return value
}

// unservable is the broker_unservable_secrets sample of the secret whose whole name in the store
// is id, refused for reason with owner, as the scrape writes it.
func unservable(id, reason, owner string) string {
	return `broker_unservable_secrets{secret="` + id + `",reason="` + reason + `",owner="` + owner + `"} 1` + "\n"
}

// TestThePolicyWritesAChangeOfASecretsStateNotEachLoad pins the rule the policy's lines follow: a
// line marks a change of a secret's state, never a load. The pod's first load writes one
// RefusedMessage line for each secret it refuses, marked first_load, the owner empty for the two
// reasons that are the owner tag's own; a load, a boot's catch-up load or a reread that finds what
// the live policy holds writes nothing; a failed load keeps the live set and writes nothing; a
// change of reason writes one line naming the reason before; a secret that gains a value, and one
// that leaves the store, writes one ServableMessage line, now=servable and now=absent; and a
// reread keeps the same set under the same rule. broker_unservable_secrets holds one series for
// each refused secret after every step, its owner the one the store holds now, and a reread of a
// name the store does not hold adds none. A refusal moves no Version. The steps call Refresh and
// RefreshOne themselves, in a synctest bubble whose clock moves only when they wait, so the
// hour's reload NewCurrent starts never runs between them and its goroutine is gone when the
// bubble ends.
//
// The named revert: write a line for every refused secret at every publish, not only for one
// whose state changed; the catch-up load's step then fails.
func TestThePolicyWritesAChangeOfASecretsStateNotEachLoad(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		noOwner := policytest.Secret("NO_OWNER_KEY", owner, policy.TierAgent, "v")
		delete(noOwner.Tags, policy.TagOwner)
		store := &failingSecrets{Store: memory.New(
			policytest.Secret("SERVED_KEY", owner, policy.TierAgent, "v"),
			policytest.Secret("NO_VALUE_KEY", owner, policy.TierAgent, ""),
			policytest.Secret("BAD_OWNER_KEY", "sjawhar", policy.TierAgent, "v"),
			policytest.Secret("GOING_KEY", owner, "admin", "v"),
			noOwner,
		)}
		loader := policy.Loader{Store: store, Prefix: policytest.Prefix}
		logged := policytest.CaptureLog(t)
		cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
		if err != nil {
			t.Fatalf("NewCurrent: %v", err)
		}
		registry := metrics.New()
		policy.NewUnservableSecrets(registry, cur)
		ctx := context.Background()
		refresh := func() error { return cur.Refresh(ctx) }
		reread := func(name string) func() error {
			return func() error { _, err := cur.RefreshOne(ctx, name); return err }
		}
		badOwner, going, noOwnerID, noValue, newKey := policytest.ID("BAD_OWNER_KEY"), policytest.ID("GOING_KEY"), policytest.ID("NO_OWNER_KEY"), policytest.ID("NO_VALUE_KEY"), policytest.ID("NEW_KEY")

		gained, version := logChecker(t, cur, logged), cur.Get().Version
		for _, step := range []struct {
			name string
			// act is the step; nil for the first load, which NewCurrent took above.
			act func() error
			// lines is every line the step writes, in order.
			lines string
			// series is every sample of broker_unservable_secrets after it, in any order.
			series []string
			// moves is whether the step moves the policy's Version.
			moves bool
		}{
			{name: "the pod's first load", lines: refusedLine(badOwner, policy.ReasonOwnerTagMalformed, "", true, "") +
				refusedLine(going, policy.ReasonTierTagMalformed, owner, true, "") +
				refusedLine(noOwnerID, policy.ReasonOwnerTagMissing, "", true, "") +
				refusedLine(noValue, policy.ReasonNoCurrentValue, owner, true, "") + noProfilesLine,
				series: []string{
					unservable(badOwner, policy.ReasonOwnerTagMalformed, ""), unservable(going, policy.ReasonTierTagMalformed, owner),
					unservable(noOwnerID, policy.ReasonOwnerTagMissing, ""), unservable(noValue, policy.ReasonNoCurrentValue, owner),
				}},
			{name: "the boot's catch-up load over the same store", act: refresh,
				series: []string{
					unservable(badOwner, policy.ReasonOwnerTagMalformed, ""), unservable(going, policy.ReasonTierTagMalformed, owner),
					unservable(noOwnerID, policy.ReasonOwnerTagMissing, ""), unservable(noValue, policy.ReasonNoCurrentValue, owner),
				}},
			{name: "a reread of a refused secret that has not changed", act: reread("NO_VALUE_KEY"),
				series: []string{
					unservable(badOwner, policy.ReasonOwnerTagMalformed, ""), unservable(going, policy.ReasonTierTagMalformed, owner),
					unservable(noOwnerID, policy.ReasonOwnerTagMissing, ""), unservable(noValue, policy.ReasonNoCurrentValue, owner),
				}},
			{name: "a reread of a name the store does not hold", act: reread("NO_SUCH_KEY"),
				series: []string{
					unservable(badOwner, policy.ReasonOwnerTagMalformed, ""), unservable(going, policy.ReasonTierTagMalformed, owner),
					unservable(noOwnerID, policy.ReasonOwnerTagMissing, ""), unservable(noValue, policy.ReasonNoCurrentValue, owner),
				}},
			{name: "a load the store fails", act: func() error {
				live := cur.Get()
				store.mu.Lock()
				store.failing = true
				store.mu.Unlock()
				defer func() {
					store.mu.Lock()
					store.failing = false
					store.mu.Unlock()
				}()
				if err := cur.Refresh(ctx); err == nil {
					return errors.New("Refresh with the listing failing = nil error, want its failure")
				}
				if cur.Get() != live {
					return errors.New("a failed load replaced the live set")
				}
				return nil
			}, series: []string{
				unservable(badOwner, policy.ReasonOwnerTagMalformed, ""), unservable(going, policy.ReasonTierTagMalformed, owner),
				unservable(noOwnerID, policy.ReasonOwnerTagMissing, ""), unservable(noValue, policy.ReasonNoCurrentValue, owner),
			}},
			{name: "a refusal whose reason changes", act: func() error {
				store.Put(policytest.Secret("NO_OWNER_KEY", owner, "admin", "v"))
				return refresh()
			}, lines: refusedLine(noOwnerID, policy.ReasonTierTagMalformed, owner, false, policy.ReasonOwnerTagMissing),
				series: []string{
					unservable(badOwner, policy.ReasonOwnerTagMalformed, ""), unservable(going, policy.ReasonTierTagMalformed, owner),
					unservable(noOwnerID, policy.ReasonTierTagMalformed, owner), unservable(noValue, policy.ReasonNoCurrentValue, owner),
				}},
			{name: "a secret that gains a value", act: func() error {
				store.Put(policytest.Secret("NO_VALUE_KEY", owner, policy.TierAgent, "v1"))
				return refresh()
			}, lines: servableLine(noValue, policy.ReasonNoCurrentValue, owner, "servable"), moves: true,
				series: []string{
					unservable(badOwner, policy.ReasonOwnerTagMalformed, ""), unservable(going, policy.ReasonTierTagMalformed, owner),
					unservable(noOwnerID, policy.ReasonTierTagMalformed, owner),
				}},
			{name: "a refused secret that leaves the store", act: func() error {
				store.Delete(going)
				return refresh()
			}, lines: servableLine(going, policy.ReasonTierTagMalformed, owner, "absent"),
				series: []string{unservable(badOwner, policy.ReasonOwnerTagMalformed, ""), unservable(noOwnerID, policy.ReasonTierTagMalformed, owner)}},
			{name: "a reread that finds a new secret refused", act: func() error {
				store.Put(policytest.Secret("NEW_KEY", owner, policy.TierAgent, ""))
				return reread("NEW_KEY")()
			}, lines: refusedLine(newKey, policy.ReasonNoCurrentValue, owner, false, ""),
				series: []string{
					unservable(badOwner, policy.ReasonOwnerTagMalformed, ""), unservable(noOwnerID, policy.ReasonTierTagMalformed, owner),
					unservable(newKey, policy.ReasonNoCurrentValue, owner),
				}},
			{name: "the load after that reread", act: refresh,
				series: []string{
					unservable(badOwner, policy.ReasonOwnerTagMalformed, ""), unservable(noOwnerID, policy.ReasonTierTagMalformed, owner),
					unservable(newKey, policy.ReasonNoCurrentValue, owner),
				}},
			{name: "an owner tag that changes under the same reason", act: func() error {
				store.Put(policytest.Secret("NEW_KEY", other, policy.TierAgent, ""))
				return refresh()
			}, series: []string{
				unservable(badOwner, policy.ReasonOwnerTagMalformed, ""), unservable(noOwnerID, policy.ReasonTierTagMalformed, owner),
				unservable(newKey, policy.ReasonNoCurrentValue, other),
			}},
			{name: "a reread that finds a refused secret servable", act: func() error {
				store.Put(policytest.Secret("BAD_OWNER_KEY", owner, policy.TierAgent, "v"))
				return reread("BAD_OWNER_KEY")()
			}, lines: servableLine(badOwner, policy.ReasonOwnerTagMalformed, "", "servable"), moves: true,
				series: []string{unservable(noOwnerID, policy.ReasonTierTagMalformed, owner), unservable(newKey, policy.ReasonNoCurrentValue, other)}},
		} {
			if step.act != nil {
				if err := step.act(); err != nil {
					t.Fatalf("%s: %v", step.name, err)
				}
			}
			if got := gained(); got != step.lines {
				t.Fatalf("%s logged:\n%s\nwant:\n%s", step.name, got, step.lines)
			}
			slices.Sort(step.series)
			if got, want := samplesOf(t, registry, "broker_unservable_secrets"), strings.Join(step.series, ""); got != want {
				t.Fatalf("after %s broker_unservable_secrets reads\n%s\nwant one series for each refused secret\n%s", step.name, got, want)
			}
			if moved := cur.Get().Version != version; moved != step.moves {
				t.Fatalf("%s moved the policy version: %t, want %t", step.name, moved, step.moves)
			}
			version = cur.Get().Version
		}
	})
}

// TestAFailingReloadLogsOnceUntilItLoadsAgain pins the reload NewCurrent runs to the same rule: a
// run of reloads that fail writes LoadFailedMessage once, at its first failure, and the reload that
// loads again writes LoadRecoveredMessage once, after which a reload of a store that answers writes
// nothing. The store-read counter shows each reload was made. It runs on the synctest reload
// shape of TestAReloadItsShutdownEndsLogsNothing, whose bubble moves the clock reload by reload.
//
// The named revert: drop the failing flag from the reload loop, logging every failed reload; the
// second failure's line then fails this test.
func TestAFailingReloadLogsOnceUntilItLoadsAgain(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &failingSecrets{Store: memory.New(policytest.Secret("DEEL_API_KEY", owner, policy.TierAgent, "v"))}
		registry := metrics.New()
		loader := policy.Loader{Store: store, Prefix: policytest.Prefix, StoreReads: policy.NewStoreReads(registry)}
		logged := policytest.CaptureLog(t)
		cur, err := policy.NewCurrent(t.Context(), loader, time.Minute)
		if err != nil {
			t.Fatal(err)
		}
		setFailing := func(failing bool) {
			store.mu.Lock()
			store.failing = failing
			store.mu.Unlock()
		}
		const (
			failed    = "ERROR " + policy.LoadFailedMessage + " error=\"list secrets under " + policytest.Prefix + ": ThrottlingException: Rate exceeded\"\n"
			recovered = "INFO " + policy.LoadRecoveredMessage + "\n"
		)
		for _, step := range []struct {
			name    string
			failing bool
			// wait is how long the step lets the clock run: the reloads at one minute and at two
			// for the first, the next one for each after it.
			wait   time.Duration
			lists  int
			logged string
		}{
			{"two reloads that fail", true, 2*time.Minute + time.Second, 3, noProfilesLine + failed},
			{"the reload that loads again", false, time.Minute, 4, noProfilesLine + failed + recovered},
			{"a reload after it", false, time.Minute, 5, noProfilesLine + failed + recovered},
		} {
			setFailing(step.failing)
			time.Sleep(step.wait)
			synctest.Wait()
			policytest.WaitEffects(t, cur)
			if got, want := samplesOf(t, registry, "broker_policy_store_reads_total"), `broker_policy_store_reads_total{read="list"} `+strconv.Itoa(step.lists)+"\n"; got != want {
				t.Fatalf("after %s the store reads are\n%s\nwant\n%s", step.name, got, want)
			}
			if logged.String() != step.logged {
				t.Fatalf("after %s the reload logged:\n%s\nwant:\n%s", step.name, logged, step.logged)
			}
		}
	})
}

// TestADottedSecretsStateLinesNameItsStoreID: the lines of a dotted secret's state name it by its
// whole name in the store, its id, in which each dot of the name is an underscore. slack.legion
// tagged with the kind github is refused at the first load, name-kind-mismatch, in one
// RefusedMessage line naming example/agent-secrets/slack_legion with the refusal's detail, and
// broker_unservable_secrets holds that id. Retagged with the kind slack, its reread writes one
// ServableMessage line naming the same id, now=servable, since the policy serves the name that id
// gives back, and the series goes.
//
// The fixture is of the namespace legion, the deployment's own, which the test's profiles file
// declares, and is owned by shared.
func TestADottedSecretsStateLinesNameItsStoreID(t *testing.T) {
	const id = policytest.Prefix + "slack_legion"
	tagged := func(kind string) memory.Secret {
		return policytest.Proxied(policytest.Secret("slack.legion", policy.OwnerShared, policy.TierAgent, "xoxb-v1"), kind)
	}
	store := memory.New(tagged("github"))
	logged := policytest.CaptureLog(t)
	registry := metrics.New()
	cur := policytest.MeteredProfiledCurrent(t, store, registry, policytest.Declaring(policytest.KindsFile(), "legion"))
	gained := logChecker(t, cur, logged)

	refused := strings.TrimSuffix(refusedLine(id, policy.ReasonNameKindMismatch, policy.OwnerShared, true, ""), "\n") +
		" detail=" + strconv.Quote("the first label is slack, and the proxy tag names github") + "\n"
	if got := gained(); !strings.HasPrefix(got, refused) || strings.Count(got, "\n") != 2 || strings.Count(got, policy.ProfilesAppliedMessage) != 1 {
		t.Fatalf("the first load logged:\n%s\nwant the refusal's line, then the profiles line:\n%s", got, refused)
	}
	if got, want := samplesOf(t, registry, "broker_unservable_secrets"), unservable(id, policy.ReasonNameKindMismatch, policy.OwnerShared); got != want {
		t.Fatalf("after the first load broker_unservable_secrets reads\n%s\nwant the one series of the secret's id\n%s", got, want)
	}

	store.Put(tagged("slack"))
	if lk, err := cur.RefreshOne(context.Background(), "slack.legion"); err != nil || !lk.Served || lk.Secret.Proxy != "slack" {
		t.Fatalf("RefreshOne(slack.legion) once its tag names the kind slack = %+v, %v; want it served behind that kind", lk, err)
	}
	if got, want := gained(), servableLine(id, policy.ReasonNameKindMismatch, policy.OwnerShared, "servable"); got != want {
		t.Fatalf("the reread logged:\n%s\nwant:\n%s", got, want)
	}
	if got := samplesOf(t, registry, "broker_unservable_secrets"); got != "" {
		t.Fatalf("after the reread broker_unservable_secrets reads\n%s\nwant no series", got)
	}
}

// capturedRead holds one real store result after it was read, not before it is fetched.
// Each gate is consumed once, so a concurrent reread reaches the same store independently.
type capturedRead struct {
	*memory.Store
	mu    sync.Mutex
	gates map[string]*readGate
}

type readGate struct {
	entered chan struct{}
	release chan struct{}
}

func (s *capturedRead) hold(t *testing.T, call string) *readGate {
	t.Helper()
	g := &readGate{entered: make(chan struct{}), release: make(chan struct{})}
	s.mu.Lock()
	if s.gates == nil {
		s.gates = map[string]*readGate{}
	}
	s.gates[call] = g
	s.mu.Unlock()
	t.Cleanup(func() { g.open() })
	return g
}

func (g *readGate) open() {
	select {
	case <-g.release:
	default:
		close(g.release)
	}
}

func (s *capturedRead) pause(ctx context.Context, call string) error {
	s.mu.Lock()
	g := s.gates[call]
	delete(s.gates, call)
	s.mu.Unlock()
	if g == nil {
		return nil
	}
	close(g.entered)
	select {
	case <-g.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *capturedRead) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	listed, err := s.Store.List(ctx, prefix, opts)
	if cut := s.pause(ctx, "list"); cut != nil {
		return nil, cut
	}
	return listed, err
}

func (s *capturedRead) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	listed, err := s.Store.Describe(ctx, id, opts)
	if cut := s.pause(ctx, "describe"); cut != nil {
		return secretstore.Listing{}, cut
	}
	return listed, err
}

func (s *capturedRead) Read(ctx context.Context, source string, opts secretstore.ReadOptions) (string, error) {
	value, err := s.Store.Read(ctx, source, opts)
	if cut := s.pause(ctx, "value"); cut != nil {
		return "", cut
	}
	return value, err
}

func independentReread(t *testing.T, call, result string) {
	t.Helper()
	key := func(tier, value string) memory.Secret {
		if call == "value" {
			return typeSecret("APP_KEY", policy.TypeGoogleLogin, value)
		}
		return policytest.Secret("APP_KEY", typeOwner, tier, value)
	}
	valid := policytest.TypeValue(policy.TypeGoogleLogin)
	store := &capturedRead{Store: memory.New(key(policy.TierAgent, valid))}
	cur := policytest.Current(t, store)
	if call == "describe" {
		store.Put(key(policy.TierHuman, valid))
		if _, err := cur.RefreshOne(t.Context(), "APP_KEY"); err != nil {
			t.Fatal(err)
		}
	}
	if call == "value" {
		store.Put(key(policy.TierAgent, valid+"\n"))
	}
	g := store.hold(t, call)
	full := make(chan error, 1)
	go func() { full <- cur.Refresh(t.Context()) }()
	testwait.Receive(t, "the full refresh's captured "+call, g.entered)
	switch result {
	case "absent":
		store.Delete(policytest.ID("APP_KEY"))
	case "refused":
		store.Put(key("invalid", undecodable))
	default:
		store.Put(key(policy.TierAgent, valid+"\n\n"))
	}
	type answer struct {
		lk  policy.Lookup
		err error
	}
	done := make(chan answer, 1)
	go func() {
		lk, err := cur.RefreshOne(t.Context(), "APP_KEY")
		done <- answer{lk, err}
	}()
	got := testwait.Receive(t, "the reread to publish before the full "+call+" is released", done)
	if got.err != nil {
		t.Fatal(got.err)
	}
	check := func() {
		t.Helper()
		_, served := cur.Get().Secrets["APP_KEY"]
		switch result {
		case "absent":
			if served || len(cur.Get().Refused) != 0 {
				t.Fatalf("deleted key restored: %+v", cur.Get())
			}
		case "refused":
			reason := policy.ReasonTierTagMalformed
			if call == "value" {
				reason = policy.ReasonValueMalformed
			}
			refusedAs(t, cur.Get(), "APP_KEY", reason)
		default:
			if !served || cur.Get().Secrets["APP_KEY"].Tier != policy.TierAgent {
				t.Fatalf("new served answer lost: %+v", cur.Get())
			}
		}
	}
	check()
	g.open()
	if err := testwait.Receive(t, "the released full refresh", full); err != nil {
		t.Fatal(err)
	}
	check()
}

func TestARereadAnswersDuringAFullListing(t *testing.T) {
	independentReread(t, "list", "served")
}

func TestARereadAnswersDuringARefreshLoadOne(t *testing.T) {
	independentReread(t, "describe", "served")
}

func TestARereadAnswersDuringARefreshValueRead(t *testing.T) {
	independentReread(t, "value", "refused")
}

func TestALateListingCannotUndoAReread(t *testing.T) {
	for _, result := range []string{"served", "absent", "refused"} {
		t.Run(result, func(t *testing.T) { independentReread(t, "list", result) })
	}
}

func TestALateRefreshLoadOneCannotUndoAReread(t *testing.T) {
	for _, result := range []string{"served", "absent", "refused"} {
		t.Run(result, func(t *testing.T) { independentReread(t, "describe", result) })
	}
}

func (s *capturedRead) ListLag() time.Duration { return listLag }

func TestConfirmingAndAbsentObservationsProtectAnOverlappingListing(t *testing.T) {
	for _, absent := range []bool{false, true} {
		t.Run(strconv.FormatBool(absent), func(t *testing.T) {
			base := policytest.Secret("APP_KEY", typeOwner, policy.TierHuman, "v")
			store := &capturedRead{Store: memory.New()}
			if !absent {
				store.Put(base)
			}
			cur := policytest.Current(t, store)
			store.Put(policytest.Secret("APP_KEY", typeOwner, policy.TierAgent, "v"))
			g := store.hold(t, "list")
			full := make(chan error, 1)
			go func() { full <- cur.Refresh(t.Context()) }()
			<-g.entered
			if absent {
				store.Delete(policytest.ID("APP_KEY"))
			} else {
				store.Put(base)
			}
			lk, err := cur.RefreshOne(t.Context(), "APP_KEY")
			if err != nil || lk.Served == absent {
				t.Fatalf("confirming reread = %+v, %v", lk, err)
			}
			g.open()
			if err := <-full; err != nil {
				t.Fatal(err)
			}
			if absent {
				if _, served := cur.Get().Secrets["APP_KEY"]; served {
					t.Fatal("listing undid an unserved-absent observation")
				}
			} else if cur.Get().Secrets["APP_KEY"].Tier != policy.TierHuman {
				t.Fatal("listing undid a confirming observation")
			}
			before := store.Calls("describe")
			refresh(t, cur)
			if got := store.Calls("describe") - before; got != 0 {
				t.Fatalf("confirmation added %d future describes", got)
			}
		})
	}
}

func TestAnExpiredConfirmedAnchorSurvivesAListingSlowerThanListLag(t *testing.T) {
	store := &capturedRead{Store: memory.New()}
	cur := policytest.Current(t, store)
	var nanos atomic.Int64
	nanos.Store(time.Now().UnixNano())
	policy.SetNow(cur, func() time.Time { return time.Unix(0, nanos.Load()) })
	secret := policytest.Secret("APP_KEY", typeOwner, policy.TierHuman, "v")
	store.Put(secret)
	if _, err := cur.RefreshOne(t.Context(), "APP_KEY"); err != nil {
		t.Fatal(err)
	}
	nanos.Add(int64(listLag + time.Second))
	store.Put(policytest.Secret("APP_KEY", typeOwner, policy.TierAgent, "v"))
	g := store.hold(t, "list")
	full := make(chan error, 1)
	go func() { full <- cur.Refresh(t.Context()) }()
	<-g.entered
	store.Put(secret)
	if _, err := cur.RefreshOne(t.Context(), "APP_KEY"); err != nil {
		t.Fatal(err)
	}
	nanos.Add(int64(2 * listLag))
	g.open()
	if err := <-full; err != nil {
		t.Fatal(err)
	}
	if cur.Get().Secrets["APP_KEY"].Tier != policy.TierHuman {
		t.Fatal("slow listing undid an expired anchor's confirmation")
	}
	before := store.Calls("describe")
	refresh(t, cur)
	if got := store.Calls("describe") - before; got != 0 {
		t.Fatalf("expired confirmation caused %d future describes", got)
	}
}

func TestTwoRereadsKeepTheNewerObservationInEitherCompletionOrder(t *testing.T) {
	for _, olderFirst := range []bool{false, true} {
		t.Run(strconv.FormatBool(olderFirst), func(t *testing.T) {
			store := &capturedRead{Store: memory.New(policytest.Secret("APP_KEY", typeOwner, policy.TierAgent, "v"))}
			cur := policytest.Current(t, store)
			store.Put(policytest.Secret("APP_KEY", typeOwner, policy.TierHuman, "v"))
			old := store.hold(t, "describe")
			older := make(chan error, 1)
			go func() { _, err := cur.RefreshOne(t.Context(), "APP_KEY"); older <- err }()
			<-old.entered
			store.Put(policytest.Secret("APP_KEY", typeOwner, policy.TierAgent, "v"))
			new := store.hold(t, "describe")
			newer := make(chan error, 1)
			go func() { _, err := cur.RefreshOne(t.Context(), "APP_KEY"); newer <- err }()
			<-new.entered
			first, second, a, b := old, new, older, newer
			if !olderFirst {
				first, second, a, b = new, old, newer, older
			}
			first.open()
			if err := <-a; err != nil {
				t.Fatal(err)
			}
			second.open()
			if err := <-b; err != nil {
				t.Fatal(err)
			}
			if cur.Get().Secrets["APP_KEY"].Tier != policy.TierAgent {
				t.Fatal("older changed reread replaced newer confirming observation")
			}
		})
	}
}

func TestARefreshRedescribeUsesItsOwnObservationTicket(t *testing.T) {
	store := &capturedRead{Store: memory.New(policytest.Secret("APP_KEY", typeOwner, policy.TierAgent, "v"))}
	cur := policytest.Current(t, store)
	store.Put(policytest.Secret("APP_KEY", typeOwner, policy.TierHuman, "v"))
	if _, err := cur.RefreshOne(t.Context(), "APP_KEY"); err != nil {
		t.Fatal(err)
	}
	g := store.hold(t, "list")
	full := make(chan error, 1)
	go func() { full <- cur.Refresh(t.Context()) }()
	<-g.entered
	store.Put(policytest.Secret("APP_KEY", typeOwner, policy.TierAgent, "v"))
	if _, err := cur.RefreshOne(t.Context(), "APP_KEY"); err != nil {
		t.Fatal(err)
	}
	store.Put(policytest.Secret("APP_KEY", typeOwner, policy.TierHuman, "v"))
	g.open()
	if err := <-full; err != nil {
		t.Fatal(err)
	}
	if cur.Get().Secrets["APP_KEY"].Tier != policy.TierHuman {
		t.Fatal("a newer re-describe was ordered by its old full-listing ticket")
	}
}

func TestContendingRereadsNeverRepeatStoreIO(t *testing.T) {
	store := &capturedRead{Store: memory.New()}
	cur := policytest.Current(t, store)
	const names = 24
	for i := range names {
		store.Put(policytest.Secret(fmt.Sprintf("KEY_%d", i), typeOwner, policy.TierAgent, "v"))
	}
	start := make(chan struct{})
	done := make(chan error, names)
	before := store.Calls("describe")
	for i := range names {
		go func() { <-start; _, err := cur.RefreshOne(t.Context(), fmt.Sprintf("KEY_%d", i)); done <- err }()
	}
	close(start)
	for range names {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	if got := store.Calls("describe") - before; got != names {
		t.Fatalf("contending rereads made %d describes; want exactly %d", got, names)
	}
	if len(cur.Get().Secrets) != names {
		t.Fatalf("concurrent publications retained %d names; want %d", len(cur.Get().Secrets), names)
	}
}

type panickingMetadata struct {
	secretstore.Store
	call  string
	armed atomic.Bool
}

func (s *panickingMetadata) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	if s.call == "list" && s.armed.CompareAndSwap(true, false) {
		panic("metadata panic")
	}
	return s.Store.List(ctx, prefix, opts)
}

func (s *panickingMetadata) Describe(ctx context.Context, id string, opts secretstore.ReadOptions) (secretstore.Listing, error) {
	if s.call == "describe" && s.armed.CompareAndSwap(true, false) {
		panic("metadata panic")
	}
	return s.Store.Describe(ctx, id, opts)
}

func TestMetadataFlightsAreRemovedOnFailureCancellationAndPanic(t *testing.T) {
	for _, call := range []string{"list", "describe"} {
		t.Run(call, func(t *testing.T) {
			store := &panickingMetadata{Store: memory.New(), call: call}
			cur := policytest.Current(t, store)
			store.armed.Store(true)
			func() {
				defer func() {
					if recover() == nil {
						t.Error("store panic was not propagated")
					}
				}()
				if call == "list" {
					_ = cur.Refresh(t.Context())
				} else {
					_, _ = cur.RefreshOne(t.Context(), "APP_KEY")
				}
			}()
			if flights, observations := policy.ObservationCounts(cur); flights != 0 || observations != 0 {
				t.Fatalf("panic retained %d flights and %d observations", flights, observations)
			}
			if _, err := cur.RefreshOne(t.Context(), "APP_KEY"); err != nil {
				t.Fatal(err)
			}
		})
	}
	for _, ended := range []bool{false, true} {
		t.Run("failed-"+strconv.FormatBool(ended), func(t *testing.T) {
			local := memory.New()
			store := secretstoretest.Failing{Store: local, DescribeErr: errors.New("metadata failed")}
			cur := policytest.Current(t, store)
			ctx, cancel := context.WithCancel(t.Context())
			if ended {
				cancel()
			}
			_, err := cur.RefreshOne(ctx, "APP_KEY")
			cancel()
			if err == nil {
				t.Fatal("failed reread returned nil")
			}
			if flights, observations := policy.ObservationCounts(cur); flights != 0 || observations != 0 {
				t.Fatalf("failed reread retained %d flights and %d observations", flights, observations)
			}
		})
	}
}

func TestPublishedSnapshotsRemainImmutableAcrossRereadsAndRefusals(t *testing.T) {
	store := memory.New(typeSecret("APP_KEY", policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
	cur := policytest.Current(t, store)
	before := cur.Get()
	secret, version := before.Secrets["APP_KEY"], before.ValueVersion("APP_KEY")
	cur.RefuseValue(t.Context(), "APP_KEY", version, policy.TypeGoogleLogin, nil)
	refused := cur.Get()
	store.Delete(policytest.ID("APP_KEY"))
	if _, err := cur.RefreshOne(t.Context(), "APP_KEY"); err != nil {
		t.Fatal(err)
	}
	if before.Secrets["APP_KEY"] != secret || before.ValueVersion("APP_KEY") != version || len(before.Refused) != 0 {
		t.Fatal("a later publication mutated the earlier served snapshot")
	}
	if refused.Refused[policytest.ID("APP_KEY")].Reason != policy.ReasonValueMalformed {
		t.Fatal("a later publication mutated the earlier refused snapshot")
	}
}

func TestClockReplacementDoesNotShareARefreshLock(t *testing.T) {
	store := &capturedRead{Store: memory.New()}
	cur := policytest.Current(t, store)
	g := store.hold(t, "list")
	full := make(chan error, 1)
	go func() { full <- cur.Refresh(t.Context()) }()
	<-g.entered
	done := make(chan struct{})
	go func() {
		for i := range 50 {
			now := time.Unix(int64(i), 0)
			policy.SetNow(cur, func() time.Time { return now })
			cur.PendingValue(cur.Get(), "APP_KEY")
		}
		close(done)
	}()
	testwait.Receive(t, "clock replacement while List is blocked", done)
	g.open()
	if err := <-full; err != nil {
		t.Fatal(err)
	}
}

func TestCompletedFullOutcomesPublishAfterTickerCancellation(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		local := memory.New(
			typeSecret("FIRST_KEY", policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			typeSecret("SECOND_KEY", policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
		)
		store := &abandonedRead{Store: local}
		registry := metrics.New()
		loader := policytest.Loader(store)
		loader.StoreReads = policy.NewStoreReads(registry)
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		cur, err := policy.NewCurrent(ctx, loader, time.Hour)
		if err != nil {
			t.Fatal(err)
		}
		policytest.WaitEffects(t, cur)
		local.Put(typeSecret("FIRST_KEY", policy.TypeGoogleLogin, undecodable))
		local.Put(typeSecret("SECOND_KEY", policy.TypeGoogleLogin, undecodable))
		store.hold(1)
		done := make(chan error, 1)
		go func() { done <- cur.Refresh(ctx) }()
		synctest.Wait()
		cancel()
		if err := <-done; err != nil {
			t.Fatal(err)
		}
		policytest.WaitEffects(t, cur)
		refusedAs(t, cur.Get(), "FIRST_KEY", policy.ReasonValueMalformed)
		if _, served := cur.Get().Secrets["SECOND_KEY"]; !served {
			t.Fatal("interrupted outcome was recorded")
		}
		if n := valueReads(t, registry); n != 4 {
			t.Fatalf("completed refresh read %d values; want 4", n)
		}
		store.release()
		refresh(t, cur)
		refusedAs(t, cur.Get(), "SECOND_KEY", policy.ReasonValueMalformed)
		if n := valueReads(t, registry); n != 5 {
			t.Fatalf("next refresh read %d values; want 5", n)
		}
	})
}

// listingLag makes the same real captured store exercise both lagged and immediately
// consistent listings, without changing when either metadata result is fetched.
type listingLag struct {
	secretstore.Store
	lag time.Duration
}

func (s listingLag) ListLag() time.Duration { return s.lag }

func reverseListingOverlap(t *testing.T, confirming bool) {
	t.Helper()
	for _, lag := range []time.Duration{listLag, 0} {
		mode := "lagging"
		if lag == 0 {
			mode = "zero_lag_after_describe_returned"
		}
		for _, rereadFirst := range []bool{false, true} {
			for _, result := range []string{"served", "absent", "refused"} {
				t.Run(fmt.Sprintf("%s/reread_first_%t/%s", mode, rereadFirst, result), func(t *testing.T) {
					listed := policytest.Secret("APP_KEY", typeOwner, policy.TierAgent, "v")
					store := &capturedRead{Store: memory.New(listed)}
					readAnswer := func() {
						switch result {
						case "absent":
							store.Delete(policytest.ID("APP_KEY"))
						case "refused":
							store.Put(policytest.Secret("APP_KEY", typeOwner, "invalid", "v"))
						default:
							store.Put(policytest.Secret("APP_KEY", typeOwner, policy.TierHuman, "v"))
						}
					}
					if confirming {
						readAnswer()
					}
					cur := policytest.Current(t, listingLag{Store: store, lag: lag})
					readAnswer()
					readAt := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
					var nanos, clockCalls atomic.Int64
					nanos.Store(readAt.UnixNano())
					returned := &readGate{entered: make(chan struct{}), release: make(chan struct{})}
					t.Cleanup(returned.open)
					responseClock := int64(2)
					if result == "absent" {
						responseClock = 1
					} // LoadOne returns ErrNotFound before reading its clock.
					policy.SetNow(cur, func() time.Time {
						at := time.Unix(0, nanos.Load())
						// Hold reread's completed-observation clock after LoadOne has returned.
						// An absent result skips LoadOne's own clock; other results read it first.
						if lag == 0 && clockCalls.Add(1) == responseClock {
							close(returned.entered)
							<-returned.release
						}
						return at
					})
					describe := store.hold(t, "describe")
					type answer struct {
						lookup policy.Lookup
						err    error
					}
					reread := make(chan answer, 1)
					go func() {
						lk, err := cur.RefreshOne(t.Context(), "APP_KEY")
						reread <- answer{lk, err}
					}()
					testwait.Receive(t, "the earlier reread's captured Describe", describe.entered)
					if lag == 0 {
						describe.open()
						testwait.Receive(t, "LoadOne to return before the zero-lag listing starts", returned.entered)
					}
					store.Put(listed)
					nanos.Store(readAt.Add(time.Second).UnixNano())
					list := store.hold(t, "list")
					full := make(chan error, 1)
					go func() { full <- cur.Refresh(t.Context()) }()
					testwait.Receive(t, "the later full listing's captured old answer", list.entered)
					// Under lag, Describe is still in flight when the full starts. Under zero
					// lag its result has already returned, but has not yet attempted publication.
					releaseReread := describe.open
					if lag == 0 {
						releaseReread = returned.open
					}
					var got answer
					var fullErr error
					if rereadFirst {
						releaseReread()
						got = testwait.Receive(t, "the earlier reread to publish during List", reread)
						list.open()
						fullErr = testwait.Receive(t, "the later listing to finish last", full)
					} else {
						list.open()
						fullErr = testwait.Receive(t, "the later listing to publish first", full)
						releaseReread()
						got = testwait.Receive(t, "the earlier reread to finish last", reread)
					}
					if got.err != nil || fullErr != nil {
						t.Fatalf("reread: %v; full: %v", got.err, fullErr)
					}
					wantListedLookup := lag == 0 && !rereadFirst
					if wantListedLookup {
						if !got.lookup.Served || got.lookup.Secret.Tier != policy.TierAgent {
							t.Errorf("obsolete zero-lag reread answered %+v; want the later listing", got.lookup)
						}
					} else {
						switch result {
						case "served":
							if !got.lookup.Served || got.lookup.Secret.Tier != policy.TierHuman {
								t.Errorf("reread lost its served answer: %+v", got.lookup)
							}
						case "absent":
							if got.lookup.Served || got.lookup.Reason != policy.ReasonAbsent {
								t.Errorf("reread lost its absent answer: %+v", got.lookup)
							}
						case "refused":
							if got.lookup.Served || got.lookup.Reason != policy.ReasonTierTagMalformed {
								t.Errorf("reread lost its refusal: %+v", got.lookup)
							}
						}
					}
					live := cur.Get()
					if lag == 0 {
						if live.Secrets["APP_KEY"].Tier != policy.TierAgent || len(live.Refused) != 0 {
							t.Errorf("a zero-lag listing started after Describe returned must win: %+v", live)
						}
					} else {
						switch result {
						case "served":
							if live.Secrets["APP_KEY"].Tier != policy.TierHuman {
								t.Error("lagging listing undid the earlier registered reread's served answer")
							}
						case "absent":
							if _, served := live.Secrets["APP_KEY"]; served || len(live.Refused) != 0 {
								t.Error("lagging listing restored the secret the earlier registered reread deleted")
							}
						case "refused":
							if live.Refused[policytest.ID("APP_KEY")].Reason != policy.ReasonTierTagMalformed {
								t.Error("lagging listing undid the earlier registered reread's refusal")
							}
						}
					}
					if confirming && rereadFirst {
						before := store.Calls("describe")
						refresh(t, cur)
						if got := store.Calls("describe") - before; got != 0 {
							t.Errorf("a confirming reread added %d future describes", got)
						}
					}
					if !confirming && lag > 0 {
						readAnswer()
						before := store.Calls("describe")
						refresh(t, cur)
						if got := store.Calls("describe") - before; got != 1 {
							t.Errorf("changed observation retained %d future describes; want one", got)
						}
					}
					if flights, observations := policy.ObservationCounts(cur); flights != 0 || observations != 0 {
						t.Errorf("completed overlaps retained %d flights and %d observations", flights, observations)
					}
				})
			}
		}
	}
}

func TestARereadRegisteredBeforeAListingHonorsObservationAge(t *testing.T) {
	reverseListingOverlap(t, false)
}

func TestAConfirmingRereadRegisteredBeforeAListingProtectsItsAnswer(t *testing.T) {
	reverseListingOverlap(t, true)
}
