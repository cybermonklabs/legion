package activityopen

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
)

func (w issueWorld) counts(keys []string) activity.OpenCounts {
	w.t.Helper()
	return w.board(keys).Open.Counts
}

// TestTheOpenCountIsTheOpenIssuesOfTheScopeAtTheCut counts an open issue of the scope and nothing
// else: not a closed one, not one outside the scope, not one created after the cut.
func TestTheOpenCountIsTheOpenIssuesOfTheScopeAtTheCut(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	opened := w.now.Add(-30 * anHour)
	one := w.open("STK-1", "todo", opened, nil)
	two := w.open("STK-2", "in_progress", opened, nil)
	done := w.open("STK-3", "todo", opened, nil)
	w.closed(done, w.now.Add(-30*anHour))
	w.open("STK-4", "todo", opened, nil)
	later := w.open("STK-5", "todo", w.now.Add(time.Minute), nil)
	if got := w.counts([]string{one, two, done, later}).Open; got != 2 {
		t.Errorf("the open count is %d, want 2", got)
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
	counts := w.counts([]string{closed, moved, early, late})
	if counts.Finished != 2 || counts.Earlier != 1 {
		t.Errorf("the finished count is %d and the earlier %d, want 2 and 1", counts.Finished, counts.Earlier)
	}
}

func TestFinishedWindowKeepsNanosecondBounds(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	at := w.now.Add(-time.Hour)
	key := w.open("STK-1", "todo", at.Add(-time.Hour), nil)
	w.closed(key, at)
	for _, tc := range []struct {
		name string
		from time.Time
		to   time.Time
		want int
	}{
		{"at the start", at, w.now, 1},
		{"a nanosecond before the start", at.Add(time.Nanosecond), w.now, 0},
		{"at the end", at.Add(-time.Hour), at, 0},
		{"a nanosecond before the end", at.Add(-time.Hour), at.Add(time.Nanosecond), 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			read := w.read([]string{key})
			read.Request.Window = activity.Window{From: tc.from, To: tc.to}
			page, err := Read(t.Context(), read)
			if err != nil {
				t.Fatal(err)
			}
			if got := page.Open.Counts.Finished; got != tc.want {
				t.Errorf("finished count %d, want %d", got, tc.want)
			}
		})
	}
}

// TestTheAgentsAtWorkAreTheSessionsThatHoldAClaimOfTheScopeAndWroteWithinThreeHours counts each
// session that holds the claim on an open issue of the scope once, by its newest record in a
// project the viewer reads within three hours, and no person, no session silent for longer, none
// that holds only a closed issue, and none whose record is in a project the viewer does not read.
func TestTheAgentsAtWorkAreTheSessionsThatHoldAClaimOfTheScopeAndWroteWithinThreeHours(t *testing.T) {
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
	late := w.open("STK-8", "todo", opened, nil)
	w.claimed(late, "todo", "session", "agent-f", w.now.Add(-activity.MovingWithin))
	keys := []string{working, again, quiet, person, closed, elsewhere, hidden, late}
	if got := w.counts(keys).AgentsAtWork; got != 2 {
		t.Errorf("the agents at work are %d, want 2: agent-a, and agent-d by its record in OTH", got)
	}
	w.exec("agent-f's claim one millisecond inside three hours", `update events set created_at = $1 where actor->>'id' = 'agent-f'`,
		w.now.Add(-activity.MovingWithin+time.Millisecond))
	if got := w.counts(keys).AgentsAtWork; got != 3 {
		t.Errorf("the agents at work are %d, want 3 with agent-f", got)
	}
}

// TestThePageDigestNamesTheListAndNotTheClock holds the digest to what the page holds: two reads
// of one unchanged list carry the same digest at two clocks, and a new issue changes it.
func TestThePageDigestNamesTheListAndNotTheClock(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	opened := w.now.Add(-30 * anHour)
	first := w.open("STK-1", "todo", opened, nil)
	earlier := w.board([]string{first})
	w.now = w.now.Add(time.Millisecond)
	later := w.board([]string{first})
	if earlier.Open.Digest != later.Open.Digest {
		t.Errorf("the digests are %s and %s, want one digest for one list", earlier.Open.Digest, later.Open.Digest)
	}
	if !later.Open.AsOf.After(earlier.Open.AsOf) {
		t.Errorf("the cuts are %s and %s, want the later read to name the later cut", earlier.Open.AsOf, later.Open.AsOf)
	}
	second := w.open("STK-2", "todo", opened, nil)
	if changed := w.board([]string{first, second}); changed.Open.Digest == earlier.Open.Digest {
		t.Errorf("a page of two issues carries the digest %s of the page of one", changed.Open.Digest)
	}
}
