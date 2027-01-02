package activityopen

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/activity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const anHour = time.Hour

type issueWorld struct {
	seeded
	project string
	now     time.Time
	viewer  model.Viewer
}

func newIssueWorld(t *testing.T) issueWorld {
	t.Helper()
	seed := openSeeded(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	project := seed.project("STK")
	seed.exec("the project's age", `update projects set created_at = $2 where key = $1`,
		project, now.Add(-90*24*anHour))
	return issueWorld{seeded: seed, project: project, now: now,
		viewer: model.Viewer{Person: "reader@example.test", Sees: []string{project}, Open: true}}
}

func (w issueWorld) body(key, status string, extra map[string]any) string {
	w.t.Helper()
	payload := map[string]any{"key": key, "title": "Synthetic " + key, "status": status}
	maps.Copy(payload, extra)
	raw, err := json.Marshal(payload)
	if err != nil {
		w.t.Fatalf("build the payload of %s: %v", key, err)
	}
	return string(raw)
}

func (w issueWorld) open(key, status string, at time.Time, extra map[string]any) string {
	w.t.Helper()
	w.issue(w.project, key, status)
	w.exec("the creation time of "+key, `update issues set created_at = $2, updated_at = $2 where key = $1`, key, at)
	w.event(key, "issue.created", "user", "seed@example.test", w.body(key, status, extra), at)
	return key
}

func (w issueWorld) moved(key, status string, at time.Time, extra map[string]any) {
	w.t.Helper()
	changed := map[string]any{"changed": []string{"status"}}
	maps.Copy(changed, extra)
	w.event(key, "issue.updated", "user", "seed@example.test", w.body(key, status, changed), at)
}

func (w issueWorld) closed(key string, at time.Time) {
	w.t.Helper()
	w.closedWith(key, at, nil)
}

func (w issueWorld) closedWith(key string, at time.Time, extra map[string]any) {
	w.t.Helper()
	fields := map[string]any{"changed": []string{"status", "closed_at"}, "closed_at": at.Format(time.RFC3339Nano)}
	maps.Copy(fields, extra)
	w.exec("the close of "+key, `update issues set status = 'done', closed_at = $2 where key = $1`, key, at)
	w.event(key, "issue.closed", "user", "seed@example.test", w.body(key, "done", fields), at)
}

func (w issueWorld) claimed(key, status, kind, id string, at time.Time) {
	w.t.Helper()
	w.event(key, "issue.claimed", kind, id, w.body(key, status, map[string]any{
		"claim": map[string]any{"actor": map[string]any{"kind": kind, "id": id}, "at": at.Format(time.RFC3339Nano)},
	}), at)
}

func (w issueWorld) released(key, status, kind, id string, at time.Time) {
	w.t.Helper()
	w.event(key, "issue.released", kind, id, w.body(key, status, map[string]any{"claim": nil}), at)
}

func (w issueWorld) holdsRole(key, role, session string, at time.Time) {
	w.t.Helper()
	w.exec("the role "+role+" of "+session+" on "+key, `insert into issue_role_session_holders (issue_key, role, session, project_key, recorded_at)
		select $1, $2, $3, i.project_key, $4 from issues i where i.key = $1`, key, role, session, at)
}

func (w issueWorld) blocks(issue, target string, at time.Time) {
	w.t.Helper()
	w.exec("the link "+issue+" blocked_by "+target,
		`insert into issue_links (issue_key, kind, target_key, created_at) values ($1, 'blocked_by', $2, $3)
		 on conflict do nothing`, issue, target, at)
}

func (w issueWorld) asked(issue, id, askedOf string, at time.Time, turn string) {
	w.t.Helper()
	w.askedWith(issue, id, askedOf, at, turn, "Which way?")
}

func (w issueWorld) askedWith(issue, id, askedOf string, at time.Time, turn, question string) {
	w.t.Helper()
	recipient := any(askedOf)
	if askedOf == "" {
		recipient = nil
	}
	opening := any(turn)
	if turn != "agent" {
		opening = nil
	}
	w.exec("the ask "+id, `insert into asks (id, issue_key, author, question, state, created_at, asked_of, turn)
		values ($1::uuid, $2, '{"kind":"session","id":"asker-session"}'::jsonb, $6, 'open', $3, $4, $5)`,
		id, issue, at, recipient, opening, question)
	payload := map[string]any{"id": id, "issue_key": issue, "state": "open", "asked_of": recipient, "question": question}
	w.askEvent(issue, "ask.opened", id, payload, at)
}

func (w issueWorld) askEvent(issue, kind, id string, payload map[string]any, at time.Time) {
	w.t.Helper()
	raw, err := json.Marshal(payload)
	if err != nil {
		w.t.Fatalf("build the payload of %s: %v", kind, err)
	}
	w.event(issue, kind, "session", "asker-session", string(raw), at)
}

func (w issueWorld) answered(issue, id string, at time.Time) {
	w.t.Helper()
	w.exec("the answer of "+id, `update asks set state = 'answered',
		answer = jsonb_build_object('text', 'This way.', 'at', $2::text) where id = $1::uuid`, id, at.Format(time.RFC3339Nano))
	w.askEvent(issue, "ask.answered", id, map[string]any{"id": id, "issue_key": issue, "state": "answered"}, at)
}

func (w issueWorld) session(id, project string) {
	w.t.Helper()
	w.exec("the session "+id, `insert into agent_sessions (id, project_key, placed_by_broker) values ($1, $2, true)
		on conflict (id) do nothing`, id, project)
}

func (w issueWorld) read(keys []string) activity.Read {
	read := w.seeded.read(w.project, keys, w.now)
	read.Scope.Viewer = w.viewer
	scope := read.Scope
	read.Recheck = func(context.Context) (activity.Scope, error) { return scope, nil }
	return read
}

func (w issueWorld) board(keys []string) activity.Page[activity.IssueRow] {
	w.t.Helper()
	read := w.read(keys)
	read.Request.Limit = 200
	page, err := Read(context.Background(), read)
	if err != nil {
		w.t.Fatalf("read the open-issues page: %v", err)
	}
	return page
}

func rowOf(page activity.Page[activity.IssueRow], key string) *activity.OpenRow {
	for _, row := range page.Items {
		if row.Key == key {
			return row.Open
		}
	}
	return nil
}

func requireRow(t *testing.T, page activity.Page[activity.IssueRow], key, group, words string) *activity.OpenRow {
	t.Helper()
	row := rowOf(page, key)
	if row == nil {
		t.Fatalf("%s is no row of the page", key)
	}
	if row.Group != group || row.Words != words {
		t.Errorf("%s stands in %q as %q, want %q as %q", key, row.Group, row.Words, group, words)
	}
	return row
}

func keysOf(page activity.Page[activity.IssueRow]) []string {
	keys := make([]string, 0, len(page.Items))
	for _, row := range page.Items {
		keys = append(keys, row.Key)
	}
	return keys
}

// TestEachOpenIssueStandsInTheFirstGroupItFits gives each group one issue that also fits every
// later group, so a reader that tests the groups in another order puts it elsewhere. Each
// issue's words are the page's words for that group.
func TestEachOpenIssueStandsInTheFirstGroupItFits(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	old := w.now.Add(-5 * 24 * anHour)
	twoDaysAgo := w.now.Add(-3 * 24 * anHour).Format(time.DateOnly)

	late := w.open("STK-1", "in_progress", old, map[string]any{"due_date": twoDaysAgo, "assignee": "dana@example.test"})
	w.asked(late, "00000000-0000-4000-8000-000000000001", "", w.now.Add(-5*anHour), "")

	asks := w.open("STK-2", "in_progress", old, map[string]any{"assignee": "tewaro@example.test", "blocked_by": []string{"STK-9"}})
	w.asked(asks, "00000000-0000-4000-8000-000000000002", "", w.now.Add(-5*anHour), "")
	w.asked(asks, "00000000-0000-4000-8000-000000000003", "", w.now.Add(-2*anHour), "")
	blocker := w.open("STK-9", "backlog", old, nil)
	w.blocks(asks, blocker, old)

	blocked := w.open("STK-3", "in_progress", old, map[string]any{"blocked_by": []string{blocker}})
	w.blocks(blocked, blocker, old)
	w.event(blocked, "comment.created", "user", "writer@example.test", `{"id":"c-3"}`, w.now.Add(-10*time.Minute))

	moving := w.open("STK-4", "in_progress", old, nil)
	w.claimed(moving, "in_progress", "session", "agent-four", old)
	w.moved(moving, "in_progress", w.now.Add(-time.Minute), nil)

	review := w.open("STK-5", "needs_review", old, nil)
	w.claimed(review, "needs_review", "session", "agent-five", old)
	w.event(review, "comment.created", "user", "writer@example.test", `{"id":"c-5"}`, w.now.Add(-10*time.Minute))

	still := w.open("STK-6", "in_progress", old, nil)

	backlog := w.open("STK-7", "backlog", old, nil)
	dated := w.open("STK-8", "todo", old, map[string]any{"due_date": w.now.Add(48 * anHour).Format(time.DateOnly)})

	keys := []string{late, asks, blocked, moving, review, still, backlog, dated, blocker}
	page := w.board(keys)
	dueDay := func(date string) string {
		at, _ := time.Parse(time.DateOnly, date)
		return at.Format("2 Jan")
	}
	dueDate, _ := time.Parse(time.DateOnly, twoDaysAgo)
	requireRow(t, page, late, activity.GroupLate, "late "+duration(w.now.Sub(dueDate.AddDate(0, 0, 1)))+" · due "+dueDay(twoDaysAgo))
	requireRow(t, page, asks, activity.GroupPerson, "2 questions for tewaro · 5 h")
	requireRow(t, page, blocked, activity.GroupBlocked, "waits for STK-9 (backlog)")
	requireRow(t, page, moving, activity.GroupMoving, "status 1 min ago · no agent")
	requireRow(t, page, review, activity.GroupClose, "waits for review")
	requireRow(t, page, still, activity.GroupStill, "still 5 d · no one on it")
	requireRow(t, page, backlog, activity.GroupNotStarted, "backlog · quiet 5 d")
	requireRow(t, page, dated, activity.GroupNotStarted, "todo · quiet 5 d · due "+dueDay(w.now.Add(48*anHour).Format(time.DateOnly)))
	if late := rowOf(page, late); late.Tone != activity.ToneBad || late.Due == nil || *late.Due != twoDaysAgo {
		t.Errorf("the late row has tone %q and due %v, want bad and %s", late.Tone, late.Due, twoDaysAgo)
	}
	if row := rowOf(page, asks); len(row.Questions) != 2 || len(row.Blockers) != 1 || row.Blockers[0].Status != "backlog" {
		t.Errorf("the row that waits for a person carries questions %v and blockers %v, want both asks and its blocker", row.Questions, row.Blockers)
	}
	want := []string{late, asks, blocked, moving, review, still, backlog, dated, blocker}
	if got := keysOf(page); !slices.Equal(got, want) {
		t.Errorf("the page's order is %v, want %v", got, want)
	}
	counts := page.Open.Counts
	if counts.Open != 9 || counts.Dated != 2 || counts.Questions != 3 || counts.Late != 1 || counts.Person != 1 ||
		counts.Blocked != 1 || counts.Moving != 1 || counts.Close != 1 || counts.Still != 1 || counts.NotStarted != 3 {
		t.Errorf("the counts are %+v", counts)
	}
	wantStatuses := []activity.OpenStatusCount{{Status: "backlog", Count: 2}, {Status: "todo", Count: 1}}
	if !slices.Equal(page.Open.NotStarted, wantStatuses) {
		t.Errorf("the not-started issues by status are %v, want %v", page.Open.NotStarted, wantStatuses)
	}
	if page.Total == nil || *page.Total != 9 {
		t.Errorf("the total is %v, want 9", page.Total)
	}
	requirePlainWords(t, page)
}

// TestAnAskWhoseTurnIsTheAgentsWaitsForNoPerson holds the person group to asks a person must
// answer: an ask whose turn Dispatch records as the agent's leaves the issue where it would be
// without it, and the same issue with an ask a person must answer is the control.
func TestAnAskWhoseTurnIsTheAgentsWaitsForNoPerson(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	old := w.now.Add(-5 * 24 * anHour)
	agentTurn := w.open("STK-1", "todo", old, nil)
	w.asked(agentTurn, "00000000-0000-4000-8000-000000000011", "", old, "agent")
	personTurn := w.open("STK-2", "todo", old, map[string]any{"assignee": "dana@example.test"})
	w.asked(personTurn, "00000000-0000-4000-8000-000000000012", "lee@example.test", w.now.Add(-5*anHour), "")
	page := w.board([]string{agentTurn, personTurn})
	requireRow(t, page, agentTurn, activity.GroupNotStarted, "todo · quiet 5 d")
	requireRow(t, page, personTurn, activity.GroupPerson, "1 question for lee · 5 h")
	if page.Open.Counts.Questions != 1 {
		t.Errorf("the page counts %d questions for a person, want 1", page.Open.Counts.Questions)
	}
	w.answered(personTurn, "00000000-0000-4000-8000-000000000012", w.now.Add(-4*anHour))
	page = w.board([]string{agentTurn, personTurn})
	requireRow(t, page, personTurn, activity.GroupNotStarted, "todo")
}

// TestAnAskHandedToAPersonAfterTheCutIsTheAgentsTurnAtTheCut reads an ask at the turn it had at
// the cut: a person's question in a conversation, asked of nobody, is the agent's turn until it is
// handed to a person, so a hand-on after the cut leaves the issue out of the person group, and a
// read after the hand-on is the control. A hand-on to the issue's assignee leaves the ask asked of
// nobody, and is a hand-on all the same.
func TestAnAskHandedToAPersonAfterTheCutIsTheAgentsTurnAtTheCut(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	old := w.now.Add(-5 * 24 * anHour)
	key := w.open("STK-1", "todo", old, nil)
	assigned := w.open("STK-2", "todo", old, map[string]any{"assignee": "kim@example.test"})
	w.exec("the assignee of STK-2", `update issues set assignee = 'kim@example.test' where key = $1`, assigned)
	opened := w.now.Add(-5 * anHour)
	handed := w.now.Add(time.Hour)
	for _, ask := range []struct {
		id, issue, comment string
		askedOf            *string
	}{
		{"00000000-0000-4000-8000-000000000031", key, "00000000-0000-4000-8000-000000000032", new("lee@example.test")},
		{"00000000-0000-4000-8000-000000000033", assigned, "00000000-0000-4000-8000-000000000034", nil},
	} {
		w.exec("the ask handed on after the cut", `insert into asks (id, issue_key, author, question, state, created_at, asked_of, turn)
			values ($1::uuid, $2, '{"kind":"user","id":"writer@example.test"}'::jsonb, 'Which way?', 'open', $3, $4, null)`,
			ask.id, ask.issue, opened, ask.askedOf)
		w.askEvent(ask.issue, "ask.opened", ask.id, map[string]any{"id": ask.id, "issue_key": ask.issue, "state": "open",
			"asked_of": nil, "question": "Which way?", "under": "dispatch://comment/" + ask.comment}, opened)
		w.askEvent(ask.issue, "ask.asked_of", ask.id, map[string]any{"id": ask.id, "issue_key": ask.issue, "state": "open",
			"asked_of": ask.askedOf, "question": "Which way?"}, handed)
	}
	page := w.board([]string{key, assigned})
	requireRow(t, page, key, activity.GroupNotStarted, "todo")
	requireRow(t, page, assigned, activity.GroupNotStarted, "todo")
	w.now = handed.Add(time.Minute)
	page = w.board([]string{key, assigned})
	requireRow(t, page, key, activity.GroupPerson, "1 question for lee · 6 h")
	requireRow(t, page, assigned, activity.GroupPerson, "1 question for kim · 6 h")
}

// TestABlockerCountsWhileItIsNotDoneAndTheViewerReadsItsProject holds the blocked group to
// blockers that hold the issue: a done blocker and one in a project the viewer does not read block
// nothing and leave no word or number behind, an open blocker in another project the viewer reads
// blocks from outside the scope, and the reader of the hidden project gets both blockers.
func TestABlockerCountsWhileItIsNotDoneAndTheViewerReadsItsProject(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	old := w.now.Add(-5 * 24 * anHour)
	other := w.seeded.project("OTH")
	hidden := w.seeded.project("HID")
	w.viewer.Sees = []string{w.project, other}
	issue := w.open("STK-1", "todo", old, map[string]any{"blocked_by": []string{"HID-1", "STK-2"}})
	done := w.open("STK-2", "todo", old, nil)
	w.closed(done, w.now.Add(-2*24*anHour))
	w.issue(hidden, "HID-1", "in_progress")
	w.event("HID-1", "issue.created", "user", "seed@example.test", w.body("HID-1", "in_progress", nil), old)
	w.blocks(issue, done, old)
	w.blocks(issue, "HID-1", old)
	page := w.board([]string{issue})
	row := requireRow(t, page, issue, activity.GroupNotStarted, "todo · quiet 5 d")
	if len(row.Blockers) != 0 || page.Open.Counts.Blocked != 0 {
		t.Errorf("the blockers are %v and the blocked count %d, want none", row.Blockers, page.Open.Counts.Blocked)
	}
	w.issue(other, "OTH-1", "in_progress")
	w.event("OTH-1", "issue.created", "user", "seed@example.test", w.body("OTH-1", "in_progress", nil), old)
	w.event(issue, "issue.updated", "user", "seed@example.test", w.body(issue, "todo", map[string]any{
		"changed": []string{"blocked_by"}, "blocked_by": []string{"HID-1", "OTH-1", "STK-2"}}), old.Add(anHour))
	w.blocks(issue, "OTH-1", old)
	page = w.board([]string{issue})
	row = requireRow(t, page, issue, activity.GroupBlocked, "waits for OTH-1 (in progress)")
	if len(row.Blockers) != 1 || row.Blockers[0].Key != "OTH-1" {
		t.Errorf("the blockers are %v, want OTH-1 alone", row.Blockers)
	}
	w.viewer.Sees = []string{w.project, other, hidden}
	page = w.board([]string{issue})
	row = requireRow(t, page, issue, activity.GroupBlocked, "waits for HID-1 (in progress) +1")
	if len(row.Blockers) != 2 {
		t.Errorf("the reader of HID gets the blockers %v, want HID-1 and OTH-1", row.Blockers)
	}
}

// TestTheClaimHoldersRecordsSayWhetherTheAgentMovesTheIssueOrStopped holds the agent half of the
// groups: a record of the session that holds the claim within three hours moves the issue even
// when the record is on another issue, the same session silent for five hours stopped, and an
// issue in progress that no one holds says so.
func TestTheClaimHoldersRecordsSayWhetherTheAgentMovesTheIssueOrStopped(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	old := w.now.Add(-5 * 24 * anHour)
	held := w.open("STK-1", "in_progress", old, nil)
	w.claimed(held, "in_progress", "session", "agent-one", old)
	elsewhere := w.open("STK-2", "todo", old, nil)
	w.event(elsewhere, "comment.created", "session", "agent-one", `{"id":"c-1"}`, w.now.Add(-20*time.Minute))
	page := w.board([]string{held})
	requireRow(t, page, held, activity.GroupMoving, "agent active 20 min ago")
	if page.Open.Counts.AgentsAtWork != 1 {
		t.Errorf("the page counts %d agents at work, want 1", page.Open.Counts.AgentsAtWork)
	}
	w.exec("the agent's record five hours back", `update events set created_at = $1 where issue_key = $2 and type = 'comment.created'`,
		w.now.Add(-5*anHour), elsewhere)
	page = w.board([]string{held})
	requireRow(t, page, held, activity.GroupStill, "agent stopped · 5 h")
	if page.Open.Counts.AgentsAtWork != 0 {
		t.Errorf("the page counts %d agents at work, want 0", page.Open.Counts.AgentsAtWork)
	}
	w.released(held, "in_progress", "session", "agent-one", w.now.Add(-4*24*anHour))
	page = w.board([]string{held})
	requireRow(t, page, held, activity.GroupStill, "still 4 d · no one on it")
}

// TestMovingNowEndsThreeHoursAfterTheLastRecord is the boundary of the moving group: a record
// one millisecond inside three hours moves the issue, and one exactly three hours before the cut
// leaves it standing still.
func TestMovingNowEndsThreeHoursAfterTheLastRecord(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	key := w.open("STK-1", "in_progress", w.now.Add(-5*24*anHour), nil)
	w.claimed(key, "in_progress", "user", "dana@example.test", w.now.Add(-5*24*anHour))
	w.event(key, "comment.created", "user", "writer@example.test", `{"id":"c-1"}`, w.now.Add(-activity.MovingWithin+time.Millisecond))
	requireRow(t, w.board([]string{key}), key, activity.GroupMoving, "comment 3 h ago · no agent")
	w.exec("the comment at three hours", `update events set created_at = $1 where type = 'comment.created'`,
		w.now.Add(-activity.MovingWithin))
	requireRow(t, w.board([]string{key}), key, activity.GroupStill, "still 3 h")
}

// TestCloseToDoneSaysWhatIsLeftClosestFirst holds the close group's words and order: every child
// done and in review first, then every child done, then testing, then review, each quiet when
// nothing moved for a day; a recent record leaves an issue close to done rather than moving.
func TestCloseToDoneSaysWhatIsLeftClosestFirst(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	old := w.now.Add(-3 * 24 * anHour)
	review := w.open("STK-1", "needs_review", old, nil)
	reviewKids := w.open("STK-2", "needs_review", old, nil)
	kid := w.open("STK-3", "todo", old, map[string]any{"parent": reviewKids})
	w.closedWith(kid, old.Add(anHour), map[string]any{"parent": reviewKids})
	kidsDone := w.open("STK-4", "in_progress", old, nil)
	for i, key := range []string{"STK-5", "STK-6"} {
		w.open(key, "todo", old, map[string]any{"parent": kidsDone})
		w.closedWith(key, old.Add(time.Duration(i+1)*anHour), map[string]any{"parent": kidsDone})
	}
	testing := w.open("STK-7", "testing", old, nil)
	w.event(testing, "comment.created", "user", "writer@example.test", `{"id":"c-7"}`, w.now.Add(-5*time.Minute))
	keys := []string{review, reviewKids, kid, kidsDone, "STK-5", "STK-6", testing}
	page := w.board(keys)
	requireRow(t, page, reviewKids, activity.GroupClose, "waits for review · 1/1 done · quiet 3 d")
	requireRow(t, page, kidsDone, activity.GroupClose, "2/2 child issues done · quiet 3 d")
	requireRow(t, page, testing, activity.GroupClose, "in testing")
	requireRow(t, page, review, activity.GroupClose, "waits for review · quiet 3 d")
	want := []string{reviewKids, kidsDone, testing, review}
	if got := keysOf(page)[:4]; !slices.Equal(got, want) {
		t.Errorf("the close group's order is %v, want %v", got, want)
	}
}

// TestTheFinishedIssuesAreThoseDoneInTheWindowAndTheRestOfTheTreeIsCounted holds the finished fold
// and the figures of the tree below the root: an issue done in the window is a finished row, one
// done before it is counted as earlier, and the root counts in neither.
func TestTheFinishedIssuesAreThoseDoneInTheWindowAndTheRestOfTheTreeIsCounted(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	old := w.now.Add(-5 * 24 * anHour)
	root := w.open("STK-1", "in_progress", old, nil)
	recent := w.open("STK-2", "todo", old, map[string]any{"parent": root})
	closedAt := w.now.Add(-2 * anHour)
	w.closedWith(recent, closedAt, map[string]any{"parent": root})
	earlier := w.open("STK-3", "todo", old, map[string]any{"parent": root})
	w.closedWith(earlier, w.now.Add(-3*24*anHour), map[string]any{"parent": root})
	open := w.open("STK-4", "todo", old, map[string]any{"parent": root})
	read := w.read([]string{root, recent, earlier, open})
	read.Scope.Selector.Root = root
	read.Request.Limit = 200
	page, err := Read(context.Background(), read)
	if err != nil {
		t.Fatalf("read the page of the tree: %v", err)
	}
	row := requireRow(t, page, recent, activity.GroupFinished, "done "+closedAt.Format("2 Jan 15:04"))
	if row.ClosedAt == nil || !row.ClosedAt.Equal(closedAt) {
		t.Errorf("the finished row closed at %v, want %s", row.ClosedAt, closedAt)
	}
	if rowOf(page, earlier) != nil {
		t.Errorf("%s, done before the window, is a row", earlier)
	}
	if got := page.Open.Below; got != (activity.OpenProgress{Done: 2, Total: 3}) {
		t.Errorf("the tree below the root is %+v, want 2 of 3 done", got)
	}
	if page.Open.Counts.Finished != 1 || page.Open.Counts.Earlier != 1 || page.Open.Counts.Open != 2 {
		t.Errorf("the counts are %+v, want 1 finished, 1 earlier and 2 open", page.Open.Counts)
	}
	if page.Open.Root == nil || page.Open.Root.Key != root || page.Open.Root.Title != "Synthetic "+root {
		t.Errorf("the root is %+v, want %s with its title", page.Open.Root, root)
	}
	if got := keysOf(page); got[len(got)-1] != recent {
		t.Errorf("the page's order is %v, want the finished row last", got)
	}
}

// TestAClosedRootIsNoFinishedRow holds the finished fold to the tree below the root: a root done
// in the window is neither a row nor a finished issue, and its child done in the window is both.
func TestAClosedRootIsNoFinishedRow(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	old := w.now.Add(-5 * 24 * anHour)
	root := w.open("STK-1", "in_progress", old, nil)
	kid := w.open("STK-2", "todo", old, map[string]any{"parent": root})
	w.closedWith(kid, w.now.Add(-3*anHour), map[string]any{"parent": root})
	w.closed(root, w.now.Add(-2*anHour))
	read := w.read([]string{root, kid})
	read.Scope.Selector.Root = root
	read.Request.Limit = 200
	page, err := Read(context.Background(), read)
	if err != nil {
		t.Fatalf("read the page of the closed tree: %v", err)
	}
	if got := keysOf(page); !slices.Equal(got, []string{kid}) {
		t.Errorf("the rows are %v, want the child alone", got)
	}
	if page.Open.Counts.Finished != 1 || page.Open.Below != (activity.OpenProgress{Done: 1, Total: 1}) {
		t.Errorf("the counts are %+v below %+v, want 1 finished of 1 below", page.Open.Counts, page.Open.Below)
	}
}

// TestAnAgentAtWorkMovesAnIssueCloseToDone puts an issue in review whose claim holder wrote ten
// minutes ago in the moving group, and the same issue with the holder silent for a day back in
// the close group.
func TestAnAgentAtWorkMovesAnIssueCloseToDone(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	old := w.now.Add(-3 * 24 * anHour)
	review := w.open("STK-1", "needs_review", old, nil)
	w.claimed(review, "needs_review", "session", "agent-one", old)
	elsewhere := w.open("STK-2", "todo", old, nil)
	w.event(elsewhere, "comment.created", "session", "agent-one", `{"id":"c-1"}`, w.now.Add(-10*time.Minute))
	requireRow(t, w.board([]string{review}), review, activity.GroupMoving, "agent active 10 min ago")
	w.exec("the agent's record a day back", `update events set created_at = $1 where issue_key = $2 and type = 'comment.created'`,
		w.now.Add(-24*anHour), elsewhere)
	requireRow(t, w.board([]string{review}), review, activity.GroupClose, "waits for review · quiet 3 d")
}

// TestTheRecheckedScopeDecidesTheRows holds the page to the scope rechecked after the reads: an
// issue the recheck no longer names is no row, and a blocker in a project the viewer lost blocks
// nothing. The first read, with the scope as it was, is the control.
func TestTheRecheckedScopeDecidesTheRows(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	old := w.now.Add(-5 * 24 * anHour)
	other := w.seeded.project("OTH")
	w.viewer.Sees = []string{w.project, other}
	w.issue(other, "OTH-1", "in_progress")
	w.event("OTH-1", "issue.created", "user", "seed@example.test", w.body("OTH-1", "in_progress", nil), old)
	blocked := w.open("STK-1", "todo", old, map[string]any{"blocked_by": []string{"OTH-1"}})
	w.blocks(blocked, "OTH-1", old)
	dropped := w.open("STK-2", "todo", old, nil)
	page := w.board([]string{blocked, dropped})
	requireRow(t, page, blocked, activity.GroupBlocked, "waits for OTH-1 (in progress)")
	requireRow(t, page, dropped, activity.GroupNotStarted, "todo · quiet 5 d")

	read := w.read([]string{blocked, dropped})
	read.Request.Limit = 200
	rechecked := read.Scope
	rechecked.Issues = []string{blocked}
	rechecked.Viewer.Sees = []string{w.project}
	read.Recheck = func(context.Context) (activity.Scope, error) { return rechecked, nil }
	page, err := Read(context.Background(), read)
	if err != nil {
		t.Fatalf("read the page with the rechecked scope: %v", err)
	}
	if got := keysOf(page); !slices.Equal(got, []string{blocked}) {
		t.Errorf("the rows are %v, want %s alone", got, blocked)
	}
	if row := requireRow(t, page, blocked, activity.GroupNotStarted, "todo · quiet 5 d"); len(row.Blockers) != 0 {
		t.Errorf("the blockers are %v, want none the viewer cannot read", row.Blockers)
	}
}

// TestTheRecheckedViewerDecidesTheAgentsRecords holds the agent half to the access rechecked after
// the reads: a record of the claim holder or of a role holder in a project the viewer lost neither
// moves the issue, names a role nor counts an agent at work. The read with the access as it was is
// the control.
func TestTheRecheckedViewerDecidesTheAgentsRecords(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	old := w.now.Add(-5 * 24 * anHour)
	other := w.seeded.project("OTH")
	w.viewer.Sees = []string{w.project, other}
	w.issue(other, "OTH-1", "in_progress")
	w.event("OTH-1", "issue.created", "user", "seed@example.test", w.body("OTH-1", "in_progress", nil), old)
	claimed := w.open("STK-1", "in_progress", old, nil)
	w.claimed(claimed, "in_progress", "session", "agent-one", old)
	roled := w.open("STK-2", "in_progress", old, nil)
	w.holdsRole(roled, "architect", "arch-one", old)
	w.event("OTH-1", "comment.created", "session", "agent-one", `{"id":"c-1"}`, w.now.Add(-20*time.Minute))
	w.event("OTH-1", "comment.created", "session", "arch-one", `{"id":"c-2"}`, w.now.Add(-30*time.Minute))
	keys := []string{claimed, roled}
	page := w.board(keys)
	requireRow(t, page, claimed, activity.GroupMoving, "agent active 20 min ago")
	requireRow(t, page, roled, activity.GroupMoving, "architect")
	if page.Open.Counts.AgentsAtWork != 2 {
		t.Errorf("the control counts %d agents at work, want 2", page.Open.Counts.AgentsAtWork)
	}

	read := w.read(keys)
	read.Request.Limit = 200
	rechecked := read.Scope
	rechecked.Viewer.Sees = []string{w.project}
	read.Recheck = func(context.Context) (activity.Scope, error) { return rechecked, nil }
	page, err := Read(context.Background(), read)
	if err != nil {
		t.Fatalf("read the page with the rechecked access: %v", err)
	}
	requireRow(t, page, claimed, activity.GroupStill, "agent stopped · 5 d")
	requireRow(t, page, roled, activity.GroupStill, "still 5 d · no one on it")
	if page.Open.Counts.AgentsAtWork != 0 {
		t.Errorf("the page counts %d agents at work from a project the viewer lost, want 0", page.Open.Counts.AgentsAtWork)
	}
}

// TestAParentTheViewerCannotReadIsNoParent holds the parent key to the viewer's access: a parent
// in a project the viewer does not read is no parent of the row, and a viewer who reads that
// project is the control.
func TestAParentTheViewerCannotReadIsNoParent(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	old := w.now.Add(-5 * 24 * anHour)
	hidden := w.seeded.project("HID")
	w.issue(hidden, "HID-1", "in_progress")
	w.event("HID-1", "issue.created", "user", "seed@example.test", w.body("HID-1", "in_progress", nil), old)
	parent := map[string]any{"parent": "HID-1"}
	open := w.open("STK-1", "todo", old, parent)
	finished := w.open("STK-2", "in_progress", old, parent)
	w.closedWith(finished, w.now.Add(-time.Hour), parent)
	keys := []string{open, finished}
	parents := func() []string {
		page := w.board(keys)
		if got := keysOf(page); !slices.Equal(got, []string{open, finished}) {
			t.Fatalf("the rows are %v, want the open and the finished issue", got)
		}
		named := []string{}
		for _, row := range page.Items {
			if row.Parent != nil {
				named = append(named, row.Key+" under "+*row.Parent)
			}
		}
		return named
	}
	if got := parents(); len(got) != 0 {
		t.Errorf("the rows name parents the viewer cannot read: %v", got)
	}
	w.viewer.Sees = []string{w.project, hidden}
	if got, want := parents(), []string{open + " under HID-1", finished + " under HID-1"}; !slices.Equal(got, want) {
		t.Errorf("for a viewer who reads the parent's project the rows name %v, want %v", got, want)
	}
}

// TestTheRolesAtWorkNameAMovingIssue names the roles of the sessions that hold a role on the issue
// and wrote a record within three hours, newest first and two at most, and counts each session once
// as an agent at work. A role holder silent for four hours moves nothing.
func TestTheRolesAtWorkNameAMovingIssue(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	old := w.now.Add(-5 * 24 * anHour)
	busy := w.open("STK-1", "needs_review", old, nil)
	w.claimed(busy, "needs_review", "session", "impl-one", old)
	w.holdsRole(busy, "architect", "arch-one", old)
	w.holdsRole(busy, "implementer", "impl-one", old)
	w.holdsRole(busy, "reviewer", "rev-one", old)
	w.event(busy, "comment.created", "session", "arch-one", `{"id":"c-1"}`, w.now.Add(-2*anHour))
	w.event(busy, "comment.created", "session", "impl-one", `{"id":"c-2"}`, w.now.Add(-10*time.Minute))
	w.event(busy, "comment.created", "session", "rev-one", `{"id":"c-3"}`, w.now.Add(-time.Hour))
	quiet := w.open("STK-2", "in_progress", old, nil)
	w.holdsRole(quiet, "architect", "arch-two", old)
	w.event(quiet, "comment.created", "session", "arch-two", `{"id":"c-4"}`, w.now.Add(-4*anHour))
	page := w.board([]string{busy, quiet})
	requireRow(t, page, busy, activity.GroupMoving, "implementer, reviewer")
	requireRow(t, page, quiet, activity.GroupStill, "still 4 h · no one on it")
	if page.Open.Counts.AgentsAtWork != 3 {
		t.Errorf("the page counts %d agents at work, want the three sessions of the busy issue", page.Open.Counts.AgentsAtWork)
	}
	requirePlainWords(t, page)
}

// TestTheRoleHoldersAtTheCutAreThoseBeforeTheFirstChangeAfterIt reads the role holders of an
// issue at the cut from the first change of its holders after the cut, since the holder table
// keeps only the present set: the architect replaced after the cut still names the moving row at
// the cut, and a read after the change is the control. A role names the one session that Dispatch
// publishes for it, whose every change is an event, so a second session of the role that leaves
// after the cut, with no event, changes no read of the cut. Two sessions that tie are ordered byte
// by byte, as the writer orders them.
func TestTheRoleHoldersAtTheCutAreThoseBeforeTheFirstChangeAfterIt(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	old := w.now.Add(-5 * 24 * anHour)
	key := w.open("STK-1", "in_progress", old, nil)
	changed := w.now.Add(30 * time.Minute)
	w.holdsRole(key, "architect", "arch-new", changed)
	w.event(key, "comment.created", "session", "arch-old", `{"id":"c-1"}`, w.now.Add(-time.Hour))
	w.event(key, "issue.role_holders_changed", "user", "seed@example.test", fmt.Sprintf(
		`{"key":%q,"holders":[{"role":"architect","session":"arch-new","recorded_at":%q}],`+
			`"previous_holders":[{"role":"architect","session":"arch-old","recorded_at":%q}]}`,
		key, changed.Format(time.RFC3339Nano), old.Format(time.RFC3339Nano)), changed)
	shared := w.open("STK-2", "in_progress", old, nil)
	w.holdsRole(shared, "architect", "arch-lead", old.Add(anHour))
	w.holdsRole(shared, "architect", "arch-helper", old)
	w.event(shared, "comment.created", "session", "arch-helper", `{"id":"c-2"}`, w.now.Add(-time.Hour))
	tied := w.open("STK-3", "in_progress", old, nil)
	w.holdsRole(tied, "architect", "session-Z", old)
	w.holdsRole(tied, "architect", "session-z", old)
	w.event(key, "comment.created", "session", "session-z", `{"id":"c-3"}`, w.now.Add(-2*time.Hour))
	page := w.board([]string{key, shared, tied})
	requireRow(t, page, key, activity.GroupMoving, "architect")
	requireRow(t, page, shared, activity.GroupMoving, "comment 1 h ago · no agent")
	requireRow(t, page, tied, activity.GroupMoving, "architect")
	if page.Open.Counts.AgentsAtWork != 2 {
		t.Errorf("the page counts %d agents at work at the cut, want arch-old and session-z", page.Open.Counts.AgentsAtWork)
	}
	w.exec("arch-helper leaves after the cut", `delete from issue_role_session_holders where session = 'arch-helper'`)
	page = w.board([]string{key, shared})
	requireRow(t, page, key, activity.GroupMoving, "architect")
	requireRow(t, page, shared, activity.GroupMoving, "comment 1 h ago · no agent")
	w.now = changed.Add(time.Minute)
	requireRow(t, w.board([]string{key}), key, activity.GroupMoving, "comment 2 h ago · no agent")
}

// TestAQuestionThatReachesNoPersonSaysHowManyAndHowOld gives an ask with no recipient, on an issue
// with no assignee, in a project whose default assignee the records do not give at the cut.
func TestAQuestionThatReachesNoPersonSaysHowManyAndHowOld(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	key := w.open("STK-1", "todo", w.now.Add(-5*24*anHour), nil)
	w.asked(key, "00000000-0000-4000-8000-000000000021", "", w.now.Add(-5*anHour), "")
	w.exec("a default assignee set after the cut", `insert into events (project_key, seq, type, actor, payload, notify, created_at)
		select $1, coalesce(max(seq), 0) + 1, 'settings.project_default_assignee.updated',
			'{"kind":"user","id":"seed"}'::jsonb, '{"assignee":"lee@example.test"}'::jsonb, false, $2
		from events where project_key = $1 and issue_key is null`, w.project, w.now.Add(time.Minute))
	requireRow(t, w.board([]string{key}), key, activity.GroupPerson, "1 question · 5 h")
}

// TestARecordAfterTheCutIsNoPartOfThePage holds the cut as the only clock: a status change and a
// comment after it neither move the issue nor change its group, and an issue created after it is
// no row.
func TestARecordAfterTheCutIsNoPartOfThePage(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	key := w.open("STK-1", "todo", w.now.Add(-30*anHour), nil)
	w.event(key, "comment.created", "user", "writer@example.test", `{"id":"c-1"}`, w.now.Add(time.Minute))
	w.moved(key, "needs_review", w.now.Add(2*time.Minute), nil)
	later := w.open("STK-2", "todo", w.now.Add(time.Minute), nil)
	page := w.board([]string{key, later})
	requireRow(t, page, key, activity.GroupNotStarted, "todo · quiet 30 h")
	if rowOf(page, later) != nil || page.Total == nil || *page.Total != 1 {
		t.Errorf("an issue created after the cut gives rows %v and total %v, want one row", keysOf(page), page.Total)
	}
}

// TestAnIssueWithNoRecordMakesTheTotalUnknown separates an issue that did not exist at the cut,
// which is no gap, from one whose records give nothing at the cut, which makes the total unknown
// with the reason.
func TestAnIssueWithNoRecordMakesTheTotalUnknown(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	key := w.open("STK-1", "todo", w.now.Add(-30*anHour), nil)
	w.issue(w.project, "STK-3", "todo")
	w.exec("the age of the issue with no record", `update issues set created_at = $1 where key = 'STK-3'`,
		w.now.Add(-30*anHour))
	page := w.board([]string{key, "STK-3"})
	if len(page.Items) != 1 {
		t.Fatalf("an issue with no record answers %v, want the one recorded issue", keysOf(page))
	}
	if page.Total != nil || page.TotalUnknown == nil || page.TotalUnknown.Reason != activity.ReasonNotRecorded ||
		page.TotalUnknown.Detail != "1 issue with no Dispatch record" {
		t.Errorf("the total is %v beside %+v, want it unknown for the issue with no record", page.Total, page.TotalUnknown)
	}
}

// TestTheReaderSelectsNothingOutsideTheScopeAndPagesInThePagesOrder holds the rules every reader
// of the route shares: nothing outside Scope.Issues is selected, and limit and offset page the
// ordered rows.
func TestTheReaderSelectsNothingOutsideTheScopeAndPagesInThePagesOrder(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	old := w.now.Add(-5 * 24 * anHour)
	first := w.open("STK-1", "in_progress", old, nil)
	second := w.open("STK-2", "todo", old, nil)
	outside := w.open("STK-3", "todo", old, nil)
	read := w.read([]string{first, second})
	read.Request.Limit, read.Request.Offset = 1, 1
	page, err := Read(context.Background(), read)
	if err != nil {
		t.Fatalf("read the second page: %v", err)
	}
	if got := keysOf(page); !slices.Equal(got, []string{second}) || page.Total == nil || *page.Total != 2 {
		t.Errorf("the second page of one row is %v of %v, want %s of 2", got, page.Total, second)
	}
	if rowOf(w.board([]string{first, second}), outside) != nil {
		t.Errorf("%s is a row, and it is outside the scope", outside)
	}
}
