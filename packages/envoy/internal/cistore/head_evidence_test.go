//go:build testhooks

package cistore

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

func TestHeadEvidenceDoesNotCountRefusedSuiteAsChanged(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, standingFake())))
	h := statusHead
	suite := h.suite("100", "completed", strings.Repeat("x", maxRecordBytes), "2026-12-01T00:05:00Z")
	changed, err := writer.RecordHeadEvidence(t.Context(), evidenceHead(h), []contracts.CIObservation{suite}, nil)
	if err != nil {
		t.Fatalf("recording an oversized suite returned %v, want an overflow marker", err)
	}
	st := getRecord(t, s, h.key()).state
	if !st.Overflowed || len(st.Suites) != 0 {
		t.Fatalf("stored overflowed %t with %d suites, want only the overflow marker", st.Overflowed, len(st.Suites))
	}
	if changed {
		t.Fatal("recording only an overflow marker reported that suite evidence changed")
	}
}

func TestHeadEvidenceBatchRefusedStatusLeavesSuiteAndExistingStatuses(t *testing.T) {
	t.Parallel()
	for _, held := range []bool{false, true} {
		name := "new record"
		if held {
			name = "record holding statuses"
		}
		t.Run(name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s := openStore(t, conn)
			writer := dispatchWriter(t, conn)
			h := statusHead
			var before State
			if held {
				putRecord(t, s, h, func(st *State) {
					st.Checks = nil
					st.Suites = nil
					st.Statuses = map[string]Status{"ci/held": {Context: "ci/held", State: "success"}}
				})
				before = getState(t, s, h.owner, h.repo, h.number, h.sha)
			}
			tooBig := h.status("ci/large", "failure", "2026-12-01T00:05:00Z")
			tooBig.Description = strings.Repeat("x", maxRecordBytes)
			changed, err := writer.RecordHeadEvidence(t.Context(), evidenceHead(h),
				[]contracts.CIObservation{h.suite("100", "completed", "success", "2026-12-01T00:05:00Z")},
				[]contracts.StatusObservation{tooBig})
			if !changed || err != nil {
				t.Fatalf("oversized status group = changed %v, %v; want the fitting suite stored", changed, err)
			}
			st := getRecord(t, s, h.key()).state
			if st.Overflowed || len(st.Suites) != 1 || st.Suites["100"].Conclusion != "success" {
				t.Fatalf("stored overflow=%t, suites %v; want a record with just the fitting suite", st.Overflowed, st.Suites)
			}
			wantStatuses := 0
			if held {
				wantStatuses = 1
				if st.Statuses["ci/held"].State != "success" {
					t.Fatal("the oversized status displaced the held status")
				}
				requireNewGeneration(t, before, st)
			}
			if len(st.Statuses) != wantStatuses {
				t.Fatalf("stored %d statuses; want %d", len(st.Statuses), wantStatuses)
			}
		})
	}
}

func TestHeadEvidenceBatchKeepsEachItemsReadMarkAndRepository(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	fake := standingFake()
	writer.store.clock = stampsOn(t, fake)
	h := statusHead
	const before = int64(1234)
	putRecord(t, s, h, func(st *State) {
		st.Webhook, st.WebhookAt, st.LastEventAt = true, 0, before
		st.RepositoryID, st.RepositoryNodeID = "held", "held-node"
		st.Suites = map[string]Suite{"100": {ID: "100", AppID: "15368", Status: "completed", Conclusion: "success", ObservedAt: "2026-12-01T00:05:00Z"}}
	})
	stale := h.suite("100", "completed", "failure", "2026-12-01T00:04:00Z")
	stale.Repository = contracts.RepositoryIDs{ID: "stale", NodeID: "stale-node"}
	fresh := h.suite("101", "completed", "success", "2026-12-01T00:06:00Z")
	fresh.Repository = contracts.RepositoryIDs{ID: "fresh"}
	changed, err := writer.RecordHeadEvidence(t.Context(), evidenceHead(h), []contracts.CIObservation{stale, fresh},
		[]contracts.StatusObservation{h.status("ci/build", "success", "2026-12-01T00:06:00Z")})
	if !changed || err != nil {
		t.Fatalf("group = changed %v, %v", changed, err)
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if !st.Webhook || st.WebhookAt != before || st.LastEventAt != fake.Now().UnixMilli() || st.RepositoryID != "fresh" || st.RepositoryNodeID != "held-node" || st.Suites["100"].Conclusion != "success" {
		t.Fatalf("group changed an item's marks or identity incorrectly: webhook %v at %d, last event %d, repository %s/%s, suites %+v", st.Webhook, st.WebhookAt, st.LastEventAt, st.RepositoryID, st.RepositoryNodeID, st.Suites)
	}
}

func TestHeadEvidenceBatchRetryDoesNotKeepEarlierChangedResult(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	fake, steps, start := onBackoffFake(writer.store)
	h := statusHead
	putRecord(t, s, h, func(st *State) {
		st.Suites = map[string]Suite{"100": {ID: "100", AppID: "15368", Status: "in_progress", ObservedAt: "2026-12-01T00:04:00Z"}}
	})
	attempts := 0
	var webhookRevision uint64
	writer.store.testHooks.casHook = func(string) {
		attempts++
		if attempts == 1 {
			if _, err := s.RecordSuite(t.Context(), h.suite("100", "in_progress", "", "2026-12-01T00:06:00Z")); err != nil {
				t.Error(err)
			}
			webhookRevision = getRecord(t, s, h.key()).revision
		}
	}
	var changed bool
	var err error
	drive(t, fake, steps, start, func() {
		changed, err = writer.RecordHeadEvidence(t.Context(), evidenceHead(h),
			[]contracts.CIObservation{h.suite("100", "completed", "success", "2026-12-01T00:05:00Z")}, nil)
	})
	if changed || err != nil || attempts != 1 {
		t.Fatalf("retried stale group = changed %v, %v, %d write attempts; want no change and only the conflicted attempt", changed, err, attempts)
	}
	stored := getRecord(t, s, h.key())
	if stored.revision != webhookRevision || stored.state.Suites["100"].Status != "in_progress" {
		t.Fatal("retried read rewrote evidence that the intervening webhook replaced")
	}
}

func TestHeadEvidenceBatchInvalidStatusLeavesFittingPeers(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	h := statusHead
	changed, err := writer.RecordHeadEvidence(t.Context(), evidenceHead(h),
		[]contracts.CIObservation{h.suite("100", "completed", "success", "2026-12-01T00:05:00Z")},
		[]contracts.StatusObservation{h.status("", "success", ""), h.status("ci/pending", "pending", ""), h.status("ci/valid", "failure", "2026-12-01T00:05:00Z")})
	if !changed || err == nil || errors.Is(err, bus.ErrTooLarge) {
		t.Fatalf("partly invalid group = changed %v, %v; want valid changes beside invalid-item refusal", changed, err)
	}
	st := getState(t, s, h.owner, h.repo, h.number, h.sha)
	if len(st.Suites) != 1 || len(st.Statuses) != 1 || st.Statuses["ci/valid"].State != "failure" {
		t.Fatalf("invalid items displaced fitting peers: suites %+v, statuses %+v", st.Suites, st.Statuses)
	}
}

func TestHeadEvidenceBatchEmptyGroupDoesNotReadStorage(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	openStore(t, conn)
	writer := dispatchWriter(t, conn)
	reads := 0
	writer.store.kv = func() bus.KeyValue {
		reads++
		return bus.KeyValue{}
	}
	if changed, err := writer.RecordHeadEvidence(t.Context(), evidenceHead(statusHead), nil, nil); changed || err != nil || reads != 0 {
		t.Fatalf("empty group = changed %v, %v, %d storage calls; want none", changed, err, reads)
	}
}

func TestHeadEvidenceBatchCombinedSizeKeepsExistingAndFirstStatus(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	h := statusHead
	putRecord(t, s, h, func(st *State) {
		st.Checks = nil
		st.Suites = nil
		st.Statuses = map[string]Status{"ci/held": {Context: "ci/held", State: "success", Description: strings.Repeat("x", maxRecordBytes-3000)}}
		st.LastEventAt = time.Now().UnixMilli()
	})
	before := getRecord(t, s, h.key())
	statuses := []contracts.StatusObservation{h.status("ci/one", "success", "2026-12-01T00:05:00Z"), h.status("ci/two", "success", "2026-12-01T00:05:00Z")}
	for i := range statuses {
		statuses[i].Description = strings.Repeat("x", 1800)
	}
	for _, status := range statuses {
		candidate := before.state
		candidate.Statuses = map[string]Status{}
		for name, held := range before.state.Statuses {
			candidate.Statuses[name] = held
		}
		candidate.Statuses[status.Context] = Status{Context: status.Context, State: status.State, Description: status.Description, CreatedAt: status.CreatedAt}
		data, err := json.Marshal(candidate)
		if err != nil || len(data) >= maxRecordBytes {
			t.Fatalf("fixture's individual status does not fit: %d bytes, %v", len(data), err)
		}
	}
	if changed, err := writer.RecordHeadEvidence(t.Context(), evidenceHead(h), nil, statuses); !changed || err != nil {
		t.Fatalf("combined statuses = changed %v, %v; want the first status stored", changed, err)
	}
	after := getRecord(t, s, h.key())
	if after.state.Overflowed || len(after.state.Statuses) != 2 || after.state.Statuses["ci/one"].State != "success" ||
		after.state.Statuses["ci/held"] != before.state.Statuses["ci/held"] {
		t.Fatalf("combined statuses left overflow=%t and %d statuses; want the held and first statuses", after.state.Overflowed, len(after.state.Statuses))
	}
}

func TestHeadEvidenceBatchWritesFittingPrefixBeforeItsDeadline(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		overflowed bool
	}{
		{name: "resume without a suite refusal"},
		{name: "finish with a suite refusal", overflowed: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			listener := openStore(t, conn)
			writer := dispatchWriter(t, conn)
			s := writer.store
			fake := clocktest.New(time.Now())
			s.clock = stampsOn(t, fake)
			h := statusHead
			putRecord(t, listener, h, func(st *State) {
				st.Suites = nil
				st.Statuses = nil
			})

			tooLarge := strings.Repeat("x", maxRecordBytes)
			first := &pendingMutation{status: "ci/oversized", mutate: func(st *State) bool {
				observation := h.status("ci/oversized", "failure", "")
				observation.Description = tooLarge
				return s.applyStatus(st, observation)
			}}
			if test.overflowed {
				first = &pendingMutation{suite: "100", mutate: func(st *State) bool {
					changed, _ := s.applySuite(st, h.suite("100", "completed", tooLarge, ""))
					return changed
				}}
			}
			prefixCalls := 0
			b := batch{fitHeadEvidence: true, changed: make([]bool, 3), pending: []*pendingMutation{
				first,
				{status: "ci/prefix", mutate: func(st *State) bool {
					changed := s.applyStatus(st, h.status("ci/prefix", "success", ""))
					prefixCalls++
					if prefixCalls == 2 {
						fake.Advance(RecordWait/2 + time.Nanosecond)
					}
					return changed
				}},
				{status: "ci/remainder", mutate: func(st *State) bool {
					return s.applyStatus(st, h.status("ci/remainder", "success", ""))
				}},
			}}
			ctx, cancel := context.WithDeadline(t.Context(), fake.Now().Add(RecordWait))
			defer cancel()
			err := s.write(ctx, State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, RunsWhole: true}, &b)
			if test.overflowed && err != nil || !test.overflowed && !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("write returned %v, want completion only when the head overflowed", err)
			}
			st := getRecord(t, listener, h.key()).state
			if st.Overflowed != test.overflowed || len(st.Suites) != 0 || len(st.Statuses) != 1 ||
				st.Statuses["ci/prefix"].State != "success" {
				t.Errorf("stored overflow=%t, %d suites and statuses %v, want the fitting prefix only and overflow=%t",
					st.Overflowed, len(st.Suites), st.Statuses, test.overflowed)
			}
		})
	}

	t.Run("keep fitting status after a slow read", func(t *testing.T) {
		conn, cleanup := connectNATS(t)
		defer cleanup()
		listener := openStore(t, conn)
		h := statusHead
		putRecord(t, listener, h, func(st *State) {
			st.Suites = nil
			st.Statuses = nil
		})
		fake := clocktest.New(time.Now())
		wrap := WithWriterBucketWrap(func(kv bus.KeyValue) bus.KeyValue {
			legacy := &interleavingKV{KeyValue: kv.Legacy(), afterGet: func(key string) {
				if key == h.key() {
					fake.Advance(recordBudget + time.Nanosecond)
				}
			}}
			return bus.NewKeyValue(legacy, kv.WatchHandle(), kv.Streams())
		})
		writer := dispatchWriter(t, conn, WithWriterClock(fake), wrap)
		suites := []contracts.CIObservation{h.suite("100", "completed", strings.Repeat("x", maxRecordBytes), "")}
		statuses := []contracts.StatusObservation{h.status("ci/fits", "success", "")}

		ctx, cancel := context.WithDeadline(t.Context(), fake.Now().Add(RecordWait))
		defer cancel()
		changed, err := writer.RecordHeadEvidence(ctx, evidenceHead(h), suites, statuses)
		if !changed || err != nil {
			t.Errorf("record after slow read = changed %t, %v, want the fitting status stored", changed, err)
		}
		st := getRecord(t, listener, h.key()).state
		if !st.Overflowed || len(st.Suites) != 0 || len(st.Statuses) != 1 || st.Statuses["ci/fits"].State != "success" {
			t.Errorf("stored overflow=%t, %d suites and %d statuses, want the overflow marker and fitting status",
				st.Overflowed, len(st.Suites), len(st.Statuses))
		}
	})
}

func TestASettledHeadKeepsItsSettlementBesideASuiteTooLargeUnlessTheBatchChangesItsReport(t *testing.T) {
	t.Parallel()
	const at, later = "2026-11-22T01:00:00Z", "2026-11-22T01:05:00Z"
	h := statusHead
	relisted := h.suite("100", "completed", "success", at)
	relisted.SuiteListsNoPullRequest = true
	for _, tc := range []struct {
		name   string
		fits   contracts.CIObservation
		stands bool
	}{
		{"a suite that the listing shows without a pull request", relisted, true},
		{"a suite that the record does not hold", h.suite("101", "completed", "success", later), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s := openStore(t, conn)
			fake := standingFake()
			writer := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
			before := settledRecord(t, s, h, fake)
			changed, err := writer.RecordHeadEvidence(t.Context(), evidenceHead(h),
				[]contracts.CIObservation{tc.fits, h.suite("200", "completed", strings.Repeat("x", maxRecordBytes), later)}, nil)
			if !changed || err != nil {
				t.Fatalf("the batch = changed %v, %v; want the fitting suite stored", changed, err)
			}
			st := getState(t, s, h.owner, h.repo, h.number, h.sha)
			if _, held := st.Suites["200"]; held || !st.Overflowed || st.Suites[tc.fits.SuiteID].NoPullRequest != tc.fits.SuiteListsNoPullRequest {
				t.Fatalf("stored suites %+v with overflow=%t, want the fitting suite and the mark of the one too large", st.Suites, st.Overflowed)
			}
			hash, generation := "", before.Generation+1
			if tc.stands {
				hash, generation = before.SettledHash, before.Generation
			}
			if before.SettledHash == "" || st.SettledHash != hash || st.Generation != generation || st.SettledEmitted != tc.stands {
				t.Errorf("the head settled at %q in generation %d is settled: %t at %q in generation %d; want %t at %q in generation %d",
					before.SettledHash, before.Generation, st.SettledEmitted, st.SettledHash, st.Generation, tc.stands, hash, generation)
			}
		})
	}
}

func TestWhatFitsBesideAStatusTooLargeIsReportedOnce(t *testing.T) {
	t.Parallel()
	const at, later = "2026-11-19T15:36:00Z", "2026-11-19T15:45:00Z"
	h := statusHead
	tooLarge := h.status("ci/large", "success", later)
	tooLarge.Description = strings.Repeat("x", maxRecordBytes)
	for _, tc := range []struct {
		name     string
		count    int
		before   int
		suites   []contracts.CIObservation
		statuses []contracts.StatusObservation
	}{
		{name: "a new result of a settled head", count: 1, before: 1, statuses: []contracts.StatusObservation{tooLarge, h.status("ci/build", "failure", later)}},
		{name: "the run count that a head waits for", suites: []contracts.CIObservation{completedSuite(h, "501", 1, at)}, statuses: []contracts.StatusObservation{tooLarge}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newMissedRig(t)
			ctx, cancel := context.WithTimeout(t.Context(), time.Hour)
			defer cancel()
			read := func() {
				t.Helper()
				if _, err := (&Writer{store: r.store}).RecordHeadEvidence(ctx, evidenceHead(h), tc.suites, tc.statuses); err != nil {
					t.Fatal(err)
				}
				awaitRowAtStored(t, r.store, h)
				runSummaryTick(r.store, r.pub, heldDebounce, r.logger)
			}
			r.attempt(h, "501", 1, "2026-11-19T15:29:00Z")
			r.record(actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"), completedSuite(h, "501", tc.count, at))
			if got := r.settle(h); got != tc.before {
				t.Fatalf("the head published %d settlements before the read, want %d", got, tc.before)
			}
			read()
			if got := r.pub.count(); got != tc.before {
				t.Fatalf("the head published %d settlements before the quiet time after the read ended, want %d", got, tc.before)
			}
			for range 2 {
				if got := r.settle(h); got != tc.before+1 {
					t.Fatalf("after the read the head published %d settlements in all, want %d", got, tc.before+1)
				}
				read()
			}
			st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
			if _, held := st.Statuses["ci/large"]; held || st.Overflowed || len(r.settled().Statuses) != len(tc.statuses)-1 || st.Suites["501"].LatestRuns != 1 {
				t.Fatalf("the record holds suites %+v, %d statuses and overflow=%t, want what fits without the status past the bound", st.Suites, len(st.Statuses), st.Overflowed)
			}
		})
	}
}
