package cistore

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cievidence"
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

func TestSummaryTickRetriesSettlementAfterPublishFailure(t *testing.T) {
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
	if err := recordCheck(store, owner, repo, number, sha, "build", "811", "https://example.test/811", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record completed check: %v", err)
	}
	waitCacheChecks(t, store, owner, repo, number, sha, 1)
	setLastEventAt(t, store, owner, repo, number, sha, 0)
	pub.setErr(errors.New("nats unavailable"))
	runSummaryTick(store, pub, time.Second, logging.New("test"))
	failed := getState(t, store, owner, repo, number, sha)
	if failed.SettledEmitted {
		t.Fatal("failed publication marked the state settled")
	}
	if failed.Claim != nil {
		t.Fatalf("failed publication retained claim %+v", failed.Claim)
	}

	pub.setErr(nil)
	runSummaryTick(store, pub, time.Second, logging.New("test"))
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

// stuckPub is a Publisher whose publication reaches the bus and then never returns, as a process
// that dies right after its publish leaves it: each envelope goes to envelopes, and Publish waits
// for release.
type stuckPub struct {
	envelopes chan contracts.Envelope
	release   chan struct{}
}

func (p *stuckPub) Publish(env contracts.Envelope) error {
	p.envelopes <- env
	<-p.release
	return nil
}

// runStuck runs pass with a stuckPub on a goroutine of its own and answers the first envelope it
// publishes, failing t when pass ends with none. The test's end releases the publication and waits
// for pass to return, before the stores it uses close.
func runStuck(t *testing.T, pass func(Publisher)) contracts.Envelope {
	t.Helper()
	pub := &stuckPub{envelopes: make(chan contracts.Envelope, 1), release: make(chan struct{})}
	done := make(chan struct{})
	go func() {
		defer close(done)
		pass(pub)
	}()
	t.Cleanup(func() {
		close(pub.release)
		<-done
	})
	select {
	case env := <-pub.envelopes:
		return env
	case <-done:
		t.Fatal("the pass ended with no publication")
	case <-testwait.Context(t).Done():
		t.Fatal("gave up waiting for the pass's publication")
	}
	return contracts.Envelope{}
}

// landedPub is a Publisher whose publication reaches the bus and then answers err, as a publish
// whose acknowledgement times out after the stream stored the message answers: each envelope is
// kept, as recPub keeps it, and Publish answers err.
type landedPub struct {
	recPub
	err error
}

func (p *landedPub) Publish(env contracts.Envelope) error {
	if err := p.recPub.Publish(env); err != nil {
		return err
	}
	return p.err
}

// verifyOnRow is where each verify-on row of TestTheSettlementStateTable starts: two verifying
// listeners, A and B, of one rig's buckets (bridgeRig.verifyingStore), on recordRunsHead, at the
// moment A has claimed the head at now and Dispatch has answered A's request (old). claimed is
// the record holding A's claim, expired the moment that claim runs out (its window past its
// stamp), and later a minute past it, when B finds the claim stale.
type verifyOnRow struct {
	r              *bridgeRig
	a, b           *Store
	za, zb         *summarizer
	pubA, pubB     *recPub
	now            int64
	old            uint64
	claimed        State
	expired, later time.Time
}

func newVerifyOnRow(t *testing.T, logger *logging.Logger) *verifyOnRow {
	t.Helper()
	r := newBridgeRig(t)
	v := &verifyOnRow{r: r, a: r.verifyingStore(t), b: r.verifyingStore(t), pubA: &recPub{}, pubB: &recPub{}}
	readyHead(t, v.a, v.b)
	v.za, v.zb = testSummarizer(v.a, 0), testSummarizer(v.b, 0)
	v.now = r.fake.Now().UnixMilli()
	v.za.pass(t.Context(), v.pubA, logger, v.now)
	v.old = asked(t, v.za)
	answer(t, r.writer, v.old, v.a, v.b)
	if v.claimed, _ = recordRunsStored(t, v.a); v.claimed.Claim == nil {
		t.Fatalf("A's pass left the record with no claim: %+v", v.claimed)
	}
	v.expired = time.UnixMilli(v.claimed.Claim.ClaimedAt).Add(verifyClaimWindow)
	v.later = v.expired.Add(time.Minute)
	return v
}

// renewedBy runs z's pass at the moment at, z being the summary loop of s, on s's copy of the record
// as the bucket holds it, and checks that z renewed the record's marked claim at its generation,
// v.claimed's, under a new claim stamped at that moment that the mark still counts for, and asked a
// verify request of its own past after, publishing nothing yet. It answers that request.
func (v *verifyOnRow) renewedBy(t *testing.T, logger *logging.Logger, s *Store, z *summarizer, pub *recPub, at time.Time, after uint64) uint64 {
	t.Helper()
	_, revision := recordRunsStored(t, s)
	cachedAt(t, s, verifyRecordKey, revision)
	v.r.fake.Set(at)
	z.pass(t.Context(), pub, logger, at.UnixMilli())
	renewed, _ := recordRunsStored(t, s)
	if renewed.Generation != v.claimed.Generation || renewed.Claim == nil || renewed.Claim.Generation != v.claimed.Generation ||
		renewed.Claim.ClaimedAt != at.UnixMilli() || !renewed.publishingMarked() || pub.count() != 0 {
		t.Fatalf("the pass past the claim's window left the record at generation %d with claim %+v (marked %v) and published %d settlements; "+
			"want the claim renewed at generation %d under a new claim the mark counts for, and nothing published before an answer",
			renewed.Generation, renewed.Claim, renewed.publishingMarked(), pub.count(), v.claimed.Generation)
	}
	request := asked(t, z)
	if request <= after {
		t.Fatalf("the renewing listener asked at %d, not past the request at %d", request, after)
	}
	return request
}

// takenOverBy runs z's pass at the moment at, z being the summary loop of s, on s's copy of the
// record as the bucket holds it, and checks that z took the record's claim over (TakeOverClaim):
// the record keeps v.claimed's generation and the claim's ID, stamped at that moment, and holds a
// publishing mark that counts for the claim exactly where marked says (the mark is keyed by the
// claim's ID, so it counts across a takeover); z waits on request, the episode's one verify
// request, which the bucket still holds, writes none, and publishes nothing yet.
func (v *verifyOnRow) takenOverBy(t *testing.T, logger *logging.Logger, s *Store, z *summarizer, pub *recPub, at time.Time, request uint64, marked bool) {
	t.Helper()
	_, revision := recordRunsStored(t, s)
	cachedAt(t, s, verifyRecordKey, revision)
	v.r.fake.Set(at)
	z.pass(t.Context(), pub, logger, at.UnixMilli())
	taken, _ := recordRunsStored(t, s)
	if taken.Generation != v.claimed.Generation || taken.Claim == nil || taken.Claim.Generation != v.claimed.Generation ||
		taken.Claim.ID != v.claimed.Claim.ID || taken.Claim.ClaimedAt != at.UnixMilli() || taken.publishingMarked() != marked || pub.count() != 0 {
		t.Fatalf("the pass past the claim's window left the record at generation %d with claim %+v (marked %v) and published %d settlements; "+
			"want claim %s taken over at generation %d, marked %v, and nothing published yet",
			taken.Generation, taken.Claim, taken.publishingMarked(), pub.count(), v.claimed.Claim.ID, v.claimed.Generation, marked)
	}
	if waited, stored := asked(t, z), storedRequest(t, s); waited != request || stored != request {
		t.Fatalf("the listener that took the claim over waits on request %d and the bucket holds %d; want the episode's one request %d", waited, stored, request)
	}
}

// takesOverOnTheStoredAnswer has B take A's marked claim over at v.later (takenOverBy), waiting on
// A's request, whose answer Dispatch stored while A's claim was live. A, where it is alive
// (aResumes), passes with the wait it kept and publishes nothing, since the record no longer
// carries its claim as A last wrote it; and B's pass publishes the claim's settlement once on that
// stored answer, with the claim's generation and dedupe key. It answers B's envelope.
func (v *verifyOnRow) takesOverOnTheStoredAnswer(t *testing.T, logger *logging.Logger, aResumes bool) contracts.Envelope {
	t.Helper()
	v.takenOverBy(t, logger, v.b, v.zb, v.pubB, v.later, v.old, true)
	if aResumes {
		v.za.pass(t.Context(), v.pubA, logger, v.later.UnixMilli())
	}
	v.zb.pass(t.Context(), v.pubB, logger, v.later.UnixMilli())
	if want := settlementKey(v.claimed.Generation); v.pubA.count() != 0 || v.pubB.count() != 1 || v.pubB.last().DedupeKey != want {
		t.Fatalf("the stored answer to A's request published %d settlements from A and %d from B; want one from B, with the dedupe key %s",
			v.pubA.count(), v.pubB.count(), want)
	}
	return v.pubB.last()
}

// renewedByVerifyOff checks that a mixed-setting listener preserves the published identity even
// when the marked claim was last taken with verify on.
func (v *verifyOnRow) renewedByVerifyOff(t *testing.T, logger *logging.Logger, crashed contracts.Envelope) {
	t.Helper()
	off := openStore(t, v.r.conn, WithEvidenceBucket(v.r.handle), WithClock(stampsOn(t, v.r.fake)))
	v.r.fake.Advance(verifyClaimWindow + time.Minute)
	_, revision := recordRunsStored(t, off)
	cachedAt(t, off, verifyRecordKey, revision)
	pub := &recPub{}
	testSummarizer(off, 0).pass(t.Context(), pub, logger, v.r.fake.Now().UnixMilli())
	st, _ := recordRunsStored(t, off)
	if pub.count() != 1 || st.Generation != v.claimed.Generation || !st.SettledEmitted || st.Claim != nil {
		t.Fatalf("the verify-off listener published %d settlements and left generation %d, settled %v, claim %+v; want one renewed settlement at generation %d",
			pub.count(), st.Generation, st.SettledEmitted, st.Claim, v.claimed.Generation)
	}
	v.sameIdentity(t, crashed, pub.last())
}

// sameIdentity fails t unless recovered is the settlement crashed published again: the same check
// runs, snapshot, generation and dedupe key.
func (v *verifyOnRow) sameIdentity(t *testing.T, crashed, recovered contracts.Envelope) {
	t.Helper()
	settlements := settlementsOf(t, []contracts.Envelope{crashed, recovered})
	was, is := settlements[0], settlements[1]
	if !slices.Equal(is.CheckRuns, was.CheckRuns) || is.Snapshot != was.Snapshot || is.Generation != was.Generation || recovered.DedupeKey != crashed.DedupeKey {
		t.Fatalf("the settlement after the crash %+v (%s) is not the crashed one %+v (%s), its identity kept", is, recovered.DedupeKey, was, crashed.DedupeKey)
	}
}

// settlementKey is the dedupe key of recordRunsHead's settlement at generation.
func settlementKey(generation uint64) string {
	return fmt.Sprintf("github.checks.%s/%s.pr.%s.%s.g%d", verifyHead.Owner, verifyHead.Repo, verifyHead.Number, verifyHead.SHA, generation)
}

// The settlement of one pull request through each state, owed, claimed, published and marked, and
// at each event that can come between them: a crash after the publish with verify off; a stale
// claim that waited on an unanswered verify request, identified (taken over) and not (reclaimed);
// with verify on, the publishing mark's events (markPublishing) -- a mark committed after its
// claim ran out, a holder paused after its mark until then, an old holder paused across another
// replica's takeover, a reclaim racing a mark in either order, a write that re-arms nothing
// between the publish and a crash, a replica that took the claim over and stops before its
// answer, a give-up of a marked claim's request, a record re-armed after the publish, a crash
// after the publish of a marked claim, a publish that errors after the stream stored it and a
// write and a claim of main's build after it, and a crash before the mark -- and a claim taken
// over after a bare read answer added a failure to the live evidence; a rerun on one SHA, one SHA
// on two pull requests, a rollback with observations this build never settled, a write of main's
// build, a claim of main's build, and a write of this build over a settlement main published whose
// groups differ (D13). A stale identified verify claim on a record still at its generation and
// snapshot is taken over with its one request (TakeOverClaim), and any other stale claim is
// reclaimed at the next generation (ReclaimSettlement). Each row runs this build's listener store
// and Dispatch's writer on one bucket (bridgeRig) -- each verify-on row two or three verifying
// listeners of it (verifyOnRow) -- its passes at a debounce of zero unless the row says otherwise;
// main's build is a store with no evidence bucket (bridgeRig.mainFold), and main's settlement is
// its loop's mark (settleAsTheBuildBefore).
func TestTheSettlementStateTable(t *testing.T) {
	logger := logging.New("test")
	t.Run("owed, claimed, published and marked", func(t *testing.T) {
		r := newBridgeRig(t)
		o := sharedRun(t, sharedAppA, 100, "success")
		observeEvidence(t, r.store, o)
		key := Key(o.Owner, o.Repo, o.Number, o.SHA)
		owed := getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA)
		if owed.SettledEmitted || owed.Claim != nil || !settlementReady(owed) {
			t.Fatalf("the record is not owed: %+v", owed)
		}
		_, _, revision := storedRaw(t, r.store, key)
		cachedAt(t, r.store, key, revision)
		cached, _ := r.store.cached(key)
		now := r.fake.Now().UnixMilli()
		claimed, ok, err := r.store.ClaimSettlement(key, cached.Hash(), cached.Generation, now, 0)
		if err != nil || !ok || claimed.Claim == nil || claimed.Generation != owed.Generation || claimed.SettledEmitted {
			t.Fatalf("the claim of the owed record: %+v, %v, %v", claimed, ok, err)
		}
		pub := &recPub{}
		testSummarizer(r.store, 0).publish(pub, logger, key, o.SHA, claimed.Generation, claimed.Claim.Hash, claimed.Claim.ClaimedAt, 0, now)
		settled := onlySettlement(t, settlementsOf(t, pub.all()), "the claimed record")
		marked := getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA)
		if settled.Generation != owed.Generation || settled.Snapshot != owed.Hash() || !marked.SettledEmitted || marked.Claim != nil ||
			marked.EmittedCount != 1 || marked.Generation != owed.Generation {
			t.Fatalf("published %+v and marked %+v, want the claim's settlement and the record marked at its generation", settled, marked)
		}
		if settlements := r.settleNow(t, pub, logger, key); len(settlements) != 0 {
			t.Fatalf("the marked record settled again: %+v", settlements)
		}
	})

	t.Run("a crash after publish", func(t *testing.T) {
		r := newBridgeRig(t)
		o := sharedRun(t, sharedAppA, 100, "failure")
		observeEvidence(t, r.store, o)
		key := Key(o.Owner, o.Repo, o.Number, o.SHA)
		_, _, revision := storedRaw(t, r.store, key)
		cachedAt(t, r.store, key, revision)
		cached, _ := r.store.cached(key)
		claimed, ok, err := r.store.ClaimSettlement(key, cached.Hash(), cached.Generation, r.fake.Now().UnixMilli(), 0)
		if err != nil || !ok {
			t.Fatalf("the claim: %v, %v", ok, err)
		}
		// The process publishes its claim's settlement and stops before its mark.
		pub := &recPub{}
		env, err := settlementEnvelope(claimed, contracts.NowMillis())
		if err != nil {
			t.Fatal(err)
		}
		if err := pub.Publish(env); err != nil {
			t.Fatal(err)
		}
		crashed := onlySettlement(t, settlementsOf(t, pub.all()), "the publish before the crash")
		// The process that starts again finds its claim stale once its window has passed, on a
		// record whose snapshot has not moved since the claim, and publishes the same settlement
		// again: the same generation, snapshot and dedupe key. The envelope carries no
		// Nats-Msg-Id, so the stream stores both copies, and each reader drops the second by its
		// dedupe key and generation: every reader sees one identity.
		r.fake.Advance(time.Millisecond)
		var again []Summary
		for range 2 {
			again = append(again, r.settleNow(t, pub, logger, key)...)
		}
		recovered := onlySettlement(t, again, "the start after the crash")
		if !slices.Equal(recovered.CheckRuns, crashed.CheckRuns) || recovered.Snapshot != crashed.Snapshot || recovered.Generation != crashed.Generation ||
			!slices.Equal(recovered.Failed.Checks, crashed.Failed.Checks) {
			t.Fatalf("the settlement after the crash %+v is not the crashed one %+v, its identity kept", recovered, crashed)
		}
		if pub.last().DedupeKey != env.DedupeKey {
			t.Fatalf("the settlement after the crash has the dedupe key %s, want the crashed one's %s", pub.last().DedupeKey, env.DedupeKey)
		}
		if marked := getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA); !marked.SettledEmitted || marked.Claim != nil {
			t.Fatalf("the record after the recovery is not marked: %+v", marked)
		}
		if settlements := r.settleNow(t, pub, logger, key); len(settlements) != 0 {
			t.Fatalf("the recovered record settled a third time: %+v", settlements)
		}
	})

	// A stale identified claim taken with verify on whose request is unanswered is taken over by
	// the next listener to find it (TakeOverClaim), keeping its ID, generation and one request: the
	// answer to that request, landing after the takeover, publishes the head once, at the claim's
	// generation, from the listener that took it over, and nothing from the holder resuming with the
	// wait it kept. This row runs two verifying listeners, A and B, on one bucket and one fake
	// (verify_test.go's rig), which it moves past A's claim window before B's pass.
	t.Run("a stale identified claim whose verify request is unanswered", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		fake := verifyFake()
		a, b := openVerifyingStore(t, conn, fake), openVerifyingStore(t, conn, fake)
		writer := dispatchWriter(t, conn)
		readyHead(t, a, b)
		za, pubA := testSummarizer(a, 0), &recPub{}
		zb, pubB := testSummarizer(b, 0), &recPub{}

		za.pass(t.Context(), pubA, logger, fake.Now().UnixMilli())
		old := asked(t, za)
		waitHeadCached(t, func(st State) bool { return st.Claim != nil }, b)
		claimed, _ := recordRunsStored(t, a)
		later := time.UnixMilli(claimed.Claim.ClaimedAt).Add(verifyClaimWindow + time.Minute)
		fake.Set(later)
		zb.pass(t.Context(), pubB, logger, later.UnixMilli())
		if st, _ := recordRunsStored(t, b); st.Claim == nil || st.Generation != claimed.Generation || st.Claim.ID != claimed.Claim.ID ||
			st.Claim.ClaimedAt != later.UnixMilli() {
			t.Errorf("B's pass past the claim's window left the record at generation %d with claim %+v; want claim %s taken over at generation %d",
				st.Generation, st.Claim, claimed.Claim.ID, claimed.Generation)
		}
		if waited, stored := asked(t, zb), storedRequest(t, b); waited != old || stored != old {
			t.Fatalf("B waits on request %d and the bucket holds %d; want the claim's one request %d", waited, stored, old)
		}

		// The answer to the claim's request lands, and A resumes with the wait it kept.
		answer(t, writer, old, a, b)
		za.pass(t.Context(), pubA, logger, later.UnixMilli())
		zb.pass(t.Context(), pubB, logger, later.UnixMilli())
		if want := settlementKey(claimed.Generation); pubA.count() != 0 || pubB.count() != 1 || pubB.last().DedupeKey != want {
			t.Fatalf("the answer to the claim's request %d published %d settlements from A and %d from B; want one from B, with the dedupe key %s",
				old, pubA.count(), pubB.count(), want)
		}
	})

	// A stale claim whose ID an older writer dropped is reclaimed with a new generation, as the
	// build before reclaims every stale claim, and never taken over: the answer to its old request,
	// landing after the reclaim, publishes nothing through the wait its holder kept, and the head
	// settles once, at the next generation, on the answer to the next claim's request. This row runs
	// two verifying listeners, A and B, on one bucket and one fake (verify_test.go's rig), which it
	// moves past A's claim window before B's pass.
	t.Run("a stale unidentified claim whose verify request is unanswered", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		fake := verifyFake()
		a, b := openVerifyingStore(t, conn, fake), openVerifyingStore(t, conn, fake)
		writer := dispatchWriter(t, conn)
		readyHead(t, a, b)
		za, pubA := testSummarizer(a, 0), &recPub{}
		zb, pubB := testSummarizer(b, 0), &recPub{}

		za.pass(t.Context(), pubA, logger, fake.Now().UnixMilli())
		old := asked(t, za)
		if _, dropped, err := a.casState(verifyRecordKey, func(st *State) (bool, error) {
			st.Claim.ID = ""
			return true, nil
		}); err != nil || !dropped {
			t.Fatalf("drop the claim ID as an older writer does: dropped %v, error %v", dropped, err)
		}
		waitHeadCached(t, func(st State) bool { return st.Claim != nil && st.Claim.ID == "" }, b)
		claimed, _ := recordRunsStored(t, a)
		later := time.UnixMilli(claimed.Claim.ClaimedAt).Add(verifyClaimWindow + time.Minute)
		fake.Set(later)
		zb.pass(t.Context(), pubB, logger, later.UnixMilli())
		if st, _ := recordRunsStored(t, b); st.Claim != nil || st.Generation != claimed.Generation+1 {
			t.Errorf("B's pass past the claim's window left the record at generation %d with claim %+v; want it reclaimed at generation %d with no claim",
				st.Generation, st.Claim, claimed.Generation+1)
		}

		// The answer to A's old request lands, and A resumes with the wait it kept.
		answer(t, writer, old, a, b)
		za.pass(t.Context(), pubA, logger, later.UnixMilli())
		zb.pass(t.Context(), pubB, logger, later.UnixMilli())
		if pubA.count() != 0 || pubB.count() != 0 {
			t.Fatalf("the answer to the stale claim's old request %d published %d settlements from A and %d from B, want none", old, pubA.count(), pubB.count())
		}

		next, _ := recordRunsStored(t, b)
		if next.Claim == nil || next.Claim.Generation != claimed.Generation+1 {
			t.Fatalf("after the reclaim the record holds claim %+v, want one of generation %d", next.Claim, claimed.Generation+1)
		}
		request := storedRequest(t, b)
		if request <= old {
			t.Fatalf("the next claim's request is at %d, not past the old one at %d", request, old)
		}
		answer(t, writer, request, a, b)
		za.pass(t.Context(), pubA, logger, later.UnixMilli())
		zb.pass(t.Context(), pubB, logger, later.UnixMilli())
		published := append(pubA.all(), pubB.all()...)
		want := fmt.Sprintf("github.checks.%s/%s.pr.%s.%s.g%d", verifyHead.Owner, verifyHead.Repo, verifyHead.Number, verifyHead.SHA, claimed.Generation+1)
		if len(published) != 1 || published[0].DedupeKey != want {
			t.Fatalf("the answer to the next claim's request published %d settlements from A and %d from B; want one, with the dedupe key %s", pubA.count(), pubB.count(), want)
		}
	})

	// A holder whose claim runs out between the authorization point's approval and its
	// publication publishes nothing on the answer to its old request, whether its mark commits
	// after the claim ran out or it stands still after its mark until then: the authorization
	// point it reads again after the mark, at its store's clock, refuses. The mark stands and is
	// keyed by the claim's ID, so the claim is taken over at its generation and settles once on
	// the stored answer.
	for _, row := range []struct {
		name      string
		committed bool
	}{
		{"verify on, a mark committed after its claim ran out", false},
		{"verify on, a holder paused after its mark until its claim ran out", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			v := newVerifyOnRow(t, logger)
			v.a.markHook = func(committed bool) {
				if committed == row.committed {
					v.r.fake.Set(v.expired)
				}
			}
			v.za.pass(t.Context(), v.pubA, logger, v.now)
			v.a.markHook = nil
			if v.pubA.count() != 0 {
				t.Fatalf("A published %d settlements on the answer to its old request after its claim ran out", v.pubA.count())
			}
			if marked, _ := recordRunsStored(t, v.a); !marked.publishingMarked() || !sameClaim(*marked.Claim, *v.claimed.Claim) {
				t.Fatalf("A's mark did not commit under A's claim: %+v", marked)
			}
			v.takesOverOnTheStoredAnswer(t, logger, true)
		})
	}

	// An old holder paused after its mark, across another replica's takeover of its claim at the
	// same generation and snapshot, publishes nothing on its old answer: the claim B took over is
	// live and the mark counts for it, but the record no longer carries it as A last wrote it
	// (its claimed_at), so the authorization point A reads again refuses. B settles once, on the
	// stored answer to the claim's one request.
	t.Run("verify on, an old holder paused across another replica's takeover", func(t *testing.T) {
		v := newVerifyOnRow(t, logger)
		v.a.markHook = func(committed bool) {
			if committed {
				v.takenOverBy(t, logger, v.b, v.zb, v.pubB, v.later, v.old, true)
			}
		}
		v.za.pass(t.Context(), v.pubA, logger, v.now)
		v.a.markHook = nil
		if v.pubA.count() != 0 {
			t.Fatalf("A published %d settlements on its old answer under the claim B took over", v.pubA.count())
		}
		v.za.pass(t.Context(), v.pubA, logger, v.later.UnixMilli())
		v.zb.pass(t.Context(), v.pubB, logger, v.later.UnixMilli())
		if want := settlementKey(v.claimed.Generation); v.pubA.count() != 0 || v.pubB.count() != 1 || v.pubB.last().DedupeKey != want {
			t.Fatalf("the stored answer to the claim's request published %d settlements from A and %d from B; want one from B, with the dedupe key %s",
				v.pubA.count(), v.pubB.count(), want)
		}
	})

	// A reclaim that races a mark makes no second identity. Where the mark commits first,
	// the reclaim's compare-and-swap refuses the marked claim, which is taken over at its
	// generation and settles once on the stored answer; where the reclaim lands first, the mark's
	// compare-and-swap finds no claim of A's to mark, A publishes nothing, and the head settles
	// once at the next generation. Either way the race stands A still at that point (markHook)
	// past its claim's window, while B reclaims.
	for _, row := range []struct {
		name      string
		committed bool
	}{
		{"verify on, a reclaim racing a mark that committed first", true},
		{"verify on, a reclaim racing a mark that lands first", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			v := newVerifyOnRow(t, logger)
			staleBefore := v.later.Add(-verifyClaimWindow).UnixMilli()
			var reclaimed bool
			v.a.markHook = func(committed bool) {
				if committed != row.committed {
					return
				}
				v.r.fake.Set(v.later)
				var err error
				if reclaimed, err = v.b.ReclaimSettlement(verifyRecordKey, v.claimed.Generation, staleBefore); err != nil {
					t.Fatal(err)
				}
			}
			v.za.pass(t.Context(), v.pubA, logger, v.now)
			v.a.markHook = nil
			if reclaimed == row.committed || v.pubA.count() != 0 {
				t.Fatalf("B's reclaim racing A's mark reclaimed %v and A published %d settlements; want the reclaim %v and none",
					reclaimed, v.pubA.count(), !row.committed)
			}
			if row.committed {
				v.takesOverOnTheStoredAnswer(t, logger, true)
				return
			}
			_, revision := recordRunsStored(t, v.b)
			cachedAt(t, v.b, verifyRecordKey, revision)
			v.zb.pass(t.Context(), v.pubB, logger, v.later.UnixMilli())
			answer(t, v.r.writer, asked(t, v.zb), v.a, v.b)
			v.za.pass(t.Context(), v.pubA, logger, v.later.UnixMilli())
			v.zb.pass(t.Context(), v.pubB, logger, v.later.UnixMilli())
			published := append(v.pubA.all(), v.pubB.all()...)
			if want := settlementKey(v.claimed.Generation + 1); len(published) != 1 || published[0].DedupeKey != want {
				t.Fatalf("after the reclaim A published %d settlements and B %d; want one, with the dedupe key %s", v.pubA.count(), v.pubB.count(), want)
			}
		})
	}

	// A write of this build that re-arms nothing, between A's publish and its crash, keeps A's
	// mark: here Dispatch's read of the head brings the same run and names the pull request by its
	// read, a change of the record's listing alone (RecordExt.Listing). The claim is taken over at
	// its generation, and no next generation follows.
	t.Run("verify on, a write that re-arms nothing between the publish and the crash", func(t *testing.T) {
		v := newVerifyOnRow(t, logger)
		crashed := runStuck(t, func(pub Publisher) { v.za.pass(t.Context(), pub, logger, v.now) })
		before, revision := recordRunsStored(t, v.b)
		run := recordRunsCheck("ci-ok", 1, "completed", "success", "2026-11-22T00:05:00Z")
		if changed, err := v.r.writer.RecordRuns(t.Context(), []contracts.CIObservation{run}); err != nil || !changed {
			t.Fatalf("Dispatch's read of the head: changed %v, %v", changed, err)
		}
		st, written := recordRunsStored(t, v.b)
		if written <= revision || st.Ext == nil || st.Ext.Listing == nil || st.Ext.Listing.By != listedByRead ||
			st.Generation != v.claimed.Generation || st.Hash() != before.Hash() || !st.publishingMarked() {
			t.Fatalf("Dispatch's read left %+v (listing %+v) at revision %d (from %d); want the listing written, the generation %d, the snapshot and A's mark kept",
				st, heldListing(st), written, revision, v.claimed.Generation)
		}
		v.sameIdentity(t, crashed, v.takesOverOnTheStoredAnswer(t, logger, false))
	})

	// A replica that took the claim over and stops before it acts on the answer leaves the claim
	// with its ID, the mark counting for it, and the episode's one request: once its claim goes
	// stale too, the next replica, C, takes it over at the same generation and publishes A's
	// settlement, its identity kept, on the stored answer to that request.
	t.Run("verify on, a replica that took the claim over and stops before its answer", func(t *testing.T) {
		v := newVerifyOnRow(t, logger)
		crashed := runStuck(t, func(pub Publisher) { v.za.pass(t.Context(), pub, logger, v.now) })
		v.takenOverBy(t, logger, v.b, v.zb, v.pubB, v.later, v.old, true)
		c, pubC := v.r.verifyingStore(t), &recPub{}
		zc := testSummarizer(c, 0)
		v.takenOverBy(t, logger, c, zc, pubC, v.later.Add(verifyClaimWindow+time.Minute), v.old, true)
		zc.pass(t.Context(), pubC, logger, v.r.fake.Now().UnixMilli())
		if pubC.count() != 1 || v.pubB.count() != 0 {
			t.Fatalf("the stored answer to the claim's request published %d settlements from C and %d from B; want one, from C", pubC.count(), v.pubB.count())
		}
		v.sameIdentity(t, crashed, pubC.last())
	})

	// A verify-off holder may have published before it died. A verifying listener renews that
	// claim with an ID and publishing mark before asking, so a deleted unanswered request can
	// leave a standing mark without an answer. Reusing its ID after backoff must protect the
	// published identity even from a verify-off listener during a mixed-setting rollout. Dispatch's
	// retirement of the request (Writer.RetireVerify) writes the same stop as the listener's
	// give-up (stopEpisode), so it keeps the generation, the mark and the derived record's schema
	// and Ext too.
	t.Run("verify on, a give-up of a marked claim's request", func(t *testing.T) {
		for _, retire := range []bool{false, true} {
			for _, verifyOff := range []bool{false, true} {
				t.Run(fmt.Sprintf("retired=%v/verify-off-recovery=%v", retire, verifyOff), func(t *testing.T) {
					r := newBridgeRig(t)
					readyHead(t, r.store)
					za := testSummarizer(r.store, 0)
					now := r.fake.Now().UnixMilli()
					crashed := runStuck(t, func(pub Publisher) { za.pass(t.Context(), pub, logger, now) })
					claimed, _ := recordRunsStored(t, r.store)
					b := r.verifyingStore(t)
					v := &verifyOnRow{r: r, a: r.store, b: b, claimed: claimed, zb: testSummarizer(b, 0), pubB: &recPub{},
						later: r.fake.Now().Add(time.Minute)}
					requestB := v.renewedBy(t, logger, b, v.zb, v.pubB, v.later, 0)
					renewed, _ := recordRunsStored(t, b)
					if renewed.Claim.ID == "" || !renewed.publishingMarked() || renewed.Schema != derivedSchema || renewed.Ext.EvidenceSeq == 0 {
						t.Fatalf("the verify-on renewal left claim %+v, mark %+v, schema %d and Ext %+v; want a minted ID that the mark names on a derived record of schema %d",
							renewed.Claim, renewed.Ext.Publishing, renewed.Schema, renewed.Ext, derivedSchema)
					}
					claimID := renewed.Claim.ID
					stoppedAt := v.later.Add(verifyTimeout)
					if retire {
						request := listedRequest(t, r.writer, requestB)
						outcome, _, err := r.writer.RetireVerify(t.Context(), request)
						if err != nil || outcome != RetirementStopped {
							t.Fatalf("Dispatch's retirement of B's request %+v = %v, %v; want it stopped", request, outcome, err)
						}
						stoppedAt = r.fake.Now()
					} else {
						if err := r.writer.DoneVerifying(t.Context(), verifyHead, requestB); err != nil {
							t.Fatalf("delete B's request unanswered: %v", err)
						}
						r.fake.Set(stoppedAt)
						v.zb.pass(t.Context(), v.pubB, logger, stoppedAt.UnixMilli())
					}
					stopped, _ := recordRunsStored(t, b)
					if stopped.Claim != nil || stopped.Generation != claimed.Generation || !stopped.markStands(stopped.Hash()) ||
						stopped.Ext.Publishing.ClaimID != claimID || stopped.VerifyRetryAt <= stoppedAt.UnixMilli() || v.pubB.count() != 0 ||
						stopped.Schema != derivedSchema || stopped.Ext.EvidenceSeq != renewed.Ext.EvidenceSeq {
						t.Fatalf("the stop left %+v and published %d settlements; want no claim, the generation %d and mark for %s kept, a backoff ahead, schema %d and Ext kept, and none",
							stopped, v.pubB.count(), claimed.Generation, claimID, derivedSchema)
					}
					if retire {
						if err := r.writer.DoneVerifying(t.Context(), verifyHead, requestB); err != nil {
							t.Fatalf("delete B's retired request: %v", err)
						}
						read, err := r.writer.CarriesHead(recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA)
						if err != nil || !read.Stopped {
							t.Fatalf("CarriesHead of the retired record = %+v, %v; want it stopped", read, err)
						}
						if cleared, err := r.writer.ClearVerifyStop(t.Context(), verifyHead, read.Stop, read.Stream); err != nil || !cleared {
							t.Fatalf("clear the retired record's stop = %v, %v; want it cleared", cleared, err)
						}
						want := stopped
						want.VerifyStopped, want.VerifyStops, want.VerifyRetryAt = "", 0, 0
						if after, _ := recordRunsStored(t, b); !reflect.DeepEqual(after, want) {
							t.Fatalf("the clear of a derived record wrote %+v, want %+v: only the three stop fields cleared, schema %d, Ext and the mark kept", after, want, derivedSchema)
						}
					}
					retry := time.UnixMilli(stopped.VerifyRetryAt)
					r.fake.Set(retry)
					v.zb.pass(t.Context(), v.pubB, logger, retry.UnixMilli())
					next, _ := recordRunsStored(t, b)
					if next.Claim == nil || next.Generation != claimed.Generation || !next.publishingMarked() || next.Claim.ID != claimID {
						t.Fatalf("the claim after the backoff is %+v at generation %d (marked %v); want claim %s of generation %d the mark counts for",
							next.Claim, next.Generation, next.publishingMarked(), claimID, claimed.Generation)
					}
					if verifyOff {
						v.renewedByVerifyOff(t, logger, crashed)
						return
					}
					answer(t, r.writer, asked(t, v.zb), b)
					v.zb.pass(t.Context(), v.pubB, logger, retry.UnixMilli())
					if v.pubB.count() != 1 {
						t.Fatalf("the answer to the next claim's request published %d settlements, want one", v.pubB.count())
					}
					v.sameIdentity(t, crashed, v.pubB.last())
				})
			}
		}
	})

	// A record re-armed after A's publish -- a new run of the head -- moves the generation the mark
	// named and drops the mark: the stale claim is reclaimed, not renewed, and the new snapshot
	// settles, once, at a later generation.
	t.Run("verify on, a record re-armed after the publish", func(t *testing.T) {
		v := newVerifyOnRow(t, logger)
		crashed := settlementsOf(t, []contracts.Envelope{runStuck(t, func(pub Publisher) { v.za.pass(t.Context(), pub, logger, v.now) })})[0]
		if err := v.a.Record(t.Context(), recordRunsCheck("lint", 2, "completed", "success", "2026-11-22T00:06:00Z")); err != nil {
			t.Fatal(err)
		}
		rearmed, revision := recordRunsStored(t, v.b)
		if rearmed.Generation == v.claimed.Generation || rearmed.publishingMarked() {
			t.Fatalf("the new run left the record at generation %d (marked %v); want it re-armed past %d", rearmed.Generation, rearmed.publishingMarked(), v.claimed.Generation)
		}
		cachedAt(t, v.b, verifyRecordKey, revision)
		v.r.fake.Set(v.later)
		v.zb.pass(t.Context(), v.pubB, logger, v.later.UnixMilli())
		v.zb.pass(t.Context(), v.pubB, logger, v.later.UnixMilli())
		if v.pubB.count() != 0 {
			t.Fatalf("B published %d settlements before an answer to its own request", v.pubB.count())
		}
		answer(t, v.r.writer, asked(t, v.zb), v.a, v.b)
		v.zb.pass(t.Context(), v.pubB, logger, v.later.UnixMilli())
		settled := onlySettlement(t, settlementsOf(t, v.pubB.all()), "B's settlement of the re-armed record")
		if settled.Generation <= crashed.Generation || settled.Snapshot == crashed.Snapshot || len(settled.CheckRuns) != 2 {
			t.Fatalf("B settled %+v after the re-arm; want the new snapshot, with both runs, past A's generation %d", settled, crashed.Generation)
		}
	})

	// A process that published on its answer and died before its mark (MarkSettled) leaves its
	// claim marked: the process that starts again takes the claim over at its generation, with its
	// one request, and publishes the same settlement -- generation, snapshot and dedupe key -- on
	// that request's stored answer; its mark of the settlement clears the publishing mark.
	t.Run("verify on, a crash after the publish of a marked claim", func(t *testing.T) {
		v := newVerifyOnRow(t, logger)
		crashed := runStuck(t, func(pub Publisher) { v.za.pass(t.Context(), pub, logger, v.now) })
		v.sameIdentity(t, crashed, v.takesOverOnTheStoredAnswer(t, logger, false))
		raw, _, _ := storedRaw(t, v.b, verifyRecordKey)
		if marked, _ := recordRunsStored(t, v.b); !marked.SettledEmitted || marked.Claim != nil || bytes.Contains(raw, []byte(`"publishing"`)) {
			t.Fatalf("the record after the recovery is not marked settled with its publishing mark cleared: %s", raw)
		}
		v.zb.pass(t.Context(), v.pubB, logger, v.later.UnixMilli())
		if v.pubB.count() != 1 {
			t.Fatalf("the recovered record settled again: %d settlements", v.pubB.count())
		}
	})

	// A timed-out publish can already be stored. Release must keep the mark's identity through
	// the next claim, including when a verify-off listener later recovers that claim.
	t.Run("verify on, a marked claim whose publish errors after the stream stored it", func(t *testing.T) {
		for _, verifyOff := range []bool{false, true} {
			t.Run(fmt.Sprintf("verify-off-recovery=%v", verifyOff), func(t *testing.T) {
				v := newVerifyOnRow(t, logger)
				landed := &landedPub{err: errors.New("nats: timeout")}
				v.za.pass(t.Context(), landed, logger, v.now)
				if landed.count() != 1 {
					t.Fatalf("A's publication reached the stream %d times, want once", landed.count())
				}
				claimID := v.claimed.Claim.ID
				if released, _ := recordRunsStored(t, v.a); released.Claim != nil || released.Generation != v.claimed.Generation ||
					!released.markStands(released.Hash()) || released.Ext.Publishing.ClaimID != claimID {
					t.Fatalf("the failed publication left %+v; want the claim released at generation %d with its mark for %s kept",
						released, v.claimed.Generation, claimID)
				}
				v.za.pass(t.Context(), v.pubA, logger, v.now)
				next, _ := recordRunsStored(t, v.a)
				if next.Claim == nil || next.Generation != v.claimed.Generation || next.Claim.ID != claimID || !next.publishingMarked() {
					t.Fatalf("the claim after release is %+v at generation %d (marked %v); want claim %s of generation %d the mark counts for",
						next.Claim, next.Generation, next.publishingMarked(), claimID, v.claimed.Generation)
				}
				if verifyOff {
					v.renewedByVerifyOff(t, logger, landed.last())
					return
				}
				answer(t, v.r.writer, asked(t, v.za), v.a)
				v.za.pass(t.Context(), v.pubA, logger, v.now)
				if v.pubA.count() != 1 {
					t.Fatalf("the answer to the next claim's request published %d settlements, want one", v.pubA.count())
				}
				v.sameIdentity(t, landed.last(), v.pubA.last())
			})
		}
	})

	// A marked claim whose publish errored is released at its generation, its mark kept, and the
	// build before drops the mark with Ext, so it finds that generation with no claim. Its write of
	// a new run moves the snapshot and so the generation (sealRecord), and its loop settles the new
	// snapshot past the generation whose settlement may have left the listener, never at it.
	t.Run("verify on, a write and a claim of main's build after a marked claim's publish errors", func(t *testing.T) {
		v := newVerifyOnRow(t, logger)
		landed := &landedPub{err: errors.New("nats: timeout")}
		v.za.pass(t.Context(), landed, logger, v.now)
		if landed.count() != 1 {
			t.Fatalf("A's publication reached the stream %d times, want once", landed.count())
		}
		main := v.r.mainFold(t)
		if err := main.Record(t.Context(), recordRunsCheck("lint", 2, "completed", "success", "2026-11-22T00:06:00Z")); err != nil {
			t.Fatal(err)
		}
		zm, pubM := testSummarizer(main, 0), &recPub{}
		for range 2 {
			_, revision := recordRunsStored(t, main)
			cachedAt(t, main, verifyRecordKey, revision)
			zm.pass(t.Context(), pubM, logger, v.r.fake.Now().UnixMilli())
		}
		crashed := settlementsOf(t, landed.all())[0]
		settled := onlySettlement(t, settlementsOf(t, pubM.all()), "main's settlement of the record holding its run")
		if settled.Generation <= crashed.Generation || settled.Snapshot == crashed.Snapshot || len(settled.CheckRuns) != 2 {
			t.Fatalf("main settled %+v after A's publish of %+v errored; want the new snapshot, with both runs, past A's generation %d",
				settled, crashed, crashed.Generation)
		}
	})

	// A holder that dies before its mark published nothing, though the answer to its request
	// landed while its claim was live: the process that starts again finds the claim stale and
	// unmarked and takes it over (TakeOverClaim), with its ID, generation and one request,
	// publishing nothing in that pass; the holder resuming with the wait it kept publishes nothing;
	// and the head settles once, at the claim's generation, on the stored answer.
	t.Run("verify on, a crash before the mark with an answered request", func(t *testing.T) {
		v := newVerifyOnRow(t, logger)
		v.takenOverBy(t, logger, v.b, v.zb, v.pubB, v.later, v.old, false)
		v.za.pass(t.Context(), v.pubA, logger, v.later.UnixMilli())
		v.zb.pass(t.Context(), v.pubB, logger, v.later.UnixMilli())
		if want := settlementKey(v.claimed.Generation); v.pubA.count() != 0 || v.pubB.count() != 1 || v.pubB.last().DedupeKey != want {
			t.Fatalf("the stored answer to the claim's request %d published %d settlements from A and %d from B; want one from B, with the dedupe key %s",
				v.old, v.pubA.count(), v.pubB.count(), want)
		}
	})

	// An identified claim taken over after a bare read answer added another App's failure to the
	// live evidence, its verify request answered while the claim was live, publishes no pass: the
	// takeover keeps the claim's generation and request, and the successor's publish restores the
	// record from the live evidence (bridgeBeforePublish), which re-arms it to g+1 under the held
	// claim and refuses the claim; the next pass reclaims it at g+2, and the settlement on the
	// answer to the next claim's own request is the name failed at g+2.
	t.Run("verify on, an identified claim taken over after a bare answer adds a failure", func(t *testing.T) {
		s := newSharedNameSchedule(t)
		a := s.r.verifyingStore(t)
		za := testSummarizer(a, 0)
		observeEvidence(t, s.r.store, s.passed)
		if published := s.passOf(t, a); len(published) != 0 {
			t.Fatalf("A's pass published %+v before an answer", published)
		}
		claimed := s.record(t, "A's claimed record")
		if claimed.Claim == nil || !claimed.Claim.Verify || claimed.Claim.ID == "" {
			t.Fatalf("A's pass left the claim %+v, want an identified verify claim", claimed.Claim)
		}
		g := claimed.Generation
		oldRequest := requestOf(t, za, s.key)
		b := s.r.verifyingStore(t)
		zb := testSummarizer(b, 0)
		s.verifyAnswer(t, oldRequest, a, b)
		s.bareAnswer(t, s.failed, s.passed)
		later := time.UnixMilli(claimed.Claim.ClaimedAt).Add(verifyClaimWindow + time.Minute)
		s.r.fake.Set(later)
		if published := s.passOf(t, b); len(published) != 0 {
			t.Fatalf("B's takeover pass published %+v", published)
		}
		taken := s.record(t, "the record B took over")
		if taken.Generation != g || taken.Claim == nil || taken.Claim.ID != claimed.Claim.ID || taken.Claim.ClaimedAt != later.UnixMilli() ||
			requestOf(t, zb, s.key) != oldRequest {
			t.Fatalf("B's pass left generation %d and claim %+v; want claim %s taken over at generation %d, waiting on the answered request %d",
				taken.Generation, taken.Claim, claimed.Claim.ID, g, oldRequest)
		}
		s.noPass(t, s.passOf(t, b), "the taken-over claim's publish on the stored answer after the bare answer")
		if s.pub.count() != 0 {
			t.Fatalf("the taken-over claim published %d settlements on the stored answer, want none", s.pub.count())
		}
		s.staleClaim(t, taken, g+1)
		s.reclaimedAt(t, s.passOf(t, b), g+2)
		if published := s.passOf(t, b); len(published) != 0 {
			t.Fatalf("the claim at the new generation published %+v before its own answer", published)
		}
		again := s.record(t, "the claim at the new generation")
		if again.Claim == nil || again.Claim.Generation != g+2 || !again.Claim.Verify || again.Claim.ID == claimed.Claim.ID {
			t.Fatalf("the pass after the reclaim left the claim %+v, want a verify claim of generation %d with a fresh ID", again.Claim, g+2)
		}
		request := requestOf(t, zb, s.key)
		if request <= oldRequest {
			t.Fatalf("the reclaim reused verify request %d, want one newer than %d", request, oldRequest)
		}
		s.verifyAnswer(t, request, b)
		s.failedAt(t, s.passOf(t, b), g+2, s.passed.CheckRunID)
	})

	t.Run("a rerun on one SHA", func(t *testing.T) {
		r := newBridgeRig(t)
		o := sharedRun(t, sharedAppA, 100, "failure")
		observeEvidence(t, r.store, o)
		key := Key(o.Owner, o.Repo, o.Number, o.SHA)
		pub := &recPub{}
		first := onlySettlement(t, r.settleNow(t, pub, logger, key), "the first run")
		observeEvidence(t, r.store, sharedRun(t, sharedAppA, 200, "success"))
		rerun := onlySettlement(t, r.settleNow(t, pub, logger, key), "the rerun")
		st := getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA)
		if runOf(t, rerun, o.CheckName).ID != 200 || rerun.Generation <= first.Generation || !slices.Equal(rerun.Passed.Checks, []string{o.CheckName}) ||
			st.Ext == nil || len(st.Ext.OtherRuns) != 0 {
			t.Fatalf("the rerun settled %+v after %+v, with other runs %+v", rerun, first, st.Ext)
		}
	})

	t.Run("one SHA on two pull requests", func(t *testing.T) {
		r := newBridgeRig(t)
		o := sharedRun(t, sharedAppA, 100, "success")
		observeEvidence(t, r.store, o)
		second := o
		second.Number = "3"
		observeEvidence(t, r.store, second)
		pub := &recPub{}
		settlements := r.settleNow(t, pub, logger, Key(o.Owner, o.Repo, "2", o.SHA), Key(o.Owner, o.Repo, "3", o.SHA))
		if len(settlements) != 2 {
			t.Fatalf("%d settlements of one SHA on two pull requests, want one each", len(settlements))
		}
		envelopes := pub.all()
		slices.SortFunc(settlements, func(a, b Summary) int { return strings.Compare(a.Number, b.Number) })
		if settlements[0].Number != "2" || settlements[1].Number != "3" || !slices.Equal(settlements[0].CheckRuns, settlements[1].CheckRuns) ||
			settlements[0].Snapshot != settlements[1].Snapshot || envelopes[0].DedupeKey == envelopes[1].DedupeKey {
			t.Fatalf("the two pull requests' settlements %+v, keys %s and %s, are not one SHA's under two identities", settlements, envelopes[0].DedupeKey, envelopes[1].DedupeKey)
		}
	})

	t.Run("a rollback with unsettled observations", func(t *testing.T) {
		r := newBridgeRig(t)
		o := sharedRun(t, sharedAppA, 100, "success")
		lint := sharedRun(t, sharedAppB, 200, "failure")
		lint.CheckName = "lint"
		main := r.mainFold(t)
		for _, run := range []contracts.CIObservation{o, lint} {
			if err := main.Record(t.Context(), run); err != nil {
				t.Fatal(err)
			}
			_, wire, _ := storedRaw(t, r.store, Key(o.Owner, o.Repo, o.Number, o.SHA))
			if wire["ext"] != nil || string(wire["schema"]) != "1" {
				t.Fatalf("main's write did not store schema 1 with no ext: %v", wire)
			}
		}
		key := Key(o.Owner, o.Repo, o.Number, o.SHA)
		written := getState(t, r.store, o.Owner, o.Repo, o.Number, o.SHA)
		pub := &recPub{}
		if settlements := r.settleNow(t, pub, logger, key); len(settlements) != 0 {
			t.Fatalf("this build settled main's record before it bridged it: %+v", settlements)
		}
		if settlements := r.settleNow(t, pub, logger, key); len(settlements) != 0 {
			t.Fatalf("Option X's guarded rollback record settled before a read: %+v", settlements)
		}
		value := evidenceOf(t, r.store, o)
		liveGuard(t, value, o)
		liveGuard(t, value, lint)
		assertEvidenceAsk(t, r.store, o, true)
		if _, _, err := r.writer.RecordAnswer(t.Context(), ReadAnswerOf(evidenceHeadOf(o),
			cievidence.ReadPoint{Boundary: value.Seq, ReadAt: evidenceReadTime()}, []contracts.CIObservation{o, lint}, nil)); err != nil {
			t.Fatal(err)
		}
		if _, err := r.writer.RecordRuns(t.Context(), []contracts.CIObservation{o, lint}); err != nil {
			t.Fatal(err)
		}
		settled := onlySettlement(t, r.settleNow(t, pub, logger, key), "the bridged record")
		if runOf(t, settled, o.CheckName).ID != 100 || runOf(t, settled, "lint").ID != 200 || !slices.Equal(settled.Failed.Checks, []string{"lint"}) ||
			settled.Generation < written.Generation {
			t.Fatalf("the settlement after the rollback %+v lacks main's runs or goes back from main's generation %d", settled, written.Generation)
		}
	})

	t.Run("a write of main's build", func(t *testing.T) {
		r := newBridgeRig(t)
		o := sharedRun(t, sharedAppA, 100, "success")
		observeEvidence(t, r.store, o)
		key := Key(o.Owner, o.Repo, o.Number, o.SHA)
		pub := &recPub{}
		first := onlySettlement(t, r.settleNow(t, pub, logger, key), "this build's record")
		if err := r.mainFold(t).Record(t.Context(), sharedRun(t, sharedAppB, 200, "failure")); err != nil {
			t.Fatal(err)
		}
		var after []Summary
		for range 2 {
			after = append(after, r.settleNow(t, pub, logger, key)...)
		}
		settled := onlySettlement(t, after, "the record main wrote")
		if run := runOf(t, settled, o.CheckName); run.ID != 200 || settled.Generation <= first.Generation || !slices.Equal(settled.Failed.Checks, []string{o.CheckName}) {
			t.Fatalf("the settlement after main's write %+v is not its run 200, failed, at a later generation than %d", settled, first.Generation)
		}
	})

	t.Run("a claim of main's build", func(t *testing.T) {
		r := newBridgeRig(t)
		key := mainBuildHead.key()
		raw := mainBuildFile(t, "settled-with-claim.json")
		putRaw(t, r.store, key, raw)
		r.fake.Advance(5 * time.Second)
		pub := &recPub{}
		runSummaryTick(r.store, pub, 5*time.Second, logger)
		if stored, _, _ := storedRaw(t, r.store, key); pub.count() != 0 || !bytes.Equal(stored, raw) {
			t.Fatalf("this build published %d settlements of main's claim, or wrote its record", pub.count())
		}
	})

	t.Run("a write of this build over a settlement main published whose groups differ", func(t *testing.T) {
		r := newBridgeRig(t)
		runs := []contracts.CIObservation{sharedRun(t, sharedAppA, 100, "failure"), sharedRun(t, sharedAppB, 200, "success")}
		for _, run := range runs {
			observeEvidence(t, r.store, run)
		}
		o := runs[0]
		key := Key(o.Owner, o.Repo, o.Number, o.SHA)
		published := settleAsTheBuildBefore(t, r.store, key)
		if _, err := r.writer.RecordRuns(t.Context(), runs); err != nil {
			t.Fatal(err)
		}
		settled := onlySettlement(t, r.settleNow(t, &recPub{}, logger, key), "the record main settled")
		if settled.Generation != published.Generation+1 || runOf(t, settled, o.CheckName).ID != 200 || !slices.Equal(settled.Failed.Checks, []string{o.CheckName}) {
			t.Fatalf("the settlement over main's %+v is %+v, want the same ids at the next generation, failed", published, settled)
		}
	})
}

// Where two Apps' runs share a name, the record's entry of the name is the whole run of highest
// check-run id, whichever arrives first: App B's pass at 200 over App A's failure at 100, with App
// B's App id, link, status, conclusion and time; App A's newest run stands beside it in Ext's
// OtherRuns. The settlement's check_runs names that run, its id and its word.
func TestASharedNameProjectsItsRunOfHighestIDWhole(t *testing.T) {
	for _, lowerFirst := range []bool{true, false} {
		t.Run("the lower id first "+strconv.FormatBool(lowerFirst), func(t *testing.T) {
			r := newBridgeRig(t)
			low, high := sharedRun(t, sharedAppA, 100, "failure"), sharedRun(t, sharedAppB, 200, "success")
			runs := []contracts.CIObservation{low, high}
			if !lowerFirst {
				runs = []contracts.CIObservation{high, low}
			}
			for _, run := range runs {
				observeEvidence(t, r.store, run)
			}
			st := getState(t, r.store, low.Owner, low.Repo, low.Number, low.SHA)
			want := Check{Name: high.CheckName, CheckRunID: 200, AppID: sharedAppB[0], URL: high.URL, Status: "completed", Conclusion: "success", ObservedAt: high.CompletedAt}
			if st.Checks[high.CheckName] != want {
				t.Fatalf("the record's entry is %+v, want App B's run 200 whole: %+v", st.Checks[high.CheckName], want)
			}
			if st.Ext == nil || len(st.Ext.OtherRuns) != 1 || st.Ext.OtherRuns[0].CheckRunID != 100 || st.Ext.OtherRuns[0].AppID != sharedAppA[0] {
				t.Fatalf("the record keeps %+v beside the entry, want App A's run 100", st.Ext)
			}
			settled := onlySettlement(t, r.settleNow(t, &recPub{}, logging.New("test"), Key(low.Owner, low.Repo, low.Number, low.SHA)), "the shared name")
			if run := runOf(t, settled, high.CheckName); run != (CheckRunRef{Name: high.CheckName, ID: 200, Conclusion: "success"}) || len(settled.CheckRuns) != 1 {
				t.Fatalf("the settlement names %+v, want App B's run 200 alone", settled.CheckRuns)
			}
		})
	}
}

// The shared-name sequence: App A fails at id 100, App B passes at 200, App A passes at 300 and App
// B fails at 400. Each settlement names the name's run of highest id so far, so its id never goes
// down, while the App whose failure puts the name in failed changes: App A's own run at 100, App A's
// failure below App B's pass at 200, none at 300, and App B's at 400.
func TestASharedNamesIDNeverGoesDownWhenTheFailingAppChanges(t *testing.T) {
	r := newBridgeRig(t)
	pub := &recPub{}
	var lastID, lastGeneration uint64
	for i, step := range []struct {
		app        [2]string
		id         uint64
		conclusion string
		failed     bool
	}{
		{sharedAppA, 100, "failure", true},
		{sharedAppB, 200, "success", true},
		{sharedAppA, 300, "success", false},
		{sharedAppB, 400, "failure", true},
	} {
		o := sharedRun(t, step.app, step.id, step.conclusion)
		observeEvidence(t, r.store, o)
		settled := onlySettlement(t, r.settleNow(t, pub, logging.New("test"), Key(o.Owner, o.Repo, o.Number, o.SHA)), fmt.Sprintf("step %d", i))
		run := runOf(t, settled, o.CheckName)
		if run.ID != step.id || run.ID < lastID || i > 0 && settled.Generation <= lastGeneration {
			t.Fatalf("step %d settled %+v at generation %d after id %d at %d", i, run, settled.Generation, lastID, lastGeneration)
		}
		if failed := slices.Contains(settled.Failed.Checks, o.CheckName); failed != step.failed {
			t.Fatalf("step %d: the name is failed %t, want %t: %+v", i, failed, step.failed, settled)
		}
		lastID, lastGeneration = run.ID, settled.Generation
	}
}
