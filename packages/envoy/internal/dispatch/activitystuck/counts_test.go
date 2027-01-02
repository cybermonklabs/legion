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

func countText(count activity.StuckCount) string {
	return issueText(count.Missing)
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
	got := w.counts([]string{one, two, done, later}).Issues
	if got.N != 2 || !got.Complete || got.Missing != nil {
		t.Errorf("the issue count is %d (complete %t, missing %q), want a complete 2", got.N, got.Complete, countText(got))
	}
}

// TestTheFinishedCountIsTheIssuesOfTheScopeWhoseStatusBecameDoneInTheWindow counts a close and a
// status change to done inside the window, and no issue done before it, after the cut or outside
// the scope.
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
	got := w.counts([]string{closed, moved, early, late}).Finished
	if got.N != 2 || !got.Complete {
		t.Errorf("the finished count is %d (complete %t), want a complete 2", got.N, got.Complete)
	}
}

// TestThePullCountIsTheOpenPullRequestsOfTheScopeAndIsNotCompleteWhileOneIsUnread counts a pull
// request open at the cut, one merged after the cut among them, and says what is missing once
// Dispatch has not read one from GitHub.
func TestThePullCountIsTheOpenPullRequestsOfTheScopeAndIsNotCompleteWhileOneIsUnread(t *testing.T) {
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
	got := w.counts([]string{key}).Pulls
	if got.N != 2 || !got.Complete || got.Missing != nil {
		t.Fatalf("the pull count is %d (complete %t, missing %q), want a complete 2", got.N, got.Complete, countText(got))
	}
	w.exec("the unread pull request", `update pull_request_heads set checked_at = null where number = 1`)
	got = w.counts([]string{key}).Pulls
	if got.N != 2 || got.Complete || countText(got) != "pull requests not read from GitHub" {
		t.Errorf("with one unread the pull count is %d (complete %t, missing %q), want 2 and not complete",
			got.N, got.Complete, countText(got))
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
	got := w.counts([]string{key}).Merged
	if got.N != 1 || !got.Complete {
		t.Errorf("the merged count is %d (complete %t), want a complete 1", got.N, got.Complete)
	}
}

// TestTheAgentsAtWorkAreTheSessionsThatHoldAClaimOfTheScopeAndWroteWithinTwoHours counts each such
// session once, and never a session whose newest record is older, a person, or the holder of a
// closed issue; the count is never complete, because agent steps outside Dispatch are not read.
func TestTheAgentsAtWorkAreTheSessionsThatHoldAClaimOfTheScopeAndWroteWithinTwoHours(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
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
	got := w.counts([]string{working, again, quiet, person, closed}).AgentsAtWork
	if got.N != 1 || got.Complete || countText(got) != "agent steps outside Dispatch not read" {
		t.Errorf("the agents at work are %d (complete %t, missing %q), want 1 and not complete",
			got.N, got.Complete, countText(got))
	}
}
