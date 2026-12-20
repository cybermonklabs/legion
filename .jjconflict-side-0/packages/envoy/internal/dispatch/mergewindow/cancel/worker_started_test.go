package cancel_test

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/logtest"
)

var startedRows = []traceCase{
	{"asking-ref-and-head", func(t *testing.T, r *rig) {
		a := groupRun(101, 7, 1, 101, ago(10))
		d := groupRun(102, 7, 2, 102, ago(7)) // the asking group's branch at another head
		b := groupRun(103, 7, 2, 103, ago(5))
		r.gh.add(a, d, b)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if lists := r.gh.of("list"); len(lists) != 0 {
			t.Fatalf("listings %v, want none: every run's workflow_run delivery reached Dispatch", lists)
		}
		if reads := r.storedReads("a"); !slices.Equal(reads, []int64{103, 101, 102}) {
			t.Fatalf("the recorded runs read by ID are %v, want the asking run 103, recorded on branch %s (refs/heads/ stripped) at head %s, then pull request 7's other unfinished runs 101 and 102",
				reads, b.HeadBranch, b.HeadSHA)
		}
		r.requirePosts(101, 102)
		r.requireVerdicts("guid-b", map[int64]string{101: "cancel", 102: "cancel", 103: "keep"})
		if why := r.why("guid-b", 103); why != "this is the asking run" {
			t.Fatalf("the asking run is kept because %q, want as the asking run", why)
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		if line := r.outcome("guid-b"); line["asking_run_id"] != float64(103) || line["received_at"] == nil || line["head_ref"] != "refs/heads/"+b.HeadBranch {
			t.Fatalf("the outcome line %v names no asking run 103, receipt or head ref", line)
		}
		scopes := r.lines(scopeLine, "guid-b")
		if len(scopes) != 2 || scopes[0]["permissions"] != "actions: read, contents: read" || scopes[1]["permissions"] != "actions: write" ||
			scopes[0]["token_repository"] != testRepo {
			t.Fatalf("token scope lines %v, want the read token's then the write token's, each of %s", scopes, testRepo)
		}
		post, ok := logtest.LineWhere(r.lines(requestLine, "guid-b"), func(line map[string]any) bool { return line["call"] == "force_cancel" })
		if !ok || post["method"] != "POST" || post["template"] != "/repos/{owner}/{repo}/actions/runs/{id}/force-cancel" ||
			post["auth"] != "installation_token" || post["installation"] != float64(testInstallation) || post["answer"] != float64(http.StatusAccepted) ||
			post["rate_resource"] != "core" || post["rate_limit"] != float64(15000) || post["rate_remaining"] == "unknown" || post["rate_reset"] != float64(1796530932) {
			t.Fatalf("the force-cancel's request line is %v, want its template, installation token, answer and GitHub's rate headers", post)
		}
		mint, ok := logtest.LineWhere(r.lines(requestLine, "guid-b"), func(line map[string]any) bool {
			return line["template"] == "/app/installations/{installation}/access_tokens"
		})
		if !ok || mint["auth"] != "app_jwt" || mint["method"] != "POST" {
			t.Fatalf("the token mint's request line is %v, want the App's JWT", mint)
		}
	}},
	{"older-groups-only", func(t *testing.T, r *rig) {
		b := olderGroups(r)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if lists := r.gh.of("list"); len(lists) != 0 {
			t.Fatalf("listings %v, want none: every run's workflow_run delivery reached Dispatch", lists)
		}
		if reads := r.storedReads("a"); !slices.Equal(reads, []int64{205, 201, 203, 206, 207}) {
			t.Fatalf("the recorded runs read by ID are %v, want the asking run 205, then the unfinished runs of pull request 7's groups, 201, 203, 206 and 207", reads)
		}
		r.requirePosts(201, 203)
		r.requireVerdicts("guid-b", map[int64]string{201: "cancel", 203: "cancel", 205: "keep", 206: "keep", 207: "keep"})
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		if line := r.outcome("guid-b"); line["runs_read_from"] != "store" {
			t.Fatalf("the outcome line %v names no runs read from the store", line)
		}
	}},
	{"older-groups-only-webhooks-lost", func(t *testing.T, r *rig) {
		r.loseWebhooks()
		b := olderGroups(r)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if got := moments(r.lookups()); !slices.Equal(got, []time.Duration{30 * time.Second}) {
			t.Fatalf("the asking run was looked up at %v, want once, at 30s, the first look at or after 30 s from its receipt, with no run recorded before it", got)
		}
		listed := map[string]bool{}
		for _, req := range r.gh.of("list") {
			if req.Query.Has("status") {
				listed[req.Query.Get("event")+" "+req.Query.Get("status")] = true
			}
		}
		for _, event := range []string{"merge_group", "workflow_dispatch"} {
			for _, status := range []string{"requested", "pending", "waiting", "queued", "in_progress"} {
				if !listed[event+" "+status] {
					t.Fatalf("no listing of %s runs %s: %v", event, status, listed)
				}
			}
		}
		if reads := r.storedReads("a"); len(reads) != 0 {
			t.Fatalf("recorded runs %v read with no delivery recorded", reads)
		}
		r.requirePosts(201, 203)
		r.requireVerdicts("guid-b", map[int64]string{201: "cancel", 203: "cancel", 204: "keep", 205: "keep", 206: "keep", 207: "keep"})
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		if line := r.outcome("guid-b"); line["runs_read_from"] != "listing" {
			t.Fatalf("the outcome line %v names no runs read from a listing", line)
		}
	}},
	{"stale-recorded-run-not-cancelled", func(t *testing.T, r *rig) {
		a, b := r.olderAndAsking(1801, 1802)
		r.gh.change(func(f *fakeGitHub) { a.ReadStatus = "completed" })
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if reads := r.storedReads("a"); !slices.Equal(reads, []int64{b.ID, a.ID}) {
			t.Fatalf("the recorded runs read by ID are %v, want the asking run %d, then the older group's run %d", reads, b.ID, a.ID)
		}
		r.requirePosts()
		r.requireVerdicts("guid-b", map[int64]string{a.ID: "keep", b.ID: "keep"})
		if why := r.why("guid-b", a.ID); why != "the run has completed" {
			t.Fatalf("run %d, recorded in_progress and completed by GitHub's read, is kept because %q, want because it has completed", a.ID, why)
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeKept)
	}},
	{"forged-recorded-run-not-cancelled", func(t *testing.T, r *rig) {
		a, b := r.olderAndAsking(1901, 1902)
		elsewhere := groupRun(1903, 9, 1, 1903, ago(9))
		elsewhere.WebhooksLost = true
		r.gh.add(elsewhere)
		if _, err := cancel.RecordRun(t.Context(), r.db.Pool, cancel.RunRecord{
			Repo: testRepo, Workflow: testWorkflow, ID: elsewhere.ID, Attempt: 1, Event: "merge_group", HeadBranch: branchOf(7, 3),
			HeadSHA: elsewhere.HeadSHA, Status: "in_progress", UpdatedAt: elsewhere.CreatedAt,
		}, t0); err != nil {
			t.Fatalf("record run %d on pull request 7's queue branch: %v", elsewhere.ID, err)
		}
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if reads := r.storedReads("a"); !slices.Equal(reads, []int64{b.ID, a.ID, elsewhere.ID}) {
			t.Fatalf("the recorded runs read by ID are %v, want %d, %d and %d", reads, b.ID, a.ID, elsewhere.ID)
		}
		r.requirePosts(a.ID)
		r.requireVerdicts("guid-b", map[int64]string{a.ID: "cancel", b.ID: "keep", elsewhere.ID: "keep"})
		if why := r.why("guid-b", elsewhere.ID); why != "the run is not a queue group of the asking pull request" {
			t.Fatalf("run %d, recorded on pull request 7's branch and on pull request 9's by GitHub's read, is kept because %q", elsewhere.ID, why)
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"other-workflow-recorded-run-not-cancelled", func(t *testing.T, r *rig) {
		a, b := r.olderAndAsking(2301, 2302)
		deploy := groupRun(2303, 7, 3, 2303, ago(9))
		deploy.Path, deploy.WebhooksLost = ".github/workflows/deploy.yaml", true
		r.gh.add(deploy)
		if _, err := cancel.RecordRun(t.Context(), r.db.Pool, cancel.RunRecord{
			Repo: testRepo, Workflow: testWorkflow, ID: deploy.ID, Attempt: 1, Event: "merge_group", HeadBranch: deploy.HeadBranch,
			HeadSHA: deploy.HeadSHA, Status: "in_progress", UpdatedAt: deploy.CreatedAt,
		}, t0); err != nil {
			t.Fatalf("record run %d of deploy.yaml as a run of %s: %v", deploy.ID, testWorkflow, err)
		}
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if reads := r.storedReads("a"); !slices.Equal(reads, []int64{b.ID, a.ID, deploy.ID}) {
			t.Fatalf("the recorded runs read by ID are %v, want %d, %d and %d", reads, b.ID, a.ID, deploy.ID)
		}
		r.requirePosts(a.ID)
		r.requireVerdicts("guid-b", map[int64]string{a.ID: "cancel", b.ID: "keep"})
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"other-workflow-named-run-not-cancelled", func(t *testing.T, r *rig) {
		a := groupRun(2401, 7, 1, 2401, ago(10))
		deploy := groupRun(2402, 7, 1, 2401, ago(10))
		deploy.Path, deploy.WebhooksLost = ".github/workflows/deploy.yaml", true
		named := replacement(2403, deploy, ago(8))
		b := groupRun(2404, 7, 2, 2404, ago(5))
		r.gh.add(a, deploy, named, b)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if reads := r.runReads("a"); !slices.Equal(reads, []int64{deploy.ID}) {
			t.Fatalf("runs %v read to judge them, want run %d alone, which the replacement's title names", reads, deploy.ID)
		}
		r.requirePosts(a.ID)
		r.requireVerdicts("guid-b", map[int64]string{a.ID: "cancel", named.ID: "keep", b.ID: "keep"})
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"older-group-and-replacement", func(t *testing.T, r *rig) {
		a := groupRun(301, 7, 1, 301, ago(10))
		b := groupRun(303, 7, 2, 303, ago(5))
		r.gh.add(a, replacement(302, a, ago(8)), b)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		r.requirePosts(301, 302)
		r.requireVerdicts("guid-b", map[int64]string{301: "cancel", 302: "cancel", 303: "keep"})
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"unrelated-dispatch-kept", func(t *testing.T, r *rig) {
		a := groupRun(401, 7, 1, 401, ago(10))
		unrelated := &fakeRun{
			ID: 402, Event: "workflow_dispatch", HeadBranch: a.HeadBranch, HeadSHA: a.HeadSHA, Status: "in_progress", CreatedAt: ago(8),
			DisplayTitle: "CI replacement: run 1, work changes, attempt 1, head " + a.HeadSHA, Actor: "github-actions[bot]",
		}
		elsewhere := &fakeRun{ID: 403, Event: "workflow_dispatch", HeadBranch: "feature/widgets", HeadSHA: sha(403), Status: "in_progress", CreatedAt: ago(6)}
		b := groupRun(404, 7, 2, 404, ago(5))
		r.gh.add(a, unrelated, elsewhere, b)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		r.requirePosts(401)
		r.requireVerdicts("guid-b", map[int64]string{401: "cancel", 402: "keep", 404: "keep"})
		if reads := r.runReads("a"); !slices.Equal(reads, []int64{1}) {
			t.Fatalf("runs %v read to judge them, want run 1 alone, which the dispatch's title names", reads)
		}
		if reads := r.readsOfRun(1); len(reads) != 1 || reads[0].Status != http.StatusNotFound {
			t.Fatalf("the reads of run 1 are %v, want one, answered 404", reads)
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"completed-group-live-replacement", func(t *testing.T, r *rig) {
		a := groupRun(501, 7, 1, 501, ago(10))
		a.Status = "completed"
		live := replacement(502, a, ago(8))
		live.Status = "in_progress"
		b := groupRun(503, 7, 2, 503, ago(5))
		r.gh.add(a, live, b)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if reads := r.runReads("a"); !slices.Equal(reads, []int64{501}) {
			t.Fatalf("runs %v read to judge them, want the completed group run 501 alone, which the replacement names", reads)
		}
		r.requirePosts(502)
		r.requireVerdicts("guid-b", map[int64]string{501: "keep", 502: "cancel", 503: "keep"})
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"late-replacement-kept-until-removal", func(t *testing.T, r *rig) {
		a := groupRun(601, 7, 1, 601, ago(10))
		b := groupRun(602, 7, 2, 602, ago(5))
		late := replacement(603, a, ago(4))
		r.gh.add(a, b, late)
		r.gh.change(func(f *fakeGitHub) { f.refs[a.HeadBranch] = gone })
		w := r.worker("a", r.db.Pool)
		started := r.record(startedOf("guid-b", b))
		r.drain(w)
		r.requirePosts(601)
		r.requireVerdicts("guid-b", map[int64]string{601: "cancel", 602: "keep", 603: "keep"})
		r.requireOutcome(started, "guid-b", cancel.OutcomeCancelled)
		r.clock.Set(t0.Add(time.Minute))
		destroyed := r.record(destroyedOf("guid-a-destroyed", a, "dequeued"))
		r.drain(w)
		r.requirePosts(601, 603)
		r.requireVerdicts("guid-a-destroyed", map[int64]string{601: "cancel", 603: "cancel"})
		r.requireOutcome(destroyed, "guid-a-destroyed", cancel.OutcomeCancelled)
	}},
	{"asking-on-third-read", func(t *testing.T, r *rig) {
		a := groupRun(701, 7, 1, 701, ago(10))
		b := groupRun(702, 7, 2, 702, ago(5))
		b.ListedFrom = t0.Add(30 * time.Second)
		r.gh.add(a, b)
		id := r.record(startedOf("guid-b", b))
		passes := r.drain(r.worker("a", r.db.Pool))
		if got := moments(r.readsOfRun(b.ID)); !slices.Equal(got, []time.Duration{30 * time.Second}) {
			t.Fatalf("the asking run was read at %v, want once, at 30s, the first look after its delivery reached Dispatch", got)
		}
		if lists := r.gh.of("list"); len(lists) != 0 {
			t.Fatalf("listings %v, want none: the look at 30s found the asking run recorded", lists)
		}
		if got := moments(r.gh.of("cancel")); !slices.Equal(got, []time.Duration{30 * time.Second}) || len(passes) != 3 {
			t.Fatalf("force-cancels at %v by passes at %v, want one at 30s by the third pass", got, passes)
		}
		r.requirePosts(701)
		if waits := r.lines(waitsLine, "guid-b"); len(waits) != 2 {
			t.Fatalf("waits lines %v, want two, each naming the next look 15 s on", waits)
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"asking-on-last-read", func(t *testing.T, r *rig) {
		a := groupRun(801, 7, 1, 801, ago(10))
		b := groupRun(802, 7, 2, 802, ago(5))
		b.ListedFrom = t0.Add(3 * time.Minute)
		r.gh.add(a, b)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if got := moments(r.readsOfRun(b.ID)); !slices.Equal(got, []time.Duration{3 * time.Minute}) {
			t.Fatalf("the asking run was read at %v, want once, at the last look, 3m0s, when its delivery reached Dispatch", got)
		}
		if got := moments(r.lookups()); !slices.Equal(got, []time.Duration{30 * time.Second}) || len(r.gh.of("list")) != 1 {
			t.Fatalf("listings %v, want one, the asking run's at 30s, which lists it not yet, and none at the last look, which found it recorded", r.gh.of("list"))
		}
		r.requirePosts(801)
		if got := moments(r.gh.of("cancel")); !slices.Equal(got, []time.Duration{3 * time.Minute}) {
			t.Fatalf("force-cancels at %v, want one at the last read, 3m0s", got)
		}
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
	}},
	{"asking-missing-at-bound", func(t *testing.T, r *rig) {
		a := groupRun(901, 7, 1, 901, ago(10))
		b := groupRun(902, 7, 2, 902, ago(5)) // never listed
		r.gh.add(a)
		id := r.record(startedOf("guid-b", b))
		r.drain(r.worker("a", r.db.Pool))
		if got := moments(r.lookups()); !slices.Equal(got, []time.Duration{30 * time.Second, 3 * time.Minute}) {
			t.Fatalf("the asking run was listed at %v, want twice: at 30s, the first look at or after 30 s from its receipt, and at the last look, 3m0s", got)
		}
		if lists := r.gh.of("list"); len(lists) != 2 {
			t.Fatalf("%d listings, want the two listings of the asking run and nothing else", len(lists))
		}
		if reads := r.gh.of("run"); len(reads) != 0 {
			t.Fatalf("run reads %v, want none: no run of the asking group was recorded", reads)
		}
		r.requirePosts()
		r.requireOutcome(id, "guid-b", cancel.OutcomeHandedOff)
		if lines := r.logs.Lines("no merge_group run of the group's branch and head was listed by the three-minute bound"); !strings.Contains(lines, "guid-b") {
			t.Fatalf("no hand-off line of guid-b:\n%s", r.logs.String())
		}
	}},
	{"asking-last-look-pass-on-time", lastLookLate(0, cancel.OutcomeCancelled)},
	{"asking-last-look-pass-1ms-late", lastLookLate(time.Millisecond, cancel.OutcomeCancelled)},
	{"asking-last-look-pass-past-gap", lastLookLate(cancel.PassGap+time.Millisecond, cancel.OutcomeHandedOff)},
	{"asking-lost-listed-at-30s", firstListing(0, 0, 30*time.Second)},
	{"asking-lost-first-look-1ms-before-30s", firstListing(30*time.Second-time.Millisecond, 0, 15*time.Second)},
	{"asking-lost-first-look-at-30s", firstListing(30*time.Second, 0, 0)},
	{"asking-lost-listed-by-a-late-pass", firstListing(0, 14*time.Second, 58*time.Second)},
	{"events-out-of-order", func(t *testing.T, r *rig) {
		a := groupRun(1001, 7, 1, 1001, ago(10))
		b := groupRun(1002, 7, 2, 1002, ago(5))
		c := groupRun(1003, 7, 3, 1003, ago(1))
		r.gh.add(a, b, c)
		w := r.worker("a", r.db.Pool)
		eventC := r.record(startedOf("guid-c", c))
		r.drain(w)
		r.requirePosts(1001, 1002)
		r.requireOutcome(eventC, "guid-c", cancel.OutcomeCancelled)
		r.clock.Advance(time.Second)
		eventA := r.record(startedOf("guid-a", a))
		r.drain(w)
		r.requirePosts(1001, 1002)
		r.requireVerdicts("guid-a", map[int64]string{1001: "keep", 1002: "keep", 1003: "keep"})
		r.requireOutcome(eventA, "guid-a", cancel.OutcomeKept)
		r.clock.Advance(time.Second)
		eventB := r.record(startedOf("guid-b", b))
		r.drain(w)
		r.requirePosts(1001, 1002)
		r.requireVerdicts("guid-b", map[int64]string{1001: "cancel", 1002: "keep", 1003: "keep"})
		r.requireOutcome(eventB, "guid-b", cancel.OutcomeCancelled)
	}},
}

// olderGroups adds the runs of the older-groups rows and answers the asking run, 205 of pull
// request 7: its unfinished older groups 201 (in_progress) and 203 (queued), its completed group
// 202, a group of pull request 8 (204), a group created within the asking run's second (206) and
// one created after it (207, waiting).
func olderGroups(r *rig) *fakeRun {
	a := groupRun(201, 7, 1, 201, ago(10))
	done := groupRun(202, 7, 2, 202, ago(9))
	done.Status = "completed"
	queued := groupRun(203, 7, 3, 203, ago(8))
	queued.Status = "queued"
	other := groupRun(204, 8, 1, 204, ago(10))
	b := groupRun(205, 7, 4, 205, ago(5))
	sameSecond := groupRun(206, 7, 5, 206, ago(5).Add(400*time.Millisecond))
	later := groupRun(207, 7, 6, 207, ago(1))
	later.Status = "waiting"
	r.gh.add(a, done, queued, other, b, sameSecond, later)
	return b
}

// lastLookLate is a row whose asking run no workflow_run delivery recorded and GitHub lists only
// from the three-minute bound, whose event was received 165 s before the worker's first pass, so
// that look, the first at or after 30 s, lists the asking run not yet and leaves the next look due
// at the bound, and whose passes each start late after the time the one before answered. A pass
// at most passGap late makes the last look, which lists the asking run and cancels the older group
// (want OutcomeCancelled); a later one hands the event off with no second listing.
func lastLookLate(late time.Duration, want cancel.Outcome) func(t *testing.T, r *rig) {
	return func(t *testing.T, r *rig) {
		r.loseWebhooks()
		a, b := r.olderAndAsking(2101, 2102)
		r.gh.change(func(f *fakeGitHub) { b.ListedFrom = t0.Add(15 * time.Second) })
		id := r.recordAt(startedOf("guid-b", b), t0.Add(-165*time.Second))
		w := r.worker("a", r.db.Pool)
		for range 40 {
			next := w.Pass(t.Context())
			if next.IsZero() {
				break
			}
			r.clock.Set(next.Add(late))
		}
		lookups := moments(r.lookups())
		if want == cancel.OutcomeHandedOff {
			if !slices.Equal(lookups, []time.Duration{0}) {
				t.Fatalf("the asking run was listed at %v with a pass %v late, want once, by the first pass, and no listing past the bound", lookups, late)
			}
			r.requirePosts()
		} else {
			if !slices.Equal(lookups, []time.Duration{0, 15*time.Second + late}) {
				t.Fatalf("the asking run was listed at %v, want by the first pass and by the pass due at the bound and started %v late", lookups, late)
			}
			r.requirePosts(a.ID)
		}
		r.requireOutcome(id, "guid-b", want)
	}
}

// firstListing is a row whose asking run no workflow_run delivery recorded and GitHub lists, whose
// event was received before the worker's first pass by received, and whose passes each start late
// after the time the one before answered. The first look that starts at or after 30 s from the
// receipt lists the asking run, and no look before it lists anything, whenever that first look
// starts: the row wants one listing, at want from t0, and the older group cancelled then.
func firstListing(received, late, want time.Duration) func(t *testing.T, r *rig) {
	return func(t *testing.T, r *rig) {
		r.loseWebhooks()
		a, b := r.olderAndAsking(2501, 2502)
		id := r.recordAt(startedOf("guid-b", b), t0.Add(-received))
		w := r.worker("a", r.db.Pool)
		for range 40 {
			next := w.Pass(t.Context())
			if next.IsZero() {
				break
			}
			r.clock.Set(next.Add(late))
		}
		if got := moments(r.lookups()); !slices.Equal(got, []time.Duration{want}) {
			t.Fatalf("the asking run was listed at %v, want once, at %v: the first look at or after 30 s from its receipt", got, want)
		}
		if got := moments(r.gh.of("cancel")); !slices.Equal(got, []time.Duration{want}) {
			t.Fatalf("force-cancels at %v, want one at %v, by the pass that listed the asking run", got, want)
		}
		r.requirePosts(a.ID)
		r.requireOutcome(id, "guid-b", cancel.OutcomeCancelled)
		if line := r.outcome("guid-b"); line["runs_read_from"] != "listing" {
			t.Fatalf("the outcome line %v names no runs read from a listing", line)
		}
	}
}
