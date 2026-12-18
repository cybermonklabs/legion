package windowfeed

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

func moment(t *testing.T, clock string) time.Time {
	t.Helper()
	at, err := time.Parse(time.RFC3339, "2001-03-05T"+clock+"Z")
	if err != nil {
		t.Fatal(err)
	}
	return at
}

// Start with the public fixture, not a copy of its record. Each base commit carries an explicit
// default-branch label, so every base observation is attributed to the recorded default branch.
func fixture(t *testing.T) window.Window {
	t.Helper()
	w, _, err := window.Read(filepath.Join("..", "testdata", "windows", "merge-window.json"), "")
	if err != nil {
		t.Fatal(err)
	}
	w.Before = window.Duration(time.Hour)
	r := w.Repositories["acme/repo-1"]
	r.BaseCommits[0].Branch = "main"
	r.BaseCommits = append(r.BaseCommits, window.BaseCommit{SHA: "b2", Branch: "main", At: moment(t, "11:00:00")})
	p := &r.PullRequests[0]
	p.Closed, p.Merged, p.MergeCommit = moment(t, "12:00:00"), time.Time{}, ""
	p.QueueStays[0].ExitCause = "dequeued"
	p.QueueStays[0].Merged = false
	p.QueueStays[0].EventID = 123456
	p.Reviews = append(p.Reviews, window.Review{ID: 1, At: moment(t, "11:00:00"), Actor: "person-1", Head: "h0000001", State: "DISMISSED"})
	p.Checks = []window.CheckRun{{ID: 2, Name: "build workflow", HeadSHA: "h0000001", Status: "completed", Conclusion: "failure",
		Created: moment(t, "10:40:00"), Started: moment(t, "10:45:00"), Ended: moment(t, "11:05:00")}}
	p.BaseChanges = []time.Time{moment(t, "11:00:00")}
	issue := w.Issues["ACME-2"]
	issue.Priority = append(issue.Priority, window.PriorityAt{At: moment(t, "11:10:00"), Priority: "P0"})
	issue.ResolvedPriority = []window.ResolvedAt{{At: moment(t, "10:00:00"), Priority: "P1", Recorded: true}, {At: moment(t, "11:10:00"), Priority: "P0", Recorded: true}}
	issue.Rank = append(issue.Rank, window.RankAt{At: moment(t, "11:10:00"), Rank: "a0"})
	issue.Predecessors = []window.PredecessorLink{{Predecessor: "ACME-1", From: moment(t, "10:50:00"), To: moment(t, "11:30:00")}}
	r.MergeGroups[0].Runs = []window.CheckRun{{ID: 3, Name: "queue workflow", HeadSHA: "group-head", Created: moment(t, "11:10:00"), Ended: moment(t, "11:20:00"), Status: "completed", Conclusion: "success"}}
	return w
}

func newFeed(t *testing.T, w *window.Window, names ...string) *Feed {
	t.Helper()
	f, err := New(w, names)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func viewAt(t *testing.T, f *Feed, clock string) View {
	t.Helper()
	views, err := f.At(moment(t, clock))
	if err != nil {
		t.Fatal(err)
	}
	if len(views) != 1 {
		t.Fatalf("got %d views, want one", len(views))
	}
	return views[0]
}

func hasMissing(missing []Missing, field string) bool {
	return slices.ContainsFunc(missing, func(m Missing) bool { return m.Field == field })
}

func countMissing(missing []Missing, field string) int {
	count := 0
	for _, m := range missing {
		if m.Field == field {
			count++
		}
	}
	return count
}

func encoded(t *testing.T, v any) []byte {
	t.Helper()
	body, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func TestFeedProjectsPushAndRankBoundaries(t *testing.T) {
	t.Parallel()
	w := fixture(t)
	f := newFeed(t, &w)
	for _, row := range []struct {
		clock, head, priority, rank string
		course                      int
	}{
		{"11:09:59", "h0000002", "P1", "a1", 1},
		{"11:10:00", "h0000004", "P0", "a0", 2},
		{"11:10:01", "h0000004", "P0", "a0", 2},
	} {
		v := viewAt(t, f, row.clock)
		p := v.PullRequests[1]
		if p.HeadSHA != row.head || len(p.Issue.OwnPriority) != row.course || len(p.Issue.ResolvedPriority) != row.course || len(p.Issue.BoardRank) != row.course {
			t.Fatalf("at %s: %+v", row.clock, p)
		}
		if got := p.Issue.OwnPriority[row.course-1].Priority; got != row.priority {
			t.Errorf("at %s own priority = %s", row.clock, got)
		}
		if got := p.Issue.ResolvedPriority[row.course-1]; got.Priority != row.priority || !got.Recorded {
			t.Errorf("resolved observation = %+v", got)
		}
		if got := p.Issue.BoardRank[row.course-1].Rank; got != row.rank {
			t.Errorf("at %s rank = %s", row.clock, got)
		}
		if v.BaseSHA != "b2" {
			t.Errorf("base = %s", v.BaseSHA)
		}
	}
	if got := viewAt(t, f, "10:59:59").BaseSHA; got != "b0000001" {
		t.Errorf("base before change = %s", got)
	}
	if got := viewAt(t, f, "11:00:00").BaseSHA; got != "b2" {
		t.Errorf("base at change = %s", got)
	}
	if v := viewAt(t, f, "10:24:59"); len(v.PullRequests) != 0 {
		t.Fatalf("future pulls leaked: %+v", v.PullRequests)
	}
}

func TestFeedProjectsQueueExitCloseAndMerge(t *testing.T) {
	t.Parallel()
	w := fixture(t)
	f := newFeed(t, &w)
	before := viewAt(t, f, "11:09:59").PullRequests[0]
	if before.Queue.Member != nil || !hasMissing(before.Missing, "queue_membership") {
		t.Fatalf("unobserved queue = %+v", before)
	}
	// Before its exit, a stay shows no exit field, and no removal event identifier either.
	for _, clock := range []string{"11:10:00", "11:19:59"} {
		p := viewAt(t, f, clock).PullRequests[0]
		if p.Queue.Member == nil || !*p.Queue.Member || len(p.Queue.Stays) != 1 {
			t.Fatalf("queued at %s = %+v", clock, p.Queue)
		}
		if stay := p.Queue.Stays[0]; !stay.Exited.IsZero() || stay.EventID != 0 || stay.ExitCause != "" || stay.Merged {
			t.Fatalf("future exit leaked at %s: %+v", clock, stay)
		}
		if got := encoded(t, p.Queue.Stays[0]); !bytes.Equal(got, []byte(`{"entered":"2001-03-05T11:10:00Z"}`)) {
			t.Fatalf("queued stay at %s encodes as %s", clock, got)
		}
		if p.Open == nil || !*p.Open || p.Closed != nil {
			t.Fatalf("future close leaked at %s: %+v", clock, p)
		}
	}
	queued := viewAt(t, f, "11:10:00")
	if len(queued.MergeGroups) != 1 || queued.MergeGroups[0].Runs[0].HeadSHA != "group-head" || queued.MergeGroups[0].Runs[0].Conclusion != "" {
		t.Fatalf("group = %+v", queued.MergeGroups)
	}
	for _, clock := range []string{"11:20:00", "11:20:01"} {
		v := viewAt(t, f, clock)
		p := v.PullRequests[0]
		if p.Queue.Member == nil || *p.Queue.Member || p.Queue.Stays[0].ExitCause != "dequeued" || p.Queue.Stays[0].EventID != 123456 || p.Open == nil || !*p.Open {
			t.Fatalf("exited at %s: %+v", clock, p)
		}
		if got := encoded(t, p.Queue.Stays[0]); !bytes.Equal(got, []byte(`{"entered":"2001-03-05T11:10:00Z","exited":"2001-03-05T11:20:00Z","eventId":123456,"exitCause":"dequeued","exitCauseSource":"github"}`)) {
			t.Fatalf("exited stay at %s encodes as %s", clock, got)
		}
		if len(v.MergeGroups) != 2 || v.MergeGroups[0].End == nil || v.MergeGroups[0].Conclusion != "success" || v.MergeGroups[0].Runs[0].Conclusion != "success" {
			t.Fatalf("observed group end/results missing: %+v", v.MergeGroups)
		}
	}
	for _, clock := range []string{"12:00:00", "12:00:01"} {
		p := viewAt(t, f, clock).PullRequests[0]
		if p.Open == nil || *p.Open || p.Closed == nil {
			t.Fatalf("close at %s: %+v", clock, p)
		}
	}
	for _, clock := range []string{"11:24:59", "11:25:00", "11:25:01"} {
		p := viewAt(t, f, clock).PullRequests[1]
		wantOpen := clock == "11:24:59"
		if p.Open == nil || *p.Open != wantOpen || (p.Merged == nil) != wantOpen {
			t.Fatalf("merge at %s: %+v", clock, p)
		}
	}
}

func TestFeedKeepsARecordedQueueExitWithoutEntry(t *testing.T) {
	t.Parallel()
	w := fixture(t)
	// The window builder records a removal with no earlier add as a stay with a zero entry.
	w.Repositories["acme/repo-1"].PullRequests[0].QueueStays[0].Entered = time.Time{}
	f := newFeed(t, &w)
	before := viewAt(t, f, "11:19:59").PullRequests[0]
	if before.Queue.Member != nil || len(before.Queue.Stays) != 0 || !hasMissing(before.Missing, "queue_membership") || hasMissing(before.Missing, "queue_entry") {
		t.Fatalf("entry or future exit invented before the exit: %+v", before)
	}
	for _, clock := range []string{"11:20:00", "11:20:01"} {
		p := viewAt(t, f, clock).PullRequests[0]
		if p.Queue.Member == nil || *p.Queue.Member || len(p.Queue.Stays) != 1 || hasMissing(p.Missing, "queue_membership") || !hasMissing(p.Missing, "queue_entry") {
			t.Fatalf("recorded exit lost at %s: %+v", clock, p)
		}
		if stay := p.Queue.Stays[0]; stay.Entered != nil || !stay.Exited.Equal(moment(t, "11:20:00")) || stay.EventID != 123456 || stay.ExitCause != "dequeued" {
			t.Fatalf("exit details at %s: %+v", clock, stay)
		}
		// No entry time is invented: the stay has no entered field at all, not a zero time.
		if got := encoded(t, p.Queue.Stays[0]); !bytes.Equal(got, []byte(`{"exited":"2001-03-05T11:20:00Z","eventId":123456,"exitCause":"dequeued","exitCauseSource":"github"}`)) {
			t.Fatalf("entry-less stay at %s encodes as %s", clock, got)
		}
	}
}

func TestFeedNamesUnknownTerminalMetadataOnceReached(t *testing.T) {
	t.Parallel()
	w := fixture(t)
	r := w.Repositories["acme/repo-1"]
	stay := &r.PullRequests[0].QueueStays[0]
	stay.ExitCause, stay.ExitCauseSource = "", ""
	f := newFeed(t, &w)
	for _, row := range []struct {
		clock       string
		exit, merge bool
	}{
		{"11:19:59", false, false},
		{"11:20:00", true, false},
		{"11:24:59", true, false},
		{"11:25:00", true, true},
		{"11:25:01", true, true},
	} {
		v := viewAt(t, f, row.clock)
		exited, merged := v.PullRequests[0], v.PullRequests[1]
		if hasMissing(exited.Missing, "queue_exit_cause") != row.exit || (row.exit && (exited.Queue.Member == nil || *exited.Queue.Member || exited.Queue.Stays[0].ExitCause != "")) {
			t.Fatalf("exit cause at %s: %+v", row.clock, exited)
		}
		if hasMissing(merged.Missing, "merge_commit") != row.merge || (merged.Merged != nil) != row.merge || merged.MergeCommit != "" {
			t.Fatalf("merge commit at %s: %+v", row.clock, merged)
		}
		if hasMissing(merged.Missing, "queue_merge_commit") != row.merge || (row.merge && (!merged.Queue.Stays[0].Merged || merged.Queue.Stays[0].MergeCommit != "")) {
			t.Fatalf("queue merge commit at %s: %+v", row.clock, merged)
		}
	}
	// A merged stay's unrecorded commit is named at the stay's exit, whatever the pull's own merge
	// time: here the pull merges later than the stay, and then has no merge time at all.
	for _, pullMerged := range []time.Time{moment(t, "11:30:00"), {}} {
		r.PullRequests[1].Merged = pullMerged
		f := newFeed(t, &w)
		for _, row := range []struct {
			clock string
			named bool
		}{{"11:24:59", false}, {"11:25:00", true}, {"11:25:01", true}} {
			p := viewAt(t, f, row.clock).PullRequests[1]
			if hasMissing(p.Missing, "queue_merge_commit") != row.named || p.Merged != nil || hasMissing(p.Missing, "merge_commit") {
				t.Fatalf("pull merged %v, stay merge commit at %s: %+v", pullMerged, row.clock, p)
			}
		}
	}
	r.PullRequests[1].Merged = moment(t, "11:25:00")
	// Recorded terminal metadata is a known value, and stays unread before its boundary.
	stay.ExitCause = "dequeued"
	r.PullRequests[1].MergeCommit = "m0000001"
	r.PullRequests[1].QueueStays[0].MergeCommit = "m0000001"
	f = newFeed(t, &w)
	if p := viewAt(t, f, "11:24:59").PullRequests[1]; p.MergeCommit != "" || p.Queue.Stays[0].MergeCommit != "" || hasMissing(p.Missing, "merge_commit") || hasMissing(p.Missing, "queue_merge_commit") {
		t.Fatalf("future merge commit = %+v", p)
	}
	v := viewAt(t, f, "11:25:00")
	if hasMissing(v.PullRequests[0].Missing, "queue_exit_cause") || hasMissing(v.PullRequests[1].Missing, "merge_commit") || hasMissing(v.PullRequests[1].Missing, "queue_merge_commit") || v.PullRequests[1].MergeCommit != "m0000001" || v.PullRequests[1].Queue.Stays[0].MergeCommit != "m0000001" {
		t.Fatalf("recorded terminal metadata = %+v", v.PullRequests)
	}
}

func TestFeedKeepsRawReviewsAndTimedWorkflowObservations(t *testing.T) {
	t.Parallel()
	w := fixture(t)
	// A review dismissed later keeps the state it was given, and its dismissal stays unread
	// until it happens.
	dismissal := moment(t, "11:10:00")
	second := &w.Repositories["acme/repo-1"].PullRequests[1]
	second.Reviews = []window.Review{{ID: 4, At: moment(t, "10:40:00"), Actor: "person-2", Head: "h0000002", State: "APPROVED", Dismissed: dismissal}}
	rerunStarted := moment(t, "11:00:00")
	first := &w.Repositories["acme/repo-1"].PullRequests[0]
	first.Checks = append(first.Checks, window.CheckRun{ID: 5, Name: "rerun workflow", Attempt: 2,
		Created: moment(t, "10:40:00"), Started: rerunStarted})
	f := newFeed(t, &w)
	before := viewAt(t, f, "10:39:59").PullRequests[0]
	if len(before.Runs) != 0 || len(before.Reviews) != 1 {
		t.Fatalf("before workflow = %+v", before)
	}
	created := viewAt(t, f, "10:40:00").PullRequests[0].Runs[0]
	if !created.Started.IsZero() || !created.Ended.IsZero() || created.Conclusion != "" || created.Status != "" {
		t.Fatalf("future workflow fields = %+v", created)
	}
	started := viewAt(t, f, "10:45:00").PullRequests[0].Runs[0]
	if started.Started.IsZero() || !started.Ended.IsZero() || started.Status != "" {
		t.Fatalf("started = %+v", started)
	}
	for _, row := range []struct {
		clock   string
		attempt int
		started time.Time
	}{
		{"10:41:00", 0, time.Time{}},
		{"10:59:59", 0, time.Time{}},
		{"11:00:00", 2, rerunStarted},
	} {
		run := viewAt(t, f, row.clock).PullRequests[0].Runs[1]
		if run.Attempt != row.attempt || !run.Started.Equal(row.started) {
			t.Fatalf("rerun at %s = %+v", row.clock, run)
		}
		body := encoded(t, run)
		var members map[string]any
		if err := json.Unmarshal(body, &members); err != nil {
			t.Fatal(err)
		}
		if got, ok := members["attempt"]; ok != (row.attempt != 0) || ok && got != float64(row.attempt) {
			t.Fatalf("rerun at %s encodes as %s", row.clock, body)
		}
	}
	dismissed := viewAt(t, f, "11:00:00").PullRequests[0]
	if len(dismissed.Reviews) != 2 || dismissed.Reviews[0].State != "APPROVED" || dismissed.Reviews[1].State != "DISMISSED" {
		t.Fatalf("raw reviews = %+v", dismissed.Reviews)
	}
	for _, row := range []struct {
		clock     string
		dismissed time.Time
	}{
		{"11:09:59", time.Time{}},
		{"11:10:00", dismissal},
		{"11:10:01", dismissal},
	} {
		reviews := viewAt(t, f, row.clock).PullRequests[1].Reviews
		if len(reviews) != 1 || reviews[0].State != "APPROVED" || !reviews[0].Dismissed.Equal(row.dismissed) {
			t.Fatalf("dismissed review at %s = %+v", row.clock, reviews)
		}
		// Before the dismissal the review carries no dismissed member; from it on, the member
		// holds the recorded time.
		body := encoded(t, reviews[0])
		var members map[string]any
		if err := json.Unmarshal(body, &members); err != nil {
			t.Fatal(err)
		}
		if got, ok := members["dismissed"]; ok == row.dismissed.IsZero() || ok && got != row.dismissed.Format(time.RFC3339) {
			t.Fatalf("dismissed review at %s encodes as %s", row.clock, body)
		}
	}
	if !second.Reviews[0].Dismissed.Equal(dismissal) {
		t.Fatalf("projection cleared the recorded dismissal: %+v", second.Reviews[0])
	}
	ended := viewAt(t, f, "11:05:00").PullRequests[0].Runs[0]
	if ended.Name != "build workflow" || ended.Status != "completed" || ended.Conclusion != "failure" || ended.Ended.IsZero() {
		t.Fatalf("ended = %+v", ended)
	}
	link := viewAt(t, f, "11:00:00").PullRequests[1].Issue.Predecessors[0]
	if !link.To.IsZero() {
		t.Fatalf("future predecessor exit = %+v", link)
	}
	if link := viewAt(t, f, "11:30:00").PullRequests[1].Issue.Predecessors[0]; link.To.IsZero() {
		t.Fatal("observed predecessor exit omitted")
	}
}

func TestFeedMomentsAreRecordedSortedDeduplicatedAndSelected(t *testing.T) {
	t.Parallel()
	w := fixture(t)
	// Another branch's base commit never changes the second repository's view, so 11:40 is no
	// moment; a commit that names no branch (11:45) and a review's dismissal (11:50) are.
	w.Repositories["acme/repo-2"] = &window.Repository{BaseBranch: "main",
		BaseCommits: []window.BaseCommit{{SHA: "c1", Branch: "main", At: moment(t, "10:55:00")},
			{SHA: "c2", Branch: "release", At: moment(t, "11:40:00")}, {SHA: "c3", At: moment(t, "11:45:00")}},
		PullRequests: []window.PullRequest{{Number: 1, State: "open", Base: "main",
			Reviews: []window.Review{{ID: 5, At: moment(t, "10:55:00"), Head: "h1", State: "CHANGES_REQUESTED", Dismissed: moment(t, "11:50:00")}}}}}
	f := newFeed(t, &w, "acme/repo-2", "acme/repo-1", "acme/repo-2")
	if got := f.Repositories(); !slices.Equal(got, []string{"acme/repo-1", "acme/repo-2"}) {
		t.Fatalf("repositories = %v", got)
	}
	start, end := moment(t, "10:30:00"), moment(t, "12:01:00")
	got, err := f.Moments(start, end)
	if err != nil {
		t.Fatal(err)
	}
	want := []time.Time{start}
	for _, clock := range []string{"10:35:00", "10:40:00", "10:45:00", "10:50:00", "10:55:00", "11:00:00", "11:05:00", "11:10:00", "11:15:00", "11:20:00", "11:25:00", "11:30:00", "11:45:00", "11:50:00", "12:00:00"} {
		want = append(want, moment(t, clock))
	}
	if !slices.Equal(got, want) {
		t.Fatalf("moments = %v; want %v", got, want)
	}
	views, err := f.At(moment(t, "11:00:00"))
	if err != nil || len(views) != 2 || views[0].Repo != "acme/repo-1" || views[1].BaseSHA != "c1" {
		t.Fatalf("views = %+v, err %v", views, err)
	}
	onlySecond := newFeed(t, &w, "acme/repo-2")
	got, err = onlySecond.Moments(start, end)
	if err != nil || !slices.Equal(got, []time.Time{start, moment(t, "10:55:00"), moment(t, "11:45:00"), moment(t, "11:50:00")}) {
		t.Fatalf("selected moments = %v, %v", got, err)
	}
	got, err = f.Moments(moment(t, "11:10:00"), moment(t, "11:10:00"))
	if err != nil || len(got) != 1 {
		t.Fatalf("single boundary = %v, %v", got, err)
	}
}

func TestFeedNamesUnknownFactsWithoutInventingCleanValues(t *testing.T) {
	t.Parallel()
	w := fixture(t)
	r := w.Repositories["acme/repo-1"]
	closedAt := moment(t, "11:30:00")
	r.PullRequests = append(r.PullRequests,
		window.PullRequest{Number: 30, OtherProject: true, Created: moment(t, "10:00:00"), State: "open", Base: "main"},
		window.PullRequest{Number: 40, Issue: "ACME-404", State: "closed", Base: "release"},
		window.PullRequest{Number: 50, State: "open"},
		window.PullRequest{Number: 60, State: "closed", Closed: closedAt})
	w.Unreadable = []window.UnreadableInput{{Kind: "git", Subject: "acme/repo-1#30", Reason: "missing-head"}, {Kind: "repository", Subject: "acme/repo-2", Reason: "skipped"}, {Kind: "ancestor", Subject: "ACME-404", Reason: "missing-history"}}
	w.MissingAncestors = []string{"ACME-404"}
	f := newFeed(t, &w)
	v := viewAt(t, f, "10:00:00")
	other, unknown, noCreation := v.PullRequests[0], v.PullRequests[1], v.PullRequests[2]
	if other.Attribution != "other_project" || !other.OtherProject || other.Issue != nil || other.HeadSHA != "" || other.Queue.Member != nil || !hasMissing(other.Missing, "issue_attribution_and_rank") || !hasMissing(other.Missing, "head_sha") {
		t.Fatalf("other-project facts = %+v", other)
	}
	if unknown.Open != nil || unknown.Issue == nil || !hasMissing(unknown.Issue.Missing, "board_rank") || !hasMissing(unknown.Missing, "base_branch") {
		t.Fatalf("unknown issue = %+v", unknown)
	}
	if count := countMissing(unknown.Missing, "open"); count != 1 {
		t.Fatalf("untimed closed pull names open %d times: %+v", count, unknown)
	}
	if noCreation.Open != nil || !hasMissing(noCreation.Missing, "open") || noCreation.Attribution != "unknown" {
		t.Fatalf("creation unknown = %+v", noCreation)
	}
	if len(v.Unreadable) != 2 || !hasMissing(v.Missing, "unreadable_inputs") || !slices.Equal(v.MissingAncestors, w.MissingAncestors) {
		t.Fatalf("unreadable = %+v, missing %+v", v.Unreadable, v.Missing)
	}
	for _, field := range []string{"required_check_contexts_course", "required_check_context_results", "reviewer_permission", "merger_write_permission", "draft_course", "head_ref", "base_ref_course", "stack_course", "workflow_status_course", "forward_merge_carry", "directional_base_below_conflicts", "other_project_attribution_rank", "merge_after_completion_coverage_peers", "queue_cap_read_gaps", "queue_settings_history", "observation_coverage"} {
		if !hasMissing(v.Missing, field) || !hasMissing(f.Missing(), field) {
			t.Errorf("missing unsupported input %s", field)
		}
	}
	for _, row := range []struct {
		clock  string
		closed bool
	}{{"11:29:59", false}, {"11:30:00", true}} {
		pulls := viewAt(t, f, row.clock).PullRequests
		p := pulls[len(pulls)-1]
		if p.Number != 60 || p.Created != nil || countMissing(p.Missing, "created") != 1 {
			t.Fatalf("unrecorded creation at %s = %+v", row.clock, p)
		}
		if row.closed {
			if p.Open == nil || *p.Open || p.Closed == nil || !p.Closed.Equal(closedAt) || hasMissing(p.Missing, "open") {
				t.Fatalf("close without creation at %s = %+v", row.clock, p)
			}
		} else if p.Open != nil || p.Closed != nil || countMissing(p.Missing, "open") != 1 {
			t.Fatalf("unreached close without creation at %s = %+v", row.clock, p)
		}
	}
	t.Run("recorded bases across a retarget", func(t *testing.T) {
		w := fixture(t)
		pulls := w.Repositories["acme/repo-1"].PullRequests
		retargeted := moment(t, "11:00:00")
		pulls[0].Base, pulls[1].Base = "main", "release"
		for i := range pulls {
			pulls[i].BaseChanges = []time.Time{retargeted}
		}
		f := newFeed(t, &w)
		for _, clock := range []string{"10:59:59", "11:00:00"} {
			v := viewAt(t, f, clock)
			main, release := v.PullRequests[0], v.PullRequests[1]
			beforeChange := retargeted.After(v.At)
			if hasMissing(main.Missing, "base_branch") != beforeChange || countMissing(release.Missing, "base_branch") != 1 {
				t.Fatalf("base change pending %t at %s: main %+v; release %+v", beforeChange, clock, main, release)
			}
			if beforeChange {
				for _, gap := range main.Missing {
					if gap.Field == "base_branch" && !slices.Contains(release.Missing, gap) {
						t.Fatalf("future recorded bases have different gaps at %s: main %+v; release %+v", clock, main.Missing, release.Missing)
					}
				}
			}
		}
	})
	// A future head/course must stay unread, even when its object is already in the window.
	r.PullRequests[0].Heads[0].At = moment(t, "11:00:00")
	w.Issues["ACME-1"].Priority[0].At = moment(t, "11:00:00")
	p := viewAt(t, newFeed(t, &w), "10:30:00").PullRequests[0]
	if p.HeadSHA != "" || len(p.Issue.OwnPriority) != 0 || !hasMissing(p.Issue.Missing, "own_priority") {
		t.Fatalf("future observations leaked = %+v", p)
	}
	r.PullRequests[0].Heads[0].At = time.Time{}
	p = viewAt(t, newFeed(t, &w), "10:30:00").PullRequests[0]
	if p.HeadSHA != "" || !hasMissing(p.Missing, "head_sha") {
		t.Fatalf("untimed head treated as observed: %+v", p)
	}
	r.BaseCommits = r.BaseCommits[1:]
	for _, branch := range []string{"release", ""} {
		r.BaseCommits[0].Branch = branch
		v := viewAt(t, newFeed(t, &w), "11:00:00")
		if v.BaseSHA != "" || !hasMissing(v.Missing, "base_sha") {
			t.Fatalf("base branch %q silently substituted: %+v", branch, v)
		}
	}
	// The reader skips another branch's commit, so an earlier commit of the default branch stands.
	onMain := window.BaseCommit{SHA: "m1", Branch: "main", At: moment(t, "10:30:00")}
	r.BaseCommits = []window.BaseCommit{onMain, {SHA: "r1", Branch: "release", At: moment(t, "11:00:00")}}
	f = newFeed(t, &w)
	for _, clock := range []string{"11:00:00", "11:00:01"} {
		if v := viewAt(t, f, clock); v.BaseSHA != "m1" || hasMissing(v.Missing, "base_sha") {
			t.Fatalf("at %s, a release commit hid the main base: %+v", clock, v)
		}
	}
	// A later commit that names no branch is selected and stays missing: the earlier main commit
	// is not substituted for it.
	r.BaseCommits = []window.BaseCommit{onMain, {SHA: "u1", At: moment(t, "11:00:00")}}
	f = newFeed(t, &w)
	if v := viewAt(t, f, "10:59:59"); v.BaseSHA != "m1" || hasMissing(v.Missing, "base_sha") {
		t.Fatalf("main base before the unlabeled commit = %+v", v)
	}
	for _, clock := range []string{"11:00:00", "11:00:01"} {
		if v := viewAt(t, f, clock); v.BaseSHA != "" || !hasMissing(v.Missing, "base_sha") {
			t.Fatalf("at %s, unlabeled base commit = %+v", clock, v)
		}
	}
	// A main commit merged later is not read before its merge.
	r.BaseCommits = []window.BaseCommit{onMain, {SHA: "m2", Branch: "main", At: moment(t, "11:00:00")}}
	f = newFeed(t, &w)
	for _, row := range []struct{ clock, base string }{{"10:29:59", ""}, {"10:59:59", "m1"}, {"11:00:00", "m2"}} {
		if v := viewAt(t, f, row.clock); v.BaseSHA != row.base || hasMissing(v.Missing, "base_sha") != (row.base == "") {
			t.Fatalf("at %s, base = %+v; want %q", row.clock, v, row.base)
		}
	}
	// With no recorded default branch, no labeled commit is attributed to one.
	r.BaseBranch = ""
	r.BaseCommits = []window.BaseCommit{onMain, {SHA: "r1", Branch: "release", At: moment(t, "10:40:00")}}
	v = viewAt(t, newFeed(t, &w), "11:00:00")
	if v.BaseSHA != "" || !hasMissing(v.Missing, "base_sha") || !hasMissing(v.Missing, "base_branch") {
		t.Fatalf("base without a default branch = %+v", v)
	}
	r.BaseBranch = "main"
	r.BaseCommits = nil
	v = viewAt(t, newFeed(t, &w), "11:00:00")
	if v.BaseSHA != "" || !hasMissing(v.Missing, "base_sha") {
		t.Fatalf("missing base = %+v", v)
	}
}

func TestFeedIsDeterministicAndDoesNotMutateItsWindow(t *testing.T) {
	t.Parallel()
	w := fixture(t)
	before, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	f := newFeed(t, &w)
	first := viewAt(t, f, "11:15:00")
	for _, clock := range []string{"12:00:00", "10:30:00", "11:15:00"} {
		_ = viewAt(t, f, clock)
	}
	second := viewAt(t, f, "11:15:00")
	if !reflect.DeepEqual(first, second) {
		t.Fatal("non-monotonic reads changed a projection")
	}
	one, _ := json.Marshal(first)
	two, _ := json.Marshal(second)
	if !bytes.Equal(one, two) {
		t.Fatal("same facts encoded differently")
	}
	if _, err := f.Moments(w.From, w.End()); err != nil {
		t.Fatal(err)
	}
	after, err := json.Marshal(w)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, after) {
		t.Fatal("projection changed the source window")
	}
}

func TestFeedSharesOneIssueAcrossPullsAndReadsConcurrently(t *testing.T) {
	t.Parallel()
	w := fixture(t)
	r := w.Repositories["acme/repo-1"]
	r.PullRequests = append(r.PullRequests, window.PullRequest{Number: 30, Issue: "ACME-2", State: "open", Base: "main", Created: moment(t, "10:50:00")})
	at := moment(t, "11:15:00")
	reference := newFeed(t, &w)
	wantViews, err := reference.At(at)
	if err != nil {
		t.Fatal(err)
	}
	wantMoments, err := reference.Moments(w.From, w.End())
	if err != nil {
		t.Fatal(err)
	}
	pulls := wantViews[0].PullRequests
	if len(pulls) != 3 || pulls[1].Issue == nil || !reflect.DeepEqual(pulls[1].Issue, pulls[2].Issue) || len(pulls[2].Issue.BoardRank) != 2 || pulls[2].Issue.BoardRank[1].Rank != "a0" {
		t.Fatalf("pulls linking one issue = %+v", pulls)
	}
	for i := 1; i < len(wantMoments); i++ {
		if !wantMoments[i-1].Before(wantMoments[i]) {
			t.Fatalf("moments not strictly increasing: %v", wantMoments)
		}
	}
	// The first reads of a new feed build its indexes together; each read sees complete indexes.
	f := newFeed(t, &w)
	const readers = 8
	views, moments, errs := make([][]View, readers), make([][]time.Time, readers), make([]error, 2*readers)
	var wg sync.WaitGroup
	for i := range readers {
		wg.Go(func() { views[i], errs[2*i] = f.At(at) })
		wg.Go(func() { moments[i], errs[2*i+1] = f.Moments(w.From, w.End()) })
	}
	wg.Wait()
	for i := range readers {
		if errs[2*i] != nil || errs[2*i+1] != nil || !reflect.DeepEqual(views[i], wantViews) || !slices.Equal(moments[i], wantMoments) {
			t.Fatalf("concurrent read %d differs: %v, %v", i, errs[2*i], errs[2*i+1])
		}
	}
}

func TestFeedRefusesUnknownRepositoriesAndOutOfReachMoments(t *testing.T) {
	t.Parallel()
	w := fixture(t)
	if _, err := New(&w, []string{"acme/unknown"}); err == nil {
		t.Fatal("unknown repository accepted")
	}
	if _, err := New(nil, nil); err == nil {
		t.Fatal("nil window accepted")
	}
	f := newFeed(t, &w)
	for _, at := range []time.Time{time.Time{}, moment(t, "08:59:59"), moment(t, "14:00:01")} {
		if _, err := f.At(at); err == nil {
			t.Errorf("out-of-reach moment %v accepted", at)
		}
	}
	if _, err := f.Moments(w.To, w.From); err == nil {
		t.Fatal("reversed range accepted")
	}
	w.Format--
	if _, err := New(&w, nil); err == nil {
		t.Fatal("old format accepted")
	}
}

// A repository's complete reads: each view names the newest at or before its moment, and before
// the first names complete_read missing; a repository whose record holds some names capacity
// alone unsupported (queue_capacity in place of queue_cap_read_gaps), and the feed-wide
// declaration does so only where every selected repository's record holds reads. CompleteRead
// answers what the view holds, each read is a moment of the index, Transitions lists the merge
// boundaries and the reads, and New refuses reads out of time order.
func TestFeedReadsEachRepositorysCompleteReads(t *testing.T) {
	t.Parallel()
	w := fixture(t)
	r := w.Repositories["acme/repo-1"]
	r.CompleteReads = []time.Time{moment(t, "10:00:00"), moment(t, "10:32:00"), moment(t, "10:32:00")}
	w.Repositories["acme/repo-2"] = &window.Repository{BaseBranch: "main"}
	f := newFeed(t, &w, "acme/repo-1")
	for _, row := range []struct{ clock, read string }{
		{"09:59:59", ""}, {"10:00:00", "10:00:00"}, {"10:31:59", "10:00:00"}, {"10:32:00", "10:32:00"}, {"13:00:00", "10:32:00"},
	} {
		v := viewAt(t, f, row.clock)
		read, recorded, err := f.CompleteRead("acme/repo-1", moment(t, row.clock))
		if err != nil || !recorded {
			t.Fatalf("at %s: CompleteRead recorded %t, %v", row.clock, recorded, err)
		}
		if row.read == "" {
			if v.CompleteRead != nil || read != nil || !hasMissing(v.Missing, "complete_read") {
				t.Fatalf("at %s, before the first read: view %v, read %v, missing %+v", row.clock, v.CompleteRead, read, v.Missing)
			}
		} else if want := moment(t, row.read); v.CompleteRead == nil || !v.CompleteRead.Equal(want) || read == nil || !read.Equal(want) ||
			hasMissing(v.Missing, "complete_read") {
			t.Fatalf("at %s: view %v, read %v, want %v; missing %+v", row.clock, v.CompleteRead, read, want, v.Missing)
		}
		if hasMissing(v.Missing, "queue_cap_read_gaps") || !hasMissing(v.Missing, "queue_capacity") {
			t.Fatalf("at %s, a repository with complete reads names %+v", row.clock, v.Missing)
		}
	}
	if missing := f.Missing(); hasMissing(missing, "queue_cap_read_gaps") || !hasMissing(missing, "queue_capacity") {
		t.Errorf("the feed of a repository with complete reads declares %+v", missing)
	}
	both := newFeed(t, &w)
	if missing := both.Missing(); !hasMissing(missing, "queue_cap_read_gaps") || hasMissing(missing, "queue_capacity") {
		t.Errorf("a feed with a repository holding no complete read declares %+v", missing)
	}
	views, err := both.At(moment(t, "11:00:00"))
	if err != nil || len(views) != 2 {
		t.Fatalf("views = %+v, %v", views, err)
	}
	if other := views[1]; other.CompleteRead != nil || hasMissing(other.Missing, "complete_read") || !hasMissing(other.Missing, "queue_cap_read_gaps") {
		t.Errorf("a repository holding no complete read: read %v, missing %+v", other.CompleteRead, other.Missing)
	}
	if read, recorded, err := both.CompleteRead("acme/repo-2", moment(t, "11:00:00")); read != nil || recorded || err != nil {
		t.Errorf("CompleteRead of a repository holding none = %v, %t, %v", read, recorded, err)
	}
	moments, err := f.Moments(moment(t, "10:30:00"), moment(t, "10:40:00"))
	if err != nil || countMoments(moments, moment(t, "10:32:00")) != 1 {
		t.Errorf("moments = %v, %v; want the read at 10:32 once", moments, err)
	}
	transitions, err := f.Transitions("acme/repo-1", moment(t, "09:00:00"), moment(t, "14:00:00"))
	want := []time.Time{moment(t, "10:00:00"), moment(t, "10:32:00"), moment(t, "11:00:00"), moment(t, "11:25:00"), moment(t, "12:00:00")}
	if err != nil || !slices.Equal(transitions, want) {
		t.Errorf("transitions = %v, %v; want the reads, the base commit at 11:00, #20's merge and #10's close: %v", transitions, err, want)
	}
	if got, err := f.Transitions("acme/repo-1", moment(t, "10:00:00"), moment(t, "10:32:00")); err != nil || !slices.Equal(got, want[1:2]) {
		t.Errorf("transitions in (10:00, 10:32] = %v, %v", got, err)
	}
	if _, err := f.Transitions("acme/repo-2", moment(t, "10:00:00"), moment(t, "11:00:00")); err == nil {
		t.Error("the transitions of a repository the feed did not select were given")
	}
	if _, err := f.Transitions("acme/repo-1", moment(t, "11:00:00"), moment(t, "10:00:00")); err == nil {
		t.Error("a reversed range of transitions was accepted")
	}
	r.CompleteReads = []time.Time{moment(t, "10:32:00"), moment(t, "10:00:00")}
	if _, err := New(&w, []string{"acme/repo-1"}); err == nil || !strings.Contains(err.Error(), "out of time order") {
		t.Errorf("New with complete reads out of time order: %v", err)
	}
}

// countMoments is how many of moments are at.
func countMoments(moments []time.Time, at time.Time) int {
	count := 0
	for _, m := range moments {
		if m.Equal(at) {
			count++
		}
	}
	return count
}

func TestFeedRetainsUnqualifiedReadGaps(t *testing.T) {
	t.Parallel()
	w := fixture(t)
	w.Repositories["acme/repo-2"] = &window.Repository{BaseBranch: "main"}
	w.Unreadable = []window.UnreadableInput{
		{Kind: "logs", Subject: "logs/hour.json", Reason: "missing-file"},
		{Kind: "git", Subject: "acme/repo-2#20", Reason: "missing-head"},
	}
	v := viewAt(t, newFeed(t, &w, "acme/repo-1"), "11:00:00")
	if len(v.Unreadable) != 1 || v.Unreadable[0].Subject != "logs/hour.json" {
		t.Fatalf("global read gap dropped or another repository's gap misattributed: %+v", v.Unreadable)
	}
}

func TestFeedSelectMatchesAtAndReadsConcurrently(t *testing.T) {
	t.Parallel()
	checkWindow := func(t *testing.T, w *window.Window) {
		t.Helper()
		f := newFeed(t, w)
		start := w.From.Add(-time.Duration(w.Before))
		moments, err := f.Moments(start, w.End())
		if err != nil {
			t.Fatal(err)
		}
		for _, at := range moments {
			views, err := f.At(at)
			if err != nil {
				t.Fatalf("At(%v): %v", at, err)
			}
			for _, want := range views {
				var all []int
				for _, p := range w.Repositories[want.Repo].PullRequests {
					all = append(all, p.Number)
				}
				unsorted := slices.Clone(all)
				slices.Reverse(unsorted)
				type query struct {
					pulls  []int
					groups []int
				}
				queries := []query{
					{pulls: all, groups: all},
					{pulls: all, groups: nil},
					{pulls: nil, groups: nil},
					{pulls: []int{}, groups: []int{}},
					{pulls: unsorted, groups: unsorted},
					{pulls: []int{999999}, groups: []int{999999}},
				}
				if len(all) > 0 {
					first := all[0]
					queries = append(queries,
						query{pulls: []int{first}, groups: []int{first}},
						query{pulls: []int{first, first}, groups: []int{first, first}},
						query{pulls: []int{999999, first}, groups: nil},
					)
				}
				if len(all) > 1 {
					first, last := all[0], all[len(all)-1]
					queries = append(queries,
						query{pulls: []int{last, first, last}, groups: []int{last, first, last}},
					)
				}
				for _, q := range queries {
					origPulls := slices.Clone(q.pulls)
					origGroups := slices.Clone(q.groups)
					got, err := f.Select(want.Repo, at, q.pulls, q.groups)
					if err != nil {
						t.Fatalf("Select(%q, %v, %v, %v): %v", want.Repo, at, q.pulls, q.groups, err)
					}
					if !slices.Equal(q.pulls, origPulls) {
						t.Fatalf("Select mutated pulls: got %v, want %v", q.pulls, origPulls)
					}
					if !slices.Equal(q.groups, origGroups) {
						t.Fatalf("Select mutated groups: got %v, want %v", q.groups, origGroups)
					}
					if got.PullRequests == nil || got.MergeGroups == nil {
						t.Fatalf("Select(%q, %v) returned nil slice: pulls=%v groups=%v", want.Repo, at, got.PullRequests, got.MergeGroups)
					}
					wantPulls := []PullRequest{}
					for _, p := range want.PullRequests {
						if slices.Contains(q.pulls, p.Number) {
							wantPulls = append(wantPulls, p)
						}
					}
					wantGroups := []MergeGroup{}
					for _, g := range want.MergeGroups {
						if slices.Contains(q.groups, g.PullRequest) {
							wantGroups = append(wantGroups, g)
						}
					}
					expected := want
					expected.PullRequests = wantPulls
					expected.MergeGroups = wantGroups
					if !reflect.DeepEqual(got, expected) {
						t.Fatalf("Select(%q, %v, %v, %v) differs from At:\ngot:  %+v\nwant: %+v", want.Repo, at, q.pulls, q.groups, got, expected)
					}
				}
			}
		}
	}

	paths, err := filepath.Glob(filepath.Join("..", "testdata", "windows", "*.json"))
	if err != nil || len(paths) == 0 {
		t.Fatalf("fixtures: %v (%d)", err, len(paths))
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			w, _, err := window.Read(path, "")
			if err != nil {
				t.Fatal(err)
			}
			checkWindow(t, &w)
		})
	}

	enriched := fixture(t)
	r := enriched.Repositories["acme/repo-1"]
	r.PullRequests = append(r.PullRequests,
		window.PullRequest{Number: 10, Issue: "ACME-1", State: "open", Base: "release", Created: moment(t, "10:40:00")},
		window.PullRequest{Number: 30, Issue: "ACME-2", State: "open", Base: "main", Created: moment(t, "10:50:00")},
	)
	enriched.Repositories["acme/repo-2"] = &window.Repository{
		BaseBranch: "main",
		BaseCommits: []window.BaseCommit{
			{SHA: "c1", Branch: "main", At: moment(t, "10:55:00")},
		},
		PullRequests: []window.PullRequest{
			{Number: 5, State: "open", Base: "main", Created: moment(t, "10:55:00")},
		},
	}
	enriched.Unreadable = []window.UnreadableInput{
		{Kind: "git", Subject: "acme/repo-1#10", Reason: "missing-head"},
		{Kind: "logs", Subject: "logs/hour.json", Reason: "missing-file"},
	}
	enriched.MissingAncestors = []string{"ACME-404"}
	t.Run("enriched", func(t *testing.T) {
		checkWindow(t, &enriched)
	})

	at := moment(t, "11:15:00")
	reference := newFeed(t, &enriched)
	shared, err := reference.Select("acme/repo-1", at, []int{30, 20}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(shared.PullRequests) != 2 || shared.PullRequests[0].Number != 20 || shared.PullRequests[1].Number != 30 ||
		shared.PullRequests[0].Issue == nil || shared.PullRequests[0].Issue != shared.PullRequests[1].Issue {
		t.Fatalf("pulls linking one issue did not share projected Issue: %+v", shared.PullRequests)
	}

	onlyFirst := newFeed(t, &enriched, "acme/repo-1")
	for _, repo := range []string{"acme/repo-2", "acme/unknown"} {
		if _, err := onlyFirst.Select(repo, at, nil, nil); err == nil || !strings.Contains(err.Error(), repo) {
			t.Fatalf("Select(%q) = %v; want error naming repository", repo, err)
		}
	}
	for _, bad := range []time.Time{{}, moment(t, "08:59:59"), moment(t, "14:00:01")} {
		_, atErr := onlyFirst.At(bad)
		if _, err := onlyFirst.Select("acme/unknown", bad, nil, nil); err == nil || err.Error() != atErr.Error() {
			t.Fatalf("Select out-of-reach %v = %v; want %v", bad, err, atErr)
		}
	}

	wantViews, err := reference.At(at)
	if err != nil {
		t.Fatal(err)
	}
	wantSelected, err := reference.Select("acme/repo-1", at, []int{30, 10, 20, 10}, []int{20, 10})
	if err != nil {
		t.Fatal(err)
	}
	f := newFeed(t, &enriched)
	const readers = 8
	views, selected, errs := make([][]View, readers), make([]View, readers), make([]error, 2*readers)
	var wg sync.WaitGroup
	for i := range readers {
		wg.Go(func() { views[i], errs[2*i] = f.At(at) })
		wg.Go(func() { selected[i], errs[2*i+1] = f.Select("acme/repo-1", at, []int{30, 10, 20, 10}, []int{20, 10}) })
	}
	wg.Wait()
	for i := range readers {
		if errs[2*i] != nil || errs[2*i+1] != nil || !reflect.DeepEqual(views[i], wantViews) || !reflect.DeepEqual(selected[i], wantSelected) {
			t.Fatalf("concurrent read %d differs: %v, %v", i, errs[2*i], errs[2*i+1])
		}
	}
}
