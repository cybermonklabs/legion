package cistore

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
)

func (r *missedRig) attemptEnds(h head, suite string, n int, ended string) {
	r.t.Helper()
	r.runEnds(h, suite, "48668129"+suite, n, ended)
}

func (r *missedRig) runEnds(h head, suite, run string, n int, ended string) {
	r.t.Helper()
	if _, err := r.store.RecordSuiteEvent(r.t.Context(), contracts.SuiteEventObservation{
		Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
		SuiteID: suite, Event: "pull_request", Path: ".github/workflows/ci.yaml", RunID: run, Attempt: n, RunEndedAt: ended,
	}); err != nil {
		r.t.Fatalf("record the end of attempt %d of run %s in suite %s: %v", n, run, suite, err)
	}
}

func (r *missedRig) readAttemptEnd(h head, suite, ended string) {
	r.t.Helper()
	st := getState(r.t, r.store, h.owner, h.repo, h.number, h.sha)
	if !(HeadRecord{state: st}).LacksAnAttempt("") {
		return
	}
	run := contracts.SuiteEventObservation{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha, SuiteID: suite, Event: "pull_request",
		Path: ".github/workflows/ci.yaml", RunID: "48668129" + suite, Attempt: newestAttempt(st, suite), RunEndedAt: ended}
	if _, err := (&Writer{store: r.store}).RecordWorkflowRuns(r.t.Context(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha}, []contracts.SuiteEventObservation{run}, nil); err != nil {
		r.t.Fatal(err)
	}
}

func (r *missedRig) wantSettled(h head, count int, want RunCounts, why string) Summary {
	r.t.Helper()
	got := r.settle(h)
	if got != count || got == 0 {
		r.t.Fatalf("%s: the head published %d settlements, want %d", why, got, count)
	}
	sum := r.settled()
	if *sum.RunCounts != want {
		r.t.Fatalf("%s: the settlement counts %+v with %v replaced, want %+v", why, *sum.RunCounts, sum.SupersededRunIDs, want)
	}
	return sum
}

func concludedRun(h head, name string, id uint64, suite, conclusion, started, ended string) contracts.CIObservation {
	run := actionsRun(h, name, id, suite, "2026-11-19T15:"+started+"Z", "2026-11-19T15:"+ended+"Z")
	run.Conclusion = conclusion
	return run
}

func TestAFirstAttemptsCompletionNeverSettlesItsRerun(t *testing.T) {
	t.Parallel()
	const suite, completed = "501", "2026-11-19T15:36:00Z"
	names := map[uint64]string{201: "build", 202: "lint"}
	for i, tc := range []struct {
		name                       string
		inTime, again              bool
		began                      string
		placed, copies             []uint64
		newJobRuns, newJobRanEarly bool
	}{
		{name: "its start is unknown", began: "", placed: []uint64{201, 203}, copies: []uint64{201, 202}},
		{name: "it starts in the same second", began: completed, placed: []uint64{201, 203}, copies: []uint64{201, 202}},
		{name: "it starts one second before the completion", began: "2026-11-19T15:35:59Z", placed: []uint64{201, 203}, copies: []uint64{201, 202}},
		{name: "it starts one second after the completion", began: "2026-11-19T15:36:01Z", placed: []uint64{201, 203}, copies: []uint64{201, 202}},
		{name: "the completion came in time and its start is unknown", inTime: true, placed: []uint64{201, 203}, copies: []uint64{201, 202}},
		{name: "the completion came in time and again", inTime: true, again: true, placed: []uint64{201, 203}, copies: []uint64{201, 202}},
		{name: "it has as many jobs as before", placed: []uint64{201, 203}, copies: []uint64{201}},
		{name: "its new job runs", placed: []uint64{201, 203}, copies: []uint64{201, 202}, newJobRuns: true},
		{name: "another new job was skipped in the same second", began: completed, placed: []uint64{201, 203, 204}, copies: []uint64{201}, newJobRanEarly: true},
		{name: "one of two copies is on record", placed: []uint64{201, 203}, copies: []uint64{202}},
		{name: "it starts before, and the completion came in time", inTime: true, began: "2026-11-19T15:35:59Z", placed: []uint64{201, 203}, copies: []uint64{201, 202}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(4100+i)
			completion := func() { r.answer(completedSuite(h, suite, 2, completed)) }
			r.record(concludedRun(h, "build", 101, suite, "success", "31:00", "35:00"), concludedRun(h, "lint", 102, suite, "success", "31:00", "35:00"))
			if tc.inTime {
				completion()
			}
			for _, job := range tc.placed {
				r.job(h, job, 2)
			}
			if tc.began != "" {
				r.attempt(h, suite, 2, tc.began)
			}
			for _, id := range tc.copies {
				r.listing(2, concludedRun(h, names[id], id, suite, "success", "31:00", "35:00"))
			}
			if tc.newJobRuns {
				r.listing(2, actionsRun(h, "deploy", 203, suite, "2026-11-19T15:36:05Z", ""))
			}
			if tc.newJobRanEarly {
				r.listing(2, concludedRun(h, "audit", 204, suite, "skipped", "36:00", "36:00"))
			}
			if !tc.inTime || tc.again {
				completion()
			}
			if got := r.settle(h); got != 0 {
				t.Fatalf("before the rerun's end is known the head published %d settlements, the last counting %+v; want none", got, r.settled().RunCounts)
			}

			r.attempt(h, suite, 2, "2026-11-19T15:36:00Z")
			r.job(h, 202, 2)
			r.record(concludedRun(h, "build", 201, suite, "success", "31:00", "35:00"), concludedRun(h, "lint", 202, suite, "success", "31:00", "35:00"),
				concludedRun(h, "deploy", 203, suite, "failure", "36:05", "45:00"))
			r.attemptEnds(h, suite, 2, "2026-11-19T15:46:00Z")
			if got := r.settle(h); got != 0 {
				t.Fatalf("with the first attempt's completion alone the ended rerun published %d settlements, want none", got)
			}
			want, count := RunCounts{Passed: 2, Failed: 1}, 3
			if tc.newJobRanEarly {
				want.Skipped, count = 1, 4
			}
			r.record(completedSuite(h, suite, count, "2026-11-19T15:46:00Z"))
			if sum := r.wantSettled(h, 1, want, "once the rerun's own completion arrived"); !slices.Equal(sum.SupersededRunIDs, []uint64{101, 102}) {
				t.Fatalf("the settlement names %v as replaced, want the first attempt's runs", sum.SupersededRunIDs)
			}
		})
	}
}

func TestARerunReplacesNoFailureBeforeItsOwnCompletionPlacesEveryRun(t *testing.T) {
	t.Parallel()
	const suite = "501"
	for i, attempts := range []int{2, 3} {
		r, h := newMissedRig(t), missedHead(4200+i)
		r.attempt(h, suite, 1, "2026-11-19T15:00:00Z")
		r.record(concludedRun(h, "test", 101, suite, "failure", "01:00", "02:00"), concludedRun(h, "lint", 102, suite, "failure", "01:00", "02:00"))
		if attempts == 3 {
			r.attempt(h, suite, 2, "2026-11-19T15:03:00Z")
			r.job(h, 201, 2)
			r.job(h, 202, 2)
			r.record(concludedRun(h, "test", 201, suite, "failure", "03:10", "04:00"), concludedRun(h, "lint", 202, suite, "failure", "03:10", "04:00"))
		}
		r.attempt(h, suite, attempts, "2026-11-19T15:05:30Z")
		r.job(h, 302, attempts)
		r.job(h, 303, attempts)
		r.record(concludedRun(h, "lint", 302, suite, "success", "06:00", "07:00"), concludedRun(h, "deploy", 303, suite, "success", "06:00", "07:00"),
			completedSuite(h, suite, 2, "2026-11-19T15:06:00Z"))
		if got := r.settle(h); got != 0 {
			t.Fatalf("attempt %d keeps a failed job that is not on record, and the head published %d settlements, the last counting %+v; want none", attempts, got, r.settled().RunCounts)
		}
		r.attemptEnds(h, suite, attempts, "2026-11-19T15:08:00Z")
		r.record(completedSuite(h, suite, 3, "2026-11-19T15:08:00Z"))
		if got := r.settle(h); got != 0 {
			t.Fatalf("attempt %d ended short of its kept job, and the head published %d settlements, want none", attempts, got)
		}
		r.job(h, 301, attempts)
		r.record(concludedRun(h, "test", 301, suite, "failure", "01:00", "02:00"))
		sum := r.wantSettled(h, 1, RunCounts{Passed: 2, Failed: 1}, "once the kept job has its place")
		if len(sum.FailingChecks) != 1 || sum.FailingChecks[0].URL != "https://example-host/runs/301" {
			t.Fatalf("the settlement links %+v as failing, want the kept job of the newest attempt", sum.FailingChecks)
		}
	}
}

func TestACompletionIsItsAttemptsOwnUpToTwoSecondsBeforeTheEnd(t *testing.T) {
	t.Parallel()
	const suite, completed = "501", "2026-11-19T15:08:00Z"
	for i, tc := range []struct {
		ended string
		own   bool
	}{{completed, true}, {"2026-11-19T15:08:02Z", true}, {"2026-11-19T15:08:03Z", false}} {
		t.Run("the attempt ended at "+tc.ended, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(4300+i)
			r.attempt(h, suite, 1, "2026-11-19T15:00:00Z")
			r.record(concludedRun(h, "test", 101, suite, "failure", "01:00", "02:00"))
			r.attemptEnds(h, suite, 1, "2026-11-19T15:03:00Z")
			r.attempt(h, suite, 2, "2026-11-19T15:05:00Z")
			r.job(h, 201, 2)
			r.record(concludedRun(h, "test", 201, suite, "success", "05:10", "07:00"), completedSuite(h, suite, 1, completed))
			r.attemptEnds(h, suite, 2, tc.ended)
			if !tc.own {
				if got := r.settle(h); got != 0 {
					t.Fatalf("a completion older than its attempt's end published %d settlements, want none before a read", got)
				}
				r.wantHeld(h, heldSuiteEnd)
				if _, asked := readRequestOf(t, r.store, h); !asked {
					t.Fatal("the held head asked for no read")
				}
				r.answer(completedSuite(h, suite, 1, tc.ended))
			}
			r.wantSettled(h, 1, RunCounts{Passed: 1}, "a finished rerun")
		})
	}
}

func TestAnAttemptKeepsItsEarliestEnd(t *testing.T) {
	t.Parallel()
	const suite, began, ended, touched = "501", "2026-11-19T15:05:00Z", "2026-11-19T15:08:00Z", "2026-11-19T15:20:00Z"
	for i, tc := range []struct {
		name  string
		later func(*missedRig, head)
	}{
		{"a later message that gives no end", func(r *missedRig, h head) { r.attempt(h, suite, 2, began) }},
		{"a later touch of the ended run", func(r *missedRig, h head) { r.attemptEnds(h, suite, 2, touched) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(4330+i)
			r.attempt(h, suite, 1, "2026-11-19T15:00:00Z")
			r.record(concludedRun(h, "test", 101, suite, "failure", "01:00", "02:00"))
			r.attempt(h, suite, 2, began)
			r.job(h, 201, 2)
			r.attemptEnds(h, suite, 2, ended)
			tc.later(r, h)
			r.record(concludedRun(h, "test", 201, suite, "success", "05:10", "07:00"), completedSuite(h, suite, 1, ended))
			r.wantSettled(h, 1, RunCounts{Passed: 1}, "a completion at the attempt's first end")
		})
	}
	open, first, second := Attempt{Number: 2, StartedAt: began}, Attempt{Number: 2, StartedAt: began, EndedAt: ended}, Attempt{Number: 2, StartedAt: began, EndedAt: touched}
	for _, records := range [][2]Attempt{{open, first}, {first, open}, {second, first}, {first, second}} {
		if got := mergeAttempts([]Attempt{records[0]}, []Attempt{records[1]}); !slices.Equal(got, []Attempt{first}) {
			t.Errorf("two records of one commit hold %+v and %+v and merge into %+v, want the earliest end", records[0], records[1], got)
		}
	}
}

func TestTheMarginTakesNoCompletionOfAnEarlierAttempt(t *testing.T) {
	t.Parallel()
	const suite, first, began, ended = "501", "2026-11-19T15:36:00Z", "2026-11-19T15:35:59Z", "2026-11-19T15:36:02Z"
	for i, told := range []bool{true, false} {
		t.Run(fmt.Sprintf("the first attempt's end is on record %t", told), func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(4350+i)
			r.attempt(h, suite, 1, "2026-11-19T15:30:00Z")
			r.record(concludedRun(h, "test", 101, suite, "failure", "31:00", "35:00"), completedSuite(h, suite, 1, first))
			if told {
				r.attemptEnds(h, suite, 1, first)
			}
			r.attempt(h, suite, 2, began)
			r.job(h, 201, 2)
			r.record(concludedRun(h, "lint", 201, suite, "success", "36:00", "36:01"), concludedRun(h, "test", 202, suite, "failure", "31:00", "35:00"))
			r.attemptEnds(h, suite, 2, ended)
			if got := r.settle(h); got != 0 {
				t.Fatalf("on the first attempt's completion, two seconds older than the rerun's end, the head published %d settlements, the last under %q; want none", got, r.pub.last().PayloadSummary)
			}
			r.job(h, 202, 2)
			r.record(completedSuite(h, suite, 2, ended))
			r.wantSettled(h, 1, RunCounts{Passed: 1, Failed: 1}, "on the rerun's own completion")
		})
	}
}

func TestAnUnfinishedJobOutlivesACountOfZeroOnlyWhereItStartedBefore(t *testing.T) {
	t.Parallel()
	const suite, completed = "501", "2026-11-19T15:06:00Z"
	for i, tc := range []struct {
		name, started, status string
		holds                 bool
	}{
		{"a job that started before the count", "2026-11-19T15:05:00Z", "in_progress", false},
		{"a queued job of a rerun that the record does not know", "2026-11-19T15:20:00Z", "queued", true},
		{"a running job of a rerun that the record does not know", "2026-11-19T15:20:00Z", "in_progress", true},
		{"a queued job with no start", "", "queued", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(4550+i)
			r.attempt(h, suite, 1, "2026-11-19T15:00:00Z")
			r.attemptEnds(h, suite, 1, completed)
			r.record(appRun(h, "test", 101, "success"), suiteObservation(h, suite, contracts.GithubActionsAppID, "completed", "startup_failure", completed))
			job := actionsRun(h, "test", 201, suite, tc.started, "")
			job.Status, job.ObservedAt = tc.status, "2026-11-19T15:20:00Z"
			r.record(job)
			if tc.holds {
				if got := r.settle(h); got != 0 {
					t.Fatalf("beside an unfinished job the head published %d settlements, the last under %q with passed %v; want none", got, r.pub.last().PayloadSummary, r.settled().Passed.Checks)
				}
				return
			}
			r.wantSettled(h, 1, RunCounts{Passed: 1, Unresolved: 1}, "beside a job whose end was lost")
		})
	}
}

func TestAnOrdinaryCommitWaitsForNoAttemptsEnd(t *testing.T) {
	t.Parallel()
	const suite = "501"
	r, h := newMissedRig(t), missedHead(4400)
	r.attempt(h, suite, 1, "2026-11-19T15:00:00Z")
	r.record(concludedRun(h, "test", 101, suite, "success", "01:00", "02:00"), completedSuite(h, suite, 1, "2026-11-19T15:03:00Z"))
	r.wantSettled(h, 1, RunCounts{Passed: 1}, "a first attempt whose end is not on record")
	r.attemptEnds(h, suite, 1, "2026-11-19T15:03:01Z")
	if got := r.settle(h); got != 1 {
		t.Fatalf("the first attempt's end arrived after the settlement and the head published %d, want no more", got)
	}
}

func postedReport(h head, name string, id uint64, suite, conclusion, at string) contracts.CIObservation {
	run := concludedRun(h, name, id, suite, conclusion, at, at)
	run.URL = fmt.Sprintf("https://github.com/example-org/example-repo/runs/%d", id)
	return run
}

func TestARunThatAWorkflowPostedBelongsToNoAttempt(t *testing.T) {
	t.Parallel()
	const suite, first, second = "501", "2026-11-19T15:03:00Z", "2026-11-19T15:08:00Z"
	firstAttempt := func(r *missedRig, h head) {
		r.attempt(h, suite, 1, "2026-11-19T15:00:00Z")
		r.record(concludedRun(h, "test", 101, suite, "failure", "01:00", "02:00"), completedSuite(h, suite, 1, first))
	}
	rerun := func(r *missedRig, h head, count int) {
		r.attempt(h, suite, 2, "2026-11-19T15:05:00Z")
		r.job(h, 201, 2)
		r.record(concludedRun(h, "test", 201, suite, "success", "05:10", "07:00"), completedSuite(h, suite, count, second))
		r.attemptEnds(h, suite, 2, second)
	}
	t.Run("a failure posted before a rerun stands", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(4600)
		firstAttempt(r, h)
		r.record(postedReport(h, "report", 150, suite, "failure", "04:00"))
		r.wantSettled(h, 1, RunCounts{Failed: 2}, "a failed job and a posted failure")
		rerun(r, h, 1)
		sum := r.wantSettled(h, 2, RunCounts{Passed: 1, Failed: 1}, "once the job passed in a rerun")
		if got := listedRuns(sum)[150]; got.Conclusion != "failure" || got.Disposition != dispositionCurrent || !slices.Equal(sum.SupersededRunIDs, []uint64{101}) {
			t.Fatalf("the posted failure is %+v beside %v replaced, want it current and only the job replaced", got, sum.SupersededRunIDs)
		}
	})
	t.Run("a run posted after a rerun fills no place of a job that the rerun kept", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(4601)
		firstAttempt(r, h)
		r.record(concludedRun(h, "lint", 102, suite, "failure", "01:00", "02:00"))
		r.attempt(h, suite, 2, "2026-11-19T15:05:00Z")
		r.job(h, 202, 2)
		r.record(concludedRun(h, "lint", 202, suite, "success", "05:10", "07:00"), concludedRun(h, "test", 201, suite, "failure", "01:00", "02:00"), completedSuite(h, suite, 2, second))
		r.attemptEnds(h, suite, 2, second)
		r.record(postedReport(h, "report", 301, suite, "success", "08:30"))
		if got := r.settle(h); got != 0 {
			t.Fatalf("while the kept failure has no place in the rerun the head published %d settlements, the last under %q, want none", got, r.pub.last().PayloadSummary)
		}
		r.wantHeld(h, heldSuiteShort)
		r.job(h, 201, 2)
		if sum := r.wantSettled(h, 1, RunCounts{Passed: 2, Failed: 1}, "once the kept job has its place"); listedRuns(sum)[201].Conclusion != "failure" {
			t.Fatalf("the settlement lists %+v, want the kept failure of test", sum.CheckRunDetails)
		}
	})
	t.Run("a posted run that an answer placed in the rerun fills no place either", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(4602)
		firstAttempt(r, h)
		r.attempt(h, suite, 2, "2026-11-19T15:05:00Z")
		r.job(h, 202, 2)
		r.record(concludedRun(h, "lint", 202, suite, "success", "05:10", "07:00"), concludedRun(h, "test", 201, suite, "failure", "01:00", "02:00"), completedSuite(h, suite, 2, second))
		r.attemptEnds(h, suite, 2, second)
		r.listing(2, postedReport(h, "report", 301, suite, "success", "08:30"))
		if got := r.settle(h); got != 0 {
			t.Fatalf("while the kept failure has no place in the rerun the head published %d settlements, the last under %q, want none", got, r.pub.last().PayloadSummary)
		}
	})
	t.Run("a read that counts a run posted after the rerun's end holds nothing", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(4610)
		firstAttempt(r, h)
		rerun(r, h, 1)
		r.wantSettled(h, 1, RunCounts{Passed: 1}, "a finished rerun")
		posted, listed := postedReport(h, "report", 301, suite, "failure", "08:30"), concludedRun(h, "test", 201, suite, "success", "05:10", "07:00")
		r.record(posted)
		if _, err := (&Writer{store: r.store}).RecordHeadRuns(t.Context(), contracts.CIHead{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha},
			HeadListing{Runs: []contracts.CIObservation{listed, posted}, Suites: []contracts.CIObservation{completedSuite(h, suite, 2, second)}}); err != nil {
			t.Fatal(err)
		}
		r.wantSettled(h, 2, RunCounts{Passed: 1, Failed: 1}, "a run posted into the finished suite and a read that counts it")
	})
	t.Run("a newer posted run of its name replaces it in its own suite alone", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(4620)
		firstAttempt(r, h)
		r.record(postedReport(h, "report", 150, suite, "failure", "03:10"), postedReport(h, "report", 151, suite, "success", "03:20"), postedReport(h, "report", 152, "502", "failure", "03:30"),
			completedSuite(h, "502", 1, "2026-11-19T15:03:40Z"))
		sum := r.wantSettled(h, 1, RunCounts{Passed: 1, Failed: 2}, "two reports in one suite and one in another")
		if !slices.Equal(sum.SupersededRunIDs, []uint64{150}) {
			t.Fatalf("runs %v are replaced, want the older report of suite 501 alone", sum.SupersededRunIDs)
		}
	})
	t.Run("a later workflow run replaces the job of its name and not the posted run", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(4640)
		firstAttempt(r, h)
		r.record(postedReport(h, "test", 150, suite, "failure", "02:30"))
		r.attempt(h, "502", 1, "2026-11-19T15:10:00Z")
		r.record(concludedRun(h, "test", 201, "502", "success", "10:10", "11:00"), completedSuite(h, "502", 1, "2026-11-19T15:12:00Z"))
		sum := r.wantSettled(h, 1, RunCounts{Passed: 1, Failed: 1}, "a posted run and a job of one name, and a later run of the workflow")
		if !slices.Equal(sum.SupersededRunIDs, []uint64{101}) {
			t.Fatalf("runs %v are replaced, want the job alone", sum.SupersededRunIDs)
		}
	})
	t.Run("a suite that ended with no job is not in doubt for a run posted into it", func(t *testing.T) {
		r, h := newMissedRig(t), missedHead(4650)
		r.attempt(h, suite, 1, "2026-11-19T15:00:00Z")
		r.record(suiteObservation(h, suite, contracts.GithubActionsAppID, "completed", "startup_failure", first), postedReport(h, "report", 150, suite, "failure", "04:00"))
		r.wantSettled(h, 1, RunCounts{Failed: 1}, "a run posted into a suite that GitHub counted at zero")
	})
}

func TestTheHeadlineNamesTheCurrentFailureBeforeTheUnresolvedOnes(t *testing.T) {
	t.Parallel()
	const suite = "501"
	r, h := newMissedRig(t), missedHead(4700)
	r.attempt(h, suite, 1, "2026-11-19T15:00:00Z")
	r.record(concludedRun(h, "deploy", 101, suite, "failure", "01:00", "02:00"), completedSuite(h, suite, 1, "2026-11-19T15:03:00Z"))
	r.attempt(h, "502", 2, "2026-11-19T15:05:00Z")
	r.attemptEnds(h, "502", 2, "2026-11-19T15:06:00Z")
	for i := range uint64(12) {
		r.record(concludedRun(h, fmt.Sprintf("an-old-job-with-a-long-name-%02d", i), 201+i, "502", "failure", "01:00", "02:00"))
	}
	r.record(suiteObservation(h, "502", contracts.GithubActionsAppID, "completed", "cancelled", "2026-11-19T15:06:00Z"))
	r.wantSettled(h, 1, RunCounts{Failed: 1, Unresolved: 12}, "a current failure beside the runs before a rerun with no job")
	if headline := r.pub.last().PayloadSummary; !strings.Contains(headline, ": incomplete, 12 unresolved; ") || !strings.Contains(headline, "; failing: deploy; observed ") {
		t.Fatalf("the headline %q does not say that the result is incomplete and name the failure that stands before the unresolved ones", headline)
	}
}

func TestASuiteCountedAtZeroBesideItsRunsIsReadByItsAttemptsEnd(t *testing.T) {
	t.Parallel()
	const empty, ci, completed = "501", "502", "2026-11-19T15:30:28Z"
	for i, tc := range []struct {
		name, ended string
		running     bool
		want        *RunCounts
	}{
		{"the end is unknown", "", false, nil},
		{"the completion is older than the end", "2026-11-19T15:31:00Z", false, nil},
		{"the completion is the attempt's own", completed, false, &RunCounts{Failed: 1, Cancelled: 1}},
		{"the completion is later than the end", "2026-11-19T15:30:27Z", false, &RunCounts{Failed: 1, Unresolved: 1}},
		{"the end of its run was lost", completed, true, &RunCounts{Failed: 1, Unresolved: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, h := newMissedRig(t), missedHead(4500+i)
			r.attempt(h, empty, 1, "2026-11-19T15:27:03Z")
			run := concludedRun(h, "names", 101, empty, "cancelled", "10:00", "20:00")
			if tc.running {
				run = actionsRun(h, "names", 101, empty, "2026-11-19T15:10:00Z", "")
			}
			zero := suiteObservation(h, empty, contracts.GithubActionsAppID, "completed", "startup_failure", completed)
			r.record(run, zero)
			if tc.ended != "" {
				r.attemptEnds(h, empty, 1, tc.ended)
			}
			r.attempt(h, ci, 1, "2026-11-19T15:32:00Z")
			r.record(concludedRun(h, "test", 201, ci, "failure", "33:00", "40:00"), completedSuite(h, ci, 1, "2026-11-19T15:41:00Z"))
			if tc.want == nil {
				if got := r.settle(h); got != 0 {
					t.Fatalf("the head published %d settlements, the last counting %+v; want none before the end that ties the count to an attempt", got, r.settled().RunCounts)
				}
				r.answer(completedSuite(h, ci, 1, "2026-11-19T15:41:00Z"))
				r.attemptEnds(h, empty, 1, completed)
				r.wantSettled(h, 1, RunCounts{Failed: 1, Cancelled: 1}, "once a read brought the end")
				return
			}
			sum := r.wantSettled(h, 1, *tc.want, "beside a suite that GitHub counts at zero")
			if len(sum.Running.Checks) != 0 || len(sum.Queued.Checks) != 0 || len(sum.FailingChecks) != 1 || sum.FailingChecks[0].Name != "test" {
				t.Fatalf("the settlement links %+v as failing with %+v running and %+v queued, want test alone and none unfinished", sum.FailingChecks, sum.Running, sum.Queued)
			}
		})
	}
}

func TestASuiteOfAnotherAppCountedAtZeroWaitsForNoAttemptsEnd(t *testing.T) {
	t.Parallel()
	for i, app := range []string{"57789", ""} {
		r, h := newMissedRig(t), missedHead(4800+i)
		run := concludedRun(h, "scan", 101, "501", "cancelled", "10:00", "20:00")
		run.AppID = app
		r.record(run, suiteObservation(h, "501", app, "completed", "cancelled", "2026-11-19T15:30:28Z"))
		if got := r.settle(h); got != 1 {
			t.Fatalf("a suite of App %q counted at zero beside its run published %d settlements, want 1: no workflow run can end it", app, got)
		}
	}
}

func TestALaterPassReplacesTheRunsOfASuiteThatEndedAtACountOfZero(t *testing.T) {
	t.Parallel()
	const empty, later, completed = "501", "502", "2026-11-19T15:10:28Z"
	for i, tc := range []struct {
		name, conclusion, ended, workflow string
		want                              RunCounts
	}{
		{"the count is the attempt's own", "success", completed, ".github/workflows/ci.yaml", RunCounts{Passed: 1}},
		{"the count is later than the attempt's end", "success", "2026-11-19T15:10:27Z", ".github/workflows/ci.yaml", RunCounts{Passed: 1, Unresolved: 1}},
		{"the later run is skipped", "skipped", completed, ".github/workflows/ci.yaml", RunCounts{Cancelled: 1, Skipped: 1}},
		{"the later run is of another workflow", "success", completed, ".github/workflows/names.yaml", RunCounts{Passed: 1, Cancelled: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, h := newMissedRig(t), missedHead(4700+i)
			r.attempt(h, empty, 1, "2026-11-19T15:07:03Z")
			r.record(concludedRun(h, "private-names", 101, empty, "cancelled", "08:00", "10:00"),
				suiteObservation(h, empty, contracts.GithubActionsAppID, "completed", "startup_failure", completed))
			r.attemptEnds(h, empty, 1, tc.ended)
			if _, err := r.store.RecordSuiteEvent(t.Context(), contracts.SuiteEventObservation{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
				SuiteID: later, Event: "pull_request", Path: tc.workflow, RunID: "48668130", Attempt: 1, RunStartedAt: "2026-11-19T15:20:00Z"}); err != nil {
				t.Fatal(err)
			}
			r.record(concludedRun(h, "private-names", 201, later, tc.conclusion, "21:00", "22:00"), completedSuite(h, later, 1, "2026-11-19T15:22:01Z"))
			r.wantSettled(h, 1, tc.want, "after a later run of the check")
		})
	}
}

func TestAJobOfAnOlderRunThatWaitedReplacesNoResultOfANewerRun(t *testing.T) {
	t.Parallel()
	const older, newer = "501", "502"
	for i, tc := range []struct {
		name  string
		zero  bool
		rerun bool
		want  RunCounts
	}{
		{"the newer run is whole", false, false, RunCounts{Passed: 1, Failed: 1}},
		{"the newer run ended at a count of zero", true, false, RunCounts{Passed: 1, Failed: 1}},
		{"the older run then runs again in full", false, true, RunCounts{Passed: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, h := newMissedRig(t), missedHead(4720+i)
			r.attempt(h, older, 1, "2026-11-19T15:00:00Z")
			r.attempt(h, newer, 1, "2026-11-19T15:05:00Z")
			failed := completedSuite(h, newer, 1, "2026-11-19T15:08:00Z")
			if tc.zero {
				failed = suiteObservation(h, newer, contracts.GithubActionsAppID, "completed", "startup_failure", "2026-11-19T15:08:00Z")
			}
			r.record(concludedRun(h, "names", 104, newer, "failure", "06:00", "08:00"), failed)
			r.attemptEnds(h, newer, 1, "2026-11-19T15:08:00Z")
			r.record(concludedRun(h, "names", 101, older, "success", "20:00", "22:00"), completedSuite(h, older, 1, "2026-11-19T15:22:00Z"))
			r.attemptEnds(h, older, 1, "2026-11-19T15:22:00Z")
			if tc.rerun {
				r.attempt(h, older, 2, "2026-11-19T15:30:00Z")
				r.job(h, 201, 2)
				r.record(concludedRun(h, "names", 201, older, "success", "31:00", "32:00"), completedSuite(h, older, 1, "2026-11-19T15:32:00Z"))
				r.attemptEnds(h, older, 2, "2026-11-19T15:32:00Z")
			}
			r.wantSettled(h, 1, tc.want, "after the older run's job, which had waited for a runner")
		})
	}
}

func TestAnUnfinishedJobOfAnEarlierAttemptIsOver(t *testing.T) {
	t.Parallel()
	const docs, ci = "501", "502"
	for i, tc := range []struct {
		name, started string
		attempt       int
		settles       bool
	}{
		{"started before the rerun", "2026-11-19T15:01:00Z", 0, true},
		{"placed in the second of three attempts, with no start", "", 2, true},
		{"with no start and no place", "", 0, false},
		{"started after the rerun", "2026-11-19T15:10:30Z", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, h := newMissedRig(t), missedHead(4740+i)
			flow := func(suite string, n int, started, ended string) {
				t.Helper()
				if _, err := r.store.RecordSuiteEvent(t.Context(), contracts.SuiteEventObservation{Owner: h.owner, Repo: h.repo, Number: h.number, SHA: h.sha,
					SuiteID: suite, Event: "pull_request", Path: ".github/workflows/" + suite + ".yaml", RunID: "9" + suite, Attempt: n, RunStartedAt: started, RunEndedAt: ended}); err != nil {
					t.Fatal(err)
				}
			}
			flow(ci, 1, "2026-11-19T15:00:00Z", "2026-11-19T15:06:00Z")
			r.record(concludedRun(h, "test", 702, ci, "failure", "01:00", "05:00"), completedSuite(h, ci, 1, "2026-11-19T15:06:00Z"))
			if tc.attempt > 0 {
				r.job(h, 601, tc.attempt)
			}
			r.record(actionsRun(h, "test", 601, docs, tc.started, ""), completedSuite(h, docs, 1, "2026-11-19T15:06:00Z"))
			flow(docs, 1, "2026-11-19T15:00:00Z", "2026-11-19T15:06:00Z")
			flow(docs, 2, "2026-11-19T15:10:00Z", "2026-11-19T15:11:00Z")
			ended := "2026-11-19T15:11:00Z"
			if tc.attempt == 2 {
				ended = "2026-11-19T15:21:00Z"
				flow(docs, 3, "2026-11-19T15:20:00Z", ended)
			}
			r.record(suiteObservation(h, docs, contracts.GithubActionsAppID, "completed", "cancelled", ended))
			if !tc.settles {
				if got := r.settle(h); got != 0 {
					t.Fatalf("beside a job that may still run the head published %d settlements, want none", got)
				}
				return
			}
			sum := r.wantSettled(h, 1, RunCounts{Failed: 1, Unresolved: 1}, "after a rerun that got no job")
			if len(sum.FailingChecks) != 1 || sum.FailingChecks[0].URL != "https://example-host/runs/702" || sum.Running.Count != 0 || sum.Queued.Count != 0 {
				t.Fatalf("the settlement links %+v with %+v running and %+v queued; want run 702 failing and none unfinished",
					sum.FailingChecks, sum.Running, sum.Queued)
			}
		})
	}
}

func (r *missedRig) failureThenNewerPass(h head, olderStart string, postedIntoOlder ...contracts.CIObservation) {
	r.t.Helper()
	const older, newer = "501", "502"
	r.attempt(h, older, 1, olderStart)
	r.record(concludedRun(h, "test", 101, older, "failure", "01:00", "03:00"), completedSuite(h, older, 1, "2026-11-19T15:03:00Z"))
	r.attemptEnds(h, older, 1, "2026-11-19T15:03:00Z")
	r.record(postedIntoOlder...)
	r.attempt(h, newer, 1, "2026-11-19T15:05:00Z")
	r.record(concludedRun(h, "test", 201, newer, "success", "06:00", "08:00"), completedSuite(h, newer, 1, "2026-11-19T15:08:00Z"))
	r.attemptEnds(h, newer, 1, "2026-11-19T15:08:00Z")
}

func TestAPassOfANewerRunReplacesNothingWhereTheOlderRunLacksAnAttempt(t *testing.T) {
	t.Parallel()
	const older, newer, first, second = "501", "502", "2026-11-19T15:03:00Z", "2026-11-19T15:13:00Z"
	zero := func(h head) contracts.CIObservation {
		return suiteObservation(h, older, contracts.GithubActionsAppID, "completed", "cancelled", first)
	}
	for i, tc := range []struct {
		name  string
		ended bool
		told  func(h head) []contracts.CIObservation
		want  RunCounts
	}{
		{"it holds a job more than GitHub counts, and no end is on record", false, func(h head) []contracts.CIObservation {
			return []contracts.CIObservation{concludedRun(h, "test", 101, older, "failure", "01:00", "03:00"), completedSuite(h, older, 1, first),
				concludedRun(h, "test", 102, older, "failure", "11:00", "13:00"), completedSuite(h, older, 1, second)}
		}, RunCounts{Passed: 1, Failed: 2}},
		{"its first attempt had no job, so the count fits", true, func(h head) []contracts.CIObservation {
			return []contracts.CIObservation{zero(h), concludedRun(h, "test", 102, older, "failure", "11:00", "13:00"), completedSuite(h, older, 1, second)}
		}, RunCounts{Passed: 1, Failed: 1}},
		{"GitHub counted its first attempt at zero beside a job", true, func(h head) []contracts.CIObservation {
			return []contracts.CIObservation{concludedRun(h, "test", 101, older, "cancelled", "01:00", "02:00"), zero(h),
				concludedRun(h, "test", 102, older, "failure", "11:00", "13:00")}
		}, RunCounts{Passed: 1, Failed: 1, Cancelled: 1}},
		{"a listing gave the rerun's job the number of the attempt on record", true, func(h head) []contracts.CIObservation {
			listed := concludedRun(h, "test", 102, older, "failure", "11:00", "13:00")
			listed.RunAttempt = 1
			return []contracts.CIObservation{zero(h), listed, completedSuite(h, older, 1, second)}
		}, RunCounts{Passed: 1, Failed: 1}},
		{"it holds a rerun's copy of a skipped job, and the rerun completed its suite again", true, func(h head) []contracts.CIObservation {
			return []contracts.CIObservation{concludedRun(h, "test", 101, older, "failure", "01:00", "03:00"), completedSuite(h, older, 2, first),
				concludedRun(h, "deploy", 102, older, "skipped", "11:00", "02:59"), completedSuite(h, older, 2, second)}
		}, RunCounts{Passed: 1, Failed: 1, Skipped: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, h := newMissedRig(t), missedHead(4740+i)
			r.attempt(h, older, 1, "2026-11-19T15:00:00Z")
			r.attempt(h, newer, 1, "2026-11-19T15:05:00Z")
			if tc.ended {
				r.attemptEnds(h, older, 1, first)
			}
			r.record(tc.told(h)...)
			r.record(concludedRun(h, "test", 201, newer, "success", "20:00", "22:00"), completedSuite(h, newer, 1, "2026-11-19T15:22:00Z"))
			r.attemptEnds(h, newer, 1, "2026-11-19T15:22:00Z")
			r.wantSettled(h, 1, tc.want, "after a rerun of the older run that nothing told of")
		})
	}
	for i, posted := range []string{"00:30", "04:00"} {
		t.Run("a run posted into the older run at "+posted+" is no sign of one", func(t *testing.T) {
			t.Parallel()
			r, h := newMissedRig(t), missedHead(4747+i)
			r.failureThenNewerPass(h, "2026-11-19T15:00:00Z", postedReport(h, "report", 150, older, "success", posted))
			if sum := r.wantSettled(h, 1, RunCounts{Passed: 2}, "with nothing lost"); !slices.Equal(sum.SupersededRunIDs, []uint64{101}) {
				t.Fatalf("runs %v are replaced, want the older failure alone", sum.SupersededRunIDs)
			}
		})
	}
	t.Run("the newer run lacks one", func(t *testing.T) {
		t.Parallel()
		r, h := newMissedRig(t), missedHead(4749)
		r.attempt(h, older, 1, "2026-11-19T15:00:00Z")
		r.attempt(h, newer, 1, "2026-11-19T15:05:00Z")
		r.record(concludedRun(h, "test", 101, older, "failure", "01:00", "03:00"), completedSuite(h, older, 1, first),
			concludedRun(h, "test", 201, newer, "success", "06:00", "08:00"), concludedRun(h, "test", 202, newer, "success", "11:00", "13:00"), completedSuite(h, newer, 1, second))
		r.wantSettled(h, 1, RunCounts{Passed: 2, Failed: 1}, "after a rerun of the newer run that nothing told of")
	})
}

func TestASkippedJobThatGitHubStartsAfterItsRunsEndKeepsNoOldFailure(t *testing.T) {
	t.Parallel()
	const older, newer = "501", "502"
	type job struct{ conclusion, started, done string }
	for i, tc := range []struct {
		name, result string
		older, newer []job
		uncounted    int
		replaced     bool
	}{
		{"ten seconds after the older run's end", "failure", []job{{"skipped", "03:10", "02:59"}}, nil, 0, true},
		{"after the end of an older run that was cancelled", "cancelled", []job{{"skipped", "03:03", "03:00"}}, nil, 0, true},
		{"after the newer run's end", "failure", nil, []job{{"skipped", "08:03", "07:59"}}, 0, true},
		{"after the end of both", "failure", []job{{"skipped", "03:03", "02:59"}}, []job{{"skipped", "08:03", "07:59"}}, 0, true},
		{"beside another job of its name", "failure", []job{{"skipped", "02:59", "02:59"}, {"skipped", "03:03", "02:59"}}, nil, 0, true},
		{"beside another late job of its name", "failure", []job{{"skipped", "03:03", "02:59"}, {"skipped", "03:07", "02:59"}}, nil, 0, true},
		{"beside another job of its name, one more than GitHub counts", "failure", []job{{"skipped", "02:59", "02:59"}, {"skipped", "03:03", "02:59"}}, nil, 1, false},
		{"beside another late job of its name, one more than GitHub counts", "failure", []job{{"skipped", "03:03", "02:59"}, {"skipped", "03:07", "02:59"}}, nil, 1, false},
		{"after the end of an older run in which GitHub counts no job", "failure", []job{{"skipped", "03:03", "02:59"}}, nil, 2, false},
		{"eleven seconds after the older run's end", "failure", []job{{"skipped", "03:11", "02:59"}}, nil, 0, false},
		{"twenty minutes after it, as a rerun's copy", "failure", []job{{"skipped", "23:00", "02:59"}}, nil, 0, false},
		{"done after the end too", "failure", []job{{"skipped", "03:03", "03:01"}}, nil, 0, false},
		{"done at a time GitHub does not give", "failure", []job{{"skipped", "03:03", ""}}, nil, 0, false},
		{"not skipped", "failure", []job{{"success", "03:03", "02:59"}}, nil, 0, false},
		{"cancelled, not skipped", "failure", []job{{"cancelled", "03:03", "02:59"}}, nil, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, h := newMissedRig(t), missedHead(4820+i)
			want := RunCounts{Passed: 1}
			run := func(suite, name string, id uint64, started, done, result string, jobs []job, uncounted int) {
				r.attempt(h, suite, 1, "2026-11-19T15:"+started+"Z")
				runs := []contracts.CIObservation{concludedRun(h, "test", id, suite, result, started, done)}
				for i, late := range jobs {
					observation := concludedRun(h, name, id+1+uint64(i), suite, late.conclusion, late.started, cmp.Or(late.done, late.started))
					if late.done == "" {
						observation.CompletedAt = ""
					}
					runs = append(runs, observation)
					switch late.conclusion {
					case "skipped":
						want.Skipped++
					case "cancelled":
						want.Cancelled++
					default:
						want.Passed++
					}
				}
				completed := completedSuite(h, suite, len(runs)-uncounted, "2026-11-19T15:"+done+"Z")
				completed.SuiteNoRuns = completed.SuiteLatestRuns == 0
				r.record(append(runs, completed)...)
				r.attemptEnds(h, suite, 1, "2026-11-19T15:"+done+"Z")
			}
			run(older, "deploy", 101, "01:00", "03:00", tc.result, tc.older, tc.uncounted)
			run(newer, "publish", 201, "06:00", "08:00", "success", tc.newer, 0)
			var replaced []uint64
			switch {
			case tc.replaced:
				replaced = []uint64{101}
			case tc.result == "failure":
				want.Failed++
			}
			if sum := r.wantSettled(h, 1, want, tc.name); !slices.Equal(sum.SupersededRunIDs, replaced) {
				t.Errorf("runs %v are replaced, want %v", sum.SupersededRunIDs, replaced)
			}
		})
	}
}

func TestALateSkippedJobIsASignUntilGitHubCountsItsRunsJobs(t *testing.T) {
	t.Parallel()
	const suite, ended = "501", "2026-11-19T15:03:00Z"
	r, h := newMissedRig(t), missedHead(4838)
	r.attempt(h, suite, 1, "2026-11-19T15:01:00Z")
	r.record(concludedRun(h, "test", 101, suite, "success", "01:00", "03:00"), concludedRun(h, "deploy", 102, suite, "skipped", "03:03", "02:59"),
		concludedRun(h, "report", 103, suite, "skipped", "03:04", "02:59"), completedSuite(h, suite, 0, ended))
	r.attemptEnds(h, suite, 1, ended)
	for _, count := range []int{0, 3} {
		if count > 0 {
			r.record(completedSuite(h, suite, count, ended))
		}
		st := getState(t, r.store, h.owner, h.repo, h.number, h.sha)
		if got, want := (HeadRecord{state: st}).LacksAnAttempt(""), count == 0; got != want {
			t.Errorf("with a count of %d, the run lacks an attempt: %v, want %v", count, got, want)
		}
	}
}

func TestALateSkippedJobOfARerunIsASignOnlyWhereItsAttemptIsInDoubt(t *testing.T) {
	t.Parallel()
	const older, newer = "501", "502"
	for i, tc := range []struct {
		name     string
		started  string
		count    int
		told     func(r *missedRig, h head, late contracts.CIObservation)
		replaced bool
	}{
		{"a read gave its number", "08:03", 2, func(r *missedRig, _ head, late contracts.CIObservation) {
			r.listing(2, late)
		}, true},
		{"a read gave its number twenty minutes after the end", "28:00", 2, func(r *missedRig, _ head, late contracts.CIObservation) {
			r.listing(2, late)
		}, false},
		{"a read gave its number to two jobs of its name", "08:03", 3, func(r *missedRig, h head, late contracts.CIObservation) {
			r.listing(2, concludedRun(h, "deploy", 203, newer, "skipped", "05:01", "01:00"), late)
		}, true},
		{"a read gave its number to one job more than GitHub counts", "08:03", 2, func(r *missedRig, h head, late contracts.CIObservation) {
			r.listing(2, concludedRun(h, "deploy", 203, newer, "skipped", "05:01", "01:00"), late)
		}, false},
		{"it has no number", "08:03", 1, func(r *missedRig, _ head, late contracts.CIObservation) {
			r.record(late)
		}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, h := newMissedRig(t), missedHead(4840+i)
			r.attempt(h, newer, 1, "2026-11-19T15:00:00Z")
			r.record(concludedRun(h, "test", 201, newer, "success", "01:00", "02:00"), concludedRun(h, "deploy", 202, newer, "skipped", "01:00", "01:00"),
				completedSuite(h, newer, 2, "2026-11-19T15:02:00Z"))
			r.attemptEnds(h, newer, 1, "2026-11-19T15:02:00Z")
			r.attempt(h, older, 1, "2026-11-19T15:00:30Z")
			r.record(concludedRun(h, "test", 101, older, "failure", "01:00", "03:00"), completedSuite(h, older, 1, "2026-11-19T15:03:00Z"))
			r.attemptEnds(h, older, 1, "2026-11-19T15:03:00Z")
			r.attempt(h, newer, 2, "2026-11-19T15:05:00Z")
			r.job(h, 205, 2)
			r.record(concludedRun(h, "test", 205, newer, "success", "06:00", "08:00"), completedSuite(h, newer, tc.count, "2026-11-19T15:08:00Z"))
			r.attemptEnds(h, newer, 2, "2026-11-19T15:08:00Z")
			if tc.count > 1 {
				if got := r.settle(h); got != 0 {
					t.Fatalf("with a job of the rerun missing the head published %d settlements, want none", got)
				}
			}
			tc.told(r, h, concludedRun(h, "deploy", 204, newer, "skipped", tc.started, "01:00"))
			if got := r.settle(h); got != 1 {
				t.Fatalf("with every job of the rerun on record the head published %d settlements, want 1", got)
			}
			sum := r.settled()
			if got := slices.Contains(sum.SupersededRunIDs, uint64(101)); got != tc.replaced || (sum.RunCounts.Failed == 0) != tc.replaced {
				t.Errorf("the older failure is replaced: %v, want %v; the settlement counts %+v with %v replaced", got, tc.replaced, *sum.RunCounts, sum.SupersededRunIDs)
			}
		})
	}
}

func TestARunWithNoRecordedStartIsReplacedByNothing(t *testing.T) {
	t.Parallel()
	r, h := newMissedRig(t), missedHead(4751)
	r.failureThenNewerPass(h, "")
	if sum := r.wantSettled(h, 1, RunCounts{Passed: 1, Failed: 1}, "with no start of the older run on record"); len(sum.SupersededRunIDs) > 0 {
		t.Fatalf("runs %v are replaced, want none", sum.SupersededRunIDs)
	}
}
