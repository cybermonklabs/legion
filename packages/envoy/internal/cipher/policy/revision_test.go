package policy_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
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
func (r *revisionRig) head() store.PolicyHead {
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

func TestTheFirstRevisionWritesNoRow(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	c := r.current()
	requireCounts(t, r, 1, 0)
	if c.Get().Head.Revision != r.head().Revision || c.Get().Head.Revision == 0 {
		t.Fatal("published an uncommitted set")
	}
}
func TestALoadThatFindsNoChangeWritesNoRow(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	c := r.current()
	r.clock.Advance(time.Minute)
	mustRefresh(t, c)
	requireCounts(t, r, 1, 0)
	if !r.head().ValidatedAt.Equal(r.clock.Now()) {
		t.Fatal("unchanged full load did not validate")
	}
}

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
				var err error
				c, err = r.start(r.loader)
				if err != nil {
					t.Fatal(err)
				}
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
				var err error
				c, err = r.start(r.loader)
				if err != nil {
					t.Fatal(err)
				}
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
				if err := testwait.Receive(t, "A's refused same-change commit", done); !errors.Is(err, policy.ErrHeadMoved) {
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

func TestALoadCommitsOnlyOverTheHeadItStartedFrom(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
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
	if err := testwait.Receive(t, "conflicting full load", answer); !errors.Is(err, policy.ErrHeadMoved) {
		t.Fatalf("conflicting load = %v", err)
	}
	after := r.head()
	if a.Get() != before || after.Revision != head.Revision || !after.ValidatedAt.Equal(head.ValidatedAt) {
		t.Fatal("conflicting completion published or validated")
	}
	requireCounts(t, r, 2, 1)
}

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
	if _, err := r.st.Pool.Exec(t.Context(), `create function reject_revision() returns trigger language plpgsql as $$ begin raise exception 'fixture insert refused'; end $$; create trigger reject_revision before insert on policy_revisions for each row execute function reject_revision()`); err != nil {
		t.Fatal(err)
	}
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

func TestProfileGenerationsCannotMoveBackwards(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"lower_commits_first", "higher_commits_first"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			low, high := r.loader, r.loader
			low.Profiles = generation(t, 1, "")
			high.Profiles = generation(t, 2, "")
			// Both initial loads list from the empty head before either commits.
			lowEntered, lowRelease, lowDone := r.gatedStart(low, nil, nil)
			highEntered, highRelease, highDone := r.gatedStart(high, nil, nil)
			testwait.Receive(t, "the generation-1 listing", lowEntered)
			testwait.Receive(t, "the generation-2 listing", highEntered)
			var lowPod, highPod startedPod
			if row == "lower_commits_first" {
				close(lowRelease)
				lowPod = testwait.Receive(t, "the generation-1 activation", lowDone)
				close(highRelease)
				highPod = testwait.Receive(t, "the generation-2 activation", highDone)
			} else {
				close(highRelease)
				highPod = testwait.Receive(t, "the generation-2 activation", highDone)
				close(lowRelease)
				lowPod = testwait.Receive(t, "the generation-1 activation", lowDone)
			}
			if highPod.err != nil {
				t.Fatal(highPod.err)
			}
			head := r.head()
			if head.ProfileGeneration != 2 || highPod.current.Get().Head.Revision != head.Revision {
				t.Fatalf("activation ended at generation %d revision %d, its pod at revision %d; want generation 2 at the head", head.ProfileGeneration, head.Revision, highPod.current.Get().Head.Revision)
			}
			if row == "higher_commits_first" && !errors.Is(lowPod.err, store.ErrPolicyConfiguration) {
				t.Fatalf("generation 1 after generation 2 = %v, want a configuration conflict", lowPod.err)
			}
			if _, err := r.start(low); !errors.Is(err, store.ErrPolicyConfiguration) {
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
	if _, err := r.start(other); !errors.Is(err, store.ErrPolicyConfiguration) {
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
		c, err := r.start(l)
		if err != nil {
			t.Fatal(err)
		}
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
				if !errors.Is(err, store.ErrPolicyConfiguration) {
					t.Fatalf("conflicting startup = %v", err)
				}
			case "three_moved_heads":
				if !errors.Is(err, policy.ErrHeadMoved) || calls.Load() != 3 {
					t.Fatalf("startup = %v, listings=%d", err, calls.Load())
				}
			}
		})
	}
}

func TestOnlyAFullyLoadedProfileGenerationCanActivate(t *testing.T) {
	t.Parallel()
	for _, row := range []string{"failed_list", "failed_describe", "failed_commit", "partial_reread"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			serving := r.current()
			published, head := serving.Get(), r.head()
			// The next generation's listing differs from the head on KEY, so its load re-describes KEY.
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
				if _, err := r.st.Pool.Exec(t.Context(), `create function reject_revision() returns trigger language plpgsql as $$ begin raise exception 'fixture insert refused'; end $$; create trigger reject_revision before insert on policy_revisions for each row execute function reject_revision()`); err != nil {
					t.Fatal(err)
				}
			}
			if row == "partial_reread" {
				candidate := store.PolicyCandidate{Base: head.Revision, SnapshotDigest: "new", ProfileGeneration: 1, ConfigurationDigest: head.ConfigurationDigest}
				if _, err := r.st.CommitPolicyRevision(t.Context(), candidate); !errors.Is(err, store.ErrPolicyIncomplete) {
					t.Fatalf("partial activation = %v", err)
				}
			} else if c, err := r.start(next); err == nil {
				t.Fatalf("generation 1 activated at revision %d although its load or commit failed", c.Get().Head.Revision)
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

func TestOneGenerationCannotNameDifferentPolicyConfigs(t *testing.T) {
	t.Parallel()
	changes := map[string]func(*policy.Configuration){
		"store": func(c *policy.Configuration) { c.StoreProvider = "gcp-secret-manager" }, "prefix": func(c *policy.Configuration) { c.Prefix = "other/" }, "second_prefix": func(c *policy.Configuration) { c.SecondPrefix = "other/" }, "key": func(c *policy.Configuration) { c.KeySelection = "another-key" }, "source_prefix": func(c *policy.Configuration) { c.SourcePrefix = "other:" }, "second_source_prefix": func(c *policy.Configuration) { c.SecondSourcePrefix = "other:" }, "services": func(c *policy.Configuration) { c.RegisteredServices = []string{"service"} }, "service_accounts": func(c *policy.Configuration) { c.ServiceAccounts = map[string]string{"KEY": "account@example.com"} }, "project_checks": func(c *policy.Configuration) { c.ProjectChecks = true }, "uppercase": func(c *policy.Configuration) { c.UppercaseNamesOff = true }, "service_delegation": func(c *policy.Configuration) { c.ServiceEnrollers = map[string]string{"launch": "service"} }, "signin": func(c *policy.Configuration) { c.SignInOff = true }, "github_switch": func(c *policy.Configuration) { c.GitHubAppFieldOff = true }, "github_requesters": func(c *policy.Configuration) { c.GitHubAppFieldRequesters = []string{"ada@example.com"} }, "github_secrets": func(c *policy.Configuration) { c.GitHubAppFieldSecrets = []string{"KEY"} },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newRevisionRig(t)
			if name == "signin" {
				r.retag("KEY", policy.TagTier, policy.TierHuman)
			}
			r.current()
			other := r.loader
			change(&other.Configuration)
			other.Services = other.Configuration.RegisteredServices
			other.ServiceAccounts = other.Configuration.ServiceAccounts
			other.ProjectChecks = other.Configuration.ProjectChecks
			other.UppercaseNamesOff = other.Configuration.UppercaseNamesOff
			if name == "prefix" {
				other.Prefix = other.Configuration.Prefix
			}
			if _, err := r.start(other); !errors.Is(err, store.ErrPolicyConfiguration) {
				t.Fatalf("configuration conflict started: %v", err)
			}
			other.Profiles = generation(t, 1, "")
			c, err := r.start(other)
			if err != nil {
				t.Fatal(err)
			}
			if c.Get().Head.ConfigurationDigest == r.currentDigest() {
				t.Fatal("higher generation did not bind changed configuration")
			}
			requestWithConfiguration(t, r, c, other.Configuration, name)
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

// Every accepted higher-generation configuration reaches a real request machine. These
// authorization options are the configuration object used for that request, not just a digest
// fixture; namespace/uppercase changes refuse the name, and sign-in-off denies a human ask.
func requestWithConfiguration(t *testing.T, r *revisionRig, current *policy.Current, configuration policy.Configuration, row string) {
	t.Helper()
	enrollment, key := ciphertest.InsertSession(t, r.st.Pool, "ada@example.com")
	machine := &requests.Machine{
		Store: r.st, Policy: current, Secrets: r.secrets, Clock: r.clock, PendingTTL: 24 * time.Hour,
		Audience: "https://revision-broker.example", Skew: time.Minute, Replay: (&enroll.Service{Store: r.st}).Replay,
		Subjects: ciphertest.Identities(t), SourcePrefix: configuration.SourcePrefix, SecondSourcePrefix: configuration.SecondSourcePrefix,
		SignInOff: configuration.SignInOff, GitHubAppFieldOff: configuration.GitHubAppFieldOff,
		GitHubAppFieldRequesters: strings.Join(configuration.GitHubAppFieldRequesters, " "),
		GitHubAppFieldSecrets:    strings.Join(configuration.GitHubAppFieldSecrets, " "),
		ServiceEnrollers:         map[string][]string{},
	}
	for enroller, services := range configuration.ServiceEnrollers {
		machine.ServiceEnrollers[enroller] = strings.Fields(services)
	}
	signed, err := record.Sign(key, machine.Audience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: "KEY", Actions: []string{"inject"}}}, "use the activated configuration", "", nil, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	request, err := machine.Create(t.Context(), enrollment, signed, "")
	if row == "prefix" || row == "uppercase" {
		if !errors.Is(err, policy.ErrUnknownSecret) {
			t.Fatalf("activated name policy = %+v %v", request, err)
		}
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	want := "granted"
	if row == "signin" {
		want = "denied"
	}
	if request.State != want {
		t.Fatalf("activated policy request=%+v, want %s", request, want)
	}
	var revision int64
	if err := r.st.Pool.QueryRow(t.Context(), `select policy_revision from requests where id=$1`, request.ID).Scan(&revision); err != nil {
		t.Fatal(err)
	}
	if revision != current.Get().Head.Revision {
		t.Fatalf("request revision=%d, activated revision=%d", revision, current.Get().Head.Revision)
	}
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
			candidate := store.PolicyCandidate{Base: head.Revision, SnapshotDigest: head.SnapshotDigest, ProfileGeneration: head.ProfileGeneration, ProfileFileDigest: head.ProfileFileDigest, ConfigurationDigest: head.ConfigurationDigest, DescriptorVersion: head.DescriptorVersion, Snapshot: head.Snapshot, Full: true, Started: head.ValidatedAt.Add(time.Minute)}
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
	// Two replicas start from committed B and both list and describe the older view at once.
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
				if _, err := r.start(next); err != nil {
					t.Fatal(err)
				}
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
			if !r.head().ValidatedAt.Equal(before.ValidatedAt) {
				t.Fatal("partial read borrowed or refreshed validation")
			}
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
			// The listing predates every write below and never catches up.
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
			set, err := l.Load(t.Context())
			if err != nil {
				t.Fatal(err)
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

func TestAConflictingLoadRecordsNoValidation(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	viewA, viewB := &policytest.StaleStore{Store: r.secrets}, &policytest.StaleStore{Store: r.secrets}
	loaderA, loaderB := r.loader, r.loader
	loaderA.Store, loaderB.Store = viewA, viewB
	a, err := r.start(loaderA)
	if err != nil {
		t.Fatal(err)
	}
	b, err := r.start(loaderB)
	if err != nil {
		t.Fatal(err)
	}
	r.retag("KEY", policy.TagTier, policy.TierHuman)
	bEntered, bRelease := make(chan struct{}), make(chan struct{})
	aEntered, aRelease := make(chan struct{}), make(chan struct{})
	viewB.FirstList = func() { close(bEntered); <-bRelease }
	viewA.FirstList = func() { close(aEntered); <-aRelease }
	r.clock.Advance(time.Minute)
	bStart := r.clock.Now()
	bDone := make(chan error, 1)
	go func() { bDone <- b.Refresh(t.Context()) }()
	testwait.Receive(t, "B's earlier listing", bEntered)
	r.clock.Advance(30 * time.Second)
	aDone := make(chan error, 1)
	go func() { aDone <- a.Refresh(t.Context()) }()
	testwait.Receive(t, "A's later listing", aEntered)
	close(bRelease)
	if err := testwait.Receive(t, "B's committed load", bDone); err != nil {
		t.Fatal(err)
	}
	head := r.head()
	close(aRelease)
	if err := testwait.Receive(t, "A's conflicting completion", aDone); !errors.Is(err, policy.ErrHeadMoved) {
		t.Fatalf("A's completion = %v", err)
	}
	if got := r.head(); got.Revision != head.Revision || !got.ValidatedAt.Equal(bStart) {
		t.Fatalf("observation = %d %s, want B's %d %s", got.Revision, got.ValidatedAt, head.Revision, bStart)
	}
}

func TestAnAnchoredFullLoadValidates(t *testing.T) {
	t.Parallel()
	r := newRevisionRig(t)
	view := policytest.Stale(t, r.secrets)
	loader := r.loader
	loader.Store = view
	current, err := r.start(loader)
	if err != nil {
		t.Fatal(err)
	}
	r.retag("KEY", policy.TagTier, policy.TierHuman)
	mustReread(t, current, "KEY")
	partial := r.head()
	if partial.ValidatedRevision == partial.Revision {
		t.Fatal("partial reread stamped full validation")
	}
	r.clock.Advance(time.Minute)
	lists, describes := view.ListCount.Load(), r.secrets.Calls("describe")
	mustRefresh(t, current)
	head := r.head()
	if head.Revision != partial.Revision || head.ValidatedRevision != head.Revision || !head.ValidatedAt.Equal(r.clock.Now()) {
		t.Fatalf("anchored full validation = %+v", head)
	}
	if view.ListCount.Load()-lists != 1 || r.secrets.Calls("describe")-describes != 1 {
		t.Fatal("anchored load did not read its own one listing and one deduplicated describe")
	}
}
