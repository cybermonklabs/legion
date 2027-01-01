//go:build testhooks

package cistore

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logging"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

func waitRecordFieldsRevision(t *testing.T, s *Store, revision uint64) {
	t.Helper()
	testwait.Until(t, "the cache to hold the record fields' revision", func() (cachedRecord, bool) {
		row, ok := s.cached(verifyRecordKey)
		return row, ok && row.Revision >= revision
	})
}

func TestAFieldPreservingWriterSettlesEachVerifiedClaimOnOneAnswer(t *testing.T) {
	t.Parallel()
	for _, scenario := range []string{
		"unchanged runs settle on one answer",
		"a status returning to success needs one more answer",
	} {
		t.Run(scenario, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := verifyFake()
			s := openVerifyingStore(t, conn, fake)
			requests := &recordFieldsRequests{KeyValue: s.watcher.KV().Legacy()}
			useKV(t, s, requests)
			writer := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
			afterWriter := func() {
				t.Helper()
				_, revision := recordRunsStored(t, s)
				waitRecordFieldsRevision(t, s, revision)
			}
			runs := []contracts.CIObservation{
				recordRunsCheck("build", 1, "completed", "success", "2026-11-22T00:05:00Z"),
				recordRunsCheck("test", 2, "completed", "success", "2026-11-22T00:05:00Z"),
			}
			for i := range runs {
				runs[i].AppID = "15368"
				if _, err := s.Record(t.Context(), runs[i]); err != nil {
					t.Fatalf("record %s: %v", runs[i].CheckName, err)
				}
			}
			waitCacheChecks(t, s, recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, 2)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			var statusAt string
			if scenario == "a status returning to success needs one more answer" {
				statusAt = "2026-11-22T00:05:00Z"
				if changed, err := writer.RecordHeadEvidence(t.Context(), verifyHead, nil, []contracts.StatusObservation{h.status("ci/x", "success", statusAt)}); err != nil || !changed {
					t.Fatalf("record the initial success: changed %v, %v", changed, err)
				}
				afterWriter()
			}
			z, pub := testSummarizer(s, 0), &recPub{}
			pass := func() {
				z.pass(t.Context(), pub, logging.New("test"), fake.Now().UnixMilli())
			}
			captureRequest := func() (State, contracts.CIVerifyRequest) {
				t.Helper()
				request := asked(t, z)
				claimed, _ := recordRunsStored(t, s)
				if claimed.Claim == nil || claimed.Claim.ID == "" || !claimed.Claim.Verify ||
					claimed.Claim.Generation != claimed.Generation || claimed.Claim.Hash != claimed.Hash() ||
					claimed.Claim.ClaimedAt != fake.Now().UnixMilli() {
					t.Fatalf("the current listener left no identified verified claim of its snapshot: %+v", claimed)
				}
				wait, held := waiting(z)
				if !held || wait.claimID != claimed.Claim.ID || wait.generation != claimed.Generation ||
					wait.hash != claimed.Claim.Hash || wait.claimedAt != claimed.Claim.ClaimedAt {
					t.Fatalf("the wait %+v does not name the current claim %+v", wait, claimed.Claim)
				}
				entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), verifyKeyPrefix+"."+verifyRecordKey)
				if err != nil {
					t.Fatalf("read the claim's request: %v", err)
				}
				var wire verifyRequest
				if err := json.Unmarshal(entry.Value(), &wire); err != nil {
					t.Fatalf("decode the claim's request: %v", err)
				}
				if entry.Revision() != request || wire.Kind != verifyKeyPrefix || wire.ClaimID != claimed.Claim.ID ||
					wire.Generation != claimed.Generation || wire.Owner != h.owner || wire.Repo != h.repo || wire.Number != h.number || wire.SHA != h.sha {
					t.Fatalf("request at %d names %+v, want claim %+v of %s", entry.Revision(), wire, claimed.Claim, verifyRecordKey)
				}
				listed := testwait.Until(t, "Dispatch to list the current claim's request", func() ([]contracts.CIVerifyRequest, bool) {
					listed, err := writer.VerifyRequests(t.Context())
					if err != nil {
						t.Fatalf("list the claim's request: %v", err)
					}
					return listed, len(listed) == 1 && listed[0].Revision == request
				})
				if listed[0].Head != verifyHead || listed[0].Episode != claimed.Generation || listed[0].Stream != streamOf(t, writer) {
					t.Fatalf("Dispatch listed the wrong head, episode or stream: %+v", listed[0])
				}
				return claimed, listed[0]
			}
			finish := func(claimed State, request contracts.CIVerifyRequest, settlements int, asks int64) State {
				t.Helper()
				if changed, err := writer.RecordRuns(t.Context(), runs); err != nil || changed {
					t.Fatalf("Dispatch reads the unchanged runs: changed %v, %v", changed, err)
				}
				if changed, err := writer.MarkVerified(t.Context(), request.Head, request.Revision, request.Stream); err != nil || !changed {
					t.Fatalf("answer the captured request: changed %v, %v", changed, err)
				}
				if err := writer.DoneVerifying(t.Context(), request); err != nil {
					t.Fatalf("finish the captured request: %v", err)
				}
				afterWriter()
				answered, revision := recordRunsStored(t, s)
				if answered.VerifiedRev != request.Revision || answered.VerifiedStream != request.Stream || answered.VerifiedRev >= revision ||
					answered.Generation != claimed.Generation || !reflect.DeepEqual(answered.Claim, claimed.Claim) {
					t.Fatalf("the answer lost its request's provenance or moved the claim: %+v", answered)
				}
				pass()
				pass()
				if pub.count() != settlements || requests.puts.Load() != asks {
					t.Fatalf("one answer: settlements %d, requests %d; want %d, %d", pub.count(), requests.puts.Load(), settlements, asks)
				}
				if wait, held := waiting(z); held {
					t.Fatalf("a settled head still waits: %+v", wait)
				}
				if revision, held := heldRequest(t, s); held {
					t.Fatalf("a settled head still holds a request at %d", revision)
				}
				st, _ := recordRunsStored(t, s)
				if !st.SettledEmitted || st.Claim != nil || st.EmittedCount != uint64(settlements) || st.Generation != claimed.Generation ||
					st.SettledHash != claimed.Claim.Hash || st.SettledHash != st.Hash() ||
					st.VerifiedRev != request.Revision || st.VerifiedStream != request.Stream {
					t.Fatalf("the verified claim was not marked exactly once at its snapshot: %+v", st)
				}
				env := pub.last()
				if err := env.Validate(); err != nil {
					t.Fatalf("invalid settlement envelope: %v", err)
				}
				if env.Topic != "notifications.github.example-org.example-repo.pr.42.checks" {
					t.Fatalf("settlement topic %q, want the head's checks topic", env.Topic)
				}
				sum, _ := lastSettlement(t, pub)
				if sum.Kind != "checks" || sum.Repo != h.owner+"/"+h.repo || sum.Number != h.number || sum.SHA != h.sha ||
					sum.Generation != claimed.Generation || sum.Snapshot != claimed.Claim.Hash {
					t.Fatalf("the settlement does not name its verified head and snapshot: %+v", sum)
				}
				wantRuns := []CheckRunRef{{Name: "build", ID: 1, Conclusion: "success", AppID: 15368}, {Name: "test", ID: 2, Conclusion: "success", AppID: 15368}}
				if !slices.Equal(sum.CheckRuns, wantRuns) || sum.Passed.Count != 2 || !slices.Equal(sum.Passed.Checks, []string{"build", "test"}) ||
					sum.Failed.Count != 0 || sum.Running.Count != 0 || sum.Queued.Count != 0 || sum.Cancelled.Count != 0 || sum.Skipped.Count != 0 || len(sum.FailingChecks) != 0 {
					t.Fatalf("the settlement lost the exact successful runs: %+v", sum)
				}
				var wantStatuses []StatusRef
				if statusAt != "" {
					wantStatuses = []StatusRef{{Context: "ci/x", State: "success", CreatedAt: statusAt}}
				}
				if !slices.Equal(sum.Statuses, wantStatuses) {
					t.Fatalf("settlement statuses %+v, want %+v", sum.Statuses, wantStatuses)
				}
				wantSuperseded := ""
				if settlements > 1 {
					wantSuperseded = "true"
				}
				if sum.SupersededSettlement != wantSuperseded {
					t.Fatalf("superseded settlement %q, want %q", sum.SupersededSettlement, wantSuperseded)
				}
				return st
			}
			pass()
			firstClaim, first := captureRequest()
			if storedRequest(t, s) != first.Revision || requests.puts.Load() != 1 || pub.count() != 0 {
				t.Fatalf("first claim: requests %d, settlements %d; want one unanswered request", requests.puts.Load(), pub.count())
			}
			fake.Advance(time.Second)
			if changed, err := writer.RecordRuns(t.Context(), runs); err != nil || changed {
				t.Fatalf("Dispatch records the unchanged runs: changed %v, %v", changed, err)
			}
			afterWriter()
			after, _ := recordRunsStored(t, s)
			if after.Generation != firstClaim.Generation || !reflect.DeepEqual(after.Claim, firstClaim.Claim) || after.LastEventAt != firstClaim.LastEventAt {
				t.Fatalf("Dispatch's unchanged runs moved the claim or quiet period: before %+v, after %+v", firstClaim, after)
			}
			pass()
			if asked(t, z) != first.Revision || storedRequest(t, s) != first.Revision {
				t.Fatal("unchanged runs replaced the claim's request")
			}
			settled := finish(firstClaim, first, 1, 1)
			if scenario == "unchanged runs settle on one answer" {
				return
			}
			for _, state := range []string{"failure", "success"} {
				fake.Advance(time.Second)
				statusAt = fake.Now().Format(time.RFC3339)
				if changed, err := writer.RecordHeadEvidence(t.Context(), verifyHead, nil, []contracts.StatusObservation{h.status("ci/x", state, statusAt)}); err != nil || !changed {
					t.Fatalf("record %s: changed %v, %v", state, changed, err)
				}
				st, _ := recordRunsStored(t, s)
				if st.SettledHash != "" || st.SettledEmitted || st.Generation <= settled.Generation || st.LastEventAt != fake.Now().UnixMilli() {
					t.Fatalf("status %s did not clear verified settlement and re-arm before a listener pass: %+v", state, st)
				}
				afterWriter()
			}
			pass()
			secondClaim, second := captureRequest()
			if second.Revision <= first.Revision || storedRequest(t, s) != second.Revision || requests.puts.Load() != 2 || pub.count() != 1 ||
				secondClaim.Claim.ID == firstClaim.Claim.ID || secondClaim.Generation <= firstClaim.Generation || secondClaim.Hash() != settled.Hash() {
				t.Fatalf("returning to success: claim %+v, request %d, asks %d, settlements %d; want a new claim and request for the same snapshot", secondClaim.Claim, second.Revision, requests.puts.Load(), pub.count())
			}
			if changed, err := writer.MarkVerified(t.Context(), first.Head, first.Revision, first.Stream); err != nil || changed {
				t.Fatalf("replay the earlier answer: changed %v, %v", changed, err)
			}
			if err := writer.DoneVerifying(t.Context(), first); err != nil {
				t.Fatalf("finish the earlier request again: %v", err)
			}
			afterWriter()
			pass()
			pass()
			if asked(t, z) != second.Revision || storedRequest(t, s) != second.Revision || requests.puts.Load() != 2 || pub.count() != 1 {
				t.Fatalf("before the new answer: asks %d, settlements %d; want the second request still waiting", requests.puts.Load(), pub.count())
			}
			finish(secondClaim, second, 2, 2)
		})
	}
}

func TestThisBuildKeepsTheFourRecordFields(t *testing.T) {
	t.Parallel()
	for _, operation := range []string{"a verify answer", "a newer status in the same state", "a listener claim refresh"} {
		t.Run(operation, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := verifyFake()
			s := openVerifyingStore(t, conn, fake)
			writer := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			run := recordRunsCheck("merge-window", 2, "completed", "success", "2026-11-22T00:05:00Z")
			run.AppID = "5341305"
			putRecord(t, s, h, func(st *State) {
				st.Checks = map[string]Check{"merge-window": {Name: run.CheckName, CheckRunID: 2, AppID: run.AppID, MergeWindow: true, URL: run.URL, Status: run.Status, Conclusion: run.Conclusion, ObservedAt: run.ObservedAt}}
				st.Suites = nil
				st.Statuses = map[string]Status{"ci/x": {Context: "ci/x", State: "success", CreatedAt: "2026-11-22T00:05:00Z"}}
				st.LastEventAt = fake.Now().Add(-time.Minute).UnixMilli()
				st.SettledHash = st.Hash()
				st.Claim = &SettlementClaim{ID: "holder-identity", Hash: st.Hash(), Generation: st.Generation, ClaimedAt: fake.Now().UnixMilli(), Verify: true}
			})
			before, revision := recordRunsStored(t, s)
			waitRecordFieldsRevision(t, s, revision)
			wantClaimedAt := before.Claim.ClaimedAt
			fake.Advance(time.Second)
			switch operation {
			case "a verify answer":
				answer(t, writer, 1, s)
			case "a newer status in the same state":
				if changed, err := writer.RecordHeadEvidence(t.Context(), verifyHead, nil, []contracts.StatusObservation{h.status("ci/x", "success", "2026-11-22T00:06:00Z")}); err != nil || !changed {
					t.Fatalf("newer status: changed %v, %v", changed, err)
				}
			case "a listener claim refresh":
				claimedAt, refreshed, err := s.refreshClaim(verifyRecordKey, before.Generation, before.Hash(), before.Claim.ID, before.Claim.ClaimedAt)
				if err != nil || !refreshed || claimedAt != fake.Now().UnixMilli() {
					t.Fatalf("refresh the claim: timestamp %d, refreshed %v, %v", claimedAt, refreshed, err)
				}
				wantClaimedAt = claimedAt
			}
			after, written := recordRunsStored(t, s)
			if written <= revision {
				t.Fatal("the preservation row made no write")
			}
			check := after.Checks["merge-window"]
			if check.AppID != run.AppID || !check.MergeWindow || after.Claim == nil || after.Claim.ID != "holder-identity" || after.SettledHash != before.SettledHash {
				t.Fatalf("the write lost preserved record fields: before %+v, after %+v", before, after)
			}
			if after.Claim.ClaimedAt != wantClaimedAt {
				t.Fatalf("claim timestamp %d, want %d", after.Claim.ClaimedAt, wantClaimedAt)
			}
			if after.Generation != before.Generation || after.LastEventAt != before.LastEventAt {
				t.Fatalf("a preservation write moved the generation or quiet period: before %+v, after %+v", before, after)
			}
			entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), verifyRecordKey)
			if err != nil {
				t.Fatalf("read the durable preservation write: %v", err)
			}
			var wire map[string]json.RawMessage
			if err := json.Unmarshal(entry.Value(), &wire); err != nil {
				t.Fatalf("decode the durable preservation write: %v", err)
			}
			var checks map[string]map[string]any
			if err := json.Unmarshal(wire["checks"], &checks); err != nil {
				t.Fatalf("decode the durable checks: %v", err)
			}
			var claim map[string]any
			if err := json.Unmarshal(wire["claim"], &claim); err != nil {
				t.Fatalf("decode the durable claim: %v", err)
			}
			var settledHash string
			if err := json.Unmarshal(wire["settled_hash"], &settledHash); err != nil {
				t.Fatalf("decode the durable settled_hash: %v", err)
			}
			if checks["merge-window"]["app_id"] != run.AppID || checks["merge-window"]["merge_window"] != true ||
				claim["id"] != "holder-identity" || settledHash != before.SettledHash {
				t.Fatalf("the durable write lost compatible wire fields: %s", entry.Value())
			}
		})
	}
}

func TestARunsMergeWindowMarkFollowsItsCheckRunID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		id     uint64
		marked bool
	}{
		{"a later observation of run 2 keeps the mark", 2, true},
		{"a new run 3 of the same name is unmarked", 3, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s := openVerifyingStore(t, conn, verifyFake())
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			putRecord(t, s, h, func(st *State) {
				st.Checks = map[string]Check{"merge-window": {Name: "merge-window", CheckRunID: 2, AppID: "5341305", MergeWindow: true, Status: "in_progress", ObservedAt: "2026-11-22T00:05:00Z"}}
			})
			run := recordRunsCheck("merge-window", tc.id, "completed", "success", "2026-11-22T00:06:00Z")
			run.AppID = "5341305"
			if _, err := s.Record(t.Context(), run); err != nil {
				t.Fatalf("record the later observation: %v", err)
			}
			st, _ := recordRunsStored(t, s)
			if check := st.Checks["merge-window"]; uint64(check.CheckRunID) != tc.id || check.MergeWindow != tc.marked {
				t.Fatalf("later observation left %+v; want run %d marked %v", check, tc.id, tc.marked)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestARunsAppAloneMovesNeitherSettlementNorQuietPeriod(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
	run := recordRunsCheck("build", 1, "completed", "success", "2026-11-22T00:05:00Z")
	if _, err := s.Record(t.Context(), run); err != nil {
		t.Fatalf("record the run: %v", err)
	}
	st, _ := recordRunsStored(t, s)
	claimed, ok, err := s.ClaimSettlement(verifyRecordKey, st.Hash(), st.Generation, fake.Now().UnixMilli(), 0)
	if err != nil || !ok || claimed.Claim == nil || claimed.Claim.ID == "" || !claimed.Claim.Verify {
		t.Fatalf("claim the head: state %+v, claimed %v, %v", claimed, ok, err)
	}
	h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
	putRecord(t, s, h, func(st *State) {
		*st = claimed
		st.SettledHash = st.Hash()
	})
	before, revision := recordRunsStored(t, s)
	fake.Advance(time.Minute)
	run.AppID = "15368"
	if changed, err := writer.RecordRuns(t.Context(), []contracts.CIObservation{run}); err != nil || !changed {
		t.Fatalf("restore the App: changed %v, %v", changed, err)
	}
	after, written := recordRunsStored(t, s)
	if written <= revision || after.Checks["build"].AppID != run.AppID {
		t.Fatalf("the App was not written: revision %d -> %d, check %+v", revision, written, after.Checks["build"])
	}
	if after.Generation != before.Generation || !reflect.DeepEqual(after.Claim, before.Claim) || after.LastEventAt != before.LastEventAt || after.SettledHash != before.SettledHash || after.Hash() != before.Hash() {
		t.Fatalf("restoring the App moved settlement or quiet period: before %+v, after %+v", before, after)
	}
}

func TestOnlyRearmingChangesClearTheSettledHash(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		clears bool
	}{
		{"a new check run", true},
		{"a changed check run", true},
		{"a check run newer in the same state", true},
		{"a suite in a new state", true},
		{"a suite newer in the same state", true},
		{"a status in a new state", true},
		{"a new status context", true},
		{"a suite listing alone", false},
		{"a status newer in the same state", false},
		{"a runs App alone", false},
		{"a runs App alone from an older copy", false},
		{"a verify answer", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := verifyFake()
			s := openVerifyingStore(t, conn, fake)
			writer := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			run := recordRunsCheck("build", 1, "completed", "success", "2026-11-22T00:05:00Z")
			putRecord(t, s, h, func(st *State) {
				st.Checks = map[string]Check{"build": {Name: run.CheckName, CheckRunID: 1, URL: run.URL, Status: run.Status, Conclusion: run.Conclusion, ObservedAt: run.ObservedAt}}
				st.Suites = map[string]Suite{"suite": {ID: "suite", AppID: "15368", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-22T00:05:00Z", LatestRuns: countedNoRuns}}
				st.Statuses = map[string]Status{"ci/x": {Context: "ci/x", State: "success", CreatedAt: "2026-11-22T00:05:00Z"}}
				st.RunsWhole = true
				st.LastEventAt = fake.Now().UnixMilli()
				st.SettledEmitted = true
				st.SettledHash = st.Hash()
			})
			before, _ := recordRunsStored(t, s)
			fake.Advance(time.Second)
			suite := suiteObservation(h, "suite", "15368", "completed", "success", "2026-11-22T00:05:00Z")
			switch tc.name {
			case "a new check run", "a changed check run", "a check run newer in the same state", "a runs App alone", "a runs App alone from an older copy":
				switch tc.name {
				case "a new check run":
					run = recordRunsCheck("lint", 2, "completed", "success", "2026-11-22T00:06:00Z")
				case "a changed check run":
					run.Conclusion = "failure"
				case "a check run newer in the same state":
					run.ObservedAt = "2026-11-22T00:06:00Z"
				case "a runs App alone":
					run.AppID = "15368"
				case "a runs App alone from an older copy":
					run.AppID, run.ObservedAt = "15368", "2026-11-22T00:04:00Z"
				}
				if changed, err := writer.RecordRuns(t.Context(), []contracts.CIObservation{run}); err != nil || !changed {
					t.Fatalf("record the run: changed %v, %v", changed, err)
				}
			case "a suite in a new state", "a suite newer in the same state", "a suite listing alone":
				switch tc.name {
				case "a suite in a new state":
					suite.Conclusion = "failure"
				case "a suite newer in the same state":
					suite.ObservedAt = "2026-11-22T00:06:00Z"
				case "a suite listing alone":
					suite.SuiteListsNoPullRequest = true
				}
				if changed, err := writer.RecordHeadEvidence(t.Context(), verifyHead, []contracts.CIObservation{suite}, nil); err != nil || !changed {
					t.Fatalf("record the suite: changed %v, %v", changed, err)
				}
			case "a status in a new state", "a new status context", "a status newer in the same state":
				status := h.status("ci/x", "success", "2026-11-22T00:06:00Z")
				if tc.name == "a status in a new state" {
					status.State = "failure"
				} else if tc.name == "a new status context" {
					status.Context = "ci/y"
				}
				if changed, err := writer.RecordHeadEvidence(t.Context(), verifyHead, nil, []contracts.StatusObservation{status}); err != nil || !changed {
					t.Fatalf("record the status: changed %v, %v", changed, err)
				}
			case "a verify answer":
				answer(t, writer, 1, s)
			default:
				t.Fatalf("unknown row %q", tc.name)
			}
			after, _ := recordRunsStored(t, s)
			if tc.clears {
				if after.SettledHash != "" || after.SettledEmitted || after.Generation != before.Generation+1 || after.LastEventAt != fake.Now().UnixMilli() {
					t.Fatalf("the change did not re-arm and clear settled_hash: before %+v, after %+v", before, after)
				}
			} else if after.SettledHash != before.SettledHash || !after.SettledEmitted || after.Generation != before.Generation || after.LastEventAt != before.LastEventAt {
				t.Fatalf("the non-rearming write moved settlement or quiet period: before %+v, after %+v", before, after)
			}
		})
	}
}

func TestACoalescedReturnToTheSameSnapshotClearsTheSettledHash(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"a check conclusion", "a suite conclusion", "a commit status"} {
		t.Run(kind, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			s, kv := wrapStore(t, conn, 0)
			onStandingFake(s)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			run := recordRunsCheck("build", 1, "completed", "success", "2026-11-22T00:05:00Z")
			suite := suiteObservation(h, "suite", "15368", "completed", "success", run.ObservedAt)
			putRecord(t, s, h, func(st *State) {
				st.Checks = map[string]Check{"build": {Name: run.CheckName, CheckRunID: 1, URL: run.URL, Status: run.Status, Conclusion: run.Conclusion, ObservedAt: run.ObservedAt}}
				st.Suites = map[string]Suite{"suite": {ID: suite.SuiteID, AppID: suite.AppID, Status: suite.Status, Conclusion: suite.Conclusion, ObservedAt: suite.ObservedAt}}
				st.Statuses = map[string]Status{"ci/x": {Context: "ci/x", State: "success", CreatedAt: run.ObservedAt}}
				st.LastEventAt = s.clock.Now().Add(-time.Minute).UnixMilli()
				st.SettledEmitted = true
				st.SettledHash = st.Hash()
			})
			before := getRecord(t, s, h.key())
			if !before.state.SettledEmitted || before.state.SettledHash != before.state.Hash() {
				t.Fatalf("the seed must be settled at its snapshot: %+v", before.state)
			}
			run.AppID = "15368"
			entered, release := kv.holdNextWrite()
			batch := newCalls(t, s, kv, h.key(), 3, func(i int) error {
				if i == 0 {
					_, err := s.recordRuns(t.Context(), []contracts.CIObservation{run})
					return err
				}
				conclusion := []string{"failure", "success"}[i-1]
				switch kind {
				case "a check conclusion":
					observation := run
					observation.Conclusion = conclusion
					return errorOf(s.Record(t.Context(), observation))
				case "a suite conclusion":
					observation := suite
					observation.Conclusion = conclusion
					return errorOf(s.RecordSuite(t.Context(), observation))
				case "a commit status":
					at := []string{"2026-11-22T00:06:00Z", "2026-11-22T00:07:00Z"}[i-1]
					_, err := s.recordStatus(t.Context(), h.status("ci/x", conclusion, at))
					return err
				default:
					return fmt.Errorf("unknown coalesced kind %q", kind)
				}
			})
			batch.behind(entered, 3)
			release()
			requireNoErrors(t, "the held App restoration and coalesced return", batch.wait("the held App restoration and coalesced return"))
			writes := kv.states(h.key())
			if len(writes) != 2 {
				t.Fatalf("got %d writes, want the App restoration followed by one coalesced failure and success", len(writes))
			}
			restored := writes[0]
			if restored.Checks["build"].AppID != run.AppID || restored.Hash() != before.state.Hash() ||
				restored.SettledHash != before.state.SettledHash || !restored.SettledEmitted ||
				restored.Generation != before.state.Generation || restored.LastEventAt != before.state.LastEventAt {
				t.Fatalf("the held App-only write moved settlement or quiet period: before %+v, restored %+v", before.state, restored)
			}
			after := getRecord(t, s, h.key())
			if after.revision <= before.revision || after.state.Hash() != before.state.Hash() || after.state.Checks["build"].AppID != run.AppID {
				t.Fatalf("the durable record did not restore the original snapshot with its App: before %+v, after %+v", before, after)
			}
			if after.state.SettledHash != "" || after.state.SettledEmitted ||
				after.state.Generation != before.state.Generation+1 || after.state.LastEventAt != s.clock.Now().UnixMilli() {
				t.Fatalf("the coalesced return did not re-arm and clear settled_hash: before %+v, after %+v", before.state, after.state)
			}
		})
	}
}

func TestConcurrentCallersOfOneHeadEachReportTheirOwnChange(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s, kv := wrapStore(t, conn, 0)
	writer := dispatchWriter(t, conn, WithWriterClock(standingFake()), WithWriterBucketWrap(func(bus.KeyValue) bus.KeyValue {
		return s.kv()
	}))
	writer.store.testHooks.queueHook = s.testHooks.queueHook

	h := head{"example-org", "example-repo", "42", "dddddddddddddddddddddddddddddddddddddddd"}
	held := contracts.CIObservation{
		Owner:      h.owner,
		Repo:       h.repo,
		Number:     h.number,
		SHA:        h.sha,
		CheckName:  "build",
		CheckRunID: 7,
		URL:        "https://github.com/example-org/example-repo/runs/7",
		Status:     "completed",
		Conclusion: "success",
		ObservedAt: "2026-09-07T03:01:00Z",
	}
	if changed, err := writer.RecordRuns(ctx, []contracts.CIObservation{held}); err != nil || !changed {
		t.Fatalf("seed the record with the check the burst finds it already holding: changed = %v, %v", changed, err)
	}
	newRun := held
	newRun.CheckName = "ci-ok"
	newRun.CheckRunID = 8
	newRun.ObservedAt = "2026-09-07T03:02:00Z"
	newSuite := h.suite("9001", "completed", "success", "2026-09-07T03:02:05Z")
	recordSuite := func() (bool, error) {
		decision, err := writer.store.RecordSuite(ctx, newSuite)
		return decision == DecisionNew, err
	}

	callers := []func() (bool, error){
		func() (bool, error) { return writer.RecordRuns(ctx, []contracts.CIObservation{newRun}) },
		func() (bool, error) { return writer.RecordRuns(ctx, []contracts.CIObservation{newRun}) },
		func() (bool, error) { return writer.RecordRuns(ctx, []contracts.CIObservation{held}) },
		func() (bool, error) { return writer.RecordRuns(ctx, []contracts.CIObservation{held}) },
		recordSuite,
		recordSuite,
	}
	const wantChanged = 2

	answers := make([]bool, len(callers))
	entered, release := kv.holdNextWrite()
	releaseWrite := sync.OnceFunc(release)
	defer releaseWrite()
	batch := newCalls(t, writer.store, kv, h.key(), len(callers), func(i int) error {
		changed, err := callers[i]()
		answers[i] = changed
		return err
	})
	batch.behind(entered, len(callers))
	releaseWrite()
	requireNoErrors(t, "the six concurrent callers of one head", batch.wait("the six concurrent callers of one head"))
	if writes := kv.writeCalls(); writes != 2 {
		t.Fatalf("the six concurrent callers made %d writes, want the first caller's write and one coalesced write", writes)
	}

	changed := 0
	for _, answer := range answers {
		if answer {
			changed++
		}
	}
	if changed != wantChanged {
		t.Fatalf("%d of the %d concurrent callers report a change, want %d: only the new run and the new suite were not in the record (%v)",
			changed, len(callers), wantChanged, answers)
	}
	if answers[2] || answers[3] {
		t.Fatalf("a caller whose run the record already held reports a change: %v", answers)
	}
	if answers[0] == answers[1] || answers[4] == answers[5] {
		t.Fatalf("each pair sending one new observation must hold exactly one change: %v", answers)
	}

	state := getRecord(t, s, h.key()).state
	if len(state.Checks) != 2 || len(state.Suites) != 1 {
		t.Fatalf("the record holds %+v, want the two checks and the one suite the burst wrote", state)
	}
	for _, name := range []string{held.CheckName, newRun.CheckName} {
		if _, ok := state.Checks[name]; !ok {
			t.Fatalf("the record holds no %s check: %+v", name, state.Checks)
		}
	}
	if _, ok := state.Suites[newSuite.SuiteID]; !ok {
		t.Fatalf("the record holds no %s suite: %+v", newSuite.SuiteID, state.Suites)
	}
}

// If this test fails because it is brittle, delete it.
func TestSealRecordClearsSettledHashWhenAnExistingSnapshotMoves(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                             string
		existing, moved, generationMoved bool
	}{
		{"a moved snapshot advances the generation", true, true, false},
		{"a moved snapshot keeps an already advanced generation", true, true, true},
		{"an unchanged snapshot keeps its settled hash", true, false, false},
		{"a new record keeps its fields", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := State{Owner: recordRunsOwner, Repo: recordRunsRepo, Number: recordRunsNumber, SHA: recordRunsSHA, Generation: 7, Checks: map[string]Check{"build": {Name: "build", CheckRunID: 1, Status: "completed", Conclusion: "success"}}}
			hash := st.Hash()
			st.SettledHash = hash
			if tc.moved {
				delete(st.Checks, "build")
			}
			if tc.generationMoved {
				st.Generation++
			}
			raw, _, err := sealRecord(verifyRecordKey, &st, tc.existing && st.Hash() != hash, 7)
			if err != nil {
				t.Fatalf("seal the record: %v", err)
			}
			var written State
			if err := json.Unmarshal(raw, &written); err != nil {
				t.Fatalf("decode the sealed record: %v", err)
			}
			wantHash, wantGeneration := hash, uint64(7)
			if tc.existing && tc.moved {
				wantHash, wantGeneration = "", 8
			}
			if written.SettledHash != wantHash || written.Generation != wantGeneration {
				t.Fatalf("sealed hash %q, generation %d; want %q, %d", written.SettledHash, written.Generation, wantHash, wantGeneration)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestRecordMetadataLeavesTheSnapshotUnchanged(t *testing.T) {
	t.Parallel()
	st := State{Checks: map[string]Check{
		"build":        {Name: "build", CheckRunID: 1, Status: "completed", Conclusion: "success"},
		"merge-window": {Name: "merge-window", CheckRunID: 2, Status: "completed", Conclusion: "failure"},
	}}
	before := st.Hash()
	for name, check := range st.Checks {
		check.AppID = "5341305"
		st.Checks[name] = check
	}
	if st.Hash() != before {
		t.Fatal("the runs' App IDs moved the snapshot")
	}
	st.Claim = &SettlementClaim{ID: "holder-identity"}
	if st.Hash() != before {
		t.Fatal("the claim ID moved the snapshot")
	}
	st.SettledHash = before
	if st.Hash() != before {
		t.Fatal("the saved settled hash moved the snapshot")
	}
}

func concludedHashHead() State {
	return State{
		Owner: "acme", Repo: "widgets", Number: "7", SHA: "0123456789abcdef0123456789abcdef01234567",
		Checks: map[string]Check{
			"build":    {Name: "build", CheckRunID: 11, AppID: "15368", URL: "https://github.com/acme/widgets/runs/11", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-17T06:00:00Z"},
			"go-tests": {Name: "go-tests", CheckRunID: 300, AppID: "15368", URL: "https://github.com/acme/widgets/runs/300", Status: "completed", Conclusion: "skipped", ObservedAt: "2026-11-17T06:02:00Z"},
			"lint":     {Name: "lint", CheckRunID: 12, URL: "https://github.com/acme/widgets/runs/12", Status: "in_progress", ObservedAt: "2026-11-17T06:01:00Z"},
		},
		Suites:     map[string]Suite{"900": {ID: "900", AppID: "15368", Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-17T06:00:00Z"}},
		Statuses:   map[string]Status{"ci/x": {Context: "ci/x", State: "failure", CreatedAt: "2026-11-17T06:00:00Z"}},
		Generation: 3,
	}
}

const concludedHashGolden = "cad568f917434a8b622f4ceb0d1717189c656f10a9d5fc42bec834e394b6a625"

func concludedHeadWith(run ConcludedRun) State {
	st := concludedHashHead()
	check := st.Checks["go-tests"]
	check.Concluded = run
	st.Checks["go-tests"] = check
	return st
}

var concludedFailure = ConcludedRun{CheckRunID: 200, Conclusion: "failure", URL: "https://github.com/acme/widgets/runs/200", ObservedAt: "2026-11-17T06:01:30Z"}

// If this test fails because it is brittle, delete it.
func TestARecordWithoutAConcludedRunHashesAsTheReleaseBefore(t *testing.T) {
	t.Parallel()
	if got := concludedHashHead().Hash(); got != concludedHashGolden {
		t.Fatalf("the snapshot of a record with no concluded run is %s, want the release before's %s", got, concludedHashGolden)
	}
	withFailure := concludedHeadWith(concludedFailure).Hash()
	if withFailure == concludedHashGolden {
		t.Fatal("a concluded run left the snapshot as it was")
	}
	for _, tc := range []struct {
		name  string
		edit  func(run *ConcludedRun)
		moves bool
	}{
		{"a new conclusion", func(run *ConcludedRun) { run.Conclusion = "timed_out" }, true},
		{"a new id", func(run *ConcludedRun) { run.CheckRunID = 201 }, true},
		{"a new link", func(run *ConcludedRun) { run.URL = "https://github.com/acme/widgets/runs/200/attempts/2" }, false},
		{"a new time", func(run *ConcludedRun) { run.ObservedAt = "2026-11-17T06:01:40Z" }, false},
	} {
		run := concludedFailure
		tc.edit(&run)
		if moved := concludedHeadWith(run).Hash() != withFailure; moved != tc.moves {
			t.Errorf("%s of the concluded run moved the snapshot %v, want %v", tc.name, moved, tc.moves)
		}
	}
}

func (kv *recordFieldsRequests) watching(inner jetstream.KeyValue) jetstream.KeyValue {
	return &recordFieldsRequestsJS{KeyValue: inner, kv: kv}
}

type recordFieldsRequestsJS struct {
	jetstream.KeyValue
	kv *recordFieldsRequests
}

func (j *recordFieldsRequestsJS) Put(ctx context.Context, key string, value []byte) (uint64, error) {
	revision, err := j.KeyValue.Put(ctx, key, value)
	if err == nil && key == verifyKeyPrefix+"."+verifyRecordKey {
		j.kv.puts.Add(1)
	}
	return revision, err
}

type recordFieldsRequests struct {
	natsgo.KeyValue
	puts atomic.Int64
}

func (kv *recordFieldsRequests) Put(key string, value []byte) (uint64, error) {
	revision, err := kv.KeyValue.Put(key, value)
	if err == nil && key == verifyKeyPrefix+"."+verifyRecordKey {
		kv.puts.Add(1)
	}
	return revision, err
}
