package main

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/ghrename"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestMergeStateSubscribersAreTheSessionsThatNameThePullRequest(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	subs := &mergeStateSubscribers{}
	pr6058 := mergestate.PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}
	if got := subs.Sessions(pr6058); got != nil {
		t.Fatalf("before the registry is set, %s has sessions %v", pr6058.Number, got)
	}
	for session, topics := range map[string][]string{
		"ses_owner":   {"notifications.github.cybermonklabs.legion.pr.6058.>"},
		"ses_kind":    {"notifications.github.cybermonklabs.legion.pr.6058.merge_state"},
		"ses_monitor": {"notifications.github.>", "notifications.github.cybermonklabs.legion.pr.>"},
		"ses_checks":  {"notifications.github.cybermonklabs.legion.pr.6058.checks"},
		"ses_other":   {"notifications.github.cybermonklabs.legion.pr.4206.*"},
	} {
		if _, err := registry.Upsert(store.Interest{SessionID: session, MachineID: "machine-1"}, topics); err != nil {
			t.Fatalf("subscribe %s: %v", session, err)
		}
	}
	subs.set(registry)
	if got, want := subs.Sessions(pr6058), []string{"ses_kind", "ses_owner"}; !slices.Equal(got, want) {
		t.Fatalf("sessions of #6058 %v, want %v", got, want)
	}
	if got := subs.Sessions(mergestate.PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6204"}); got != nil {
		t.Fatalf("#6204, which only a monitor covers, has sessions %v", got)
	}
	subscriptions, err := subs.Subscriptions()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, s := range subscriptions {
		got[s.Number] = s.Sessions
	}
	if len(got) != 2 || !slices.Equal(got["6058"], []string{"ses_kind", "ses_owner"}) || !slices.Equal(got["4206"], []string{"ses_other"}) {
		t.Fatalf("subscriptions %v, want #6058's two sessions and #4206's one", got)
	}
}

func TestMergeStateSubscribersLeaveOutAStoppedRow(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	p := mergestate.PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}
	const live, stopped = "ses_live", "ses_stopped"
	if _, err := registry.Upsert(store.Interest{SessionID: live, MachineID: "machine-1"}, []string{mergestate.Topic(p)}); err != nil {
		t.Fatalf("subscribe %s: %v", live, err)
	}
	raw, err := json.Marshal(listenerwire.Interest{SessionID: stopped, Stopped: true, Topics: []string{mergestate.Topic(p)}, UpdatedAt: time.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawInterestBucket(t, client).Put(stopped, raw); err != nil {
		t.Fatalf("store the stopped row: %v", err)
	}
	testwait.Eventually(t, "the registry to hold the stopped row", func() bool {
		row, ok := registry.Cached(stopped)
		return ok && row.Stopped
	})
	subs := &mergeStateSubscribers{}
	subs.set(registry)
	if got := subs.Sessions(p); !slices.Equal(got, []string{live}) {
		t.Fatalf("sessions of #6058 %v, want only %s", got, live)
	}
	subscriptions, err := subs.Subscriptions()
	if err != nil {
		t.Fatal(err)
	}
	if len(subscriptions) != 1 || !slices.Equal(subscriptions[0].Sessions, []string{live}) {
		t.Fatalf("subscriptions %+v, want #6058 with only %s", subscriptions, live)
	}
}

// TestMergeStateSubscribersMatchAPullRequestInAnyLetterCase: GitHub matches owner and repository
// names without letter case, so a session subscribed to a pull request's topic in one spelling is a
// session of the pull request in every spelling: directly, as cybermonklabs/legion for GitHub's
// CyberMonkLabs/Legion and the reverse, and through a former name whose configured rename spells it
// in another letter case, whose subscription then names the current repository. A topic of another
// number or another repository is not.
func TestMergeStateSubscribersMatchAPullRequestInAnyLetterCase(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	for session, topic := range map[string]string{
		"ses_lower":  "notifications.github.cybermonklabs.legion.pr.6058.>",
		"ses_mixed":  "notifications.github.CyberMonkLabs.Legion.pr.6058.merge_state",
		"ses_former": "notifications.github.sjawhar.legion.pr.6058.>",
		"ses_number": "notifications.github.cybermonklabs.legion.pr.6204.>",
		"ses_repo":   "notifications.github.cybermonklabs.legion2.pr.6058.>",
	} {
		if _, err := registry.Upsert(store.Interest{SessionID: session, MachineID: "machine-1"}, []string{topic}); err != nil {
			t.Fatalf("subscribe %s: %v", session, err)
		}
	}
	renames, err := ghrename.Parse("SJawhar/Legion=CyberMonkLabs/Legion")
	if err != nil {
		t.Fatal(err)
	}
	subs := &mergeStateSubscribers{renames: renames}
	subs.set(registry)
	want := []string{"ses_former", "ses_lower", "ses_mixed"}
	for _, p := range []mergestate.PullRequest{
		{Owner: "CyberMonkLabs", Repo: "Legion", Number: "6058"},
		{Owner: "cybermonklabs", Repo: "legion", Number: "6058"},
	} {
		if got := subs.Sessions(p); !slices.Equal(got, want) {
			t.Fatalf("sessions of %s/%s#%s %v, want %v", p.Owner, p.Repo, p.Number, got, want)
		}
	}
	subscriptions, err := subs.Subscriptions()
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range subscriptions {
		if strings.EqualFold(s.Owner, "sjawhar") {
			t.Fatalf("subscription %s/%s#%s %v keeps the former name the rename SJawhar/Legion=CyberMonkLabs/Legion spells in another letter case; want it under cybermonklabs/legion",
				s.Owner, s.Repo, s.Number, s.Sessions)
		}
	}
}

// TestMergeStateSubscribersFoldOnceAScan: the lookup without letter case costs one registry listing
// a scan, not one a call. Subscriptions, which the listener's scan calls first, indexes the live
// rows' pull requests without letter case, and Sessions reads that index and confirms each
// candidate against its cached row. So a row in GitHub's spelling is a session of the pull request
// in any spelling; a row that stops after the scan is no session at once; and a row in another
// letter case that subscribes after the scan is a session from the next scan on.
func TestMergeStateSubscribersFoldOnceAScan(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	const topic = "notifications.github.CyberMonkLabs.Legion.pr.6058.merge_state"
	p := mergestate.PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}
	if _, err := registry.Upsert(store.Interest{SessionID: "ses_mixed", MachineID: "machine-1"}, []string{topic}); err != nil {
		t.Fatalf("subscribe ses_mixed: %v", err)
	}
	subs := &mergeStateSubscribers{}
	subs.set(registry)
	if _, err := subs.Subscriptions(); err != nil {
		t.Fatal(err)
	}
	if got := subs.Sessions(p); !slices.Equal(got, []string{"ses_mixed"}) {
		t.Fatalf("sessions of %s/%s#%s %v, want ses_mixed, subscribed as CyberMonkLabs/Legion", p.Owner, p.Repo, p.Number, got)
	}
	raw, err := json.Marshal(listenerwire.Interest{SessionID: "ses_mixed", Stopped: true, Topics: []string{topic}, UpdatedAt: time.Now().UnixMilli()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawInterestBucket(t, client).Put("ses_mixed", raw); err != nil {
		t.Fatalf("stop ses_mixed: %v", err)
	}
	testwait.Eventually(t, "the registry to hold the stopped row", func() bool {
		row, ok := registry.Cached("ses_mixed")
		return ok && row.Stopped
	})
	if got := subs.Sessions(p); got != nil {
		t.Fatalf("after ses_mixed stopped, sessions of %s/%s#%s %v; want none: the scan's index names a candidate, the live row decides", p.Owner, p.Repo, p.Number, got)
	}
	if _, err := registry.Upsert(store.Interest{SessionID: "ses_late", MachineID: "machine-1"}, []string{topic}); err != nil {
		t.Fatalf("subscribe ses_late: %v", err)
	}
	testwait.Eventually(t, "the registry to hold ses_late", func() bool {
		_, ok := registry.Cached("ses_late")
		return ok
	})
	if got := subs.Sessions(p); got != nil {
		t.Fatalf("between scans, sessions of %s/%s#%s %v; want none yet: Sessions listed the registry itself, where the scan's index answers", p.Owner, p.Repo, p.Number, got)
	}
	if _, err := subs.Subscriptions(); err != nil {
		t.Fatal(err)
	}
	if got := subs.Sessions(p); !slices.Equal(got, []string{"ses_late"}) {
		t.Fatalf("after the next scan, sessions of %s/%s#%s %v, want ses_late", p.Owner, p.Repo, p.Number, got)
	}
}

// heldPublisher holds every publication until release closes, and closes entered at the first.
type heldPublisher struct {
	once             sync.Once
	entered, release chan struct{}
}

func (h *heldPublisher) Publish(contracts.Envelope) error {
	h.once.Do(func() { close(h.entered) })
	<-h.release
	return nil
}

// TestMergeStateSubscribersFindALateSpellingWhileTheScanIsHeld: a session that subscribes in
// another letter case after the folded index was built is a session of the pull request within two
// scan intervals, also while the listener's loop runs no scan. Listener.Run here is held in a
// publication pass, so no scan rebuilds the index: one scan interval on, the index still answers;
// two on, Sessions lists the registry itself and finds the late session.
func TestMergeStateSubscribersFindALateSpellingWhileTheScanIsHeld(t *testing.T) {
	t.Parallel()
	client := setupTestNATS(t)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	p := mergestate.PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}
	if _, err := registry.Upsert(store.Interest{SessionID: "ses_lower", MachineID: "machine-1"}, []string{mergestate.Topic(p)}); err != nil {
		t.Fatalf("subscribe ses_lower: %v", err)
	}
	if err := mergestate.Open(t.Context(), client, 1); err != nil {
		t.Fatal(err)
	}
	bucket := &mergestate.Bound{Client: client}
	var clock atomic.Int64
	clock.Store(time.Unix(100, 0).UnixMilli())
	now := func() time.Time { return time.UnixMilli(clock.Load()) }
	pending := mergestate.Record{PullRequest: p, Base: "main", OwedSeq: 1, Told: []string{"h1"},
		Pending: &mergestate.Event{Head: "h1", Base: "main", ConfirmedAt: clock.Load()}}
	data, err := json.Marshal(pending)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := bucket.Create(mergestate.Key(p), data); err != nil {
		t.Fatal(err)
	}
	subs := &mergeStateSubscribers{now: now}
	subs.set(registry)
	if got := subs.Sessions(p); !slices.Equal(got, []string{"ses_lower"}) {
		t.Fatalf("UNKNOWN: sessions of %s/%s#%s %v before the late subscription, want ses_lower", p.Owner, p.Repo, p.Number, got)
	}
	held := &heldPublisher{entered: make(chan struct{}), release: make(chan struct{})}
	listener := &mergestate.Listener{Bucket: bucket, Subscribers: subs, Publisher: held, Now: now}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		listener.Run(ctx)
	}()
	defer func() {
		cancel()
		close(held.release)
		<-done
	}()
	select {
	case <-held.entered:
	case <-time.After(3 * mergestate.PublishInterval):
		t.Fatal("UNKNOWN: Listener.Run's publication pass did not reach the publisher")
	}
	const mixed = "notifications.github.CyberMonkLabs.Legion.pr.6058.merge_state"
	if _, err := registry.Upsert(store.Interest{SessionID: "ses_mixed", MachineID: "machine-1"}, []string{mixed}); err != nil {
		t.Fatalf("subscribe ses_mixed: %v", err)
	}
	testwait.Eventually(t, "the registry to hold ses_mixed", func() bool {
		_, ok := registry.Cached("ses_mixed")
		return ok
	})
	clock.Add(mergestate.ScanInterval.Milliseconds())
	if got := subs.Sessions(p); !slices.Equal(got, []string{"ses_lower"}) {
		t.Fatalf("one scan interval after the index was built, sessions of %s/%s#%s %v; want ses_lower alone: a young index answers without a listing", p.Owner, p.Repo, p.Number, got)
	}
	clock.Add(mergestate.ScanInterval.Milliseconds())
	if got := subs.Sessions(p); !slices.Equal(got, []string{"ses_lower", "ses_mixed"}) {
		t.Fatalf("two scan intervals after the index was built, with Listener.Run held in a publication pass, sessions of %s/%s#%s %v; want ses_lower and ses_mixed, subscribed as CyberMonkLabs/Legion",
			p.Owner, p.Repo, p.Number, got)
	}
}

// openFoldTest opens an interest registry with ses_lower subscribed to cybermonklabs/legion#6058,
// and the folded lookup of it on a clock the test moves, at 100 s.
func openFoldTest(t *testing.T) (*store.Registry, *mergeStateSubscribers, *atomic.Int64, mergestate.PullRequest) {
	t.Helper()
	client := setupTestNATS(t)
	registry, err := store.Open(t.Context(), client.Conn, store.WithReplicas(1))
	if err != nil {
		t.Fatalf("open the interest registry: %v", err)
	}
	if err := registry.WaitForCacheReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	p := mergestate.PullRequest{Owner: "cybermonklabs", Repo: "legion", Number: "6058"}
	if _, err := registry.Upsert(store.Interest{SessionID: "ses_lower", MachineID: "machine-1"}, []string{mergestate.Topic(p)}); err != nil {
		t.Fatalf("subscribe ses_lower: %v", err)
	}
	clock := &atomic.Int64{}
	clock.Store(time.Unix(100, 0).UnixMilli())
	subs := &mergeStateSubscribers{now: func() time.Time { return time.UnixMilli(clock.Load()) }}
	subs.set(registry)
	return registry, subs, clock, p
}

// subscribeMixed subscribes ses_mixed to CyberMonkLabs/Legion#6058 and waits for the registry's
// cache to hold it.
func subscribeMixed(t *testing.T, registry *store.Registry) {
	t.Helper()
	const mixed = "notifications.github.CyberMonkLabs.Legion.pr.6058.merge_state"
	if _, err := registry.Upsert(store.Interest{SessionID: "ses_mixed", MachineID: "machine-1"}, []string{mixed}); err != nil {
		t.Fatalf("subscribe ses_mixed: %v", err)
	}
	testwait.Eventually(t, "the registry to hold ses_mixed", func() bool {
		_, ok := registry.Cached("ses_mixed")
		return ok
	})
}

// TestMergeStateSubscribersStampTheIndexBeforeTheListing: the folded index is no younger than the
// registry state it holds. A scan's listing takes its snapshot; one second later ses_mixed
// subscribes as CyberMonkLabs/Legion; two seconds after that the scan stores its index. Just over
// 60 seconds after ses_mixed's row reached the registry, Sessions finds it.
func TestMergeStateSubscribersStampTheIndexBeforeTheListing(t *testing.T) {
	t.Parallel()
	registry, subs, clock, p := openFoldTest(t)
	var paused atomic.Bool
	subs.list = func(r *store.Registry) ([]store.Interest, error) {
		rows, err := r.List()
		if paused.CompareAndSwap(false, true) {
			clock.Add(time.Second.Milliseconds())
			subscribeMixed(t, registry)
			clock.Add(2 * time.Second.Milliseconds())
		}
		return rows, err
	}
	if _, err := subs.Subscriptions(); err != nil {
		t.Fatal(err)
	}
	clock.Store(time.Unix(101, 0).Add(foldedIndexAge + 500*time.Millisecond).UnixMilli())
	if got := subs.Sessions(p); !slices.Equal(got, []string{"ses_lower", "ses_mixed"}) {
		t.Fatalf("60.5 s after ses_mixed's row reached the registry, during a listing that stored its index 2 s later, sessions of %s/%s#%s %v; want ses_lower and ses_mixed",
			p.Owner, p.Repo, p.Number, got)
	}
}

// TestMergeStateSubscribersKeepTheNewerOfTwoIndexes: an index built from an earlier listing does not
// replace one built from a later listing. A scan's listing takes its snapshot; ses_mixed subscribes
// as CyberMonkLabs/Legion; five seconds on another build lists the registry and stores its index;
// then the first build stores its own. Thirty seconds later Sessions still finds ses_mixed.
func TestMergeStateSubscribersKeepTheNewerOfTwoIndexes(t *testing.T) {
	t.Parallel()
	registry, subs, clock, p := openFoldTest(t)
	var first atomic.Bool
	subs.list = func(r *store.Registry) ([]store.Interest, error) {
		rows, err := r.List()
		if first.CompareAndSwap(false, true) {
			subscribeMixed(t, registry)
			clock.Add(5 * time.Second.Milliseconds())
			if _, err := subs.Subscriptions(); err != nil {
				t.Error(err)
			}
		}
		return rows, err
	}
	if _, err := subs.Subscriptions(); err != nil {
		t.Fatal(err)
	}
	clock.Add(mergestate.ScanInterval.Milliseconds())
	if got := subs.Sessions(p); !slices.Equal(got, []string{"ses_lower", "ses_mixed"}) {
		t.Fatalf("30 s after a later build indexed ses_mixed and an earlier build ended, sessions of %s/%s#%s %v; want ses_lower and ses_mixed",
			p.Owner, p.Repo, p.Number, got)
	}
}
