package main

import (
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

func (r *backfillRig) touched(sha, name string) (cievents.Gap, bool) {
	r.t.Helper()
	head, err := cievents.Read(r.t.Context(), r.db.Pool, backfillRepo, sha)
	if err != nil {
		r.t.Fatalf("read the record of %s: %v", sha, err)
	}
	return head.Touched(name)
}

func (r *backfillRig) ownGaps(sha, name string) []string {
	r.t.Helper()
	head, err := cievents.Read(r.t.Context(), r.db.Pool, backfillRepo, sha)
	if err != nil {
		r.t.Fatalf("read the record of %s: %v", sha, err)
	}
	var reasons []string
	for _, gap := range head.Missing {
		if gap.Name == name {
			reasons = append(reasons, gap.Reason)
		}
	}
	return reasons
}

func statusSeries(id int64, context, first string, newest time.Time, login string, creatorID int64, n int) []map[string]any {
	series := []map[string]any{fakeStatusAt(id, context, first, newest, login, creatorID)}
	for i := 1; i < n; i++ {
		series = append(series, fakeStatusAt(id-int64(i), context, "pending", newest.Add(-time.Duration(i)*time.Second), "legion-bot[bot]", 77))
	}
	return series
}

func listsRead(requests []backfillRequest, sha string) bool {
	read := map[string]bool{"/check-runs": false, "/check-suites": false, "/actions/runs": false, "/statuses": false}
	for _, request := range headRequests(requests, sha) {
		for list := range read {
			if strings.HasSuffix(request.path, list) {
				read[list] = true
			}
		}
	}
	for _, done := range read {
		if !done {
			return false
		}
	}
	return true
}

type stepCounts struct {
	listed, read, wholeBefore, covered, held, published, notWhole, capped int
}

func countsOf(line backfillLastLine) stepCounts {
	return stepCounts{
		listed: line.listed, read: line.read, wholeBefore: line.wholeBefore, covered: line.covered, held: line.held,
		published: line.published, notWhole: line.notWhole, capped: line.capped,
	}
}

// `envoy-dispatch ci-backfill` on a database and a fake GitHub of its own, the lane's activations
// recorded through the CI intake, over thirteen heads.
//
//   - B1, an open head with no row, whose status list holds no status; B2, an open head with rows
//     and one gap (a completed suite with one run of two), whose list holds a status of a context
//     the record lacks; B3, whole but for one status context that a recorded lane gap makes an
//     incomplete read, GitHub's newest of it the one the record holds; B4, whole with no status; B5, of a pull request merged 31 days before, with no
//     row; B7, an open head whole until a second lane gap withholds a newer status of its context.
//     Every fact of B1-B4 and B7 has a GitHub time 5 minutes 30 seconds to 6 minutes after the
//     activation's stored time, and so do the fake's answers for them.
//   - B6, a merge-group head that is no pull request's, whose contexts are an incomplete read after
//     the first lane gap; a status GitHub created before the first activation that the intake
//     applied after it; and a status GitHub created 5:45 after the first activation that the intake
//     applied after the second lane gap and before the second activation.
//   - B8, open at the activation, holding an older success the intake applied from a delivery after
//     it; its status list holds that context's newer failure, created before the activation, on
//     page 1 and a failure of a context the record lacks on page 2. B9 is like B8, its list 11 full
//     pages. B10, pushed before the activation, and B11, whose pull request Dispatch first records
//     after it, each hold an older success created before the activation and applied after it,
//     GitHub's newest of the context a failure created before it.
//   - B12, first pushed after the activation, every fact 4 to 5 minutes after it. B13, pushed before
//     the activation, holds only another App's suite created before it and that suite's runs,
//     started more than 5 minutes after it.
//
// Before either run B8-B13 read not whole, B6's second context by the activation rule. The
// --statuses-only run reads only the status lists of the open heads whose record holds a row and
// reads not whole: B2's listed status then has a row and B3's context reads complete, while B8-B13
// stay not whole. A second lane gap then makes B7's context incomplete. The full run reads B1, B2,
// B3, B7, B8 (its list to its end), B9 (10 pages, not the 11th) and B10-B13, never B4, B5 or B6;
// then each head but B9 reads whole, each context as GitHub's newest status. After
// a suspension and a second activation B6's third context reads incomplete by the rule, and a third
// full run reads every open head again, B4 among them, never B5 or B6. Each row a run adds or
// rewrites holds one of that run's own lane messages (backfill:<kind>:…), and every call counts
// under ci_backfill.
//
// Mutants (each fails): the rule applied after the first activation alone, so the second marks
// nothing and the third run reads no head, B4 among them; a cover of any activation counted after
// the second, so the third run skips B8 and B10-B13; the eighth head's list read ended once its held
// contexts were seen; a cover published by --statuses-only, so B8 and B10 read whole after it; a
// cover published after the 10-page cut, so B9 reads whole; a status list read to an eleventh page;
// the rule's time taken from the first activation, so B6's third context reads complete and B4
// whole after the second; a status's apply time taken as its GitHub time, so B8-B11 read whole
// before either run; a margin of no time, so B12 reads whole before the full run; the open heads
// Dispatch held at the activation taken as the rule, so B11 reads whole before the full run; a full
// run of the heads with no row alone; --statuses-only skipping B3, whose context a lane gap made
// incomplete; a full run of B4, which is whole; B5, merged 31 days before, read; merge-group heads
// listed, so B6 is read; a full run skipping heads whose only gaps are lane gaps (B3, B7); an answer
// equal to the held status ending no incomplete read (B3); no activation rule at a merge-group head
// (B6's second context).
func TestTheBackfillStep(t *testing.T) {
	start := time.Now().UTC().Truncate(time.Second)
	rig := newBackfillRig(t, start)
	rig.forgetActivation()
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	b1, b2, b3, b4, b5, b6, b7 := backfillSHA(1), backfillSHA(2), backfillSHA(3), backfillSHA(4), backfillSHA(5), backfillSHA(6), backfillSHA(7)
	b8, b9, b10, b11, b12, b13 := backfillSHA(8), backfillSHA(9), backfillSHA(10), backfillSHA(11), backfillSHA(12), backfillSHA(13)
	open := []string{b1, b2, b3, b4, b7, b8, b9, b10, b11, b12, b13}
	const b6Gapped, b6Before, b6Between = "ci/b6-gapped", "ci/b6-before", "ci/b6-between"

	rig.mergedPR(5, b5, start.Add(-31*24*time.Hour))
	rig.exec(`insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, conclusion,
			run_started_at, updated_at, first_stored_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (600, 1, 60, $1, $2, '.github/workflows/ci.yaml', 'merge_group', 'completed', 'success', $3, $3, now(), now(), now(),
			1, 1, 'mg-600')`, backfillRepo, b6, start.Add(-2*time.Hour))
	rig.openPR(8, b8)
	rig.openPR(9, b9)
	rig.deliverStatus(b6, b6Gapped, "success", 6001, start.Add(-2*time.Hour), "legion-bot[bot]", 77)
	if gap, ok := rig.touched(b6, b6Gapped); !ok || gap.Reason != cievents.GapLaneNotActive {
		t.Fatalf("before any activation B6's context reads %+v (touched %t), want the lane's %s", gap, ok, cievents.GapLaneNotActive)
	}
	rig.openPR(10, b10)
	rig.openPR(13, b13)

	rig.activate(1, "step-activation")
	a1 := rig.moveLaneControl(1, 20*time.Minute)
	at := func(minutes, seconds int) time.Time {
		return a1.Add(time.Duration(minutes)*time.Minute + time.Duration(seconds)*time.Second).Truncate(time.Second)
	}

	rig.openPR(3, b3)
	rig.storeRunAt(b3, 301, 31, "build", at(5, 30))
	rig.storeStatusAt(b3, "ci/b3", "success", 3001, at(5, 40))
	rig.clock.Advance(rig.recordLaneGap(time.Now().UTC()).Sub(rig.clock.Now()))
	rig.deliverStatus(b6, b6Before, "success", 6002, at(-20, 0), "legion-bot[bot]", 77)
	rig.deliverStatus(b8, "ci/b8", "success", 8100, at(-40, 0), "legion-bot[bot]", 77)
	rig.deliverStatus(b9, "ci/b9", "success", 9100, at(-40, 0), "legion-bot[bot]", 77)
	rig.deliverStatus(b10, "ci/b10", "success", 10001, at(-25, 0), "legion-bot[bot]", 77)
	rig.openPR(11, b11)
	rig.deliverStatus(b11, "ci/b11", "success", 11001, at(-24, 0), "legion-bot[bot]", 77)
	rig.openPR(12, b12)
	rig.storeSuiteAt(b12, 121, 1, at(4, 30))
	rig.storeCheckRunAt(b12, 1201, 121, "build", at(4, 30), at(4, 35))
	rig.storeStatusAt(b12, "ci/b12", "success", 12001, at(4, 45))
	rig.storeSuiteAt(b13, 131, 2, at(-10, 0))
	rig.storeCheckRunAt(b13, 1301, 131, "lint", at(-10, 0), at(5, 30))
	rig.storeCheckRunAt(b13, 1302, 131, "test", at(-10, 0), at(5, 40))
	rig.openPR(1, b1)
	rig.openPR(2, b2)
	rig.storeSuiteAt(b2, 21, 2, at(5, 30))
	rig.storeCheckRunAt(b2, 201, 21, "build", at(5, 30), at(5, 31))
	rig.openPR(4, b4)
	rig.storeRunAt(b4, 401, 41, "build", at(5, 30))
	rig.openPR(7, b7)
	rig.storeRunAt(b7, 701, 71, "build", at(5, 30))
	rig.storeStatusAt(b7, "ci/b7", "success", 7001, at(5, 35))

	rig.github.head(b1, &fakeHead{
		runs:         []map[string]any{fakeRunAt(101, 11, b1, "build", actionsApp, at(5, 30), at(5, 32))},
		suites:       []map[string]any{fakeSuiteAt(11, b1, 1, actionsApp, at(5, 30))},
		workflowRuns: []map[string]any{fakeWorkflowRunAt(901, 11, b1, at(5, 35))},
	})
	rig.github.head(b2, &fakeHead{
		runs: []map[string]any{
			fakeRunAt(201, 21, b2, "build", otherCIApp, at(5, 30), at(5, 31)), fakeRunAt(202, 21, b2, "test", otherCIApp, at(5, 30), at(5, 33)),
		},
		suites:   []map[string]any{fakeSuiteAt(21, b2, 2, otherCIApp, at(5, 30))},
		statuses: []map[string]any{fakeStatusAt(2001, "ci/b2", "success", at(5, 50), "b2-ci[bot]", 2)},
	})
	rig.github.head(b3, &fakeHead{
		runs:     []map[string]any{fakeRunAt(301, 31, b3, "build", otherCIApp, at(5, 30), at(5, 31))},
		suites:   []map[string]any{fakeSuiteAt(31, b3, 1, otherCIApp, at(5, 30))},
		statuses: []map[string]any{fakeStatusAt(3001, "ci/b3", "success", at(5, 40), "legion-bot[bot]", 77)},
	})
	rig.github.head(b4, &fakeHead{
		runs:   []map[string]any{fakeRunAt(401, 41, b4, "build", otherCIApp, at(5, 30), at(5, 31))},
		suites: []map[string]any{fakeSuiteAt(41, b4, 1, otherCIApp, at(5, 30))},
	})
	rig.github.head(b5, &fakeHead{runs: []map[string]any{fakeCheckRun(501, 51, b5, "build", "completed", "success")}})
	rig.github.head(b6, &fakeHead{statuses: []map[string]any{fakeStatusAt(6009, b6Gapped, "failure", at(-1, 0), "legion-bot[bot]", 77)}})
	rig.github.head(b7, &fakeHead{
		runs:   []map[string]any{fakeRunAt(701, 71, b7, "build", otherCIApp, at(5, 30), at(5, 31))},
		suites: []map[string]any{fakeSuiteAt(71, b7, 1, otherCIApp, at(5, 30))},
		statuses: []map[string]any{
			fakeStatusAt(7002, "ci/b7", "failure", at(5, 55), "b7-ci[bot]", 7), fakeStatusAt(7001, "ci/b7", "success", at(5, 35), "legion-bot[bot]", 77),
		},
	})
	rig.github.head(b8, &fakeHead{statuses: slices.Concat(
		statusSeries(8299, "ci/b8", "failure", at(-30, 0), "other-ci[bot]", 5, 99),
		[]map[string]any{fakeStatusAt(8100, "ci/b8", "success", at(-40, 0), "legion-bot[bot]", 77)},
		[]map[string]any{fakeStatusAt(8050, "ci/b8-page2", "failure", at(-45, 0), "page-two-ci[bot]", 6)},
	)})
	rig.github.head(b9, &fakeHead{statuses: slices.Concat(
		statusSeries(9299, "ci/b9", "failure", at(-30, 0), "other-ci[bot]", 5, 99),
		[]map[string]any{fakeStatusAt(9100, "ci/b9", "success", at(-40, 0), "legion-bot[bot]", 77)},
		statusSeries(9050, "ci/b9-page2", "failure", at(-45, 0), "page-two-ci[bot]", 6, 1000),
	)})
	rig.github.head(b10, &fakeHead{statuses: []map[string]any{
		fakeStatusAt(10002, "ci/b10", "failure", at(-15, 0), "b10-ci[bot]", 10), fakeStatusAt(10001, "ci/b10", "success", at(-25, 0), "legion-bot[bot]", 77),
	}})
	rig.github.head(b11, &fakeHead{statuses: []map[string]any{
		fakeStatusAt(11002, "ci/b11", "failure", at(-14, 0), "b11-ci[bot]", 11), fakeStatusAt(11001, "ci/b11", "success", at(-24, 0), "legion-bot[bot]", 77),
	}})
	rig.github.head(b12, &fakeHead{
		runs:     []map[string]any{fakeRunAt(1201, 121, b12, "build", otherCIApp, at(4, 30), at(4, 35))},
		suites:   []map[string]any{fakeSuiteAt(121, b12, 1, otherCIApp, at(4, 30))},
		statuses: []map[string]any{fakeStatusAt(12001, "ci/b12", "success", at(4, 45), "legion-bot[bot]", 77)},
	})
	rig.github.head(b13, &fakeHead{
		runs: []map[string]any{
			fakeRunAt(1301, 131, b13, "lint", otherCIApp, at(-10, 0), at(5, 30)), fakeRunAt(1302, 131, b13, "test", otherCIApp, at(-10, 0), at(5, 40)),
		},
		suites: []map[string]any{fakeSuiteAt(131, b13, 2, otherCIApp, at(-10, 0))},
	})

	for _, sha := range []string{b4, b7} {
		if !rig.whole(sha) {
			t.Fatalf("before either run %s reads not whole; every fact of it was made after the activation", sha)
		}
	}
	if rig.known(b1) || rig.whole(b2) {
		t.Fatalf("before either run B1 reads known %t and B2 whole %t, want neither", rig.known(b1), rig.whole(b2))
	}
	if gap, ok := rig.touched(b3, "ci/b3"); !ok || gap.Reason != cievents.GapStatusBeforeLaneGap {
		t.Fatalf("before either run B3's context reads %+v (touched %t), want %s", gap, ok, cievents.GapStatusBeforeLaneGap)
	}
	for _, sha := range []string{b8, b9, b10, b11, b12, b13} {
		if rig.whole(sha) {
			t.Errorf("before either run head %s reads whole", sha)
		}
	}
	for _, name := range []struct{ sha, name string }{
		{b8, "ci/b8"}, {b9, "ci/b9"}, {b10, "ci/b10"}, {b11, "ci/b11"}, {b12, "ci/b12"}, {b12, "build"}, {b13, "lint"}, {b6, b6Before},
	} {
		if got := rig.ownGaps(name.sha, name.name); !slices.Equal(got, []string{cievents.GapBeforeActivation}) {
			t.Errorf("before either run %s's %s has the gaps %v, want %s alone", name.sha, name.name, got, cievents.GapBeforeActivation)
		}
	}
	if gap, ok := rig.touched(b6, b6Before); !ok || gap.Reason != cievents.GapBeforeActivation {
		t.Errorf("before either run B6's second context reads %+v (touched %t), want %s", gap, ok, cievents.GapBeforeActivation)
	}
	if got := rig.ownGaps(b6, b6Gapped); !slices.Contains(got, cievents.GapStatusBeforeLaneGap) {
		t.Errorf("before either run B6's first context has the gaps %v, want %s among them", got, cievents.GapStatusBeforeLaneGap)
	}

	type stepRun struct {
		requests []backfillRequest
		line     backfillLastLine
		written  []string
	}
	backfill := func(name string, args ...string) stepRun {
		t.Helper()
		recorder := newBackfillCallerTransport(t, rig.github.url)
		rig.network = recorder
		seen, held, started := len(rig.github.seen()), rig.deliveries(), rig.clock.Now().UTC()
		code, out := rig.run(append(args, "--steady-hour", "acme=5400")...)
		if code != 0 {
			t.Fatalf("%s exited %d:\n%s", name, code, out)
		}
		t.Logf("%s:\n%s", name, out)
		run := stepRun{requests: rig.github.seen()[seen:], line: lastLine(t, out)}
		counted := 0
		recorder.mu.Lock()
		for request, callers := range recorder.callers {
			for _, caller := range callers {
				if caller != ciBackfillCaller {
					t.Errorf("%s: %s counted under %q, want %q", name, request, caller, ciBackfillCaller)
				}
				if request != "GET /rate_limit" {
					counted++
				}
			}
		}
		recorder.mu.Unlock()
		if run.line.calls != counted || counted == 0 {
			t.Errorf("%s: the last line counts %d GitHub calls, want the %d the transport saw, GET /rate_limit left out", name, run.line.calls, counted)
		}
		own := ":" + strconv.FormatInt(started.UnixNano(), 10)
		for key, delivery := range rig.deliveries() {
			if delivery == held[key] {
				continue
			}
			run.written = append(run.written, key)
			kind, _, _ := strings.Cut(key, ":")
			if !strings.HasPrefix(delivery, "backfill:"+kind+":"+backfillRepo+":") || !strings.HasSuffix(delivery, own) {
				t.Errorf("%s: %s is held under %q, not one of the run's own messages (backfill:%s:%s:…%s)", name, key, delivery, kind, backfillRepo, own)
			}
		}
		slices.Sort(run.written)
		return run
	}
	notRead := func(name string, requests []backfillRequest, shas ...string) {
		t.Helper()
		for _, sha := range shas {
			if named := headRequests(requests, sha); len(named) != 0 {
				t.Errorf("%s read head %s: %v", name, sha, named)
			}
		}
	}
	wrote := func(name string, run stepRun, want ...string) {
		t.Helper()
		slices.Sort(want)
		if !slices.Equal(run.written, want) {
			t.Errorf("%s added or rewrote the rows %v, want %v", name, run.written, want)
		}
	}
	status := func(sha, name string) string { return "status:" + sha + ":" + name }

	only := backfill("the --statuses-only run", "--statuses-only")
	for _, request := range only.requests {
		for _, list := range []string{"/check-runs", "/check-suites", "/actions/runs"} {
			if strings.HasSuffix(request.path, list) {
				t.Errorf("the --statuses-only run read %v; it reads no check run, suite or workflow run", request)
			}
		}
	}
	notRead("the --statuses-only run", only.requests, b1, b4, b5, b6, b7)
	wrote("the --statuses-only run", only, status(b2, "ci/b2"), status(b8, "ci/b8"), status(b9, "ci/b9"), status(b10, "ci/b10"),
		status(b11, "ci/b11"))
	for _, sha := range []string{b2, b3} {
		if statusPagesRead(only.requests, sha) == 0 {
			t.Errorf("the --statuses-only run did not read the status list of %s", sha)
		}
	}
	if got := rig.heldStatus(b2, "ci/b2"); got != (heldStatus{state: "success", held: true}) {
		t.Errorf("after the --statuses-only run B2's listed status is held as %+v, want success", got)
	}
	if gap, ok := rig.touched(b3, "ci/b3"); ok {
		t.Errorf("after the --statuses-only run B3's context still reads %+v", gap)
	}
	if got := rig.heldStatus(b3, "ci/b3"); got != (heldStatus{state: "success", held: true}) {
		t.Errorf("after the --statuses-only run B3's context is held as %+v, want success", got)
	}
	for _, sha := range []string{b8, b9, b10, b11, b12, b13} {
		if rig.whole(sha) {
			t.Errorf("after the --statuses-only run head %s reads whole", sha)
		}
	}
	if got, want := countsOf(only.line), (stepCounts{listed: 11, read: 8, held: 6, published: 7, notWhole: 7}); got != want {
		t.Errorf("the --statuses-only run's last line counts %+v, want %+v", got, want)
	}

	rig.recordLaneGap(time.Now().UTC())
	if gap, ok := rig.touched(b7, "ci/b7"); !ok || gap.Reason != cievents.GapStatusBeforeLaneGap {
		t.Fatalf("after the second lane gap B7's context reads %+v (touched %t), want %s", gap, ok, cievents.GapStatusBeforeLaneGap)
	}
	rig.deliverStatus(b6, b6Between, "success", 6003, at(5, 45), "legion-bot[bot]", 77)
	if got := rig.ownGaps(b6, b6Between); len(got) != 0 {
		t.Errorf("before the second activation B6's third context has the gaps %v, want none", got)
	}

	rig.clock.Advance(time.Hour)
	full := backfill("the full run")
	for _, sha := range []string{b1, b2, b3, b7, b8, b9, b10, b11, b12, b13} {
		if !listsRead(full.requests, sha) {
			t.Errorf("the full run did not read each list of %s: %v", sha, headRequests(full.requests, sha))
		}
	}
	notRead("the full run", full.requests, b4, b5, b6)
	wrote("the full run", full, "check_run:101", "check_suite:11", "workflow_run:901:1", "check_run:202", status(b7, "ci/b7"),
		status(b8, "ci/b8-page2"), status(b9, "ci/b9-page2"))
	if got := statusPages(full.requests, b8); fmt.Sprint(got) != "[1 2]" {
		t.Errorf("the full run read pages %v of B8's status list, want [1 2], to its end", got)
	}
	if got := statusPages(full.requests, b9); fmt.Sprint(got) != "[1 2 3 4 5 6 7 8 9 10]" {
		t.Errorf("the full run read pages %v of B9's status list, want 1 to 10 and not the 11th", got)
	}
	for _, sha := range []string{b1, b2, b3, b7, b8, b10, b11, b12, b13} {
		if !rig.whole(sha) {
			t.Errorf("after the full run head %s reads not whole", sha)
		}
	}
	if rig.whole(b9) {
		t.Errorf("after the full run B9 reads whole; its status list was cut at 10 pages")
	}
	for _, c := range []struct {
		sha, name string
		want      heldStatus
	}{
		{b7, "ci/b7", heldStatus{state: "failure", held: true}},
		{b8, "ci/b8", heldStatus{state: "failure", held: true}},
		{b8, "ci/b8-page2", heldStatus{state: "failure", held: true}},
		{b10, "ci/b10", heldStatus{state: "failure", held: true}},
		{b11, "ci/b11", heldStatus{state: "failure", held: true}},
	} {
		if got := rig.heldStatus(c.sha, c.name); got != c.want {
			t.Errorf("after the full run %s's %s is held as %+v, want %+v", c.sha, c.name, got, c.want)
		}
	}
	if got, want := countsOf(full.line), (stepCounts{listed: 11, read: 10, covered: 5, held: 1, published: 30, notWhole: 1, capped: 1}); got != want {
		t.Errorf("the full run's last line counts %+v, want %+v", got, want)
	}
	for _, name := range []string{b6Gapped, b6Before} {
		if _, ok := rig.touched(b6, name); !ok {
			t.Errorf("after both runs B6's %s reads complete, want an incomplete read", name)
		}
	}

	rig.suspend(2, "step-rollback")
	rig.activate(3, "step-roll-forward")
	a2 := rig.moveLaneControl(3, 11*time.Minute)
	if at(6, 0).After(a2.Add(5 * time.Minute)) {
		t.Fatalf("the second activation's time %s is not more than a minute after the first's %s", a2, a1)
	}
	if got := rig.ownGaps(b6, b6Between); !slices.Equal(got, []string{cievents.GapBeforeActivation}) {
		t.Errorf("after the second activation B6's third context has the gaps %v, want %s alone", got, cievents.GapBeforeActivation)
	}
	if rig.whole(b4) {
		t.Errorf("after the second activation B4 reads whole")
	}

	rig.clock.Advance(time.Hour)
	third := backfill("the third run")
	for _, sha := range open {
		if !listsRead(third.requests, sha) {
			t.Errorf("the third run did not read each list of %s: %v", sha, headRequests(third.requests, sha))
		}
	}
	notRead("the third run", third.requests, b5, b6)
	wrote("the third run", third)
	for _, sha := range open {
		if sha != b9 && !rig.whole(sha) {
			t.Errorf("after the third run head %s reads not whole", sha)
		}
	}
	if got, want := countsOf(third.line), (stepCounts{listed: 11, read: 11, covered: 10, held: 1, published: 37, notWhole: 1, capped: 1}); got != want {
		t.Errorf("the third run's last line counts %+v, want %+v", got, want)
	}
}

func TestTheBackfillReadsOnlyTheParentOfAForkPullRequest(t *testing.T) {
	const forkRepo = "contributor/fork"
	const ciContext = "ci/build"
	for _, mode := range []struct {
		name         string
		args         []string
		wantRequests int
	}{
		{name: "full", wantRequests: 7},
		{name: "statuses-only", args: []string{"--statuses-only"}, wantRequests: 4},
	} {
		t.Run(mode.name, func(t *testing.T) {
			rig := newBackfillRig(t, time.Now().UTC().Truncate(time.Second))
			rig.forgetActivation()
			rig.startIntake()
			rig.activate(1, "parent-key-backfill")
			activation := rig.moveLaneControl(1, time.Hour)
			rig.github.installation("acme", 7, 15000)
			rig.github.installation("contributor", 8, 15000)

			sha := backfillSHA(1)
			rig.exec(`insert into pull_request_heads (repo, number, head_sha, state, event_at, head_repo)
				values ($1, 1, $2, 'open', now(), $3)`, backfillRepo, sha, forkRepo)
			rig.storeStatusAt(sha, ciContext, "pending", 100, activation.Add(-time.Minute))
			rig.storeRepositoryStatusAt(forkRepo, 2, sha, ciContext, "pending", 200, activation.Add(-time.Minute))
			for _, repo := range []string{backfillRepo, forkRepo} {
				head, err := cievents.Read(t.Context(), rig.db.Pool, repo, sha)
				if err != nil || !head.Known || head.Whole() {
					t.Fatalf("fixture must hold a known, incomplete CI record for %s@%s: %+v, error %v", repo, sha, head, err)
				}
			}
			rig.github.head(sha, &fakeHead{statuses: []map[string]any{
				fakeStatusAt(301, ciContext, "success", activation.Add(6*time.Minute), "ci-bot[bot]", 77),
			}})

			args := append([]string{"--steady-hour", "acme=5400", "--steady-hour", "contributor=5400"}, mode.args...)
			code, out := rig.run(args...)
			requests := rig.github.seen()
			for _, request := range requests {
				if strings.HasPrefix(request.path, "/repos/"+forkRepo+"/") ||
					request.path == "/app/installations/8/access_tokens" || request.owner == "contributor" {
					t.Errorf("backfill sent a GitHub request for the fork: %v", request)
				}
			}
			if charged := countedRequests(requests); len(requests) != mode.wantRequests || len(charged) != mode.wantRequests-1 {
				t.Errorf("backfill sent %d total requests and %d charged requests, want %d and %d for the parent alone: %v",
					len(requests), len(charged), mode.wantRequests, mode.wantRequests-1, requests)
			}
			if code != 0 {
				t.Fatalf("backfill exited %d:\n%s", code, out)
			}
			if line := lastLine(t, out); line.listed != 1 || line.read != 1 {
				t.Errorf("backfill listed %d heads and read %d, want one of each:\n%s", line.listed, line.read, out)
			}
			head, err := cievents.Read(t.Context(), rig.db.Pool, backfillRepo, sha)
			if err != nil || len(head.Statuses) != 1 || head.Statuses[0].ID != 301 || head.Statuses[0].State != "success" {
				t.Fatalf("parent CI status is %+v, error %v, want successful status 301", head.Statuses, err)
			}
			if mode.name == "full" && !head.Whole() {
				t.Errorf("the full backfill left the parent CI record incomplete: %+v", head.Missing)
			}
		})
	}
}

func TestTheFullBackfillCompletesWithAnUninstalledFork(t *testing.T) {
	const (
		forkRepo    = "contributor/fork"
		siblingRepo = "contributor/tools"
		uninstalled = "contributor/uninstalled"
		failedRepo  = "broken/widgets"
		ciContext   = "ci/build"
	)
	for _, tc := range []struct {
		name             string
		installedSibling bool
		heldFork         bool
		statusesOnly     bool
		lateHeld         bool
		wantExit         int
	}{
		{name: "no fork owner reading"},
		{name: "installed repository under the same owner", installedSibling: true},
		{name: "uninstalled fork still has a held record", heldFork: true},
		{name: "statuses only skips a held uninstalled fork", heldFork: true, statusesOnly: true},
		{name: "an installed head still held prevents completion", heldFork: true, lateHeld: true},
		{name: "installation lookup fails", wantExit: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newBackfillRig(t, time.Now().UTC().Truncate(time.Second))
			rig.forgetActivation()
			rig.startIntake()
			rig.activate(1, "fork-backfill-activation")
			activation := rig.moveLaneControl(1, time.Hour)

			rig.github.installation("acme", 7, 15000)

			parentSHA, siblingSHA, skippedSHA := backfillSHA(1), backfillSHA(2), backfillSHA(5)
			rig.exec(`insert into pull_request_heads (repo, number, head_sha, state, event_at, head_repo)
				values ($1, 1, $2, 'open', now(), $3)`, backfillRepo, parentSHA, forkRepo)
			if tc.heldFork {
				rig.storeRepositoryStatusAt(forkRepo, 2, parentSHA, ciContext, "success", 99, activation.Add(-time.Minute))
				rig.storeRepositoryStatusAt(uninstalled, 3, skippedSHA, ciContext, "success", 399, activation.Add(-time.Minute))
			}
			statusAt := activation.Add(6 * time.Minute)
			rig.github.head(parentSHA, &fakeHead{statuses: []map[string]any{
				fakeStatusAt(101, ciContext, "success", statusAt, "ci-bot[bot]", 77),
			}})

			args := []string{"--steady-hour", "acme=5400"}
			wantSkip := tc.installedSibling || tc.heldFork
			if wantSkip {
				rig.openPRIn(uninstalled, 1, skippedSHA)
				rig.github.failInstallationLookup(uninstalled, http.StatusNotFound)
				args = append(args, "--steady-hour", "contributor=5400")
			}
			if tc.installedSibling {
				rig.github.installation("contributor", 8, 15000)
				rig.openPRIn(siblingRepo, 1, siblingSHA)
				rig.github.head(siblingSHA, &fakeHead{statuses: []map[string]any{
					fakeStatusAt(201, ciContext, "success", statusAt, "ci-bot[bot]", 77),
				}})
			}
			if tc.wantExit != 0 {
				rig.openPRIn(failedRepo, 1, backfillSHA(4))
				args = append(args, "--steady-hour", "broken=5400")
				rig.github.failInstallationLookup(failedRepo, http.StatusBadGateway)
			}
			if tc.statusesOnly {
				args = append(args, "--statuses-only")
				rig.storeStatusAt(parentSHA, ciContext, "pending", 100, statusAt.Add(-time.Second))
				rig.recordLaneGap()
			}
			if tc.lateHeld {
				var addHead sync.Once
				rig.github.onRequest = func(request backfillRequest) {
					if strings.HasSuffix(request.path, "/commits/"+parentSHA+"/statuses") {
						addHead.Do(func() {
							lateSHA := backfillSHA(3)
							rig.openPR(3, lateSHA)
							rig.storeStatusAt(lateSHA, ciContext, "success", 301, activation.Add(-time.Minute))
						})
					}
				}
			}

			code, out := rig.run(args...)
			var sawSkip, sawFailure bool
			for _, request := range rig.github.seen() {
				if strings.HasPrefix(request.path, "/repos/"+forkRepo+"/") {
					t.Errorf("backfill sent a GitHub request for the fork: %v", request)
				}
				sawSkip = sawSkip || request.path == "/repos/"+uninstalled+"/installation"
				sawFailure = sawFailure || request.path == "/repos/"+failedRepo+"/installation"
			}
			if sawSkip != wantSkip || sawFailure != (tc.wantExit != 0) {
				t.Errorf("backfill looked up the uninstalled repository: %t and the failing repository: %t, want %t and %t",
					sawSkip, sawFailure, wantSkip, tc.wantExit != 0)
			}
			var completed bool
			if err := rig.db.Pool.QueryRow(t.Context(), `select backfill_completed_at is not null
				from ci_lane_controls where generation = 1`).Scan(&completed); err != nil {
				t.Fatalf("read the activation's full backfill marker: %v", err)
			}
			wantCompleted := tc.wantExit == 0 && !tc.statusesOnly && !tc.lateHeld
			if code != tc.wantExit || completed != wantCompleted {
				t.Fatalf("backfill exited %d with completion marker %t, want exit %d with marker %t:\n%s",
					code, completed, tc.wantExit, wantCompleted, out)
			}
			if tc.wantExit != 0 {
				if !strings.Contains(out, failedRepo) || !strings.Contains(out, "status 502") {
					t.Errorf("full backfill did not report the failed installation lookup for %s:\n%s", failedRepo, out)
				}
			}
			if tc.wantExit == 0 {
				wantHeld := 0
				if tc.lateHeld {
					wantHeld = 1
				}
				if got := lastLine(t, out).held; got != wantHeld {
					t.Errorf("backfill reported %d open heads still held, want %d:\n%s", got, wantHeld, out)
				}
			}

			wantStatus := func(repo, sha string, id int64) {
				t.Helper()
				head, err := cievents.Read(t.Context(), rig.db.Pool, repo, sha)
				if err != nil {
					t.Fatalf("read CI evidence for %s@%s: %v", repo, sha, err)
				}
				if len(head.Statuses) != 1 || head.Statuses[0].ID != id || head.Statuses[0].Context != ciContext || head.Statuses[0].State != "success" {
					t.Errorf("full backfill stored statuses %+v for %s@%s, want successful %s status %d",
						head.Statuses, repo, sha, ciContext, id)
				}
			}
			wantStatus(backfillRepo, parentSHA, 101)
			if tc.installedSibling {
				wantStatus(siblingRepo, siblingSHA, 201)
			}
			if tc.heldFork {
				for _, held := range []struct {
					repo, sha string
					statusID  int64
				}{{forkRepo, parentSHA, 99}, {uninstalled, skippedSHA, 399}} {
					wantStatus(held.repo, held.sha, held.statusID)
					head, err := cievents.Read(t.Context(), rig.db.Pool, held.repo, held.sha)
					if err != nil || !slices.ContainsFunc(head.Missing, func(gap cievents.Gap) bool {
						return gap.Reason == cievents.GapHeadBeforeActivation
					}) {
						t.Errorf("%s@%s has gaps %+v, error %v, want the original activation hold",
							held.repo, held.sha, head.Missing, err)
					}
				}
			}
		})
	}
}
