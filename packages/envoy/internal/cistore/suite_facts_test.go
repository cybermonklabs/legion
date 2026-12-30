package cistore

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

func suiteRun(name string, id uint64, appID, suite string) contracts.CIObservation {
	run := recordRunsCheck(name, id, "completed", "success", "2026-12-10T23:09:44Z")
	run.AppID, run.SuiteID = appID, suite
	run.StartedAt, run.CompletedAt = "2026-12-10T23:05:01Z", "2026-12-10T23:09:44Z"
	return run
}

func suiteEvent(suite string, attempt int, startedAt string) contracts.SuiteEventObservation {
	return contracts.SuiteEventObservation{
		Owner: recordRunsOwner, Repo: recordRunsRepo, Number: recordRunsNumber, SHA: recordRunsSHA,
		SuiteID: suite, Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: "48668129440",
		Attempt: attempt, RunStartedAt: startedAt,
	}
}

// A record holds every suite where each GitHub Actions suite of a run in Checks or in Runs has its
// facts or the listed mark: a suite of another App needs neither, and an Actions run that names no
// suite fails it, since no fact of its suite can be found.
func TestARecordHoldsEverySuiteOnlyWithEachActionsSuitesFactsOrListing(t *testing.T) {
	t.Parallel()
	actions := Check{Name: "test", CheckRunID: 2, AppID: contracts.GithubActionsAppID, SuiteID: "100"}
	older := Check{Name: "test", CheckRunID: 1, AppID: contracts.GithubActionsAppID, SuiteID: "200"}
	other := Check{Name: "CodeQL", CheckRunID: 3, AppID: "57789", SuiteID: "300"}
	known := SuiteFacts{Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: "9", Attempts: []Attempt{{Number: 1}}}
	for _, tc := range []struct {
		name  string
		facts map[string]SuiteFacts
		runs  map[string][]Check
		check Check
		holds bool
	}{
		{"each Actions suite known", map[string]SuiteFacts{"100": known, "200": known}, map[string][]Check{"test": {older}}, actions, true},
		{"a suite listed with no facts", map[string]SuiteFacts{"100": known, "200": {Listed: true}}, map[string][]Check{"test": {older}}, actions, true},
		{"the suite of a run in Runs lacking", map[string]SuiteFacts{"100": known}, map[string][]Check{"test": {older}}, actions, false},
		{"the suite of the run in Checks lacking", map[string]SuiteFacts{"200": known}, map[string][]Check{"test": {older}}, actions, false},
		{"a suite held with no facts and no mark", map[string]SuiteFacts{"100": known, "200": {}}, map[string][]Check{"test": {older}}, actions, false},
		{"an Actions run that names no suite", map[string]SuiteFacts{"100": known}, nil, Check{Name: "test", CheckRunID: 2, AppID: contracts.GithubActionsAppID}, false},
		{"a suite of another App", nil, nil, other, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := State{Checks: map[string]Check{tc.check.Name: tc.check}, Runs: tc.runs, SuiteFacts: tc.facts}
			if got := st.HoldsEverySuite(); got != tc.holds {
				t.Fatalf("HoldsEverySuite of %+v = %v, want %v", st, got, tc.holds)
			}
		})
	}
}

// A workflow_run delivery folds its suite's facts into the record of the pull request it lists:
// the workflow file, cut to 1,000 bytes on a UTF-8 boundary, the event, the run's id and the
// attempt with its start. Facts that change no run's standing move neither the listener's settlement
// nor its quiet period, and a delivery whose facts the record holds writes nothing.
func TestAWorkflowRunFoldsItsSuitesFactsIntoTheRecord(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	s := openStore(t, conn, WithClock(stampsOn(t, fake)))
	ctx := context.Background()
	if _, err := s.Record(ctx, suiteRun("test", 7, contracts.GithubActionsAppID, "131569172323")); err != nil {
		t.Fatalf("record the run: %v", err)
	}
	before, _ := recordRunsStored(t, s)
	if before.HoldsEverySuite() {
		t.Fatalf("a record with no facts of its run's suite holds every suite: %+v", before)
	}
	fake.Advance(time.Minute)
	long := ".github/workflows/" + strings.Repeat("a", 981) + "é.yaml"
	delivery := suiteEvent("131569172323", 1, "2026-12-10T23:00:35Z")
	delivery.Path = long
	if decision, err := s.RecordSuiteEvent(ctx, delivery); err != nil || decision != DecisionNew {
		t.Fatalf("fold the delivery: decision %q, error %v, want new", decision, err)
	}
	after, revision := recordRunsStored(t, s)
	want := SuiteFacts{Path: long[:999], Event: "pull_request", RunID: "48668129440", Attempts: []Attempt{{Number: 1, StartedAt: "2026-12-10T23:00:35Z"}}}
	if got := after.SuiteFacts["131569172323"]; !reflect.DeepEqual(got, want) {
		t.Fatalf("the record's facts of the suite = %+v, want %+v", got, want)
	}
	if !after.HoldsEverySuite() {
		t.Fatalf("a record holding its run's suite's facts does not hold every suite: %+v", after)
	}
	if after.Hash() != before.Hash() || after.Generation != before.Generation || after.LastEventAt != before.LastEventAt {
		t.Fatalf("the fold moved the settlement or the quiet period: before %+v, after %+v", before, after)
	}
	if decision, err := s.RecordSuiteEvent(ctx, delivery); err != nil || decision != DecisionRepeat {
		t.Fatalf("fold the delivery again: decision %q, error %v, want repeat", decision, err)
	}
	if _, again := recordRunsStored(t, s); again != revision {
		t.Fatalf("a delivery whose facts the record holds wrote the record: revision %d -> %d", revision, again)
	}
}

func TestAFoldOfSuiteFactsLeavesASettledRecordSettled(t *testing.T) {
	t.Parallel()
	st := &State{Checks: map[string]Check{"test": {Name: "test", CheckRunID: 7, AppID: contracts.GithubActionsAppID, SuiteID: "100", Status: "completed", Conclusion: "success"}}}
	st.SettledEmitted, st.SettledHash = true, st.Hash()
	generation := st.Generation
	if changed, _ := applySuiteEvent(st, suiteEvent("100", 1, "2026-12-10T23:00:35Z")); !changed {
		t.Fatal("the fold of a suite the record lacks changed nothing")
	}
	if !st.SettledEmitted || st.SettledHash == "" || st.Generation != generation {
		t.Fatalf("the record is settled %t at %q, generation %d, want it settled at generation %d", st.SettledEmitted, st.SettledHash, st.Generation, generation)
	}
}

// An attempt keeps the first start any write gave it: each action of one attempt (requested,
// in_progress, completed) keeps the first start, a second attempt adds its own and keeps the
// first's, attempt 2 before attempt 1 leaves both, a delivery with no start records its attempt
// with none and a later start sets it, and the record keeps the newest 100 attempts.
func TestAnAttemptKeepsItsFirstStart(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	ctx := context.Background()
	fold := func(suite string, attempt int, startedAt string) []Attempt {
		t.Helper()
		if _, err := s.RecordSuiteEvent(ctx, suiteEvent(suite, attempt, startedAt)); err != nil {
			t.Fatalf("fold attempt %d of suite %s: %v", attempt, suite, err)
		}
		st, _ := recordRunsStored(t, s)
		return st.SuiteFacts[suite].Attempts
	}
	check := func(what string, got []Attempt, want ...Attempt) {
		t.Helper()
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("%s: attempts %+v, want %+v", what, got, want)
		}
	}
	first := Attempt{Number: 1, StartedAt: "2026-12-10T23:00:35Z"}
	check("requested", fold("1", 1, first.StartedAt), first)
	check("completed with another start", fold("1", 1, "2026-12-10T23:00:40Z"), first)
	second := Attempt{Number: 2, StartedAt: "2026-12-10T23:21:56Z"}
	check("the second attempt", fold("1", 2, second.StartedAt), first, second)

	check("attempt 2 first", fold("2", 2, second.StartedAt), second)
	check("then attempt 1", fold("2", 1, first.StartedAt), first, second)

	check("no start", fold("3", 1, ""), Attempt{Number: 1})
	check("a later start", fold("3", 1, first.StartedAt), first)

	for n := 1; n <= 101; n++ {
		fold("4", n, fmt.Sprintf("2026-12-11T%02d:%02d:00Z", n/60, n%60))
	}
	kept := fold("4", 1, "2026-12-11T00:01:00Z")
	if len(kept) != 100 || kept[0].Number != 2 || kept[99].Number != 101 {
		t.Fatalf("after 101 attempts the record keeps %d, from %+v to %+v; want the newest 100, 2 to 101", len(kept), kept[0], kept[len(kept)-1])
	}
}

// A listing of the head's workflow runs writes each run's facts, an attempt keeping the start the
// record holds, and holds as listed with no facts each GitHub Actions suite of the record's runs
// that it did not give, and each suite the caller names of the check runs the same read writes,
// which the record holds no run of yet; so the record holds every suite. A suite of another App is
// never listed, and a suite whose facts the record holds is not marked. A later delivery of a
// listed suite fills it and takes the mark away.
func TestAListingOfWorkflowRunsHoldsEachSuiteItDidNotGiveAsListed(t *testing.T) {
	t.Parallel()
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	ctx := context.Background()
	h := contracts.CIHead{Owner: recordRunsOwner, Repo: recordRunsRepo, Number: recordRunsNumber, SHA: recordRunsSHA}
	for _, run := range []contracts.CIObservation{
		suiteRun("test", 7, contracts.GithubActionsAppID, "100"),
		suiteRun("lint", 8, contracts.GithubActionsAppID, "200"),
		suiteRun("CodeQL", 9, "57789", "300"),
	} {
		if _, err := s.Record(ctx, run); err != nil {
			t.Fatalf("record %s: %v", run.CheckName, err)
		}
	}
	if _, err := s.RecordSuiteEvent(ctx, suiteEvent("100", 1, "2026-12-10T23:00:35Z")); err != nil {
		t.Fatalf("fold the delivery: %v", err)
	}
	listed := suiteEvent("100", 1, "2026-12-10T23:00:59Z")
	if changed, err := writer.RecordWorkflowRuns(ctx, h, []contracts.SuiteEventObservation{listed}, []string{"100", "400"}); err != nil || !changed {
		t.Fatalf("RecordWorkflowRuns = %v, %v; want a change", changed, err)
	}
	st, _ := recordRunsStored(t, s)
	if got := st.SuiteFacts["100"].Attempts; !reflect.DeepEqual(got, []Attempt{{Number: 1, StartedAt: "2026-12-10T23:00:35Z"}}) {
		t.Errorf("the listed suite's attempts = %+v, want attempt 1 keeping its first start", got)
	}
	if got := st.SuiteFacts["200"]; !reflect.DeepEqual(got, SuiteFacts{Listed: true}) {
		t.Errorf("the Actions suite the listing did not give = %+v, want listed with no facts", got)
	}
	if got, ok := st.SuiteFacts["300"]; ok {
		t.Errorf("the suite of another App = %+v, want none", got)
	}
	if got := st.SuiteFacts["400"]; !reflect.DeepEqual(got, SuiteFacts{Listed: true}) {
		t.Errorf("the named suite of the read's runs the listing did not give = %+v, want listed with no facts", got)
	}
	if !st.HoldsEverySuite() || !st.HoldsSuite("200") || st.SuiteFacts["200"].Known() {
		t.Fatalf("the record after the listing = %+v, want every suite held, 200 listed with no facts", st)
	}
	if _, err := s.RecordSuiteEvent(ctx, suiteEvent("200", 1, "2026-12-10T23:01:00Z")); err != nil {
		t.Fatalf("fold the late delivery: %v", err)
	}
	st, _ = recordRunsStored(t, s)
	if got := st.SuiteFacts["200"]; got.Listed || !got.Known() {
		t.Fatalf("the listed suite after its delivery = %+v, want its facts and no mark", got)
	}
	other := listed
	other.Number = "43"
	if _, err := writer.RecordWorkflowRuns(ctx, h, []contracts.SuiteEventObservation{other}, nil); err == nil {
		t.Fatal("RecordWorkflowRuns took a run of another pull request's head")
	}
}

func TestWorkflowNamesSurviveOmissionAndStateMergeWithoutRearm(t *testing.T) {
	t.Parallel()
	r, h := newMissedRig(t), missedHead(99)
	recordWorkflowDelivery(t, r, h, "501", "experiment-tests", 701, 1)
	r.record(actionsRun(h, "test", 101, "501", "2026-11-19T15:30:00Z", "2026-11-19T15:35:00Z"),
		completedSuite(h, "501", 1, "2026-11-19T15:37:00Z"))
	if got := r.settle(h); got != 1 {
		t.Fatalf("initial workflow published %d settlements, want 1", got)
	}
	before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	withoutName := contracts.SuiteEventObservation{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, SuiteID: "501",
		Path: ".github/workflows/experiment-tests.yaml", Event: "pull_request", RunID: "701", Attempt: 1,
	}
	if _, err := r.store.RecordSuiteEvent(t.Context(), withoutName); err != nil {
		t.Fatal(err)
	}
	after := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if after.SuiteFacts["501"].Name != "experiment-tests" || after.Hash() != before.Hash() ||
		after.Generation != before.Generation || after.LastEventAt != before.LastEventAt || !after.SettledEmitted {
		t.Fatalf("omitting workflow name lost it or rearmed: before %+v after %+v", before, after)
	}
	withoutLabel := before
	withoutLabel.SuiteFacts = map[string]SuiteFacts{"501": {
		Path: ".github/workflows/experiment-tests.yaml", Event: "pull_request", RunID: "701",
		Attempts: []Attempt{{Number: 1}},
	}}
	for _, states := range [][]State{{before, withoutLabel}, {withoutLabel, before}} {
		if merged := MergeStates(states...); merged.SuiteFacts["501"].Name != "experiment-tests" {
			t.Fatalf("state merge dropped supplied name: %+v", merged.SuiteFacts)
		}
	}
}

func TestSuiteEventDecisionsExcludeMarkOnlyAndSkippedFacts(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	delivery := suiteEvent("100", 1, "2026-12-10T23:00:35Z")
	h := head{delivery.Owner, delivery.Repo, delivery.Number, delivery.SHA}
	putRecord(t, s, h, func(st *State) {
		st.SuiteFacts = map[string]SuiteFacts{"100": {
			Path: delivery.Path, Event: delivery.Event, RunID: delivery.RunID,
			Attempts: []Attempt{{Number: 1, StartedAt: delivery.RunStartedAt}},
		}}
		st.RepositoryID, st.RepositoryNodeID = "100", "R_initial"
	})
	before := getRecord(t, s, h.key())
	delivery.Repository = contracts.RepositoryIDs{ID: "200", NodeID: "R_delivered"}
	if decision, err := s.RecordSuiteEvent(t.Context(), delivery); err != nil || decision != DecisionRepeat {
		t.Fatalf("mark-only delivery: decision %q, error %v, want repeat", decision, err)
	}
	marked := getRecord(t, s, h.key())
	if marked.revision == before.revision || !marked.state.Webhook || marked.state.RepositoryID != "200" || marked.state.RepositoryNodeID != "R_delivered" {
		t.Fatalf("mark-only delivery did not preserve its metadata write: before %+v, after %+v", before, marked)
	}
	delivery.Repository = contracts.RepositoryIDs{ID: "300", NodeID: "R_repeated"}
	if decision, err := s.RecordSuiteEvent(t.Context(), delivery); err != nil || decision != DecisionRepeat {
		t.Fatalf("identity-only repeat: decision %q, error %v, want repeat", decision, err)
	}
	if repeated := getRecord(t, s, h.key()); repeated.revision != marked.revision || repeated.state.RepositoryID != "200" {
		t.Fatalf("repository identity alone wrote the record: before %+v, after %+v", marked, repeated)
	}
	delivery.Attempt = 2
	if decision, err := s.RecordSuiteEvent(t.Context(), delivery); err != nil || decision != DecisionTransition {
		t.Fatalf("changed attempt: decision %q, error %v, want transition", decision, err)
	}
	for _, invalid := range []contracts.SuiteEventObservation{
		{Owner: h.owner, Repo: h.repo, Number: "43", SHA: h.sha, Event: "pull_request"},
		{Owner: h.owner, Repo: h.repo, Number: "44", SHA: h.sha, SuiteID: "100"},
	} {
		if decision, err := s.RecordSuiteEvent(t.Context(), invalid); err != nil || decision != "" {
			t.Fatalf("invalid suite facts %+v: decision %q, error %v, want no contribution", invalid, decision, err)
		}
		st := getRecord(t, s, Key(invalid.Owner, invalid.Repo, invalid.Number, invalid.SHA)).state
		if !st.Webhook || len(st.SuiteFacts) != 0 {
			t.Fatalf("invalid facts changed legacy marking behavior: %+v", st)
		}
	}
}

func TestSuiteEventDecisionComesFromTheAcceptedRetry(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	delivery := suiteEvent("100", 2, "2026-12-10T23:00:35Z")
	h := head{delivery.Owner, delivery.Repo, delivery.Number, delivery.SHA}
	putRecord(t, s, h, func(st *State) { st.Webhook = true })
	calls := 0
	s.casHook = func(key string) {
		if key != h.key() {
			return
		}
		calls++
		if calls != 1 {
			return
		}
		if changed, err := writer.RecordWorkflowRuns(t.Context(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, []contracts.SuiteEventObservation{delivery}, nil); err != nil || !changed {
			t.Fatalf("concurrent suite facts: changed=%t error=%v", changed, err)
		}
	}
	decision, err := s.RecordSuiteEvent(t.Context(), delivery)
	if err != nil || decision != DecisionRepeat || calls != 1 {
		t.Fatalf("suite delivery after concurrent facts answered %q, %v after %d CAS attempts, want repeat after the rejected new attempt", decision, err, calls)
	}
	if got := getRecord(t, s, h.key()).state.SuiteFacts["100"]; len(got.Attempts) != 1 || got.Attempts[0].Number != 2 {
		t.Fatalf("accepted retry lost suite facts: %+v", got)
	}
}

func TestHeldSuiteFactsRefuseABoundedHeadAndKeepCompletedRecords(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	first := head{"acme", "widgets", "7", heldCommit}
	bounded := head{"acme", "widgets", "8", heldCommit}
	putRecord(t, s, first, func(*State) {})
	putRecord(t, s, bounded, func(st *State) {
		st.SuiteFacts = map[string]SuiteFacts{"padding": {Event: strings.Repeat("x", maxRecordBytes)}}
	})
	observation := contracts.SuiteEventObservation{
		Owner: first.owner, Repo: first.repo, SHA: first.sha, SuiteID: "9021", Event: "pull_request", Attempt: 2,
	}
	records, err := s.RecordSuiteEventHeld(t.Context(), observation)
	want := []HeldRecord{{CIHead: contracts.CIHead{Owner: first.owner, Repo: first.repo, Number: first.number, SHA: first.sha}, Decision: DecisionNew, Changed: true}}
	if !errors.Is(err, bus.ErrTooLarge) || !slices.Equal(records, want) {
		t.Fatalf("held suite beside a bounded head answered %+v, %v, want %+v beside ErrTooLarge", records, err, want)
	}
	if facts := getRecord(t, s, first.key()).state.SuiteFacts["9021"]; facts.Event != "pull_request" {
		t.Fatalf("the completed head lost its suite facts: %+v", facts)
	}
	if st := getRecord(t, s, bounded.key()).state; !st.Overflowed || st.SuiteFacts["9021"].Event != "" {
		t.Fatalf("bounded head accepted refused suite facts or lost its overflow marker: %+v", st)
	}
}
