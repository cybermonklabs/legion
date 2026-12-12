package cistore

import (
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

type recPub struct {
	mu            sync.Mutex
	items         []contracts.Envelope
	err           error
	beforePublish func()
	onPublish     func(contracts.Envelope)
}

func (p *recPub) Publish(e contracts.Envelope) error {
	p.mu.Lock()
	if p.err != nil {
		p.mu.Unlock()
		return p.err
	}
	beforePublish := p.beforePublish
	onPublish := p.onPublish
	p.mu.Unlock()
	if beforePublish != nil {
		beforePublish()
	}
	p.mu.Lock()
	p.items = append(p.items, e)
	p.mu.Unlock()
	if onPublish != nil {
		onPublish(e)
	}
	return nil
}

func (p *recPub) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.items)
}

func (p *recPub) last() contracts.Envelope {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.items[len(p.items)-1]
}

func (p *recPub) all() []contracts.Envelope {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]contracts.Envelope(nil), p.items...)
}

func (p *recPub) setErr(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = err
}

// waitCacheChecks polls the WatchAll cache until the commit shows n checks.
func waitCacheChecks(t *testing.T, s *Store, owner, repo, number, sha string, n int) {
	t.Helper()
	key := Key(owner, repo, number, sha)
	testwait.Until(t, fmt.Sprintf("the cache to reach %d checks for %s", n, key), func() ([]State, bool) {
		list := s.List()
		for _, st := range list {
			if Key(st.Owner, st.Repo, st.Number, st.SHA) == key && len(st.Checks) == n {
				return list, true
			}
		}
		return list, false
	})
}

func waitCacheSuites(t *testing.T, s *Store, owner, repo, number, sha string, n int) {
	t.Helper()
	key := Key(owner, repo, number, sha)
	testwait.Until(t, fmt.Sprintf("the cache to reach %d suites for %s", n, key), func() ([]State, bool) {
		list := s.List()
		for _, st := range list {
			if Key(st.Owner, st.Repo, st.Number, st.SHA) == key && len(st.Suites) == n {
				return list, true
			}
		}
		return list, false
	})
}

// waitCacheStateMissing polls the cache until it holds no row of the commit's record: an eviction
// of the row itself, not a row whose revision the bucket has replaced (List).
func waitCacheStateMissing(t *testing.T, s *Store, owner, repo, number, sha string) {
	t.Helper()
	key := Key(owner, repo, number, sha)
	testwait.Until(t, "the cache to evict "+key, func() (cachedRecord, bool) {
		row, found := s.cached(key)
		return row, !found
	})
}

// setLastEventAt writes at as the last event of the commit's record, through the bucket's jetstream
// handle, whose calls take the test's deadline as their context, and waits until the cache holds it.
func setLastEventAt(t *testing.T, store *Store, owner, repo, number, sha string, at int64) {
	t.Helper()
	key := Key(owner, repo, number, sha)
	bucket, ctx := store.watcher.KV().WatchHandle(), testnats.Context(t)
	entry, err := bucket.Get(ctx, key)
	if err != nil {
		t.Fatalf("get state: %v", err)
	}
	var state State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	state.LastEventAt = at
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("encode state: %v", err)
	}
	if _, err := bucket.Update(ctx, key, raw, entry.Revision()); err != nil {
		t.Fatalf("set last event at: %v", err)
	}
	testwait.Until(t, fmt.Sprintf("the cache to apply last_event_at %d for %s", at, key), func() ([]State, bool) {
		list := store.List()
		for _, cached := range list {
			if Key(cached.Owner, cached.Repo, cached.Number, cached.SHA) == key &&
				cached.LastEventAt == at &&
				cached.Generation == state.Generation &&
				cached.SettledEmitted == state.SettledEmitted {
				return list, true
			}
		}
		return list, false
	})
}

// setClaim writes claim as the commit's record's claim, through the bucket's jetstream handle,
// whose calls take the test's deadline as their context, and waits until the cache holds it.
func setClaim(t *testing.T, store *Store, owner, repo, number, sha string, claim *SettlementClaim) {
	t.Helper()
	key := Key(owner, repo, number, sha)
	bucket, ctx := store.watcher.KV().WatchHandle(), testnats.Context(t)
	entry, err := bucket.Get(ctx, key)
	if err != nil {
		t.Fatalf("get state: %v", err)
	}
	var state State
	if err := json.Unmarshal(entry.Value(), &state); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	state.Claim = claim
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatalf("encode state: %v", err)
	}
	if _, err := bucket.Update(ctx, key, raw, entry.Revision()); err != nil {
		t.Fatalf("set claim: %v", err)
	}
	testwait.Until(t, "the cache to apply the claim for "+key, func() ([]State, bool) {
		list := store.List()
		for _, cached := range list {
			if Key(cached.Owner, cached.Repo, cached.Number, cached.SHA) != key {
				continue
			}
			if (cached.Claim == nil) == (claim == nil) {
				return list, true
			}
		}
		return list, false
	})
}

func TestSummaryTickPublishesOneChecksEnvelopeWithoutSuites(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openStore(t, conn)
	pub := &recPub{}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)

	if err := recordCheck(store, owner, repo, number, sha, "build", "800", "https://example-host/checks/800", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record check: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)
	runSummaryTick(store, pub, 0, logging.New("test"))
	if pub.count() != 1 {
		t.Fatalf("published %d envelopes, want one checks envelope", pub.count())
	}
	env := pub.last()
	if env.Topic != "notifications.github.example-org.example-repo.pr.42.checks" {
		t.Fatalf("topic = %q, want checks", env.Topic)
	}
	if strings.Contains(env.Topic, ".ci") || strings.Contains(env.Topic, ".check.") {
		t.Fatalf("obsolete CI topic published: %q", env.Topic)
	}
	var summary Summary
	if err := json.Unmarshal([]byte(env.Payload), &summary); err != nil {
		t.Fatalf("decode checks payload: %v", err)
	}
	if summary.Kind != "checks" {
		t.Fatalf("payload kind = %q, want checks", summary.Kind)
	}
	t.Logf("topic: %s", env.Topic)
	t.Logf("payload_summary: %s", env.PayloadSummary)
	t.Logf("payload: %s", env.Payload)
}

// A suite that holds its head - GitHub Actions' - holds the settlement while it is not completed,
// and its completion settles the head, again after the suite is opened and completed once more.
func TestSummaryTickRequiresCompletedSuitesWhenRecorded(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openStore(t, conn)
	pub := &recPub{}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)

	if err := recordCheck(store, owner, repo, number, sha, "build", "801", "https://example-host/checks/801", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record check: %v", err)
	}
	if err := recordSuite(store, owner, repo, number, sha, "900", "in_progress", "", contracts.GithubActionsAppID, ""); err != nil {
		t.Fatalf("record in-progress suite: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)
	waitCacheSuites(t, store, owner, repo, number, sha, 1)
	runSummaryTick(store, pub, 0, logging.New("test"))
	if pub.count() != 0 {
		t.Fatalf("in-progress suite allowed %d checks envelopes", pub.count())
	}

	if err := recordSuite(store, owner, repo, number, sha, "900", "completed", "success", contracts.GithubActionsAppID, ""); err != nil {
		t.Fatalf("complete suite: %v", err)
	}
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, 0, logging.New("test"))
	if pub.count() != 1 {
		t.Fatalf("completed suite published %d envelopes, want checks", pub.count())
	}

	if err := recordSuite(store, owner, repo, number, sha, "900", "in_progress", "", contracts.GithubActionsAppID, ""); err != nil {
		t.Fatalf("reopen suite: %v", err)
	}
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, 0, logging.New("test"))
	if pub.count() != 1 {
		t.Fatalf("reopened suite published %d envelopes", pub.count())
	}

	if err := recordSuite(store, owner, repo, number, sha, "900", "completed", "success", contracts.GithubActionsAppID, ""); err != nil {
		t.Fatalf("recomplete suite: %v", err)
	}
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, 0, logging.New("test"))
	if pub.count() != 2 {
		t.Fatalf("recompleted suite published %d envelopes, want 2", pub.count())
	}
	var summary Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &summary); err != nil {
		t.Fatalf("decode re-settled payload: %v", err)
	}
	if !strings.HasSuffix(pub.last().PayloadSummary, " (re-settled)") {
		t.Fatalf("re-settled summary = %q", pub.last().PayloadSummary)
	}
	t.Logf("re-settled topic: %s", pub.last().Topic)
	t.Logf("re-settled payload_summary: %s", pub.last().PayloadSummary)
	t.Logf("re-settled payload: %s", pub.last().Payload)
	if summary.SupersededSettlement != "true" {
		t.Fatalf("superseded_settlement = %q, want true", summary.SupersededSettlement)
	}
}

func TestSummaryTickRearmsGenerationForCheckAndNewSuite(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openStore(t, conn)
	pub := &recPub{}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)

	if err := recordCheck(store, owner, repo, number, sha, "build", "802", "https://example-host/checks/802", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record check: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	if got := pub.count(); got != 1 {
		t.Fatalf("initial checks publish = %d, want 1", got)
	}
	first := pub.last()
	initial := getState(t, store, owner, repo, number, sha)
	gen0 := initial.Generation
	if !initial.SettledEmitted || initial.EmittedCount != 1 {
		t.Fatalf("initial settled state = %+v, want one emitted settlement", initial)
	}

	if err := recordCheck(store, owner, repo, number, sha, "build", "803", "https://example-host/checks/803", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record rerun check: %v", err)
	}
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	if got := pub.count(); got != 2 {
		t.Fatalf("check re-arm published %d envelopes, want 2", got)
	}
	second := pub.last()
	if second.DedupeKey == first.DedupeKey {
		t.Fatalf("re-settlement dedupe key = %q, want a new generation key", second.DedupeKey)
	}
	rearmedForCheck := getState(t, store, owner, repo, number, sha)
	gen1 := rearmedForCheck.Generation
	if gen1 <= gen0 || !rearmedForCheck.SettledEmitted || rearmedForCheck.EmittedCount <= initial.EmittedCount {
		t.Fatalf("check re-armed state = %+v, want a newer version and another emitted settlement", rearmedForCheck)
	}

	if err := recordSuite(store, owner, repo, number, sha, "900", "completed", "success", "77", ""); err != nil {
		t.Fatalf("record new suite: %v", err)
	}
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	if got := pub.count(); got != 3 {
		t.Fatalf("new-suite re-arm published %d envelopes, want 3", got)
	}
	third := pub.last()
	if third.DedupeKey == second.DedupeKey {
		t.Fatalf("new-suite dedupe key = %q, want a new generation key", third.DedupeKey)
	}
	rearmedForSuite := getState(t, store, owner, repo, number, sha)
	gen2 := rearmedForSuite.Generation
	if gen2 <= gen1 || !rearmedForSuite.SettledEmitted || rearmedForSuite.EmittedCount <= rearmedForCheck.EmittedCount {
		t.Fatalf("new-suite re-armed state = %+v, want a newer version and another emitted settlement", rearmedForSuite)
	}
	var summary Summary
	if err := json.Unmarshal([]byte(third.Payload), &summary); err != nil {
		t.Fatalf("decode re-settled payload: %v", err)
	}
	if summary.SupersededSettlement != "true" {
		t.Fatalf("superseded_settlement = %q, want true", summary.SupersededSettlement)
	}
	if !strings.HasSuffix(third.PayloadSummary, " (re-settled)") {
		t.Fatalf("re-settled summary = %q", third.PayloadSummary)
	}
}

// A re-settlement carries a higher generation than the settlement it
// supersedes whether the aggregate gained a name (lint alongside build) or a
// run was corrected in place (build re-observed failed at the same id).
func TestSummaryTickCarriesGenerationAcrossResettlements(t *testing.T) {
	cases := []struct {
		name          string
		secondName    string
		secondRunID   string
		secondRuns    map[string]uint64
		secondFailed  string
		secondPassed  string
		secondPassedN int
	}{
		{name: "adds a lower-id name", secondName: "lint", secondRunID: "850", secondRuns: map[string]uint64{"build": 900, "lint": 850}, secondFailed: "lint", secondPassed: "build", secondPassedN: 1},
		{name: "corrects a run in place", secondName: "build", secondRunID: "900", secondRuns: map[string]uint64{"build": 900}, secondFailed: "build", secondPassed: "", secondPassedN: 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			store := openStore(t, conn)
			pub := &recPub{}
			const (
				owner  = "example-org"
				repo   = "example-repo"
				number = "42"
				sha    = "abcdef1234567890abcdef1234567890abcdef12"
			)

			if err := recordCheck(store, owner, repo, number, sha, "build", "900", "https://example.test/900", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
				t.Fatalf("record build: %v", err)
			}
			waitCacheChecks(t, store, owner, repo, number, sha, 1)
			setLastEventAt(t, store, owner, repo, number, sha, 0)
			runSummaryTick(store, pub, time.Second, logging.New("test"))

			if err := recordCheck(store, owner, repo, number, sha, tc.secondName, tc.secondRunID, "https://example.test/"+tc.secondRunID, "completed", "failure", "2026-09-07T03:01:00Z"); err != nil {
				t.Fatalf("record second observation: %v", err)
			}
			setLastEventAt(t, store, owner, repo, number, sha, 0)
			runSummaryTick(store, pub, time.Second, logging.New("test"))
			if got := pub.count(); got != 2 {
				t.Fatalf("settlement count = %d, want 2", got)
			}

			// Generation stays a pointer so an omitted field is caught, not read as zero.
			type payload struct {
				CheckRuns            []CheckRunRef `json:"check_runs"`
				Generation           *uint64       `json:"generation"`
				SupersededSettlement string        `json:"superseded_settlement"`
				Failed               StatusGroup   `json:"failed"`
				Passed               StatusGroup   `json:"passed"`
			}
			var first, second payload
			items := pub.all()
			if err := json.Unmarshal([]byte(items[0].Payload), &first); err != nil {
				t.Fatalf("decode first settlement: %v", err)
			}
			if err := json.Unmarshal([]byte(items[1].Payload), &second); err != nil {
				t.Fatalf("decode second settlement: %v", err)
			}
			assertCheckRuns(t, first.CheckRuns, map[string]uint64{"build": 900})
			assertCheckRuns(t, second.CheckRuns, tc.secondRuns)
			if first.Generation == nil || first.SupersededSettlement != "" ||
				first.Passed.Count != 1 || strings.Join(first.Passed.Checks, ",") != "build" || first.Failed.Count != 0 {
				t.Fatalf("first settlement = %+v, want initial green build at run 900", first)
			}
			if second.Generation == nil || *second.Generation <= *first.Generation ||
				second.SupersededSettlement != "true" || second.Failed.Count != 1 || strings.Join(second.Failed.Checks, ",") != tc.secondFailed ||
				second.Passed.Count != tc.secondPassedN || strings.Join(second.Passed.Checks, ",") != tc.secondPassed {
				t.Fatalf("second settlement = %+v, want a newer red settlement (%s)", second, tc.name)
			}
		})
	}
}

func TestSummaryTickKeepsLegacyFailureAfterFreshCheckArrives(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openStore(t, conn)
	pub := &recPub{}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)

	legacy := []byte(`{"owner":"example-org","repo":"example-repo","number":"42","sha":"abcdef1234567890abcdef1234567890abcdef12",` +
		`"checks":{"build":{"status":"completed","conclusion":"failure"},"lint":{"status":"in_progress"}}}`)
	if _, err := store.watcher.KV().WatchHandle().Create(testnats.Context(t), Key(owner, repo, number, sha), legacy); err != nil {
		t.Fatalf("write deployed-listener state: %v", err)
	}
	if err := recordCheck(store, owner, repo, number, sha, "lint", "901", "https://example.test/901", "completed", "success", "2026-09-07T03:01:00Z"); err != nil {
		t.Fatalf("record fresh lint: %v", err)
	}
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	if got := pub.count(); got != 1 {
		t.Fatalf("settlement count = %d, want 1", got)
	}
	var summary Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &summary); err != nil {
		t.Fatalf("decode settlement: %v", err)
	}
	if maxCheckRunID(summary.CheckRuns) != 901 || summary.Failed.Count != 1 ||
		strings.Join(summary.Failed.Checks, ",") != "build" {
		t.Fatalf("legacy settlement = %+v, want red build with fresh lint run 901", summary)
	}
}

func TestSummaryTickKeepsLatestCheckRunAcrossSuites(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openStore(t, conn)
	pub := &recPub{}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)

	if err := recordSuite(store, owner, repo, number, sha, "suite-a", "completed", "failure", "1", ""); err != nil {
		t.Fatalf("record failing suite: %v", err)
	}
	if err := recordSuite(store, owner, repo, number, sha, "suite-b", "completed", "success", "1", ""); err != nil {
		t.Fatalf("record passing suite: %v", err)
	}
	if err := recordCheck(store, owner, repo, number, sha, "test", "801", "https://example.test/801", "completed", "failure", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record failing check: %v", err)
	}
	if err := recordCheck(store, owner, repo, number, sha, "test", "802", "https://example.test/802", "completed", "success", "2026-09-07T03:01:00Z"); err != nil {
		t.Fatalf("record passing check: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)
	waitCacheSuites(t, store, owner, repo, number, sha, 2)
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	if got := pub.count(); got != 1 {
		t.Fatalf("settlement count = %d, want 1", got)
	}
	state := getState(t, store, owner, repo, number, sha)
	if len(state.Checks) != 1 || state.Checks["test"].CheckRunID != 802 || state.Checks["test"].Conclusion != "success" {
		t.Fatalf("checks = %+v, want the latest successful test run", state.Checks)
	}
	var summary Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &summary); err != nil {
		t.Fatalf("decode settlement: %v", err)
	}
	assertCheckRuns(t, summary.CheckRuns, map[string]uint64{"test": 802})
	if summary.Failed.Count != 0 || len(summary.Failed.Checks) != 0 {
		t.Fatalf("failed checks = %+v, want none", summary.Failed)
	}
	if summary.Passed.Count != 1 || len(summary.Passed.Checks) != 1 || summary.Passed.Checks[0] != "test" {
		t.Fatalf("passed checks = %+v, want the latest test run", summary.Passed)
	}
	if len(summary.FailingChecks) != 0 {
		t.Fatalf("failing_checks = %+v, want none", summary.FailingChecks)
	}
}

func TestSummaryTickAcceptsNewerRunFromEarlierSuite(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openStore(t, conn)
	pub := &recPub{}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)

	if err := recordSuite(store, owner, repo, number, sha, "suite-a", "completed", "success", "1", ""); err != nil {
		t.Fatalf("record suite A: %v", err)
	}
	if err := recordCheck(store, owner, repo, number, sha, "test", "100", "https://example.test/100", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record suite A test: %v", err)
	}
	if err := recordCheck(store, owner, repo, number, sha, "lint", "101", "https://example.test/101", "completed", "success", "2026-09-07T03:01:00Z"); err != nil {
		t.Fatalf("record suite A lint: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 2)
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	if got := pub.count(); got != 1 {
		t.Fatalf("suite A settlement count = %d, want 1", got)
	}
	var first Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &first); err != nil {
		t.Fatalf("decode suite A settlement: %v", err)
	}
	if maxCheckRunID(first.CheckRuns) != 101 || first.Failed.Count != 0 {
		t.Fatalf("suite A settlement = %+v, want green latest run 101", first)
	}

	if err := recordSuite(store, owner, repo, number, sha, "suite-b", "completed", "success", "1", ""); err != nil {
		t.Fatalf("record suite B: %v", err)
	}
	if err := recordCheck(store, owner, repo, number, sha, "test", "200", "https://example.test/200", "completed", "success", "2026-09-07T03:02:00Z"); err != nil {
		t.Fatalf("record suite B test: %v", err)
	}
	if err := recordCheck(store, owner, repo, number, sha, "lint", "201", "https://example.test/201", "completed", "success", "2026-09-07T03:03:00Z"); err != nil {
		t.Fatalf("record suite B lint: %v", err)
	}
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	if got := pub.count(); got != 2 {
		t.Fatalf("suite B settlement count = %d, want 2", got)
	}
	var second Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &second); err != nil {
		t.Fatalf("decode suite B settlement: %v", err)
	}
	if maxCheckRunID(second.CheckRuns) != 201 || second.Failed.Count != 0 {
		t.Fatalf("suite B settlement = %+v, want green latest run 201", second)
	}

	// This run belongs to the earlier suite A. Its newer GitHub check-run id
	// still replaces suite B's current test run because checks are keyed by name.
	if err := recordCheck(store, owner, repo, number, sha, "test", "300", "https://example.test/300", "queued", "", ""); err != nil {
		t.Fatalf("record suite A rerun: %v", err)
	}
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	if got := pub.count(); got != 2 {
		t.Fatalf("queued suite A rerun published %d settlements, want 2", got)
	}
	if err := recordCheck(store, owner, repo, number, sha, "test", "300", "https://example.test/300", "completed", "failure", "2026-09-07T03:04:00Z"); err != nil {
		t.Fatalf("complete suite A rerun: %v", err)
	}
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	if got := pub.count(); got != 3 {
		t.Fatalf("suite A rerun settlement count = %d, want 3", got)
	}
	var third Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &third); err != nil {
		t.Fatalf("decode suite A rerun settlement: %v", err)
	}
	if maxCheckRunID(third.CheckRuns) != 300 || third.Failed.Count != 1 || strings.Join(third.Failed.Checks, ",") != "test" {
		t.Fatalf("suite A rerun settlement = %+v, want failed test at latest run 300", third)
	}
}

func TestSummaryTickIgnoresCancelledRunFromRetargetedSuite(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openStore(t, conn)
	pub := &recPub{}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)

	if err := recordSuite(store, owner, repo, number, sha, "suite-a", "completed", "success", "1", ""); err != nil {
		t.Fatalf("record first suite: %v", err)
	}
	if err := recordCheck(store, owner, repo, number, sha, "test", "801", "https://example.test/801", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record first test: %v", err)
	}
	if err := recordCheck(store, owner, repo, number, sha, "lint", "802", "https://example.test/802", "completed", "success", "2026-09-07T03:01:00Z"); err != nil {
		t.Fatalf("record first lint: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 2)
	waitCacheSuites(t, store, owner, repo, number, sha, 1)
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	if got := pub.count(); got != 1 {
		t.Fatalf("initial settlement count = %d, want 1", got)
	}
	var initialSummary Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &initialSummary); err != nil {
		t.Fatalf("decode initial settlement: %v", err)
	}
	if maxCheckRunID(initialSummary.CheckRuns) != 802 {
		t.Fatalf("initial latest_check_run_id = %d, want 802", maxCheckRunID(initialSummary.CheckRuns))
	}
	initial := getState(t, store, owner, repo, number, sha)
	if !initial.SettledEmitted || initial.EmittedCount != 1 {
		t.Fatalf("initial state = %+v, want one emitted settlement", initial)
	}

	if err := recordSuite(store, owner, repo, number, sha, "suite-b", "in_progress", "", "1", ""); err != nil {
		t.Fatalf("record retargeted suite: %v", err)
	}
	if err := recordCheck(store, owner, repo, number, sha, "test", "901", "https://example.test/901", "in_progress", "", ""); err != nil {
		t.Fatalf("record retargeted test: %v", err)
	}
	if err := recordCheck(store, owner, repo, number, sha, "lint", "902", "https://example.test/902", "in_progress", "", ""); err != nil {
		t.Fatalf("record retargeted lint: %v", err)
	}
	rearmed := getState(t, store, owner, repo, number, sha)
	if rearmed.Generation <= initial.Generation || rearmed.SettledEmitted || rearmed.EmittedCount != initial.EmittedCount {
		t.Fatalf("retargeted state = %+v, want a newer unsettled version without another emission", rearmed)
	}
	if len(rearmed.Checks) != 2 {
		t.Fatalf("retargeted checks = %+v, want latest runs only", rearmed.Checks)
	}
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	if got := pub.count(); got != 1 {
		t.Fatalf("retargeted in-progress suite published %d settlements, want 1", got)
	}

	if err := recordCheck(store, owner, repo, number, sha, "test", "901", "https://example.test/901", "completed", "success", "2026-09-07T03:02:00Z"); err != nil {
		t.Fatalf("complete retargeted test: %v", err)
	}
	if err := recordCheck(store, owner, repo, number, sha, "lint", "902", "https://example.test/902", "completed", "success", "2026-09-07T03:03:00Z"); err != nil {
		t.Fatalf("complete retargeted lint: %v", err)
	}
	if err := recordSuite(store, owner, repo, number, sha, "suite-b", "completed", "success", "1", ""); err != nil {
		t.Fatalf("complete retargeted suite: %v", err)
	}
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	if got := pub.count(); got != 2 {
		t.Fatalf("re-settlement count = %d, want 2", got)
	}
	settled := getState(t, store, owner, repo, number, sha)
	if settled.Generation <= rearmed.Generation || !settled.SettledEmitted || settled.EmittedCount <= initial.EmittedCount {
		t.Fatalf("re-settled state = %+v, want a newer settled version with another emission", settled)
	}
	var summary Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &summary); err != nil {
		t.Fatalf("decode re-settlement: %v", err)
	}
	if summary.SupersededSettlement != "true" || summary.Failed.Count != 0 || len(summary.FailingChecks) != 0 {
		t.Fatalf("re-settlement = %+v, want a green superseding settlement", summary)
	}
	if maxCheckRunID(summary.CheckRuns) != 902 || maxCheckRunID(summary.CheckRuns) <= maxCheckRunID(initialSummary.CheckRuns) {
		t.Fatalf("re-settlement latest_check_run_id = %d, want greater than %d", maxCheckRunID(summary.CheckRuns), maxCheckRunID(initialSummary.CheckRuns))
	}

	if err := recordCheck(store, owner, repo, number, sha, "test", "801", "https://example.test/801", "completed", "cancelled", ""); err != nil {
		t.Fatalf("record late cancelled test: %v", err)
	}
	afterLate := getState(t, store, owner, repo, number, sha)
	if afterLate.Generation != settled.Generation || !afterLate.SettledEmitted || afterLate.Checks["test"].Conclusion != "success" {
		t.Fatalf("late cancelled run changed settled state: %+v", afterLate)
	}
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	if got := pub.count(); got != 2 {
		t.Fatalf("late cancelled run published %d settlements, want 2", got)
	}
}

func TestSummaryTickUsesLatestCheckRunIDAfterStateExpiration(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openStore(t, conn)
	pub := &recPub{}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)

	if err := recordCheck(store, owner, repo, number, sha, "build", "901", "https://example.test/901", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record first observation: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	if got := pub.count(); got != 1 {
		t.Fatalf("first settlement count = %d, want 1", got)
	}
	var first Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &first); err != nil {
		t.Fatalf("decode first settlement: %v", err)
	}
	if maxCheckRunID(first.CheckRuns) != 901 {
		t.Fatalf("first latest_check_run_id = %d, want 901", maxCheckRunID(first.CheckRuns))
	}

	key := Key(owner, repo, number, sha)
	if err := store.watcher.KV().WatchHandle().Delete(testnats.Context(t), key); err != nil {
		t.Fatalf("delete expired state: %v", err)
	}
	waitCacheStateMissing(t, store, owner, repo, number, sha)
	if err := recordCheck(store, owner, repo, number, sha, "build", "902", "https://example.test/902", "completed", "success", "2026-09-07T03:01:00Z"); err != nil {
		t.Fatalf("record post-expiration observation: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	if got := pub.count(); got != 2 {
		t.Fatalf("post-expiration settlement count = %d, want 2", got)
	}
	var second Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &second); err != nil {
		t.Fatalf("decode post-expiration settlement: %v", err)
	}
	if maxCheckRunID(second.CheckRuns) <= maxCheckRunID(first.CheckRuns) {
		t.Fatalf("post-expiration latest_check_run_id = %d, want greater than %d", maxCheckRunID(second.CheckRuns), maxCheckRunID(first.CheckRuns))
	}
}

// Two replicas, each with its own store on the same bucket, attempt one due record at once: the
// second finds the first's durable claim and finishes without reaching publish. Both stores stand
// on one fake, so the second pass judges the first's claim at the moment it was stamped, inside
// its window however long the first took to reach publish.
func TestSummaryTickConcurrentExactlyOnce(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	replicaA := openStore(t, conn, WithClock(fake))
	replicaB := openStore(t, conn, WithClock(fake))
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	pub := &recPub{
		beforePublish: func() {
			entered <- struct{}{}
			<-release
		},
	}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)

	if err := recordCheck(replicaA, owner, repo, number, sha, "build", "805", "https://example-host/checks/805", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record check: %v", err)
	}
	waitCacheChecks(t, replicaA, owner, repo, number, sha, 1)
	setLastEventAt(t, replicaA, owner, repo, number, sha, 0)
	waitCached(t, replicaB, Key(owner, repo, number, sha), func(st State) bool { return st.LastEventAt == 0 })

	firstDone := make(chan struct{})
	go func() {
		defer close(firstDone)
		runSummaryTick(replicaA, pub, time.Second, logging.New("replica-a"))
	}()
	testwait.Receive(t, "the first replica to reach publish", entered)

	secondDone := make(chan struct{})
	go func() {
		defer close(secondDone)
		runSummaryTick(replicaB, pub, time.Second, logging.New("replica-b"))
	}()
	// The second replica either returns, having observed the first's durable claim, or reaches
	// publish, where it reports on entered and then blocks until release.
	outcome := make(chan bool, 1)
	go func() {
		select {
		case <-secondDone:
			outcome <- false
		case <-entered:
			outcome <- true
		}
	}()
	reachedPublish := testwait.Receive(t, "the second replica to return or reach publish", outcome)
	if reachedPublish {
		close(release)
		testwait.Receive(t, "the first replica's tick to return", firstDone)
		t.Fatal("second replica reached publish instead of observing a durable claim")
	}
	close(release)
	testwait.Receive(t, "the first replica's tick to return", firstDone)

	if got := pub.count(); got != 1 {
		t.Fatalf("replica publishes = %d, want 1", got)
	}
}

// Replica A claims a head and is held before it verifies its claim; replica B reclaims that claim
// as stale, re-arms the head red and publishes the red settlement; replica A, let go, publishes
// nothing. Both stores stand on one fake: B reclaims a second past the moment A's claim was
// stamped at, and B's pass runs at the moment its red record was stamped at.
func TestSummaryTickRefusesReclaimedClaimWhoseSnapshotWasReplaced(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	replicaA := openStore(t, conn, WithClock(fake))
	replicaB := openStore(t, conn, WithClock(fake))
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	if err := recordCheck(replicaA, owner, repo, number, sha, "build", "900", "https://example.test/900", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record green build: %v", err)
	}
	waitCacheChecks(t, replicaA, owner, repo, number, sha, 1)
	waitCacheChecks(t, replicaB, owner, repo, number, sha, 1)

	key := Key(owner, repo, number, sha)
	aReady := make(chan struct{})
	releaseA := make(chan struct{})
	releaseB := make(chan struct{})
	var releaseAOnce, releaseBOnce sync.Once
	t.Cleanup(func() {
		releaseAOnce.Do(func() { close(releaseA) })
		releaseBOnce.Do(func() { close(releaseB) })
	})
	originalKV := replicaA.watcher.KV()
	var aClaimed bool
	useKV(t, replicaA, &interleavingKV{
		KeyValue: originalKV.Legacy(),
		afterUpdate: func(got string, _ []byte, _ uint64) {
			if got != key || aClaimed {
				return
			}
			// Replica A's first write of the record in this tick is its claim; it verifies the claim
			// from the stream's leader next (ClaimStillHeld), so it waits here, between the two.
			aClaimed = true
			close(aReady)
			<-releaseA
		},
	})
	t.Cleanup(func() { useKV(t, replicaA, originalKV.Legacy()) })

	bPublished := make(chan struct{})
	pub := &recPub{onPublish: func(contracts.Envelope) {
		select {
		case <-bPublished:
			return
		default:
			close(bPublished)
			<-releaseB
		}
	}}
	aDone := make(chan struct{})
	go func() {
		defer close(aDone)
		runSummaryTick(replicaA, pub, 0, logging.New("replica-a"))
	}()
	testwait.Receive(t, "replica A to reach claim verification", aReady)

	claimed := getState(t, replicaB, owner, repo, number, sha)
	if claimed.Claim == nil {
		t.Fatal("replica A never acquired its green settlement claim")
	}
	reclaimed, err := replicaB.ReclaimSettlement(key, claimed.Claim.Generation, fake.Now().Add(time.Second).UnixMilli())
	if err != nil {
		t.Fatalf("reclaim replica A claim: %v", err)
	}
	if !reclaimed {
		t.Fatal("replica B did not reclaim replica A's aged claim")
	}
	if err := recordCheck(replicaB, owner, repo, number, sha, "build", "900", "https://example.test/900", "completed", "failure", "2026-09-07T03:01:00Z"); err != nil {
		t.Fatalf("record red in-place build update: %v", err)
	}
	testwait.Until(t, "replica B's cache to observe the red replacement", func() ([]State, bool) {
		list := replicaB.List()
		for _, state := range list {
			if Key(state.Owner, state.Repo, state.Number, state.SHA) == key && state.Checks["build"].Conclusion == "failure" {
				return list, true
			}
		}
		return list, false
	})

	bDone := make(chan struct{})
	go func() {
		defer close(bDone)
		runSummaryTick(replicaB, pub, 0, logging.New("replica-b"))
	}()
	testwait.Receive(t, "replica B to publish its red settlement", bPublished)
	if got := pub.count(); got != 1 {
		t.Fatalf("replica B publishes = %d, want one red settlement before replica A resumes", got)
	}
	var red Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &red); err != nil {
		t.Fatalf("decode red settlement: %v", err)
	}
	if red.Failed.Count != 1 || strings.Join(red.Failed.Checks, ",") != "build" {
		t.Fatalf("replica B settlement = %+v, want red build", red)
	}

	releaseAOnce.Do(func() { close(releaseA) })
	testwait.Receive(t, "replica A to resume and finish its tick", aDone)
	releaseBOnce.Do(func() { close(releaseB) })
	testwait.Receive(t, "replica B to finish its tick", bDone)

	if got := pub.count(); got != 1 {
		t.Fatalf("replica publishes = %d, want exactly one red settlement", got)
	}
	var published Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &published); err != nil {
		t.Fatalf("decode settlement: %v", err)
	}
	if published.Snapshot == "" || published.Failed.Count != 1 {
		t.Fatalf("settlement = %+v, want the red snapshot with one failing check", published)
	}
	assertCheckRuns(t, published.CheckRuns, map[string]uint64{"build": 900})
}

func TestSummaryTickSkipsClaimRearmedBeforePublish(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openStore(t, conn)
	pub := &recPub{}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	if err := recordCheck(store, owner, repo, number, sha, "build", "806", "https://example.test/806", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record initial check: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	gen0 := getState(t, store, owner, repo, number, sha).Generation

	key := Key(owner, repo, number, sha)
	originalKV := store.watcher.KV()
	claimUpdated := make(chan struct{})
	releaseClaim := make(chan struct{})
	var claimGate struct {
		sync.Mutex
		blocked bool
	}
	useKV(t, store, &interleavingKV{
		KeyValue: originalKV.Legacy(),
		afterUpdate: func(updatedKey string, _ []byte, _ uint64) {
			claimGate.Lock()
			if updatedKey != key || claimGate.blocked {
				claimGate.Unlock()
				return
			}
			claimGate.blocked = true
			close(claimUpdated)
			claimGate.Unlock()
			<-releaseClaim
		},
	})

	tickDone := make(chan struct{})
	go func() {
		defer close(tickDone)
		runSummaryTick(store, pub, time.Second, logging.New("test"))
	}()
	testwait.Receive(t, "the summary tick to acquire its settlement claim", claimUpdated)
	if err := recordCheck(store, owner, repo, number, sha, "build", "807", "https://example.test/807", "completed", "failure", "2026-09-07T03:01:00Z"); err != nil {
		t.Fatalf("record rearming observation: %v", err)
	}
	close(releaseClaim)
	testwait.Receive(t, "the summary tick to resume and return", tickDone)
	useKV(t, store, originalKV.Legacy())

	if got := pub.count(); got != 0 {
		t.Fatalf("rearmed claim published %d stale envelopes, want 0", got)
	}
	rearmed := getState(t, store, owner, repo, number, sha)
	if rearmed.Generation <= gen0 || rearmed.SettledEmitted || rearmed.Claim == nil || rearmed.Claim.Generation >= rearmed.Generation {
		t.Fatalf("rearmed state = %+v, want a newer version with an obsolete claim retained", rearmed)
	}

	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	if got := pub.count(); got != 1 {
		t.Fatalf("next tick published %d envelopes, want one fresh settlement", got)
	}
	var summary Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &summary); err != nil {
		t.Fatalf("decode fresh settlement: %v", err)
	}
	if maxCheckRunID(summary.CheckRuns) != 807 {
		t.Fatalf("fresh settlement latest_check_run_id = %d, want 807", maxCheckRunID(summary.CheckRuns))
	}
}

func TestSummaryTickPublishesObsoleteSettlementThenSupersedingLatestCheckRunID(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openStore(t, conn)
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	rearmed := false
	pub := &recPub{onPublish: func(contracts.Envelope) {
		if rearmed {
			return
		}
		rearmed = true
		if err := recordCheck(store,
			owner, repo, number, sha,
			"late-check", "808", "https://example.test/808", "queued", "", "",
		); err != nil {
			t.Fatalf("record queued check during publication: %v", err)
		}
	}}
	if err := recordCheck(store,
		owner, repo, number, sha,
		"build", "807", "https://example.test/807", "completed", "success", "2026-09-07T03:00:00Z",
	); err != nil {
		t.Fatalf("record initial check: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	gen0 := getState(t, store, owner, repo, number, sha).Generation

	runSummaryTick(store, pub, time.Second, logging.New("test"))
	if got := pub.count(); got != 1 {
		t.Fatalf("published %d envelopes, want the obsolete first settlement", got)
	}
	var firstPayload Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &firstPayload); err != nil {
		t.Fatalf("decode first payload: %v", err)
	}
	if maxCheckRunID(firstPayload.CheckRuns) != 807 {
		t.Fatalf("first payload latest_check_run_id = %d, want 807", maxCheckRunID(firstPayload.CheckRuns))
	}
	rearmedState := getState(t, store, owner, repo, number, sha)
	if rearmedState.Generation <= gen0 || rearmedState.SettledEmitted {
		t.Fatalf("post-publication rearmed state = %+v, want a newer unsettled version", rearmedState)
	}

	waitCacheChecks(t, store, owner, repo, number, sha, 2)
	if err := recordCheck(store,
		owner, repo, number, sha,
		"late-check", "808", "https://example.test/808", "completed", "success", "2026-09-07T03:01:00Z",
	); err != nil {
		t.Fatalf("complete queued check: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 2)
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	runSummaryTick(store, pub, time.Second, logging.New("test"))

	if got := pub.count(); got != 2 {
		t.Fatalf("published %d envelopes, want one re-settlement", got)
	}
	var secondPayload Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &secondPayload); err != nil {
		t.Fatalf("decode re-settled payload: %v", err)
	}
	if maxCheckRunID(secondPayload.CheckRuns) <= maxCheckRunID(firstPayload.CheckRuns) {
		t.Fatalf("re-settled latest_check_run_id = %d, want greater than %d", maxCheckRunID(secondPayload.CheckRuns), maxCheckRunID(firstPayload.CheckRuns))
	}
	if secondPayload.SupersededSettlement != "true" {
		t.Fatalf("superseded settlement = %q, want true", secondPayload.SupersededSettlement)
	}
	if settled := getState(t, store, owner, repo, number, sha); settled.Generation <= gen0 || !settled.SettledEmitted || settled.EmittedCount < 2 {
		t.Fatalf("final state = %+v, want a newer settled version with both emissions recorded", settled)
	}
}
func TestSummaryTickWaitsForChecksThenPublishesOnce(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	store := openStore(t, conn)
	pub := &recPub{}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	if err := recordCheck(store, owner, repo, number, sha, "build", "810", "https://example.test/810", "in_progress", "", ""); err != nil {
		t.Fatalf("record in-progress check: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)
	runSummaryTick(store, pub, 0, logging.New("test"))
	if pub.count() != 0 {
		t.Fatalf("in-progress check published %d envelopes", pub.count())
	}
	if err := recordCheck(store, owner, repo, number, sha, "build", "810", "https://example.test/810", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record completed check: %v", err)
	}
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, 0, logging.New("test"))
	runSummaryTick(store, pub, 0, logging.New("test"))
	if pub.count() != 1 {
		t.Fatalf("completed check published %d envelopes, want one", pub.count())
	}
}

// A settlement whose publication fails keeps its claim (publish), so a tick within the claim's
// window, twice the debounce, publishes nothing, and the first tick past it takes the claim over
// and publishes the settlement once, under the kept claim. The store stamps on a fake that stands
// until the test moves it, and keeps its compare-and-swap backoffs on the real clock (stampsOn).
func TestSummaryTickRetriesSettlementAfterPublishFailure(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	store := openStore(t, conn, WithClock(stampsOn(t, fake)))
	pub := &recPub{}
	const (
		owner    = "example-org"
		repo     = "example-repo"
		number   = "42"
		sha      = "abcdef1234567890abcdef1234567890abcdef12"
		debounce = time.Second
	)
	if err := recordCheck(store, owner, repo, number, sha, "build", "811", "https://example.test/811", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record completed check: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	pub.setErr(errors.New("nats unavailable"))
	runSummaryTick(store, pub, debounce, logging.New("test"))
	failed := getState(t, store, owner, repo, number, sha)
	if failed.SettledEmitted {
		t.Fatal("failed publication marked the state settled")
	}
	if !failed.Claim.ownBasis() || failed.Claim.Generation != failed.Generation {
		t.Fatalf("failed publication left claim %+v at generation %d, want its claim kept", failed.Claim, failed.Generation)
	}
	key := Key(owner, repo, number, sha)
	waitCached(t, store, key, func(st State) bool { return st.Claim != nil && st.Claim.ID == failed.Claim.ID })

	pub.setErr(nil)
	runSummaryTick(store, pub, debounce, logging.New("test"))
	if pub.count() != 0 {
		t.Fatalf("a tick within the kept claim's window published %d envelopes, want none", pub.count())
	}
	fake.Advance(claimWindow(failed.Claim, debounce) + time.Millisecond)
	pub.onPublish = func(contracts.Envelope) {
		if held := getState(t, store, owner, repo, number, sha); held.Claim == nil || held.Claim.ID != failed.Claim.ID || held.Generation != failed.Generation {
			t.Errorf("the retry was published from generation %d under claim %+v, want the kept claim %+v", held.Generation, held.Claim, failed.Claim)
		}
	}
	runSummaryTick(store, pub, debounce, logging.New("test"))
	if pub.count() != 1 {
		t.Fatalf("retry published %d envelopes, want one", pub.count())
	}
	if !getState(t, store, owner, repo, number, sha).SettledEmitted {
		t.Fatal("successful retry did not mark the state settled")
	}
}

// A claim older than twice the debounce is reclaimed and the head published. The store stands on a
// fake, and the claim is stamped a millisecond past the window before the moment the passes run at.
func TestSummaryTickReclaimsStaleClaim(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	store := openStore(t, conn, WithClock(fake))
	pub := &recPub{}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	debounce := 20 * time.Millisecond
	if err := recordCheck(store, owner, repo, number, sha, "build", "812", "https://example.test/812", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record completed check: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	state := getState(t, store, owner, repo, number, sha)
	setClaim(t, store, owner, repo, number, sha, &SettlementClaim{
		Hash:       state.Hash(),
		Generation: state.Generation,
		ClaimedAt:  fake.Now().Add(-2*debounce - time.Millisecond).UnixMilli(),
	})

	runSummaryTick(store, pub, debounce, logging.New("test"))
	runSummaryTick(store, pub, debounce, logging.New("test"))
	if got := pub.count(); got != 1 {
		t.Fatalf("stale claim published %d envelopes, want one", got)
	}
	if settled := getState(t, store, owner, repo, number, sha); !settled.SettledEmitted || settled.Claim != nil {
		t.Fatalf("stale claim final state = %+v, want settled with no claim", settled)
	}
}

// A terminal check observed again with changed metadata re-arms its settled head, and the head
// settles again only once it has been quiet for the debounce. The store stamps the observation on a
// fake that stands, so the pass before the debounce runs at the observation's own moment, and the
// pass after it a debounce later.
func TestSummaryTickWaitsForQuietChangedTerminalObservation(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	store := openStore(t, conn, WithClock(fake))
	pub := &recPub{}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	debounce := time.Second
	if err := recordCheck(store, owner, repo, number, sha, "build", "813", "https://example.test/813", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record initial terminal check: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	runSummaryTick(store, pub, debounce, logging.New("test"))
	if got := pub.count(); got != 1 {
		t.Fatalf("initial terminal check published %d envelopes, want 1", got)
	}
	first := pub.last()

	if err := recordCheck(store, owner, repo, number, sha, "build", "813", "https://example.test/813-rerendered", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record changed terminal check: %v", err)
	}
	// The pass before the debounce judges the re-armed record, unsettled and stamped at the fake's
	// moment, so it is the debounce alone that holds it.
	waitCached(t, store, Key(owner, repo, number, sha), func(st State) bool {
		return st.Checks["build"].URL == "https://example.test/813-rerendered" && !st.SettledEmitted
	})
	runSummaryTick(store, pub, debounce, logging.New("test"))
	if got := pub.count(); got != 1 {
		t.Fatalf("changed terminal check published %d envelopes before debounce, want 1", got)
	}

	fake.Advance(debounce)
	runSummaryTick(store, pub, debounce, logging.New("test"))
	if got := pub.count(); got != 2 {
		t.Fatalf("changed terminal check published %d envelopes after debounce, want 2", got)
	}
	if second := pub.last(); second.DedupeKey == first.DedupeKey {
		t.Fatalf("changed terminal check reused dedupe key %q", second.DedupeKey)
	}
}

func TestSummaryTickPublishesLegacyResettledRecordWithoutTimestamps(t *testing.T) {
	// A record written by a deployed listener carries no check timestamps at all;
	// its attempt set is the settlement identity, so it settles like any other
	// record a head-gated listener left inside the handover grace. Its last event is the moment
	// the store's fake stands at, which the pass runs at.
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	store := openStore(t, conn, WithClock(fake))
	pub := &recPub{}
	const (
		owner  = "example-org"
		repo   = "example-repo"
		number = "42"
		sha    = "abcdef1234567890abcdef1234567890abcdef12"
	)
	legacy := []byte(`{
		"owner":"example-org",
		"repo":"example-repo",
		"number":"42",
		"sha":"abcdef1234567890abcdef1234567890abcdef12",
		"checks":{
			"build":{
				"check_run_id":"814",
				"url":"https://example.test/814",
				"status":"completed",
				"conclusion":"success"
			}
		},
		"resettled":true,
		"last_event_at":` + strconv.FormatInt(fake.Now().UnixMilli(), 10) + `
	}`)
	if _, err := store.watcher.KV().WatchHandle().Put(testnats.Context(t), Key(owner, repo, number, sha), legacy); err != nil {
		t.Fatalf("store legacy state: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)

	runSummaryTick(store, pub, 0, logging.New("test"))
	if got := pub.count(); got != 1 {
		t.Fatalf("legacy resettled record published %d envelopes, want 1", got)
	}
	var summary Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &summary); err != nil {
		t.Fatalf("decode settlement: %v", err)
	}
	if len(summary.CheckRuns) != 1 || summary.CheckRuns[0] != (CheckRunRef{Name: "build", ID: 814, Conclusion: "success"}) {
		t.Fatalf("check_runs = %+v, want [{build 814 success}]", summary.CheckRuns)
	}
}
