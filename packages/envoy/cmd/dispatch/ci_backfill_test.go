package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-github/v93/github"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
)

var backfillStart = time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

func (r *backfillRig) storeStatus(sha, name, state string) {
	r.t.Helper()
	at := time.Now().UTC().Add(-2 * time.Hour)
	created := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
	r.exec(`insert into ci_commit_statuses (repo, repository_id, head_sha, context, state, created_at,
		first_stored_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values ($1, 1, $2, $3, $4, $6, $5, $5, $5, 1, 1, 'seeded-' || $3)`, backfillRepo, sha, name, state, at, created)
}

func (r *backfillRig) recordGap() {
	r.t.Helper()
	now := r.clock.Now().UTC()
	r.exec(`insert into ci_event_gaps (stream_epoch, first_seq, last_seq, gap_from, gap_to)
		select stream_epoch, 2, 9, $1, $2 from ci_event_positions where durable = $3 and worker = 0`,
		now.Add(-90*time.Minute), now.Add(-30*time.Minute), envoybustest.DispatchCICopiesPosition)
}

type heldStatus struct {
	state string
	held  bool
}

func (r *backfillRig) heldStatus(sha, name string) heldStatus {
	r.t.Helper()
	var state *string
	err := r.db.Pool.QueryRow(context.Background(), `select state from ci_commit_statuses
		where lower(repo) = lower($1) and head_sha = $2 and context = $3`, backfillRepo, sha, name).Scan(&state)
	if err == pgx.ErrNoRows {
		return heldStatus{}
	}
	if err != nil {
		r.t.Fatalf("read the status %s at %s: %v", name, sha, err)
	}
	status := heldStatus{held: true}
	if state != nil {
		status.state = *state
	}
	return status
}

func (r *backfillRig) whole(sha string) bool {
	r.t.Helper()
	head, err := cievents.Read(context.Background(), r.db.Pool, backfillRepo, sha)
	if err != nil {
		r.t.Fatalf("read the record of %s: %v", sha, err)
	}
	return head.Known && head.Whole()
}

func (r *backfillRig) known(sha string) bool {
	r.t.Helper()
	head, err := cievents.Read(context.Background(), r.db.Pool, backfillRepo, sha)
	if err != nil {
		r.t.Fatalf("read the record of %s: %v", sha, err)
	}
	return head.Known
}

func (r *backfillRig) recordSnapshot() string {
	r.t.Helper()
	var snapshot strings.Builder
	for _, query := range []string{
		`select check_run_id::text || ' ' || head_sha || ' ' || name || ' ' || status || ' ' || conclusion || ' ' || check_suite_id::text ||
			' ' || unresolved::text || ' ' || gone::text || ' ' || stream_seq::text || ' ' || stream_epoch::text || ' ' || delivery
			from ci_check_runs order by check_run_id`,
		`select head_sha || ' ' || context || ' ' || coalesce(state, '-') || ' ' || coalesce(created_at::text, '-') || ' ' ||
			stream_seq::text || ' ' || delivery
			from ci_commit_statuses order by head_sha, context`,
	} {
		rows, err := r.db.Pool.Query(context.Background(), query)
		if err != nil {
			r.t.Fatalf("snapshot the record: %v", err)
		}
		lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			r.t.Fatalf("snapshot the record: %v", err)
		}
		snapshot.WriteString(strings.Join(lines, "\n") + "\n--\n")
	}
	return snapshot.String()
}

// The five heads of the plan's backfill step: B1, an open head with no row; B2, one whose record
// holds a row and a gap; B3, an open pull request's current head whole but for one status context
// that reads incomplete after a recorded lane gap; B4, a whole head; B5, the head of a pull request
// merged 31 days before. The backfill reads B1, B2 and B3, never B4 or B5, takes statuses from the
// commit's status list, each context's newest status, paces its calls, counts them as GitHub
// sees them by its User-Agent, and a second run stores nothing new.
func TestTheBackfillReadsOnlyHeadsWithNoRowOrNotWhole(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	acme := rig.github.installation("acme", 7, 15000)
	b1, b2, b3, b4, b5 := backfillSHA(1), backfillSHA(2), backfillSHA(3), backfillSHA(4), backfillSHA(5)
	rig.openPR(1, b1)
	rig.openPR(2, b2)
	rig.openPR(3, b3)
	rig.openPR(4, b4)
	rig.mergedPR(5, b5, backfillStart.Add(-31*24*time.Hour))
	rig.github.head(b1, &fakeHead{
		runs:         []map[string]any{fakeCheckRun(101, 11, b1, "build", "completed", "success"), fakeCheckRun(102, 11, b1, "test", "completed", "success")},
		suites:       []map[string]any{fakeCheckSuite(11, b1, 2)},
		workflowRuns: []map[string]any{fakeWorkflowRun(901, 11, b1)},
		statuses: []map[string]any{
			fakeStatus(13, "ci/a", "success", 1, "legion-bot[bot]", 77),
			fakeStatus(12, "ci/b", "failure", 2, "", 0),
			fakeStatus(11, "ci/a", "pending", 3, "someone", 5),
		},
	})
	rig.storeRun(b2, 201, 21, "build", true)
	rig.github.head(b2, &fakeHead{runs: []map[string]any{fakeCheckRun(201, 21, b2, "build", "completed", "failure")}})
	rig.storeRun(b3, 301, 31, "build", false)
	rig.storeStatus(b3, "ci/gapped", "success")
	rig.recordGap()
	rig.github.head(b3, &fakeHead{
		runs:     []map[string]any{fakeCheckRun(301, 31, b3, "build", "completed", "success")},
		statuses: []map[string]any{fakeStatus(31, "ci/gapped", "success", 120, "legion-bot[bot]", 77)},
	})
	rig.storeRun(b4, 401, 41, "build", false)
	rig.github.head(b5, &fakeHead{runs: []map[string]any{fakeCheckRun(501, 51, b5, "build", "completed", "success")}})
	acme.low[3] = 20 * time.Minute

	code, out := rig.run("--steady-hour", "acme=5400")
	if code != 0 {
		t.Fatalf("the backfill exited %d:\n%s", code, out)
	}
	requests := rig.github.seen()
	for _, sha := range []string{b1, b2, b3} {
		if len(headRequests(requests, sha)) == 0 {
			t.Errorf("no request read head %s, which the record holds no row of or holds not whole", sha)
		}
	}
	for _, sha := range []string{b4, b5} {
		if named := headRequests(requests, sha); len(named) != 0 {
			t.Errorf("head %s was read (%v); it is whole, or merged 31 days before", sha, named)
		}
	}
	for _, request := range requests {
		if strings.HasSuffix(request.path, "/status") {
			t.Errorf("%v read the combined status, not the commit's status list", request)
		}
		if request.agent != ciBackfillUserAgent {
			t.Errorf("%v carried User-Agent %q, want %q", request, request.agent, ciBackfillUserAgent)
		}
	}
	line := lastLine(t, out)
	if line.read != 3 || line.wholeBefore != 0 {
		t.Errorf("the last line reads %d heads read and %d whole before read, want 3 and 0:\n%s", line.read, line.wholeBefore, out)
	}
	if counted := countedRequests(requests); line.calls != len(counted) {
		t.Errorf("the last line counts %d GitHub calls; the fake counted %d requests carrying its User-Agent, GET /rate_limit left out", line.calls, len(counted))
	}
	if !strings.Contains(line.installations, "acme: reading 5400, limit 15000, allowance 600") {
		t.Errorf("the last line names %q, want acme's reading 5400, limit 15000 and allowance 600", line.installations)
	}
	calls := tokenCalls(requests, "acme")
	for i, call := range calls {
		if call.n == 3 && i+1 < len(calls) && calls[i+1].at.Before(call.at.Add(20*time.Minute)) {
			t.Errorf("the call after the answer at 60 %% of the limit went at %s, before that answer's reset at %s", calls[i+1].at, call.at.Add(20*time.Minute))
		}
	}
	var rows []string
	r, err := rig.db.Pool.Query(t.Context(), `select delivery from ci_check_runs where head_sha = $1 order by check_run_id`, b1)
	if err != nil {
		t.Fatal(err)
	}
	if rows, err = pgx.CollectRows(r, pgx.RowTo[string]); err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || !strings.HasPrefix(rows[0], "backfill:check_run:") || !strings.HasPrefix(rows[1], "backfill:check_run:") {
		t.Errorf("B1's runs are held under %v, want two, each under one of the backfill's own messages", rows)
	}
	if got := rig.heldStatus(b1, "ci/a"); got != (heldStatus{state: "success", held: true}) {
		t.Errorf("B1's ci/a is held as %+v, want success", got)
	}
	if got := rig.heldStatus(b1, "ci/b"); got != (heldStatus{state: "failure", held: true}) {
		t.Errorf("B1's ci/b is held as %+v, want failure", got)
	}
	if !rig.whole(b3) {
		t.Errorf("B3 still reads not whole after the backfill read its status list")
	}
	if got := rig.heldStatus(b3, "ci/gapped"); got != (heldStatus{state: "success", held: true}) {
		t.Errorf("B3's ci/gapped is held as %+v, want success", got)
	}

	before := rig.recordSnapshot()
	rig.clock.Advance(time.Hour)
	if code, out := rig.run("--steady-hour", "acme=5400"); code != 0 {
		t.Fatalf("the second backfill exited %d:\n%s", code, out)
	}
	if after := rig.recordSnapshot(); after != before {
		t.Errorf("the second backfill changed the record:\nbefore\n%s\nafter\n%s", before, after)
	}
}

// After a recorded gap, --statuses-only reads the status lists of the open pull requests' current
// heads whose record holds a row and reads not whole, clears each context it saw, and reads neither
// a current head the gap left whole (it lost the head's only status, so the head holds no context),
// nor a former head, nor a merge-group head the gap left incomplete, nor an open head the record
// holds no row of: a gap may have lost every event of that head, and its statuses alone would make
// it read whole with its check runs, suites and workflow runs never read. A second gap and a second
// run clear the contexts again: the run's start is in each message's id, so the second run's
// answers are not the first run's duplicates. Then a third gap makes two of the heads incomplete
// again, and the full run reads them and the head with no row, and never the merge-group head,
// which is no pull request's head.
// Mutant: --statuses-only lists the heads with no row (fails).
func TestTheStatusesOnlyBackfillClearsAGapPerContext(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	s1, s2, s3, former, unheld, group := backfillSHA(1), backfillSHA(2), backfillSHA(3), backfillSHA(4), backfillSHA(5), backfillSHA(6)
	rig.openPR(1, s1)
	rig.openPR(2, s2)
	rig.openPR(3, s3)
	rig.openPR(5, unheld)
	rig.formerHead(1, former)
	for i, sha := range []string{s1, s2, s3, former, group} {
		rig.storeRun(sha, int64(100+i), int64(10+i), "build", false)
	}
	rig.exec(`insert into ci_workflow_runs (run_id, run_attempt, check_suite_id, repo, head_sha, path, event, status, conclusion,
			run_started_at, updated_at, first_stored_at, last_delivery_at, last_message_at, stream_seq, stream_epoch, delivery)
		values (600, 1, 14, $1, $2, '.github/workflows/ci.yaml', 'merge_group', 'completed', 'success', now() - interval '2 hours',
			now() - interval '2 hours', now() - interval '2 hours', now() - interval '2 hours', now() - interval '2 hours', 1, 1, 'mg')`,
		backfillRepo, group)
	rig.storeStatus(s1, "ci/x", "success")
	rig.storeStatus(s1, "ci/y", "pending")
	rig.storeStatus(s2, "ci/x", "success")
	rig.storeStatus(former, "ci/x", "success")
	rig.storeStatus(group, "ci/x", "success")
	rig.recordGap()
	if !rig.known(group) || rig.whole(group) {
		t.Fatalf("the merge-group head reads known %t and whole %t after the gap, want held and not whole", rig.known(group), rig.whole(group))
	}
	rig.github.head(s1, &fakeHead{statuses: []map[string]any{
		fakeStatus(13, "ci/y", "failure", 10, "legion-bot[bot]", 77), fakeStatus(12, "ci/x", "success", 120, "legion-bot[bot]", 77),
	}})
	rig.github.head(s2, &fakeHead{statuses: []map[string]any{fakeStatus(22, "ci/x", "success", 120, "legion-bot[bot]", 77)}})
	rig.github.head(s3, &fakeHead{statuses: []map[string]any{fakeStatus(32, "ci/z", "success", 60, "legion-bot[bot]", 77)}})
	rig.github.head(former, &fakeHead{statuses: []map[string]any{fakeStatus(42, "ci/x", "failure", 60, "legion-bot[bot]", 77)}})
	rig.github.head(group, &fakeHead{statuses: []map[string]any{fakeStatus(62, "ci/x", "failure", 60, "legion-bot[bot]", 77)}})
	rig.github.head(unheld, &fakeHead{
		runs:         []map[string]any{fakeCheckRun(501, 51, unheld, "build", "completed", "success")},
		suites:       []map[string]any{fakeCheckSuite(51, unheld, 1)},
		workflowRuns: []map[string]any{fakeWorkflowRun(951, 51, unheld)},
		statuses:     []map[string]any{fakeStatus(52, "ci/x", "success", 60, "legion-bot[bot]", 77)},
	})

	for run := 1; run <= 2; run++ {
		if run == 2 {
			rig.clock.Advance(time.Hour)
			rig.recordLaneGap()
			for _, sha := range []string{s1, s2} {
				if rig.whole(sha) {
					t.Errorf("run 2: %s reads whole after a second gap, want its contexts incomplete again", sha)
				}
			}
		}
		before := len(rig.github.seen())
		code, out := rig.run("--statuses-only", "--steady-hour", "acme=5400")
		if code != 0 {
			t.Fatalf("run %d: the backfill exited %d:\n%s", run, code, out)
		}
		requests := rig.github.seen()[before:]
		for _, sha := range []string{s1, s2} {
			named := headRequests(requests, sha)
			if len(named) != 1 || !strings.HasSuffix(named[0].path, "/statuses") {
				t.Errorf("run %d: %s was read by %v, want its status list alone", run, sha, named)
			}
			if !rig.whole(sha) {
				t.Errorf("run %d: %s still reads not whole after its status list was read", run, sha)
			}
		}
		for _, sha := range []string{s3, former, unheld, group} {
			if named := headRequests(requests, sha); len(named) != 0 {
				t.Errorf("run %d: %s was read (%v); a whole current head, a former head, a head with no row and a merge-group head are not", run, sha, named)
			}
		}
		if got := rig.heldStatus(s1, "ci/y"); got.state != "failure" {
			t.Errorf("run %d: s1's ci/y is held as %+v, want the list's failure", run, got)
		}
		if line := lastLine(t, out); line.read != 2 || line.published != 3 {
			t.Errorf("run %d: the last line reads %d heads read and %d objects published, want 2 and 3:\n%s", run, line.read, line.published, out)
		}
	}
	if rig.known(unheld) {
		t.Fatalf("the head with no row is held after the statuses-only runs; want it left to the full run")
	}
	rig.recordLaneGap()
	for _, sha := range []string{s1, s2} {
		if rig.whole(sha) {
			t.Fatalf("%s reads whole after the third gap, want its contexts incomplete again", sha)
		}
	}
	rig.clock.Advance(time.Hour)
	before := len(rig.github.seen())
	if code, out := rig.run("--steady-hour", "acme=5400"); code != 0 {
		t.Fatalf("the full backfill exited %d:\n%s", code, out)
	}
	requests := rig.github.seen()[before:]
	listsRuns := func(r backfillRequest) bool { return strings.HasSuffix(r.path, "/check-runs") }
	for _, sha := range []string{unheld, s1, s2} {
		if !slices.ContainsFunc(headRequests(requests, sha), listsRuns) {
			t.Errorf("the full run did not list the check runs of %s, which has no row or a gap after the statuses-only run", sha)
		}
		if !rig.known(sha) || !rig.whole(sha) {
			t.Errorf("after the full run %s reads known %t and whole %t, want both", sha, rig.known(sha), rig.whole(sha))
		}
	}
	if named := headRequests(requests, group); len(named) != 0 {
		t.Errorf("the full run read the merge-group head %s (%v); it is no pull request's head", group, named)
	}
	if rig.whole(group) {
		t.Errorf("the merge-group head %s reads whole after both runs, want its context still incomplete", group)
	}
}

// The backfill publishes each context's newest status alone, the first status of it the list
// names. A held context seen on page 1 of a 2-page list stops the read there; a list read to its
// end, whose ci/a has three statuses (900 the newest, then 899, then 100 on page 2), still
// publishes one status of ci/a: four statuses in all, ci/a and ci/other at each head. Mutant: every
// status of a context published (more than four; fails).
func TestTheBackfillPublishesEachContextsNewestStatusAlone(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	stopped, whole := backfillSHA(31), backfillSHA(32)
	list := func() []map[string]any {
		statuses := []map[string]any{
			fakeStatus(900, "ci/a", "success", 10, "legion-bot[bot]", 77),
			fakeStatus(899, "ci/a", "failure", 11, "other-ci[bot]", 5),
		}
		for n := range 98 {
			statuses = append(statuses, fakeStatus(int64(800-n), "ci/other", "success", 20+n, "legion-bot[bot]", 77))
		}
		return append(statuses, fakeStatus(100, "ci/a", "error", 200, "third-ci[bot]", 9))
	}
	for i, sha := range []string{stopped, whole} {
		rig.openPR(31+i, sha)
		rig.storeStatus(sha, "ci/a", "failure")
	}
	rig.exec(`delete from ci_commit_statuses where head_sha = $1`, whole)
	rig.storeRun(whole, 320, 32, "build", true)
	rig.github.head(stopped, &fakeHead{statuses: list()})
	rig.github.head(whole, &fakeHead{statuses: list()})
	rig.recordGap()
	code, out := rig.run("--steady-hour", "acme=5400")
	if code != 0 {
		t.Fatalf("the backfill exited %d:\n%s", code, out)
	}
	if pages := statusPagesRead(rig.github.seen(), stopped); pages != 1 {
		t.Errorf("the head holding ci/a had %d pages of its status list read, want 1, stopping where ci/a was seen", pages)
	}
	if pages := statusPagesRead(rig.github.seen(), whole); pages != 2 {
		t.Errorf("the head holding no context had %d pages of its status list read, want 2, to the list's end", pages)
	}
	for _, sha := range []string{stopped, whole} {
		if got := rig.heldStatus(sha, "ci/a"); got.state != "success" {
			t.Errorf("%s's ci/a is held as %+v, want its newest status, success", sha, got)
		}
	}
	if line := lastLine(t, out); line.published != 4 {
		t.Errorf("the last line reads %d objects published, want 4, each context's newest status at each head:\n%s", line.published, out)
	}
}

func statusPagesRead(requests []backfillRequest, sha string) int {
	pages := 0
	for _, request := range headRequests(requests, sha) {
		if strings.HasSuffix(request.path, "/statuses") {
			pages++
		}
	}
	return pages
}

func statusContexts(total int, name func(n int) string) []map[string]any {
	statuses := make([]map[string]any, total)
	for n := 1; n <= total; n++ {
		statuses[n-1] = fakeStatus(int64(total+1-n), name(n), "success", n, "legion-bot[bot]", 77)
	}
	return statuses
}

func statusPages(requests []backfillRequest, sha string) []string {
	var pages []string
	for _, request := range headRequests(requests, sha) {
		if strings.HasSuffix(request.path, "/statuses") {
			page := "1"
			for part := range strings.SplitSeq(request.query, "&") {
				if value, ok := strings.CutPrefix(part, "page="); ok {
					page = value
				}
			}
			pages = append(pages, page)
		}
	}
	return pages
}

// A head whose record holds a context on page 3 of its 250-status list alone: the list is read to
// page 3 and the context is cleared. With page 3 failing, that context stays incomplete and is
// counted in <u>, while the contexts of pages 1 and 2 are cleared each on its own.
func TestTheStatusListIsPagedToTheEndOrEveryHeldContext(t *testing.T) {
	for _, failing := range []bool{false, true} {
		t.Run(fmt.Sprintf("page 3 failing %v", failing), func(t *testing.T) {
			rig := newBackfillRig(t, backfillStart)
			rig.startIntake()
			rig.github.installation("acme", 7, 15000)
			sha := backfillSHA(1)
			rig.openPR(1, sha)
			rig.storeStatus(sha, "ci/deep", "pending")
			rig.recordGap()
			head := &fakeHead{statuses: statusContexts(250, func(n int) string {
				if n == 240 {
					return "ci/deep"
				}
				return fmt.Sprintf("ci/c%d", n)
			})}
			if failing {
				head.failPage = 3
			}
			rig.github.head(sha, head)

			_, out := rig.run("--statuses-only", "--steady-hour", "acme=5400")
			if got := statusPages(rig.github.seen(), sha); fmt.Sprint(got) != "[1 2 3]" {
				t.Errorf("pages read %v, want [1 2 3]", got)
			}
			line := lastLine(t, out)
			wantUnreached, wantPublished := 0, 250
			if failing {
				wantUnreached, wantPublished = 1, 200
			}
			if line.unreached != wantUnreached || line.capped != 0 || line.published != wantPublished {
				t.Errorf("the last line counts %d contexts not reached, %d lists stopped at 10 pages and %d objects published; want %d, 0 and %d:\n%s",
					line.unreached, line.capped, line.published, wantUnreached, wantPublished, out)
			}
			if got := rig.heldStatus(sha, "ci/c5"); got.state != "success" {
				t.Errorf("ci/c5, on page 1, is held as %+v, want the list's success", got)
			}
			if got := rig.heldStatus(sha, "ci/deep"); failing == (got.state == "success") {
				t.Errorf("ci/deep is held as %+v with page 3 failing %v", got, failing)
			}
			if rig.whole(sha) == failing {
				t.Errorf("the head reads whole %v with page 3 failing %v", rig.whole(sha), failing)
			}
		})
	}
}

// A cold-start head, whose record holds no row and so no context, has its status list read to the
// end: three pages, with contexts found only on pages 2 and 3 published too. A list of 12 pages
// is read to its 10th and counted in <p>.
func TestAnEmptyWantPagesTheStatusListToTheEnd(t *testing.T) {
	for _, c := range []struct {
		name              string
		total             int
		pages             string
		published, capped int
	}{
		{"three pages", 250, "[1 2 3]", 3, 0},
		{"twelve pages", 1150, "[1 2 3 4 5 6 7 8 9 10]", 10, 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			rig := newBackfillRig(t, backfillStart)
			rig.startIntake()
			rig.github.installation("acme", 7, 15000)
			sha := backfillSHA(1)
			rig.openPR(1, sha)
			rig.github.head(sha, &fakeHead{statuses: statusContexts(c.total, func(n int) string { return fmt.Sprintf("ci/page%d", (n-1)/100+1) })})

			_, out := rig.run("--steady-hour", "acme=5400")
			if got := statusPages(rig.github.seen(), sha); fmt.Sprint(got) != c.pages {
				t.Errorf("pages read %v, want %s", got, c.pages)
			}
			if line := lastLine(t, out); line.published != c.published || line.capped != c.capped {
				t.Errorf("the last line counts %d objects published and %d lists stopped at 10 pages, want %d and %d:\n%s",
					line.published, line.capped, c.published, c.capped, out)
			}
		})
	}
}

// With a limit of 100 and a reading of 34, acme's allowance is 6: over 10 heads, no 60 minutes
// hold more than 6 of its calls, they go at most one a second, and an answer at 60 % of the limit
// still holds the next call until its reset.
func TestTheBackfillKeepsItsOwnCallsInAnySixtyMinutesWithinItsAllowance(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	acme := rig.github.installation("acme", 7, 100)
	for n := 1; n <= 10; n++ {
		rig.openPR(n, backfillSHA(n))
	}
	acme.low[8] = 25 * time.Minute

	code, out := rig.run("--steady-hour", "acme=34")
	if code != 0 {
		t.Fatalf("the backfill exited %d:\n%s", code, out)
	}
	calls := tokenCalls(rig.github.seen(), "acme")
	if len(calls) != 40 {
		t.Fatalf("acme's token made %d calls, want 4 for each of the 10 heads: %v", len(calls), calls)
	}
	for i, call := range calls {
		held := 0
		for _, other := range calls {
			if !other.at.Before(call.at) && other.at.Before(call.at.Add(time.Hour)) {
				held++
			}
		}
		if held > 6 {
			t.Errorf("the 60 minutes from %s hold %d of acme's calls, past its allowance of 6", call.at.Format(time.RFC3339), held)
		}
		if i > 0 && call.at.Sub(calls[i-1].at) < time.Second {
			t.Errorf("calls at %s and %s are less than a second apart", calls[i-1].at, call.at)
		}
		if call.n == 9 {
			if reset := calls[i-1].at.Add(25 * time.Minute); call.at.Before(reset) {
				t.Errorf("the call after the answer at 60 %% of the limit went at %s, before its reset at %s", call.at, reset)
			}
		}
	}
	line := lastLine(t, out)
	if line.read != 10 || !strings.Contains(line.installations, "acme: reading 34, limit 100, allowance 6") {
		t.Errorf("the last line reads %d heads and names %q, want 10 and acme's reading 34, limit 100 and allowance 6", line.read, line.installations)
	}
}

// With both limits 100, acme's reading of 40 leaves it no allowance: the backfill asks nothing for
// acme beyond its token and GET /rate_limit, says so naming the reading and the limit, reads beta's
// heads, and its last line names the window and both installations' readings and allowances.
func TestTheBackfillRefusesAnInstallationWithNoAllowance(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.github.installation("acme", 7, 100)
	rig.github.installation("beta", 8, 100)
	a1, a2, b1, b2 := backfillSHA(1), backfillSHA(2), backfillSHA(3), backfillSHA(4)
	rig.openPR(1, a1)
	rig.openPR(2, a2)
	rig.openPRIn("beta/gadgets", 1, b1)
	rig.openPRIn("beta/gadgets", 2, b2)

	code, out := rig.run("--steady-hour", "acme=40", "--steady-hour", "beta=10")
	if code != 1 {
		t.Errorf("the backfill exited %d, want 1 for a refused installation:\n%s", code, out)
	}
	requests := rig.github.seen()
	if calls := tokenCalls(requests, "acme"); len(calls) != 0 {
		t.Errorf("acme's token made %v beyond GET /rate_limit", calls)
	}
	for _, sha := range []string{a1, a2} {
		if named := headRequests(requests, sha); len(named) != 0 {
			t.Errorf("acme's head %s was read: %v", sha, named)
		}
	}
	for _, sha := range []string{b1, b2} {
		if len(headRequests(requests, sha)) == 0 {
			t.Errorf("beta's head %s was not read", sha)
		}
	}
	if !strings.Contains(out, "ci-backfill: acme: refused: 40 % of the limit 100 less the reading 40 leaves an allowance of 0") {
		t.Errorf("the output holds no refusal naming acme's reading 40 and limit 100:\n%s", out)
	}
	line := lastLine(t, out)
	if line.window != "every hour" || !strings.Contains(line.installations, "; acme: reading 40, limit 100, allowance 0, refused, 2 heads not read") ||
		!strings.Contains(line.installations, "; beta: reading 10, limit 100, allowance 30") {
		t.Errorf("the last line names the window %q and %q", line.window, line.installations)
	}
}

// With --hours 00-06 and the clock at 05:59, the backfill sends nothing from 06:00 to 23:59, reads on
// from 00:00 the next day, and ends; its last line names the window.
func TestTheBackfillSendsNoRequestOutsideItsWindow(t *testing.T) {
	rig := newBackfillRig(t, time.Date(2026, 12, 20, 5, 59, 0, 0, time.UTC))
	rig.github.installation("acme", 7, 15000)
	for n := 1; n <= 20; n++ {
		rig.openPR(n, backfillSHA(n))
	}

	code, out := rig.run("--hours", "00-06", "--steady-hour", "acme=0")
	if code != 0 {
		t.Fatalf("the backfill exited %d:\n%s", code, out)
	}
	requests := rig.github.seen()
	resumed := 0
	for _, request := range requests {
		if request.at.UTC().Hour() >= 6 {
			t.Errorf("%v went outside the window", request)
		}
		if !request.at.Before(time.Date(2026, 12, 21, 0, 0, 0, 0, time.UTC)) {
			resumed++
		}
	}
	if resumed == 0 || resumed == len(requests) {
		t.Errorf("%d of the %d requests went on 21 December; want the reading to start on the 20th and go on at 00:00 on the 21st", resumed, len(requests))
	}
	if line := lastLine(t, out); line.read != 20 || line.window != "00-06 UTC" {
		t.Errorf("the last line reads %d heads and the window %q, want 20 and 00-06 UTC", line.read, line.window)
	}
}

// An answer to acme's token without X-RateLimit-Remaining, or without X-RateLimit-Limit, stops the
// run for acme, naming the header, and the run goes on for beta.
func TestTheBackfillStopsOnAMissingRateLimitHeader(t *testing.T) {
	for _, header := range []string{"Remaining", "Limit"} {
		t.Run(header, func(t *testing.T) {
			rig := newBackfillRig(t, backfillStart)
			acme := rig.github.installation("acme", 7, 15000)
			rig.github.installation("beta", 8, 15000)
			for n := 1; n <= 3; n++ {
				rig.openPR(n, backfillSHA(n))
			}
			rig.openPRIn("beta/gadgets", 1, backfillSHA(10))
			rig.openPRIn("beta/gadgets", 2, backfillSHA(11))
			acme.omit[3] = header

			code, out := rig.run("--steady-hour", "acme=0", "--steady-hour", "beta=0")
			if code != 1 {
				t.Errorf("the backfill exited %d, want 1 for a stopped installation:\n%s", code, out)
			}
			if want := "ci-backfill: acme: GitHub's answer carried no X-RateLimit-" + header; !strings.Contains(out, want) {
				t.Errorf("the output does not say %q:\n%s", want, out)
			}
			requests := rig.github.seen()
			for _, request := range requests {
				if request.owner == "acme" && request.n > 3 {
					t.Errorf("%v went after the answer that carried no X-RateLimit-%s", request, header)
				}
			}
			for _, sha := range []string{backfillSHA(10), backfillSHA(11)} {
				if got := len(headRequests(requests, sha)); got != 4 {
					t.Errorf("beta's head %s was read by %d requests, want 4", sha, got)
				}
			}
			if line := lastLine(t, out); !strings.Contains(line.installations, "acme: reading 0, limit 15000, allowance 6000, stopped") {
				t.Errorf("the last line names %q, want acme stopped", line.installations)
			}
		})
	}
}

// Three heads listed at the start: one made whole before the backfill reaches it is skipped, said
// and counted, and no request names it; a head that loses its wholeness after the start is not
// added.
func TestTheBackfillFixesItsHeadsAtStartAndSkipsOnesMadeWhole(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.github.installation("acme", 7, 15000)
	h1, h2, h3, h4 := backfillSHA(1), backfillSHA(2), backfillSHA(3), backfillSHA(4)
	for n, sha := range []string{h1, h2, h3, h4} {
		rig.openPR(n+1, sha)
	}
	rig.storeRun(h4, 401, 41, "build", false)
	var once sync.Once
	rig.github.onRequest = func(request backfillRequest) {
		if !strings.Contains(request.path, h1) {
			return
		}
		once.Do(func() {
			for _, sql := range append(wholeRun(h2, 201, 21, "build"),
				`update ci_check_runs set unresolved = true where head_sha = '`+h4+`'`) {
				if _, err := rig.db.Pool.Exec(context.Background(), sql); err != nil {
					t.Errorf("%s: %v", sql, err)
				}
			}
		})
	}

	code, out := rig.run("--steady-hour", "acme=0")
	if code != 0 {
		t.Fatalf("the backfill exited %d:\n%s", code, out)
	}
	requests := rig.github.seen()
	for _, sha := range []string{h1, h3} {
		if len(headRequests(requests, sha)) == 0 {
			t.Errorf("head %s, listed at the start, was not read", sha)
		}
	}
	for _, sha := range []string{h2, h4} {
		if named := headRequests(requests, sha); len(named) != 0 {
			t.Errorf("head %s was read (%v)", sha, named)
		}
	}
	if want := "ci-backfill: head whole before read: acme/widgets " + h2; !strings.Contains(out, want) {
		t.Errorf("the output does not say %q:\n%s", want, out)
	}
	if line := lastLine(t, out); line.read != 2 || line.wholeBefore != 1 {
		t.Errorf("the last line reads %d heads read and %d whole before read, want 2 and 1", line.read, line.wholeBefore)
	}
}

// Every request the backfill sends carries its User-Agent: the installation lookup and the token
// mint its App JWT signs as much as each read; and its last line's call count is the fake's count of
// those requests, GET /rate_limit left out.
func TestTheBackfillMarksEveryRequestWithItsUserAgent(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.github.installation("acme", 7, 15000)
	rig.openPR(1, backfillSHA(1))

	code, out := rig.run("--steady-hour", "acme=0")
	if code != 0 {
		t.Fatalf("the backfill exited %d:\n%s", code, out)
	}
	requests := rig.github.seen()
	sent := map[string]bool{}
	for _, request := range requests {
		sent[request.method+" "+request.path] = true
		if request.agent != ciBackfillUserAgent {
			t.Errorf("%v carried User-Agent %q, want %q", request, request.agent, ciBackfillUserAgent)
		}
	}
	for _, want := range []string{"GET /repos/acme/widgets/installation", "POST /app/installations/7/access_tokens", "GET /rate_limit"} {
		if !sent[want] {
			t.Errorf("the backfill never sent %s; it sent %v", want, requests)
		}
	}
	if line := lastLine(t, out); line.calls != len(countedRequests(requests)) || line.calls == 0 {
		t.Errorf("the last line counts %d GitHub calls; the fake counted %d requests carrying its User-Agent, GET /rate_limit left out",
			line.calls, len(countedRequests(requests)))
	}
}

type callerTransport struct {
	base   http.RoundTripper
	prefix string

	mu      sync.Mutex
	callers map[string][]string
}

func newBackfillCallerTransport(t *testing.T, apiBase string) *callerTransport {
	t.Helper()
	u, err := url.Parse(apiBase)
	if err != nil {
		t.Fatal(err)
	}
	return &callerTransport{base: http.DefaultTransport.(*http.Transport).Clone(),
		prefix: strings.TrimSuffix(u.Path, "/"), callers: map[string][]string{}}
}

func (c *callerTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	key := req.Method + " " + strings.TrimPrefix(req.URL.Path, c.prefix)
	c.mu.Lock()
	c.callers[key] = append(c.callers[key], githubrate.CallerOf(req.Context()))
	c.mu.Unlock()
	return c.base.RoundTrip(req)
}

// Every call the backfill makes to GitHub counts under the caller kind ci_backfill, and its last
// line's call count is those calls, GET /rate_limit left out.
func TestTheBackfillsCallsCountUnderCIBackfill(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.github.installation("acme", 7, 15000)
	rig.openPR(1, backfillSHA(1))
	recorder := newBackfillCallerTransport(t, rig.github.url)
	rig.network = recorder

	code, out := rig.run("--steady-hour", "acme=0")
	if code != 0 {
		t.Fatalf("the backfill exited %d:\n%s", code, out)
	}
	counted := 0
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	for request, callers := range recorder.callers {
		for _, caller := range callers {
			if caller != ciBackfillCaller {
				t.Errorf("%s counted under %q, want %q", request, caller, ciBackfillCaller)
			}
			if request != "GET /rate_limit" {
				counted++
			}
		}
	}
	if line := lastLine(t, out); line.calls != counted || counted == 0 {
		t.Errorf("the last line counts %d GitHub calls, want the %d the transport saw, GET /rate_limit left out", line.calls, counted)
	}
}

// The backfill publishes a listed status's id, state, context, times and texts, and no creator
// (INFRA-7179's spec v29 dropped it), though GitHub's list names one. Mutant: the list's creator kept
// in the body (fails).
func TestTheBackfillsStatusAnswerNamesNoCreator(t *testing.T) {
	var status github.RepoStatus
	listed := `{"id":900,"state":"success","context":"ci/a","created_at":"2026-12-20T00:00:00Z",` +
		`"target_url":"https://ci.example/1","description":"ok","creator":{"login":"legion-bot[bot]","id":77}}`
	if err := json.Unmarshal([]byte(listed), &status); err != nil {
		t.Fatal(err)
	}
	body, err := statusAnswerBody(status)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(body), `"creator"`) {
		t.Errorf("the status answer's body %s names a creator, want none", body)
	}
	answer, err := contracts.DecodeStatusListAnswer(body)
	if err != nil {
		t.Fatal(err)
	}
	want := []contracts.StatusObservation{{ID: "900", Context: "ci/a", State: "success", CreatedAt: "2026-12-20T00:00:00Z",
		URL: "https://ci.example/1", Description: "ok"}}
	if !slices.Equal(answer.Statuses, want) {
		t.Errorf("the status answer holds %+v, want %+v", answer.Statuses, want)
	}
}

// The status backfill pages for the contexts the record serves when a receipt hides only a context
// of its own spelling (ReadStatusBackfillContexts). A context hidden behind a receipt of its own
// spelling is not wanted: the read stops at page 1 wherever its status lies, and the receipt stays
// owed when that status is on page 2. One behind a receipt of another spelling is still wanted, so
// the read goes on to page 2 to see it. A receipt whose delivery an answer in another copy stream
// incarnation settled no longer hides its context from the served head, but still hides it from the
// paging set, so the read stops at page 1 as it did before the settlement; an unanswered receipt of
// another context keeps the head owed. Mutants: the paging set taken from Read, which hides a
// context behind a receipt without case (the CI/HELD row stops at page 1; fails); the paging set
// taken from ci_receipt_uncovered, which the settled receipt leaves (the settled row reads page 2;
// fails).
func TestTheBackfillWantsAContextHeldBehindAReceiptOnlyUnderAnotherSpelling(t *testing.T) {
	for _, row := range []struct {
		receiptContext string
		page           int
		wantPages      []string
		settled        bool
	}{
		{"ci/held", 1, []string{"1"}, false},
		{"ci/held", 2, []string{"1"}, false},
		{"CI/HELD", 2, []string{"1", "2"}, false},
		{"ci/held", 2, []string{"1"}, true},
	} {
		name := fmt.Sprintf("receipt %s, status on page %d", row.receiptContext, row.page)
		if row.settled {
			name += ", its delivery answered in another incarnation"
		}
		t.Run(name, func(t *testing.T) {
			rig := newBackfillRig(t, backfillStart)
			rig.startIntake()
			rig.github.installation("acme", 7, 15000)
			sha := backfillSHA(41)
			rig.openPR(41, sha)
			rig.storeStatus(sha, "ci/shown", "success")
			rig.storeStatus(sha, "ci/held", "success")
			if _, err := rig.js.Publish("envoy.ci.copies.acme.widgets.status.success", []byte("{}")); err != nil {
				t.Fatal(err)
			}
			statusCreated := time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)
			rig.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid,
				stream_epoch, raw_seq, received_at, raw_stream, status_created_at, status_id)
				select $1, 1, $2, 'status', 0, $6, 0, 'held-delivery', stream_epoch, 1, now(), $3, $4, 1
				from ci_event_positions where durable = $5 and worker = 0`,
				backfillRepo, sha, "ENVOY_CI_COPIES", statusCreated, envoybustest.DispatchCICopiesPosition, row.receiptContext)
			if row.settled {
				rig.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid,
					stream_epoch, raw_seq, received_at, raw_stream, status_created_at, status_id, answered_through)
					select $1, 1, $2, 'status', 0, $6, 0, 'held-delivery', stream_epoch - 1, 1, now(), $3, $4, 1, 1
					from ci_event_positions where durable = $5 and worker = 0`,
					backfillRepo, sha, "ENVOY_CI_COPIES", statusCreated, envoybustest.DispatchCICopiesPosition, row.receiptContext)
				rig.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid,
					stream_epoch, raw_seq, received_at, raw_stream, status_created_at, status_id)
					select $1, 1, $2, 'status', 0, 'ci/third', 0, 'third-delivery', stream_epoch, 2, now(), $3, $4, 2
					from ci_event_positions where durable = $5 and worker = 0`,
					backfillRepo, sha, "ENVOY_CI_COPIES", statusCreated, envoybustest.DispatchCICopiesPosition)
			}
			before, err := cievents.Read(t.Context(), rig.db.Pool, backfillRepo, sha)
			if err != nil {
				t.Fatal(err)
			}
			exposed := false
			for _, status := range before.Statuses {
				exposed = exposed || status.Context == "ci/held"
			}
			if exposed != row.settled {
				t.Errorf("the served head exposes ci/held %t behind a receipt for %s, want %t", exposed, row.receiptContext, row.settled)
			}
			statuses := statusContexts(101, func(n int) string {
				if n == 100*(row.page-1)+1 {
					return "ci/held"
				}
				return "ci/shown"
			})
			rig.github.head(sha, &fakeHead{statuses: statuses})
			code, out := rig.run("--statuses-only", "--steady-hour", "acme=5400")
			if code != 0 {
				t.Fatalf("the backfill exited %d:\n%s", code, out)
			}
			if got := statusPages(rig.github.seen(), sha); !slices.Equal(got, row.wantPages) {
				t.Errorf("status-list requests reached pages %v, want %v", got, row.wantPages)
			}
			head, err := cievents.Read(t.Context(), rig.db.Pool, backfillRepo, sha)
			if err != nil {
				t.Fatal(err)
			}
			if row.receiptContext == "ci/held" && slices.ContainsFunc(head.Missing, func(g cievents.Gap) bool {
				return g.Reason == cievents.GapCICopyNotApplied && g.Name == "ci/held"
			}) != (row.page == 2 && !row.settled) {
				t.Errorf("after the read, missing = %+v, want receipt debt only when ci/held was on page 2 and its delivery is not settled", head.Missing)
			}
		})
	}
}

// The backfill's body keeps these bytes after dropping creator: every other field of RepoStatus,
// members in name order, a large integer exact, false and empty texts present, and absent or null
// fields omitted. The repair reader separately pins the explicit nulls of a GraphQL answer.
func TestTheBackfillsStatusAnswerKeepsItsBytes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct{ name, listed, want string }{
		{"every member", `{"id":9007199254740993,"node_id":"SC_1","url":"https://api.example/status/1","state":"SUCCESS",` +
			`"target_url":"https://ci.example/?a=1&b=2","description":"","context":"ci/<a>","avatar_url":"https://ci.example/avatar",` +
			`"created_at":"2026-12-20T00:00:00.123Z","updated_at":"2026-12-20T00:01:00Z","required":false,"creator":{"login":"checker","id":77}}`,
			`{"statuses":[{"avatar_url":"https://ci.example/avatar","context":"ci/\u003ca\u003e","created_at":"2026-12-20T00:00:00.123Z",` +
				`"description":"","id":9007199254740993,"node_id":"SC_1","required":false,"state":"SUCCESS",` +
				`"target_url":"https://ci.example/?a=1\u0026b=2","updated_at":"2026-12-20T00:01:00Z","url":"https://api.example/status/1"}]}`},
		{"no members", `{}`, `{"statuses":[{}]}`},
		{"null members", `{"id":null,"node_id":null,"state":null,"description":null,"created_at":null,"target_url":null,"required":null}`, `{"statuses":[{}]}`},
		{"zero members", `{"id":0,"state":"","description":"","required":false}`, `{"statuses":[{"description":"","id":0,"required":false,"state":""}]}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var status github.RepoStatus
			if err := json.Unmarshal([]byte(row.listed), &status); err != nil {
				t.Fatal(err)
			}
			body, err := statusAnswerBody(status)
			if err != nil {
				t.Fatal(err)
			}
			if string(body) != row.want {
				t.Errorf("the answer's body = %s\nwant %s", body, row.want)
			}
		})
	}
}

// ci-backfill reads its NATS credential through Dispatch's settings table: an empty seed file gets
// the table's refusal, which names no path, and a blank seed, seed file or token file setting is set
// but empty, each before the backfill asks GitHub anything.
// Mutants: the connection reads the environment's credential (the refusal names the file's path;
// fails); a blank setting read as unset (the backfill connects and reads; fails).
func TestTheBackfillReadsTheCredentialThroughTheSettingsTable(t *testing.T) {
	empty := writeFile(t, "empty.seed", "")
	for name, row := range map[string]struct{ variable, value, want string }{
		"an empty seed file":                        {"NATS_NKEY_SEED_FILE", empty, "NATS_NKEY_SEED_FILE names a file that is empty, and NATS_NKEY_SEED is not read in its place"},
		"a blank seed file setting":                 {"NATS_NKEY_SEED_FILE", "   ", "NATS_NKEY_SEED_FILE is set but empty"},
		"a blank seed":                              {"NATS_NKEY_SEED", "", "NATS_NKEY_SEED is set but empty"},
		"a token file setting of white space alone": {"NATS_SERVICE_TOKEN_FILE", "   ", "NATS_SERVICE_TOKEN_FILE is set but empty"},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newBackfillRig(t, backfillStart)
			rig.github.installation("acme", 7, 15000)
			rig.env[row.variable] = row.value
			code, out := rig.run("--steady-hour", "acme=10")
			if code == 0 || !strings.Contains(out, row.want) {
				t.Fatalf("the backfill with %s exited %d, want non-zero and %q:\n%s", name, code, row.want, out)
			}
			if strings.Contains(out, empty) {
				t.Errorf("ci-backfill wrote the seed file's path %q:\n%s", empty, out)
			}
			if requests := rig.github.seen(); len(requests) != 0 {
				t.Errorf("the refused backfill asked GitHub %v", requests)
			}
		})
	}
}

// The statuses-only backfill skips a head that holds only an unanswered receipt or has no
// evidence. The full backfill reads receipt-only heads and skips heads already recorded whole,
// including a whole head whose CI evidence consists of statuses.
func TestTheStatusesOnlyBackfillSkipsAHeadHeldOnlyByAReceipt(t *testing.T) {
	rig := newBackfillRig(t, backfillStart)
	rig.startIntake()
	rig.github.installation("acme", 7, 15000)
	held, checkOnly, empty, other := backfillSHA(51), backfillSHA(52), backfillSHA(53), backfillSHA(54)
	rig.openPR(1, held)
	rig.openPR(2, checkOnly)
	rig.openPR(3, empty)
	rig.openPR(4, other)
	rig.deliverStatus(other, "ci/other", "success", 540, time.Date(2026, 12, 19, 9, 0, 0, 0, time.UTC), "legion-bot[bot]", 77)
	rig.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid,
		stream_epoch, raw_seq, received_at, raw_stream)
		select $1, 1, $2, 'status', 0, 'ci/held', 0, 'lost-status', stream_epoch, 1, now(), $4 from ci_event_positions where durable = $5 and worker = 0
		union all
		select $1, 1, $3, 'check_run', 520, '', 0, 'lost-run', stream_epoch, 1, now(), $4 from ci_event_positions where durable = $5 and worker = 0`,
		backfillRepo, held, checkOnly, "ENVOY_CI_COPIES", envoybustest.DispatchCICopiesPosition)
	if rig.known(held) || rig.whole(held) {
		t.Fatalf("control: the receipt-only head reads known %t and whole %t, want neither", rig.known(held), rig.whole(held))
	}
	if !rig.known(other) || !rig.whole(other) {
		t.Fatalf("control: the head with stored statuses reads known %t and whole %t, want both", rig.known(other), rig.whole(other))
	}
	rig.github.head(held, &fakeHead{statuses: []map[string]any{fakeStatus(512, "ci/held", "success", 30, "legion-bot[bot]", 77)}})
	rig.github.head(checkOnly, &fakeHead{statuses: []map[string]any{fakeStatus(522, "ci/other", "success", 30, "legion-bot[bot]", 77)}})
	rig.github.head(empty, &fakeHead{statuses: []map[string]any{fakeStatus(532, "ci/other", "success", 30, "legion-bot[bot]", 77)}})
	before := len(rig.github.seen())
	code, out := rig.run("--statuses-only", "--steady-hour", "acme=5400")
	if code != 0 {
		t.Fatalf("the backfill exited %d:\n%s", code, out)
	}
	requests := rig.github.seen()[before:]
	for _, sha := range []string{held, checkOnly, empty, other} {
		if named := headRequests(requests, sha); len(named) != 0 {
			t.Errorf("the statuses-only backfill asked GitHub about skipped head %s: %v", sha, named)
		}
	}
	if rig.known(held) || rig.whole(held) {
		t.Errorf("the skipped receipt-only head reads known %t and whole %t, want neither", rig.known(held), rig.whole(held))
	}
	for _, judged := range []struct {
		sha  string
		want backfillOutcome
		why  string
	}{
		{held, backfillNotWhole, "an unanswered status receipt leaves the head incomplete"},
		{checkOnly, backfillNotWhole, "a head whose only evidence is a check run's receipt is not read as one GitHub holds no CI for"},
		{empty, backfillNoCI, "control: a head with no evidence at all, read whole with nothing, holds no CI"},
	} {
		got, err := judgeBackfilled(t.Context(), rig.db.Pool, backfillHead{repo: backfillRepo, sha: judged.sha}, 0, false)
		if err != nil || got != judged.want {
			t.Errorf("%s was judged %d, %v; want %d: %s", judged.sha, got, err, judged.want, judged.why)
		}
	}
	rig.clock.Advance(time.Hour)
	before = len(rig.github.seen())
	if code, out := rig.run("--steady-hour", "acme=5400"); code != 0 {
		t.Fatalf("the full backfill exited %d:\n%s", code, out)
	}
	requests = rig.github.seen()[before:]
	if !slices.ContainsFunc(headRequests(requests, held), func(r backfillRequest) bool { return strings.HasSuffix(r.path, "/check-runs") }) {
		t.Errorf("the full backfill did not list check runs for the receipt-only head %s", held)
	}
	if named := headRequests(requests, other); len(named) != 0 {
		t.Errorf("the full backfill asked GitHub about the head already recorded whole from statuses: %v", named)
	}
}
