package activitytimeline

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const commentID = "11111111-1111-4111-8111-111111111111"

func markWindow() activity.Window {
	return activity.Window{From: window, To: window.Add(24 * hourSpan)}
}

func seedMarks(t *testing.T, database *store.Store, longBody string) {
	t.Helper()
	one, two := window.Add(hourSpan), window.Add(2*hourSpan)
	for _, statement := range []struct {
		sql  string
		args []any
	}{{sql: `insert into comments (id, issue_key, author, body, created_at) values
			('` + commentID + `', 'DEMO-1', '{"kind":"user","id":"olga@example.com"}', $1, $2)`, args: []any{longBody, one}},
		{sql: `insert into comments (id, issue_key, author, body, created_at, deleted_at) values
			('22222222-2222-4222-8222-222222222222', 'DEMO-1', '{"kind":"user","id":"olga@example.com"}', $1, $2, $2)`,
			args: []any{longBody, one}},
		{sql: `insert into asks (id, issue_key, question, state, author, created_at) values
			('33333333-3333-4333-8333-333333333333', 'DEMO-1', 'Which window?', 'open',
				'{"kind":"user","id":"olga@example.com"}', $1)`, args: []any{one}},
		{sql: `insert into events (id, issue_key, seq, type, actor, payload, notify, created_at) values
			(1, 'DEMO-1', 1, 'issue.created', '{"kind":"user","id":"olga@example.com"}', '{}', false, $1),
			(2, 'DEMO-1', 2, 'comment.created', '{"kind":"user","id":"olga@example.com"}',
				'{"id":"` + commentID + `"}', false, $1),
			(3, 'DEMO-1', 3, 'comment.created', '{"kind":"user","id":"olga@example.com"}',
				'{"id":"22222222-2222-4222-8222-222222222222"}', false, $1),
			(4, 'DEMO-1', 4, 'ask.opened', '{"kind":"user","id":"olga@example.com"}',
				'{"id":"33333333-3333-4333-8333-333333333333"}', false, $1),
			(5, 'DEMO-1', 5, 'artifact.created', '{"kind":"user","id":"olga@example.com"}',
				'{"artifact":{"slug":"the-plan"}}', false, $1),
			(6, 'DEMO-1', 6, 'issue.updated', '{"kind":"user","id":"olga@example.com"}',
				'{"changed":["status"],"status":"done"}', false, $1),
			(7, 'DEMO-1', 7, 'issue.updated', '{"kind":"user","id":"olga@example.com"}',
				'{"changed":["title"],"title":"New"}', false, $1)`, args: []any{one}},
		{sql: `insert into pull_request_heads (repo, number, head_sha, state, issue_key, url, opened_at, merged_at) values
			('acme/widgets', 7, 'abc', 'merged', 'DEMO-1', 'https://github.com/acme/widgets/pull/7', $1, $2)`,
			args: []any{one, two}},
		{sql: `insert into delivery_pull_requests (repo, number, title, url, author, created_at, issue_key) values
			('acme/widgets', 9, 'Second', 'https://github.com/acme/widgets/pull/9', 'olga', $1, 'DEMO-2')`, args: []any{one}},
	} {
		if _, err := database.Pool.Exec(t.Context(), statement.sql, statement.args...); err != nil {
			t.Fatalf("seed the marks: %v", err)
		}
	}
}

func marksRead(t *testing.T, database *store.Store, viewer model.Viewer) activity.Read {
	t.Helper()
	return readFor(t, database, viewer, activity.Request{Project: "DEMO", Window: markWindow(),
		By: activity.ByIssue, View: activity.ViewTimeline, Limit: 50}, &fakeStore{}, markWindow().To.Add(minute))
}

// TestTheMarksOfAnIssueCarryTheWordsBesideEachEvent holds the marks read to the prototype's
// markers: the words of a comment are its current body, a deleted comment and an event with no
// words of its own fall back to its type, an ask carries its question, each mark opens the
// address of what it names, and an issue.updated event is drawn only where it changed the state.
func TestTheMarksOfAnIssueCarryTheWordsBesideEachEvent(t *testing.T) {
	t.Parallel()
	database, viewer := seedIssues(t, "DEMO-1", "DEMO-2")
	seedMarks(t, database, "Read the window rule")
	read := marksRead(t, database, viewer)
	marks, err := readMarks(t.Context(), read, nil, []string{"DEMO-1", "DEMO-2"}, markSelection{})
	if err != nil {
		t.Fatalf("read the marks: %v", err)
	}
	byID := map[string]activity.TimelineMark{}
	for _, mark := range marks["DEMO-1"] {
		byID[mark.ID] = mark
	}
	for _, c := range []struct{ id, kind, label, href string }{
		{"dispatch-1", "issue.created", "issue.created", "dispatch://DEMO-1"},
		{"dispatch-2", "comment.created", "Read the window rule", "dispatch://DEMO-1/comment/" + commentID},
		{"dispatch-3", "comment.created", "comment.created", "dispatch://DEMO-1/comment/22222222-2222-4222-8222-222222222222"},
		{"dispatch-4", "ask.opened", "Which window?", "dispatch://DEMO-1/ask/33333333-3333-4333-8333-333333333333"},
		{"dispatch-5", "artifact.created", "artifact.created", "dispatch://DEMO-1/artifact/the-plan"},
		{"dispatch-6", "issue.updated", "done", "dispatch://DEMO-1"},
	} {
		mark, held := byID[c.id]
		if !held {
			t.Errorf("%s: the marks hold none of it", c.id)
			continue
		}
		if mark.Kind != c.kind || mark.Label != c.label || mark.Href == nil || *mark.Href != c.href {
			t.Errorf("%s: got kind %q, label %q, href %v; want %q, %q, %q",
				c.id, mark.Kind, mark.Label, value(mark.Href), c.kind, c.label, c.href)
		}
	}
	if _, drawn := byID["dispatch-7"]; drawn {
		t.Error("an issue.updated event that changed no state is drawn, and the prototype draws none")
	}
}

// TestTheWordsOfAMarkAreCutWithoutBreakingAnIssueKey holds the label to its length: words longer
// than the mark's limit are cut and say so, and the cut never ends inside an issue key.
func TestTheWordsOfAMarkAreCutWithoutBreakingAnIssueKey(t *testing.T) {
	t.Parallel()
	database, viewer := seedIssues(t, "DEMO-1", "DEMO-2")
	long := strings.Repeat("a", activity.TimelineMarkLabelRunes-4) + " DEMO-1234 and more words"
	seedMarks(t, database, long)
	read := marksRead(t, database, viewer)
	marks, err := readMarks(t.Context(), read, nil, []string{"DEMO-1"}, markSelection{})
	if err != nil {
		t.Fatalf("read the marks: %v", err)
	}
	var cut activity.TimelineMark
	for _, mark := range marks["DEMO-1"] {
		if mark.ID == "dispatch-2" {
			cut = mark
		}
	}
	if !cut.Truncated {
		t.Errorf("the words were cut and the mark does not say so: %q", cut.Label)
	}
	if runes := len([]rune(cut.Label)); runes > activity.TimelineMarkLabelRunes {
		t.Errorf("the label holds %d characters, want at most %d", runes, activity.TimelineMarkLabelRunes)
	}
	if strings.Contains(cut.Label, "DEMO-12") && !strings.Contains(cut.Label, "DEMO-1234") {
		t.Errorf("the cut broke an issue key: %q", cut.Label)
	}
	short := marksOfShortBody(t)
	if short.Truncated {
		t.Errorf("words inside the limit are not cut, and the mark says they were: %q", short.Label)
	}
}

func marksOfShortBody(t *testing.T) activity.TimelineMark {
	t.Helper()
	database, viewer := seedIssues(t, "DEMO-1", "DEMO-2")
	seedMarks(t, database, strings.Repeat("b", activity.TimelineMarkLabelRunes))
	read := marksRead(t, database, viewer)
	marks, err := readMarks(t.Context(), read, nil, []string{"DEMO-1"}, markSelection{})
	if err != nil {
		t.Fatalf("read the marks: %v", err)
	}
	for _, mark := range marks["DEMO-1"] {
		if mark.ID == "dispatch-2" {
			return mark
		}
	}
	t.Fatal("the comment's mark is missing")
	return activity.TimelineMark{}
}

// TestAViewerWhoMayNotReadAPostGetsNoWordsOfIt is the control of the clauses that hold the words
// of a comment and an ask: a viewer the clause refuses gets the event with its type alone, where
// the reading viewer gets the body and the question.
func TestAViewerWhoMayNotReadAPostGetsNoWordsOfIt(t *testing.T) {
	t.Parallel()
	database, viewer := seedIssues(t, "DEMO-1", "DEMO-2")
	seedMarks(t, database, "Read the window rule")
	read := marksRead(t, database, viewer)
	read.Scope.Viewer = model.Viewer{Person: "mallory@example.com"}
	marks, err := readMarks(t.Context(), read, nil, []string{"DEMO-1"}, markSelection{})
	if err != nil {
		t.Fatalf("read the marks: %v", err)
	}
	labels := map[string]string{}
	for _, mark := range marks["DEMO-1"] {
		labels[mark.ID] = mark.Label
	}
	for id, want := range map[string]string{"dispatch-2": "comment.created", "dispatch-4": "ask.opened"} {
		if got, drawn := labels[id]; !drawn || got != want {
			t.Errorf("mark %s for a viewer who may not read it: got %q (drawn %v), want %q", id, got, drawn, want)
		}
	}
}

// TestTheStepsOfAPullRequestAreDrawnOnTheIssueItsCreditNames holds the pull marks to the store's
// own rule: the issue the newest attribution event credits draws the steps, also while the head
// Dispatch keeps still names the issue the pull request left.
func TestTheStepsOfAPullRequestAreDrawnOnTheIssueItsCreditNames(t *testing.T) {
	t.Parallel()
	database, viewer := seedIssues(t, "DEMO-1", "DEMO-2")
	seedMarks(t, database, "Read the window rule")
	read := marksRead(t, database, viewer)
	marks, err := readMarks(t.Context(), read, nil, []string{"DEMO-1", "DEMO-2"}, markSelection{})
	if err != nil {
		t.Fatalf("read the marks: %v", err)
	}
	if got := pullKinds(marks["DEMO-1"]); !slices.Equal(got, []string{"pull.merged", "pull.opened"}) {
		t.Errorf("the steps of the head's issue: got %v, want the opened and the merged step", got)
	}
	if got := pullKinds(marks["DEMO-2"]); !slices.Equal(got, []string{"pull.opened"}) {
		t.Errorf("the steps of the recorded pull request: got %v, want the opened step", got)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into events (id, issue_key, seq, type, actor, payload, notify, created_at) values
			(8, 'DEMO-1', 8, $1, '{"kind":"user","id":"olga@example.com"}',
				'{"repo":"acme/widgets","number":7,"from":"DEMO-1","to":"DEMO-2"}', false, $2)`,
		pullCreditEventType, window.Add(3*hourSpan)); err != nil {
		t.Fatalf("move the credit: %v", err)
	}
	moved, err := readMarks(t.Context(), read, nil, []string{"DEMO-1", "DEMO-2"}, markSelection{})
	if err != nil {
		t.Fatalf("read the marks again: %v", err)
	}
	if got := pullKinds(moved["DEMO-1"]); len(got) != 0 {
		t.Errorf("the issue the pull request left still draws its steps: %v", got)
	}
	if got := pullKinds(moved["DEMO-2"]); !slices.Equal(got, []string{"pull.merged", "pull.opened", "pull.opened"}) {
		t.Errorf("the issue the credit names: got %v, want the steps of both pull requests", got)
	}
}

// TestAPullRequestWithoutACreditIsDrawnOnOneIssue holds the fallback to one credit: where the
// head and the recorded pull request name two issues and no event credits either, only the
// head's issue draws the steps, each step once, and a merged pull request draws no close.
func TestAPullRequestWithoutACreditIsDrawnOnOneIssue(t *testing.T) {
	t.Parallel()
	database, viewer := seedIssues(t, "DEMO-1", "DEMO-2")
	seedMarks(t, database, "Read the window rule")
	if _, err := database.Pool.Exec(t.Context(), `
		insert into delivery_pull_requests (repo, number, title, url, author, created_at, issue_key, merged_at) values
			('acme/widgets', 7, 'First', 'https://github.com/acme/widgets/pull/7', 'olga', $1, 'DEMO-2', $2)`,
		window.Add(hourSpan+minute), window.Add(2*hourSpan)); err != nil {
		t.Fatalf("record the pull request for another issue: %v", err)
	}
	if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set closed_at = merged_at where number = 7`); err != nil {
		t.Fatalf("close the merged pull request: %v", err)
	}
	marks, err := readMarks(t.Context(), marksRead(t, database, viewer), nil, []string{"DEMO-1", "DEMO-2"}, markSelection{})
	if err != nil {
		t.Fatalf("read the marks: %v", err)
	}
	if got := pullKinds(marks["DEMO-1"]); !slices.Equal(got, []string{"pull.merged", "pull.opened"}) {
		t.Errorf("the head's issue: got %v, want one opened and one merged step", got)
	}
	if got := pullKinds(marks["DEMO-2"]); !slices.Equal(got, []string{"pull.opened"}) {
		t.Errorf("the recorded pull request's issue: got %v, want only the step of its own pull request", got)
	}
	alone, err := readMarks(t.Context(), marksRead(t, database, viewer), nil, []string{"DEMO-2"}, markSelection{})
	if err != nil {
		t.Fatalf("read the marks of one issue: %v", err)
	}
	if got := pullKinds(alone["DEMO-2"]); !slices.Equal(got, []string{"pull.opened"}) {
		t.Errorf("the recorded pull request's issue read alone: got %v, want the same credit as on a page of both", got)
	}
}

func pullKinds(marks []activity.TimelineMark) []string {
	var kinds []string
	for _, mark := range marks {
		if strings.HasPrefix(mark.Kind, pullMarkPrefix) {
			kinds = append(kinds, mark.Kind)
		}
	}
	slices.Sort(kinds)
	return kinds
}

// TestALaneDrawsOneMarkOfEachBucket holds the lane to the prototype's rule: a bucket draws its
// first delivery, else its first alert, and draws nothing of the other kinds.
func TestALaneDrawsOneMarkOfEachBucket(t *testing.T) {
	t.Parallel()
	w := markWindow()
	mark := func(id, kind string, minutes time.Duration) activity.TimelineMark {
		at := w.From.Add(minutes * minute)
		bucket, _ := activity.TimelineBucketOf(w, at)
		return activity.TimelineMark{ID: id, At: at, Bucket: bucket, Kind: kind, Label: kind}
	}
	drawn := laneMarks(w, []activity.TimelineMark{
		mark("a", "compaction", 1), mark("b", "pull.merged", 2), mark("c", "pull.opened", 3),
		mark("d", "issue.created", 4), mark("e", "compaction", 10), mark("f", "stage.review_changes-requested", 20),
	})
	var got []string
	for _, row := range drawn {
		got = append(got, row.ID)
	}
	if want := []string{"b", "e", "f"}; !slices.Equal(got, want) {
		t.Errorf("the lane drew %v, want %v: the delivery of the first bucket, then each alert", got, want)
	}
}

// TestTheMarksOfOneSessionAreItsCompactions holds the selection by session: it answers the
// compactions of that session alone, and none of the issue's own events.
func TestTheMarksOfOneSessionAreItsCompactions(t *testing.T) {
	t.Parallel()
	database, viewer := seedIssues(t, "DEMO-1", "DEMO-2")
	seedMarks(t, database, "Read the window rule")
	w := markWindow()
	f := newFacts(w, w.To.Add(minute))
	ended := w.To
	f.members = membersOf([]activity.SessionTie{{IssueKey: "DEMO-1", Host: testHostRef, SessionID: "one",
		WorkerRole: "worker", FoundBy: "title", StartedAt: w.From, EndedAt: &ended, Version: 1,
		Periods: []activity.Period{{From: w.From, To: w.To}}}})
	f.addCompactions([]SessionCompaction{{HostRef: testHostRef, SessionID: "one", ID: "compaction-1", At: w.From.Add(hourSpan)}})
	read := marksRead(t, database, viewer)
	marks, err := readMarks(t.Context(), read, f, []string{"DEMO-1"}, markSelection{hostRef: testHostRef, sessionID: "one"})
	if err != nil {
		t.Fatalf("read the marks: %v", err)
	}
	if len(marks["DEMO-1"]) != 1 || marks["DEMO-1"][0].Kind != "compaction" {
		t.Errorf("the marks of one session: got %v, want its compaction alone", marks["DEMO-1"])
	}
	none, err := readMarks(t.Context(), read, f, []string{"DEMO-1"}, markSelection{hostRef: testHostRef, sessionID: "other"})
	if err != nil {
		t.Fatalf("read the marks of another session: %v", err)
	}
	if len(none["DEMO-1"]) != 0 {
		t.Errorf("a session with no compaction: got %v, want none", none["DEMO-1"])
	}
}

var _ = context.Background

// TestAPullRequestOfAHiddenRepositoryIsNotDrawn holds the pull marks to the issue page's rule: a
// pull request is drawn only for a viewer who sees a project that names its repository.
func TestAPullRequestOfAHiddenRepositoryIsNotDrawn(t *testing.T) {
	t.Parallel()
	database, viewer := seedIssues(t, "DEMO-1", "DEMO-2")
	seedMarks(t, database, "Read the window rule")
	for _, statement := range []string{
		`insert into projects (key, name, default_assignee, visibility, default_repo) values
			('SECRET', 'Secret', 'olga@example.com', 'private', 'acme/secret')`,
		`insert into pull_request_heads (repo, number, head_sha, state, issue_key, url, opened_at) values
			('acme/secret', 11, 'def', 'open', 'DEMO-1', 'https://github.com/acme/secret/pull/11', $1)`,
	} {
		var args []any
		if strings.Contains(statement, "$1") {
			args = append(args, window.Add(hourSpan))
		}
		if _, err := database.Pool.Exec(t.Context(), statement, args...); err != nil {
			t.Fatalf("seed the hidden repository: %v", err)
		}
	}
	for _, c := range []struct {
		name string
		sees []string
		want []string
	}{
		{"a viewer who does not see the repository's project", []string{"DEMO"}, []string{"pull.merged", "pull.opened"}},
		{"a viewer who sees it", []string{"DEMO", "SECRET"}, []string{"pull.merged", "pull.opened", "pull.opened"}},
	} {
		read := marksRead(t, database, viewer)
		read.Scope.Viewer = model.Viewer{Person: "mallory@example.com", Sees: c.sees, AnyPrivate: true}
		marks, err := readMarks(t.Context(), read, nil, []string{"DEMO-1"}, markSelection{})
		if err != nil {
			t.Fatalf("%s: read the marks: %v", c.name, err)
		}
		if got := pullKinds(marks["DEMO-1"]); !slices.Equal(got, c.want) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}
