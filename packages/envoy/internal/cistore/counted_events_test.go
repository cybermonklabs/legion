package cistore

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
)

// The suites of the counted-event tests: a pull_request workflow run's, a workflow_dispatch run's
// of the same head, and a push run's.
const (
	prSuite       = "135000000001"
	dispatchSuite = "135000000002"
	pushSuite     = "135000000003"
)

// countedHead is the pull request head of acme/widgets number the counted-event tests record.
func countedHead(number string) head {
	return head{"acme", "widgets", number, "a368687e0000000000000000000000000000beef"}
}

// run is a GitHub Actions check run of h in suite.
func (h head) run(name string, id uint64, suite, status, conclusion, observedAt string) contracts.CIObservation {
	observation := h.check(name, id, status, conclusion, observedAt)
	observation.SuiteID, observation.AppID = suite, contracts.GithubActionsAppID
	return observation
}

// suiteEvent is the workflow event of suite on h, as a workflow_run delivery names it.
func (h head) suiteEvent(suite, event string) contracts.SuiteEventObservation {
	return contracts.SuiteEventObservation{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, SuiteID: suite, Event: event}
}

// delivery is one webhook the listener records: a check run, or a suite's workflow event.
type delivery struct {
	what  string
	run   contracts.CIObservation
	event contracts.SuiteEventObservation
}

// deliver records d through s's webhook form, failing t when the record fails.
func (d delivery) deliver(t *testing.T, s *Store) {
	t.Helper()
	var err error
	if d.run.CheckName != "" {
		err = record(s, d.run)
	} else {
		err = recordFor(fmt.Sprintf("RecordSuiteEvent of suite %s (%s) to return", d.event.SuiteID, d.event.Event), func() error {
			return s.RecordSuiteEvent(context.Background(), d.event)
		})
	}
	if err != nil {
		t.Fatalf("deliver %s: %v", d.what, err)
	}
}

// apply folds d into st by the rule the store writes it by, on s's clock.
func (d delivery) apply(s *Store, st *State) bool {
	if d.run.CheckName != "" {
		return s.applyCheckRun(st, d.run)
	}
	return s.applySuiteEvent(st, d.event)
}

// dispatchedOverFailure is the four deliveries of one pull request's ci-ok, on h, as GitHub sent
// them for a head whose pull_request run failed: that run's failure, 136722779787, a
// workflow_dispatch run's success, 136723497213, whose id is higher, and the workflow events of
// their two suites.
func dispatchedOverFailure(h head) []delivery {
	return []delivery{
		{what: "the pull_request run's failure", run: h.run("ci-ok", 136722779787, prSuite, "completed", "failure", "2026-11-21T10:00:00Z")},
		{what: "the workflow_dispatch run's success", run: h.run("ci-ok", 136723497213, dispatchSuite, "completed", "success", "2026-11-21T10:05:00Z")},
		{what: "the pull_request suite's event", event: h.suiteEvent(prSuite, "pull_request")},
		{what: "the workflow_dispatch suite's event", event: h.suiteEvent(dispatchSuite, "workflow_dispatch")},
	}
}

// orders is every order of n deliveries, each a permutation of their indexes.
func orders(n int) [][]int {
	if n == 0 {
		return [][]int{nil}
	}
	var all [][]int
	for _, rest := range orders(n - 1) {
		for at := 0; at <= len(rest); at++ {
			order := slices.Insert(slices.Clone(rest), at, n-1)
			all = append(all, order)
		}
	}
	return all
}

// candidates is every run st holds of every name: Checks and SuiteRuns.
func candidates(st State) []Check {
	var all []Check
	for _, check := range st.Checks {
		all = append(all, check)
	}
	for _, runs := range st.SuiteRuns {
		for _, run := range runs {
			all = append(all, run)
		}
	}
	return all
}

// normalized is st as JSON without what the order of its writes moves and nothing else: the head
// it is of, its last event, the mark's time and its generation.
func normalized(t *testing.T, st State) string {
	t.Helper()
	st.Owner, st.Repo, st.Number, st.SHA = "", "", "", ""
	st.LastEventAt, st.WebhookAt, st.Generation = 0, 0, 0
	raw, err := json.Marshal(st)
	if err != nil {
		t.Fatalf("encode the record: %v", err)
	}
	return string(raw)
}

// GitHub's rollup of a pull request whose pull_request run failed ci-ok reads ci-ok as failed: a
// workflow_dispatch run's success of the same head, with the higher id, is no check GitHub
// evaluates for the pull request. In every one of the 24 orders the listener can receive the four
// deliveries in, the record ends holding the failure as ci-ok, in the same bytes but for what the
// order of writes moves, and from the moment it knows the dispatched suite's event it holds no run
// of that suite, so the snapshot never takes the uncounted run: it ends as the snapshot of the
// failure alone.
func TestTheDispatchedRunNeverReplacesThePullRequestsRunInAnyOrder(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	all := orders(4)
	if len(all) != 24 {
		t.Fatalf("%d orders of four deliveries, want 24", len(all))
	}
	var first, firstHash string
	for i, order := range all {
		h := countedHead(fmt.Sprint(3513 + i))
		deliveries := dispatchedOverFailure(h)
		dispatchKnown := false
		var st State
		for _, j := range order {
			deliveries[j].deliver(t, s)
			dispatchKnown = dispatchKnown || deliveries[j].event.SuiteID == dispatchSuite
			st = getRecord(t, s, h.key()).state
			for _, run := range candidates(st) {
				if dispatchKnown && run.SuiteID == dispatchSuite {
					t.Fatalf("order %v: after %s the record holds the dispatched run %d: %+v", order, deliveries[j].what, run.CheckRunID, st)
				}
			}
		}
		if got := st.Checks["ci-ok"]; got.CheckRunID != 136722779787 || got.Conclusion != "failure" || got.SuiteID != prSuite {
			t.Fatalf("order %v: ci-ok is %+v, want the pull_request run's failure", order, got)
		}
		if i == 0 {
			first, firstHash = normalized(t, st), st.Hash()
			continue
		}
		if got := normalized(t, st); got != first {
			t.Fatalf("order %v left the record\n%s\nwhere the first order left\n%s", order, got, first)
		}
		if st.Hash() != firstHash {
			t.Fatalf("order %v left the snapshot %s, the first order %s", order, st.Hash(), firstHash)
		}
	}
	alone := State{Checks: map[string]Check{"ci-ok": {Name: "ci-ok", CheckRunID: 136722779787, Status: "completed", Conclusion: "failure"}}}
	if firstHash != alone.Hash() {
		t.Fatalf("the record's snapshot is %s, want %s, the snapshot of the failure alone", firstHash, alone.Hash())
	}
}

// A rerun is a higher-id run in the same counted suite, and it replaces the run of its name,
// whether the suite's event arrives before it or after. A higher-id run of another counted suite
// replaces it too, and the record keeps the lower run as its suite's candidate.
func TestAHigherRunOfACountedSuiteReplacesTheRunOfItsName(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	for i, tc := range []struct {
		name       string
		deliveries func(h head) []delivery
		suiteRuns  map[string]map[string]uint64
	}{
		{"a rerun after its suite's event", func(h head) []delivery {
			return []delivery{
				{what: "the event", event: h.suiteEvent(prSuite, "pull_request")},
				{what: "the failure", run: h.run("ci-ok", 100, prSuite, "completed", "failure", "2026-11-21T10:00:00Z")},
				{what: "the rerun", run: h.run("ci-ok", 200, prSuite, "completed", "success", "2026-11-21T10:05:00Z")},
			}
		}, nil},
		{"a rerun before its suite's event", func(h head) []delivery {
			return []delivery{
				{what: "the failure", run: h.run("ci-ok", 100, prSuite, "completed", "failure", "2026-11-21T10:00:00Z")},
				{what: "the rerun", run: h.run("ci-ok", 200, prSuite, "completed", "success", "2026-11-21T10:05:00Z")},
				{what: "the event", event: h.suiteEvent(prSuite, "pull_request")},
			}
		}, nil},
		{"a run of another counted suite", func(h head) []delivery {
			return []delivery{
				{what: "the pull_request suite's event", event: h.suiteEvent(prSuite, "pull_request")},
				{what: "the push suite's event", event: h.suiteEvent(pushSuite, "push")},
				{what: "the failure", run: h.run("ci-ok", 100, prSuite, "completed", "failure", "2026-11-21T10:00:00Z")},
				{what: "the push run", run: h.run("ci-ok", 200, pushSuite, "completed", "success", "2026-11-21T10:05:00Z")},
			}
		}, map[string]map[string]uint64{"ci-ok": {prSuite: 100}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := countedHead(fmt.Sprint(41 + i))
			for _, d := range tc.deliveries(h) {
				d.deliver(t, s)
			}
			st := getRecord(t, s, h.key()).state
			if got := st.Checks["ci-ok"]; got.CheckRunID != 200 || got.Conclusion != "success" {
				t.Fatalf("ci-ok is %+v, want the higher run 200", got)
			}
			got := map[string]map[string]uint64{}
			for name, runs := range st.SuiteRuns {
				got[name] = map[string]uint64{}
				for suite, run := range runs {
					got[name][suite] = uint64(run.CheckRunID)
				}
			}
			if len(got) != len(tc.suiteRuns) || !maps.EqualFunc(got, tc.suiteRuns, maps.Equal) {
				t.Fatalf("the record keeps the suites' runs %v, want %v", got, tc.suiteRuns)
			}
			if run, ok := st.CIRun("ci-ok", contracts.GithubActionsAppID); !ok || run.CheckRunID != 200 {
				t.Fatalf("CIRun(ci-ok, Actions) = %+v, %v; want run 200", run, ok)
			}
		})
	}
}

// settleCounted writes h's record back settled at its own snapshot, its last event a minute before
// fake's now, so the next write that changes it must re-arm it, and answers the record.
func settleCounted(t *testing.T, s *Store, h head, fake interface{ Now() time.Time }) storedRecord {
	t.Helper()
	recorded := getRecord(t, s, h.key()).state
	putRecord(t, s, h, func(st *State) {
		*st = recorded
		st.SettledEmitted = true
		st.EmittedCount = 1
		st.SettledHash = recorded.Hash()
		st.LastEventAt = fake.Now().Add(-time.Minute).UnixMilli()
	})
	return getRecord(t, s, h.key())
}

// A run of a suite whose event the record does not know counts, as GitHub may never name the
// event. Once the suite's event says workflow_dispatch, its run stops deciding the check, the
// pull_request run of the name stands again, and that is a change of the head's CI: it re-arms the
// settled record, clears its settled hash and restarts its quiet period. An event of a counted
// suite removes nothing, and is written with no re-arm.
func TestARunOfAnUnknownSuiteCountsUntilItsEventSaysWorkflowDispatch(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	s := openStore(t, conn, WithClock(stampsOn(t, fake)))
	h := countedHead("45")
	for _, d := range []delivery{
		{what: "the pull_request suite's event", event: h.suiteEvent(prSuite, "pull_request")},
		{what: "the failure", run: h.run("ci-ok", 100, prSuite, "completed", "failure", "2026-11-21T10:00:00Z")},
		{what: "the dispatched success", run: h.run("ci-ok", 200, dispatchSuite, "completed", "success", "2026-11-21T10:05:00Z")},
	} {
		d.deliver(t, s)
	}
	if got := getRecord(t, s, h.key()).state.Checks["ci-ok"]; got.CheckRunID != 200 {
		t.Fatalf("ci-ok is %+v, want the run of the suite whose event is unknown, 200", got)
	}
	settled := settleCounted(t, s, h, fake)
	fake.Advance(time.Second)

	delivery{what: "the push suite's event", event: h.suiteEvent(pushSuite, "push")}.deliver(t, s)
	quiet := getRecord(t, s, h.key())
	if quiet.revision == settled.revision || quiet.state.SuiteEvents[pushSuite] != "push" {
		t.Fatalf("the push suite's event was not written: %+v", quiet.state)
	}
	if !quiet.state.SettledEmitted || quiet.state.Generation != settled.state.Generation || quiet.state.LastEventAt != settled.state.LastEventAt ||
		quiet.state.SettledHash != settled.state.SettledHash {
		t.Fatalf("an event that removed nothing re-armed the record: before %+v, after %+v", settled.state, quiet.state)
	}

	delivery{what: "the dispatched suite's event", event: h.suiteEvent(dispatchSuite, "workflow_dispatch")}.deliver(t, s)
	st := getRecord(t, s, h.key()).state
	if got := st.Checks["ci-ok"]; got.CheckRunID != 100 || got.Conclusion != "failure" || st.SuiteRuns != nil {
		t.Fatalf("ci-ok is %+v beside suite runs %+v, want the pull_request run's failure alone", got, st.SuiteRuns)
	}
	if st.SettledEmitted || st.SettledHash != "" || st.Generation != settled.state.Generation+1 || st.LastEventAt != fake.Now().UnixMilli() {
		t.Fatalf("the dispatched suite's event did not re-arm the record: before %+v, after %+v", settled.state, st)
	}
}

// A run of a suite the record knows is uncounted changes nothing while it runs: the record is not
// written, so its last event, generation and settlement stand, and it holds nothing back. Neither
// does that suite's own check_suite delivery.
func TestARunningRunOfAnUncountedSuiteChangesNothing(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	fake := standingFake()
	s := openStore(t, conn, WithClock(stampsOn(t, fake)))
	h := countedHead("46")
	for _, d := range []delivery{
		{what: "the pull_request suite's event", event: h.suiteEvent(prSuite, "pull_request")},
		{what: "the success", run: h.run("ci-ok", 100, prSuite, "completed", "success", "2026-11-21T10:00:00Z")},
		{what: "the dispatched suite's event", event: h.suiteEvent(dispatchSuite, "workflow_dispatch")},
	} {
		d.deliver(t, s)
	}
	settled := settleCounted(t, s, h, fake)
	fake.Advance(time.Second)
	for _, observation := range []contracts.CIObservation{
		h.run("ci-ok", 300, dispatchSuite, "in_progress", "", "2026-11-21T10:06:00Z"),
		h.run("dispatch-browser", 301, dispatchSuite, "queued", "", "2026-11-21T10:06:00Z"),
		h.suite(dispatchSuite, "in_progress", "", "2026-11-21T10:06:00Z"),
	} {
		if err := record(s, observation); err != nil {
			t.Fatalf("record %+v: %v", observation, err)
		}
	}
	after := getRecord(t, s, h.key())
	if after.revision != settled.revision {
		t.Fatalf("the uncounted suite's running run wrote the record (revision %d to %d): %+v", settled.revision, after.revision, after.state)
	}
	if !SettlementReady(after.state) || waitsOnAnEnd(after.state) {
		t.Fatalf("the record is held by the uncounted suite: %+v", after.state)
	}
}

// A record written before the record kept suites can hold the workflow_dispatch run as the check,
// with no suite. A read of the head, which writes its runs with their suites and their suites'
// events, in either order, repairs it: the dispatched run is the legacy run of the same id, it is
// of an uncounted suite, and the pull_request run's failure stands.
func TestAReadRepairsALegacyRecordOfAnUncountedRun(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	for i, eventsFirst := range []bool{false, true} {
		t.Run(fmt.Sprintf("events first %v", eventsFirst), func(t *testing.T) {
			h := countedHead(fmt.Sprint(47 + i))
			putRecord(t, s, h, func(st *State) {
				st.Checks = map[string]Check{"ci-ok": {Name: "ci-ok", CheckRunID: 136723497213, AppID: contracts.GithubActionsAppID,
					URL: "https://example-host/runs/136723497213", Status: "completed", Conclusion: "success", ObservedAt: "2026-11-21T10:05:00Z"}}
			})
			runs := []contracts.CIObservation{
				h.run("ci-ok", 136722779787, prSuite, "completed", "failure", "2026-11-21T10:00:00Z"),
				h.run("ci-ok", 136723497213, dispatchSuite, "completed", "success", "2026-11-21T10:05:00Z"),
			}
			events := []contracts.SuiteEventObservation{h.suiteEvent(prSuite, "pull_request"), h.suiteEvent(dispatchSuite, "workflow_dispatch")}
			writes := []func() (bool, error){
				func() (bool, error) { return writer.RecordRuns(t.Context(), runs) },
				func() (bool, error) { return writer.RecordSuiteEvents(t.Context(), events) },
			}
			if eventsFirst {
				slices.Reverse(writes)
			}
			for _, write := range writes {
				if changed, err := write(); err != nil || !changed {
					t.Fatalf("the read's write: changed %v, %v", changed, err)
				}
			}
			st := getRecord(t, s, h.key()).state
			if got := st.Checks["ci-ok"]; got.CheckRunID != 136722779787 || got.Conclusion != "failure" || got.SuiteID != prSuite || st.SuiteRuns != nil {
				t.Fatalf("ci-ok is %+v beside suite runs %+v, want the pull_request run's failure alone", got, st.SuiteRuns)
			}
			if want := map[string]string{prSuite: "pull_request", dispatchSuite: "workflow_dispatch"}; !maps.Equal(st.SuiteEvents, want) {
				t.Fatalf("the record keeps the events %v, want %v", st.SuiteEvents, want)
			}
		})
	}
}

// A writer records the events of one head's suites in one write, and answers whether it changed
// the record; HeadRecord answers each event it holds, and no event for a suite it holds none of.
// Events of two heads are refused before anything is read, and no event is no write.
func TestAWriterRecordsTheEventsOfAHeadsSuites(t *testing.T) {
	conn, cleanup := connectNATS(t)
	defer cleanup()
	s := openStore(t, conn)
	writer := dispatchWriter(t, conn)
	h := countedHead("49")
	events := []contracts.SuiteEventObservation{h.suiteEvent(prSuite, "pull_request"), h.suiteEvent(dispatchSuite, "workflow_dispatch")}
	if changed, err := writer.RecordSuiteEvents(t.Context(), events); err != nil || !changed {
		t.Fatalf("RecordSuiteEvents = %v, %v; want a change", changed, err)
	}
	revision := getRecord(t, s, h.key()).revision
	if changed, err := writer.RecordSuiteEvents(t.Context(), events); err != nil || changed {
		t.Fatalf("RecordSuiteEvents of events the record holds = %v, %v; want no change", changed, err)
	}
	if again := getRecord(t, s, h.key()).revision; again != revision {
		t.Fatalf("events the record holds moved its revision from %d to %d", revision, again)
	}
	read, err := writer.ReadHead(h.owner, h.repo, h.number, h.sha)
	if err != nil {
		t.Fatalf("read the head: %v", err)
	}
	for suite, want := range map[string]string{prSuite: "pull_request", dispatchSuite: "workflow_dispatch"} {
		if event, known := read.SuiteEvent(suite); !known || event != want {
			t.Fatalf("SuiteEvent(%s) = %q, %v; want %q", suite, event, known, want)
		}
	}
	if event, known := read.SuiteEvent(pushSuite); known || event != "" {
		t.Fatalf("SuiteEvent of a suite the record holds no event of = %q, %v; want none", event, known)
	}

	other := countedHead("50")
	other.sha = strings.Repeat("b", 40)
	if changed, err := writer.RecordSuiteEvents(t.Context(), []contracts.SuiteEventObservation{h.suiteEvent(pushSuite, "push"), other.suiteEvent(pushSuite, "push")}); err == nil || changed {
		t.Fatalf("RecordSuiteEvents of two heads = %v, %v; want a refusal", changed, err)
	}
	if found, _, err := writer.HasRecord(t.Context(), other.owner, other.repo, other.number, other.sha); err != nil || found {
		t.Fatalf("a refused write left a record of the other head (%v, %v)", found, err)
	}
	if changed, err := writer.RecordSuiteEvents(t.Context(), nil); err != nil || changed {
		t.Fatalf("RecordSuiteEvents of no event = %v, %v; want no write", changed, err)
	}
}

// A run is one run whichever of its writers named its suite: an observation that names no suite,
// of the id of a run the record holds in a suite, meets that run in its suite, so a copy of it
// changes nothing and its newer state replaces it there, never standing beside it as a second
// candidate.
func TestARunNamingNoSuiteIsTheRunOfItsIdInItsSuite(t *testing.T) {
	s := &Store{clock: clock.Real()}
	h := countedHead("53")
	st := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
	running := h.run("ci-ok", 100, prSuite, "in_progress", "", "2026-11-21T10:00:00Z")
	if !s.applyCheckRun(&st, running) {
		t.Fatal("the run changed nothing")
	}
	unsuited := running
	unsuited.SuiteID = ""
	if s.applyCheckRun(&st, unsuited) {
		t.Fatalf("a copy of the run that names no suite changed the record: %+v", st)
	}
	finished := h.run("ci-ok", 100, "", "completed", "failure", "2026-11-21T10:04:00Z")
	if !s.applyCheckRun(&st, finished) {
		t.Fatal("the run's end, naming no suite, changed nothing")
	}
	if got := st.Checks["ci-ok"]; got.SuiteID != prSuite || got.Conclusion != "failure" || st.SuiteRuns != nil {
		t.Fatalf("ci-ok is %+v beside suite runs %+v, want the run's end in its suite alone", got, st.SuiteRuns)
	}
}

// CIRun is the one selector of a check's run for its CI App: among the runs of the name the
// record holds, the run of the given App with the highest id. An empty App id never matches, not
// even a run that names no App, and a name the record holds no run of has none.
func TestCIRunTakesTheHighestRunOfTheGivenApp(t *testing.T) {
	long := strings.Repeat("j", 3000)
	st := State{
		Checks: map[string]Check{
			"ci":                         {Name: "ci", CheckRunID: 300, AppID: "999", SuiteID: "s3", Status: "completed", Conclusion: "success"},
			contracts.CheckNameKey(long): {Name: contracts.CheckNameKey(long), CheckRunID: 5, AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "failure"},
		},
		SuiteRuns: map[string]map[string]Check{"ci": {
			"s1": {Name: "ci", CheckRunID: 100, AppID: contracts.GithubActionsAppID, SuiteID: "s1", Status: "completed", Conclusion: "success"},
			"s2": {Name: "ci", CheckRunID: 200, AppID: contracts.GithubActionsAppID, SuiteID: "s2", Status: "completed", Conclusion: "failure"},
			"":   {Name: "ci", CheckRunID: 250, Status: "completed", Conclusion: "success"},
		}},
	}
	for _, tc := range []struct {
		name, app string
		want      uint64
	}{
		{"ci", contracts.GithubActionsAppID, 200},
		{"ci", "999", 300},
		{"ci", "", 0},
		{"ci", "777", 0},
		{"lint", contracts.GithubActionsAppID, 0},
		{long, contracts.GithubActionsAppID, 5},
	} {
		run, ok := st.CIRun(tc.name, tc.app)
		if ok != (tc.want != 0) || uint64(run.CheckRunID) != tc.want {
			t.Errorf("CIRun(%.20q, %q) = run %d, %v; want run %d", tc.name, tc.app, run.CheckRunID, ok, tc.want)
		}
	}
}

// MergeStates folds the records of one head as the store folds the runs written into one: the
// events of every record, the candidates of every record per name and suite, a run with no suite
// as the run of its suite where another record names it, and no run of an uncounted suite, in
// whatever order the records come.
func TestMergeStatesKeepsTheCountedRunsOfEveryRecord(t *testing.T) {
	failure := Check{Name: "ci-ok", CheckRunID: 136722779787, SuiteID: prSuite, Status: "completed", Conclusion: "failure", ObservedAt: "2026-11-21T10:00:00Z"}
	dispatched := Check{Name: "ci-ok", CheckRunID: 136723497213, SuiteID: dispatchSuite, Status: "completed", Conclusion: "success", ObservedAt: "2026-11-21T10:05:00Z"}
	legacy := dispatched
	legacy.SuiteID = ""
	pushed := Check{Name: "ci-ok", CheckRunID: 136730000000, SuiteID: pushSuite, Status: "completed", Conclusion: "success", ObservedAt: "2026-11-21T10:09:00Z"}
	h := countedHead("51")
	recordOf := func(check Check, events map[string]string) State {
		return State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, Checks: map[string]Check{"ci-ok": check}, SuiteEvents: events}
	}
	pr := recordOf(failure, map[string]string{prSuite: "pull_request"})
	manual := recordOf(dispatched, map[string]string{dispatchSuite: "workflow_dispatch"})
	old := recordOf(legacy, nil)
	push := recordOf(pushed, map[string]string{pushSuite: "push"})
	for _, states := range [][]State{{pr, manual}, {manual, pr}, {pr, old, manual}, {old, manual, pr}} {
		merged := MergeStates(states...)
		if got := merged.Checks["ci-ok"]; got != failure || merged.SuiteRuns != nil {
			t.Fatalf("MergeStates of %d records holds ci-ok %+v beside %+v, want the failure alone", len(states), got, merged.SuiteRuns)
		}
		if want := map[string]string{prSuite: "pull_request", dispatchSuite: "workflow_dispatch"}; !maps.Equal(merged.SuiteEvents, want) {
			t.Fatalf("MergeStates keeps the events %v, want %v", merged.SuiteEvents, want)
		}
	}
	for _, states := range [][]State{{pr, push}, {push, pr}} {
		merged := MergeStates(states...)
		if got := merged.Checks["ci-ok"]; got != pushed || !maps.Equal(merged.SuiteRuns["ci-ok"], map[string]Check{prSuite: failure}) {
			t.Fatalf("MergeStates holds ci-ok %+v beside %+v, want the push run with the failure as its suite's candidate", got, merged.SuiteRuns)
		}
	}
}

// A skipped run's concluded run is the newest run below it that concluded among the runs of every
// counted suite: while the dispatched suite's event is unknown its failure, 200, is that run; once
// the event says workflow_dispatch it is the failure 100 that the skipped run's own suite ran
// before it. Every order of the four deliveries ends in the same record and settlement.
func TestTheConcludedRunComesFromCountedSuitesInAnyOrder(t *testing.T) {
	s := &Store{clock: clock.Real()}
	h := countedHead("52")
	deliveries := []delivery{
		{what: "the pull_request run's failure", run: h.run("go-tests", 100, prSuite, "completed", "failure", "2026-11-21T10:00:00Z")},
		{what: "the pull_request rerun's skip", run: h.run("go-tests", 300, prSuite, "completed", "skipped", "2026-11-21T10:10:00Z")},
		{what: "the dispatched run's failure", run: h.run("go-tests", 200, dispatchSuite, "completed", "failure", "2026-11-21T10:05:00Z")},
		{what: "the dispatched suite's event", event: h.suiteEvent(dispatchSuite, "workflow_dispatch")},
	}
	var first string
	for i, order := range orders(len(deliveries)) {
		st := State{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}
		for _, j := range order {
			deliveries[j].apply(s, &st)
		}
		want := []ConcludedRunRef{{Name: "go-tests", ID: 100, Conclusion: "failure", Group: "failed"}}
		if got := SummaryOf(st).ConcludedRuns; !slices.Equal(got, want) {
			t.Fatalf("order %v: the settlement names concluded runs %+v, want %+v", order, got, want)
		}
		if i == 0 {
			first = normalized(t, st)
		} else if got := normalized(t, st); got != first {
			t.Fatalf("order %v left the record\n%s\nwhere the first order left\n%s", order, got, first)
		}
	}
	unknown := State{}
	for _, d := range deliveries[:3] {
		d.apply(s, &unknown)
	}
	if want := []ConcludedRunRef{{Name: "go-tests", ID: 200, Conclusion: "failure", Group: "failed"}}; !slices.Equal(SummaryOf(unknown).ConcludedRuns, want) {
		t.Fatalf("with the dispatched suite's event unknown the settlement names concluded runs %+v, want %+v", SummaryOf(unknown).ConcludedRuns, want)
	}
}
