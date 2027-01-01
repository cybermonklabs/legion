package cistore

import (
	"maps"
	"strconv"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

func codeQLRun(h head, id uint64, suite string) contracts.CIObservation {
	run := actionsRun(h, "codeql", id, suite, "2026-11-19T15:40:00Z", "2026-11-19T15:44:00Z")
	run.AppID = "57789"
	return run
}

// The whole-suite rule holds a head for GitHub Actions' suites alone: another App's run naming a
// suite the record lacks, and another App's completed suite counting more runs than the record
// holds, hold nothing, since only an Actions suite reaches every App's webhook.
func TestAnotherAppsSuitesHoldNoHead(t *testing.T) {
	t.Parallel()
	t.Run("another App's run whose suite the record lacks", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(50)
		r.record(
			actionsRun(h, "build", 5001, "50001", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z"),
			completedSuite(h, "50001", 1, "2026-11-19T15:46:00Z"),
			codeQLRun(h, 5002, "300"),
		)
		if got := r.settle(h); got != 1 {
			t.Fatalf("CodeQL's run names suite 300, which the record lacks: %d settlements, want 1", got)
		}
	})
	t.Run("another App's suite short of its runs", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(51)
		suite := completedSuite(h, "301", 5, "2026-11-19T15:46:00Z")
		suite.AppID = "57789"
		r.record(
			actionsRun(h, "build", 5101, "51001", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z"),
			completedSuite(h, "51001", 1, "2026-11-19T15:46:00Z"),
			codeQLRun(h, 5102, "301"),
			suite,
		)
		if got := r.settle(h); got != 1 {
			t.Fatalf("CodeQL's suite counts 5 runs and the record holds 1: %d settlements, want 1", got)
		}
	})
}

func rerunOf(r *missedRig, h head, suite string, started bool) {
	r.attempt(h, suite, 1, "2026-11-19T15:30:00Z")
	r.record(
		actionsRun(h, "a", 100, suite, "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z"),
		actionsRun(h, "b", 101, suite, "2026-11-19T15:31:00Z", "2026-11-19T15:36:00Z"),
		completedSuite(h, suite, 2, "2026-11-19T15:37:00Z"),
	)
	if started {
		r.attempt(h, suite, 2, "2026-11-19T16:00:00Z")
	}
}

// A run's placement in an attempt outlives a later write that places it nowhere: the webhook's
// redelivery of run 201 after the listing answer placed it keeps it in attempt 2. And a listing
// answer places a run the record keeps beside another of its name (State.Runs): attempt 2 holding
// two runs named test settles once the listing places both.
func TestAPlacementOutlivesALaterWrite(t *testing.T) {
	t.Parallel()
	t.Run("a redelivery after the listing", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(52)
		rerunOf(r, h, "52001", true)
		b := actionsRun(h, "b", 201, "52001", "2026-11-19T16:01:00Z", "2026-11-19T16:06:00Z")
		r.record(actionsRun(h, "a", 200, "52001", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"), b)
		r.job(h, 200, 2)
		r.record(completedSuite(h, "52001", 2, "2026-11-19T16:07:00Z"))
		r.attemptEnds(h, "52001", 2, "2026-11-19T16:07:00Z")
		r.listing(2, b)
		if got := r.settle(h); got != 1 {
			t.Fatalf("the listing placed run 201: %d settlements, want 1", got)
		}
		r.record(b)
		st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
		if got := st.Checks["b"].RunAttempt; got != 2 || !SettlementReady(st) {
			t.Fatalf("after the redelivery run 201 is placed in attempt %d and the record ready %t, want attempt 2 and ready", got, SettlementReady(st))
		}
	})
	t.Run("two runs of one name in attempt 2", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(53)
		rerunOf(r, h, "53001", true)
		first := actionsRun(h, "test", 200, "53001", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z")
		second := actionsRun(h, "test", 201, "53001", "2026-11-19T16:01:00Z", "2026-11-19T16:06:00Z")
		r.record(first, second, completedSuite(h, "53001", 2, "2026-11-19T16:07:00Z"))
		r.attemptEnds(h, "53001", 2, "2026-11-19T16:07:00Z")
		if got := r.settle(h); got != 0 {
			t.Fatalf("attempt 2's two runs placed by nothing: %d settlements, want none", got)
		}
		r.listing(2, first, second)
		if got := r.settle(h); got != 1 {
			t.Fatalf("the listing placed both runs named test: %d settlements, want 1", got)
		}
	})
	t.Run("two runs of one name recorded at attempt 1", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(59)
		r.attempt(h, "59001", 1, "2026-11-19T15:30:00Z")
		failed := actionsRun(h, "test", 300, "59001", "2026-11-19T15:31:00Z", "2026-11-19T15:35:00Z")
		failed.Conclusion = "failure"
		r.record(failed, actionsRun(h, "test", 301, "59001", "2026-11-19T15:31:00Z", "2026-11-19T15:36:00Z"),
			completedSuite(h, "59001", 2, "2026-11-19T15:37:00Z"))
		if got := r.settle(h); got != 1 {
			t.Fatalf("attempt 1 holding both runs named test: %d settlements, want 1", got)
		}
		sum := r.settled()
		if len(sum.CheckRunDetails) != 2 || sum.CheckRunDetails[0].ID != 300 || sum.CheckRunDetails[1].ID != 301 ||
			sum.RunCounts.Failed != 1 || sum.RunCounts.Passed != 1 {
			t.Fatalf("attempt 1's same-named runs settled as %+v with counts %+v", sum.CheckRunDetails, sum.RunCounts)
		}
		if len(sum.CheckRuns) != 1 || sum.CheckRuns[0].ID != 301 {
			t.Fatalf("the legacy projection changed: %+v", sum.CheckRuns)
		}
	})
}

// A run the verdict rule dropped counts in the attempt its job ran in: a re-run whose attempt 2
// holds run a and a dropped tester run, both placed in attempt 2, is whole; without the tester's
// job placed, it is short of a run.
func TestADroppedRunCountsInItsAttempt(t *testing.T) {
	t.Parallel()
	for _, placed := range []bool{true, false} {
		r, h := newMissedRig(t), missedHead(54)
		if !placed {
			h = missedHead(55)
		}
		rerunOf(r, h, "54001", true)
		r.record(actionsRun(h, "a", 200, "54001", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"))
		r.job(h, 200, 2)
		if _, err := r.store.NoteDroppedRun(t.Context(), actionsRun(h, "tester", 202, "54001", "2026-11-19T16:01:00Z", "2026-11-19T16:04:00Z")); err != nil {
			t.Fatalf("note the dropped run: %v", err)
		}
		if placed {
			r.job(h, 202, 2)
		}
		r.record(completedSuite(h, "54001", 2, "2026-11-19T16:07:00Z"))
		r.attemptEnds(h, "54001", 2, "2026-11-19T16:07:00Z")
		got := r.settle(h)
		switch {
		case placed && got != 1:
			t.Fatalf("attempt 2 holds run a and the dropped tester run, both placed: %d settlements, want 1", got)
		case !placed && got != 0:
			t.Fatalf("the dropped tester run placed in no attempt: %d settlements, want none", got)
		case !placed:
			r.wantHeld(h, heldSuiteShort)
		}
	}
}

func TestAReadPlacesADroppedRunInItsAttempt(t *testing.T) {
	t.Parallel()
	for _, noted := range []bool{false, true} {
		t.Run("noted before the read "+strconv.FormatBool(noted), func(t *testing.T) {
			t.Parallel()
			r, h := newMissedRig(t), missedHead(56)
			rerunOf(r, h, "56001", true)
			placed := func(name string, id uint64) contracts.CIObservation {
				run := actionsRun(h, name, id, "56001", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z")
				run.RunAttempt = 2
				return run
			}
			if noted {
				if _, err := r.store.NoteDroppedRun(t.Context(), actionsRun(h, "tester", 202, "56001", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z")); err != nil {
					t.Fatalf("note the dropped run: %v", err)
				}
			}
			r.attemptEnds(h, "56001", 2, "2026-11-19T16:07:00Z")
			if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, HeadListing{
				Runs:    []contracts.CIObservation{placed("a", 200)},
				Dropped: []contracts.CIObservation{placed("tester", 202)},
				Suites:  []contracts.CIObservation{completedSuite(h, "56001", 2, "2026-11-19T16:07:00Z")},
			}); err != nil {
				t.Fatalf("record the read: %v", err)
			}
			if got := r.settle(h); got != 1 {
				t.Fatalf("the read placed run a and the dropped tester run in attempt 2: %d settlements, want 1", got)
			}
		})
	}
}

// A repair answer that brings nothing new moves no quiet period and settles no head again: the
// listing of a settled head's runs and its suite's completion, folded once more, leave its
// settlement count, generation and last event as they were.
func TestARepeatedAnswerSettlesNothingAgain(t *testing.T) {
	t.Parallel()
	r, h := newMissedRig(t), missedHead(56)
	build := actionsRun(h, "build", 5601, "56001", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z")
	suite := completedSuite(h, "56001", 1, "2026-11-19T15:46:00Z")
	r.record(build, suite)
	if got := r.settle(h); got != 1 {
		t.Fatalf("a whole head: %d settlements, want 1", got)
	}
	before := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	r.listing(1, build)
	r.answer(suite)
	if got := r.settle(h); got != 1 {
		t.Fatalf("the same runs and completion folded again: %d settlements in all, want 1", got)
	}
	after := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
	if after.Generation != before.Generation || after.LastEventAt != before.LastEventAt || !after.SettledEmitted {
		t.Fatalf("a repeated answer moved generation %d to %d and last event %d to %d, settled %t; want them kept and settled",
			before.Generation, after.Generation, before.LastEventAt, after.LastEventAt, after.SettledEmitted)
	}
}

// A newest attempt known only from its jobs, its start's workflow_run delivery missed, holds the suite's
// earlier completion as running, since that completion names an earlier attempt than the jobs do;
// the completion GitHub sends once attempt 2 ends settles the head, beside that attempt's end.
func TestAnAttemptKnownOnlyFromItsJobsHoldsAnEarlierCompletion(t *testing.T) {
	t.Parallel()
	r, h := newMissedRig(t), missedHead(57)
	rerunOf(r, h, "57001", false)
	r.record(
		actionsRun(h, "a", 200, "57001", "2026-11-19T16:01:00Z", "2026-11-19T16:05:00Z"),
		actionsRun(h, "b", 201, "57001", "2026-11-19T16:01:00Z", "2026-11-19T16:06:00Z"),
	)
	r.job(h, 200, 2)
	r.job(h, 201, 2)
	if got := r.settle(h); got != 0 {
		t.Fatalf("attempt 1's completion while attempt 2's jobs ran: %d settlements, want none", got)
	}
	r.wantHeld(h, heldSuiteRunning)
	r.record(completedSuite(h, "57001", 2, "2026-11-19T16:07:00Z"))
	r.attemptEnds(h, "57001", 2, "2026-11-19T16:07:00Z")
	if got := r.settle(h); got != 1 {
		t.Fatalf("attempt 2's completion: %d settlements, want 1", got)
	}
}

// A note goes onto every record the store holds of its commit: two pull requests open at one head
// each take a job's attempt.
func TestANoteGoesOntoEveryRecordOfItsCommit(t *testing.T) {
	t.Parallel()
	r := newMissedRig(t)
	one := missedHead(58)
	two := head{one.owner, one.repo, "99", one.sha}
	r.record(
		actionsRun(one, "build", 5801, "58001", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z"),
		actionsRun(two, "build", 5801, "58001", "2026-11-19T15:40:00Z", "2026-11-19T15:45:00Z"),
	)
	awaitRowAtStored(t, r.store, one)
	awaitRowAtStored(t, r.store, two)
	r.job(one, 5801, 3)
	for _, h := range []head{one, two} {
		if got := getState(t, r.store, h.owner, h.repo, h.number, h.sha).JobAttempts[5801]; got != 3 {
			t.Fatalf("the record of #%s places job 5801 in attempt %d, want 3", h.number, got)
		}
	}
}

func heldGaps(st State) []suiteGap {
	return membershipGaps(st, observedRuns(st, currentRuns(st)), "")
}

func TestAnUnplacedRunCountsForNoLaterAttempt(t *testing.T) {
	t.Parallel()
	st := State{
		Owner: "example-org", Repo: "example-repo", Number: "80", SHA: "0000000000000000000000000000000000000a80",
		Checks: map[string]Check{
			"a": {Name: "a", CheckRunID: 200, AppID: contracts.GithubActionsAppID, SuiteID: "80001", Status: "completed", Conclusion: "success"},
			"b": {Name: "b", CheckRunID: 201, AppID: contracts.GithubActionsAppID, SuiteID: "80001", Status: "completed", Conclusion: "success"},
		},
		Suites:      map[string]Suite{"80001": {ID: "80001", AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success", ObservedAt: "2026-11-19T16:07:00Z", LatestRuns: 2, CompletedAttempt: 2}},
		SuiteFacts:  map[string]SuiteFacts{"80001": {Attempts: []Attempt{{Number: 1, StartedAt: "2026-11-19T15:30:00Z"}, {Number: 2, StartedAt: "2026-11-19T16:00:00Z", EndedAt: "2026-11-19T16:07:00Z"}}}},
		JobAttempts: map[checkRunID]int{200: 2},
	}
	gaps := heldGaps(st)
	if len(gaps) != 1 || gaps[0].suite != "80001" || gaps[0].reason != heldSuiteShort {
		t.Fatalf("a suite of 2 runs with one placed in attempt 2 gave gaps %+v, want suite 80001 short of its runs", gaps)
	}
	st.JobAttempts[201] = 2
	if gaps := heldGaps(st); len(gaps) != 0 {
		t.Fatalf("with both runs placed in attempt 2 the suite gave gaps %+v, want none", gaps)
	}
}

// GitHub can send a start with a job that is still queued.
func TestAStartAfterTheAttemptsEndShowsAnotherAttemptOnlyOnceTheJobRuns(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status string
		lacks  bool
	}{
		{"queued", false},
		{"in_progress", true},
	} {
		t.Run(tc.status, func(t *testing.T) {
			t.Parallel()
			st := State{
				Checks: map[string]Check{
					"build": {Name: "build", CheckRunID: 101, AppID: contracts.GithubActionsAppID, SuiteID: "501", Status: "completed", Conclusion: "success", StartedAt: "2026-11-19T15:01:00Z"},
					"test":  {Name: "test", CheckRunID: 102, AppID: contracts.GithubActionsAppID, SuiteID: "501", Status: tc.status, StartedAt: "2026-11-19T15:04:00Z"},
				},
				Suites:     map[string]Suite{"501": {ID: "501", AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success", ObservedAt: "2026-11-19T15:03:00Z", LatestRuns: 2}},
				SuiteFacts: map[string]SuiteFacts{"501": {Attempts: []Attempt{{Number: 1, StartedAt: "2026-11-19T15:00:00Z", EndedAt: "2026-11-19T15:03:00Z"}}}},
			}
			if got := (HeadRecord{state: st}).LacksAnAttempt(""); got != tc.lacks {
				t.Fatalf("a suite holds the 2 jobs that GitHub counts, one of them %s with a start after the end of the attempt: the record lacks an attempt %t, want %t", tc.status, got, tc.lacks)
			}
		})
	}
}

func TestOnlyAShortRerunIsAskedForAtOnce(t *testing.T) {
	t.Parallel()
	const app = "4242"
	suite := func(id string, attempt, runs, counted int) func(*State) {
		return func(st *State) {
			facts := SuiteFacts{RunID: "9" + id}
			for n := 1; n <= attempt; n++ {
				facts.Attempts = append(facts.Attempts, Attempt{Number: n})
			}
			st.SuiteFacts[id] = facts
			st.Suites[id] = Suite{ID: id, AppID: contracts.GithubActionsAppID, Status: "completed", LatestRuns: counted, CompletedAttempt: attempt}
			for n := range runs {
				run := checkRunID(100*len(st.Runs) + n + 1)
				name := id + string(rune('a'+n))
				check := Check{Name: name, CheckRunID: run, SuiteID: id, AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success", RunAttempt: attempt}
				st.Checks[name], st.Runs[name] = check, []Check{check}
			}
		}
	}
	missing := func(st *State) {
		check := Check{Name: "lone", CheckRunID: 900, SuiteID: "77", AppID: contracts.GithubActionsAppID, Status: "completed", Conclusion: "success"}
		st.Checks["lone"], st.Runs["lone"] = check, []Check{check}
	}
	running := func(st *State) {
		st.Checks["slow"] = Check{Name: "slow", CheckRunID: 901, SuiteID: "1", AppID: contracts.GithubActionsAppID, Status: "in_progress"}
	}
	hidden := func(st *State) {
		check := st.Runs["1a"][0]
		older := Check{Name: "1a", CheckRunID: 902, SuiteID: "57", AppID: "57789", Status: "in_progress"}
		st.Runs["1a"] = []Check{check, older}
	}
	for _, row := range []struct {
		name       string
		webhook    bool
		with       []func(*State)
		verdictApp string
		rerun      bool
		short      map[string]string
	}{
		{"a whole re-run", true, []func(*State){suite("1", 2, 2, 2)}, app, false, nil},
		{"a short re-run", true, []func(*State){suite("1", 2, 1, 2)}, app, true, map[string]string{"1": "91"}},
		{"two short re-runs", true, []func(*State){suite("1", 2, 1, 2), suite("2", 3, 1, 3)}, app, true, map[string]string{"1": "91", "2": "92"}},
		{"a short first attempt", true, []func(*State){suite("1", 1, 1, 2)}, app, false, map[string]string{}},
		{"a short re-run beside a short first attempt", true, []func(*State){suite("1", 2, 1, 2), suite("2", 1, 1, 2)}, app, true, map[string]string{"1": "91"}},
		{"a short re-run beside a run whose suite is missing", true, []func(*State){suite("1", 2, 1, 2), missing}, app, false, map[string]string{"1": "91"}},
		{"a short re-run beside a run of the verdict App whose suite is missing", true, []func(*State){suite("1", 2, 1, 2), missing}, contracts.GithubActionsAppID, true, map[string]string{"1": "91"}},
		{"a short re-run beside a whole re-run whose end is unknown", true, []func(*State){suite("1", 2, 1, 2), suite("2", 2, 2, 2)}, app, true, map[string]string{"1": "91"}},
		{"a short re-run beside a suite whose run count is unknown", true, []func(*State){suite("1", 2, 1, 2), suite("2", 1, 1, 0)}, app, true, map[string]string{"1": "91"}},
		{"a short re-run with a run that has not ended", true, []func(*State){suite("1", 2, 1, 2), running}, app, false, map[string]string{"1": "91"}},
		{"a short re-run beside a running job that a newer one of its name hides", true, []func(*State){suite("1", 2, 1, 2), hidden}, app, false, map[string]string{"1": "91"}},
		{"a short re-run no webhook marked", false, []func(*State){suite("1", 2, 1, 2)}, app, false, map[string]string{"1": "91"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			st := State{Owner: "o", Repo: "r", Number: "1", SHA: "s", Webhook: row.webhook, RunsWhole: true, Generation: 1,
				Checks: map[string]Check{}, Suites: map[string]Suite{}, Runs: map[string][]Check{}, SuiteFacts: map[string]SuiteFacts{}}
			for _, with := range row.with {
				with(&st)
			}
			if got := cachedOf(st, 1, row.verdictApp).rerun; got != row.rerun {
				t.Errorf("rerun %t, want %t", got, row.rerun)
			}
			if got := (HeadRecord{state: st}).ShortReruns(row.verdictApp); !maps.Equal(got, row.short) {
				t.Errorf("short re-runs %v, want %v", got, row.short)
			}
		})
	}
}
