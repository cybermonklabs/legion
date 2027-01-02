package policy_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	awsstore "github.com/sjawhar/envoy/internal/cipher/secretstore/aws"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/aws/awstest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
)

type revisionRig struct {
	t       *testing.T
	st      *store.Store
	clock   *clocktest.Fake
	secrets *memory.Store
	loader  policy.Loader
}

func newRevisionRig(t *testing.T) *revisionRig {
	t.Helper()
	st := storetest.Open(t)
	clk := clocktest.New(time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC))
	secrets := memory.New(policytest.Secret("KEY", "ada@example.com", policy.TierAgent, "value"), policytest.Secret("OTHER", "ada@example.com", policy.TierAgent, "other"))
	loader := policytest.Loader(secrets)
	loader.Revisions, loader.Configuration = st, policy.Configuration{StoreProvider: memory.Name, Prefix: policytest.Prefix, SourcePrefix: "memory:" + policytest.Prefix}
	return &revisionRig{t: t, st: st, clock: clk, secrets: secrets, loader: loader}
}

func (r *revisionRig) start(loader policy.Loader) (*policy.Current, error) {
	return policy.NewCurrentOn(r.t.Context(), loader, 24*time.Hour, r.clock)
}
func (r *revisionRig) current() *policy.Current {
	r.t.Helper()
	c, err := r.start(r.loader)
	if err != nil {
		r.t.Fatal(err)
	}
	return c
}
func (r *revisionRig) head() policyrev.Head {
	r.t.Helper()
	h, err := store.ReadPolicyHead(r.t.Context(), r.st.Pool)
	if err != nil {
		r.t.Fatal(err)
	}
	return h
}
func (r *revisionRig) counts() (int, int) {
	r.t.Helper()
	var revisions, rows int
	if err := r.st.Pool.QueryRow(r.t.Context(), `select (select count(*) from policy_revisions), (select count(*) from audit where kind='policy.changed')`).Scan(&revisions, &rows); err != nil {
		r.t.Fatal(err)
	}
	return revisions, rows
}
func (r *revisionRig) retag(name, key, value string) {
	r.t.Helper()
	s, ok := r.secrets.Get(policytest.ID(name))
	if !ok {
		r.t.Fatal(name)
	}
	s.Tags[key] = value
	r.secrets.Put(s)
}
func generation(t *testing.T, n int64, entries string) policy.Profiles {
	return policytest.Profiles(t, fmt.Sprintf(`{"generation":%d,"profiles":[%s],"kinds":%s}`, n, entries, policytest.Kinds))
}
func mustRefresh(t *testing.T, c *policy.Current) {
	t.Helper()
	if err := c.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
}
func mustReread(t *testing.T, c *policy.Current, name string) {
	t.Helper()
	if _, err := c.RefreshOne(t.Context(), name); err != nil {
		t.Fatal(err)
	}
}
func requireCounts(t *testing.T, r *revisionRig, revisions, rows int) {
	t.Helper()
	a, b := r.counts()
	if a != revisions || b != rows {
		t.Fatalf("revisions/changes = %d/%d, want %d/%d", a, b, revisions, rows)
	}
}

func listings(t *testing.T, s secretstore.Store) []secretstore.Listing {
	t.Helper()
	ls, err := s.List(t.Context(), policytest.Prefix, secretstore.ReadOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return ls
}

type fieldChange struct {
	Old any `json:"old"`
	New any `json:"new"`
}

// changeRows reads every policy.changed row, grouped by the served name it records, in order.
func changeRows(t *testing.T, r *revisionRig) map[string][]map[string]fieldChange {
	t.Helper()
	rows, err := r.st.Pool.Query(t.Context(), `select detail from audit where kind='policy.changed' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	byName := map[string][]map[string]fieldChange{}
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatal(err)
		}
		var detail struct {
			Name    string                 `json:"name"`
			Changes map[string]fieldChange `json:"changes"`
		}
		if err := json.Unmarshal(raw, &detail); err != nil {
			t.Fatal(err)
		}
		byName[detail.Name] = append(byName[detail.Name], detail.Changes)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return byName
}

func TestALoadThatFindsNoChangeWritesNoRow(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	c := r.current()
	requireCounts(t, r, 1, 0)
	if c.Get().Head.Revision != r.head().Revision || c.Get().Head.Revision == 0 {
		t.Fatal("published an uncommitted set")
	}
	r.clock.Advance(time.Minute)
	mustRefresh(t, c)
	requireCounts(t, r, 1, 0)
	if !r.head().ValidatedAt.Equal(r.clock.Now()) {
		t.Fatal("unchanged full load did not validate")
	}
}

// If this test fails because it is brittle, delete it.
func TestEachOfTheFiveFieldsIsRecorded(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"owner", "tier", "requesters", "max-grant", "judge", "profile_tier", "profile_requesters", "profile_max-grant", "added", "removed", "newly_refused", "scopes_only", "generation_only", "configuration_only"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			if row == "scopes_only" {
				r.secrets.Put(policytest.TypeSecret("KEY", "ada@example.com", policy.TierAgent, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount)))
			}
			c := r.current()
			wantRows := 1
			switch row {
			case "owner":
				r.retag("KEY", policy.TagOwner, "bob@example.com")
			case "tier":
				r.retag("KEY", policy.TagTier, policy.TierHuman)
			case "requesters":
				r.retag("KEY", policy.TagRequesters, "ada@example.com")
			case "max-grant":
				r.retag("KEY", policy.TagMaxGrant, "1h")
			case "judge":
				r.retag("KEY", policy.TagJudge, "60")
			case "added":
				r.secrets.Put(policytest.Secret("ADDED", "ada@example.com", policy.TierAgent, "v"))
			case "removed":
				r.secrets.Delete(policytest.ID("KEY"))
			case "newly_refused":
				r.retag("KEY", policy.TagTier, "invalid")
			case "scopes_only":
				r.retag("KEY", policy.TagScopes, "devstorage.read_only")
				wantRows = 0
			case "generation_only", "configuration_only":
				r.loader.Profiles = generation(t, 1, "")
				if row == "configuration_only" {
					r.loader.Configuration.SignInOff = true
				}
				c = policytest.Bound(t, r.loader, r.st, r.clock)
				wantRows = 0
			default:
				field := strings.TrimPrefix(row, "profile_")
				value := map[string]string{"tier": "human", "requesters": "ada@example.com", "max-grant": "1h"}[field]
				entry := fmt.Sprintf(`{"name":"KEY","source":"KEY","proxy":"example","%s":"%s"}`, field, value)
				if field == "max-grant" {
					entry = fmt.Sprintf(`{"name":"KEY","source":"KEY","proxy":"example","maxGrant":"%s"}`, value)
				}
				if field == "requesters" {
					entry = `{"name":"KEY","source":"KEY","proxy":"example","requesters":["ada@example.com"]}`
				}
				r.loader.Profiles = generation(t, 1, entry)
				c = policytest.Bound(t, r.loader, r.st, r.clock)
			}
			mustRefresh(t, c)
			requireCounts(t, r, 2, wantRows)
			if wantRows == 0 {
				return
			}
			name := "KEY"
			if row == "added" {
				name = "ADDED"
			}
			rows := changeRows(t, r)
			if len(rows[name]) != 1 {
				t.Fatalf("%s change rows = %v, want one", name, rows)
			}
			changes := rows[name][0]
			absent := row == "added" || row == "removed" || row == "newly_refused"
			want := []string{strings.TrimPrefix(row, "profile_")}
			if absent {
				want = []string{"judge", "max-grant", "owner", "requesters", "tier"}
			}
			if got := slices.Sorted(maps.Keys(changes)); !slices.Equal(got, want) {
				t.Fatalf("changed fields = %v, want %v", got, want)
			}
			for field, change := range changes {
				switch {
				case row == "added" && (change.Old != nil || change.New == nil),
					(row == "removed" || row == "newly_refused") && (change.Old == nil || change.New != nil),
					!absent && (change.Old == nil || change.New == nil || change.Old == change.New):
					t.Fatalf("%s change = %+v; the absent side must be null and only the absent side", field, change)
				}
			}
		})
	}
}

func TestOneNameWithSeveralChangedFieldsWritesOneRow(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	c := r.current()
	r.retag("KEY", policy.TagOwner, "bob@example.com")
	r.retag("KEY", policy.TagTier, policy.TierHuman)
	r.retag("KEY", policy.TagMaxGrant, "1h")
	r.retag("OTHER", policy.TagRequesters, "ada@example.com")
	mustRefresh(t, c)
	rows := changeRows(t, r)
	if len(rows) != 2 || len(rows["KEY"]) != 1 || len(rows["OTHER"]) != 1 {
		t.Fatalf("change rows: KEY %d, OTHER %d, names %d; want exactly one row for each of the two names", len(rows["KEY"]), len(rows["OTHER"]), len(rows))
	}
	want := map[string]fieldChange{"owner": {"ada@example.com", "bob@example.com"}, "tier": {policy.TierAgent, policy.TierHuman}, "max-grant": {"0s", "1h0m0s"}}
	if !maps.Equal(rows["KEY"][0], want) {
		t.Fatalf("KEY's row = %+v, want all three old and new values %+v", rows["KEY"][0], want)
	}
	if other := rows["OTHER"][0]; !maps.Equal(other, map[string]fieldChange{"requesters": {"", "ada@example.com"}}) {
		t.Fatalf("OTHER's row = %+v", other)
	}
	requireCounts(t, r, 2, 2)
}

func TestTwoPodsThatLoadOneChangeWriteOneRevisionAndOneRowPerSecret(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"full_load", "reread_fanout"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			view := &policytest.StaleStore{Store: r.secrets}
			loader := r.loader
			loader.Store = view
			a, err := r.start(loader)
			if err != nil {
				t.Fatal(err)
			}
			b := r.current()
			r.retag("KEY", policy.TagOwner, "bob@example.com")
			r.retag("KEY", policy.TagMaxGrant, "1h")
			if mode == "reread_fanout" {
				mustReread(t, a, "KEY")
				before := r.secrets.Calls("list")
				mustReread(t, b, "KEY")
				if r.secrets.Calls("list") != before {
					t.Fatal("equal notification listed the store")
				}
			} else {
				entered, release := make(chan struct{}), make(chan struct{})
				view.FirstList = func() { close(entered); <-release }
				done := make(chan error, 1)
				go func() { done <- a.Refresh(t.Context()) }()
				testwait.Receive(t, "A's overlapping changed listing", entered)
				mustRefresh(t, b)
				close(release)
				if err := testwait.Receive(t, "A's refused same-change commit", done); !errors.Is(err, policyrev.ErrHeadMoved) {
					t.Fatalf("overlapping load = %v", err)
				}
				mustRefresh(t, a)
			}
			requireCounts(t, r, 2, 1)
			if a.Get().Head.Revision != b.Get().Head.Revision {
				t.Fatal("replicas did not adopt one head")
			}
			want := map[string]fieldChange{"owner": {"ada@example.com", "bob@example.com"}, "max-grant": {"0s", "1h0m0s"}}
			if rows := changeRows(t, r); len(rows["KEY"]) != 1 || !maps.Equal(rows["KEY"][0], want) {
				t.Fatalf("change rows = %+v, want one KEY row holding %+v", rows, want)
			}
		})
	}
}

// TestALoadCommitsOnlyOverTheHeadItStartedFrom: load A starts from head H and lists, load B then
// commits a change, and A's publication commits no revision and no validation, so the head stays
// B's and A's pod still publishes H. Its next decision finds the head at B: it takes one catch-up
// load and decides under B, where KEY is bob's and human-tier, so ada's ask waits for bob, where
// under H it would have been granted at once.
func TestALoadCommitsOnlyOverTheHeadItStartedFrom(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	r.clock = clocktest.New(time.Now())
	v := &policytest.StaleStore{Store: r.secrets}
	loader := r.loader
	loader.Store = v
	a, err := r.start(loader)
	if err != nil {
		t.Fatal(err)
	}
	b := r.current()
	before := a.Get()
	entered, release := make(chan struct{}), make(chan struct{})
	v.FirstList = func() { close(entered); <-release }
	r.retag("KEY", policy.TagTier, policy.TierHuman)
	answer := make(chan error, 1)
	go func() { answer <- a.Refresh(t.Context()) }()
	testwait.Receive(t, "paused full listing", entered)
	r.retag("KEY", policy.TagOwner, "bob@example.com")
	r.clock.Advance(time.Minute)
	mustRefresh(t, b)
	head := r.head()
	close(release)
	if err := testwait.Receive(t, "conflicting full load", answer); !errors.Is(err, policyrev.ErrHeadMoved) {
		t.Fatalf("conflicting load = %v", err)
	}
	after := r.head()
	if a.Get() != before || after.Revision != head.Revision || !after.ValidatedAt.Equal(head.ValidatedAt) {
		t.Fatal("conflicting completion published or validated")
	}
	requireCounts(t, r, 2, 1)
	m := r.machineOf(a)
	enrollment, key := ciphertest.InsertSession(t, r.st.Pool, "ada@example.com")
	lists := v.ListCount.Load()
	request, err := m.Create(t.Context(), ciphertest.Principal(t, m, enrollment), r.signed(m, key, "KEY"), "")
	if err != nil || request.State != "pending" || request.GrantID != nil {
		t.Fatalf("A's next decision = %+v, %v; want ada's ask pending for bob, as B's revision decides it, not H's grant", request, err)
	}
	if got := v.ListCount.Load() - lists; got != 1 {
		t.Fatalf("A's next decision listed the store %d times; want its one catch-up load", got)
	}
	if got := a.Get().Head.Revision; got != head.Revision {
		t.Fatalf("A publishes revision %d after its catch-up; want B's %d", got, head.Revision)
	}
	r.recorded(m, request)
}

// If this test fails because it is brittle, delete it.
func TestARedescribeReplacesALaggingListingEntry(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	r.retag("KEY", policy.TagRequesters, "ada@example.com")
	old := listings(t, r.secrets)
	c := r.current()
	r.retag("KEY", policy.TagRequesters, "bob@example.com")
	mustRefresh(t, c)
	v := &policytest.StaleStore{Store: r.secrets, Listed: old}
	l := r.loader
	l.Store = v
	follower, err := r.start(l)
	if err != nil {
		t.Fatal(err)
	}
	decision, err := follower.Get().Evaluate("KEY", policy.Requester{Operator: "ada@example.com"})
	if err != nil || decision.Outcome != policy.Deny {
		t.Fatalf("lagging policy granted: %+v %v", decision, err)
	}
	head := r.head()
	if follower.Get().Secrets["KEY"].Requesters != "bob@example.com" || !strings.Contains(string(head.Snapshot), "bob@example.com") || follower.Get().Head.Revision != head.Revision {
		t.Fatal("head or published set kept the old listing")
	}
	requireCounts(t, r, 2, 1)
}

func TestAFailedCommitKeepsTheSetAndTheLoadTime(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	c := r.current()
	before, head := c.Get(), r.head()
	r.retag("KEY", policy.TagTier, policy.TierHuman)
	storetest.RejectRevisions(t, r.st)
	r.clock.Advance(time.Minute)
	if err := c.Refresh(t.Context()); err == nil {
		t.Fatal("failed commit returned success")
	}
	after := r.head()
	if c.Get() != before || after.Revision != head.Revision || !after.ValidatedAt.Equal(head.ValidatedAt) {
		t.Fatal("failed commit changed published set or observation")
	}
	requireCounts(t, r, 1, 0)
}

// startedPod is one replica's NewCurrentOn outcome, received from the goroutine running it.
type startedPod struct {
	current *policy.Current
	err     error
}

// gatedStart begins loader's initial load on a goroutine and holds it inside its first listing
// until release closes; entered closes once the listing is held.
func (r *revisionRig) gatedStart(loader policy.Loader, listed []secretstore.Listing, described map[string]secretstore.Listing) (entered, release chan struct{}, done chan startedPod) {
	entered, release, done = make(chan struct{}), make(chan struct{}), make(chan startedPod, 1)
	loader.Store = &policytest.StaleStore{Store: r.secrets, Listed: listed, Described: described, FirstList: func() { close(entered); <-release }}
	go func() {
		c, err := r.start(loader)
		done <- startedPod{c, err}
	}()
	return entered, release, done
}

// TestProfileGenerationsCannotMoveBackwards: processes of generation 1 and generation 2 load over a
// database with no head. The one that commits first takes the head. Where that is generation 1,
// generation 2's start is refused (policyrev.ErrActivationRequired) and leaves the head there until
// an activation raises it; where it is generation 2, generation 1's start is a configuration
// conflict. Once the head is of generation 2, no later start of generation 1 moves it.
// If this test fails because it is brittle, delete it.
func TestProfileGenerationsCannotMoveBackwards(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"lower_commits_first", "higher_commits_first"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			low, high := r.loader, r.loader
			low.Profiles = generation(t, 1, "")
			high.Profiles = generation(t, 2, "")
			lowEntered, lowRelease, lowDone := r.gatedStart(low, nil, nil)
			highEntered, highRelease, highDone := r.gatedStart(high, nil, nil)
			testwait.Receive(t, "the generation-1 listing", lowEntered)
			testwait.Receive(t, "the generation-2 listing", highEntered)
			var second *policy.Current
			if row == "lower_commits_first" {
				close(lowRelease)
				if pod := testwait.Receive(t, "generation 1's start", lowDone); pod.err != nil {
					t.Fatal(pod.err)
				}
				close(highRelease)
				if pod := testwait.Receive(t, "generation 2's start", highDone); !errors.Is(pod.err, policyrev.ErrActivationRequired) {
					t.Fatalf("generation 2's start over generation 1 = %v; want %v", pod.err, policyrev.ErrActivationRequired)
				}
				if head := r.head(); head.ProfileGeneration != 1 {
					t.Fatalf("generation 2's start left the head at generation %d; want 1 until an activation", head.ProfileGeneration)
				}
				second = policytest.Bound(t, high, r.st, r.clock)
			} else {
				close(highRelease)
				pod := testwait.Receive(t, "generation 2's start", highDone)
				if pod.err != nil {
					t.Fatal(pod.err)
				}
				second = pod.current
				close(lowRelease)
				if pod := testwait.Receive(t, "generation 1's start", lowDone); !errors.Is(pod.err, policyrev.ErrConfiguration) {
					t.Fatalf("generation 1 after generation 2 = %v, want a configuration conflict", pod.err)
				}
			}
			head := r.head()
			if head.ProfileGeneration != 2 || second.Get().Head.Revision != head.Revision {
				t.Fatalf("the head is generation %d revision %d and generation 2's process is at revision %d; want generation 2 at the head", head.ProfileGeneration, head.Revision, second.Get().Head.Revision)
			}
			if _, err := r.start(low); !errors.Is(err, policyrev.ErrConfiguration) {
				t.Fatalf("a later load at the lower generation = %v", err)
			}
			if r.head().Revision != head.Revision {
				t.Fatal("the lower generation wrote a revision")
			}
		})
	}
}
func TestOneGenerationCannotNameDifferentFiles(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	r.loader.Profiles = generation(t, 1, "")
	r.current()
	other := r.loader
	other.Profiles = policytest.Profiles(t, `{"generation":1, "profiles":[]}`)
	if _, err := r.start(other); !errors.Is(err, policyrev.ErrConfiguration) {
		t.Fatalf("different bytes started: %v", err)
	}
	requireCounts(t, r, 1, 0)
}
func TestRollbackUsesAHigherProfileGeneration(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	for _, n := range []int64{1, 2, 3} {
		l := r.loader
		entry := ""
		if n == 2 {
			entry = `{"name":"KEY","source":"KEY","proxy":"example","tier":"human"}`
		}
		l.Profiles = generation(t, n, entry)
		c := policytest.Bound(t, l, r.st, r.clock)
		want := policy.TierAgent
		if n == 2 {
			want = policy.TierHuman
		}
		if c.Get().Secrets["KEY"].Tier != want {
			t.Fatal("rollback policy not applied")
		}
	}
	requireCounts(t, r, 3, 2)
}

func TestConcurrentInitialLoadsEstablishOneHead(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	aEntered, aRelease, aDone := r.gatedStart(r.loader, nil, nil)
	bEntered, bRelease, bDone := r.gatedStart(r.loader, nil, nil)
	testwait.Receive(t, "first initial listing", aEntered)
	testwait.Receive(t, "second initial listing", bEntered)
	close(aRelease)
	close(bRelease)
	var pods []*policy.Current
	for _, done := range []chan startedPod{aDone, bDone} {
		pod := testwait.Receive(t, "initial load", done)
		if pod.err != nil {
			t.Fatal(pod.err)
		}
		pods = append(pods, pod.current)
	}
	requireCounts(t, r, 1, 0)
	head := r.head()
	for i, c := range pods {
		if published := c.Get().Head; published.Revision != head.Revision || published.SnapshotDigest != head.SnapshotDigest {
			t.Fatalf("pod %d published revision %d %s, want the one head %d %s", i, published.Revision, published.SnapshotDigest, head.Revision, head.SnapshotDigest)
		}
	}
}

func TestAFirstLoadWhoseStartHeadMovedLoadsAgain(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"adopts_head", "conflict", "three_moved_heads", "store_failure"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			if row == "store_failure" {
				r.secrets.FailNext("list", errors.New("fixture list failed"))
				if _, err := r.start(r.loader); err == nil {
					t.Fatal("store failure started")
				}
				return
			}
			var peer *policy.Current
			var calls atomic.Int64
			v := &policytest.StaleStore{Store: r.secrets}
			v.Fetched = func() {
				n := calls.Add(1)
				if row != "three_moved_heads" && n > 1 {
					return
				}
				r.retag("OTHER", policy.TagGuidance, fmt.Sprint(n))
				if row == "conflict" {
					l := r.loader
					l.Profiles = generation(t, 1, "")
					if _, err := r.start(l); err != nil {
						t.Fatal(err)
					}
				} else {
					if peer == nil {
						peer = r.current()
					}
					mustRefresh(t, peer)
				}
			}
			l := r.loader
			l.Store = v
			c, err := r.start(l)
			switch row {
			case "adopts_head":
				if err != nil || c.Get().Head.Revision != r.head().Revision || calls.Load() != 2 {
					t.Fatalf("startup = %v, listings=%d", err, calls.Load())
				}
			case "conflict":
				if !errors.Is(err, policyrev.ErrConfiguration) {
					t.Fatalf("conflicting startup = %v", err)
				}
			case "three_moved_heads":
				if !errors.Is(err, policyrev.ErrHeadMoved) || calls.Load() != 3 {
					t.Fatalf("startup = %v, listings=%d", err, calls.Load())
				}
			}
		})
	}
}

// TestOnlyAFullyLoadedProfileGenerationCanActivate: an activation of generation 1 moves nothing
// where the candidate's list, its describe or the commit of its revision fails, and where the
// candidate is no complete load.
func TestOnlyAFullyLoadedProfileGenerationCanActivate(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"failed_list", "failed_describe", "failed_commit", "partial_reread"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			serving := r.current()
			published, head := serving.Get(), r.head()
			r.retag("KEY", policy.TagTier, policy.TierHuman)
			r.clock.Advance(time.Minute)
			next := r.loader
			next.Profiles = generation(t, 1, "")
			switch row {
			case "failed_list":
				r.secrets.FailNext("list", errors.New("fixture failed list"))
			case "failed_describe":
				r.secrets.FailNext("describe", errors.New("fixture failed describe"))
			case "failed_commit":
				storetest.RejectRevisions(t, r.st)
			}
			if row == "partial_reread" {
				candidate := policyrev.Candidate{Base: head.Revision, SnapshotDigest: "new", ProfileGeneration: 1, ProfileFileDigest: next.Profiles.FileDigest(), ConfigurationDigest: head.ConfigurationDigest}
				if _, committed, err := r.st.ActivatePolicy(t.Context(), policytest.ActivationRequest(candidate, "https://a"), candidate); !errors.Is(err, policyrev.ErrIncomplete) || committed {
					t.Fatalf("activating a partial load committed %t, %v; want %v", committed, err, policyrev.ErrIncomplete)
				}
			} else if err := policytest.ActivateGeneration(t.Context(), next, r.st, r.clock); err == nil || !strings.Contains(err.Error(), "fixture") {
				t.Fatalf("activating generation 1 = %v; want the fixture's own failure of its load or commit", err)
			}
			after := r.head()
			if after.Revision != head.Revision || after.SnapshotDigest != head.SnapshotDigest || after.ProfileGeneration != head.ProfileGeneration ||
				after.ValidatedRevision != head.ValidatedRevision || !after.ValidatedAt.Equal(head.ValidatedAt) || serving.Get() != published {
				t.Fatalf("an incomplete generation moved the head to revision %d generation %d validated %d at %s; was %d %d %d at %s",
					after.Revision, after.ProfileGeneration, after.ValidatedRevision, after.ValidatedAt, head.Revision, head.ProfileGeneration, head.ValidatedRevision, head.ValidatedAt)
			}
			requireCounts(t, r, 1, 0)
		})
	}
}

// TestOneGenerationCannotNameDifferentPolicyConfigs: each configurationRows row changes one setting
// as the broker reads it (config.LoadPolicyInputs) and boots the process cmd/cipherd builds from it
// (configurationRig.deploy and machine); the fixture stores and the profiles file's entries stay as
// the row arranged them. That process at the head's generation is refused
// (policyrev.ErrConfiguration); once the next generation is activated, the row's outcome shows the
// changed policy: the outcome under the row's first process differs from the one under the
// activated process, which records its revision on each request. The excluded runtime rows after
// them keep the configured identity.
func TestOneGenerationCannotNameDifferentPolicyConfigs(t *testing.T) {
	t.Parallel()
	for _, row := range configurationRows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := &configurationRig{revisionRig: newRevisionRig(t)}
			c := row.arrange(r)
			gen := r.head().ProfileGeneration + 1
			settings := with(deploymentSettings, c.base)
			old := r.deploy(settings, generation(t, gen, c.profiles))
			r.loader = old.loader
			if got := c.outcome(policytest.Bound(t, old.loader, r.st, r.clock), old); got != c.old {
				t.Fatalf("under the first process the outcome is %q, want %q", got, c.old)
			}
			settings = with(settings, c.change)
			if _, err := r.start(r.deploy(settings, generation(t, gen, c.profiles)).loader); !errors.Is(err, policyrev.ErrConfiguration) {
				t.Fatalf("configuration conflict started: %v", err)
			}
			changed := r.deploy(settings, generation(t, gen+1, c.profiles))
			activated := policytest.Bound(t, changed.loader, r.st, r.clock)
			if activated.Get().Head.ConfigurationDigest == r.currentDigest() {
				t.Fatal("higher generation did not bind changed configuration")
			}
			if got := c.outcome(activated, changed); got != c.new {
				t.Fatalf("under the activated process the outcome is %q, want %q; the first process's was %q", got, c.new, c.old)
			}
		})
	}
	for _, name := range []string{"clock", "counter", "value_read_failure", "equivalent_replica"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			if name == "value_read_failure" {
				r.secrets.Put(policytest.TypeSecret("KEY", "ada@example.com", policy.TierAgent, policy.TypeGoogleServiceAccount, policytest.TypeValue(policy.TypeGoogleServiceAccount)))
			}
			a := r.current()
			l := r.loader
			if name == "counter" {
				l.StoreReads = policy.NewStoreReads(metrics.New())
			}
			if name == "equivalent_replica" {
				key, _ := r.secrets.Get(policytest.ID("KEY"))
				other, _ := r.secrets.Get(policytest.ID("OTHER"))
				l.Store = memory.New(key, other)
			}
			if name == "clock" {
				r.clock.Advance(time.Minute)
			}
			if name == "value_read_failure" {
				r.secrets.Fail("read", errors.New("fixture unavailable"))
			}
			b, err := r.start(l)
			if err != nil || a.Get().Head.SnapshotDigest != b.Get().Head.SnapshotDigest {
				t.Fatalf("excluded runtime state changed identity: %v", err)
			}
			requireCounts(t, r, 1, 0)
		})
	}
}

// deploymentSettings are the settings every configurationRows row starts from: the rig's memory
// store under policytest.Prefix. The file path locates values, the descriptor leaves it out, and no
// process here opens it: deploy hands each memory process the rig's own store.
var deploymentSettings = map[string]string{
	"BROKER_SECRETS_STORE":       memory.Name,
	"BROKER_SECRETS_PREFIX":      policytest.Prefix,
	"BROKER_MEMORY_SECRETS_FILE": "/fixture/values-never-opened.json",
}

// awsSettings move a deployment onto Secrets Manager under policytest.Prefix, on awstest.KeyARN.
var awsSettings = map[string]string{
	"BROKER_SECRETS_STORE":       awsstore.Name,
	"BROKER_MEMORY_SECRETS_FILE": "",
	"BROKER_SECRETS_KMS_KEY_ARN": awstest.KeyARN,
}

const (
	// otherPrefix and movedPrefix are two more namespaces of the rig's memory store, neither
	// nesting with policytest.Prefix: the one the prefix row moves the store to, and the one the
	// second_prefix row's store move leaves.
	otherPrefix = "example/other-secrets/"
	movedPrefix = "example/moved-secrets/"
	// otherKeyARN is a second KMS key of awstest.KeyARN's account.
	otherKeyARN = "arn:aws:kms:us-east-1:111122223333:key/5678abcd-12ab-34cd-56ef-1234567890ab"
	// workerAccount is the pods' account BROKER_SERVICES binds to the worker service, and
	// launcherAccount the account BROKER_SERVICE_LOGINS logs in as the launcher service.
	workerAccount   = "system:serviceaccount:fixture:worker"
	launcherAccount = "system:serviceaccount:fixture:launcher"
)

// with is settings with changes set over them, as a new map.
func with(settings, changes map[string]string) map[string]string {
	merged := maps.Clone(settings)
	maps.Copy(merged, changes)
	return merged
}

// under is s, a policytest fixture under policytest.Prefix, stored under prefix instead.
func under(prefix string, s memory.Secret) memory.Secret {
	s.Name = prefix + strings.TrimPrefix(s.Name, policytest.Prefix)
	return s
}

// configurationRig is a revisionRig whose processes boot from settings (deploy): beside the rig's
// memory store, a row may set a Secrets Manager fixture and a stand-in of Dispatch's project access.
type configurationRig struct {
	*revisionRig
	aws      *awstest.Local
	dispatch *projectaccesstest.Server
}

// deployment is one broker process as it boots: config.LoadPolicyInputs' one parse of its
// settings, the policy.Loader cmd/cipherd's policyLoader builds from it, and the project-access
// client BROKER_PROJECT_ACCESS_URL configures (nil for none).
type deployment struct {
	inputs   config.PolicyInputs
	loader   policy.Loader
	projects projectaccess.Access
}

// deploy boots settings with profiles: the store BROKER_SECRETS_STORE names, as its backend opens
// it (the rig's memory store, or r.aws on the key its configuration selects), under the parsed
// configuration, which the loader runs with as cmd/cipherd's does.
func (r *configurationRig) deploy(settings map[string]string, profiles policy.Profiles) deployment {
	r.t.Helper()
	inputs, err := config.LoadPolicyInputs(func(name string) string { return settings[name] })
	if err != nil {
		r.t.Fatal(err)
	}
	d := deployment{inputs: inputs}
	var secrets secretstore.Store
	switch inputs.Secrets.Store() {
	case memory.Name:
		secrets = r.secrets
	case awsstore.Name:
		secrets = awsstore.Store{Client: r.aws, KMS: r.aws, KeyARN: inputs.Secrets.KeySelection()}
	default:
		r.t.Fatalf("no fixture of the store %s", inputs.Secrets.Store())
	}
	if inputs.ProjectAccessURL != "" {
		d.projects = projectaccess.New(inputs.ProjectAccessURL, r.dispatch.Account, nil)
	}
	d.loader = policy.Loader{Revisions: r.st, Configuration: inputs.Configuration, Store: secrets, Profiles: profiles}
	return d
}

// machine is the request machine d's process runs over current, as cmd/cipherd wires it: its
// service bindings and its project-access client. Every setting of the policy configuration, and
// the secret store, it reads off the set it decides under.
func (r *configurationRig) machine(current *policy.Current, d deployment) *requests.Machine {
	return &requests.Machine{
		Store: r.st, Policy: current, Clock: r.clock, PendingTTL: 24 * time.Hour,
		Audience: "https://revision-broker.example", Skew: time.Minute, Replay: (&enroll.Service{Store: r.st}).Replay,
		Subjects: ciphertest.Identities(r.t), ServicesByAccount: d.inputs.ServicesByAccount,
		Projects: d.projects, ProjectsUnder: requests.ProjectsByPolicy,
	}
}

// signed is a request object for name signed with key for m's audience.
func (r *revisionRig) signed(m *requests.Machine, key *ecdsa.PrivateKey, name string) string {
	r.t.Helper()
	signed, err := record.Sign(key, m.Audience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}}}, "use the activated configuration", "", nil, time.Now())
	if err != nil {
		r.t.Fatal(err)
	}
	return signed
}

// recorded fails unless request recorded the revision m's policy serves.
func (r *revisionRig) recorded(m *requests.Machine, request requests.Request) {
	r.t.Helper()
	var revision int64
	if err := r.st.Pool.QueryRow(r.t.Context(), `select policy_revision from requests where id=$1`, request.ID).Scan(&revision); err != nil {
		r.t.Fatal(err)
	}
	if revision != m.Policy.Get().Head.Revision {
		r.t.Fatalf("request revision=%d, the process's revision=%d", revision, m.Policy.Get().Head.Revision)
	}
}

// machineOf is the request machine of one broker process deciding under c, on r's database, store
// and clock, as cmd/cipherd wires one: a chain verifier of its own reads c's judge tags.
func (r *revisionRig) machineOf(c *policy.Current) *requests.Machine {
	m := &requests.Machine{
		Store: r.st, Policy: c, Secrets: r.secrets, Clock: r.clock, PendingTTL: 24 * time.Hour,
		Audience: "https://revision-broker.example", Skew: time.Minute, Replay: (&enroll.Service{Store: r.st}).Replay,
		Subjects: ciphertest.Identities(r.t),
	}
	m.Chain = requests.NewChainVerifier(r.st, m.Audience, m.Skew, c)
	return m
}

// approve is login's approval of recordID through m, as the approval page decides it: under an
// approval-page session of login's, live for an hour, with the scope digest m's policy shows.
func (r *revisionRig) approve(ctx context.Context, m *requests.Machine, recordID, login string) (requests.Decision, error) {
	secret := make([]byte, 32)
	_, _ = rand.Read(secret)
	session := store.BrowserSessionRef{Hash: sha256.Sum256(secret), Login: login}
	if err := r.st.CreateBrowserSession(ctx, store.BrowserSignIn{
		Hash: session.Hash, Login: login, Account: store.IssuerSubject{Issuer: "https://accounts.google.com", Subject: "sub-" + login}, Expires: time.Now().Add(time.Hour),
	}); err != nil {
		return requests.Decision{}, err
	}
	_, digest, err := m.RecordScope(ctx, recordID)
	if err != nil {
		return requests.Decision{}, err
	}
	return m.ApplyPageDecision(ctx, recordID, true, session, digest)
}

// created is the state of enrollment's request for name, or unknown where the policy serves no
// such name.
func (r *configurationRig) created(m *requests.Machine, enrollment string, key *ecdsa.PrivateKey, name string) string {
	r.t.Helper()
	request, err := m.Create(r.t.Context(), ciphertest.Principal(r.t, m, enrollment), r.signed(m, key, name), "")
	if errors.Is(err, policy.ErrUnknownSecret) {
		return "unknown"
	}
	if err != nil {
		r.t.Fatal(err)
	}
	r.recorded(m, request)
	return request.State
}

// asks is name=outcome for each of names, each asked for by a session of ada's of its own (created).
func (r *configurationRig) asks(m *requests.Machine, names ...string) string {
	r.t.Helper()
	outcomes := make([]string, 0, len(names))
	for _, name := range names {
		enrollment, key := ciphertest.InsertSession(r.t, r.st.Pool, "ada@example.com")
		outcomes = append(outcomes, name+"="+r.created(m, enrollment, key, name))
	}
	return strings.Join(outcomes, " ")
}

// hourAsk is name=outcome for name asked for by a session of ada's of its own for one hour, the
// longest grant a google-service-account secret allows: its state, or unknown where the policy
// serves no such name.
func (r *configurationRig) hourAsk(m *requests.Machine, name string) string {
	r.t.Helper()
	enrollment, key := ciphertest.InsertSession(r.t, r.st.Pool, "ada@example.com")
	hour := int(time.Hour / time.Second)
	signed, err := record.Sign(key, m.Audience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}}}, "use the activated configuration", "", &hour, time.Now())
	if err != nil {
		r.t.Fatal(err)
	}
	request, err := m.Create(r.t.Context(), ciphertest.Principal(r.t, m, enrollment), signed, "")
	if errors.Is(err, policy.ErrUnknownSecret) {
		return name + "=unknown"
	}
	if err != nil {
		r.t.Fatal(err)
	}
	r.recorded(m, request)
	return name + "=" + request.State
}

// podAsks is WORKER_KEY=outcome asked for by a pod workerAccount runs, which a launcher logged in
// as the launcher service enrolled.
func (r *configurationRig) podAsks(m *requests.Machine) string {
	r.t.Helper()
	key := ciphertest.NewSigningKey(r.t)
	thumbprint, err := proof.Thumbprint(&key.PublicKey)
	if err != nil {
		r.t.Fatal(err)
	}
	credentialID, enrollment := uuid.New(), uuid.NewString()
	if _, err := r.st.Pool.Exec(r.t.Context(), `insert into launcher_credentials (id, service, host, key_thumbprint, public_jwk, expires_at)
		values ($1,'launcher','cluster.example',$2,'{}'::jsonb, now() + interval '30 days')`, credentialID, uuid.NewString()); err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.st.Pool.Exec(r.t.Context(), `insert into enrollments (id, kind, runtime_id, thumbprint, subject, launcher_credential_id, lease_expires_at)
		values ($1,'pod',$2,$3,$4,$5, now() + interval '1 hour')`, enrollment, uuid.NewString(), thumbprint, workerAccount, credentialID); err != nil {
		r.t.Fatal(err)
	}
	return "WORKER_KEY=" + r.created(m, enrollment, key, "WORKER_KEY")
}

// narrowed is the outcome of APP_KEY asked for by a session of ada's with the github_app field of
// a release before --target (requests.Machine.CreateNarrowed): the request's state, or the setting
// that refused the field.
func (r *configurationRig) narrowed(m *requests.Machine) string {
	r.t.Helper()
	enrollment, key := ciphertest.InsertSession(r.t, r.st.Pool, "ada@example.com")
	request, err := m.CreateNarrowed(r.t.Context(), ciphertest.Principal(r.t, m, enrollment), r.signed(m, key, "APP_KEY"), "", requests.GitHubAppNarrowing{Owner: "ada", ReadOnly: true}, "")
	switch {
	case err == nil:
		r.recorded(m, request)
		return request.State
	case err.Error() == requests.ErrGitHubAppFieldRefused.Error():
		return "refused by BROKER_GITHUB_APP_FIELD=off"
	case errors.Is(err, requests.ErrGitHubAppFieldRefused):
		for _, setting := range []string{"BROKER_GITHUB_APP_FIELD_SECRETS", "BROKER_GITHUB_APP_FIELD_REQUESTERS"} {
			if strings.Contains(err.Error(), setting+" does not name") {
				return "refused by " + setting
			}
		}
	}
	r.t.Fatal(err)
	return ""
}

// heldGrant is a live grant and the enrollment that holds it.
type heldGrant struct{ id, enrollment string }

// granted is the grant of name m answers a session of ada's at once.
func (r *configurationRig) granted(m *requests.Machine, name string) heldGrant {
	r.t.Helper()
	enrollment, key := ciphertest.InsertSession(r.t, r.st.Pool, "ada@example.com")
	request, err := m.Create(r.t.Context(), ciphertest.Principal(r.t, m, enrollment), r.signed(m, key, name), "")
	if err != nil || request.State != "granted" || request.GrantID == nil {
		r.t.Fatalf("Create(%s) = %+v, %v; want a grant at once", name, request, err)
	}
	return heldGrant{id: *request.GrantID, enrollment: enrollment}
}

// released is the outcome of a release of g's KEY through m: the value it reads, or that the grant
// ended because the policy serves KEY from a source its frozen one does not count as.
func (r *configurationRig) released(m *requests.Machine, g heldGrant) string {
	r.t.Helper()
	release, err := m.Values(r.t.Context(), g.id, g.enrollment, requests.ReleaseCall{})
	switch {
	case err == nil:
		return "released " + release.Values["KEY"]
	case errors.Is(err, requests.ErrGrantNotLive) && strings.Contains(err.Error(), "is now served from another source"):
		return "ended: source moved"
	}
	r.t.Fatal(err)
	return ""
}

// azureReleased is the outcome of an automatic release of AZURE_KEY, ada's own agent-tier
// azure-login secret, granted at once through m: refused for want of a person's approval where the
// policy's BROKER_AZURE_LOGIN_SECRET names it, and past that gate to the minter, which this rig
// wires none of, where it names none.
func (r *configurationRig) azureReleased(m *requests.Machine) string {
	r.t.Helper()
	g := r.granted(m, "AZURE_KEY")
	_, err := m.Values(r.t.Context(), g.id, g.enrollment, requests.ReleaseCall{})
	switch {
	case errors.Is(err, requests.ErrMintFailed) && strings.Contains(err.Error(), "Azure login requires a person's approval"):
		return "refused: a person's approval"
	case err != nil && strings.Contains(err.Error(), "has no token minter for it"):
		return "past the gate"
	}
	r.t.Fatalf("an automatic release of AZURE_KEY = %v; want the approval gate's refusal or the missing minter", err)
	return ""
}

// configurationCase is one row of configurationRows as its arrange left it: the settings both
// processes add to deploymentSettings (base), the one setting the activated process changes
// (change), the profiles file's entries at every generation, and the outcome each process decides,
// first (old) and activated (new).
type configurationCase struct {
	base, change map[string]string
	profiles     string
	outcome      func(*policy.Current, deployment) string
	old, new     string
}

// configurationRows are TestOneGenerationCannotNameDifferentPolicyConfigs' rows, one for each
// setting of the descriptor's members. source_prefix and second_source_prefix are no settings:
// each store derives them from BROKER_SECRETS_PREFIX and BROKER_SECRETS_SECOND_PREFIX
// (secretstore.Config.SourcePrefixes), so no deployment varies one alone. The prefix row moves
// source_prefix with its prefix; the second_prefix row's grant across a store move counts only
// through both derived prefixes (requests' sourceRule), and ends under its first process, which
// reads no second prefix.
var configurationRows = []struct {
	name    string
	arrange func(*configurationRig) configurationCase
}{
	{"store", func(r *configurationRig) configurationCase {
		r.aws = awstest.NewLocal(awstest.Secret("STORED_ON_AWS", "ada@example.com", policy.TierAgent, "aws-value"))
		return configurationCase{change: awsSettings, outcome: func(c *policy.Current, d deployment) string { return r.asks(r.machine(c, d), "KEY", "STORED_ON_AWS") },
			old: "KEY=granted STORED_ON_AWS=unknown", new: "KEY=unknown STORED_ON_AWS=granted"}
	}},
	{"prefix", func(r *configurationRig) configurationCase {
		r.secrets.Put(under(otherPrefix, policytest.Secret("OTHER_PREFIX_KEY", "ada@example.com", policy.TierAgent, "other-prefix-value")))
		return configurationCase{change: map[string]string{"BROKER_SECRETS_PREFIX": otherPrefix},
			outcome: func(c *policy.Current, d deployment) string {
				return r.asks(r.machine(c, d), "KEY", "OTHER_PREFIX_KEY")
			},
			old: "KEY=granted OTHER_PREFIX_KEY=unknown", new: "KEY=unknown OTHER_PREFIX_KEY=granted"}
	}},
	{"second_prefix", func(r *configurationRig) configurationCase {
		r.secrets.Put(under(movedPrefix, policytest.Secret("KEY", "ada@example.com", policy.TierAgent, "moved-value")))
		before := r.deploy(with(deploymentSettings, map[string]string{"BROKER_SECRETS_PREFIX": movedPrefix}), generation(r.t, 1, ""))
		current, err := r.start(before.loader)
		if err != nil {
			r.t.Fatal(err)
		}
		m := r.machine(current, before)
		grants := []heldGrant{r.granted(m, "KEY"), r.granted(m, "KEY")}
		return configurationCase{change: map[string]string{"BROKER_SECRETS_SECOND_PREFIX": movedPrefix},
			outcome: func(c *policy.Current, d deployment) string {
				g := grants[0]
				grants = grants[1:]
				return r.released(r.machine(c, d), g)
			},
			old: "ended: source moved", new: "released value"}
	}},
	{"key", func(r *configurationRig) configurationCase {
		onOther := awstest.Secret("ON_OTHER_KEY", "ada@example.com", policy.TierAgent, "other-key-value")
		onOther.KmsKeyID = otherKeyARN
		r.aws = awstest.NewLocal(awstest.Secret("KEY", "ada@example.com", policy.TierAgent, "value"), onOther)
		return configurationCase{base: awsSettings, change: map[string]string{"BROKER_SECRETS_KMS_KEY_ARN": otherKeyARN},
			outcome: func(c *policy.Current, d deployment) string { return r.asks(r.machine(c, d), "KEY", "ON_OTHER_KEY") },
			old:     "KEY=granted ON_OTHER_KEY=unknown", new: "KEY=unknown ON_OTHER_KEY=granted"}
	}},
	{"services", func(r *configurationRig) configurationCase {
		r.retag("KEY", policy.TagRequesters, "ada@example.com worker")
		return configurationCase{change: map[string]string{"BROKER_SERVICES": "worker=" + workerAccount},
			outcome: func(c *policy.Current, d deployment) string { return r.asks(r.machine(c, d), "KEY") },
			old:     "KEY=unknown", new: "KEY=granted"}
	}},
	{"service_accounts", func(r *configurationRig) configurationCase {
		r.retag("KEY", policy.TagRequesters, "ada@example.com worker")
		return configurationCase{base: map[string]string{"BROKER_SERVICES": "worker=" + workerAccount},
			change:  map[string]string{"BROKER_SERVICE_ACCOUNT_SECRETS": "KEY=dev-ada@fixture-project.iam.gserviceaccount.com"},
			outcome: func(c *policy.Current, d deployment) string { return r.asks(r.machine(c, d), "KEY") },
			old:     "KEY=granted", new: "KEY=unknown"}
	}},
	{"project_checks", func(r *configurationRig) configurationCase {
		r.dispatch = projectaccesstest.NewServer(r.t, map[string]projectaccesstest.Row{"TEAM": {Visibility: "public"}}, nil)
		r.retag("KEY", policy.TagProject, "TEAM")
		return configurationCase{change: map[string]string{"BROKER_PROJECT_ACCESS_URL": r.dispatch.URL},
			outcome: func(c *policy.Current, d deployment) string { return r.asks(r.machine(c, d), "KEY") },
			old:     "KEY=unknown", new: "KEY=granted"}
	}},
	{"uppercase", func(r *configurationRig) configurationCase {
		return configurationCase{change: map[string]string{"BROKER_UPPERCASE_NAMES": "off"},
			outcome: func(c *policy.Current, d deployment) string { return r.asks(r.machine(c, d), "KEY") },
			old:     "KEY=granted", new: "KEY=unknown"}
	}},
	{"service_delegation", func(r *configurationRig) configurationCase {
		r.secrets.Put(policytest.Secret("WORKER_KEY", "worker", policy.TierAgent, "worker-value"))
		return configurationCase{base: map[string]string{"BROKER_SERVICES": "worker=" + workerAccount, "BROKER_SERVICE_LOGINS": "launcher=" + launcherAccount},
			change:  map[string]string{"BROKER_SERVICE_ENROLLERS": "launcher=worker"},
			outcome: func(c *policy.Current, d deployment) string { return r.podAsks(r.machine(c, d)) },
			old:     "WORKER_KEY=denied", new: "WORKER_KEY=granted"}
	}},
	{"signin", func(r *configurationRig) configurationCase {
		r.retag("KEY", policy.TagTier, policy.TierHuman)
		return configurationCase{change: map[string]string{"BROKER_SIGNIN": "off"},
			outcome: func(c *policy.Current, d deployment) string { return r.asks(r.machine(c, d), "KEY") },
			old:     "KEY=pending", new: "KEY=denied"}
	}},
	{"github_switch", func(r *configurationRig) configurationCase {
		r.secrets.Put(policytest.TypeSecret("APP_KEY", "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
		return configurationCase{base: map[string]string{"BROKER_GITHUB_APP_FIELD_SECRETS": "APP_KEY"}, change: map[string]string{"BROKER_GITHUB_APP_FIELD": "off"},
			profiles: policytest.AppProfile("APP_KEY"), outcome: func(c *policy.Current, d deployment) string { return r.narrowed(r.machine(c, d)) },
			old: "granted", new: "refused by BROKER_GITHUB_APP_FIELD=off"}
	}},
	{"github_requesters", func(r *configurationRig) configurationCase {
		r.secrets.Put(policytest.TypeSecret("APP_KEY", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
		return configurationCase{base: map[string]string{"BROKER_GITHUB_APP_FIELD_SECRETS": "APP_KEY"}, change: map[string]string{"BROKER_GITHUB_APP_FIELD_REQUESTERS": "ada@example.com"},
			profiles: policytest.AppProfile("APP_KEY"), outcome: func(c *policy.Current, d deployment) string { return r.narrowed(r.machine(c, d)) },
			old: "refused by BROKER_GITHUB_APP_FIELD_REQUESTERS", new: "granted"}
	}},
	{"github_secrets", func(r *configurationRig) configurationCase {
		r.secrets.Put(policytest.TypeSecret("APP_KEY", "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
		return configurationCase{change: map[string]string{"BROKER_GITHUB_APP_FIELD_SECRETS": "APP_KEY"},
			profiles: policytest.AppProfile("APP_KEY"), outcome: func(c *policy.Current, d deployment) string { return r.narrowed(r.machine(c, d)) },
			old: "refused by BROKER_GITHUB_APP_FIELD_SECRETS", new: "granted"}
	}},
	{"azure_login_secret", func(r *configurationRig) configurationCase {
		r.secrets.Put(policytest.TypeSecret("AZURE_KEY", "ada@example.com", policy.TierAgent, policy.TypeAzureLogin, policytest.TypeValue(policy.TypeAzureLogin)))
		return configurationCase{change: map[string]string{"BROKER_AZURE_LOGIN_SECRET": "AZURE_KEY"},
			outcome: func(c *policy.Current, d deployment) string { return r.azureReleased(r.machine(c, d)) },
			old:     "past the gate", new: "refused: a person's approval"}
	}},
	{"service_account_mint_sources", func(r *configurationRig) configurationCase {
		const protected, target = "robot-1@example-project.iam.gserviceaccount.com", "robot-2@example-project.iam.gserviceaccount.com"
		tagged := policytest.TypeSecret("GCP_TAGGED", "ada@example.com", policy.TierHuman, policy.TypeGoogleServiceAccount, `{"service_account":"`+protected+`"}`)
		tagged.Tags[policy.TagOneLiveToken] = "true"
		r.secrets.Put(tagged)
		r.secrets.Put(policytest.TypeSecret("GCP_READER", "ada@example.com", policy.TierAgent, policy.TypeGoogleServiceAccount, `{"service_account":"`+target+`"}`))
		return configurationCase{base: map[string]string{"BROKER_SERVICE_ACCOUNT_SECRETS": "GCP_TAGGED=" + protected + " GCP_READER=" + target},
			change:  map[string]string{"BROKER_SERVICE_ACCOUNT_MINT_SOURCES": "GCP_READER=" + protected},
			outcome: func(c *policy.Current, d deployment) string { return r.hourAsk(r.machine(c, d), "GCP_READER") },
			old:     "GCP_READER=granted", new: "GCP_READER=unknown"}
	}},
}

func (r *revisionRig) currentDigest() string {
	_, digest, err := r.loader.Configuration.Descriptor()
	if err != nil {
		r.t.Fatal(err)
	}
	return digest
}

func TestTheObservationNeverMovesBack(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"unchanged_reverse_completion", "changed_revision_earlier_start"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			c := r.current()
			head := r.head()
			candidate := policyrev.Candidate{Base: head.Revision, SnapshotDigest: head.SnapshotDigest, ProfileGeneration: head.ProfileGeneration, ProfileFileDigest: head.ProfileFileDigest, ConfigurationDigest: head.ConfigurationDigest, DescriptorVersion: head.DescriptorVersion, Snapshot: head.Snapshot, Full: true, Started: head.ValidatedAt.Add(time.Minute)}
			if row == "unchanged_reverse_completion" {
				if _, err := r.st.CommitPolicyRevision(t.Context(), candidate); err != nil {
					t.Fatal(err)
				}
				candidate.Started = head.ValidatedAt.Add(30 * time.Second)
			} else {
				r.retag("KEY", policy.TagTier, policy.TierHuman)
				mustReread(t, c, "KEY")
				newHead := r.head()
				candidate.Base, candidate.SnapshotDigest, candidate.Snapshot = newHead.Revision, newHead.SnapshotDigest, newHead.Snapshot
				candidate.Started = head.ValidatedAt.Add(-time.Minute)
			}
			if _, err := r.st.CommitPolicyRevision(t.Context(), candidate); err != nil {
				t.Fatal(err)
			}
			want := head.ValidatedAt.Add(time.Minute)
			if row == "changed_revision_earlier_start" {
				want = candidate.Started
			}
			if !r.head().ValidatedAt.Equal(want) {
				t.Fatalf("validation=%s want=%s", r.head().ValidatedAt, want)
			}
		})
	}
}

func TestAStaleObservationIsOneAuditedTransition(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	older := listings(t, r.secrets)
	r.retag("KEY", policy.TagTier, policy.TierHuman)
	r.retag("OTHER", policy.TagOwner, "bob@example.com")
	r.current()
	b := r.head()
	r.clock.Advance(time.Minute)
	start := r.clock.Now()
	described := make(map[string]secretstore.Listing, len(older))
	for _, ls := range older {
		described[ls.ID] = ls
	}
	aEntered, aRelease, aDone := r.gatedStart(r.loader, older, described)
	cEntered, cRelease, cDone := r.gatedStart(r.loader, older, described)
	testwait.Receive(t, "the first replica's older listing", aEntered)
	testwait.Receive(t, "the second replica's older listing", cEntered)
	close(aRelease)
	close(cRelease)
	var pods []*policy.Current
	for _, done := range []chan startedPod{aDone, cDone} {
		pod := testwait.Receive(t, "a replica's initial load", done)
		if pod.err != nil {
			t.Fatal(pod.err)
		}
		pods = append(pods, pod.current)
	}
	requireCounts(t, r, 2, 2)
	rows := changeRows(t, r)
	if len(rows["KEY"]) != 1 || !maps.Equal(rows["KEY"][0], map[string]fieldChange{"tier": {policy.TierHuman, policy.TierAgent}}) ||
		len(rows["OTHER"]) != 1 || !maps.Equal(rows["OTHER"][0], map[string]fieldChange{"owner": {"bob@example.com", "ada@example.com"}}) {
		t.Fatalf("change rows = %+v, want one row for each changed name", rows)
	}
	head := r.head()
	if !head.ValidatedAt.Equal(start) || head.ValidatedRevision != head.Revision {
		t.Fatalf("the stale revision %d validated %d at %s; want its committing load's own start %s, never B's %s", head.Revision, head.ValidatedRevision, head.ValidatedAt, start, b.ValidatedAt)
	}
	for i, c := range pods {
		if c.Get().Head.Revision != head.Revision || c.Get().Secrets["KEY"].Tier != policy.TierAgent {
			t.Fatalf("replica %d published revision %d tier %s, want the one stale revision %d", i, c.Get().Head.Revision, c.Get().Secrets["KEY"].Tier, head.Revision)
		}
	}
}

// TestAlternatingViewsSettleWhenTheStoreConverges: replicas A and B on one Postgres read a store
// that has not converged: B's view answers KEY with three of its five fields other than A's view,
// the live store, does, and both answer OTHER, a human-tier secret of ada's that every operation
// here decides or releases, alike. While the views differ, each approval and release on the
// replica whose published revision the other's view has since replaced runs one catch-up load
// through its own view, which commits that view as the next revision, and then succeeds: each flip
// writes one policy.changed row, KEY's, holding all three of its changed fields. A release on A
// whose head B moves again during each of its chain checks, so its run after the catch-up finds
// B's view ahead of the revision it caught up to, answers POLICY_STALE with its one listing and
// releases nothing: no operation loads twice, so none loops. Once B's view answers as A's, one
// more catch-up commits the converged view, and the approvals and releases after it on both
// replicas list nothing and write no revision and no row.
func TestAlternatingViewsSettleWhenTheStoreConverges(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	r.clock = clocktest.New(time.Now())
	r.retag("OTHER", policy.TagTier, policy.TierHuman)
	bListed := listings(t, r.secrets)
	bDescribed := make(map[string]secretstore.Listing, len(bListed))
	for i := range bListed {
		bListed[i].Tags = maps.Clone(bListed[i].Tags)
		if bListed[i].ID == policytest.ID("KEY") {
			maps.Copy(bListed[i].Tags, map[string]string{policy.TagTier: policy.TierHuman, policy.TagMaxGrant: "1h", policy.TagRequesters: "carol@example.com"})
		}
		bDescribed[bListed[i].ID] = bListed[i]
	}
	viewA := &policytest.StaleStore{Store: r.secrets}
	viewB := &policytest.StaleStore{Store: r.secrets, Listed: bListed, Described: bDescribed}
	loaderA, loaderB := r.loader, r.loader
	loaderA.Store, loaderB.Store = viewA, viewB
	a, err := r.start(loaderA)
	if err != nil {
		t.Fatal(err)
	}
	ma := r.machineOf(a)
	type ask struct{ enrollment, record, grant string }
	asks := make([]*ask, 4)
	for i := range asks {
		enrollment, key := ciphertest.InsertSession(t, r.st.Pool, "ada@example.com")
		req, err := ma.Create(t.Context(), ciphertest.Principal(t, ma, enrollment), r.signed(ma, key, "OTHER"), "")
		if err != nil || req.State != "pending" || req.RecordID == nil {
			t.Fatalf("ask %d for OTHER = %+v, %v; want it pending", i, req, err)
		}
		asks[i] = &ask{enrollment: enrollment, record: *req.RecordID}
	}
	toB := map[string]fieldChange{"tier": {policy.TierAgent, policy.TierHuman}, "max-grant": {"0s", "1h0m0s"}, "requesters": {"", "carol@example.com"}}
	toA := make(map[string]fieldChange, len(toB))
	for field, change := range toB {
		toA[field] = fieldChange{Old: change.New, New: change.Old}
	}
	var flips []map[string]fieldChange
	requireFlips := func(what string) {
		t.Helper()
		rows := changeRows(t, r)
		if len(rows) > 1 || !slices.EqualFunc(rows["KEY"], flips, func(got, want map[string]fieldChange) bool { return maps.Equal(got, want) }) {
			t.Fatalf("after %s the change rows are %+v; want KEY's alone, one for each flip: %+v", what, rows, flips)
		}
	}
	b, err := r.start(loaderB)
	if err != nil {
		t.Fatal(err)
	}
	mb := r.machineOf(b)
	flips = append(flips, toB)
	requireFlips("B's first load")
	operate := func(what string, m *requests.Machine, view *policytest.StaleStore, lists int64, flip map[string]fieldChange, op func() error) {
		t.Helper()
		revisions, _ := r.counts()
		before := view.ListCount.Load()
		if err := op(); err != nil {
			t.Fatalf("%s = %v; want it to succeed", what, err)
		}
		if got := view.ListCount.Load() - before; got != lists {
			t.Fatalf("%s listed its store %d times; want %d", what, got, lists)
		}
		if flip != nil {
			flips = append(flips, flip)
			revisions++
		}
		if got, _ := r.counts(); got != revisions {
			t.Fatalf("after %s there are %d revisions; want %d", what, got, revisions)
		}
		requireFlips(what)
		if got, head := m.Policy.Get().Head.Revision, r.head().Revision; got != head {
			t.Fatalf("after %s its replica publishes revision %d; want the head's %d", what, got, head)
		}
	}
	approve := func(m *requests.Machine, asked *ask) func() error {
		return func() error {
			dec, err := r.approve(t.Context(), m, asked.record, "ada@example.com")
			if err == nil && (dec.State != "granted" || dec.GrantID == "") {
				return fmt.Errorf("the approval decided %+v; want a grant", dec)
			}
			asked.grant = dec.GrantID
			return err
		}
	}
	release := func(m *requests.Machine, asked *ask) func() error {
		return func() error {
			got, err := m.Values(t.Context(), asked.grant, asked.enrollment, requests.ReleaseCall{})
			if err == nil && got.Values["OTHER"] != "other" {
				return fmt.Errorf("the release handed over %v; want OTHER's value", got.Values)
			}
			return err
		}
	}
	operate("A's approval of the first ask", ma, viewA, 1, toA, approve(ma, asks[0]))
	operate("B's approval of the second ask", mb, viewB, 1, toB, approve(mb, asks[1]))
	operate("A's release of the second ask's grant", ma, viewA, 1, toA, release(ma, asks[1]))
	operate("B's release of the first ask's grant", mb, viewB, 1, toB, release(mb, asks[0]))

	fetch := ma.Chain.FetchRecord
	var moved error
	ma.Chain.FetchRecord = func(ctx context.Context, recordID string) (string, time.Time, bool, error) {
		if err := b.Refresh(ctx); err != nil && moved == nil {
			moved = err
		}
		return fetch(ctx, recordID)
	}
	revisions, _ := r.counts()
	lists := viewA.ListCount.Load()
	var used int
	if err := r.st.Pool.QueryRow(t.Context(), `select count(*) from audit where kind='grant.used'`).Scan(&used); err != nil {
		t.Fatal(err)
	}
	answered := make(chan error, 1)
	go func() {
		_, err := ma.Values(t.Context(), asks[0].grant, asks[0].enrollment, requests.ReleaseCall{})
		answered <- err
	}()
	err = testwait.Receive(t, "A's release whose head B moved again after its catch-up", answered)
	ma.Chain.FetchRecord = fetch
	if moved != nil {
		t.Fatalf("B's load during A's chain check: %v", moved)
	}
	if !errors.Is(err, policy.ErrPolicyStale) {
		t.Fatalf("A's release whose head moved again after its catch-up = %v; want policy.ErrPolicyStale", err)
	}
	if got := viewA.ListCount.Load() - lists; got != 1 {
		t.Fatalf("A's refused release listed its store %d times; want its one catch-up load", got)
	}
	flips = append(flips, toA, toB)
	if got, _ := r.counts(); got != revisions+2 {
		t.Fatalf("after A's refused release there are %d revisions; want %d: A's catch-up and B's view after it", got, revisions+2)
	}
	requireFlips("A's refused release")
	var usedAfter int
	if err := r.st.Pool.QueryRow(t.Context(), `select count(*) from audit where kind='grant.used'`).Scan(&usedAfter); err != nil {
		t.Fatal(err)
	}
	if usedAfter != used {
		t.Fatalf("A's refused release wrote %d grant.used rows; want none", usedAfter-used)
	}

	viewB.Listed, viewB.Described = nil, nil
	operate("A's approval of the third ask", ma, viewA, 1, toA, approve(ma, asks[2]))
	operate("B's approval of the fourth ask", mb, viewB, 1, nil, approve(mb, asks[3]))
	for i, asked := range asks {
		operate(fmt.Sprintf("A's release of ask %d's grant", i), ma, viewA, 0, nil, release(ma, asked))
		operate(fmt.Sprintf("B's release of ask %d's grant", i), mb, viewB, 0, nil, release(mb, asked))
	}
}

// TestAPartialRereadOnAPodBehindTheHeadCommitsNothing: a partial reread of KEY on pod P stamps no
// validation. Where its candidate equals the head (equal_notification) it adopts the head with the
// validation the head holds; where it differs it takes one catch-up load, whose full listing alone
// validates the head it commits or confirms, at that listing's start. A head P's generation,
// profile file or configuration cannot reach (immutable_*) is POLICY_STALE with no listing, and so
// is a head that moves again during the catch-up's listing (catchup_head_moves).
// If this test fails because it is brittle, delete it.
func TestAPartialRereadOnAPodBehindTheHeadCommitsNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"equal_notification", "other_name_differs", "catchup_keeps_reread_anchor", "immutable_generation", "immutable_file", "immutable_configuration", "catchup_head_moves"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			view := &policytest.StaleStore{Store: r.secrets, Lag: policytest.ListLag}
			loader := r.loader
			loader.Store = view
			p, err := r.start(loader)
			if err != nil {
				t.Fatal(err)
			}
			peer := r.current()
			if row == "immutable_generation" {
				next := r.loader
				next.Profiles = generation(t, 1, "")
				policytest.Bound(t, next, r.st, r.clock)
			} else {
				if row != "equal_notification" {
					r.retag("OTHER", policy.TagOwner, "bob@example.com")
					mustReread(t, peer, "OTHER")
				}
				if row == "catchup_keeps_reread_anchor" {
					view.Listed = listings(t, r.secrets)
				}
				r.retag("KEY", policy.TagTier, policy.TierHuman)
				if row != "catchup_keeps_reread_anchor" {
					mustReread(t, peer, "KEY")
				}
			}
			if row == "immutable_file" {
				if err := policy.SetPublicationConfigurationForTest(p, policytest.Profiles(t, `{"profiles":[]}`), r.loader.Configuration); err != nil {
					t.Fatal(err)
				}
			}
			if row == "immutable_configuration" {
				configured := r.loader.Configuration
				configured.SignInOff = true
				if err := policy.SetPublicationConfigurationForTest(p, r.loader.Profiles, configured); err != nil {
					t.Fatal(err)
				}
			}
			if row == "catchup_head_moves" {
				view.FirstList = func() { r.retag("OTHER", policy.TagGuidance, "another observed revision"); mustRefresh(t, peer) }
			}
			r.clock.Advance(time.Minute)
			var listedAt time.Time
			view.Fetched = func() {
				listedAt = r.clock.Now()
				r.clock.Advance(time.Second)
			}
			before, published := r.head(), p.Get()
			counts, rows := r.counts()
			listed := view.ListCount.Load()
			_, err = p.RefreshOne(t.Context(), "KEY")
			if strings.HasPrefix(row, "immutable_") {
				if !errors.Is(err, policy.ErrPolicyStale) || view.ListCount.Load() != listed {
					t.Fatalf("immutable mismatch listed or did not refuse: %v", err)
				}
				requireCounts(t, r, counts, rows)
				return
			}
			wantLists := int64(1)
			if row == "equal_notification" {
				wantLists = 0
			}
			if got := view.ListCount.Load() - listed; got != wantLists {
				t.Errorf("catch-up listings=%d want=%d", got, wantLists)
			}
			if row == "catchup_head_moves" {
				if !errors.Is(err, policy.ErrPolicyStale) || p.Get() != published {
					t.Fatalf("overlapping catch-up = %v; published=%t", err, p.Get() != published)
				}
				requireCounts(t, r, counts+1, rows)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if digest, err := policy.RevisionDigestForTest(loader, p.Get()); err != nil || digest != p.Get().Head.SnapshotDigest || p.Get().Head.Revision != r.head().Revision {
				t.Errorf("P published a set that no revision holds: its identity %s %v, its revision %d %s, the head %d", digest, err, p.Get().Head.Revision, p.Get().Head.SnapshotDigest, r.head().Revision)
			}
			if p.Get().Secrets["OTHER"].Owner != "bob@example.com" && row != "equal_notification" {
				t.Fatal("the partial base lost the other committed name")
			}
			if row == "catchup_keeps_reread_anchor" {
				requireCounts(t, r, counts+1, rows+1)
				if p.Get().Secrets["KEY"].Tier != policy.TierHuman {
					t.Fatal("catch-up lost its reread anchor")
				}
			} else {
				requireCounts(t, r, counts, rows)
				if p.Get().Head.Revision != before.Revision {
					t.Fatal("did not adopt the equal complete head")
				}
			}
			after := r.head()
			if row == "equal_notification" {
				if after.ValidatedRevision != before.ValidatedRevision || !after.ValidatedAt.Equal(before.ValidatedAt) {
					t.Fatalf("the partial reread left the head validated at revision %d at %s; want the validation it found, revision %d at %s", after.ValidatedRevision, after.ValidatedAt, before.ValidatedRevision, before.ValidatedAt)
				}
			} else if after.ValidatedRevision != after.Revision || !after.ValidatedAt.Equal(listedAt) {
				t.Fatalf("the catch-up left the head validated at revision %d at %s; want its revision %d at its listing's start, %s", after.ValidatedRevision, after.ValidatedAt, after.Revision, listedAt)
			}
		})
	}
}

// TestThePublishedSetNeverMovesBackwards: pod P publishes revision 3 (KEY's tier changed at 2,
// OTHER's owner at 3), and the head row is then put back to revision 2 by hand, as a restored
// database would hold it, while P's store view answers as the store did at revision 2. Each path
// that publishes then offers P revision 2: a fenced operation's catch-up load (CatchUp), whose
// commit confirms revision 2; a partial reread of KEY, whose candidate is P's revision 3 and so
// differs from that head, which runs its one catch-up load, whose commit confirms revision 2 as
// well; and a notified peer's reread of OTHER, whose candidate is revision 2 exactly, which the
// reread would adopt with no listing. Each answers policy.ErrPolicyStale, and P still publishes the
// set it had, revision 3, with no revision written.
func TestThePublishedSetNeverMovesBackwards(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"catch_up_load", "partial_reread", "notified_peer_adoption"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			view := &policytest.StaleStore{Store: r.secrets}
			loader := r.loader
			loader.Store = view
			p, err := r.start(loader)
			if err != nil {
				t.Fatal(err)
			}
			r.retag("KEY", policy.TagTier, policy.TierHuman)
			mustRefresh(t, p)
			two, atTwo := r.head(), listings(t, r.secrets)
			r.retag("OTHER", policy.TagOwner, "bob@example.com")
			mustRefresh(t, p)
			three, published := r.head(), p.Get()
			if three.Revision <= two.Revision || published.Head.Revision != three.Revision {
				t.Fatalf("P publishes revision %d at head %d after revision %d; want it at the third revision", published.Head.Revision, three.Revision, two.Revision)
			}
			if _, err := r.st.Pool.Exec(t.Context(), `update policy_head set revision=$1, validated_revision=$1, validated_at=$2 where singleton`, two.Revision, two.ValidatedAt); err != nil {
				t.Fatal(err)
			}
			view.Listed, view.Described = atTwo, make(map[string]secretstore.Listing, len(atTwo))
			for _, ls := range atTwo {
				view.Described[ls.ID] = ls
			}
			revisions, rows := r.counts()
			lists := view.ListCount.Load()
			wantLists := int64(1)
			switch row {
			case "catch_up_load":
				err = p.CatchUp(policy.OneCatchUp(t.Context()))
			case "partial_reread":
				_, err = p.RefreshOne(t.Context(), "KEY")
			case "notified_peer_adoption":
				_, err = p.RefreshOne(t.Context(), "OTHER")
				wantLists = 0
			}
			if got := p.Get(); got != published || got.Secrets["OTHER"].Owner != "bob@example.com" {
				t.Fatalf("after revision %d was offered through the %s (%v), P publishes revision %d, OTHER owned by %s; want the set it had, revision %d, OTHER bob's", two.Revision, row, err, got.Head.Revision, got.Secrets["OTHER"].Owner, three.Revision)
			}
			if !errors.Is(err, policy.ErrPolicyStale) {
				t.Fatalf("revision %d offered through the %s = %v; want policy.ErrPolicyStale", two.Revision, row, err)
			}
			if got := view.ListCount.Load() - lists; got != wantLists {
				t.Fatalf("the %s listed the store %d times; want %d", row, got, wantLists)
			}
			requireCounts(t, r, revisions, rows)
		})
	}
}

// TestTheReadAnchorsHoldUnderABoundCurrent is TestRecentNamesExpireAfterListLag's bound
// counterpart: once a reread's local anchor has expired, a lagging listing that differs from the
// committed head on that source is re-described, so the current Describe answer stays, for a
// changed, added, removed and newly refused source alike, and the lagging load commits nothing.
func TestTheReadAnchorsHoldUnderABoundCurrent(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"changed", "added", "removed", "refused"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			l := r.loader
			l.Store = &policytest.StaleStore{Store: r.secrets, Listed: listings(t, r.secrets), Lag: policytest.ListLag}
			c, err := r.start(l)
			if err != nil {
				t.Fatal(err)
			}
			name := "KEY"
			switch row {
			case "changed":
				r.retag(name, policy.TagTier, policy.TierHuman)
			case "added":
				name = "NEW_KEY"
				r.secrets.Put(policytest.Secret(name, "ada@example.com", policy.TierAgent, "v"))
			case "removed":
				r.secrets.Delete(policytest.ID(name))
			case "refused":
				r.retag(name, policy.TagTier, "invalid")
			}
			mustReread(t, c, name)
			revisions, rows := r.counts()
			r.clock.Advance(policytest.ListLag + time.Second)
			mustRefresh(t, c)
			set := c.Get()
			secret, served := set.Secrets[name]
			_, refused := set.Refused[policytest.ID(name)]
			switch {
			case row == "changed" && (!served || secret.Tier != policy.TierHuman),
				row == "added" && !served,
				row == "removed" && (served || refused),
				row == "refused" && (served || !refused):
				t.Fatalf("after its anchor expired the lagging listing won for %s: served=%t refused=%t tier=%q", name, served, refused, secret.Tier)
			}
			requireCounts(t, r, revisions, rows)
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheRevisionHoldsEveryStoreFieldThePolicyReads(t *testing.T) {
	t.Parallel()
	testProviderKeyEvidence(t)
	tags := []string{"owner", "tier", "type", "kind", "max-grant", "default-grant", "github-owners", "requesters", "admin", "scopes", "judge", "guidance", "dispatch-project", "Dispatch_Project", "project-channels", "superseded-by", "proxy", "proxy-narrowed", "unrelated"}
	rows := append([]string{"id", "source", "key_reference", "on_key", "has_current_value", "unfilled", "created", "profile_generation", "file_digest", "configuration_digest", "value_version", "value_bytes", "value_read_failure", "pending_clock"}, tags...)
	for _, row := range rows {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			if row == "pending_clock" {
				waiting := policytest.Secret("KEY", "ada@example.com", policy.TierAgent, "")
				waiting.Tags[secretstore.CreateLabel] = "fixture"
				created := r.clock.Now()
				waiting.CreatedAt = &created
				r.secrets.Put(waiting)
			}
			ls := listings(t, r.secrets)
			l := r.loader
			source := &policytest.StaleStore{Store: r.secrets, Listed: ls}
			l.Store = source
			c, err := r.start(l)
			if err != nil {
				t.Fatal(err)
			}
			digest := c.Get().Head.SnapshotDigest
			next := append([]secretstore.Listing(nil), ls...)
			for i := range next {
				next[i].Tags = maps.Clone(next[i].Tags)
			}
			i := 0
			for j := range next {
				if next[j].ID == policytest.ID("KEY") {
					i = j
				}
			}
			target := &next[i]
			switch row {
			case "id":
				target.ID = policytest.ID("RENAMED")
			case "source":
				target.Source = "memory:other"
			case "key_reference":
				target.KeyReference = "another"
			case "on_key":
				target.OnKey = func(context.Context) (bool, error) { return false, nil }
			case "has_current_value":
				target.HasCurrentValue = false
			case "unfilled":
				target.Unfilled = true
			case "created":
				target.Created = r.clock.Now()
			case "profile_generation":
				l.Profiles = generation(t, 1, "")
			case "file_digest":
				l.Profiles = policytest.Profiles(t, `{"profiles":[]}`)
			case "configuration_digest":
				l.Configuration.SignInOff = true
			case "value_version":
				target.Version = "another-value-version"
			case "value_bytes":
				r.retag("KEY", "unrelated", "")
				s, _ := r.secrets.Get(policytest.ID("KEY"))
				s.Value = "changed"
				r.secrets.Put(s)
			case "value_read_failure":
				r.secrets.Fail("read", errors.New("fixture read failed"))
			case "pending_clock":
				r.clock.Advance(policy.PendingValueWindow)
			default:
				target.Tags[row] = "changed"
			}
			source.Listed = next
			source.Described = map[string]secretstore.Listing{}
			for _, entry := range next {
				source.Described[entry.ID] = entry
			}
			if row == "id" {
				source.Described[policytest.ID("KEY")] = secretstore.Listing{}
			}
			set, err := policy.LoaderOn(l, r.clock.Now).Load(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if row == "pending_clock" {
				id := policytest.ID("KEY")
				_, waited := c.Get().Pending[id]
				_, waits := set.Pending[id]
				refusal, refused := set.Refused[id]
				if !waited || waits || !refused || refusal.Reason != policy.ReasonNoCurrentValue {
					t.Fatalf("the clock's move past the pending window did not move KEY from waiting for its value to refused: waiting before %t, after %t; refused after %t %+v", waited, waits, refused, refusal)
				}
			}
			changed, err := policy.RevisionDigestForTest(l, set)
			if err != nil {
				t.Fatal(err)
			}
			wantChange := row != "value_version" && row != "value_bytes" && row != "value_read_failure" && row != "pending_clock"
			if (changed != digest) != wantChange {
				t.Fatalf("%s: identity changed=%t want=%t", row, changed != digest, wantChange)
			}
		})
	}
}

// TestAStrayCasedSourceKeepsTheSecretItsNameFoldsOnto: the store holds FOO's secret, foo, and a
// stray Foo, whose name under the prefix SlugToName reads as FOO and which is the slug of no name
// (NameOfSlug), so the policy refuses it name-malformed and serves FOO from foo. A bound load that
// describes the stray again, since its tags changed after the committed head (retagged) or it is
// gone from the store (deleted), still serves FOO, and the revision it commits holds FOO: what it
// describes of the stray touches no secret of the name the stray folds onto.
func TestAStrayCasedSourceKeepsTheSecretItsNameFoldsOnto(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"retagged", "deleted"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			r.secrets.Put(policytest.Secret("FOO", "ada@example.com", policy.TierAgent, "value"))
			stray := policytest.Secret("FOO", "ada@example.com", policy.TierAgent, "stray")
			stray.Name = policytest.Prefix + "Foo"
			r.secrets.Put(stray)
			c := r.current()
			if _, served := c.Get().Secrets["FOO"]; !served || c.Get().Refused[stray.Name].Reason != policy.ReasonNameMalformed {
				t.Fatalf("the first load serves FOO %t and refuses the stray %s for %q; want FOO served and the stray %s", served, stray.Name, c.Get().Refused[stray.Name].Reason, policy.ReasonNameMalformed)
			}
			switch row {
			case "retagged":
				stray.Tags["unrelated"] = "changed"
				r.secrets.Put(stray)
			case "deleted":
				r.secrets.Delete(stray.Name)
			}
			mustRefresh(t, c)
			if _, served := c.Get().Secrets["FOO"]; !served {
				t.Fatalf("after the load that described the stray %s again, FOO is not served; refused: %+v", stray.Name, c.Get().Refused)
			}
			var snapshot struct {
				Secrets map[string]json.RawMessage `json:"secrets"`
			}
			if err := json.Unmarshal(r.head().Snapshot, &snapshot); err != nil {
				t.Fatal(err)
			}
			if _, held := snapshot.Secrets["FOO"]; !held {
				t.Fatalf("the revision the load committed holds no FOO: %v", slices.Sorted(maps.Keys(snapshot.Secrets)))
			}
		})
	}
}

// countingRevisions is a policy.Revisions that counts its commits.
type countingRevisions struct {
	policy.Revisions
	commits atomic.Int64
}

func (r *countingRevisions) CommitPolicyRevision(ctx context.Context, candidate policyrev.Candidate) (policyrev.Head, error) {
	r.commits.Add(1)
	return r.Revisions.CommitPolicyRevision(ctx, candidate)
}

// TestABoundRereadCommitsAndPublishesOnlyWhatMoved: pod P, at the head, rereads KEY. Where KEY
// and the head are as P published them (unchanged), the reread commits nothing and publishes
// nothing. Where a peer's full load validated the same revision again since (validated_elsewhere),
// it commits nothing and publishes that head's new validation pair. Where KEY changed (changed),
// it commits once and publishes the revision it committed.
func TestABoundRereadCommitsAndPublishesOnlyWhatMoved(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"unchanged", "validated_elsewhere", "changed"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			revisions := &countingRevisions{Revisions: r.st}
			loader := r.loader
			loader.Revisions = revisions
			p, err := r.start(loader)
			if err != nil {
				t.Fatal(err)
			}
			published := p.Get()
			switch row {
			case "validated_elsewhere":
				r.clock.Advance(time.Minute)
				r.current()
			case "changed":
				r.retag("KEY", policy.TagTier, policy.TierHuman)
			}
			head := r.head()
			commits := revisions.commits.Load()
			mustReread(t, p, "KEY")
			commits = revisions.commits.Load() - commits
			got := p.Get()
			switch row {
			case "unchanged":
				if commits != 0 || got != published {
					t.Fatalf("a reread that changed nothing at the head committed %d times and published a new set %t; want no commit and no publish", commits, got != published)
				}
			case "validated_elsewhere":
				if commits != 0 || got == published || got.Head.Revision != head.Revision || !got.Head.ValidatedAt.Equal(head.ValidatedAt) || got.Head.ValidatedAt.Equal(published.Head.ValidatedAt) {
					t.Fatalf("a reread after a peer validated revision %d again at %s committed %d times and publishes revision %d validated at %s (new set %t); want no commit and that validation published", head.Revision, head.ValidatedAt, commits, got.Head.Revision, got.Head.ValidatedAt, got != published)
				}
			case "changed":
				after := r.head()
				if commits != 1 || got.Head.Revision != after.Revision || after.Revision == published.Head.Revision || got.Secrets["KEY"].Tier != policy.TierHuman {
					t.Fatalf("a reread of a changed KEY committed %d times and publishes revision %d with KEY's tier %q, the head at %d after %d; want one commit, published", commits, got.Head.Revision, got.Secrets["KEY"].Tier, after.Revision, published.Head.Revision)
				}
			}
		})
	}
}

// storeActivation is a policy.Activation on the store's policy_replicas, as the broker's is: it
// announces and withdraws its process's candidacy at its address, and each Wait marks entered and
// answers what release sends, or its context's end. waits is set for a process that starts above
// the head's generation: its row then names its generation with no served snapshot, and offers its
// load as the process's candidate. While withdrawFails is above zero, a withdrawal fails, as one
// that timed out behind a commit holding the head does, and counts it.
type storeActivation struct {
	st            *store.Store
	row           store.PolicyReplica
	waits         bool
	entered       chan struct{}
	release       chan error
	withdrawFails atomic.Int32
	holds         atomic.Int32
	announceFails error
}

func (a *storeActivation) Announce(ctx context.Context, candidacy policy.Candidacy) error {
	if a.holds.Add(-1) >= 0 {
		a.entered <- struct{}{}
		<-ctx.Done()
		return ctx.Err()
	}
	if a.announceFails != nil {
		return a.announceFails
	}
	row := a.row
	row.ProfileGeneration, row.ProfileFileDigest, row.ConfigurationDigest = candidacy.Generation, candidacy.ProfileFile, candidacy.Configuration
	if a.waits {
		row.PreparedGeneration, row.PreparedProfileFileDigest, row.PreparedConfigurationDigest, row.PreparedSnapshotDigest =
			candidacy.Generation, candidacy.ProfileFile, candidacy.Configuration, candidacy.Snapshot
	} else {
		row.SnapshotDigest = candidacy.Snapshot
	}
	err := a.st.BeatPolicyReplica(ctx, row)
	if errors.Is(err, store.ErrReplicaMissing) {
		_, err = a.st.RegisterPolicyReplica(ctx, row)
	}
	return err
}

func (a *storeActivation) Withdraw(ctx context.Context) error {
	if a.withdrawFails.Add(-1) >= 0 {
		return errors.New("the withdrawal timed out waiting for the head")
	}
	return a.st.WithdrawPolicyCandidacy(ctx, a.row.Process)
}

func (a *storeActivation) Wait(ctx context.Context, _ policy.Candidacy) error {
	select {
	case a.entered <- struct{}{}:
	default:
	}
	select {
	case err := <-a.release:
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// switchedStore answers as its Store does, counting each List, until off is set, and then refuses
// every List: a secret store that has stopped answering. While held is set, a List marks listing
// and waits for its context's end instead: a store that does not answer yet. While answerHeld is
// set, it answers as a store does that gives its last result (secretstore.HeldLister). onList, where
// it is set, runs in each List that answers; a test sets it while no List runs.
type switchedStore struct {
	secretstore.Store
	off, held, answerHeld atomic.Bool
	lists                 atomic.Int32
	listing               chan struct{}
	onList                func()
}

func (s *switchedStore) List(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, error) {
	if s.held.Load() {
		s.listing <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	if s.off.Load() {
		return nil, errors.New("the secret store does not answer")
	}
	s.lists.Add(1)
	if s.onList != nil {
		s.onList()
	}
	return s.Store.List(ctx, prefix, opts)
}

func (s *switchedStore) ListHeld(ctx context.Context, prefix string, opts secretstore.ReadOptions) ([]secretstore.Listing, bool, error) {
	listings, err := s.List(ctx, prefix, opts)
	return listings, s.answerHeld.Load(), err
}

// rollRig is a revisionRig whose database records a process of profile generation 1 at address a
// (a-old) and one at address b (b-old), neither of which holds a candidate, and which starts their
// replacements at generation 2 on switched. Its clock starts at the present, since an activation
// holds a candidate's age to the database's clock.
type rollRig struct {
	*revisionRig
	two      policy.Profiles
	booted   policyrev.Head
	switched *switchedStore
}

func newRollRig(t *testing.T) *rollRig {
	t.Helper()
	r := &rollRig{revisionRig: newRevisionRig(t), two: generation(t, 2, "")}
	r.clock = clocktest.New(time.Now().UTC().Truncate(time.Microsecond))
	r.switched = &switchedStore{Store: r.loader.Store, listing: make(chan struct{}, 1)}
	for _, process := range []*storeActivation{r.at("a-old", "https://a"), r.at("b-old", "https://b")} {
		old := r.loader
		old.Profiles, old.Activation = generation(t, 1, ""), process
		current, err := r.start(old)
		if err != nil {
			t.Fatal(err)
		}
		if current.Staged() {
			t.Fatal("a process of the head's generation is staged")
		}
		if err := current.Activate(t.Context(), t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	r.booted = r.head()
	return r
}

// at is a process at serves. Each row says that its process serves requests, which cmd/cipherd says
// only once Activate has returned: these tests are of the wait inside Activate, and the store's own
// tests hold an activation to a process that serves at each address.
func (r *rollRig) at(process, serves string) *storeActivation {
	return &storeActivation{st: r.st, entered: make(chan struct{}, 1), release: make(chan error, 1),
		row: store.PolicyReplica{Process: process, Serves: serves, Serving: true, LiveFor: time.Hour}}
}

// replacement is the loader of a process of generation 2 that takes part through activation.
func (r *rollRig) replacement(activation *storeActivation) policy.Loader {
	activation.waits = true
	loader := r.loader
	loader.Profiles, loader.Store, loader.Activation = r.two, r.switched, activation
	return loader
}

// stopOld takes both generation-1 processes off the inventory, as their clean stops do.
func (r *rollRig) stopOld() {
	r.t.Helper()
	for _, process := range []string{"a-old", "b-old"} {
		if err := r.st.EndPolicyReplica(r.t.Context(), process); err != nil {
			r.t.Fatal(err)
		}
	}
}

// activate runs the activation of the candidate current holds, at both addresses.
func (r *rollRig) activate(current *policy.Current) (policyrev.ActivationReceipt, error) {
	r.t.Helper()
	candidate, _, held := current.PreparedCandidate()
	if !held {
		r.t.Fatal("the process holds no candidate to activate")
	}
	receipt, _, err := r.st.ActivatePolicy(r.t.Context(), policytest.ActivationRequest(candidate, "https://a", "https://b"), candidate)
	return receipt, err
}

// requireRefused fails unless the activation of current's candidate is refused for each of lags,
// not for the process holder, which offers it, and leaves the head as it booted.
func (r *rollRig) requireRefused(current *policy.Current, holder string, lags ...string) {
	r.t.Helper()
	_, err := r.activate(current)
	if !errors.Is(err, policyrev.ErrActivationIncomplete) || strings.Contains(err.Error(), "process "+holder+" ") {
		r.t.Fatalf("activating what %s offers = %v; want %v, with %s not named", holder, err, policyrev.ErrActivationIncomplete, holder)
	}
	for _, lag := range lags {
		if !strings.Contains(err.Error(), lag) {
			r.t.Fatalf("activating what %s offers = %v; want it to name %q", holder, err, lag)
		}
	}
	if head := r.head(); head.Revision != r.booted.Revision || head.ProfileGeneration != 1 {
		r.t.Fatalf("a refused activation left the head at revision %d, generation %d; want revision %d at generation 1", head.Revision, head.ProfileGeneration, r.booted.Revision)
	}
}

// offers is the snapshot digest process's row offers as its candidate, and "" for none.
func (r *rollRig) offers(process string) string {
	r.t.Helper()
	var snapshot string
	if err := r.st.Pool.QueryRow(r.t.Context(), `select prepared_snapshot_digest from policy_replicas where process = $1`, process).Scan(&snapshot); err != nil {
		r.t.Fatalf("read %s's row: %v", process, err)
	}
	return snapshot
}

// awaitWait waits for a's process to enter its Wait, and fails if its Activate answers first.
func awaitWait(t *testing.T, what string, a *storeActivation, done chan error) {
	t.Helper()
	testwait.UntilBeforeAnswer(t, what, "Activate", done, func() (struct{}, bool) {
		return struct{}{}, len(a.entered) > 0
	})
	<-a.entered
}

// TestAProcessActivatesItsGenerationOnlyOnceEveryAddressHasOne: a process at address a and one at
// address b serve profile generation 1, each announced by its Activate. a's replacement starts at
// generation 2: its first load commits nothing and leaves it staged, its Get a set of no revision,
// the head at generation 1, and a Refresh before its offer prepares again rather than publish. Its
// Activate offers its prepared snapshot at a and waits, and from then on its Refresh refuses. An
// activation of that snapshot is refused, since both old processes hold no candidate and b has no
// process that does.
//
//   - cut_over: b's replacement offers the same snapshot at b and both old processes stop; then the
//     secret store stops answering. The activation counts both replacements, and each adopts the
//     head it left with no read of the store.
//   - won_before_withdraw: as cut_over, but a's Wait ends at its bound (context.DeadlineExceeded)
//     after the activation: a withdraws its offer, finds the head is the snapshot it holds, and
//     adopts it with no read of the store.
//   - withdrawn_while_preparing: with both old processes stopped, a's Wait ends at its bound, and a
//     withdraws its offer and then waits in its List. b keeps waiting, and the store refuses an activation of b's snapshot because a has no candidate.
//   - prepare_again: a's Wait ends at its bound, and a's replacement loads again and offers its
//     candidacy anew rather than refuse the start.
//   - stale: the clock passes policy.PrepareEvery before Activate, and a's replacement loads again
//     before it offers anything.
//   - stopped: a signal while a's replacement waits ends its Activate with ErrActivationStopped,
//     the head left as it was.
//   - stopped_before: a signal before Activate ends it at once, with nothing offered.
//   - no_activation: a Loader with no Activation is never staged, and NewCurrent fails with the
//     commit's refusal, policyrev.ErrActivationRequired.
func TestAProcessActivatesItsGenerationOnlyOnceEveryAddressHasOne(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"cut_over", "won_before_withdraw", "withdrawn_while_preparing", "prepare_again", "stale", "stopped", "stopped_before", "no_activation"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newRollRig(t)
			newA := r.at("a-new", "https://a")
			if row == "no_activation" {
				loader := r.replacement(newA)
				loader.Activation = nil
				if _, err := r.start(loader); !errors.Is(err, policyrev.ErrActivationRequired) {
					t.Fatalf("NewCurrent with no Activation = %v; want %v", err, policyrev.ErrActivationRequired)
				}
				return
			}
			currentA, err := r.start(r.replacement(newA))
			if err != nil {
				t.Fatal(err)
			}
			lists := r.switched.lists.Load()
			if err := currentA.Refresh(t.Context()); err != nil || !currentA.Staged() || currentA.Get() == nil || currentA.Get().Head.Revision != 0 || r.switched.lists.Load() != lists+1 {
				t.Fatalf("a's replacement's Refresh before its offer = %v, leaving staged %t, publishing %v, after %d Lists; want it staged, publishing a set of no revision, having listed once more",
					err, currentA.Staged(), currentA.Get(), r.switched.lists.Load()-lists)
			}
			if head := r.head(); head.Revision != r.booted.Revision || head.ProfileGeneration != 1 {
				t.Fatalf("a's replacement's NewCurrent left the head at revision %d, generation %d; want revision %d at generation 1", head.Revision, head.ProfileGeneration, r.booted.Revision)
			}
			until, signal := context.WithCancel(t.Context())
			defer signal()
			if row == "stopped_before" {
				signal()
				if err := currentA.Activate(t.Context(), until); !errors.Is(err, policy.ErrActivationStopped) {
					t.Fatalf("Activate signalled before it ran = %v; want %v", err, policy.ErrActivationStopped)
				}
				var rows int
				if err := r.st.Pool.QueryRow(t.Context(), `select count(*) from policy_replicas where process = 'a-new'`).Scan(&rows); err != nil || rows != 0 {
					t.Fatalf("Activate signalled before it ran wrote %d rows, %v; want none", rows, err)
				}
				return
			}
			if row == "stale" {
				r.clock.Advance(policy.PrepareEvery)
			}
			lists = r.switched.lists.Load()
			doneA := make(chan error, 1)
			go func() { doneA <- currentA.Activate(t.Context(), until) }()
			awaitWait(t, "a's replacement's Activate to wait", newA, doneA)
			if listed := r.switched.lists.Load() - lists; row == "stale" && listed != 1 || row != "stale" && listed != 0 {
				t.Fatalf("a's replacement listed %d times before its first offer; want %d", listed, map[bool]int{true: 1}[row == "stale"])
			}
			if !errors.Is(currentA.Refresh(t.Context()), policy.ErrPolicyStale) {
				t.Fatalf("a's replacement's Refresh once its offer has begun did not refuse")
			}
			offered := r.offers("a-new")
			r.requireRefused(currentA, "a-new", "process a-old ", "process b-old ", "https://b: no process of this candidate")
			switch row {
			case "stopped":
				signal()
				if err := testwait.Receive(t, "Activate's answer", doneA); !errors.Is(err, policy.ErrActivationStopped) {
					t.Fatalf("Activate signalled while it waited = %v; want %v", err, policy.ErrActivationStopped)
				}
				if head := r.head(); head.Revision != r.booted.Revision {
					t.Fatalf("a stopped activation left the head at revision %d; want %d", head.Revision, r.booted.Revision)
				}
				return
			case "prepare_again", "stale":
				if row == "prepare_again" {
					newA.release <- context.DeadlineExceeded
					awaitWait(t, "a's replacement to load again and wait anew", newA, doneA)
				}
				if got := r.offers("a-new"); got != offered || offered == "" {
					t.Fatalf("a's replacement offers snapshot %q after loading again over an unchanged store; want %q", got, offered)
				}
				signal()
				testwait.Receive(t, "Activate's answer", doneA)
				return
			}

			newB := r.at("b-new", "https://b")
			currentB, err := r.start(r.replacement(newB))
			if err != nil {
				t.Fatal(err)
			}
			untilB, signalB := context.WithCancel(t.Context())
			defer signalB()
			doneB := make(chan error, 1)
			go func() { doneB <- currentB.Activate(t.Context(), untilB) }()
			awaitWait(t, "b's replacement's Activate to wait", newB, doneB)
			if got := r.offers("b-new"); got != offered {
				t.Fatalf("b's replacement offers snapshot %s; want a's %s, both loads having read one store", got, offered)
			}
			r.stopOld()
			if row == "withdrawn_while_preparing" {
				r.switched.held.Store(true)
				newA.release <- context.DeadlineExceeded
				testwait.Receive(t, "a's replacement's List after it withdrew", r.switched.listing)
				if got := r.offers("a-new"); got != "" {
					t.Fatalf("a's replacement offers %q while it lists again; want its offer withdrawn", got)
				}
				r.requireRefused(currentB, "b-new", "process a-new ", "https://a: no process of this candidate")
				select {
				case err := <-doneB:
					t.Fatalf("b's replacement's Activate answered before a commit: %v", err)
				default:
				}
				signal()
				signalB()
				testwait.Receive(t, "a's replacement's Activate", doneA)
				testwait.Receive(t, "b's replacement's Activate", doneB)
				return
			}
			r.switched.off.Store(true)
			receipt, err := r.activate(currentA)
			if err != nil || len(receipt.Processes) != 2 {
				t.Fatalf("the activation both replacements offer = %+v, %v; want it committed, counting the two", receipt, err)
			}
			newB.release <- nil
			if err := testwait.Receive(t, "b's replacement's Activate", doneB); err != nil {
				t.Fatalf("b's replacement's Activate with the store not answering = %v; want the head adopted", err)
			}
			if row == "won_before_withdraw" {
				newA.release <- context.DeadlineExceeded
			} else {
				newA.release <- nil
			}
			if err := testwait.Receive(t, "a's replacement's Activate", doneA); err != nil {
				t.Fatalf("a's replacement's Activate with the store not answering = %v; want the head adopted", err)
			}
			head := r.head()
			for name, current := range map[string]*policy.Current{"a": currentA, "b": currentB} {
				if head.ProfileGeneration != 2 || head.SnapshotDigest != offered || head.Revision != receipt.Revision || current.Get().Head.Revision != head.Revision || current.Staged() {
					t.Fatalf("%s's replacement publishes revision %d (staged %t) and the head is revision %d at generation %d; want it publishing the activation's revision %d, of generation 2 and snapshot %s",
						name, current.Get().Head.Revision, current.Staged(), head.Revision, head.ProfileGeneration, receipt.Revision, offered)
				}
			}
		})
	}
}

// TestAStagedProcessOffersAndCommitsOnlyWhatItCanStandBehind: as in
// TestAProcessActivatesItsGenerationOnlyOnceEveryAddressHasOne, a and b serve generation 1 and a's
// replacement at generation 2 is staged and offers its snapshot.
//
//   - withdraw_fails: b's replacement offers the same snapshot and both old processes stop. a's
//     Wait ends at its bound, its withdrawal fails as one that timed out behind a commit does, and
//     the store stops answering Lists. a keeps its candidate and pauses policy.RetryWithdraw; the
//     activation counts the offer a could not take back; once the pause ends, a withdraws, finds
//     the snapshot it holds has won, and adopts it with no List.
//   - held_catch_up: a's catch-up Refresh before its offer gets the store's last result, no full
//     load; Activate loads again before it offers anything, so it never offers a candidate the
//     store would refuse to activate.
//   - expires_waiting_for_lock: the activation has committed, and a peer has committed a later
//     revision of generation 2 since, so a loads again and commits what it finds, as every load of
//     an active generation does. That commit waits for the head, which the test holds for update,
//     until a's load turns policy.PrepareEvery old: it is rolled back, and once the head is let go a
//     loads again and commits that load, whose listing alone validates the head.
//   - expires_before_its_offer: a's Announce waits, as it does while the replica registration is blocked, until a's load turns policy.PrepareEvery old: a records no offer of that load, and
//     loads again before it announces anything.
//   - offer_not_recorded: the write of a's offer ends at a time limit of its own, as it does on a
//     store that does not answer: Activate fails with that error and loads nothing.
func TestAStagedProcessOffersAndCommitsOnlyWhatItCanStandBehind(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"withdraw_fails", "held_catch_up", "expires_waiting_for_lock", "expires_before_its_offer", "offer_not_recorded"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newRollRig(t)
			newA := r.at("a-new", "https://a")
			currentA, err := r.start(r.replacement(newA))
			if err != nil {
				t.Fatal(err)
			}
			if row == "held_catch_up" {
				r.switched.answerHeld.Store(true)
				if err := currentA.Refresh(t.Context()); err != nil {
					t.Fatal(err)
				}
				r.switched.answerHeld.Store(false)
			}
			until, signal := context.WithCancel(t.Context())
			defer signal()
			lists := r.switched.lists.Load()
			switch row {
			case "expires_before_its_offer":
				newA.holds.Store(1)
			case "offer_not_recorded":
				newA.announceFails = fmt.Errorf("record the offer: %w", context.DeadlineExceeded)
				refused := make(chan error, 1)
				go func() { refused <- currentA.Activate(t.Context(), until) }()
				if err := testwait.Receive(t, "Activate to refuse the start", refused); !errors.Is(err, newA.announceFails) {
					t.Fatalf("Activate whose offer could not be recorded = %v; want %v", err, newA.announceFails)
				}
				if listed := r.switched.lists.Load() - lists; listed != 0 {
					t.Fatalf("a's replacement listed %d times after its offer could not be recorded; want its start refused", listed)
				}
				return
			}
			doneA := make(chan error, 1)
			go func() { doneA <- currentA.Activate(t.Context(), until) }()
			if row == "expires_before_its_offer" {
				awaitWait(t, "a's replacement's Announce to wait", newA, doneA)
				r.clock.Advance(policy.PrepareEvery - time.Nanosecond)
				var rows int
				if err := r.st.Pool.QueryRow(t.Context(), `select count(*) from policy_replicas where process = 'a-new'`).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				if listed := r.switched.lists.Load() - lists; rows != 0 || listed != 0 {
					t.Fatalf("a's replacement wrote %d rows and listed %d times while its Announce waited; want neither", rows, listed)
				}
				r.clock.Advance(time.Nanosecond)
				awaitWait(t, "a's replacement to load again and offer", newA, doneA)
				if listed := r.switched.lists.Load() - lists; listed != 1 || r.offers("a-new") == "" {
					t.Fatalf("a's replacement listed %d times before its first offer; want one load after the first turned old", listed)
				}
				signal()
				testwait.Receive(t, "a's replacement's Activate", doneA)
				return
			}
			awaitWait(t, "a's replacement's Activate to wait", newA, doneA)
			offered := r.offers("a-new")
			if row == "held_catch_up" {
				if listed := r.switched.lists.Load() - lists; listed != 1 || offered == "" {
					t.Fatalf("a's replacement listed %d times before its first offer, of snapshot %q; want one full load first", listed, offered)
				}
				signal()
				testwait.Receive(t, "a's replacement's Activate", doneA)
				return
			}
			r.stopOld()

			if row == "expires_waiting_for_lock" {
				candidate, _, _ := currentA.PreparedCandidate()
				atB := r.at("b-new", "https://b")
				atB.waits = true
				if err := atB.Announce(t.Context(), policy.Candidacy{Generation: candidate.ProfileGeneration, ProfileFile: candidate.ProfileFileDigest,
					Configuration: candidate.ConfigurationDigest, Snapshot: candidate.SnapshotDigest}); err != nil {
					t.Fatal(err)
				}
				if _, err := r.activate(currentA); err != nil {
					t.Fatal(err)
				}
				ofTwo := r.loader
				ofTwo.Profiles = r.two
				peer, err := r.start(ofTwo)
				if err != nil {
					t.Fatal(err)
				}
				r.retag("KEY", policy.TagTier, policy.TierHuman)
				mustRefresh(t, peer)
				moved := r.head()
				r.retag("OTHER", policy.TagOwner, "bob@example.com")

				holder, err := r.st.Pool.Begin(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = holder.Rollback(context.WithoutCancel(t.Context())) }()
				locked := make(chan error, 1)
				r.switched.onList = func() {
					r.switched.onList = nil
					_, err := holder.Exec(t.Context(), `select from policy_head where singleton for update`)
					locked <- err
				}
				newA.release <- nil
				if err := testwait.Receive(t, "the head to be held while a's replacement lists", locked); err != nil {
					t.Fatal(err)
				}
				storetest.AwaitLockWaiters(t, r.st.Pool, holder, 1)
				lists = r.switched.lists.Load()
				r.clock.Advance(policy.PrepareEvery)
				testwait.Until(t, "a's expired commit to give up the head's lock", func() (int, bool) {
					var waiting int
					if err := r.st.Pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname = current_database() and wait_event_type = 'Lock' and query like '%for update%'`).Scan(&waiting); err != nil {
						t.Fatal(err)
					}
					return waiting, waiting == 0
				})
				if err := holder.Rollback(t.Context()); err != nil {
					t.Fatal(err)
				}
				if err := testwait.Receive(t, "a's replacement's Activate", doneA); err != nil {
					t.Fatalf("a's replacement's Activate once the head was let go = %v; want its next load committed", err)
				}
				if listed := r.switched.lists.Load() - lists; listed != 1 {
					t.Fatalf("a's replacement listed %d times after its expired commit; want one load before it commits again", listed)
				}
				if head := r.head(); head.Revision != moved.Revision+1 || !head.ValidatedAt.Equal(r.clock.Now()) || currentA.Get().Head.Revision != head.Revision {
					t.Fatalf("the head is revision %d validated at %s and a's replacement publishes %d; want revision %d, validated by the listing that began at %s, published",
						head.Revision, head.ValidatedAt, currentA.Get().Head.Revision, moved.Revision+1, r.clock.Now())
				}
				return
			}

			newB := r.at("b-new", "https://b")
			currentB, err := r.start(r.replacement(newB))
			if err != nil {
				t.Fatal(err)
			}
			doneB := make(chan error, 1)
			go func() { doneB <- currentB.Activate(t.Context(), t.Context()) }()
			awaitWait(t, "b's replacement's Activate to wait", newB, doneB)
			newA.withdrawFails.Store(1)
			r.switched.held.Store(true)
			newA.release <- context.DeadlineExceeded
			pause := testwait.Until(t, "a's replacement to pause after its failed withdrawal", func() (time.Time, bool) {
				var at time.Time
				found := false
				r.clock.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
					for _, deadline := range armed {
						if !deadline.After(now.Add(policy.RetryWithdraw)) {
							at, found = deadline, true
							break
						}
					}
					return now, false
				})
				return at, found
			})
			if _, err := r.activate(currentB); err != nil {
				t.Fatalf("the activation while a's replacement has not taken its offer back = %v; want it to count that offer", err)
			}
			newB.release <- nil
			if err := testwait.Receive(t, "b's replacement's Activate", doneB); err != nil {
				t.Fatalf("b's replacement's Activate = %v; want the head adopted", err)
			}
			r.clock.Set(pause)
			if err := testwait.Receive(t, "a's replacement's Activate", doneA); err != nil {
				t.Fatalf("a's replacement's Activate after its failed withdrawal = %v; want the snapshot it holds adopted", err)
			}
			if len(r.switched.listing) != 0 {
				t.Fatalf("a's replacement listed the store after its withdrawal failed; want it to keep its candidate")
			}
			if head := r.head(); head.SnapshotDigest != offered || currentA.Get().Head.Revision != head.Revision || currentA.Staged() {
				t.Fatalf("a's replacement publishes revision %d (staged %t); the head is revision %d of snapshot %s; want a publishing the head of snapshot %s",
					currentA.Get().Head.Revision, currentA.Staged(), head.Revision, head.SnapshotDigest, offered)
			}
		})
	}
}
