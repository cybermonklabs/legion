package cistore

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// waitRecordFieldsRevision waits on the revision itself: these fields are not all in cachedRecord,
// and an unchanged hash alone cannot show that the watcher has taken the write.
func waitRecordFieldsRevision(t *testing.T, s *Store, revision uint64) {
	t.Helper()
	testwait.Until(t, "the cache to hold the record fields' revision", func() (cachedRecord, bool) {
		row, ok := s.cached(recordRunsKey)
		return row, ok && row.Revision >= revision
	})
}

// A newer status in the same state keeps a run's App, its merge-window mark and the held claim,
// and moves neither the generation nor the quiet period. The fields are seeded for preservation;
// the write uses the real bucket rather than testing JSON marshaling alone.
func TestANewerStatusKeepsTheRunsAppItsWindowMarkAndTheClaim(t *testing.T) {
	for _, operation := range []string{"a newer status in the same state"} {
		t.Run(operation, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := stampFake()
			s := openStampingStore(t, conn, fake)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			run := recordRunsCheck("merge-window", 2, "completed", "success", "2026-11-22T00:05:00Z")
			run.AppID = "5341305"
			putRecord(t, s, h, func(st *State) {
				st.Checks = map[string]Check{"merge-window": {Name: run.CheckName, CheckRunID: 2, AppID: run.AppID, MergeWindow: true, URL: run.URL, Status: run.Status, Conclusion: run.Conclusion, ObservedAt: run.ObservedAt}}
				st.Suites = nil
				st.Statuses = map[string]Status{"ci/x": {Context: "ci/x", State: "success", CreatedAt: "2026-11-22T00:05:00Z"}}
				st.LastEventAt = fake.Now().Add(-time.Minute).UnixMilli()
				st.Claim = &SettlementClaim{Hash: st.Hash(), Generation: st.Generation, ClaimedAt: fake.Now().UnixMilli()}
			})
			before, revision := recordRunsStored(t, s)
			waitRecordFieldsRevision(t, s, revision)
			wantClaimedAt := before.Claim.ClaimedAt
			fake.Advance(time.Second)
			if changed, err := s.recordStatus(t.Context(), h.status("ci/x", "success", "2026-11-22T00:06:00Z")); err != nil || !changed {
				t.Fatalf("newer status: changed %v, %v", changed, err)
			}
			after, written := recordRunsStored(t, s)
			if written <= revision {
				t.Fatal("the preservation row made no write")
			}
			check := after.Checks["merge-window"]
			if check.AppID != run.AppID || !check.MergeWindow || after.Claim == nil {
				t.Fatalf("the write lost preserved record fields: before %+v, after %+v", before, after)
			}
			if after.Claim.ClaimedAt != wantClaimedAt {
				t.Fatalf("claim timestamp %d, want %d", after.Claim.ClaimedAt, wantClaimedAt)
			}
			if after.Generation != before.Generation || after.LastEventAt != before.LastEventAt {
				t.Fatalf("a preservation write moved the generation or quiet period: before %+v, after %+v", before, after)
			}
			entry, err := s.watcher.KV().WatchHandle().Get(testnats.Context(t), recordRunsKey)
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
			if checks["merge-window"]["app_id"] != run.AppID || checks["merge-window"]["merge_window"] != true {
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
			s := openStampingStore(t, conn, stampFake())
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
	fake := stampFake()
	s := openStampingStore(t, conn, fake)
	run := recordRunsCheck("build", 1, "completed", "success", "2026-11-22T00:05:00Z")
	if err := s.Record(t.Context(), run); err != nil {
		t.Fatalf("record the run: %v", err)
	}
	st, _ := recordRunsStored(t, s)
	claimed, ok, err := s.ClaimSettlement(recordRunsKey, st.Hash(), st.Generation, fake.Now().UnixMilli(), 0)
	if err != nil || !ok || claimed.Claim == nil {
		t.Fatalf("claim the head: state %+v, claimed %v, %v", claimed, ok, err)
	}
	before, revision := recordRunsStored(t, s)
	fake.Advance(time.Minute)
	run.AppID = "15368"
	if changed, err := s.recordRuns(t.Context(), []contracts.CIObservation{run}); err != nil || !changed {
		t.Fatalf("restore the App: changed %v, %v", changed, err)
	}
	after, written := recordRunsStored(t, s)
	if written <= revision || after.Checks["build"].AppID != run.AppID {
		t.Fatalf("the App was not written: revision %d -> %d, check %+v", revision, written, after.Checks["build"])
	}
	if after.Generation != before.Generation || !reflect.DeepEqual(after.Claim, before.Claim) || after.LastEventAt != before.LastEventAt || after.Hash() != before.Hash() {
		t.Fatalf("restoring the App moved settlement or quiet period: before %+v, after %+v", before, after)
	}
}

func TestOnlyRearmingChangesReArmASettledHead(t *testing.T) {
	for _, tc := range []struct {
		name   string
		rearms bool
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
	} {
		t.Run(tc.name, func(t *testing.T) {
			conn, cleanup := connectNATS(t)
			defer cleanup()
			fake := stampFake()
			s := openStampingStore(t, conn, fake)
			h := head{recordRunsOwner, recordRunsRepo, recordRunsNumber, recordRunsSHA}
			run := recordRunsCheck("build", 1, "completed", "success", "2026-11-22T00:05:00Z")
			putRecord(t, s, h, func(st *State) {
				st.Checks = map[string]Check{"build": {Name: run.CheckName, CheckRunID: 1, URL: run.URL, Status: run.Status, Conclusion: run.Conclusion, ObservedAt: run.ObservedAt}}
				st.Suites = map[string]Suite{"suite": {ID: "suite", AppID: "15368", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-22T00:05:00Z"}}
				st.Statuses = map[string]Status{"ci/x": {Context: "ci/x", State: "success", CreatedAt: "2026-11-22T00:05:00Z"}}
				st.LastEventAt = fake.Now().UnixMilli()
				st.SettledEmitted = true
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
				if changed, err := s.recordRuns(t.Context(), []contracts.CIObservation{run}); err != nil || !changed {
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
				if changed, err := s.recordSuite(t.Context(), suite); err != nil || !changed {
					t.Fatalf("record the suite: changed %v, %v", changed, err)
				}
			case "a status in a new state", "a new status context", "a status newer in the same state":
				status := h.status("ci/x", "success", "2026-11-22T00:06:00Z")
				if tc.name == "a status in a new state" {
					status.State = "failure"
				} else if tc.name == "a new status context" {
					status.Context = "ci/y"
				}
				if changed, err := s.recordStatus(t.Context(), status); err != nil || !changed {
					t.Fatalf("record the status: changed %v, %v", changed, err)
				}
			default:
				t.Fatalf("unknown row %q", tc.name)
			}
			after, _ := recordRunsStored(t, s)
			if tc.rearms {
				if after.SettledEmitted || after.Generation != before.Generation+1 || after.LastEventAt != fake.Now().UnixMilli() {
					t.Fatalf("the change did not re-arm: before %+v, after %+v", before, after)
				}
			} else if !after.SettledEmitted || after.Generation != before.Generation || after.LastEventAt != before.LastEventAt {
				t.Fatalf("the non-rearming write moved settlement or quiet period: before %+v, after %+v", before, after)
			}
		})
	}
}

// A coalesced failure and success restore the snapshot before sealRecord compares it with the
// stored hash. The failure re-arms the settled head even though that final comparison sees no
// change. The held write restores only an ordinary run's App, so it re-arms nothing first.
func TestACoalescedReturnToTheSameSnapshotReArmsTheSettledHead(t *testing.T) {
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
			})
			before := getRecord(t, s, h.key())
			if !before.state.SettledEmitted {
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
			if restored.Checks["build"].AppID != run.AppID || restored.Hash() != before.state.Hash() || !restored.SettledEmitted ||
				restored.Generation != before.state.Generation || restored.LastEventAt != before.state.LastEventAt {
				t.Fatalf("the held App-only write moved settlement or quiet period: before %+v, restored %+v", before.state, restored)
			}
			after := getRecord(t, s, h.key())
			if after.revision <= before.revision || after.state.Hash() != before.state.Hash() || after.state.Checks["build"].AppID != run.AppID {
				t.Fatalf("the durable record did not restore the original snapshot with its App: before %+v, after %+v", before, after)
			}
			if after.state.SettledEmitted ||
				after.state.Generation != before.state.Generation+1 || after.state.LastEventAt != s.clock.Now().UnixMilli() {
				t.Fatalf("the coalesced return did not re-arm: before %+v, after %+v", before.state, after.state)
			}
		})
	}
}

func TestSealRecordAdvancesTheGenerationWhenAnExistingSnapshotMoves(t *testing.T) {
	for _, tc := range []struct {
		name                             string
		existing, moved, generationMoved bool
	}{
		{"a moved snapshot advances the generation", true, true, false},
		{"a moved snapshot keeps an already advanced generation", true, true, true},
		{"an unchanged snapshot keeps its generation", true, false, false},
		{"a new record keeps its fields", false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := State{Owner: recordRunsOwner, Repo: recordRunsRepo, Number: recordRunsNumber, SHA: recordRunsSHA, Generation: 7, Checks: map[string]Check{"build": {Name: "build", CheckRunID: 1, Status: "completed", Conclusion: "success"}}}
			hash := st.Hash()
			if tc.moved {
				delete(st.Checks, "build")
			}
			if tc.generationMoved {
				st.Generation++
			}
			raw, err := sealRecord(recordRunsKey, &st, tc.existing, hash, 7)
			if err != nil {
				t.Fatalf("seal the record: %v", err)
			}
			var written State
			if err := json.Unmarshal(raw, &written); err != nil {
				t.Fatalf("decode the sealed record: %v", err)
			}
			wantGeneration := uint64(7)
			if tc.existing && tc.moved {
				wantGeneration = 8
			}
			if written.Generation != wantGeneration {
				t.Fatalf("sealed generation %d; want %d", written.Generation, wantGeneration)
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
