package activitystuck

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

func (w issueWorld) counts(keys []string) activity.StuckCounts {
	w.t.Helper()
	counts, err := readCounts(context.Background(), w.read(keys), w.now)
	if err != nil {
		w.t.Fatalf("read the counts of the stuck list: %v", err)
	}
	return counts
}

func (w issueWorld) head(number int, issue, state string, opened time.Time, ended, checked *time.Time) {
	w.t.Helper()
	var merged, closed *time.Time
	switch state {
	case "merged":
		merged = ended
	case "closed":
		closed = ended
	}
	w.exec("the pull request", `insert into pull_request_heads (repo, number, head_sha, state, issue_key,
		opened_at, event_at, merged_at, closed_at, checked_at)
		values ('example/widgets', $1, 'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa', $2, $3, $4, $4, $5, $6, $7)`,
		number, state, issue, opened, merged, closed, checked)
}

// TestTheIssueCountIsTheOpenIssuesOfTheScopeAtTheCut counts an open issue of the scope and
// nothing else: not a closed one, not one outside the scope, not one created after the cut.
func TestTheIssueCountIsTheOpenIssuesOfTheScopeAtTheCut(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	opened := w.now.Add(-30 * anHour)
	one := w.open("STK-1", "todo", opened, nil)
	two := w.open("STK-2", "in_progress", opened, nil)
	done := w.open("STK-3", "todo", opened, nil)
	w.closed(done, w.now.Add(-5*anHour))
	w.open("STK-4", "todo", opened, nil)
	later := w.open("STK-5", "todo", w.now.Add(time.Minute), nil)
	if got := w.counts([]string{one, two, done, later}).Issues; got != 2 {
		t.Errorf("the issue count is %d, want 2", got)
	}
}

// TestTheFinishedCountIsTheIssuesOfTheScopeWhoseStatusBecameDoneInTheWindow counts a close and a
// status change to done inside the window, and no issue done before it, after the cut or outside
// the scope, nor an edit inside the window of an issue that was done already.
func TestTheFinishedCountIsTheIssuesOfTheScopeWhoseStatusBecameDoneInTheWindow(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	opened := w.now.Add(-40 * anHour)
	closed := w.open("STK-1", "todo", opened, nil)
	w.closed(closed, w.now.Add(-3*anHour))
	moved := w.open("STK-2", "todo", opened, nil)
	w.moved(moved, "done", w.now.Add(-2*anHour), nil)
	early := w.open("STK-3", "todo", opened, nil)
	w.closed(early, w.now.Add(-30*anHour))
	late := w.open("STK-4", "todo", opened, nil)
	w.closed(late, w.now.Add(time.Minute))
	outside := w.open("STK-5", "todo", opened, nil)
	w.closed(outside, w.now.Add(-time.Hour))
	w.moved(early, "done", w.now.Add(-time.Hour), map[string]any{"changed": []string{"status", "closed_at"}})
	if got := w.counts([]string{closed, moved, early, late}).Finished; got != 2 {
		t.Errorf("the finished count is %d, want 2", got)
	}
}

// TestThePullCountIsTheOpenPullRequestsOfTheScopeAtTheCut counts a pull request open at the cut,
// one merged after the cut among them and one Dispatch has not read from GitHub, and none merged
// before the cut, opened after it or of an issue outside the scope.
func TestThePullCountIsTheOpenPullRequestsOfTheScopeAtTheCut(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	opened := w.now.Add(-30 * anHour)
	key := w.open("STK-1", "todo", opened, nil)
	w.open("STK-2", "todo", opened, nil)
	read := new(w.now.Add(-time.Hour))
	w.head(1, key, "open", opened, nil, read)
	w.head(2, key, "merged", opened, new(w.now.Add(-time.Hour)), read)
	w.head(3, "STK-2", "open", opened, nil, read)
	w.head(4, key, "open", w.now.Add(time.Minute), nil, read)
	w.head(5, key, "merged", opened, new(w.now.Add(time.Minute)), read)
	w.exec("the unread pull request", `update pull_request_heads set checked_at = null where number = 1`)
	if got := w.counts([]string{key}).Pulls; got != 2 {
		t.Errorf("the pull count is %d, want 2", got)
	}
}

// TestTheMergedCountIsThePullRequestsOfTheScopeMergedInTheWindow counts a merge inside the window,
// and none before it, after the cut or outside the scope.
func TestTheMergedCountIsThePullRequestsOfTheScopeMergedInTheWindow(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	opened := w.now.Add(-40 * anHour)
	key := w.open("STK-1", "todo", opened, nil)
	w.open("STK-2", "todo", opened, nil)
	read := new(w.now.Add(-time.Hour))
	w.head(1, key, "merged", opened, new(w.now.Add(-3*anHour)), read)
	w.head(2, key, "merged", opened, new(w.now.Add(-30*anHour)), read)
	w.head(3, key, "merged", opened, new(w.now.Add(time.Minute)), read)
	w.head(4, "STK-2", "merged", opened, new(w.now.Add(-time.Hour)), read)
	w.head(5, key, "closed", opened, new(w.now.Add(-2*anHour)), read)
	if got := w.counts([]string{key}).Merged; got != 1 {
		t.Errorf("the merged count is %d, want 1", got)
	}
}

// TestTheAgentsAtWorkAreTheSessionsThatHoldAClaimOfTheScopeAndWroteWithinTwoHours counts each such
// session once, its record in any project the viewer reads included, and never a session whose
// newest record is older or lies in a project the viewer does not read, a person, or the holder
// of a closed issue.
func TestTheAgentsAtWorkAreTheSessionsThatHoldAClaimOfTheScopeAndWroteWithinTwoHours(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	other := w.seeded.project("OTH")
	w.exec("the private project", `insert into projects (key, name, default_assignee, visibility)
		values ('PRV', 'Private', 'nobody@example.test', 'private') on conflict (key) do nothing`)
	w.exec("the age of the projects", `update projects set created_at = $1 where key in ('OTH', 'PRV')`,
		w.now.Add(-90*24*anHour))
	w.viewer.Sees = []string{w.project, other}
	opened := w.now.Add(-40 * anHour)
	working := w.open("STK-1", "todo", opened, nil)
	w.claimed(working, "todo", "session", "agent-a", w.now.Add(-20*anHour))
	w.event(working, "comment.created", "session", "agent-a", `{"id":"c-1"}`, w.now.Add(-30*time.Minute))
	again := w.open("STK-2", "todo", opened, nil)
	w.claimed(again, "todo", "session", "agent-a", w.now.Add(-time.Hour))
	quiet := w.open("STK-3", "todo", opened, nil)
	w.claimed(quiet, "todo", "session", "agent-b", w.now.Add(-5*anHour))
	person := w.open("STK-4", "todo", opened, nil)
	w.claimed(person, "todo", "user", "person@example.test", w.now.Add(-10*time.Minute))
	closed := w.open("STK-5", "todo", opened, nil)
	w.claimed(closed, "todo", "session", "agent-c", w.now.Add(-20*time.Minute))
	w.closed(closed, w.now.Add(-10*time.Minute))
	elsewhere := w.open("STK-6", "todo", opened, nil)
	w.claimed(elsewhere, "todo", "session", "agent-d", w.now.Add(-20*anHour))
	hidden := w.open("STK-7", "todo", opened, nil)
	w.claimed(hidden, "todo", "session", "agent-e", w.now.Add(-20*anHour))
	w.issue(other, "OTH-1", "todo")
	w.event("OTH-1", "issue.created", "user", "seed@example.test", w.body("OTH-1", "todo", nil), opened)
	w.event("OTH-1", "comment.created", "session", "agent-d", `{"id":"c-2"}`, w.now.Add(-20*time.Minute))
	w.issue("PRV", "PRV-1", "todo")
	w.event("PRV-1", "issue.created", "user", "seed@example.test", w.body("PRV-1", "todo", nil), opened)
	w.event("PRV-1", "comment.created", "session", "agent-e", `{"id":"c-3"}`, w.now.Add(-20*time.Minute))
	keys := []string{working, again, quiet, person, closed, elsewhere, hidden}
	if got := w.counts(keys).AgentsAtWork; got != 2 {
		t.Errorf("the agents at work are %d, want 2: agent-a, and agent-d by its record in OTH", got)
	}
}
