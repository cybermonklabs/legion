package cistore

import (
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// waitRecordFieldsRevision waits on the revision itself: these fields are not all in cachedRecord,
// and an unchanged hash alone cannot show that the watcher has taken the write.
func waitRecordFieldsRevision(t *testing.T, s *Store, revision uint64) {
	t.Helper()
	testwait.Until(t, "the cache to hold the record fields' revision", func() (cachedRecord, bool) {
		row, ok := s.cached(verifyRecordKey)
		return row, ok && row.Revision >= revision
	})
}

// recordFieldsRequests counts successful request puts, including a redundant put within one pass.
// Reads, claim writes and deletes still go through the real bucket.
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

// An unchanged read by a field-preserving writer keeps the current verified claim and its one
// request. A status that changes and returns after settlement requires a new claim and answer,
// even when the final snapshot equals the one the earlier answer verified.
func TestAFieldPreservingWriterSettlesEachVerifiedClaimOnOneAnswer(t *testing.T) {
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
				if err := s.Record(t.Context(), runs[i]); err != nil {
					t.Fatalf("record %s: %v", runs[i].CheckName, err)
				}
			}
			waitCacheChecks(t, s, recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA, 2)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			var statusAt string
			if scenario == "a status returning to success needs one more answer" {
				statusAt = "2026-11-22T00:05:00Z"
				if changed, err := writtenAlone(t.Context(), writer, h.status("ci/x", "success", statusAt)); err != nil || !changed {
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
				if err := writer.DoneVerifying(t.Context(), request.Head, request.Revision); err != nil {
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
				if changed, err := writtenAlone(t.Context(), writer, h.status("ci/x", state, statusAt)); err != nil || !changed {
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
			// Replaying the earlier read must neither answer nor delete the new claim's request.
			if changed, err := writer.MarkVerified(t.Context(), first.Head, first.Revision, first.Stream); err != nil || changed {
				t.Fatalf("replay the earlier answer: changed %v, %v", changed, err)
			}
			if err := writer.DoneVerifying(t.Context(), first.Head, first.Revision); err != nil {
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

// The fields are seeded for preservation; each operation uses the real bucket, including the
// listener's claim-refresh CAS, rather than testing JSON marshaling alone.
func TestThisBuildKeepsTheFourRecordFields(t *testing.T) {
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
				if changed, err := writtenAlone(t.Context(), writer, h.status("ci/x", "success", "2026-11-22T00:06:00Z")); err != nil || !changed {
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
			if err := s.Record(t.Context(), run); err != nil {
				t.Fatalf("record the later observation: %v", err)
			}
			st, _ := recordRunsStored(t, s)
			if check := st.Checks["merge-window"]; uint64(check.CheckRunID) != tc.id || check.MergeWindow != tc.marked {
				t.Fatalf("later observation left %+v; want run %d marked %v", check, tc.id, tc.marked)
			}
		})
	}
}

func TestARunsAppAloneMovesNeitherSettlementNorQuietPeriod(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := verifyFake()
	s := openVerifyingStore(t, conn, fake)
	writer := dispatchWriter(t, conn, WithWriterClock(stampsOn(t, fake)))
	run := recordRunsCheck("build", 1, "completed", "success", "2026-11-22T00:05:00Z")
	if err := s.Record(t.Context(), run); err != nil {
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
				st.Suites = map[string]Suite{"suite": {ID: "suite", AppID: "15368", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-22T00:05:00Z"}}
				st.Statuses = map[string]Status{"ci/x": {Context: "ci/x", State: "success", CreatedAt: "2026-11-22T00:05:00Z"}}
				st.LastEventAt = fake.Now().UnixMilli()
				st.SettledEmitted = true
				st.SettledHash = st.Hash()
			})
			before, _ := recordRunsStored(t, s)
			fake.Advance(time.Second)
			suite := suiteObservation(h, "suite", "15368", "completed", "success", "2026-11-22T00:05:00Z")
			switch tc.name {
			case "a new check run", "a changed check run", "a check run newer in the same state", "a runs App alone":
				switch tc.name {
				case "a new check run":
					run = recordRunsCheck("lint", 2, "completed", "success", "2026-11-22T00:06:00Z")
				case "a changed check run":
					run.Conclusion = "failure"
				case "a check run newer in the same state":
					run.ObservedAt = "2026-11-22T00:06:00Z"
				case "a runs App alone":
					run.AppID = "15368"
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
				if changed, err := writer.RecordSuite(t.Context(), suite); err != nil || !changed {
					t.Fatalf("record the suite: changed %v, %v", changed, err)
				}
			case "a status in a new state", "a new status context", "a status newer in the same state":
				status := h.status("ci/x", "success", "2026-11-22T00:06:00Z")
				if tc.name == "a status in a new state" {
					status.State = "failure"
				} else if tc.name == "a new status context" {
					status.Context = "ci/y"
				}
				if changed, err := writtenAlone(t.Context(), writer, status); err != nil || !changed {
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

// A coalesced failure and success restore the snapshot before sealRecord compares it with the
// stored hash. Each observation must clear SettledHash even when that final comparison sees no
// change. The held write restores only an ordinary run's App, so it cannot clear the hash first.
func TestACoalescedReturnToTheSameSnapshotClearsTheSettledHash(t *testing.T) {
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
					return s.Record(t.Context(), observation)
				case "a suite conclusion":
					observation := suite
					observation.Conclusion = conclusion
					return s.RecordSuite(t.Context(), observation)
				case "a commit status":
					at := []string{"2026-11-22T00:06:00Z", "2026-11-22T00:07:00Z"}[i-1]
					_, err := listedAlone(t.Context(), s, h.status("ci/x", conclusion, at))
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

func TestSealRecordClearsSettledHashWhenAnExistingSnapshotMoves(t *testing.T) {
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
			raw, err := sealRecord(verifyRecordKey, &st, tc.existing, hash, 7)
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

func TestRecordMetadataLeavesTheSnapshotUnchanged(t *testing.T) {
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

// concludedHashHead is a record with runs, a suite and a status and no concluded run.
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

// concludedHashGolden is concludedHashHead's snapshot as the listener of the release before
// Check.Concluded wrote it, computed on that release's State.Hash.
const concludedHashGolden = "cad568f917434a8b622f4ceb0d1717189c656f10a9d5fc42bec834e394b6a625"

// concludedHeadWith is concludedHashHead with go-tests keeping run as its concluded run.
func concludedHeadWith(run ConcludedRun) State {
	st := concludedHashHead()
	check := st.Checks["go-tests"]
	check.Concluded = run
	st.Checks["go-tests"] = check
	return st
}

// concludedFailure is the failed run concludedHeadWith's go-tests keeps below its skipped run.
var concludedFailure = ConcludedRun{CheckRunID: 200, Conclusion: "failure", URL: "https://github.com/acme/widgets/runs/200", ObservedAt: "2026-11-17T06:01:30Z"}

// A record that keeps no concluded run hashes byte for byte as the release before the field
// hashed it, so no deployed record's snapshot moves when this release reads it. A concluded run
// moves the snapshot, and so does a new id or conclusion of it, so the head settles again; a new
// link or time of it alone does not, as a run's does not.
func TestARecordWithoutAConcludedRunHashesAsTheReleaseBefore(t *testing.T) {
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

// deployedCheck is Check as the release before Check.Concluded declares it: the shape that
// release's listener reads a record's checks in.
type deployedCheck struct {
	Name        string     `json:"name,omitempty"`
	CheckRunID  checkRunID `json:"check_run_id,omitempty"`
	AppID       string     `json:"app_id,omitempty"`
	MergeWindow bool       `json:"merge_window,omitempty"`
	URL         string     `json:"url"`
	Status      string     `json:"status"`
	Conclusion  string     `json:"conclusion"`
	ObservedAt  string     `json:"observed_at"`
}

// deployedSummary is Summary as the release before Summary.ConcludedRuns declares it: the shape
// a consumer built on that release reads a settlement in.
type deployedSummary struct {
	Kind                 string         `json:"kind"`
	Repo                 string         `json:"repo"`
	Number               string         `json:"number"`
	SHA                  string         `json:"sha"`
	CheckRuns            []CheckRunRef  `json:"check_runs"`
	Generation           uint64         `json:"generation"`
	Snapshot             string         `json:"snapshot"`
	SupersededSettlement string         `json:"superseded_settlement,omitempty"`
	Failed               StatusGroup    `json:"failed"`
	Running              StatusGroup    `json:"running"`
	Passed               StatusGroup    `json:"passed"`
	Queued               StatusGroup    `json:"queued"`
	Cancelled            StatusGroup    `json:"cancelled"`
	Skipped              StatusGroup    `json:"skipped"`
	FailingChecks        []FailingCheck `json:"failing_checks"`
	Statuses             []StatusRef    `json:"statuses,omitempty"`
}

// A reader of the release before reads a record that keeps a concluded run, and a settlement that
// names one, with every field it knows as written, and ignores the new one: its listener writes
// the check again without it, as it drops a later listener's AppID, and its consumer decides by
// check_runs and the groups, which the concluded run does not change.
func TestAReaderOfTheReleaseBeforeIgnoresTheConcludedRun(t *testing.T) {
	st := concludedHeadWith(concludedFailure)
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("encode the record: %v", err)
	}
	var wire struct {
		Checks map[string]map[string]json.RawMessage `json:"checks"`
	}
	if err := json.Unmarshal(raw, &wire); err != nil {
		t.Fatalf("decode the record's wire checks: %v", err)
	}
	if _, ok := wire.Checks["go-tests"]["concluded"]; !ok {
		t.Fatalf("the record does not write the concluded run: %s", raw)
	}
	var deployed struct {
		Checks map[string]deployedCheck `json:"checks"`
	}
	if err := json.Unmarshal(raw, &deployed); err != nil {
		t.Fatalf("the release before's listener cannot read a record with a concluded run: %v", err)
	}
	for name, check := range st.Checks {
		want := deployedCheck{Name: check.Name, CheckRunID: check.CheckRunID, AppID: check.AppID, MergeWindow: check.MergeWindow, URL: check.URL, Status: check.Status, Conclusion: check.Conclusion, ObservedAt: check.ObservedAt}
		if got := deployed.Checks[name]; got != want {
			t.Errorf("the release before reads %s as %+v, want %+v", name, got, want)
		}
	}
	rewritten, err := json.Marshal(deployed.Checks["go-tests"])
	if err != nil {
		t.Fatalf("encode the check as the release before writes it: %v", err)
	}
	var again Check
	if err := json.Unmarshal(rewritten, &again); err != nil || again.Concluded != (ConcludedRun{}) {
		t.Fatalf("the release before writes the check again as %s (%v), want it without its concluded run", rewritten, err)
	}

	sum := SummaryOf(st)
	if want := []ConcludedRunRef{{Name: "go-tests", ID: 200, Conclusion: "failure", Group: "failed"}}; !slices.Equal(sum.ConcludedRuns, want) {
		t.Fatalf("the settlement names concluded runs %+v, want %+v", sum.ConcludedRuns, want)
	}
	payload, err := json.Marshal(sum)
	if err != nil {
		t.Fatalf("encode the settlement: %v", err)
	}
	var read deployedSummary
	if err := json.Unmarshal(payload, &read); err != nil {
		t.Fatalf("a consumer of the release before cannot read a settlement with concluded_runs: %v\n%s", err, payload)
	}
	want := deployedSummary{
		Kind: sum.Kind, Repo: sum.Repo, Number: sum.Number, SHA: sum.SHA, CheckRuns: sum.CheckRuns, Generation: sum.Generation,
		Snapshot: sum.Snapshot, SupersededSettlement: sum.SupersededSettlement, Failed: sum.Failed, Running: sum.Running,
		Passed: sum.Passed, Queued: sum.Queued, Cancelled: sum.Cancelled, Skipped: sum.Skipped, FailingChecks: sum.FailingChecks,
		Statuses: sum.Statuses,
	}
	if !reflect.DeepEqual(read, want) {
		t.Fatalf("a consumer of the release before reads the settlement as\n%+v\nwant\n%+v", read, want)
	}
}

// hashPinHead is a record of the fields before suite runs, suite events and status creators: a
// passed run, a skipped run keeping a failed one as its concluded run, a running run, a run of the
// merge window's own, a suite and two statuses.
func hashPinHead() State {
	return State{
		Owner: "acme", Repo: "widgets", Number: "7", SHA: "0123456789abcdef0123456789abcdef01234567",
		Checks: map[string]Check{
			"build":    {Name: "build", CheckRunID: 11, AppID: "15368", URL: "https://github.com/acme/widgets/runs/11", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-17T06:00:00Z"},
			"go-tests": {Name: "go-tests", CheckRunID: 300, AppID: "15368", URL: "https://github.com/acme/widgets/runs/300", Status: "completed", Conclusion: "skipped", ObservedAt: "2026-11-17T06:02:00Z", Concluded: concludedFailure},
			"lint":     {Name: "lint", CheckRunID: 12, URL: "https://github.com/acme/widgets/runs/12", Status: "in_progress", ObservedAt: "2026-11-17T06:01:00Z"},
			"merge-window": {Name: "merge-window", CheckRunID: 13, AppID: "5341305", Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-17T06:03:00Z",
				MergeWindow: true},
		},
		Suites: map[string]Suite{"900": {ID: "900", AppID: "15368", Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-17T06:00:00Z"}},
		Statuses: map[string]Status{
			"ci/x": {Context: "ci/x", State: "failure", CreatedAt: "2026-11-17T06:00:00Z"},
			"ci/y": {Context: "ci/y", State: "success", CreatedAt: "2026-11-17T06:00:30Z"},
		},
		Generation: 3,
	}
}

// hashPinGolden is hashPinHead's snapshot as the release before suite runs, suite events and
// status creators computed it, on that release's State.Hash.
const hashPinGolden = "974ecbdb671ce1290dd3cb0574cc217656ff2459a3775302a5d51c0220a7669f"

// A record with no suite runs and no status creator id hashes byte for byte as the release before
// those fields hashed it, whatever suite its runs name, whatever events it knows and whatever
// creator login a status names, so no deployed record's snapshot moves when this release reads or
// writes it. A suite run, and a status's creator id, move the snapshot.
func TestARecordWithoutSuiteRunsOrCreatorsHashesAsTheReleaseBefore(t *testing.T) {
	if got := hashPinHead().Hash(); got != hashPinGolden {
		t.Fatalf("the snapshot of a record of the fields before is %s, want the release before's %s", got, hashPinGolden)
	}
	named := hashPinHead()
	for name, check := range named.Checks {
		check.SuiteID = prSuite
		named.Checks[name] = check
	}
	named.SuiteEvents = map[string]string{prSuite: "pull_request", dispatchSuite: "workflow_dispatch"}
	status := named.Statuses["ci/x"]
	status.CreatorLogin = "ci-bot"
	named.Statuses["ci/x"] = status
	if got := named.Hash(); got != hashPinGolden {
		t.Fatalf("suites, events and a creator login moved the snapshot to %s, want the release before's %s", got, hashPinGolden)
	}
	created := hashPinHead()
	status = created.Statuses["ci/x"]
	status.CreatorID = 9001
	created.Statuses["ci/x"] = status
	if created.Hash() == hashPinGolden {
		t.Fatal("a status's creator id left the snapshot as it was")
	}
	suiteRun := hashPinHead()
	suiteRun.SuiteRuns = map[string]map[string]Check{"build": {pushSuite: {Name: "build", CheckRunID: 10, SuiteID: pushSuite, Status: "completed", Conclusion: "failure"}}}
	if suiteRun.Hash() == hashPinGolden {
		t.Fatal("a suite's run left the snapshot as it was")
	}
}

// releaseBeforeStatus and releaseBeforeState are Status and State as the release before suite
// runs, suite events and status creators declares them, and releaseBeforeCheck is its Check: the
// shape that release's listener and Dispatch read a record in.
type releaseBeforeCheck struct {
	Name        string       `json:"name,omitempty"`
	CheckRunID  checkRunID   `json:"check_run_id,omitempty"`
	URL         string       `json:"url"`
	Status      string       `json:"status"`
	Conclusion  string       `json:"conclusion"`
	ObservedAt  string       `json:"observed_at"`
	AppID       string       `json:"app_id,omitempty"`
	MergeWindow bool         `json:"merge_window,omitempty"`
	Concluded   ConcludedRun `json:"concluded,omitzero"`
}

type releaseBeforeStatus struct {
	Context     string `json:"context"`
	State       string `json:"state"`
	CreatedAt   string `json:"created_at"`
	URL         string `json:"url"`
	Description string `json:"description"`
	ObservedAt  int64  `json:"observed_at"`
}

type releaseBeforeState struct {
	Owner            string                         `json:"owner"`
	Repo             string                         `json:"repo"`
	Number           string                         `json:"number"`
	SHA              string                         `json:"sha"`
	Checks           map[string]releaseBeforeCheck  `json:"checks"`
	Suites           map[string]Suite               `json:"suites"`
	Statuses         map[string]releaseBeforeStatus `json:"statuses,omitempty"`
	LastEventAt      int64                          `json:"last_event_at"`
	Generation       uint64                         `json:"generation"`
	EmittedCount     uint64                         `json:"emitted_count"`
	SettledEmitted   bool                           `json:"settled_emitted"`
	Claim            *SettlementClaim               `json:"claim,omitempty"`
	Overflowed       bool                           `json:"overflowed,omitempty"`
	Webhook          bool                           `json:"webhook,omitempty"`
	WebhookAt        int64                          `json:"webhook_at,omitempty"`
	Schema           int                            `json:"schema,omitempty"`
	VerifiedRev      uint64                         `json:"verified_rev,omitempty"`
	VerifiedStream   int64                          `json:"verified_stream,omitempty"`
	VerifyHeldRev    uint64                         `json:"verify_held_rev,omitempty"`
	VerifyHeldStream int64                          `json:"verify_held_stream,omitempty"`
	VerifyHeldAt     int64                          `json:"verify_held_at,omitempty"`
	VerifyStopped    string                         `json:"verify_stopped,omitempty"`
	VerifyStops      int                            `json:"verify_stops,omitempty"`
	VerifyRetryAt    int64                          `json:"verify_retry_at,omitempty"`
	SettledHash      string                         `json:"settled_hash,omitempty"`
}

// A reader of the release before reads a record that keeps suite runs, suite events, the runs'
// suites and the statuses' creators exactly as it reads the same record without them: it ignores
// the new fields and loses nothing it read before.
func TestAReaderOfTheReleaseBeforeReadsARecordWithSuitesAndCreators(t *testing.T) {
	plain := hashPinHead()
	plain.Webhook, plain.WebhookAt, plain.Schema, plain.LastEventAt = true, 1763359200000, recordSchema, 1763359200000
	extended := plain
	extended.Checks = maps.Clone(plain.Checks)
	extended.Statuses = maps.Clone(plain.Statuses)
	check := extended.Checks["build"]
	check.SuiteID = prSuite
	extended.Checks["build"] = check
	extended.SuiteRuns = map[string]map[string]Check{"build": {pushSuite: {Name: "build", CheckRunID: 10, SuiteID: pushSuite, Status: "completed", Conclusion: "failure"}}}
	extended.SuiteEvents = map[string]string{prSuite: "pull_request", pushSuite: "push", dispatchSuite: "workflow_dispatch"}
	status := extended.Statuses["ci/x"]
	status.CreatorLogin, status.CreatorID = "ci-bot", 9001
	extended.Statuses["ci/x"] = status
	withNew, err := json.Marshal(extended)
	if err != nil {
		t.Fatalf("encode the record: %v", err)
	}
	var wire struct {
		Checks      map[string]map[string]json.RawMessage `json:"checks"`
		Statuses    map[string]map[string]json.RawMessage `json:"statuses"`
		SuiteRuns   json.RawMessage                       `json:"suite_runs"`
		SuiteEvents json.RawMessage                       `json:"suite_events"`
	}
	if err := json.Unmarshal(withNew, &wire); err != nil {
		t.Fatalf("decode the record's wire: %v", err)
	}
	if wire.Checks["build"]["suite_id"] == nil || wire.Statuses["ci/x"]["creator_id"] == nil || wire.Statuses["ci/x"]["creator_login"] == nil ||
		wire.SuiteRuns == nil || wire.SuiteEvents == nil {
		t.Fatalf("the record does not write every new field: %s", withNew)
	}
	without, err := json.Marshal(plain)
	if err != nil {
		t.Fatalf("encode the record without the new fields: %v", err)
	}
	var readNew, readPlain releaseBeforeState
	if err := json.Unmarshal(withNew, &readNew); err != nil {
		t.Fatalf("the release before cannot read a record with the new fields: %v", err)
	}
	if err := json.Unmarshal(without, &readPlain); err != nil {
		t.Fatalf("the release before cannot read the record without them: %v", err)
	}
	if len(readPlain.Checks) != 4 || len(readPlain.Statuses) != 2 || len(readPlain.Suites) != 1 || !readPlain.Webhook {
		t.Fatalf("the release before read the plain record as %+v, want its runs, statuses, suite and mark", readPlain)
	}
	if !reflect.DeepEqual(readNew, readPlain) {
		t.Fatalf("the release before reads the extended record as\n%+v\nwant, as without the new fields,\n%+v", readNew, readPlain)
	}
}
