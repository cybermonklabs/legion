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
	loader := policytest.Loader(policytest.Stale(t, store)) // the listing predates everything below
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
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
// listing until policytest.ListLag has passed since it, and after that the listing wins again.
func TestRecentNamesExpireAfterListLag(t *testing.T) {
	store := memory.New()
	loader := policytest.Loader(policytest.Stale(t, store)) // never lists NEW_KEY
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	reread := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	now := reread
	policy.SetNow(cur, func() time.Time { return now })
	store.Put(policytest.Secret("NEW_KEY", "ada@example.com", policy.TierAgent, "v1"))
	if lk, _ := cur.RefreshOne(context.Background(), "NEW_KEY"); !lk.Served {
		t.Fatal("reread must serve NEW_KEY")
	}

	now = reread.Add(policytest.ListLag - time.Second)
	if err := cur.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := cur.Get().Secrets["NEW_KEY"]; !ok {
		t.Fatal("a full reload inside ListLag of the reread dropped NEW_KEY")
	}

	now = reread.Add(policytest.ListLag + time.Second)
	if err := cur.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := cur.Get().Secrets["NEW_KEY"]; ok {
		t.Fatal("a full reload ListLag after the reread still kept NEW_KEY over the listing")
	}
}

// TestAnchorsLastTheStoresOwnLag pins that the window is the store's: on a store whose metadata
// may lag a write for hours, a reread that stopped serving a secret still holds past AWS's five
// minutes against a listing that has not caught up, so a stale listing cannot reinstate it.
func TestAnchorsLastTheStoresOwnLag(t *testing.T) {
	store := memory.New(policytest.Secret("OLD_KEY", "ada@example.com", policy.TierAgent, "v1"))
	lagging := policytest.Stale(t, store) // still lists OLD_KEY as agent tier
	lagging.Lag = 6 * time.Hour           // the driver's chosen six-hour anchor window
	loader := policytest.Loader(lagging)
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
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
// listing was fetched: a reload whose lagging listing was read inside ListLag of a reread, but
// whose Load returns after it ran out, still rereads that name rather than trusting the listing.
func TestARefreshStraddlingListLagStillRereadsTheName(t *testing.T) {
	store := memory.New(policytest.Secret("OLD_KEY", "ada@example.com", policy.TierAgent, "v1"))
	lister := policytest.Stale(t, store) // lists OLD_KEY and never NEW_KEY
	loader := policytest.Loader(lister)
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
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

	// The listing is fetched inside ListLag of the rereads, and Load returns after it ran out.
	now = reread.Add(policytest.ListLag - time.Second)
	lister.Fetched = func() { now = reread.Add(policytest.ListLag + time.Second) }
	if err := cur.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	set := cur.Get()
	if _, ok := set.Secrets["NEW_KEY"]; !ok {
		t.Fatal("a reload whose listing predates ListLag's end dropped NEW_KEY")
	}
	if _, ok := set.Secrets["OLD_KEY"]; ok {
		t.Fatal("a reload whose listing predates ListLag's end resurrected deleted OLD_KEY")
	}
}

// TestAReloadThatCatchesAChangeKeepsItForListLag pins that a reload which, rereading a recent
// name, finds an answer the live policy did not hold re-anchors that name: a secret deleted after
// a reread changed its answer, with no reread of its own, is dropped by the next reload's
// re-describe, and a reload ListLag after the reread, from a listing that still predates the
// delete, keeps it out rather than serving it again.
func TestAReloadThatCatchesAChangeKeepsItForListLag(t *testing.T) {
	store := memory.New(policytest.Secret("OLD_KEY", "ada@example.com", policy.TierAgent, "v1"))
	lister := policytest.Stale(t, store) // lists OLD_KEY, agent tier, throughout
	loader := policytest.Loader(lister)
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	reread := time.Date(2026, 10, 4, 12, 0, 0, 0, time.UTC)
	now := reread
	policy.SetNow(cur, func() time.Time { return now })
	store.Put(policytest.Secret("OLD_KEY", "ada@example.com", policy.TierHuman, "v1"))
	if lk, _ := cur.RefreshOne(context.Background(), "OLD_KEY"); lk.Secret.Tier != policy.TierHuman {
		t.Fatalf("reread = %+v; want OLD_KEY served at human tier", lk)
	}

	// Deleted (from the console, say) while the next reload lists: its listing still shows OLD_KEY,
	// and its own re-describe finds it gone.
	now = reread.Add(policytest.ListLag / 2)
	lister.Fetched = func() { store.Delete(policytest.ID("OLD_KEY")) }
	if err := cur.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := cur.Get().Secrets["OLD_KEY"]; ok {
		t.Fatal("the reload whose own re-describe found OLD_KEY deleted still served it")
	}

	lister.Fetched = nil
	now = reread.Add(policytest.ListLag + time.Second)
	if err := cur.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, ok := cur.Get().Secrets["OLD_KEY"]; ok {
		t.Fatal("a reload ListLag after the reread, but not after the reload that found OLD_KEY deleted, served it again from a lagging listing")
	}
}

// TestARereadOfANameThatExistsNowhereCostsNoReload pins that a reread finding absent a name the
// live policy did not serve is not kept for the next reload: anyone may ask for a reread, so
// otherwise every name a caller invents would cost each reload in the next ListLag one more
// DescribeSecret under the writer lock. TestRefreshKeepsWhatARecentRereadSettled pins the other
// side: a served name a reread finds gone is still kept, so a lagging listing cannot bring it back.
func TestARereadOfANameThatExistsNowhereCostsNoReload(t *testing.T) {
	store := memory.New(policytest.Secret("OLD_KEY", "ada@example.com", policy.TierAgent, "v1"))
	count := &secretstoretest.Counting{Store: store}
	loader := policytest.Loader(count)
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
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

// heldCurrent loads an empty namespace's policy and starts a reload whose listing waits until the
// test ends, returning once that reload holds the writer lock: a reload stuck on a slow Secrets
// Manager.
func heldCurrent(t *testing.T) *policy.Current {
	t.Helper()
	store := memory.New()
	lister := policytest.Stale(t, store)
	loader := policytest.Loader(lister)
	cur, err := policy.NewCurrent(t.Context(), loader, time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	listing, release := make(chan struct{}), make(chan struct{})
	lister.Fetched = func() { close(listing); <-release }
	refreshed := make(chan error, 1)
	go func() { refreshed <- cur.Refresh(context.Background()) }()
	<-listing
	t.Cleanup(func() { close(release); <-refreshed })
	return cur
}

// reread runs RefreshOne(ctx, name) on a goroutine of its own and answers its error, so a
// RefreshOne that waits on the writer lock a reload holds fails the test naming that wait rather
// than returning an answer the caller reads as prompt.
func reread(t *testing.T, cur *policy.Current, ctx context.Context, name string) error {
	t.Helper()
	done := make(chan error, 1)
	go func() {
		_, err := cur.RefreshOne(ctx, name)
		done <- err
	}()
	return testwait.Receive(t, "RefreshOne("+name+") to answer rather than wait on the writer lock a reload holds", done)
}

// TestARereadOfANameNoSecretCanCarryWaitsOnNoReload pins that RefreshOne refuses such a name
// before it takes the writer lock: free text, or a name past Secrets Manager's name limit, is
// answered ErrNameInvalid at once while a reload holds the lock.
func TestARereadOfANameNoSecretCanCarryWaitsOnNoReload(t *testing.T) {
	cur := heldCurrent(t)
	for _, name := range []string{"not a secret name", "A" + strings.Repeat("B", 512-len(policytest.Prefix))} {
		if err := reread(t, cur, context.Background(), name); !errors.Is(err, policy.ErrNameInvalid) {
			t.Fatalf("RefreshOne(%.20s...) = %v, want ErrNameInvalid", name, err)
		}
	}
}

// TestARereadWaitsForTheWriterLockOnlyWhileItsCallerDoes pins that RefreshOne's wait for the lock
// a reload holds ends with its caller's context: one already done returns its error without
// waiting, and one whose deadline passes while it waits returns then.
func TestARereadWaitsForTheWriterLockOnlyWhileItsCallerDoes(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cur := heldCurrent(t)
		// A context already done is answered by lock's own first check, before it waits at
		// all, so this call returns on this goroutine: one that waited would leave every
		// goroutine of the bubble blocked, which synctest reports as the deadlock it is.
		done, cancel := context.WithCancel(context.Background())
		cancel()
		if _, err := cur.RefreshOne(done, "NEW_KEY"); !errors.Is(err, context.Canceled) {
			t.Fatalf("RefreshOne with its context done = %v, want context.Canceled", err)
		}

		expiring, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		answered := make(chan error, 1)
		go func() {
			_, err := cur.RefreshOne(expiring, "NEW_KEY")
			answered <- err
		}()
		// Waiting on the writer lock the held reload owns: synctest.Wait returns once every
		// other goroutine of the bubble is durably blocked, so the deadline below passes
		// while this call waits, which is the path this half is about rather than lock's
		// check of a context already done.
		synctest.Wait()
		time.Sleep(time.Minute)
		if err := <-answered; !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("RefreshOne whose deadline passed while it waited = %v, want context.DeadlineExceeded", err)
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

func (s *abandonedRead) Read(ctx context.Context, source string, _ secretstore.ReadOptions) (secretstore.Value, error) {
	s.mu.Lock()
	held := s.holding && s.pass == 0
	if s.holding && s.pass > 0 {
		s.pass--
	}
	s.mu.Unlock()
	if held {
		<-ctx.Done()
		return secretstore.Value{}, ctx.Err()
	}
	return s.Store.Read(ctx, source, secretstore.ReadOptions{})
}

// TestAReloadWhoseContextEndsDuringItsValueReadsRecordsTheReadsItFinished: a reload whose context
// ends while it reads values - the background reload's interval passing, or the broker shutting
// down - records the reads it finished before then, waiting for the writer lock however that
// context ends, since no caller waits on a reload: here a value the decoder refuses, with its one
// RefusedMessage line. The read the context cut short records nothing, and the next load reads
// that version alone again, since the version the reload finished reading is decoded. It runs in
// a synctest bubble, whose clock moves only once every goroutine of it is blocked, so the reload's
// deadline passes while its second read waits for it and never during its first.
//
// The named revert: record nothing once the reload's context has ended (answer at the first read
// ctx cut short, or wait for the writer lock on ctx); FIRST_KEY is then still served after the
// reload and this test fails.
func TestAReloadWhoseContextEndsDuringItsValueReadsRecordsTheReadsItFinished(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		local := memory.New(
			typeSecret("FIRST_KEY", policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
			typeSecret("SECOND_KEY", policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)),
		)
		store := &abandonedRead{Store: local}
		cur, registry, logged := bootThrough(t, store)
		gained := logChecker(logged)
		if got := gained(); got != noProfilesLine {
			t.Fatalf("the first load logged:\n%s", got)
		}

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
// version's value read - while the read is out, or while it waits for the writer lock a reload
// stuck on its listing holds - has merged what it read and has not finished. It answers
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
			gained := logChecker(logged)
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

	t.Run("while it waits for the writer lock", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			local := memory.New(typeSecret("APP_KEY", policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin)))
			store := &lockedOutRead{Store: local}
			cur, registry, logged := bootThrough(t, store)
			gained := logChecker(logged)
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

			// A reload whose listing hangs takes the writer lock while the reread's value read
			// is out.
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

			// The reread's value read answers and it waits for the writer lock the reload holds:
			// synctest.Wait returns once every other goroutine of the bubble is durably blocked,
			// so the deadline passes while it waits there, and the second Wait lets it answer.
			close(readRelease)
			synctest.Wait()
			time.Sleep(deadline)
			synctest.Wait()
			select {
			case <-rereadDone:
			default:
				t.Fatalf("RefreshOne(APP_KEY) with a %s deadline still waits on the writer lock a reload holds once that deadline has passed", deadline)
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
// answering fails once its interval has passed, logging LoadFailedMessage, rather than holding the
// writer lock every reread waits on for as long as the process lives. It runs in a synctest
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
		// On this goroutine: a RefreshOne still waiting on the writer lock the hung reload
		// held would leave every goroutine of the bubble blocked, which synctest reports.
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
		if _, err := policy.NewCurrent(ctx, loader, time.Minute); err != nil {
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
		loader := policy.Loader{Store: store, Configuration: policy.Configuration{Prefix: policytest.Prefix}}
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

		gained, version := logChecker(logged), cur.Get().Version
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
		loader := policy.Loader{Store: store, Configuration: policy.Configuration{Prefix: policytest.Prefix}, StoreReads: policy.NewStoreReads(registry)}
		logged := policytest.CaptureLog(t)
		if _, err := policy.NewCurrent(t.Context(), loader, time.Minute); err != nil {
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
	gained := logChecker(logged)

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
