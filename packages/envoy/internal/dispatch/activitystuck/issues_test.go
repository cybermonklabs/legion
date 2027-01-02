package activitystuck

import (
	"context"
	"encoding/json"
	"maps"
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
	w.exec("the close of "+key, `update issues set status = 'done', closed_at = $2 where key = $1`, key, at)
	w.event(key, "issue.closed", "user", "seed@example.test",
		w.body(key, "done", map[string]any{"changed": []string{"status", "closed_at"},
			"closed_at": at.Format(time.RFC3339Nano)}), at)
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

func (w issueWorld) list(keys []string, moves map[string]Move) ([]issueFacts, *pageFacts) {
	w.t.Helper()
	facts := &pageFacts{}
	found, err := readIssues(context.Background(), w.read(keys), w.now, moves, facts)
	if err != nil {
		w.t.Fatalf("read the issues of the stuck list: %v", err)
	}
	return found, facts
}

func (w issueWorld) lineOf(keys []string, key string) *activity.StuckLine {
	w.t.Helper()
	found, _ := w.list(keys, nil)
	for _, issue := range found {
		if issue.Key == key {
			return issue.Line
		}
	}
	w.t.Fatalf("%s is no row of the answer: %v", key, found)
	return nil
}

func issueLineOf(found []issueFacts, key string) *activity.StuckLine {
	for _, issue := range found {
		if issue.Key == key {
			return issue.Line
		}
	}
	return nil
}

func issueText(value *string) string {
	if value == nil {
		return "<null>"
	}
	return *value
}

func issueWhen(value *time.Time) string {
	if value == nil {
		return "<null>"
	}
	return value.UTC().Format(time.RFC3339Nano)
}

// TestTheStuckListReadsTheIssuesOfTheScopeAtOneCutWhateverTheWindow holds the two rules every
// reader of the route shares: nothing outside Scope.Issues is selected, and the cut, not the
// window's length, decides what is stuck.
func TestTheStuckListReadsTheIssuesOfTheScopeAtOneCutWhateverTheWindow(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	inside := w.open("STK-1", "todo", w.now.Add(-30*anHour), nil)
	outside := w.open("STK-2", "todo", w.now.Add(-30*anHour), nil)
	found, facts := w.list([]string{inside}, nil)
	if len(found) != 1 || found[0].Key != inside || found[0].Line == nil {
		t.Fatalf("the scope of one issue answers %v, want the line of %s alone", found, inside)
	}
	if issueLineOf(found, outside) != nil {
		t.Errorf("%s is in the answer, and it is outside the scope", outside)
	}
	if len(facts.notes()) != 0 {
		t.Errorf("the page notes %v, want none", facts.notes())
	}
	read := w.read([]string{inside})
	read.Request.Window = activity.Window{From: w.now.Add(-7 * 24 * anHour), To: w.now}
	week, err := readIssues(context.Background(), read, w.now, nil, &pageFacts{})
	if err != nil {
		t.Fatalf("read the issues over a week: %v", err)
	}
	if len(week) != 1 || week[0].Line == nil || !week[0].Line.LastMovedAt.Equal(found[0].Line.LastMovedAt) {
		t.Errorf("the week's answer is %v, want the same line as the day's", week)
	}
}

// TestARecordedStepOneMillisecondInsideTwoHoursTakesTheIssueOffTheList is the boundary of the
// rule: a step exactly two hours before the cut leaves the issue stuck, and one millisecond
// later takes its line away. The first half is the control that the list can hold the issue.
func TestARecordedStepOneMillisecondInsideTwoHoursTakesTheIssueOffTheList(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	key := w.open("STK-1", "todo", w.now.Add(-30*anHour), nil)
	step := w.now.Add(-activity.StuckInactivity)
	w.event(key, "comment.created", "user", "writer@example.test", `{"id":"c-1"}`, step)
	line := w.lineOf([]string{key}, key)
	if line == nil || !line.LastMovedAt.Equal(step) || line.LastMovedBy != "Comment in Dispatch" {
		t.Fatalf("a step exactly two hours before the cut gives the line %+v, want it at %s by a comment", line, issueWhen(&step))
	}
	w.exec("the step one millisecond later", `update events set created_at = $1 where type = 'comment.created'`,
		step.Add(time.Millisecond))
	if line := w.lineOf([]string{key}, key); line != nil {
		t.Errorf("a step one millisecond inside two hours leaves the line %+v, want none", line)
	}
}

// TestANonMovementIssueUpdateLeavesTheIssueOnTheList is the control of the movement rule: an
// issue.updated that changes a title and not the status moves nothing, so the issue stays
// listed at its creation. Without it a statement that counts every issue.updated reads clean.
func TestANonMovementIssueUpdateLeavesTheIssueOnTheList(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	created := w.now.Add(-30 * anHour)
	key := w.open("STK-1", "todo", created, nil)
	w.event(key, "issue.updated", "user", "writer@example.test",
		w.body(key, "todo", map[string]any{"changed": []string{"title", "labels"}, "title": "Renamed"}),
		w.now.Add(-time.Minute))
	line := w.lineOf([]string{key}, key)
	if line == nil {
		t.Fatalf("a title change took %s off the list, and it moves no issue", key)
	}
	if !line.LastMovedAt.Equal(created) || line.LastMovedBy != "Issue created in Dispatch" {
		t.Errorf("the line moved at %s by %q, want the creation at %s", issueWhen(&line.LastMovedAt), line.LastMovedBy, issueWhen(&created))
	}
}

// TestARecordAfterTheCutMovesNoIssue holds the cut as the only clock: a comment written after it
// is no movement, and a status change after it is not the issue's state.
func TestARecordAfterTheCutMovesNoIssue(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	created := w.now.Add(-30 * anHour)
	key := w.open("STK-1", "todo", created, nil)
	w.event(key, "comment.created", "user", "writer@example.test", `{"id":"c-1"}`, w.now.Add(time.Minute))
	w.moved(key, "needs_review", w.now.Add(2*time.Minute), nil)
	found, _ := w.list([]string{key}, nil)
	line := issueLineOf(found, key)
	if line == nil || !line.LastMovedAt.Equal(created) {
		t.Fatalf("records after the cut gave the line %+v, want the creation at %s", line, issueWhen(&created))
	}
	if found[0].State != "todo" || line.WaitsOn.Kind != activity.WaitNone {
		t.Errorf("the issue reads state %q and waits on %q, want todo and no wait", found[0].State, line.WaitsOn.Kind)
	}
}

// TestAClosedIssueHasNoLineOfItsOwn keeps the list to open work: a closed issue is still a row
// the pull half can hang a line on, and carries no line of its own.
func TestAClosedIssueHasNoLineOfItsOwn(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	key := w.open("STK-1", "todo", w.now.Add(-30*anHour), nil)
	w.closed(key, w.now.Add(-20*anHour))
	found, _ := w.list([]string{key}, nil)
	if len(found) != 1 || found[0].State != "done" {
		t.Fatalf("the closed issue reads %v, want one row in state done", found)
	}
	if found[0].Line != nil {
		t.Errorf("the closed issue carries the line %+v, want none", found[0].Line)
	}
}

// TestAnIssueCreatedAfterTheCutIsLeftOutAndOneWithNoRecordMakesTheCountUnknown separates the two
// causes the prototype folded into one count: an issue that did not exist at the cut is no gap,
// and an issue whose records give nothing at the cut is, so the total reads unknown with the
// reason rather than a bare count.
func TestAnIssueCreatedAfterTheCutIsLeftOutAndOneWithNoRecordMakesTheCountUnknown(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	stuck := w.open("STK-1", "todo", w.now.Add(-30*anHour), nil)
	later := w.open("STK-2", "todo", w.now.Add(time.Minute), nil)
	found, facts := w.list([]string{stuck, later}, nil)
	if len(found) != 1 || found[0].Key != stuck {
		t.Fatalf("an issue created after the cut answers %v, want the one issue that existed", found)
	}
	if total, unknown := facts.total(len(found)); unknown != nil || total == nil || *total != 1 {
		t.Errorf("the count is %v beside %+v, want a known 1: the issue did not exist at the cut", total, unknown)
	}
	w.issue(w.project, "STK-3", "todo")
	w.exec("the age of the issue with no record", `update issues set created_at = $1 where key = 'STK-3'`,
		w.now.Add(-30*anHour))
	found, facts = w.list([]string{stuck, "STK-3"}, nil)
	if len(found) != 1 {
		t.Fatalf("an issue with no record answers %v, want the one recorded issue", found)
	}
	total, unknown := facts.total(len(found))
	if total != nil || unknown == nil || unknown.Reason != activity.ReasonNotRecorded {
		t.Fatalf("the count is %v beside %+v, want it unknown for a record that is missing", total, unknown)
	}
	want := "1 issue with no Dispatch record"
	if unknown.Detail != want {
		t.Errorf("the reason reads %q, want %q", unknown.Detail, want)
	}
}

// TestALineThatWaitsOnAPrerequisiteNamesThePrerequisitesHolderElseItsAssignee holds the first
// wait of the order and the actor it names: the session that holds the prerequisite's claim,
// and its assignee once that claim is released.
func TestALineThatWaitsOnAPrerequisiteNamesThePrerequisitesHolderElseItsAssignee(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	opened := w.now.Add(-40 * anHour)
	waiting := w.open("STK-1", "todo", opened, map[string]any{"blocked_by": []string{"STK-2"}})
	blocker := w.open("STK-2", "todo", opened, map[string]any{"assignee": "owner@example.test"})
	w.blocks(waiting, blocker, opened)
	w.claimed(blocker, "todo", "session", "holder-two", w.now.Add(-35*anHour))
	line := w.lineOf([]string{waiting, blocker}, waiting)
	if line == nil || line.WaitsOn.Kind != activity.WaitBlocker || line.WaitsOn.Label != "Blocked by STK-2" {
		t.Fatalf("the line waits on %+v, want the prerequisite STK-2", line)
	}
	if issueText(line.BlockedBy) != blocker {
		t.Errorf("the line is blocked by %q, want %s", issueText(line.BlockedBy), blocker)
	}
	if issueText(line.WaitsOn.Issue) != blocker || line.WaitsOn.Since == nil || !line.WaitsOn.Since.Equal(opened) {
		t.Errorf("the wait names %q since %s, want %s since %s",
			issueText(line.WaitsOn.Issue), issueWhen(line.WaitsOn.Since), blocker, issueWhen(&opened))
	}
	if line.NextActor.Kind != activity.ActorSession || issueText(line.NextActor.Session) != "holder-two" ||
		issueText(line.NextActor.Basis) != "Holds the claim on STK-2." {
		t.Fatalf("the next actor is %+v, want the session that holds STK-2", line.NextActor)
	}
	w.released(blocker, "todo", "session", "holder-two", w.now.Add(-34*anHour))
	actor := w.lineOf([]string{waiting, blocker}, waiting).NextActor
	if actor.Kind != activity.ActorPerson || issueText(actor.Login) != "owner@example.test" ||
		issueText(actor.Basis) != "Assignee of STK-2. No recorded claim names a holder." {
		t.Errorf("after the release the next actor is %+v, want the assignee of STK-2", actor)
	}
}

// TestAPrerequisiteWaitStartsWhenTheIssueItsPrerequisiteAndTheLinkAreAllOpen times the wait at
// the latest of the three records, so a prerequisite that closed and opened again after the link
// starts the wait at its reopening.
func TestAPrerequisiteWaitStartsWhenTheIssueItsPrerequisiteAndTheLinkAreAllOpen(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	waiting := w.open("STK-1", "todo", w.now.Add(-40*anHour), map[string]any{"blocked_by": []string{"STK-2"}})
	blocker := w.open("STK-2", "todo", w.now.Add(-38*anHour), nil)
	linked := w.now.Add(-36 * anHour)
	w.blocks(waiting, blocker, linked)
	keys := []string{waiting, blocker}
	if since := w.lineOf(keys, waiting).WaitsOn.Since; since == nil || !since.Equal(linked) {
		t.Fatalf("the wait starts at %s, want the link at %s", issueWhen(since), issueWhen(&linked))
	}
	w.closed(blocker, w.now.Add(-30*anHour))
	reopened := w.now.Add(-20 * anHour)
	w.exec("the reopening of the prerequisite", `update issues set status = 'todo', closed_at = null where key = $1`, blocker)
	w.moved(blocker, "todo", reopened, nil)
	if since := w.lineOf(keys, waiting).WaitsOn.Since; since == nil || !since.Equal(reopened) {
		t.Errorf("after the reopening the wait starts at %s, want %s", issueWhen(since), issueWhen(&reopened))
	}
}

// TestAPrerequisiteThatIsDoneIsNoWait is the control of the prerequisite rule: a blocker whose
// status is done holds nothing, so the line falls through to the wait the other records give.
func TestAPrerequisiteThatIsDoneIsNoWait(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	opened := w.now.Add(-40 * anHour)
	waiting := w.open("STK-1", "todo", opened, map[string]any{"blocked_by": []string{"STK-2"}})
	blocker := w.open("STK-2", "todo", opened, nil)
	w.blocks(waiting, blocker, opened)
	if kind := w.lineOf([]string{waiting, blocker}, waiting).WaitsOn.Kind; kind != activity.WaitBlocker {
		t.Fatalf("an open prerequisite gives the wait %q, want a blocker", kind)
	}
	w.closed(blocker, w.now.Add(-30*anHour))
	if kind := w.lineOf([]string{waiting, blocker}, waiting).WaitsOn.Kind; kind != activity.WaitNone {
		t.Errorf("a prerequisite that is done gives the wait %q, want none", kind)
	}
}

// TestAPrerequisiteInAProjectTheViewerDoesNotReadIsNotNamed keeps the access rule inside the
// read: a blocker of another project reaches no reader who does not see that project, as the
// issue read's own unmet blockers do not.
func TestAPrerequisiteInAProjectTheViewerDoesNotReadIsNotNamed(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	other := w.seeded.project("OTH")
	w.exec("the age of the other project", `update projects set created_at = $2 where key = $1`,
		other, w.now.Add(-90*24*anHour))
	opened := w.now.Add(-40 * anHour)
	waiting := w.open("STK-1", "todo", opened, map[string]any{"blocked_by": []string{"OTH-1"}})
	w.issue(other, "OTH-1", "todo")
	w.exec("the creation time of OTH-1", `update issues set created_at = $1 where key = 'OTH-1'`, opened)
	w.event("OTH-1", "issue.created", "user", "seed@example.test",
		w.body("OTH-1", "todo", nil), opened)
	w.blocks(waiting, "OTH-1", opened)
	reads := w.viewer
	reads.Sees = []string{w.project, other}
	w.viewer = reads
	if kind := w.lineOf([]string{waiting}, waiting).WaitsOn.Kind; kind != activity.WaitBlocker {
		t.Fatalf("a reader of both projects gets the wait %q, want the blocker: the control of this rule", kind)
	}
	blind := w.viewer
	blind.Sees = []string{w.project}
	w.viewer = blind
	wait := w.lineOf([]string{waiting}, waiting).WaitsOn
	if wait.Kind != activity.WaitNone || wait.Issue != nil {
		t.Errorf("a reader of one project gets %+v, want no wait and no prerequisite named", wait)
	}
}

// TestAnOpenAskWaitsOnThePersonDispatchRoutesItTo holds the ask wait and Dispatch's own rule for
// whom a question reaches: its recipient, else the issue's assignee, else the project's default
// assignee, which the prototype's records could not name.
func TestAnOpenAskWaitsOnThePersonDispatchRoutesItTo(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	opened := w.now.Add(-30 * anHour)
	asked := w.now.Add(-5 * anHour)
	named := w.open("STK-1", "todo", opened, map[string]any{"assignee": "owner@example.test"})
	assigned := w.open("STK-2", "todo", opened, map[string]any{"assignee": "owner@example.test"})
	bare := w.open("STK-3", "todo", opened, nil)
	w.asked(named, "11111111-1111-4111-8111-111111111111", "asked@example.test", asked, "human")
	w.asked(assigned, "22222222-2222-4222-8222-222222222222", "", asked, "human")
	w.asked(bare, "33333333-3333-4333-8333-333333333333", "", asked, "human")
	found, _ := w.list([]string{named, assigned, bare}, nil)
	line := issueLineOf(found, named)
	if line == nil || line.WaitsOn.Kind != activity.WaitAsk || line.WaitsOn.Label != "Answer to: Which way?" {
		t.Fatalf("the line of %s waits on %+v, want an open ask", named, line)
	}
	if line.WaitsOn.Since == nil || !line.WaitsOn.Since.Equal(asked) ||
		issueText(line.WaitsOn.SinceBasis) != "When the ask opened." {
		t.Errorf("the ask wait starts at %s by %q, want %s when the ask opened",
			issueWhen(line.WaitsOn.Since), issueText(line.WaitsOn.SinceBasis), issueWhen(&asked))
	}
	if issueText(line.WaitsOn.Ask) != "11111111-1111-4111-8111-111111111111" || issueText(line.WaitsOn.Issue) != named {
		t.Errorf("the wait links to ask %q of issue %q, want the ask of %s", issueText(line.WaitsOn.Ask), issueText(line.WaitsOn.Issue), named)
	}
	if !line.LastMovedAt.Equal(asked) || line.LastMovedBy != "Ask opened in Dispatch" {
		t.Errorf("the line moved at %s by %q, want the ask at %s", issueWhen(&line.LastMovedAt), line.LastMovedBy, issueWhen(&asked))
	}
	for _, c := range []struct {
		key, login, basis string
	}{
		{named, "asked@example.test", "The ask names this person as its recipient."},
		{assigned, "owner@example.test", "Assignee of STK-2. The ask names no recipient, so it waits on the issue's assignee."},
		{bare, "nobody@example.test", "The default assignee of project STK. The ask names no recipient and STK-3 has no assignee."},
	} {
		actor := issueLineOf(found, c.key).NextActor
		if actor.Kind != activity.ActorPerson || issueText(actor.Login) != c.login || issueText(actor.Basis) != c.basis {
			t.Errorf("%s: the next actor is %+v, want %s because %q", c.key, actor, c.login, c.basis)
		}
	}
}

// TestAHandBackOrAHandOnStartsThePersonsWaitAgain times the ask wait at the newest of the open,
// the hand-back and the hand-on, and names the recipient the newest record gives.
func TestAHandBackOrAHandOnStartsThePersonsWaitAgain(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	opened := w.now.Add(-30 * anHour)
	asked, handed := w.now.Add(-10*anHour), w.now.Add(-4*anHour)
	back := w.open("STK-1", "todo", opened, map[string]any{"assignee": "owner@example.test"})
	on := w.open("STK-2", "todo", opened, map[string]any{"assignee": "owner@example.test"})
	backID, onID := "11111111-1111-4111-8111-111111111111", "22222222-2222-4222-8222-222222222222"
	w.asked(back, backID, "asked@example.test", asked, "human")
	w.askEvent(back, "ask.handed_back", backID,
		map[string]any{"id": backID, "issue_key": back, "state": "open", "asked_of": "asked@example.test"}, handed)
	w.asked(on, onID, "asked@example.test", asked, "human")
	w.exec("the hand-on of the ask", `update asks set asked_of = 'other@example.test' where id = $1::uuid`, onID)
	w.askEvent(on, "ask.asked_of", onID,
		map[string]any{"id": onID, "issue_key": on, "state": "open", "asked_of": "other@example.test"}, handed)
	found, _ := w.list([]string{back, on}, nil)
	for _, c := range []struct {
		key, basis, login string
	}{
		{back, "When the ask was handed back to the person asked.", "asked@example.test"},
		{on, "When the ask was handed to its current recipient.", "other@example.test"},
	} {
		line := issueLineOf(found, c.key)
		if line == nil || line.WaitsOn.Since == nil || !line.WaitsOn.Since.Equal(handed) ||
			issueText(line.WaitsOn.SinceBasis) != c.basis {
			t.Errorf("%s: the wait starts at %s by %q, want %s by %q",
				c.key, issueWhen(line.WaitsOn.Since), issueText(line.WaitsOn.SinceBasis), issueWhen(&handed), c.basis)
			continue
		}
		if issueText(line.NextActor.Login) != c.login {
			t.Errorf("%s: the next actor is %s, want %s", c.key, issueText(line.NextActor.Login), c.login)
		}
	}
}

// TestAnAnsweredAskIsNoWait is the control of the open-ask rule: an ask Dispatch records as
// answered holds nobody, so the line falls through to the wait the other records give.
func TestAnAnsweredAskIsNoWait(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	opened := w.now.Add(-30 * anHour)
	key := w.open("STK-1", "todo", opened, map[string]any{"assignee": "owner@example.test"})
	id := "11111111-1111-4111-8111-111111111111"
	w.asked(key, id, "asked@example.test", w.now.Add(-10*anHour), "human")
	if kind := w.lineOf([]string{key}, key).WaitsOn.Kind; kind != activity.WaitAsk {
		t.Fatalf("an open ask gives the wait %q, want an ask: the control of this rule", kind)
	}
	w.answered(key, id, w.now.Add(-6*anHour))
	line := w.lineOf([]string{key}, key)
	if line.WaitsOn.Kind != activity.WaitNone {
		t.Errorf("an answered ask gives the wait %q, want none", line.WaitsOn.Kind)
	}
	if line.LastMovedBy != "Ask answered in Dispatch" {
		t.Errorf("the line moved by %q, want the answer, which is a step on the issue", line.LastMovedBy)
	}
}

// TestDispatchsTurnDecidesWhoActsNextOnAnOpenAsk is where Dispatch knows more than the prototype:
// it keeps whose turn an open ask is, so a question whose turn has passed back to the agent names
// the issue's side, and not the person who was asked.
func TestDispatchsTurnDecidesWhoActsNextOnAnOpenAsk(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	opened := w.now.Add(-30 * anHour)
	key := w.open("STK-1", "todo", opened, map[string]any{"assignee": "owner@example.test"})
	w.claimed(key, "todo", "session", "worker-one", w.now.Add(-20*anHour))
	id := "11111111-1111-4111-8111-111111111111"
	w.asked(key, id, "asked@example.test", w.now.Add(-10*anHour), "agent")
	actor := w.lineOf([]string{key}, key).NextActor
	if actor.Kind != activity.ActorSession || issueText(actor.Session) != "worker-one" {
		t.Fatalf("with the turn on the agent the next actor is %+v, want the session that holds the claim", actor)
	}
	const turn = "Dispatch records the turn of the open ask as the agent's, so the issue's side acts next."
	if issueText(actor.Basis) != turn+" Holds the claim on STK-1." {
		t.Errorf("the basis reads %q, want it to say the turn is the agent's", issueText(actor.Basis))
	}
	w.exec("the turn of the ask", `update asks set turn = null where id = $1::uuid`, id)
	if actor := w.lineOf([]string{key}, key).NextActor; issueText(actor.Login) != "asked@example.test" {
		t.Errorf("with the turn on the person the next actor is %+v, want the person asked", actor)
	}
}

// TestAnIssueInReviewWaitsOnReviewAndNamesNoReviewer times the review wait at the status change
// into needs_review, and names nobody: Dispatch records no requested reviewer.
func TestAnIssueInReviewWaitsOnReviewAndNamesNoReviewer(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	key := w.open("STK-1", "todo", w.now.Add(-30*anHour), map[string]any{"assignee": "owner@example.test"})
	entered := w.now.Add(-6 * anHour)
	w.exec("the status of "+key, `update issues set status = 'needs_review' where key = $1`, key)
	w.moved(key, "needs_review", entered, nil)
	line := w.lineOf([]string{key}, key)
	if line.WaitsOn.Kind != activity.WaitReview || line.WaitsOn.Label != "Needs review" {
		t.Fatalf("the line waits on %+v, want review", line.WaitsOn)
	}
	if line.WaitsOn.Since == nil || !line.WaitsOn.Since.Equal(entered) ||
		issueText(line.WaitsOn.SinceBasis) != "When the issue entered review." {
		t.Errorf("the review wait starts at %s by %q, want %s when the issue entered review",
			issueWhen(line.WaitsOn.Since), issueText(line.WaitsOn.SinceBasis), issueWhen(&entered))
	}
	if !line.LastMovedAt.Equal(entered) || line.LastMovedBy != "Status change in Dispatch" {
		t.Errorf("the line moved at %s by %q, want the status change at %s",
			issueWhen(&line.LastMovedAt), line.LastMovedBy, issueWhen(&entered))
	}
	if line.NextActor.Kind != activity.ActorNone ||
		issueText(line.NextActor.Reason) != "Dispatch records no requested reviewer of an issue in review." {
		t.Errorf("the next actor is %+v, want nobody with the reason", line.NextActor)
	}
}

// TestAnIssueWhoseClaimHolderIsASessionWaitsOnThatSession times the wait at the session's newest
// Dispatch record in any project the viewer reads, never one the viewer does not read; says the
// agent stopped when that record is older than two hours and that it works elsewhere when it is
// newer; and with no record of the session at all, times the wait at the issue's last movement.
func TestAnIssueWhoseClaimHolderIsASessionWaitsOnThatSession(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	other, unread := w.seeded.project("OTH"), w.seeded.project("OUT")
	w.exec("the age of the projects", `update projects set created_at = $1 where key in ('OTH', 'OUT')`,
		w.now.Add(-90*24*anHour))
	w.viewer.Sees = []string{w.project, other}
	opened := w.now.Add(-30 * anHour)
	key := w.open("STK-1", "todo", opened, map[string]any{"assignee": "owner@example.test"})
	w.claimed(key, "todo", "session", "stopped-agent", w.now.Add(-9*anHour))
	w.event(key, "comment.created", "session", "stopped-agent", `{"id":"c-1"}`, w.now.Add(-5*anHour))
	w.issue(other, "OTH-1", "todo")
	w.event("OTH-1", "issue.created", "user", "seed@example.test", w.body("OTH-1", "todo", nil), opened)
	wrote := w.now.Add(-4 * anHour)
	w.event("OTH-1", "comment.created", "session", "stopped-agent", `{"id":"c-2"}`, wrote)
	w.issue(unread, "OUT-1", "todo")
	w.event("OUT-1", "issue.created", "user", "seed@example.test", w.body("OUT-1", "todo", nil), opened)
	w.event("OUT-1", "comment.created", "session", "stopped-agent", `{"id":"c-3"}`, w.now.Add(-3*anHour))
	found, facts := w.list([]string{key}, nil)
	line := issueLineOf(found, key)
	if line == nil || line.WaitsOn.Kind != activity.WaitAgent || line.WaitsOn.Label != "Agent stopped" {
		t.Fatalf("the line waits on %+v, want the session that holds the claim", line)
	}
	if line.WaitsOn.Since == nil || !line.WaitsOn.Since.Equal(wrote) ||
		issueText(line.WaitsOn.SinceBasis) != "The session's newest Dispatch record." || line.WaitsOn.Reason != nil {
		t.Errorf("the wait starts at %s by %q (reason %q), want the session's record in OTH at %s",
			issueWhen(line.WaitsOn.Since), issueText(line.WaitsOn.SinceBasis), issueText(line.WaitsOn.Reason), issueWhen(&wrote))
	}
	if issueText(line.WaitsOn.Session) != "stopped-agent" {
		t.Errorf("the wait names the session %q, want stopped-agent", issueText(line.WaitsOn.Session))
	}
	want := "A transcript step of session stopped-agent, which holds the claim, may be missing. " + transcriptUnread
	if issueText(line.LastMovedReason) != want {
		t.Errorf("the line's reason reads %q, want %q", issueText(line.LastMovedReason), want)
	}
	if notes := facts.notes(); len(notes) != 1 || notes[0] != transcriptNote {
		t.Errorf("the page notes %v, want the one note about agent steps", notes)
	}
	if line.NextActor.Kind != activity.ActorSession || issueText(line.NextActor.Session) != "stopped-agent" {
		t.Errorf("the next actor is %+v, want the session that holds the claim", line.NextActor)
	}
	w.event("OTH-1", "comment.created", "session", "stopped-agent", `{"id":"c-4"}`, w.now.Add(-time.Hour))
	if label := w.lineOf([]string{key}, key).WaitsOn.Label; label != "Agent working elsewhere" {
		t.Errorf("with a record one hour old the wait reads %q, want the agent working elsewhere", label)
	}
	silent := w.open("STK-2", "todo", opened, nil)
	w.event(silent, "issue.claimed", "user", "lead@example.test", w.body(silent, "todo", map[string]any{
		"claim": map[string]any{"actor": map[string]any{"kind": "session", "id": "silent-agent"},
			"at": w.now.Add(-20 * anHour).Format(time.RFC3339Nano)}}), w.now.Add(-20*anHour))
	quiet := w.lineOf([]string{silent}, silent)
	moved := w.now.Add(-20 * anHour)
	if quiet.WaitsOn.Label != "Agent stopped" || quiet.WaitsOn.Since == nil || !quiet.WaitsOn.Since.Equal(moved) ||
		issueText(quiet.WaitsOn.Reason) != "no sign of life saved for the session" {
		t.Errorf("a session with no record waits on %+v, want the agent stopped since the issue's last movement at %s",
			quiet.WaitsOn, issueWhen(&moved))
	}
}

// TestAClaimHolderTheViewerMayNotSeeIsNamedByNoLine holds Dispatch's session rule inside the
// list: a session that works in a private project the reader does not see is named nowhere, and
// the line still says that the issue waits on an agent.
func TestAClaimHolderTheViewerMayNotSeeIsNamedByNoLine(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	w.exec("the private project", `insert into projects (key, name, default_assignee, visibility)
		values ('PRV', 'Private', 'nobody@example.test', 'private') on conflict (key) do nothing`)
	key := w.open("STK-1", "todo", w.now.Add(-30*anHour), nil)
	w.claimed(key, "todo", "session", "hidden-agent", w.now.Add(-9*anHour))
	if actor := w.lineOf([]string{key}, key).NextActor; actor.Kind != activity.ActorSession {
		t.Fatalf("a session no project places is %+v, want it named: the control of this rule", actor)
	}
	w.session("hidden-agent", "PRV")
	line := w.lineOf([]string{key}, key)
	if line.WaitsOn.Kind != activity.WaitAgent || line.WaitsOn.Session != nil || line.WaitsOn.Label != "Agent stopped" {
		t.Errorf("the wait is %+v, want an agent wait that names no session", line.WaitsOn)
	}
	if line.NextActor.Kind != activity.ActorNone || line.NextActor.Session != nil {
		t.Errorf("the next actor is %+v, want nobody named", line.NextActor)
	}
}

// TestAnIssueWhoseClaimWasReleasedWaitsForAClaim times that wait at the release and names the
// issue's assignee.
func TestAnIssueWhoseClaimWasReleasedWaitsForAClaim(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	key := w.open("STK-1", "todo", w.now.Add(-30*anHour), map[string]any{"assignee": "owner@example.test"})
	released := w.now.Add(-7 * anHour)
	w.claimed(key, "todo", "session", "gone-agent", released.Add(-anHour))
	w.released(key, "todo", "session", "gone-agent", released)
	line := w.lineOf([]string{key}, key)
	if line.WaitsOn.Kind != activity.WaitUnclaimed || line.WaitsOn.Label != "Not claimed" {
		t.Fatalf("the line waits on %+v, want an unclaimed issue", line.WaitsOn)
	}
	if line.WaitsOn.Since == nil || !line.WaitsOn.Since.Equal(released) ||
		issueText(line.WaitsOn.SinceBasis) != "When the last claim was released." {
		t.Errorf("the wait starts at %s by %q, want the release at %s",
			issueWhen(line.WaitsOn.Since), issueText(line.WaitsOn.SinceBasis), issueWhen(&released))
	}
	if !line.LastMovedAt.Equal(released) || line.LastMovedBy != "Claim released in Dispatch" {
		t.Errorf("the line moved at %s by %q, want the release", issueWhen(&line.LastMovedAt), line.LastMovedBy)
	}
	if issueText(line.NextActor.Login) != "owner@example.test" ||
		issueText(line.NextActor.Basis) != "Assignee of STK-1. No recorded claim names a holder." {
		t.Errorf("the next actor is %+v, want the assignee", line.NextActor)
	}
}

// TestAnIssueWithNoRecordedWaitNamesItsHolderElseItsAssigneeElseTheReason is the last wait of the
// order: the records establish none, and the actor falls from the claim holder to the assignee to
// the reason that there is neither.
func TestAnIssueWithNoRecordedWaitNamesItsHolderElseItsAssigneeElseTheReason(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	opened := w.now.Add(-30 * anHour)
	held := w.open("STK-1", "todo", opened, map[string]any{"assignee": "owner@example.test"})
	assigned := w.open("STK-2", "todo", opened, map[string]any{"assignee": "owner@example.test"})
	bare := w.open("STK-3", "todo", opened, nil)
	w.claimed(held, "todo", "user", "person@example.test", w.now.Add(-25*anHour))
	found, _ := w.list([]string{held, assigned, bare}, nil)
	for _, c := range []struct {
		key, kind, label, basis, reason string
	}{
		{held, activity.ActorPerson, "person@example.test", "Holds the claim on STK-1.", ""},
		{assigned, activity.ActorPerson, "owner@example.test", "Assignee of STK-2. No recorded claim names a holder.", ""},
		{bare, activity.ActorNone, "", "", "STK-3 has no recorded claim and no assignee."},
	} {
		line := issueLineOf(found, c.key)
		if line == nil || line.WaitsOn.Kind != activity.WaitNone ||
			issueText(line.WaitsOn.Reason) != "The issue records do not establish a current wait." {
			t.Errorf("%s: the wait is %+v, want no wait with its reason", c.key, line)
			continue
		}
		if line.WaitsOn.Label != "No known wait" || line.BlockedBy != nil {
			t.Errorf("%s: the wait reads %q blocked by %q, want \"No known wait\" and no blocker",
				c.key, line.WaitsOn.Label, issueText(line.BlockedBy))
		}
		if line.WaitsOn.Since != nil || line.WaitsOn.SinceUnknown == nil {
			t.Errorf("%s: the wait starts at %s, want no start beside the reason", c.key, issueWhen(line.WaitsOn.Since))
		}
		actor := line.NextActor
		if actor.Kind != c.kind || issueText(actor.Label) != issueOrNull(c.label) ||
			issueText(actor.Basis) != issueOrNull(c.basis) || issueText(actor.Reason) != issueOrNull(c.reason) {
			t.Errorf("%s: the next actor is %+v, want %s %q", c.key, actor, c.kind, c.label+c.reason)
		}
	}
}

func issueOrNull(value string) string {
	if value == "" {
		return "<null>"
	}
	return value
}

// TestAnIssueLineMovesWhenAPullRequestCreditedToItMoves takes the pull request half's move as the
// issue's own: a credited record inside the two hours takes the line away, and one outside them
// names that record and carries the reason the pull half gives with it.
func TestAnIssueLineMovesWhenAPullRequestCreditedToItMoves(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	created := w.now.Add(-30 * anHour)
	key := w.open("STK-1", "todo", created, nil)
	reviewed := w.now.Add(-3 * anHour)
	behind := "The saved records of example/one#12 are behind GitHub, so a newer step may be missing."
	moves := map[string]Move{key: {At: reviewed, By: "Review on example/one#12", Reason: &behind}}
	found, _ := w.list([]string{key}, moves)
	line := issueLineOf(found, key)
	if line == nil || !line.LastMovedAt.Equal(reviewed) || line.LastMovedBy != "Review on example/one#12" {
		t.Fatalf("the line moved at %+v, want the credited review at %s", line, issueWhen(&reviewed))
	}
	if issueText(line.LastMovedReason) != behind {
		t.Errorf("the line's reason reads %q, want the pull request half's %q", issueText(line.LastMovedReason), behind)
	}
	inside := map[string]Move{key: {At: w.now.Add(-time.Minute), By: "Check on example/one#12"}}
	if found, _ := w.list([]string{key}, inside); issueLineOf(found, key) != nil {
		t.Errorf("a credited record one minute before the cut leaves the line %+v, want none", issueLineOf(found, key))
	}
	if found, _ := w.list([]string{key}, nil); issueLineOf(found, key) == nil {
		t.Errorf("with no credited record the issue left the list, and its own creation is at %s", issueWhen(&created))
	}
}

// TestTheWaitOfALineIsTheFirstOfTheOrder holds the order of the kinds: a prerequisite stands
// before an open ask, an ask before review, review before the claim, and the claim before an
// issue with no wait recorded.
func TestTheWaitOfALineIsTheFirstOfTheOrder(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	opened := w.now.Add(-40 * anHour)
	key := w.open("STK-1", "needs_review", opened, map[string]any{"blocked_by": []string{"STK-2"}})
	blocker := w.open("STK-2", "todo", opened, nil)
	w.blocks(key, blocker, opened)
	w.exec("the status of "+key, `update issues set status = 'needs_review' where key = $1`, key)
	w.claimed(key, "needs_review", "session", "worker-one", w.now.Add(-30*anHour))
	id := "11111111-1111-4111-8111-111111111111"
	w.asked(key, id, "asked@example.test", w.now.Add(-20*anHour), "human")
	keys := []string{key, blocker}
	if kind := w.lineOf(keys, key).WaitsOn.Kind; kind != activity.WaitBlocker {
		t.Fatalf("with every record the wait is %q, want the prerequisite first", kind)
	}
	w.closed(blocker, w.now.Add(-35*anHour))
	if line := w.lineOf(keys, key); line.WaitsOn.Kind != activity.WaitAsk || line.BlockedBy != nil {
		t.Fatalf("with the prerequisite done the wait is %q blocked by %q, want the open ask and no blocker",
			line.WaitsOn.Kind, issueText(line.BlockedBy))
	}
	w.answered(key, id, w.now.Add(-15*anHour))
	if kind := w.lineOf(keys, key).WaitsOn.Kind; kind != activity.WaitReview {
		t.Fatalf("with the ask answered the wait is %q, want review", kind)
	}
	w.exec("the status of "+key, `update issues set status = 'in_progress' where key = $1`, key)
	w.moved(key, "in_progress", w.now.Add(-14*anHour), map[string]any{
		"claim": map[string]any{"actor": map[string]any{"kind": "session", "id": "worker-one"},
			"at": w.now.Add(-30 * anHour).Format(time.RFC3339Nano)}})
	if kind := w.lineOf(keys, key).WaitsOn.Kind; kind != activity.WaitAgent {
		t.Errorf("out of review the wait is %q, want the session that holds the claim", kind)
	}
}

// TestTheLabelOfAnAskWaitIsItsQuestionCutToSixtyCharacters keeps the label a short link: the
// ask's own question after "Answer to: ", cut with an ellipsis past sixty characters.
func TestTheLabelOfAnAskWaitIsItsQuestionCutToSixtyCharacters(t *testing.T) {
	t.Parallel()
	w := newIssueWorld(t)
	opened := w.now.Add(-30 * anHour)
	short := w.open("STK-1", "todo", opened, nil)
	long := w.open("STK-2", "todo", opened, nil)
	w.asked(short, "11111111-1111-4111-8111-111111111111", "asked@example.test", w.now.Add(-5*anHour), "human")
	question := "Should the failed runs of the nightly suite be kept for thirty days or for ninety days?"
	w.askedWith(long, "22222222-2222-4222-8222-222222222222", "asked@example.test", w.now.Add(-5*anHour), "human", question)
	found, _ := w.list([]string{short, long}, nil)
	if label := issueLineOf(found, short).WaitsOn.Label; label != "Answer to: Which way?" {
		t.Errorf("the short question reads %q, want it whole", label)
	}
	want := "Answer to: " + string([]rune(question)[:59]) + "…"
	if label := issueLineOf(found, long).WaitsOn.Label; label != want {
		t.Errorf("the long question reads %q, want %q", label, want)
	}
}
