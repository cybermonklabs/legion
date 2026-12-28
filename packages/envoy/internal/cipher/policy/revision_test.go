package policy_test

import (
	"cmp"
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
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/cipher/cedarsource"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/groups/groupstest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policygate"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess"
	"github.com/sjawhar/envoy/internal/cipher/projectaccess/projectaccesstest"
	"github.com/sjawhar/envoy/internal/cipher/proof"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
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

// raise is start for a loader whose generation may be above the head's. No load raises a generation, so
// that one is activated first, on loader as it stands (policytest.ActivateLoader), and what the
// activation refuses is raise's error.
func (r *revisionRig) raise(loader policy.Loader) (*policy.Current, error) {
	if err := policytest.ActivateLoader(r.t.Context(), loader, r.st, r.clock); err != nil {
		return nil, err
	}
	return r.start(loader)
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
	return policytest.Profiles(t, generationFile(n, entries))
}

// converting is generation's file with the policy_store statement that moves apps, every GitHub App the
// deployment stores: a load that raises to it converts them.
func converting(t *testing.T, n int64, entries string, apps ...string) policy.Profiles {
	return policytest.Profiles(t, policytest.PolicyStore(generationFile(n, entries), apps...))
}

func generationFile(n int64, entries string) string {
	return fmt.Sprintf(`{"generation":%d,"profiles":[%s],"kinds":%s}`, n, entries, policytest.Kinds)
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
	decision, err := follower.Get().Evaluate("KEY", policy.Requester{Operator: "ada@example.com"}, policy.Lifetime{})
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
			r.converts = c.converts != ""
			fileAt := func(n int64) policy.Profiles {
				if r.converts {
					return converting(t, n, c.profiles, c.converts)
				}
				return generation(t, n, c.profiles)
			}
			gen := r.head().ProfileGeneration + 1
			settings := with(deploymentSettings, c.base)
			old := r.deploy(settings, fileAt(gen))
			r.loader = old.loader
			first := policytest.Bound(t, old.loader, r.st, r.clock)
			if got := c.outcome(first, old); got != c.old {
				t.Fatalf("under the first process the outcome is %q, want %q", got, c.old)
			}
			settings = with(settings, c.change)
			if _, err := r.start(r.deploy(settings, fileAt(gen)).loader); !errors.Is(err, policyrev.ErrConfiguration) {
				t.Fatalf("configuration conflict started: %v", err)
			}
			changed := r.deploy(settings, fileAt(gen+1))
			activated := policytest.Bound(t, changed.loader, r.st, r.clock)
			if activated.Get().Head.ConfigurationDigest == first.Get().Head.ConfigurationDigest {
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
	// converts is whether the case converts (configurationCase.converts), read by deploy, which
	// builds each process before the case's outcome runs.
	converts bool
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
	// secretsStore, not secrets or store: both are imported packages of this file, and a local of
	// either name hides one from whoever next needs it here.
	var secretsStore secretstore.Store
	switch inputs.Secrets.Store() {
	case memory.Name:
		secretsStore = r.secrets
	case awsstore.Name:
		secretsStore = awsstore.Store{Client: r.aws, KMS: r.aws, KeyARN: inputs.Secrets.KeySelection()}
	default:
		r.t.Fatalf("no fixture of the store %s", inputs.Secrets.Store())
	}
	if inputs.ProjectAccessURL != "" {
		d.projects = projectaccess.New(inputs.ProjectAccessURL, r.dispatch.Account, nil)
	}
	d.loader = policy.Loader{Revisions: r.st, Configuration: inputs.Configuration, Store: secretsStore, Profiles: profiles}
	if r.converts {
		// A converting deployment, as the boot builds one: the real Source over the rig's
		// database, with the conversion's own settings inputs. The app-field permits it writes
		// are what answer the old github_app field now that no serving decision reads the
		// settings that used to (requests' gitHubAppFieldAnswer).
		source := &cedarsource.Source{
			DB: r.st.Pool, Secrets: secretsStore, Configuration: inputs.Configuration, Profiles: profiles,
			Owners: func() (map[string]string, error) { return map[string]string{"APP_KEY": "ada@example.com"}, nil },
			Legacy: config.LegacyGitHubInputs{
				FieldRequesters: inputs.Configuration.GitHubAppFieldRequesters,
				FieldSecrets:    inputs.Configuration.GitHubAppFieldSecrets,
			},
			Evidence: func(context.Context) (cedarsource.Evidence, error) { return cedarsource.Evidence{}, nil },
			Gate: func(context.Context, policygate.Inputs, bool) (policygate.Report, error) {
				return policygate.Report{}, nil
			},
		}
		d.loader.Policies, d.loader.Converted = source, source.Converted
	}
	return d
}

// machine is the request machine d's process runs over current, as cmd/cipherd wires it: its
// service bindings and its project-access client. Every setting of the policy configuration, and
// the secret store, it reads off the set it decides under.
func (r *configurationRig) machine(current *policy.Current, d deployment) *requests.Machine {
	return &requests.Machine{
		Store: r.st, Policy: current, Clock: r.clock, PendingTTL: 24 * time.Hour,
		Audience: "https://revision-broker.example", Skew: time.Minute, Replay: (&enroll.Service{Store: r.st}).Replay,
		Subjects: ciphertest.Identities(r.t), ServicesByAccount: d.inputs.ServicesByAccount, Projects: d.projects,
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

// appFieldPermitted fails unless an app-field permit of the policy store answers ada for name at
// once, and names a policy the conversion wrote. The grant the github_switch row expects must
// rest on that permit: no serving decision reads the settings that used to grant the old field,
// and a passing request cannot show by itself which path answered it.
func (r *configurationRig) appFieldPermitted(c *policy.Current, name string) {
	r.t.Helper()
	set := c.Get()
	if !set.CedarDecides(name) {
		r.t.Fatalf("%s is not decided by the policy store, so no app-field permit of it can answer the field", name)
	}
	decision, err := set.Policies().Decide(policy.ActionAppField, name, policy.Requester{Person: true, Operator: "ada@example.com"},
		policy.Lifetime{Seconds: 60}, policy.Target{}, false, set.Groups())
	if err != nil || decision.Outcome != policy.Automatic {
		r.t.Fatalf("the app-field decision of %s for ada = %+v, %v; want it answered at once", name, decision, err)
	}
	if !slices.ContainsFunc(decision.Policies, func(id string) bool { return strings.Contains(id, "/app-field/") }) {
		r.t.Fatalf("the app-field decision of %s names %v; want a permit the conversion wrote", name, decision.Policies)
	}
}

// unconverted fails unless c serves a set that has converted nothing, under a head of the
// descriptor version the release before this one writes (policytest.MainDescriptorVersion). The
// github_requesters and github_secrets rows rest on both: BROKER_GITHUB_APP_FIELD_REQUESTERS and
// BROKER_GITHUB_APP_FIELD_SECRETS answer the field only while the set is unconverted (requests'
// unconvertedField), and they move the configuration's digest only at a version that holds them,
// which version 3 does not. So each of those rows stands on the side where the settings still
// answer, and it fails here, naming why, if it came to stand on the other side.
func (r *configurationRig) unconverted(c *policy.Current) {
	r.t.Helper()
	set := c.Get()
	if !set.Unconverted() {
		r.t.Fatal("the set has converted; this row holds the github_app field to the settings, which answer it only while the store is unconverted")
	}
	if set.Head.DescriptorVersion != policytest.MainDescriptorVersion {
		r.t.Fatalf("the head is of descriptor version %d; this row's settings are members of version %d, the version an unconverted store keeps, and not of version 3",
			set.Head.DescriptorVersion, policytest.MainDescriptorVersion)
	}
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
	// converts is the one GitHub App the case stores, where each of its processes carries a policy
	// store and its profiles file converts that App into it, which a case whose outcome rests on a
	// converted permit needs (github_switch); "" where the case converts nothing.
	converts string
	outcome  func(*policy.Current, deployment) string
	old, new string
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
			profiles: policytest.AppProfile("APP_KEY"), converts: "APP_KEY",
			outcome: func(c *policy.Current, d deployment) string {
				if !d.inputs.Configuration.GitHubAppFieldOff {
					r.appFieldPermitted(c, "APP_KEY")
				}
				return r.narrowed(r.machine(c, d))
			},
			old: "granted", new: "refused by BROKER_GITHUB_APP_FIELD=off"}
	}},
	{"github_requesters", func(r *configurationRig) configurationCase {
		r.secrets.Put(policytest.TypeSecret("APP_KEY", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
		return configurationCase{base: map[string]string{"BROKER_GITHUB_APP_FIELD_SECRETS": "APP_KEY"}, change: map[string]string{"BROKER_GITHUB_APP_FIELD_REQUESTERS": "ada@example.com"},
			profiles: policytest.AppProfile("APP_KEY"),
			outcome: func(c *policy.Current, d deployment) string {
				r.unconverted(c)
				return r.narrowed(r.machine(c, d))
			},
			old: "refused by BROKER_GITHUB_APP_FIELD_REQUESTERS", new: "granted"}
	}},
	{"github_secrets", func(r *configurationRig) configurationCase {
		r.secrets.Put(policytest.TypeSecret("APP_KEY", "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
		return configurationCase{change: map[string]string{"BROKER_GITHUB_APP_FIELD_SECRETS": "APP_KEY"},
			profiles: policytest.AppProfile("APP_KEY"),
			outcome: func(c *policy.Current, d deployment) string {
				r.unconverted(c)
				return r.narrowed(r.machine(c, d))
			},
			old: "refused by BROKER_GITHUB_APP_FIELD_SECRETS", new: "granted"}
	}},
	{"azure_login_secret", func(r *configurationRig) configurationCase {
		r.secrets.Put(policytest.TypeSecret("AZURE_KEY", "ada@example.com", policy.TierAgent, policy.TypeAzureLogin, policytest.TypeValue(policy.TypeAzureLogin)))
		return configurationCase{change: map[string]string{"BROKER_AZURE_LOGIN_SECRET": "AZURE_KEY"},
			outcome: func(c *policy.Current, d deployment) string { return r.azureReleased(r.machine(c, d)) },
			old:     "past the gate", new: "refused: a person's approval"}
	}},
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
// is a head that moves again during the catch-up's listing (catchup_head_moves), which leaves P at the head
// that load began from.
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
			before := r.head()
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
				if live := p.Get().Head.Revision; !errors.Is(err, policy.ErrPolicyStale) || live != before.Revision {
					t.Fatalf("overlapping catch-up = %v, and P publishes revision %d; want it refused, and P at %d, the head its load began from", err, live, before.Revision)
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
}

func (a *storeActivation) Announce(ctx context.Context, candidacy policy.Candidacy) error {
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
//     withdraws its offer and then waits in its List. b's own commit cannot raise the generation, so
//     b waits anew, and an activation of b's snapshot is refused for a.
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
				newB.release <- nil
				awaitWait(t, "b's replacement's commit to be refused and its Activate to wait anew", newB, doneB)
				r.requireRefused(currentB, "b-new", "process a-new ", "https://a: no process of this candidate")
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
func TestAStagedProcessOffersAndCommitsOnlyWhatItCanStandBehind(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"withdraw_fails", "held_catch_up", "expires_waiting_for_lock"} {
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
			doneA := make(chan error, 1)
			go func() { doneA <- currentA.Activate(t.Context(), until) }()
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

// configurationDigest is the digest of the rig's policy configuration at the head's descriptor
// version, which a raise that converts nothing keeps.
func (r *revisionRig) configurationDigest(t *testing.T) string {
	t.Helper()
	_, digest, err := r.loader.Configuration.DescriptorOf(r.head().DescriptorVersion)
	if err != nil {
		t.Fatal(err)
	}
	return digest
}

// heldPolicies is the rows the policy store holds at revision, read back through the Source a
// broker reads them with, and heldDigest their identity.
func heldPolicies(t *testing.T, r *revisionRig, revision int64) policy.CredentialPolicies {
	t.Helper()
	held, err := (&cedarsource.Source{DB: r.st.Pool}).At(t.Context(), revision)
	if err != nil {
		t.Fatalf("read the rows at revision %d: %v", revision, err)
	}
	return held
}

func heldDigest(t *testing.T, r *revisionRig, revision int64) string {
	t.Helper()
	return heldPolicies(t, r, revision).Digest()
}

// TestPolicyChangeCandidateMatchesTheLoadsIdentity: the candidate a change of the policy store
// alone commits ((*policy.Current).PolicyChangeCandidate) carries, for one content, the snapshot
// digest a full load of that same content commits, and a process at the earlier head then adopts
// the committed change by reading the policy store alone — no listing of the secret store, so a
// policy change costs no replica a full load (AtHeadRevision).
//
// The two digests are byte-identical because the candidate is built by the function a load builds
// its own with (revisionCandidate), over this process's own raw set, and is cross-checked against
// what the head's own sources give. Its control is the mutant
// policy/testdata/mutants/policy-change-candidate-drifts.patch, which gives that cross-check a
// literal of its own with the cedar member left out: under it the two disagree, the candidate is
// refused, and this test fails at its first step. Under policy-recorded-rows-left-out.patch, beside it, the
// adoption lists the store.
func TestPolicyChangeCandidateMatchesTheLoadsIdentity(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	view := &policytest.StaleStore{Store: r.secrets}
	loader := storeBrokerLoader(t, r, converting(t, 1, policytest.AppProfile(convertedApp), convertedApp))
	loader.Store = view
	c, err := policy.NewCurrentOn(t.Context(), loader, 24*time.Hour, r.clock)
	if err != nil {
		t.Fatalf("the converting load: %v", err)
	}
	head := r.head()
	if head.Revision == 0 {
		t.Fatal("the converting load committed no revision")
	}
	same, err := c.PolicyChangeCandidate(t.Context(), head, heldPolicies(t, r, head.Revision))
	if err != nil {
		t.Fatal(err)
	}
	if same.SnapshotDigest != head.SnapshotDigest {
		t.Fatalf("the candidate for the head's own rows = %s; the load committed %s. One function builds both, so for one content they are one digest", same.SnapshotDigest, head.SnapshotDigest)
	}
	// A change of the policy store alone, through its own write path: one more permit, no secret
	// moved and no secret listed.
	next := applyPut(t, r, policyrev.Rows{Policies: []policyrev.PolicyRow{{
		ID: "owner/" + convertedApp + "/use/" + convertedApp + "/2", Effect: "permit", Credentials: []string{convertedApp},
		Text: `permit (principal in Person::"bob@example.com", action == Action::"use", resource == Profile::"` + convertedApp + `") when { context.decision == "automatic" };`,
	}}})
	if next.SnapshotDigest == head.SnapshotDigest {
		t.Fatalf("a change of the policy rows left the snapshot digest at %s; a revision that holds other rows is another revision", head.SnapshotDigest)
	}
	if next.Revision <= head.Revision {
		t.Fatalf("the policy change committed revision %d over %d", next.Revision, head.Revision)
	}
	listed := view.ListCount.Load()
	set, err := c.AtHeadRevision(t.Context())
	if err != nil {
		t.Fatalf("AtHeadRevision after the policy change: %v", err)
	}
	if set.Head.Revision != next.Revision {
		t.Fatalf("AtHeadRevision published revision %d; want the committed %d", set.Head.Revision, next.Revision)
	}
	if moved := view.ListCount.Load() - listed; moved != 0 {
		t.Fatalf("adopting the policy change listed the secret store %d times; a change no listing can see is adopted from the policy store alone", moved)
	}
}

// convertedApp is the GitHub App credential a rig converts: ada's own, agent tier, served by a
// profile of its own name, as the broker serves every uppercase App it releases.
const convertedApp = "GITHUB_APP_ADA"

// releaseOutcome is what a release of g through m reached: "policy passed" where every check of
// the release let it through and only the mint stopped it, this rig wiring no GitHub App minter;
// and "ended: <why>" where a check of the release refused the grant. Any other error fails t.
func releaseOutcome(t *testing.T, m *requests.Machine, g heldGrant) string {
	t.Helper()
	_, err := m.Values(t.Context(), g.id, g.enrollment, requests.ReleaseCall{})
	switch {
	case err != nil && strings.Contains(err.Error(), "no token minter"):
		return "policy passed"
	case errors.Is(err, requests.ErrGrantNotLive):
		return "ended: " + err.Error()
	}
	t.Fatalf("the release of %s = %v; want the mint, which every policy check of the release runs before", g.id, err)
	return ""
}

// preConversionGrant is a rig whose App is served from the profiles file, with one live grant of
// it that a release has already carried through every policy check. It answers the rig, the grant
// and the loader the conversion reads.
func preConversionGrant(t *testing.T) (*revisionRig, heldGrant, policy.Loader) {
	t.Helper()
	r := newRevisionRig(t)
	r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	r.loader.Profiles = generation(t, 1, policytest.AppProfile(convertedApp))
	before, err := r.start(r.loader)
	if err != nil {
		t.Fatalf("the load before the conversion: %v", err)
	}
	m := r.machineOf(before)
	enrollment, key := ciphertest.InsertSession(t, r.st.Pool, "ada@example.com")
	request, err := m.Create(t.Context(), ciphertest.Principal(t, m, enrollment), r.signed(m, key, convertedApp), "")
	if err != nil || request.State != "granted" || request.GrantID == nil {
		t.Fatalf("Create(%s) before the conversion = %+v, %v; want a grant at once", convertedApp, request, err)
	}
	g := heldGrant{id: *request.GrantID, enrollment: enrollment}
	if got := releaseOutcome(t, m, g); got != "policy passed" {
		t.Fatalf("the release before the conversion = %q; the test rests on this grant releasing before anything is converted", got)
	}
	return r, g, r.loader
}

// TestPreConversionGrantCedarRelease: a grant of a GitHub App profile issued through
// requests.Machine before the github-apps conversion commits is released through
// requests.Machine.Values after that conversion commits, after the converted entry leaves the
// profiles file, and after a freshly constructed loader reads the policy store alone. The grant's
// own id carries through all three — every release below names g.id — and the release is driven
// through the machine, never compared as a digest.
//
// It runs on the production path: storeBroker builds the real cedarsource.Source over the rig's
// database, so the conversion's rows are written by the commit and read back through
// store.ReadPolicyRows, and each call constructs the loader and the Current anew, so the third
// load is a restarted process rather than a reread of the second. The generations follow the
// documented rollout — the conversion commits at the raise, and the converted entries leave the
// file at the raise after it.
//
// The authorized path is shown on every side: the grant releases before the conversion
// (preConversionGrant), after it, and after the entries are gone. The control is the last load
// with no policy store behind it: with the entries gone and nothing to serve them from, the same
// release stops passing, which is what shows the release above is carried by the rows and not by
// anything left in the file.
//
// What it does not prove: this rig wires no GitHub App minter, so a passing release stops at the
// mint and releaseOutcome reads "policy passed" rather than "token minted". Every check the test
// is about — the chain, stillAllowed's Cedar evaluation, OverMaxGrant, the ProfileDigest
// comparison, kindLost — runs before that point.
func TestPreConversionGrantCedarRelease(t *testing.T) {
	t.Parallel()
	r, g, _ := preConversionGrant(t)
	converted := storeBroker(t, r, converting(t, 2, policytest.AppProfile(convertedApp), convertedApp))
	if converted.Get().Head.Revision <= 1 {
		t.Fatalf("the converting load published revision %d; want the revision its conversion committed", converted.Get().Head.Revision)
	}
	if got := releaseOutcome(t, r.machineOf(converted), g); got != "policy passed" {
		t.Fatalf("the release after the conversion = %q; the same grant must release on the converted rows", got)
	}
	restarted := storeBroker(t, r, generation(t, 3, ""))
	if got := releaseOutcome(t, r.machineOf(restarted), g); got != "policy passed" {
		t.Fatalf("the release after the converted entries left the file = %q; grant %s must survive the conversion, the deletion and a fresh load", got, g.id)
	}
	control, err := r.raise(policytest.Bind(withProfiles(policytest.Loader(r.secrets), generation(t, 4, "")), r.st))
	if err != nil {
		t.Fatalf("the control's load: %v", err)
	}
	if got := releaseOutcome(t, r.machineOf(control), g); got == "policy passed" {
		t.Fatalf("the control, the same empty file with no policy store behind it, still released grant %s; the releases above must rest on the rows", g.id)
	}
}

// withProfiles is loader deploying profiles, for a caller building one in an expression.
func withProfiles(loader policy.Loader, profiles policy.Profiles) policy.Loader {
	loader.Profiles = profiles
	return loader
}

// removeUsePermits takes every use permit of the policy store out, through its own write path:
// the change an owner makes when they stop admitting a credential's requesters. The withheld
// floor and every other forbid row stay, since a forbid admits nobody and removing it would
// widen rather than narrow.
func removeUsePermits(t *testing.T, r *revisionRig) policyrev.Head {
	t.Helper()
	rows := heldRows(t, r)
	var removed []policyrev.RowKey
	for _, p := range rows.Policies {
		if p.Effect == "permit" && strings.Contains(p.Text, `Action::"use"`) {
			removed = append(removed, policyrev.RowKey{Item: "policy", Key: p.ID})
		}
	}
	if len(removed) == 0 {
		t.Fatal("the policy store holds no use permit to remove; the test rests on one being there")
	}
	left := rows
	left.Policies = slices.DeleteFunc(slices.Clone(rows.Policies), func(p policyrev.PolicyRow) bool {
		return p.Effect == "permit" && strings.Contains(p.Text, `Action::"use"`)
	})
	return applyRemoval(t, r, removed, left)
}

// TestPreConversionGrantEndsWhenItsPrincipalIsDropped is the first control of
// TestPreConversionGrantCedarRelease: the same grant, and a change that drops its principal from
// the profile's permit before the grant has released once on the converted rows, so what this
// weighs is the first release after the conversion. TestLiveGrantEndsAfterPermitRemoved is the
// other half, where the grant releases at the converted revision first and a later change ends
// it.
//
// Everything here is the production path: the conversion commits through the real
// cedarsource.Source at the raise, and the permit is removed through the store's own write path,
// so the rows the deciding load reads are the rows that path wrote.
//
// The authorized path is shown first, inside preConversionGrant: the grant releases before
// anything is converted. Its own control is the second half below — the same stored secret and
// the same grant on a build that reads no policy store, which must still release, so the refusal
// above is the Cedar evaluation's and not something else the conversion moved.
func TestPreConversionGrantEndsWhenItsPrincipalIsDropped(t *testing.T) {
	t.Parallel()
	r, g, _ := preConversionGrant(t)
	storeBroker(t, r, converting(t, 2, policytest.AppProfile(convertedApp), convertedApp))
	removeUsePermits(t, r)
	after := storeBroker(t, r, converting(t, 2, policytest.AppProfile(convertedApp), convertedApp))
	if got := releaseOutcome(t, r.machineOf(after), g); !strings.HasPrefix(got, "ended") {
		t.Fatalf("the first release after the permit of its principal was dropped = %q; want the grant ended", got)
	}
	if grantLive(t, r, g.id) {
		t.Fatalf("grant %s is still live after no policy of the revision permits its requester", g.id)
	}
	control, g2, loader2 := preConversionGrant(t)
	noCedar, err := control.raise(withProfiles(loader2, generation(t, 2, policytest.AppProfile(convertedApp))))
	if err != nil {
		t.Fatalf("the control's load: %v", err)
	}
	if got := releaseOutcome(t, control.machineOf(noCedar), g2); got != "policy passed" {
		t.Fatalf("the control, a build that reads no policy store, = %q; it must still release, which is what makes the refusal above the Cedar evaluation's", got)
	}
}

// tieredEntries is the entries of the profiles file a rig converts for the tier test: two profiles of
// one agent-tier App, one with an explicit human tier and one that inherits its credential's.
const (
	tierHumanProfile   = "APP_HUMAN"
	tierInheritProfile = "APP_INHERIT"
)

func tieredEntries(override string) string {
	entry := func(name, tier string) string {
		form := `{"name": "` + name + `", "source": "` + convertedApp + `", "github": {"accounts": ["acme", "ada"], "permissions": {"metadata": "read"}}}`
		if tier != "" {
			form = `{"name": "` + name + `", "source": "` + convertedApp + `", "tier": "` + tier + `", "github": {"accounts": ["acme", "ada"], "permissions": {"metadata": "read"}}}`
		}
		return form
	}
	return entry(tierHumanProfile, override) + ", " + entry(tierInheritProfile, "")
}

// askedLifetime is the lifetime a session of ada's is given for name through m: the seconds the
// request carries, whether it was granted at once or put to a person.
func askedLifetime(t *testing.T, r *revisionRig, m *requests.Machine, name string) int {
	t.Helper()
	enrollment, key := ciphertest.InsertSession(t, r.st.Pool, "ada@example.com")
	request, err := m.Create(t.Context(), ciphertest.Principal(t, m, enrollment), r.signed(m, key, name), "")
	if err != nil || request.LifetimeSeconds == nil {
		t.Fatalf("Create(%s) = %+v, %v; want a request carrying the lifetime its tier defaults to", name, request, err)
	}
	return *request.LifetimeSeconds
}

// TestProfileRowTierDecidesTheDefaultGrantLifetime: a broker that restarted on the policy store,
// with the converted entries gone from its profiles file, recovers each profile's effective tier
// from its row — the explicit one it was converted with, and the credential's where the row
// carries none. A request for each then takes the lifetime that tier defaults to: fifteen minutes
// for the human-tier profile of an agent-tier credential, twelve hours for the one that inherits.
//
// It is driven from the database through a real conversion, commit and reload, never from a set
// built in memory: the tier has to survive the row, the commit and the restart. The control drops
// the override from the file the conversion reads: both profiles then inherit, the first is given
// twelve hours, and the test fails.
func TestProfileRowTierDecidesTheDefaultGrantLifetime(t *testing.T) {
	t.Parallel()
	restarted := func(override string) (*revisionRig, *requests.Machine) {
		r := newRevisionRig(t)
		r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
		r.loader.Profiles = generation(t, 1, tieredEntries(override))
		if _, err := r.start(r.loader); err != nil {
			t.Fatalf("the load before the conversion: %v", err)
		}
		// The conversion commits at the raise, reading the entries the file still holds; the
		// restart after it is a loader and a Current built anew, with those entries gone, so the
		// tier it serves can only have come from the row the commit wrote and the store read back.
		storeBroker(t, r, converting(t, 2, tieredEntries(override), convertedApp))
		current := storeBroker(t, r, generation(t, 3, ""))
		if got, want := current.Get().Secrets[tierHumanProfile].Tier, cmp.Or(override, policy.TierAgent); got != want {
			t.Fatalf("after the restart %s is served at tier %q; want %q, the tier its row carries", tierHumanProfile, got, want)
		}
		return r, r.machineOf(current)
	}
	wantHuman, wantAgent := int(requests.DefaultHumanGrantLifetime/time.Second), int(requests.DefaultGrantLifetime/time.Second)
	r, m := restarted(policy.TierHuman)
	if got := askedLifetime(t, r, m, tierHumanProfile); got != wantHuman {
		t.Errorf("%s is asked for %d seconds after the restart; want the human-tier default of %d, which its row's explicit tier decides", tierHumanProfile, got, wantHuman)
	}
	if got := askedLifetime(t, r, m, tierInheritProfile); got != wantAgent {
		t.Errorf("%s is asked for %d seconds after the restart; want the agent-tier default of %d, which it inherits from its credential", tierInheritProfile, got, wantAgent)
	}
	controlRig, control := restarted("")
	if got := askedLifetime(t, controlRig, control, tierHumanProfile); got != wantAgent {
		t.Fatalf("the control, the same conversion with the tier override dropped, asks %d seconds for %s; want the inherited %d, which is the difference this test rests on", got, tierHumanProfile, wantAgent)
	}
}

// staleGroup is the group the team profile's requesters name, and teamProfile the one profiles
// file entry of the App that only that group admits.
const staleGroup = "engineering@example.com"

const teamProfile = `{"name": "APP_TEAM", "source": "` + convertedApp + `", "requesters": ["group:` + staleGroup + `"], ` +
	`"github": {"accounts": ["acme", "ada"], "permissions": {"metadata": "read"}}}`

// grantLive reports whether the grant id is still live: a release that pauses a grant leaves its
// row unrevoked, and one that ends it revokes it, which is the difference this rig reads directly
// rather than inferring from the refusal's words.
func grantLive(t *testing.T, r *revisionRig, id string) bool {
	t.Helper()
	var live bool
	if err := r.st.Pool.QueryRow(t.Context(), `select revoked_at is null from grants where id=$1`, id).Scan(&live); err != nil {
		t.Fatalf("read grant %s: %v", id, err)
	}
	return live
}

// askState is the state a session of login's gets for name through m: a new mint, asked for by a
// session that holds no grant of its own.
func askState(t *testing.T, r *revisionRig, m *requests.Machine, login, name string) string {
	t.Helper()
	enrollment, key := ciphertest.InsertSession(t, r.st.Pool, login)
	request, err := m.Create(t.Context(), ciphertest.Principal(t, m, enrollment), r.signed(m, key, name), "")
	switch {
	case err == nil:
		return request.State
	case errors.Is(err, policy.ErrUnknownSecret):
		return "unserved"
	}
	// A refusal and a denial are different answers, and a test that reads one as the other reads
	// a wrong answer as a broken fixture.
	return "refused: " + err.Error()
}

// TestStaleGroupNeverAdmitsAndPausesGrant: a group the broker has not read freshly admits nobody,
// so a by-name request that only that group could admit is refused while it is stale; a live grant
// that rests on it is paused and not ended; and a current read of the group resumes that very
// grant, by its own id, with no new request.
//
// The authorized path is shown on each side of the refusal: the grant releases before the
// conversion, releases after it while the group is read, is refused while the group is stale, and
// releases again once it is read. A refusal on its own would prove nothing here.
//
// The control is a real loss of membership, the one difference this must tell apart from a stale
// read: with the group read fresh and ada no longer in it — while bob stays, so the group is not
// empty and only one member's side moved — the same release ends the grant for good. A build that
// ended the grant on the stale read, or paused it when the member left, fails one of the two.
func TestStaleGroupNeverAdmitsAndPausesGrant(t *testing.T) {
	t.Parallel()
	r, dir, current := convertedTeam(t)
	live := r.machineOf(current)
	enrollment, key := ciphertest.InsertSession(t, r.st.Pool, "ada@example.com")
	request, err := live.Create(t.Context(), ciphertest.Principal(t, live, enrollment), r.signed(live, key, "APP_TEAM"), "")
	if err != nil || request.State != "granted" || request.GrantID == nil {
		t.Fatalf("Create(APP_TEAM) on the converted rows = %+v, %v; want a grant at once for a member of the group its permits name", request, err)
	}
	g := heldGrant{id: *request.GrantID, enrollment: enrollment}
	if got := releaseOutcome(t, live, g); got != "policy passed" {
		t.Fatalf("the release while the group is read = %q; everything below is weighed against this", got)
	}
	if state := askState(t, r, live, "ada@example.com", "APP_TEAM"); state != "granted" {
		t.Fatalf("a new request while the group is read = %q; want granted", state)
	}
	dir.MarkStale(staleGroup)
	if state := askState(t, r, live, "ada@example.com", "APP_TEAM"); state == "granted" {
		t.Errorf("a new request while the group's read is stale was granted; a stale group admits nobody, so no new mint rests on it")
	}
	if _, err := live.Values(t.Context(), g.id, g.enrollment, requests.ReleaseCall{}); !errors.Is(err, requests.ErrGrantNotLive) {
		t.Fatalf("the release while the group's read is stale = %v; want it refused", err)
	}
	if !grantLive(t, r, g.id) {
		t.Fatalf("the stale read ended grant %s; a stale group pauses a live grant and never ends it, since the list may still name this person", g.id)
	}
	dir.Set(staleGroup, "ada@example.com", "bob@example.com")
	if got := releaseOutcome(t, live, g); got != "policy passed" {
		t.Fatalf("the release after a current read of the group = %q; want the same grant %s to resume, with no new request", got, g.id)
	}
	dir.Drop(staleGroup, "ada@example.com")
	if got := releaseOutcome(t, live, g); !strings.HasPrefix(got, "ended") {
		t.Fatalf("the release after ada left the group, which bob is still in, = %q; want the grant ended: a member who left is no stale read", got)
	}
	if grantLive(t, r, g.id) {
		t.Fatalf("grant %s is still live after its holder left the group; leaving the list ends a grant for good", g.id)
	}
}

// TestLiveGrantEndsAfterPermitRemoved: a grant held on converted rows is released at the revision
// that admits it, and once a policy change removes the permit that admitted it, its next release
// ends it for good — the session asks again rather than holding a grant no policy of the live
// revision permits.
//
// It takes the two-request shape: the published set's revision is read between the two releases
// and must have moved, because a build that never adopted the change would pass a test that only
// released twice. The positive is the first release, at the revision that admits the grant;
// without it a grant that had already stopped releasing would read as ended by the change. The
// end is read from the grant's own row, not from the refusal's words, so a release that merely
// paused the grant fails this test.
//
// TestPreConversionGrantEndsWhenItsPrincipalIsDropped is the other half, where the permit goes
// before the grant has released once on the converted rows.
func TestLiveGrantEndsAfterPermitRemoved(t *testing.T) {
	t.Parallel()
	r, g, _ := preConversionGrant(t)
	after := storeBroker(t, r, converting(t, 2, policytest.AppProfile(convertedApp), convertedApp))
	m := r.machineOf(after)
	if got := releaseOutcome(t, m, g); got != "policy passed" {
		t.Fatalf("the release at the revision that admits the grant = %q; the removal below is weighed against this", got)
	}
	admitted := after.Get().Head.Revision
	next := removeUsePermits(t, r)
	set, err := after.AtHeadRevision(t.Context())
	if err != nil || set.Head.Revision != next.Revision {
		t.Fatalf("AtHeadRevision after the removal published revision %d, %v; want the committed %d", set.Head.Revision, err, next.Revision)
	}
	if set.Head.Revision == admitted {
		t.Fatalf("the published set is still at revision %d between the two releases; the removal must reach the process deciding them", admitted)
	}
	if got := releaseOutcome(t, m, g); !strings.HasPrefix(got, "ended") {
		t.Fatalf("the release after the permit was removed = %q; want the grant ended", got)
	}
	if grantLive(t, r, g.id) {
		t.Fatalf("grant %s is still live after the permit that admitted it was removed; restoring the permit must not revive it", g.id)
	}
}

// wanted reports whether the last set of groups the policy asked its reader for names group:
// Want replaces the whole list at each load, so the last one is what the reader holds now.
func wanted(dir *groupstest.Directory, group string) bool {
	wants := dir.Wants()
	if len(wants) == 0 {
		return false
	}
	return slices.Contains(wants[len(wants)-1], group)
}

// convertedTeam is a rig whose one App is owned by staleGroup and served through one profile that
// group's members ask for, converted and committed through the real cedarsource.Source, with the
// profiles file's entries gone: after it, no tag and no file entry names the group, and the
// converted policies alone do. The rows every load below serves come back out of Postgres.
func convertedTeam(t *testing.T) (*revisionRig, *groupstest.Directory, *policy.Current) {
	t.Helper()
	r := newRevisionRig(t)
	dir := groupstest.New()
	dir.Set(staleGroup, "ada@example.com", "bob@example.com")
	r.loader.Groups = dir
	r.secrets.Put(policytest.TypeSecret(convertedApp, record.GroupPrefix+staleGroup, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	if _, err := r.start(withProfiles(r.loader, generation(t, 1, teamProfile))); err != nil {
		t.Fatalf("the load before the conversion: %v", err)
	}
	// The conversion commits at the raise, reading the entry the file still holds; the load after
	// it has none, so what serves APP_TEAM from there on is the row that commit wrote.
	storeBroker(t, r, converting(t, 2, teamProfile, convertedApp))
	return r, dir, storeBroker(t, r, generation(t, 3, ""))
}

// TestRequesterGroupOfMovedCredentialStillRead: after the conversion, a full load still asks its
// reader for the moved credential's requester group, which no tag and no file entry names any
// more, and the group's members still get their grants at once. A load that stopped asking for it
// would leave every member decided as a non-member, which is a grant lost to a read that was
// never made.
//
// The positive runs on two members, ada and bob, so the check does not rest on the one session
// that happens to hold a grant. The control is the same load with the group's read stale, under
// which neither is granted: that is what shows the grants above come from a read of this group
// and not from something else admitting them.
func TestRequesterGroupOfMovedCredentialStillRead(t *testing.T) {
	t.Parallel()
	r, dir, current := convertedTeam(t)
	if !wanted(dir, staleGroup) {
		t.Fatalf("after the conversion the load asks for %v; want %s among them, which only the converted policies name now", dir.Wants(), staleGroup)
	}
	m := r.machineOf(current)
	for _, member := range []string{"ada@example.com", "bob@example.com"} {
		if state := askState(t, r, m, member, "APP_TEAM"); state != "granted" {
			t.Errorf("%s asked for APP_TEAM after the conversion and got %q; want granted, as a member of the group its policies name", member, state)
		}
	}
	dir.MarkStale(staleGroup)
	for _, member := range []string{"ada@example.com", "bob@example.com"} {
		if state := askState(t, r, m, member, "APP_TEAM"); state == "granted" {
			t.Errorf("the control, the same load with the group's read stale, granted %s at once; the grants above must rest on that read", member)
		}
	}
}

// TestGroupNamedOnlyByPolicyIsRead: a group only a converted policy names is asked for by a full
// load, and a group a later policy change adds is asked for by the AtHeadRevision adoption of that
// change, which reads the policy store and lists no secret. A change that added a group the
// reader was never asked for would decide every one of its members as a non-member.
//
// The positive comes first and is specific: before the change the reader is not asked for the new
// group, and after the adoption it is, so the test fails both on a load that asks for nothing new
// and on one that was already asking for everything.
func TestGroupNamedOnlyByPolicyIsRead(t *testing.T) {
	t.Parallel()
	const addedGroup = "ops@example.com"
	r, dir, current := convertedTeam(t)
	if !wanted(dir, staleGroup) {
		t.Fatalf("after the conversion the load asks for %v; want %s, which no tag and no file entry names now", dir.Wants(), staleGroup)
	}
	if wanted(dir, addedGroup) {
		t.Fatalf("the load already asks for %s; the test rests on the change below being what adds it", addedGroup)
	}
	added := policyrev.Rows{Policies: []policyrev.PolicyRow{{
		ID: "owner/" + convertedApp + "/use/APP_TEAM/9", Effect: "permit", Credentials: []string{convertedApp},
		Text: `permit (principal in Group::"` + addedGroup + `", action == Action::"use", resource == Profile::"APP_TEAM") when { context.decision == "automatic" };`,
	}}}
	next := applyPut(t, r, added)
	set, err := current.AtHeadRevision(t.Context())
	if err != nil || set.Head.Revision != next.Revision {
		t.Fatalf("AtHeadRevision after the change published revision %d, %v; want the committed %d", set.Head.Revision, err, next.Revision)
	}
	if !wanted(dir, addedGroup) {
		t.Fatalf("after adopting the change the load asks for %v; want %s, which the change's own policy names", dir.Wants(), addedGroup)
	}
}

// TestSetVersionMovesWithCedarDigest guards that the policy store changes no answer before the
// conversion, and that a conversion re-checks each grant it converts. A build that reads a policy
// store holding no row answers the very Version a build that reads no policy store answers, so an
// upgrade changes no decision and no live grant is re-checked for having upgraded; once the
// conversion commits, and again when a later change moves the rows alone, the Version moves, so
// every grant of a converted name is re-checked against what the change left.
//
// Both halves are needed together: a build that folded the digest of an empty store would fail
// the first, and one that folded nothing at all would pass it and fail the second. The two
// Versions compared first are read from one database and one secret store, so nothing but the
// policy source differs between them.
func TestSetVersionMovesWithCedarDigest(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	file := generation(t, 1, policytest.AppProfile(convertedApp))
	plain, err := r.start(withProfiles(r.loader, file))
	if err != nil {
		t.Fatalf("the load that reads no policy store: %v", err)
	}
	before := plain.Get().Version
	if before == "" {
		t.Fatal("the build with no policy store published an empty Version")
	}
	// The same inputs on a build that reads the policy store, which holds no row: the state every
	// deployment is in until it raises to a profiles file that converts it.
	held := storeBrokerLoader(t, r, file)
	unconverted, err := policy.NewCurrentOn(t.Context(), held, 24*time.Hour, r.clock)
	if err != nil {
		t.Fatalf("the load that reads a policy store holding no row: %v", err)
	}
	if rows := policyRows(t, r); rows != 0 {
		t.Fatalf("the policy store holds %d rows before the conversion; this half is the one where it holds none", rows)
	}
	if got := unconverted.Get().Version; got != before {
		t.Fatalf("a build reading an empty policy store published Version %s; the build that reads none published %s. Before the conversion the two must agree, or the upgrade re-checks every live grant", got, before)
	}
	after := storeBroker(t, r, converting(t, 2, policytest.AppProfile(convertedApp), convertedApp))
	first := after.Get().Version
	if first == before {
		t.Fatalf("the conversion left the Version at %s; a revision that holds other policies must re-check every grant decided under what it replaced", before)
	}
	removeUsePermits(t, r)
	set, err := after.AtHeadRevision(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if set.Version == first {
		t.Fatalf("a change of the policy rows alone left the Version at %s; no secret of the secret store moved, so this is the only thing that re-checks a live grant", first)
	}
}

// TestSetVersionMovesWithCedarDigestBesideAnUnsignedHost is the second half of that at a pod whose
// proxy certificate does not name a host another secret is bound to. That pod serves the secret to
// nobody, which rebuilds its set, and a change of the policy rows must still move the Version.
func TestSetVersionMovesWithCedarDigestBesideAnUnsignedHost(t *testing.T) {
	t.Parallel()
	const elsewhere = "ELSEWHERE_TOKEN"
	r := newRevisionRig(t)
	r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	r.secrets.Put(policytest.Proxied(policytest.Secret(elsewhere, "ada@example.com", policy.TierAgent, "value"), "example"))
	loader := storeBrokerLoader(t, r, converting(t, 1, policytest.AppProfile(convertedApp), convertedApp))
	loader.SignsHost = func(host string) bool { return host != "api.example.com" }
	current, err := r.start(loader)
	if err != nil {
		t.Fatalf("start the broker: %v", err)
	}
	before := current.Get()
	if _, served := before.Secrets[elsewhere]; served {
		t.Fatalf("%s is served though this pod's certificate names no host of its kind; the test rests on it being refused", elsewhere)
	}
	if _, served := before.Secrets[convertedApp]; !served {
		t.Fatalf("%s is not served; it is bound to no host, and the test rests on it being served", convertedApp)
	}
	removeUsePermits(t, r)
	after, err := current.AtHeadRevision(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if after.Version == before.Version {
		t.Fatalf("a change of the policy rows left the Version at %s, so no live grant of %s is checked again at this pod", before.Version, convertedApp)
	}
}

// TestMovedCredentialTagsChangeNothing: once a credential's row is written, its stored secret is
// read for its value and nothing else. A retag that the tag rules refuse, and one that would bind
// the name to a shorter grant, change no decision, no bound, no fingerprint and no refused line.
//
// The positive is kept on both sides of the retag: the profile is served and granted before it
// and after it. The control is the same retag on a build that has not converted, under which the
// profile stops being served at all — which is what shows the retag was a real change and the
// converted build is ignoring it on purpose.
func TestMovedCredentialTagsChangeNothing(t *testing.T) {
	t.Parallel()
	r, _, current := convertedTeam(t)
	before, served := current.Get().Secrets["APP_TEAM"]
	if !served || before.ProfileDigest == "" {
		t.Fatalf("APP_TEAM is served as %+v after the conversion; the test rests on it being served with a fingerprint", before)
	}
	m := r.machineOf(current)
	if state := askState(t, r, m, "ada@example.com", "APP_TEAM"); state != "granted" {
		t.Fatalf("APP_TEAM before the retag = %q; want granted", state)
	}
	r.retag(convertedApp, policy.TagTier, "invalid")
	r.retag(convertedApp, policy.TagMaxGrant, "5s")
	mustRefresh(t, current)
	after, served := current.Get().Secrets["APP_TEAM"]
	switch {
	case !served:
		t.Fatalf("APP_TEAM is served to nobody after its credential was retagged; the row holds its policy now")
	case after.ProfileDigest != before.ProfileDigest:
		t.Errorf("APP_TEAM is fingerprinted %s after the retag and was %s; a tag no longer reaches it, so every live grant would end", after.ProfileDigest, before.ProfileDigest)
	case after.Tier != before.Tier || after.MaxGrant != before.MaxGrant || after.Judge != before.Judge:
		t.Errorf("APP_TEAM is served as tier %q, max-grant %s, judge %d after the retag; want %q, %s, %d, which its row and its policies carry", after.Tier, after.MaxGrant, after.Judge, before.Tier, before.MaxGrant, before.Judge)
	}
	if refusal, refused := current.Get().Refused[policytest.ID(convertedApp)]; refused {
		t.Errorf("the retagged credential is refused %+v by its own id; a credential the policy store serves writes no refused line and counts in no unservable series", refusal)
	}
	if state := askState(t, r, m, "ada@example.com", "APP_TEAM"); state != "granted" {
		t.Errorf("APP_TEAM after the retag = %q; want granted, exactly as before it", state)
	}
	control := newRevisionRig(t)
	control.loader.Groups = groupstest.New()
	control.secrets.Put(policytest.TypeSecret(convertedApp, record.GroupPrefix+staleGroup, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	control.loader.Profiles = generation(t, 1, teamProfile)
	unconverted, err := control.start(control.loader)
	if err != nil {
		t.Fatalf("the control's load: %v", err)
	}
	if _, ok := unconverted.Get().Secrets["APP_TEAM"]; !ok {
		t.Fatalf("the control serves APP_TEAM to nobody before its retag; the test rests on it being served")
	}
	control.retag(convertedApp, policy.TagTier, "invalid")
	mustRefresh(t, unconverted)
	if _, ok := unconverted.Get().Secrets["APP_TEAM"]; ok {
		t.Fatalf("the control, a build that has not converted, still serves APP_TEAM after the same retag; the retag must be a real change for the test above to mean anything")
	}
}

// sameNameProfile is the one profiles-file entry whose name is its source's own, at human tier
// over an agent-tier credential: the shape the broker serves an uppercase App by its own name in,
// with a default lifetime its source's tier would not give it.
const sameNameProfile = `{"name": "` + convertedApp + `", "source": "` + convertedApp + `", "tier": "human", ` +
	`"github": {"accounts": ["acme", "ada"], "permissions": {"metadata": "read"}}}`

// withoutProfileRow is rows with the profile row of name, and every policy naming it, taken out:
// the rows the policy store holds once a change removes that profile. A policy is matched by the
// profile it names as a resource, so a permit of another profile of the same credential stays.
func withoutProfileRow(rows policyrev.Rows, name string) policyrev.Rows {
	next := rows
	next.Profiles = slices.DeleteFunc(slices.Clone(rows.Profiles), func(p policyrev.ProfileRow) bool { return p.Name == name })
	next.Policies = slices.DeleteFunc(slices.Clone(rows.Policies), func(p policyrev.PolicyRow) bool {
		return strings.Contains(p.Text, `Profile::"`+name+`"`)
	})
	return next
}

// heldRows is every row the policy store holds at the live head, read back through the Source the
// broker reads them with.
func heldRows(t *testing.T, r *revisionRig) policyrev.Rows {
	t.Helper()
	head := r.head()
	held, err := (&cedarsource.Source{DB: r.st.Pool}).At(t.Context(), head.Revision)
	if err != nil {
		t.Fatalf("read the rows at revision %d: %v", head.Revision, err)
	}
	return held.Rows()
}

// applyPolicyChange commits change through the policy store's own checked write path: a pending
// change, the author's page session, and ApplyPolicyChange, which is what writes rows for a
// change that is not a conversion (CommitPolicyRevision writes them only for
// candidate.Conversion). So the rows a later load reads back are the rows that path wrote. left
// is the rows the change leaves, whose identity the candidate carries.
func applyPolicyChange(t *testing.T, r *revisionRig, change policyrev.PolicyChange, left policyrev.Rows) policyrev.Head {
	t.Helper()
	return applyPolicyChangeWith(t, r, change, left, func(head policyrev.Head, rows policy.CredentialPolicies) (policyrev.Candidate, error) {
		return policy.PolicyChangeCandidateForTest(head, rows.Digest())
	})
}

// applyPolicyChangeOn commits the change through current's own candidate, which is what the
// checked write path does in production ((*policy.Current).PolicyChangeCandidate): the revision
// it leaves holds what the new rows serve, so the commit audits each served name the change
// moves. A test of what a revision records, rather than of what it holds, commits this way.
func applyPolicyChangeOn(t *testing.T, r *revisionRig, current *policy.Current, change policyrev.PolicyChange, left policyrev.Rows) policyrev.Head {
	t.Helper()
	return applyPolicyChangeWith(t, r, change, left, func(head policyrev.Head, rows policy.CredentialPolicies) (policyrev.Candidate, error) {
		return current.PolicyChangeCandidate(t.Context(), head, rows)
	})
}

func applyPolicyChangeWith(t *testing.T, r *revisionRig, change policyrev.PolicyChange, left policyrev.Rows,
	build func(policyrev.Head, policy.CredentialPolicies) (policyrev.Candidate, error),
) policyrev.Head {
	t.Helper()
	ctx := t.Context()
	const author = "ada@example.com"
	change.Author, change.Via = author, "api"
	head := r.head()
	snapshot, err := (&cedarsource.Source{DB: r.st.Pool}).Of(head.Revision+1, left)
	if err != nil {
		t.Fatal(err)
	}
	id := uuid.New()
	if err := r.st.CreatePolicyChange(ctx, store.PolicyChangeRecord{
		ID: id, Change: change, BaseRevision: head.Revision,
		Report: json.RawMessage(`{}`), ReportHash: "report", ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("record the change: %v", err)
	}
	secret := make([]byte, 32)
	if _, err := rand.Read(secret); err != nil {
		t.Fatal(err)
	}
	session := store.BrowserSessionRef{Hash: sha256.Sum256(secret), Login: author}
	if err := r.st.CreateBrowserSession(ctx, store.BrowserSignIn{Hash: session.Hash, Login: author,
		Account: store.IssuerSubject{Issuer: "https://accounts.google.com", Subject: "sub-" + author},
		Expires: time.Now().Add(time.Hour)}); err != nil {
		t.Fatalf("open the author's session: %v", err)
	}
	candidate, err := build(head, snapshot)
	if err != nil {
		t.Fatal(err)
	}
	committed, err := r.st.ApplyPolicyChange(ctx, id, session, candidate, func(pgx.Tx, policyrev.Head) error { return nil })
	if err != nil {
		t.Fatalf("apply the change: %v", err)
	}
	return committed
}

// applyRemoval takes removed out of the policy store, leaving left.
func applyRemoval(t *testing.T, r *revisionRig, removed []policyrev.RowKey, left policyrev.Rows) policyrev.Head {
	t.Helper()
	return applyPolicyChange(t, r, policyrev.PolicyChange{Removed: removed}, left)
}

// applyPut writes put into the policy store, leaving the rows it holds with put over them.
func applyPut(t *testing.T, r *revisionRig, put policyrev.Rows) policyrev.Head {
	t.Helper()
	left := heldRows(t, r)
	left.Credentials = append(slices.Clone(left.Credentials), put.Credentials...)
	left.Profiles = append(slices.Clone(left.Profiles), put.Profiles...)
	left.Policies = append(slices.Clone(left.Policies), put.Policies...)
	return applyPolicyChange(t, r, policyrev.PolicyChange{Put: put}, left)
}

// removeProfileRow removes the profile row of name, and every policy naming it.
func removeProfileRow(t *testing.T, r *revisionRig, name string) policyrev.Head {
	t.Helper()
	rows := heldRows(t, r)
	removed := []policyrev.RowKey{{Item: "profile", Key: name}}
	for _, p := range rows.Policies {
		if strings.Contains(p.Text, `Profile::"`+name+`"`) {
			removed = append(removed, policyrev.RowKey{Item: "policy", Key: p.ID})
		}
	}
	if len(removed) < 2 {
		t.Fatalf("the change removes %d items; want the profile row and at least one policy naming it", len(removed))
	}
	return applyRemoval(t, r, removed, withoutProfileRow(rows, name))
}

// removeEveryRow takes every credential, profile and policy row out of the policy store, which is
// what an owner's changes leave once the last credential of a converted deployment is removed.
// The revision it commits holds no row at all, which is the state a row count cannot tell from a
// deployment that never converted.
func removeEveryRow(t *testing.T, r *revisionRig) policyrev.Head {
	t.Helper()
	rows := heldRows(t, r)
	var removed []policyrev.RowKey
	for _, c := range rows.Credentials {
		removed = append(removed, policyrev.RowKey{Item: "credential", Key: c.Name})
	}
	for _, p := range rows.Profiles {
		removed = append(removed, policyrev.RowKey{Item: "profile", Key: p.Name})
	}
	for _, p := range rows.Policies {
		removed = append(removed, policyrev.RowKey{Item: "policy", Key: p.ID})
	}
	if len(rows.Credentials) == 0 {
		t.Fatal("the policy store holds no credential row to remove; the test rests on one being there")
	}
	return applyRemoval(t, r, removed, policyrev.Rows{})
}

// policyRows is how many rows of every kind the committed revisions leave live.
func policyRows(t *testing.T, r *revisionRig) int {
	t.Helper()
	rows := heldRows(t, r)
	return len(rows.Credentials) + len(rows.Profiles) + len(rows.Policies)
}

// ownerTable is the approved owner table for every App fixture the rig holds: each name's own
// owner tag, which the conversion requires the table to repeat (cedarconvert.CheckOwners).
// Reading the tags rather than naming a person here lets a group-owned credential convert, and
// lets a rig hold more than one App.
func ownerTable(t *testing.T, r *revisionRig) map[string]string {
	t.Helper()
	table := map[string]string{}
	for _, name := range []string{convertedApp, secondApp} {
		if secret, held := r.secrets.Get(policytest.ID(name)); held {
			table[name] = secret.Tags[policy.TagOwner]
		}
	}
	// No fatal on an empty table: a rig may hold no App. A conversion asks for the table all the
	// same (Source.Convert), and one that moves no App needs no owner in it.
	return table
}

// storeBrokerLoader is one broker process's inputs over the rig's database: a loader built anew
// from them and the real cedarsource.Source, wired as the boot wires it.
func storeBrokerLoader(t *testing.T, r *revisionRig, profiles policy.Profiles) policy.Loader {
	t.Helper()
	loader := policytest.Bind(policytest.Loader(r.secrets), r.st)
	loader.Profiles, loader.Groups = profiles, r.loader.Groups
	owners := ownerTable(t, r)
	source := &cedarsource.Source{
		DB: r.st.Pool, Secrets: r.secrets, Configuration: loader.Configuration, Profiles: loader.Profiles,
		Owners:   func() (map[string]string, error) { return owners, nil },
		Evidence: func(context.Context) (cedarsource.Evidence, error) { return cedarsource.Evidence{}, nil },
		Gate: func(context.Context, policygate.Inputs, bool) (policygate.Report, error) {
			return policygate.Report{}, nil
		},
	}
	loader.Policies, loader.Converted = source, source.Converted
	return loader
}

// TestRemovingTheLastCredentialRowRefusesItsAppNames: a converted deployment whose owner removes
// its last credential row, and every profile and policy with it, refuses that credential's GitHub
// App names rather than handing them back to the profiles file and the tag rules, and a grant
// issued while the row stood is no longer released. The revision the removal leaves holds no row,
// which is the state a row count cannot tell from a deployment that never converted; the
// conversion record can, and that is what this turns on.
//
// The positive comes first and twice: the App is served and the grant releases while the row
// stands. Without that a name that had already stopped being served would read as refused by the
// removal.
//
// With no row left the record alone says that this store converted, which the last two loads show. A
// process that is given no reader of the record may not start, and one whose record says nothing refuses
// the head: neither hands the App back to the tag rules. The removal must truly leave no row, since any
// row says converted by itself and the record would then decide nothing here.
func TestRemovingTheLastCredentialRowRefusesItsAppNames(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	file := generation(t, 1, policytest.AppProfile(convertedApp))
	if _, err := r.start(withProfiles(r.loader, file)); err != nil {
		t.Fatalf("the load before the conversion: %v", err)
	}
	raised := converting(t, 2, policytest.AppProfile(convertedApp), convertedApp)
	converted := storeBroker(t, r, raised)
	if _, served := converted.Get().Secrets[convertedApp]; !served {
		t.Fatalf("%s is served to nobody after its conversion; the removal below is weighed against this", convertedApp)
	}
	m := r.machineOf(converted)
	enrollment, key := ciphertest.InsertSession(t, r.st.Pool, "ada@example.com")
	request, err := m.Create(t.Context(), ciphertest.Principal(t, m, enrollment), r.signed(m, key, convertedApp), "")
	if err != nil || request.State != "granted" || request.GrantID == nil {
		t.Fatalf("Create(%s) on the converted rows = %+v, %v; want a grant at once", convertedApp, request, err)
	}
	g := heldGrant{id: *request.GrantID, enrollment: enrollment}
	if got := releaseOutcome(t, m, g); got != "policy passed" {
		t.Fatalf("the release while the credential row stands = %q; the test rests on it passing first", got)
	}
	removeEveryRow(t, r)
	if rows := policyRows(t, r); rows != 0 {
		t.Fatalf("the removal left %d rows live; with one left the conversion record decides nothing below", rows)
	}
	after := storeBroker(t, r, raised)
	if _, served := after.Get().Secrets[convertedApp]; served {
		t.Errorf("%s is served again once its credential row was removed; a converted deployment refuses an App with no row rather than returning it to the tag rules", convertedApp)
	}
	if got := releaseOutcome(t, r.machineOf(after), g); got == "policy passed" {
		t.Errorf("the release of grant %s still passed after its credential row was removed; the policy that admitted it is gone", g.id)
	}
	loader := storeBrokerLoader(t, r, raised)
	loader.Converted = nil
	if _, err := policy.NewCurrentOn(t.Context(), loader, 24*time.Hour, r.clock); !errors.Is(err, policy.ErrConversionRecordUnwired) {
		t.Errorf("a process that reads the policy store and not its conversion record = %v; want %v", err, policy.ErrConversionRecordUnwired)
	}
	loader.Converted = func(context.Context) (bool, error) { return false, nil }
	if _, err := policy.NewCurrentOn(t.Context(), loader, 24*time.Hour, r.clock); !errors.Is(err, policy.ErrHeadConversionUnrecorded) {
		t.Errorf("the load of a converted head whose store records no conversion and holds no row = %v; want %v", err, policy.ErrHeadConversionUnrecorded)
	}
}

// TestSameNameProfileAfterRestart: a request for an uppercase App's own name is answered by the
// profile of that name before the conversion and after a restart that reads the policy store with
// no profiles file, at the same default lifetime — the human tier the profile carries, which its
// agent-tier credential would not give it. With that profile row gone the bare name gives no
// access at all, as a credential no profile serves never did.
//
// Every load here is the production path: storeBroker builds the real cedarsource.Source over the
// rig's database and a loader and Current of its own, and the removal goes through the store's own
// write path, so each answer below rests on rows that were written to Postgres and read back.
//
// The positive is the same request on both sides of the restart, so a name that had stopped being
// served could not read as preserved; the removal at the end is what shows the answer comes from
// the profile row and not from the credential being there.
func TestSameNameProfileAfterRestart(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	r.loader.Profiles = generation(t, 1, sameNameProfile)
	before, err := r.start(r.loader)
	if err != nil {
		t.Fatalf("the load before the conversion: %v", err)
	}
	want := int(requests.DefaultHumanGrantLifetime / time.Second)
	if got := askedLifetime(t, r, r.machineOf(before), convertedApp); got != want {
		t.Fatalf("%s is asked for %d seconds before the conversion; want the human default of %d its profile's tier gives it", convertedApp, got, want)
	}
	// The conversion commits at the raise, reading the entry the file still holds.
	storeBroker(t, r, converting(t, 2, sameNameProfile, convertedApp))
	restarted := storeBroker(t, r, generation(t, 3, ""))
	if got := askedLifetime(t, r, r.machineOf(restarted), convertedApp); got != want {
		t.Errorf("%s is asked for %d seconds after the restart; want the same %d, which only its row's tier can still say", convertedApp, got, want)
	}
	removeProfileRow(t, r, convertedApp)
	removed := storeBroker(t, r, generation(t, 3, ""))
	if state := askState(t, r, r.machineOf(removed), "ada@example.com", convertedApp); state == "granted" || state == "pending" {
		t.Fatalf("%s is answered %q with no profile row of its name; a bare App credential is served to nobody", convertedApp, state)
	}
}

// storeBroker is one broker process over the rig's database: storeBrokerLoader's inputs and a
// policy.Current of its own. Each call constructs both anew, so a second call is a restarted
// process and not a reread of the first.
func storeBroker(t *testing.T, r *revisionRig, profiles policy.Profiles) *policy.Current {
	t.Helper()
	current, err := r.raise(storeBrokerLoader(t, r, profiles))
	if err != nil {
		t.Fatalf("the broker's load: %v", err)
	}
	return current
}

// TestRemovedProfileRowOfAServedCredentialIsRefused: a name the profiles file served, whose
// credential the policy store still serves, stops being served when its profile row is removed —
// and says so. The entry that answered it is superseded by the credential's move, and the row
// that replaced that entry is gone, so nothing serves the name; without a refusal it would
// vanish from the served set with nothing written down, and no log line or
// broker_unservable_secrets series would carry it.
//
// The positive comes first: the name is served, and refused by nothing, while its row stands.
// The control is the credential's other profile, whose row is untouched and which must still be
// served after the removal — so a build that refused every name of the credential, or stopped
// serving them all, fails here rather than passing as if it had found the defect.
//
// The profiles file keeps both entries throughout, which is what makes the refusal reachable at
// all: the name is refused where the file still answers it and the row that superseded that
// answer is gone. A file that had already dropped the entry leaves nothing to refuse. The tiers
// are not what this is about, so both profiles inherit their credential's.
func TestRemovedProfileRowOfAServedCredentialIsRefused(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	if _, err := r.start(withProfiles(r.loader, generation(t, 1, tieredEntries("")))); err != nil {
		t.Fatalf("the load before the conversion: %v", err)
	}
	raised := converting(t, 2, tieredEntries(""), convertedApp)
	converted := storeBroker(t, r, raised)
	for _, name := range []string{tierHumanProfile, tierInheritProfile} {
		if _, served := converted.Get().Secrets[name]; !served {
			t.Fatalf("%s is served to nobody after the conversion; the removal below is weighed against both profiles being served", name)
		}
	}
	removeProfileRow(t, r, tierHumanProfile)
	after := storeBroker(t, r, raised)
	if _, served := after.Get().Secrets[tierHumanProfile]; served {
		t.Errorf("%s is still served after its profile row was removed", tierHumanProfile)
	}
	var refusal policy.Refusal
	for _, held := range after.Get().Refused {
		if held.Reason == policy.ReasonProfileNotInPolicyStore && strings.Contains(held.Detail, tierHumanProfile) {
			refusal = held
		}
	}
	if refusal.Reason == "" {
		t.Errorf("no refusal of %s says %s; a name that stops being served says why, and its refusals are %+v",
			tierHumanProfile, policy.ReasonProfileNotInPolicyStore, after.Get().Refused)
	}
	if _, served := after.Get().Secrets[tierInheritProfile]; !served {
		t.Errorf("%s stopped being served too; only the profile whose row was removed does", tierInheritProfile)
	}
}

// TestARereadKeepsTheCommittedRevisionOnTheSnapshot: a partial reread that commits a revision
// leaves the Cedar snapshot naming the revision the set publishes. The reread builds its
// candidate over the rows it already holds, which were stamped at an earlier revision, so without
// the restamp (stamped, which the reread path calls) every decision and every
// record of one would name the revision before the one it is deciding under.
//
// The positive is read first, before the reread: the converting load's snapshot already names the
// revision it published, so a build that never stamped at all fails there rather than here. The
// reread then moves the head by retagging a secret the policy store does not serve, so the only
// thing that can carry the snapshot forward is the restamp.
//
// It runs on the real cedarsource.Source over the rig's database (storeBroker), so the rows the
// snapshot holds came back out of the store.
func TestARereadKeepsTheCommittedRevisionOnTheSnapshot(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	c := storeBroker(t, r, converting(t, 1, policytest.AppProfile(convertedApp), convertedApp))
	committed := c.Get().Head.Revision
	if committed == 0 {
		t.Fatal("the converting load committed no revision")
	}
	if got := c.Get().Policies().Revision(); got != committed {
		t.Fatalf("the converting load serves the rows of revision %d and published revision %d; the restamp is weighed against this", got, committed)
	}
	r.retag("KEY", policy.TagOwner, "bob@example.com")
	mustReread(t, c, "KEY")
	moved := c.Get().Head.Revision
	if moved <= committed {
		t.Fatalf("the reread published revision %d over %d; the test rests on it committing one", moved, committed)
	}
	if got := c.Get().Policies().Revision(); got != moved {
		t.Fatalf("after the reread the snapshot serves the rows of revision %d and the set publishes %d; a decision under it would name a revision it was not decided at", got, moved)
	}
}

// steeredPolicies is the rig's real policy source with two dials a test turns: fail makes the
// next At fail, which fails a full load inside Current.cedarFor, and convert makes the next
// Convert answer a conversion whatever the store records. Everything else, the conversion record
// included, is the real Source's.
type steeredPolicies struct {
	policy.PolicySource
	fail    error
	convert *policyrev.PolicyChange
}

func (s *steeredPolicies) At(ctx context.Context, revision int64) (policy.CredentialPolicies, error) {
	if s.fail != nil {
		err := s.fail
		s.fail = nil
		return nil, err
	}
	return s.PolicySource.At(ctx, revision)
}

func (s *steeredPolicies) Convert(ctx context.Context, set *policy.Set) (*policyrev.PolicyChange, error) {
	if s.convert != nil {
		change := s.convert
		s.convert = nil
		return change, nil
	}
	return s.PolicySource.Convert(ctx, set)
}

// steeredBroker is a broker process over the rig whose policy source a test steers, answering the
// Current and the source.
func steeredBroker(t *testing.T, r *revisionRig, profiles policy.Profiles) (*policy.Current, *steeredPolicies) {
	t.Helper()
	loader := storeBrokerLoader(t, r, profiles)
	source := &steeredPolicies{PolicySource: loader.Policies}
	loader.Policies = source
	current, err := policy.NewCurrentOn(t.Context(), loader, 24*time.Hour, r.clock)
	if err != nil {
		t.Fatalf("the broker's first load: %v", err)
	}
	return current, source
}

// TestAFailedLoadLeavesTheConversionFactAlone: the fact a load reads about this deployment's
// conversion is installed with the snapshot it describes, and only where the load succeeds. A
// load that fails changes neither, so no later reread or adopt judges one load's rows by another
// load's fact.
//
// Both directions are covered, because the fact is wrong in both if it is written before the
// thing it records can fail.
//
// Open: a converted deployment whose next full load fails must go on refusing a GitHub App
// secret with no credential row. Its revision holds no row, so the fact is the only thing that
// can tell it from a deployment that never converted; a load that cleared the fact on its way in
// would serve that secret from the profiles file and the tag rules, with no Cedar decision, until
// the next load that happens to succeed.
//
// Closed: a deployment that has not converted, whose converting load fails at the commit, must go
// on serving its GitHub App secrets. A load that installed the fact before the commit would
// refuse every one of them on a process that converted nothing.
//
// The positive runs first in each case — the secret answers as it should before the failure — so
// a build that answered that way all along cannot pass by standing still.
func TestAFailedLoadLeavesTheConversionFactAlone(t *testing.T) {
	t.Parallel()
	file := policytest.AppProfile(convertedApp)
	t.Run("open", func(t *testing.T) {
		t.Parallel()
		r := newRevisionRig(t)
		r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
		// The App converts, and an owner's change then takes every row out: any row at all says
		// converted (hasConverted), so with one left a load that cleared the fact would still
		// refuse the App and this case could not fail.
		current, source := steeredBroker(t, r, converting(t, 1, file, convertedApp))
		policytest.RemoveEveryPolicyRow(t.Context(), t, r.st, current, source)
		if _, err := current.AtHeadRevision(t.Context()); err != nil {
			t.Fatalf("adopt the revision the removal committed: %v", err)
		}
		if left := policyRows(t, r); left != 0 {
			t.Fatalf("the removal left %d policy rows; this case rests on the fact alone saying this deployment converted", left)
		}
		if _, served := current.Get().Secrets[convertedApp]; served {
			t.Fatalf("%s is served before any load failed; the failure below is weighed against it being refused", convertedApp)
		}
		source.fail = errors.New("fixture: the policy store is unreachable")
		if err := current.Refresh(t.Context()); err == nil {
			t.Fatal("the steered load succeeded; this case rests on it failing inside cedarFor")
		}
		// A reread that finds nothing changed publishes nothing, so another name changes: the
		// set it publishes is built again from the fact this process holds.
		published := current.Get()
		r.retag("KEY", policy.TagOwner, "bob@example.com")
		mustReread(t, current, "KEY")
		if current.Get() == published {
			t.Fatal("the reread published no set, so what is served below says nothing about the fact")
		}
		if _, served := current.Get().Secrets[convertedApp]; served {
			t.Errorf("%s is served after a load failed; the failed load converted nothing and must leave the fact it read alone", convertedApp)
		}
	})
	t.Run("closed", func(t *testing.T) {
		t.Parallel()
		r := newRevisionRig(t)
		r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
		// The file converts nothing, so this process stands where a deployment before its
		// conversion stands: its App is the profiles file's and the tag rules' to serve.
		current, source := steeredBroker(t, r, generation(t, 1, file))
		if converted := policyRows(t, r); converted != 0 {
			t.Fatalf("the first load left %d policy rows; this case rests on it converting nothing", converted)
		}
		if _, served := current.Get().Secrets[convertedApp]; !served {
			t.Fatalf("%s is served to nobody before any conversion; the failure below is weighed against it being served", convertedApp)
		}
		// The process holds a file that converts it as its candidate, and the store refuses the
		// conversion inside the activation's own transaction: it takes one from the broker's own
		// author alone (checkPolicyConversion). A reread that changes another name then publishes
		// again from the fact this process holds.
		raised := storeBrokerLoader(t, r, converting(t, 2, file, convertedApp))
		source.convert = &policyrev.PolicyChange{Name: "github-apps", Author: "ada@example.com", Via: "conversion"}
		raised.Policies = source
		checked := r.head()
		candidate, err := policy.NewCandidateOn(t.Context(), raised, r.clock)
		if err != nil {
			t.Fatalf("load the converting candidate: %v", err)
		}
		if source.convert != nil {
			t.Fatal("the candidate's load asked for no conversion, so nothing below fails at the commit this case is about")
		}
		current.HoldCandidate(t.Context(), candidate, nil)
		held, listed, _ := candidate.PreparedCandidate()
		if _, err := policytest.Activate(t.Context(), r.st, checked, held, listed); err == nil || !strings.Contains(err.Error(), "broker:conversion author") {
			t.Fatalf("the activation of the conversion = %v; this case rests on the store refusing it at the commit", err)
		}
		published := current.Get()
		r.retag("KEY", policy.TagOwner, "bob@example.com")
		mustReread(t, current, "KEY")
		if current.Get() == published {
			t.Fatal("the reread published no set, so what is served below says nothing about the fact")
		}
		if _, served := current.Get().Secrets[convertedApp]; !served {
			t.Errorf("%s stopped being served after a conversion that did not commit; a process that converted nothing refuses none of its App secrets", convertedApp)
		}
	})
}

// secondApp is a second GitHub App fixture, for a test that needs two credentials refused in
// different ways at once.
const secondApp = "GITHUB_APP_BOB"

// TestStaleTagsAndUnreadableValuesRefuseDifferently: after the conversion a credential's policy
// is its rows, and its stored secret is read for its value alone. So the two refusals a stored
// secret can earn part ways, and this holds both in one published set.
//
// A tag rule the stored secret now fails — a tier no rule admits — changes nothing: its profile
// is still served, at the tier its row carries, and its id carries no refusal, so no refused line
// is written and no broker_unservable_secrets series counts it. A value this process cannot read
// still refuses: the profile is served to nobody and the credential's id keeps its refusal, so
// the line and the series carry it. A name that stops working says why; a name that goes on
// working says nothing.
//
// The positive comes first for both: each App is served after the conversion and before either
// fault. The two halves are each other's control — one load, one set, one difference between the
// two credentials — so a build that suppressed every refusal fails the value half, and one that
// kept every refusal fails the tag half.
func TestStaleTagsAndUnreadableValuesRefuseDifferently(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	for _, name := range []string{convertedApp, secondApp} {
		r.secrets.Put(policytest.TypeSecret(name, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	}
	file := policytest.AppProfile(convertedApp) + ", " + policytest.AppProfile(secondApp)
	if _, err := r.start(withProfiles(r.loader, generation(t, 1, file))); err != nil {
		t.Fatalf("the load before the conversion: %v", err)
	}
	raised := converting(t, 2, file, convertedApp, secondApp)
	converted := storeBroker(t, r, raised)
	for _, name := range []string{convertedApp, secondApp} {
		if _, served := converted.Get().Secrets[name]; !served {
			t.Fatalf("%s is served to nobody after the conversion; both faults below are weighed against both being served", name)
		}
	}
	// One credential's tags stop passing the rules; the other's value stops being readable.
	r.retag(convertedApp, policy.TagTier, "invalid")
	loader := storeBrokerLoader(t, r, raised)
	loader.CheckValue = func(_ context.Context, name, _, _ string) error {
		if name == secondApp {
			return fmt.Errorf("%w: the fixture refuses this value", secrets.ErrMintStoredValue)
		}
		return nil
	}
	after, err := policy.NewCurrentOn(t.Context(), loader, 24*time.Hour, r.clock)
	if err != nil {
		t.Fatalf("the load after the retag and the value refusal: %v", err)
	}
	set := after.Get()
	if _, served := set.Secrets[convertedApp]; !served {
		t.Errorf("%s is served to nobody after a tag its row replaced stopped passing the rules", convertedApp)
	}
	if refusal, refused := set.Refused[policytest.ID(convertedApp)]; refused {
		t.Errorf("%s is refused %+v by its own id; a tag the conversion replaced writes no refused line and counts in no unservable series", convertedApp, refusal)
	}
	if _, served := set.Secrets[secondApp]; served {
		t.Errorf("%s is served though this process cannot read its value; a credential with no readable value serves nothing", secondApp)
	}
	switch refusal, refused := set.Refused[policytest.ID(secondApp)]; {
	case !refused:
		t.Errorf("%s stopped being served with no refusal of its id; a name that stops working says why, in the line and the series both", secondApp)
	case refusal.Reason != policy.ReasonValueMalformed:
		t.Errorf("%s is refused %q; want %s, the reason its unreadable value earns", secondApp, refusal.Reason, policy.ReasonValueMalformed)
	}
}

// TestABareAppWithNoRowIsRefusedForItsMissingRow: once the conversion has committed, a stored
// GitHub App credential the policy store holds no row for is refused
// credential-not-in-policy-store, even where no profile has ever named it. Before any conversion
// the same App is refused github-app-by-name, which is the true reason then: nothing but a
// profile could serve it. After one, what is missing is the credential row its owner writes with
// agent-secrets policy propose, and an owner told to add a profile would be sent to fix the wrong
// thing. Profiles.apply takes a bare App out of the served set before serveFromRows sees it, so
// without this it keeps the profiles file's reason on a deployment the file no longer decides.
//
// The App is created after the conversion, because that is the only way a stored App has no row:
// one the store held at the conversion is moved whether the legacy evaluator served it or not
// (Set.GitHubAppConversionSources writes a credential row with no use permit for an unserved
// App).
//
// The control is the same App on a deployment that has not converted, which must give the other
// reason — so a build that answered credential-not-in-policy-store all along, or that left the
// file's reason in place after the conversion, fails one of the two. The App is refused either
// way, so this is a test of which reason, not of whether.
//
// It also holds the count: one refusal names the App, since a name refused twice is counted
// twice in broker_unservable_secrets.
func TestABareAppWithNoRowIsRefusedForItsMissingRow(t *testing.T) {
	t.Parallel()
	// A kinds-only file throughout: no profile ever names the App.
	putApp := func(r *revisionRig) {
		r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	}
	control := newRevisionRig(t)
	putApp(control)
	unconverted, err := control.start(withProfiles(control.loader, generation(t, 1, "")))
	if err != nil {
		t.Fatalf("the control's load: %v", err)
	}
	was, refused := unconverted.Get().Refused[policytest.ID(convertedApp)]
	if !refused || was.Reason != policy.ReasonGitHubAppByName {
		t.Fatalf("on a deployment that has not converted %s is refused %+v (refused: %t); want %s, the reason while a profile is all that could serve it",
			convertedApp, was, refused, policy.ReasonGitHubAppByName)
	}
	r := newRevisionRig(t)
	converted := storeBroker(t, r, converting(t, 1, ""))
	policytest.WithheldUseHolds(t, heldRows(t, r), convertedApp, "ada@example.com",
		policy.Requester{Person: true, Operator: "ada@example.com"})
	putApp(r)
	mustReread(t, converted, convertedApp)
	set := converted.Get()
	if set.Unconverted() {
		t.Error("a reread of one secret answers a set that has not converted, so the tags and the settings would decide again")
	}
	if _, served := set.Secrets[convertedApp]; served {
		t.Errorf("%s is served though the policy store holds no row for it", convertedApp)
	}
	is, refused := set.Refused[policytest.ID(convertedApp)]
	if !refused || is.Reason != policy.ReasonCredentialNotInPolicyStore {
		t.Errorf("after the conversion %s is refused %+v (refused: %t); want %s, since what it lacks is a credential row and not a profile",
			convertedApp, is, refused, policy.ReasonCredentialNotInPolicyStore)
	}
	// Counted by what the refusals say rather than by the key they are filed under: a profile's
	// refusal is filed under a key this package does not export, and the count is the thing at
	// stake.
	named := 0
	for _, held := range set.Refused {
		if strings.Contains(held.Detail, convertedApp) {
			named++
		}
	}
	if named != 1 {
		t.Errorf("%d refusals name %s; want the one, since a name refused twice is counted twice in broker_unservable_secrets", named, convertedApp)
	}
}

// TestAConvertedProfileFollowsItsCredentialAcrossAStoreMove: where a credential's secret is kept
// is a fact about the store, not policy. A deployment that moves its store to another prefix
// (BROKER_SECRETS_SECOND_PREFIX) lists the same credential under the new one, and the profile its
// row serves must be served from where the listing holds it — not from the store id the broker
// that converted wrote into the row, which the new broker never listed and cannot read.
//
// A release reads the source the policy serves the name from and never the grant's frozen one
// (requests' readSource), so a served source pinned to the old location answers
// SECRET_NOT_IN_STORE for every converted App after a move. Reading the listing is also what lets
// a move with no second prefix end those grants, since the frozen source then no longer counts as
// the served one (sourceRule.counts).
//
// The fingerprint must not move with the location, or the move would end every live grant of the
// profile: ProfileContent and ProfileServedAs are given the credential's attributes, which hold
// no store id. This asserts it rather than trusting the signature.
//
// The control is a listing that holds no such credential, where the row's own store id stands and
// the profile is served by nobody — so a build that answered from the listing whatever it held,
// or that served a credential the store has lost, fails here.
func TestAConvertedProfileFollowsItsCredentialAcrossAStoreMove(t *testing.T) {
	t.Parallel()
	const oldPrefix, newPrefix = "example/move-old/", "example/move-new/"
	r := newRevisionRig(t)
	st := r.st
	appAt := func(name, prefix string) memory.Secret {
		stored := policytest.TypeSecret(name, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp))
		stored.Name = prefix + strings.TrimPrefix(stored.Name, policytest.Prefix)
		return stored
	}
	// storeAt holds two Apps the file serves. An owner then removes the second one's profile row, which
	// leaves its credential row and no profile. CredentialSource cannot tell that from an App whose only
	// profile is an App-operations binding: no set serves either one, so in both the set's own record of
	// where the credential is kept is the only thing left to answer from.
	storeAt := func(prefix string) *memory.Store {
		return memory.New(appAt(convertedApp, prefix), appAt(secondApp, prefix))
	}
	brokerAt := func(prefix string, secrets *memory.Store, profiles policy.Profiles) *policy.Current {
		t.Helper()
		loader := policytest.Bind(policy.Loader{Store: secrets, Configuration: policy.Configuration{Prefix: prefix}}, st)
		loader.Profiles = profiles
		source := &cedarsource.Source{
			DB: st.Pool, Secrets: secrets, Configuration: loader.Configuration, Profiles: loader.Profiles,
			Owners: func() (map[string]string, error) {
				return map[string]string{convertedApp: "ada@example.com", secondApp: "ada@example.com"}, nil
			},
			Evidence: func(context.Context) (cedarsource.Evidence, error) { return cedarsource.Evidence{}, nil },
			Gate: func(context.Context, policygate.Inputs, bool) (policygate.Report, error) {
				return policygate.Report{}, nil
			},
		}
		loader.Policies, loader.Converted = source, source.Converted
		return policytest.Bound(t, loader, st, nil)
	}
	// The conversion runs on the old prefix, with the file still naming the profiles.
	before := brokerAt(oldPrefix, storeAt(oldPrefix),
		converting(t, 1, policytest.AppProfile(convertedApp)+", "+policytest.AppProfile(secondApp), convertedApp, secondApp))
	removeProfileRow(t, r, secondApp)
	was, served := before.Get().Secrets[convertedApp]
	if !served {
		t.Fatalf("%s is served to nobody under %s; the move below is weighed against it being served", convertedApp, oldPrefix)
	}
	if want := policy.TypeSource(policy.TypeGitHubApp, memory.Source(appAt(convertedApp, oldPrefix).Name)); was.Source != want {
		t.Fatalf("under %s %s is served from %q; want %q, where that store keeps it", oldPrefix, convertedApp, was.Source, want)
	}
	// The move: a loader built anew under the new prefix, at the raise that carries it, with the
	// converted entries gone from the file.
	movedStore := storeAt(newPrefix)
	after := brokerAt(newPrefix, movedStore, generation(t, 2, ""))
	is, served := after.Get().Secrets[convertedApp]
	if !served {
		t.Fatalf("%s is served to nobody after the move; its credential row still serves it and the new store holds its secret", convertedApp)
	}
	if want := policy.TypeSource(policy.TypeGitHubApp, memory.Source(appAt(convertedApp, newPrefix).Name)); is.Source != want {
		t.Errorf("after the move %s is served from %q; want %q, where the new store keeps it. A release reads this source, so the old one answers SECRET_NOT_IN_STORE", convertedApp, is.Source, want)
	}
	if is.ProfileDigest != was.ProfileDigest {
		t.Errorf("the move changed %s's fingerprint from %s to %s; where a secret is kept is no input of a profile, and a moved fingerprint ends every live grant of it",
			convertedApp, was.ProfileDigest, is.ProfileDigest)
	}
	// A request made after the move freezes where this broker reads, not the row's pinned id.
	// This machine carries no second prefix, so a frozen old location would not count as the
	// served one and its first release would end the grant (requests' sourceRule).
	moved := &requests.Machine{
		Store: st, Policy: after, Secrets: movedStore, Clock: r.clock, PendingTTL: 24 * time.Hour,
		Audience: "https://move-broker.example", Skew: time.Minute, Replay: (&enroll.Service{Store: st}).Replay,
		Subjects: ciphertest.Identities(t),
	}
	moved.Chain = requests.NewChainVerifier(st, moved.Audience, moved.Skew, after)
	enrollmentID, key := ciphertest.InsertSession(t, st.Pool, "ada@example.com")
	asked, err := moved.Create(t.Context(), ciphertest.Principal(t, moved, enrollmentID), r.signed(moved, key, convertedApp), "")
	if err != nil || asked.State != "granted" || asked.GrantID == nil {
		t.Fatalf("a request for %s after the move = %+v, %v; want a grant at once", convertedApp, asked, err)
	}
	var frozen string
	if err := st.Pool.QueryRow(t.Context(),
		`select source from request_secrets where request_id=$1 and name=$2`, asked.ID, convertedApp).Scan(&frozen); err != nil {
		t.Fatal(err)
	}
	if want := policy.TypeSource(policy.TypeGitHubApp, memory.Source(appAt(convertedApp, newPrefix).Name)); frozen != want {
		t.Errorf("the request made after the move froze %q; want %q, where this broker reads it. A request that freezes the row's pinned id is refused at its first release with no second prefix", frozen, want)
	}
	if _, err := moved.Values(t.Context(), *asked.GrantID, enrollmentID, requests.ReleaseCall{}); errors.Is(err, requests.ErrGrantNotLive) {
		t.Errorf("the release of the grant made after the move = %v; want it live, not ended for a source this broker never read", err)
	}
	// The App-operations route signs as the App from where it is kept now, for a credential the
	// set serves through a profile and for one it serves through none. The second stands for an
	// App bound to App operations alone, which no set serves either, so the store id its row
	// records is the only other thing this could answer.
	for _, name := range []string{convertedApp, secondApp} {
		kind, source, holds := after.Get().CredentialSource(name)
		if !holds || kind != policy.TypeGitHubApp || source != memory.Source(appAt(name, newPrefix).Name) {
			t.Errorf("CredentialSource(%s) after the move = %q, %q, %t; want %q, where this broker reads it and where appops.Route.Do signs from",
				name, kind, source, holds, memory.Source(appAt(name, newPrefix).Name))
		}
	}
	if _, served := after.Get().Secrets[secondApp]; served {
		t.Fatalf("%s is served; this case rests on a credential the set serves through no profile at all", secondApp)
	}
	lost := brokerAt(newPrefix, memory.New(), generation(t, 3, ""))
	if secret, served := lost.Get().Secrets[convertedApp]; served {
		t.Errorf("the control, a listing that holds no %s, serves it from %q; a credential the store has lost is served by nobody", convertedApp, secret.Source)
	}
}

// groupA and groupB are the two groups the policies below read, neither of which any tag or
// profiles-file entry names: a converted policy is the only thing that names them, so a load that
// did not read them from the policies would read them from nothing.
const (
	groupA = "alpha@example.com"
	groupB = "beta@example.com"
)

// unconditionalPermit admits every requester of APP_TEAM at once, so what refuses below is the
// forbid alone and not the converted permit's own group condition.
func unconditionalPermit() policyrev.PolicyRow {
	return policyrev.PolicyRow{
		ID: "owner/" + convertedApp + "/use/APP_TEAM/open", Effect: "permit", Credentials: []string{convertedApp},
		Text: `permit (principal, action == Action::"use", resource == Profile::"APP_TEAM") when { context.decision == "automatic" };`,
	}
}

// forbidAnotB refuses a requester in group A who is not in group B. It is the shape a decision
// cannot answer from either group alone: a build that weighed the two groups together, or that
// weighed neither, gives the same answer under memberships that must differ.
func forbidAnotB() policyrev.PolicyRow {
	return policyrev.PolicyRow{
		ID: "owner/" + convertedApp + "/use/APP_TEAM/forbid-a-not-b", Effect: "forbid", Credentials: []string{convertedApp},
		Text: `forbid (principal, action == Action::"use", resource == Profile::"APP_TEAM") when { principal in Group::"` + groupA +
			`" } unless { principal in Group::"` + groupB + `" };`,
	}
}

// permitInA admits a requester of APP_TEAM who is in group A, and nobody else.
func permitInA() policyrev.PolicyRow {
	return policyrev.PolicyRow{
		ID: "owner/" + convertedApp + "/use/APP_TEAM/in-a", Effect: "permit", Credentials: []string{convertedApp},
		Text: `permit (principal in Group::"` + groupA + `", action == Action::"use", resource == Profile::"APP_TEAM") when { context.decision == "automatic" };`,
	}
}

// teamReading is convertedTeam with rows added to the committed policy store and adopted by the
// live process, and with every group each test reads given a membership to start from: the rig,
// the directory, the process and a machine of it. Each group is set, so every answer below starts
// from a read that was made, and a test marks stale exactly what it is about.
func teamReading(t *testing.T, member []string, rows ...policyrev.PolicyRow) (*revisionRig, *groupstest.Directory, *policy.Current, *requests.Machine) {
	t.Helper()
	r, dir, current := convertedTeam(t)
	for _, group := range []string{groupA, groupB} {
		if slices.Contains(member, group) {
			dir.Set(group, "ada@example.com")
			continue
		}
		dir.Set(group, "bob@example.com")
	}
	next := applyPut(t, r, policyrev.Rows{Policies: rows})
	set, err := current.AtHeadRevision(t.Context())
	if err != nil || set.Head.Revision != next.Revision {
		t.Fatalf("AtHeadRevision after the policies were added published revision %d, %v; want the committed %d", set.Head.Revision, err, next.Revision)
	}
	return r, dir, current, r.machineOf(current)
}

// onlyPermit is convertedTeam with every use permit the conversion wrote removed first, and ada
// read in group A, so the permits given are the only ones that admit APP_TEAM and an unread group
// they read is the whole of the question.
func onlyPermit(t *testing.T, rows ...policyrev.PolicyRow) (*revisionRig, *groupstest.Directory, *requests.Machine) {
	t.Helper()
	r, dir, current := convertedTeam(t)
	dir.Set(groupA, "ada@example.com")
	removeUsePermits(t, r)
	next := applyPut(t, r, policyrev.Rows{Policies: rows})
	set, err := current.AtHeadRevision(t.Context())
	if err != nil || set.Head.Revision != next.Revision {
		t.Fatalf("AtHeadRevision after the permits were added published revision %d, %v; want the committed %d", set.Head.Revision, err, next.Revision)
	}
	return r, dir, r.machineOf(current)
}

// grantOf is a live grant of APP_TEAM held by a session of ada's, which has already carried one
// release through every policy check: the positive each test below is weighed against.
func grantOf(t *testing.T, r *revisionRig, m *requests.Machine) heldGrant {
	t.Helper()
	enrollment, key := ciphertest.InsertSession(t, r.st.Pool, "ada@example.com")
	request, err := m.Create(t.Context(), ciphertest.Principal(t, m, enrollment), r.signed(m, key, "APP_TEAM"), "")
	if err != nil || request.State != "granted" || request.GrantID == nil {
		t.Fatalf("Create(APP_TEAM) = %+v, %v; want a grant at once, which everything below is weighed against", request, err)
	}
	g := heldGrant{id: *request.GrantID, enrollment: enrollment}
	if got := releaseOutcome(t, m, g); got != "policy passed" {
		t.Fatalf("the first release, with every group read, = %q; want it to pass", got)
	}
	return g
}

// TestForbidOnOneGroupAndNotAnotherPausesTheGrant: a forbid that bites on membership of A without
// membership of B, over an unconditional permit:
//
//   - with both groups read, the four memberships give the two answers the rule states, so the
//     rule is shown to be live before any group goes unread;
//   - where a membership of an unread group would refuse the grant, the grant is paused: nothing
//     is released and revoked_at stays null. That is so with A unread, with B unread and with
//     both unread, each of which leaves a different membership open;
//   - a current read that rules the forbid out resumes that very grant, by its own id and with
//     no new request;
//   - and a current read under which the forbid bites ends it for good.
//
// The pause and the end are read from the grant's own row, not from the words of the refusal,
// which are the same for both.
func TestForbidOnOneGroupAndNotAnotherPausesTheGrant(t *testing.T) {
	t.Parallel()
	t.Run("every membership of both groups, each read freshly", func(t *testing.T) {
		t.Parallel()
		for _, c := range []struct {
			member  []string
			granted bool
		}{
			{nil, true},
			{[]string{groupB}, true},
			{[]string{groupA, groupB}, true},
			{[]string{groupA}, false},
		} {
			r, _, _, m := teamReading(t, c.member, unconditionalPermit(), forbidAnotB())
			state := askState(t, r, m, "ada@example.com", "APP_TEAM")
			if granted := state == "granted"; granted != c.granted {
				t.Errorf("a request by a member of %v = %q; want granted %t: the forbid bites on %s without %s and on nothing else", c.member, state, c.granted, groupA, groupB)
			}
		}
	})

	// Each case leaves open a membership under which the forbid bites, so each must pause. The
	// reads that follow rule the forbid out and then let it bite, so one case covers the pause,
	// the resume and the end.
	for _, c := range []struct {
		what    string
		member  []string
		stale   []string
		rules   map[string][]string
		refuses map[string][]string
	}{
		{
			what: "the group the forbid reads first is unread", member: nil, stale: []string{groupA},
			rules: map[string][]string{groupA: {"bob@example.com"}}, refuses: map[string][]string{groupA: {"ada@example.com"}},
		},
		{
			what: "the group that rules the forbid out is unread", member: []string{groupA, groupB}, stale: []string{groupB},
			rules: map[string][]string{groupB: {"ada@example.com"}}, refuses: map[string][]string{groupB: {"bob@example.com"}},
		},
		{
			what: "both groups are unread", member: []string{groupA, groupB}, stale: []string{groupA, groupB},
			rules:   map[string][]string{groupA: {"ada@example.com"}, groupB: {"ada@example.com"}},
			refuses: map[string][]string{groupB: {"bob@example.com"}},
		},
	} {
		t.Run(c.what, func(t *testing.T) {
			t.Parallel()
			r, dir, _, m := teamReading(t, c.member, unconditionalPermit(), forbidAnotB())
			g := grantOf(t, r, m)
			for _, group := range c.stale {
				dir.MarkStale(group)
			}
			if state := askState(t, r, m, "ada@example.com", "APP_TEAM"); state == "granted" {
				t.Errorf("a new request while %v is unread was granted; a membership that would refuse it cannot be ruled out, so nothing new rests on it", c.stale)
			}
			if _, err := m.Values(t.Context(), g.id, g.enrollment, requests.ReleaseCall{}); !errors.Is(err, requests.ErrGrantNotLive) {
				t.Fatalf("the release while %v is unread = %v; want it refused", c.stale, err)
			}
			if !grantLive(t, r, g.id) {
				t.Fatalf("the unread group ended grant %s; a doubt pauses a live grant and never ends it, since a read may yet rule the forbid out", g.id)
			}
			for group, members := range c.rules {
				dir.Set(group, members...)
			}
			if got := releaseOutcome(t, m, g); got != "policy passed" {
				t.Fatalf("the release after a read that rules the forbid out = %q; want the same grant %s to resume, with no new request", got, g.id)
			}
			for group, members := range c.refuses {
				dir.Set(group, members...)
			}
			if got := releaseOutcome(t, m, g); !strings.HasPrefix(got, "ended") {
				t.Fatalf("the release once the groups are read and the forbid bites = %q; want the grant ended: a membership read is no doubt", got)
			}
			if grantLive(t, r, g.id) {
				t.Fatalf("grant %s is still live after the forbid was read as biting; a refusal the policy states ends a grant for good", g.id)
			}
		})
	}

	t.Run("an unread group that cannot change the answer", func(t *testing.T) {
		t.Parallel()
		// ada is read in B, which rules the forbid out whatever A says, so A going unread leaves
		// no membership that refuses her: an unrelated doubt must block nothing.
		r, dir, _, m := teamReading(t, []string{groupA, groupB}, unconditionalPermit(), forbidAnotB())
		g := grantOf(t, r, m)
		dir.MarkStale(groupA)
		if got := releaseOutcome(t, m, g); got != "policy passed" {
			t.Fatalf("the release while %s is unread = %q; ada is read in %s, which rules the forbid out under either membership of %s", groupA, got, groupB, groupA)
		}
		if state := askState(t, r, m, "ada@example.com", "APP_TEAM"); state != "granted" {
			t.Errorf("a new request while %s is unread = %q; want granted: an unread group that cannot change the answer blocks nothing", groupA, state)
		}
	})
}

// TestPermitReadingAnUnreadGroupPausesTheGrant is the same three outcomes for a permit rather
// than a forbid: a permit that admits only members of A proves nothing while A is unread, so the
// grant pauses; a current read of A resumes that grant; and a read that does not list ada ends
// it. A permit that cannot be proved must allow nothing, which is the half a forbid cannot show.
//
// The positive, a release while A is read, comes first (grantOf).
func TestPermitReadingAnUnreadGroupPausesTheGrant(t *testing.T) {
	t.Parallel()
	r, dir, m := onlyPermit(t, permitInA())
	g := grantOf(t, r, m)
	dir.MarkStale(groupA)
	if _, err := m.Values(t.Context(), g.id, g.enrollment, requests.ReleaseCall{}); !errors.Is(err, requests.ErrGrantNotLive) {
		t.Fatalf("the release while %s is unread = %v; want it refused: the permit that admits this grant cannot be proved", groupA, err)
	}
	if !grantLive(t, r, g.id) {
		t.Fatalf("the unread group ended grant %s; an unproved permit pauses a grant and never ends it", g.id)
	}
	dir.Set(groupA, "ada@example.com")
	if got := releaseOutcome(t, m, g); got != "policy passed" {
		t.Fatalf("the release after a current read of %s = %q; want the same grant %s to resume", groupA, got, g.id)
	}
	dir.Set(groupA, "bob@example.com")
	if got := releaseOutcome(t, m, g); !strings.HasPrefix(got, "ended") {
		t.Fatalf("the release once %s is read without ada = %q; want the grant ended", groupA, got)
	}
	if grantLive(t, r, g.id) {
		t.Fatalf("grant %s is still live once the group that permitted it no longer lists its holder", g.id)
	}
}

// TestAnUnreadGroupMovingTheKindPausesTheGrant is the release case where an unread group moves
// the answer to a stricter kind rather than to a refusal: a grant given automatically through
// group A, with A unread and a second permit that lets a person approve the same name. Cedar
// answers the person's kind, and a grant given automatically is refused under it — paused, with
// nothing released and revoked_at null, as it is under a denial — and the same grant resumes
// when A is read with ada in it.
//
// The resume is the control: it is what shows the refusal is the unread group's doing and not
// the person's permit, which stands in both halves.
func TestAnUnreadGroupMovingTheKindPausesTheGrant(t *testing.T) {
	t.Parallel()
	person := policyrev.PolicyRow{
		ID: "owner/" + convertedApp + "/use/APP_TEAM/person", Effect: "permit", Credentials: []string{convertedApp},
		Text: `permit (principal, action == Action::"use", resource == Profile::"APP_TEAM") when { context.decision == "person" };`,
	}
	r, dir, m := onlyPermit(t, permitInA(), person)
	g := grantOf(t, r, m)
	dir.MarkStale(groupA)
	if state := askState(t, r, m, "ada@example.com", "APP_TEAM"); state == "granted" {
		t.Errorf("a new request while %s is unread was granted at once; the automatic permit cannot be proved, so the person's permit is what answers", groupA)
	}
	if _, err := m.Values(t.Context(), g.id, g.enrollment, requests.ReleaseCall{}); !errors.Is(err, requests.ErrGrantNotLive) {
		t.Fatalf("the release while %s is unread = %v; want it refused: this grant was given automatically and the live answer is a person's approval", groupA, err)
	}
	if !grantLive(t, r, g.id) {
		t.Fatalf("the unread group ended grant %s; an answer that went stricter under a doubt pauses the grant, which a read of the group may undo", g.id)
	}
	dir.Set(groupA, "ada@example.com")
	if got := releaseOutcome(t, m, g); got != "policy passed" {
		t.Fatalf("the control, a current read of %s that lists ada, = %q; want the same grant %s to release, which is what makes the refusal above the unread group's", groupA, got, g.id)
	}
	// A read that does not list ada leaves the person's permit as the answer, so the grant is
	// refused as it was under the doubt, and is not revoked: an answer that asks for an approval
	// is no denial, and a tag-decided name that moves to an approval keeps its grant's row too.
	dir.Set(groupA, "bob@example.com")
	if _, err := m.Values(t.Context(), g.id, g.enrollment, requests.ReleaseCall{}); !errors.Is(err, requests.ErrGrantNotLive) {
		t.Fatalf("the release once %s is read without ada = %v; want it refused: only a person may approve this name for her now", groupA, err)
	}
	if !grantLive(t, r, g.id) {
		t.Fatalf("grant %s was revoked when the answer moved to a person's approval; only a denial ends a grant", g.id)
	}
}

// ownerOfRow is rows with credential's owner set to owner, which is the change every test below
// makes: the one field whose move every profile row of that credential inherits
// (policy.secretOfRows), so one change moves the effective owner of each served name.
func ownerOfRow(t *testing.T, rows policyrev.Rows, credential, owner string) policyrev.Rows {
	t.Helper()
	next := rows
	next.Credentials = slices.Clone(rows.Credentials)
	for i := range next.Credentials {
		if next.Credentials[i].Name == credential {
			next.Credentials[i].Attributes.Owner = owner
			return next
		}
	}
	t.Fatalf("the policy store holds no credential row for %s", credential)
	return rows
}

// changedActors is the actor of every policy.changed row, by the served name it records, in the
// order the rows were written.
func changedActors(t *testing.T, r *revisionRig) map[string][]string {
	t.Helper()
	rows, err := r.st.Pool.Query(t.Context(), `select actor, detail from audit where kind='policy.changed' order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	byName := map[string][]string{}
	for rows.Next() {
		var actor string
		var raw []byte
		if err := rows.Scan(&actor, &raw); err != nil {
			t.Fatal(err)
		}
		var detail struct {
			Name string `json:"name"`
		}
		if err := json.Unmarshal(raw, &detail); err != nil {
			t.Fatal(err)
		}
		byName[detail.Name] = append(byName[detail.Name], actor)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return byName
}

// textRows is the rows the policy store holds with one more permit of convertedApp: the change
// that moves no served name's owner, tier, requesters, grant cap or judge.
func textRows(t *testing.T, r *revisionRig) policyrev.Rows {
	t.Helper()
	rows := heldRows(t, r)
	rows.Policies = append(slices.Clone(rows.Policies), policyrev.PolicyRow{
		ID: "owner/" + convertedApp + "/use/" + convertedApp + "/text", Effect: "permit", Credentials: []string{convertedApp},
		Text: `permit (principal in Person::"bob@example.com", action == Action::"use", resource == Profile::"` + convertedApp + `") when { context.decision == "automatic" };`,
	})
	return rows
}

// TestAConfirmedChangeAuditsEachServedNameItMoves is the audit half of the checked write path: a
// change of the policy store alone that moves a credential's owner writes one policy.changed row
// for each name served from it, with the person who confirmed as its actor, and the revision it
// commits holds what the new rows serve rather than a copy of the head's. Both are what
// cmd/cipherd/README.md:417 and policy.go's own paragraph promise.
//
// The three parts are one test because each is only meaningful beside the others:
//
//   - a change of a policy's text alone, which moves no served name's owner, tier, requesters,
//     grant cap or judge, writes no row. It runs first, so the rows below are this change's and
//     not the write path's for any change at all;
//   - the owner change writes its rows, named and actored;
//   - a load on a second process then commits no revision and writes no further row. A revision
//     whose audited member were the head's would leave that load to find a difference and record
//     this change as its own, which is the fault this test exists for.
func TestAConfirmedChangeAuditsEachServedNameItMoves(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	file := converting(t, 1, policytest.AppProfile(convertedApp), convertedApp)
	first := storeBroker(t, r, file)
	head := r.head()
	if head.Revision == 0 {
		t.Fatal("the converting load committed no revision")
	}
	if _, served := first.Get().Secrets[convertedApp]; !served {
		t.Fatalf("%s is served to nobody after the conversion; every row below is of a served name", convertedApp)
	}

	text := applyPolicyChangeOn(t, r, first, policyrev.PolicyChange{Put: policyrev.Rows{Policies: []policyrev.PolicyRow{{
		ID: "owner/" + convertedApp + "/use/" + convertedApp + "/text", Effect: "permit", Credentials: []string{convertedApp},
		Text: `permit (principal in Person::"bob@example.com", action == Action::"use", resource == Profile::"` + convertedApp + `") when { context.decision == "automatic" };`,
	}}}}, textRows(t, r))
	if text.Revision <= head.Revision {
		t.Fatalf("the policy text change committed revision %d over %d", text.Revision, head.Revision)
	}
	if rows := changedActors(t, r); len(rows) != 0 {
		t.Fatalf("a change of a policy's text alone wrote policy.changed rows %v; it moves no served name's owner, tier, requesters, grant cap or judge", rows)
	}

	const handed = "group:owners@example.com"
	moved := applyPolicyChangeOn(t, r, first, policyrev.PolicyChange{Put: policyrev.Rows{
		Credentials: ownerOfRow(t, heldRows(t, r), convertedApp, handed).Credentials,
	}}, ownerOfRow(t, heldRows(t, r), convertedApp, handed))
	if moved.Revision <= text.Revision {
		t.Fatalf("the hand-over committed revision %d over %d", moved.Revision, text.Revision)
	}
	actors := changedActors(t, r)
	if got := actors[convertedApp]; len(got) != 1 || got[0] != "ada@example.com" {
		t.Fatalf("the hand-over wrote %v for %s; want one row, whose actor is the person who confirmed", got, convertedApp)
	}
	if fields := changeRows(t, r)[convertedApp]; len(fields) != 1 || len(fields[0]) != 1 || fields[0]["owner"].New != handed {
		t.Fatalf("the hand-over's row for %s records %v; want the owner alone, moved to %s", convertedApp, fields, handed)
	}
	revisions, written := r.counts()

	// A second process, which has read none of this: its load commits nothing, because the
	// revision the change committed already holds what these rows serve.
	second := storeBroker(t, r, file)
	if got := second.Get().Head.Revision; got != moved.Revision {
		t.Fatalf("the second process published revision %d; want the committed %d", got, moved.Revision)
	}
	if nowRevisions, nowWritten := r.counts(); nowRevisions != revisions || nowWritten != written {
		t.Fatalf("a load on a second process left %d revisions and %d policy.changed rows; the change left %d and %d. A revision that recorded the head's served names rather than its own makes that load record this change again",
			nowRevisions, nowWritten, revisions, written)
	}
	if actor := changedActors(t, r)[convertedApp]; len(actor) != 1 {
		t.Fatalf("%s has %d policy.changed rows after the second process loaded; want the one the change wrote", convertedApp, len(actor))
	}
}

// TestAChangeIsBuiltOnWhatThisProcessHasCommitted covers the three things the candidate rests on
// beyond its members: a re-read that moves this process's own observations commits them before a
// change is built on them, a head this process does not serve builds nothing, and a row a load
// writes names the broker rather than a person.
//
// The first part is the liveness one. Current.reread commits the merged observations
// (current.go:1328) and installs them only where the committed head's digest is the one they
// give (current.go:1342), so c.base is never ahead of the head's own sources; a build that let
// it drift would refuse every confirmation on this process until its next full load, and
// proposing again would not help.
func TestAChangeIsBuiltOnWhatThisProcessHasCommitted(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	c := storeBroker(t, r, converting(t, 1, policytest.AppProfile(convertedApp), convertedApp))
	converted := r.head()
	if converted.Revision == 0 {
		t.Fatal("the converting load committed no revision")
	}

	// A head this process does not serve: the revision before the conversion committed.
	stale := converted
	stale.Revision--
	if _, err := c.PolicyChangeCandidate(t.Context(), stale, heldPolicies(t, r, converted.Revision)); !errors.Is(err, policyrev.ErrConfiguration) {
		t.Fatalf("a candidate on revision %d, which this process does not serve, = %v; want policyrev.ErrConfiguration, which the write path answers POLICY_CONFIGURATION_MOVED", stale.Revision, err)
	}

	// A re-read that finds a changed tag, and then a confirmation. The change has to be one the
	// observation holds: answers (current.go:1468) compares the served secret, the version, the
	// refusal, the wait and the listing's own metadata (sourceMetadata, revision.go:86), none of
	// which a new value of a plain secret moves — such a re-read commits nothing, and there is
	// then no new head to confirm against.
	r.retag("KEY", policy.TagOwner, "bob@example.com")
	mustReread(t, c, "KEY")
	reread := r.head()
	if reread.Revision <= converted.Revision {
		t.Fatalf("the re-read left the head at revision %d; a retag of a served secret is a new observation, and this test rests on it committing one", reread.Revision)
	}
	if _, err := c.PolicyChangeCandidate(t.Context(), reread, heldPolicies(t, r, reread.Revision)); err != nil {
		t.Fatalf("a candidate after a re-read that moved this process's observations = %v; the re-read commits what it reads, so every confirmation on this process must go through", err)
	}

	// A load's own row names the broker: the tier a full load reads moves the served name's
	// effective tier, which is one of the five fields a policy.changed row records. The name is one
	// the conversion did not move, since the tags of a moved credential decide nothing.
	before := len(changedActors(t, r)["KEY"])
	r.retag("KEY", policy.TagTier, policy.TierHuman)
	mustRefresh(t, c)
	actors := changedActors(t, r)["KEY"]
	if len(actors) != before+1 || actors[len(actors)-1] != "broker" {
		t.Fatalf("the load's policy.changed rows for KEY are %v, %d before it; want one more, naming the broker, since no person made it", actors, before)
	}
}

// startCheckRig is a deployment that stores one GitHub App credential and serves one profile of it, on an
// empty database and a profiles file that converts it: the shape every case below starts from.
func startCheckRig(t *testing.T) (*revisionRig, policy.Loader) {
	t.Helper()
	r := newRevisionRig(t)
	r.secrets.Put(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)))
	return r, storeBrokerLoader(t, r, converting(t, 1, policytest.AppProfile(convertedApp), convertedApp))
}

// conversionRecorded is whether the policy store records this deployment's conversion, the fact a
// later load reads and that no row carries.
func conversionRecorded(t *testing.T, loader policy.Loader) bool {
	t.Helper()
	recorded, err := loader.Converted(t.Context())
	if err != nil {
		t.Fatalf("read the conversion record: %v", err)
	}
	return recorded
}

// TestAConversionIsHeldToWhatThisProcessCanStartOn: a conversion is weighed against the checks
// this process's own start makes on the rows it would leave (Loader.CheckRows, cmd/cipherd's
// storedProxyStart) before anything is committed or offered.
//
//   - a conversion whose rows this process could not start on is refused: no revision, no
//     conversion record, nothing for another process to adopt, so the pods serving the generation
//     before it go on serving, and the message names what is missing;
//   - the same conversion with that setting present commits, and a process whose profiles file
//     has lost the entries — the state after the change that follows a conversion — starts on the rows alone and serves the name;
//   - a host this process's proxy certificate does not sign stops no conversion: such a name is
//     served to nobody by this pod (ReasonProxyHostUnsigned) while every other pod goes on, so a
//     certificate decides what one process serves and never what the fleet commits.
//
// Its control is policy/testdata/mutants/policy-conversion-start-check-not-called.patch, under
// which the first case converts.
func TestAConversionIsHeldToWhatThisProcessCanStartOn(t *testing.T) {
	t.Parallel()

	t.Run("a conversion this process could not start on commits nothing", func(t *testing.T) {
		t.Parallel()
		r, loader := startCheckRig(t)
		const missing = "fixture: a setting the start of these rows needs"
		var seen []policyrev.Rows
		loader.CheckRows = func(rows policyrev.Rows) error {
			seen = append(seen, rows)
			return errors.New(missing)
		}
		before := r.head()
		beforeRevisions, _ := r.counts()
		_, err := r.start(loader)
		if !errors.Is(err, policy.ErrConversionUnservable) || !strings.Contains(err.Error(), missing) {
			t.Fatalf("the load of a conversion this process could not start on = %v; want policy.ErrConversionUnservable naming %q", err, missing)
		}
		if len(seen) != 1 {
			t.Fatalf("the check ran %d times; want once, over the rows the conversion would leave", len(seen))
		}
		if len(seen[0].Credentials) == 0 {
			t.Errorf("the check was given %d credential rows; want the ones the conversion moves, which is what a start reads", len(seen[0].Credentials))
		}
		if now := r.head(); now.Revision != before.Revision {
			t.Errorf("the refused conversion moved the head from revision %d to %d; a process that cannot start on its own rows writes none of them", before.Revision, now.Revision)
		}
		if revisions, _ := r.counts(); revisions != beforeRevisions {
			t.Errorf("the refused conversion left %d revisions; want the %d there were, so nothing is there for another process to adopt", revisions, beforeRevisions)
		}
		if conversionRecorded(t, loader) {
			t.Error("the refused conversion recorded itself; a later load would then refuse every GitHub App secret for a conversion that never committed")
		}
	})

	t.Run("the same conversion commits once the setting is there, and a process starts on the rows alone", func(t *testing.T) {
		t.Parallel()
		r, loader := startCheckRig(t)
		loader.CheckRows = func(policyrev.Rows) error { return nil }
		if _, err := r.start(loader); err != nil {
			t.Fatalf("the load of the same conversion with the setting present: %v", err)
		}
		if !conversionRecorded(t, loader) {
			t.Fatal("the load committed no conversion where its check passed")
		}
		// The next profiles file deletes the entries the conversion moved, so the rows must
		// carry the name alone.
		// Another file is another generation: one generation names one file (Head.Admits).
		after, err := r.raise(storeBrokerLoader(t, r, generation(t, 2, "")))
		if err != nil {
			t.Fatalf("a process whose profiles file has lost the converted entries: %v", err)
		}
		if _, served := after.Get().Secrets[convertedApp]; !served {
			t.Fatalf("%s is served to nobody by a process that started on the rows alone; the rows are what holds it once the file's entries are gone", convertedApp)
		}
	})

	t.Run("a host this certificate does not sign stops no conversion", func(t *testing.T) {
		t.Parallel()
		r := newRevisionRig(t)
		r.secrets.Put(policytest.Proxied(policytest.TypeSecret(convertedApp, "ada@example.com", policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)), "github"))
		loader := storeBrokerLoader(t, r, converting(t, 1, policytest.AppProfile(convertedApp), convertedApp))
		loader.SignsHost = func(string) bool { return false }
		current, err := r.start(loader)
		if err != nil {
			t.Fatalf("a process whose certificate signs no host refused the conversion: %v; such a host is served to nobody here, and every other pod goes on as before", err)
		}
		if !conversionRecorded(t, loader) {
			t.Fatal("a process whose certificate signs no host committed no conversion")
		}
		unsigned := false
		for _, refusal := range current.Get().Refused {
			unsigned = unsigned || refusal.Reason == policy.ReasonProxyHostUnsigned
		}
		if _, served := current.Get().Secrets[convertedApp]; served || !unsigned {
			t.Fatalf("%s is served %t and its refusals are %+v; want it refused %s here, or this case never reached the certificate",
				convertedApp, served, current.Get().Refused, policy.ReasonProxyHostUnsigned)
		}
	})
}
