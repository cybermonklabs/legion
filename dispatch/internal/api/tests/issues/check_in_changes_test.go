//go:build testhooks

package issues_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/model"
	"github.com/cybermonklabs/legion/dispatch/internal/outbox"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/internal/testkit/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

var checkInStart = time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)

type checkInView struct {
	ID            string            `json:"id"`
	IssueKey      string            `json:"issue_key"`
	ThreadID      string            `json:"thread_id"`
	Owner         string            `json:"owner"`
	SessionID     string            `json:"session_id"`
	SessionTitle  string            `json:"session_title"`
	State         string            `json:"state"`
	IntervalHours int               `json:"interval_hours"`
	Prompt        string            `json:"prompt"`
	NextDueAt     *time.Time        `json:"next_due_at"`
	Now           time.Time         `json:"now"`
	Mark          model.CheckInMark `json:"mark"`
}

type checkInReminderLine struct {
	ID           string `json:"id"`
	ThreadID     string `json:"thread_id"`
	SessionID    string `json:"session_id"`
	SessionTitle string `json:"session_title"`
	Text         string `json:"text"`
}

type issueCheckIn struct {
	Key     string       `json:"key"`
	CheckIn *checkInView `json:"check_in"`
}

type issueCheckInReminders struct {
	Reminders []checkInReminderLine `json:"check_in_reminders"`
}

type checkInFixture struct {
	*testserver.AnswersFixture
	clock *clocktest.Fake
}

func newCheckInFixture(t *testing.T) checkInFixture {
	t.Helper()
	return newCheckInFixtureOn(t, checkInStart, nil)
}

func newCheckInFixtureOn(t *testing.T, start time.Time, publisher outbox.Publisher, intercepts ...func(http.ResponseWriter, *http.Request) bool) checkInFixture {
	t.Helper()
	return newCheckInFixtureServing(t, start, testserver.TestServerOptions{OutboxPublisher: publisher}, intercepts...)
}

func newCheckInFixtureServing(t *testing.T, start time.Time, serving testserver.TestServerOptions, intercepts ...func(http.ResponseWriter, *http.Request) bool) checkInFixture {
	t.Helper()
	at := clocktest.New(start)
	serving.Clock = at
	f := checkInFixture{testserver.NewAnswersFixtureServing(t, serving, intercepts...), at}
	for _, session := range []string{apitest.AnswersSession, apitest.AnswersOther} {
		f.Credit(t, apitest.AnswersActor(session))
	}
	return f
}

func checkInTarget(issue string) string { return "/api/v2/issues/" + issue }

func checkInReadTarget(issue string) string { return checkInTarget(issue) + "?include=check_in" }

func checkInRemindersTarget(issue string) string { return checkInTarget(issue) + "/check-in/reminders" }

func checkInRemindersReadTarget(issue string) string {
	return checkInTarget(issue) + "?include=check_in_reminders"
}

func checkInBody(checkIn map[string]any) map[string]any { return map[string]any{"check_in": checkIn} }

func (f checkInFixture) setCheckIn(t *testing.T, issue string, checkIn map[string]any, as string) *httptest.ResponseRecorder {
	t.Helper()
	return f.send(t, http.MethodPatch, checkInTarget(issue), checkInBody(checkIn), as)
}

func checkInOf(t *testing.T, response *httptest.ResponseRecorder) checkInView {
	t.Helper()
	read := apitest.DecodeBody[issueCheckIn](t, response)
	if read.CheckIn == nil {
		t.Fatalf("the answer holds no check-in: %s", response.Body)
	}
	read.CheckIn.IssueKey = read.Key
	return *read.CheckIn
}

func (f checkInFixture) readIssue(t *testing.T, issue, as string) issueCheckIn {
	t.Helper()
	response := f.send(t, http.MethodGet, checkInReadTarget(issue), nil, as)
	requireStatus(t, "read the issue's check-in", response, http.StatusOK, "")
	read := apitest.DecodeBody[issueCheckIn](t, response)
	if read.CheckIn != nil {
		read.CheckIn.IssueKey = read.Key
	}
	return read
}

func (f checkInFixture) readReminders(t *testing.T, issue, as string) []checkInReminderLine {
	t.Helper()
	response := f.send(t, http.MethodGet, checkInRemindersReadTarget(issue), nil, as)
	requireStatus(t, "read the issue's reminders", response, http.StatusOK, "")
	return apitest.DecodeBody[issueCheckInReminders](t, response).Reminders
}

func (f checkInFixture) issueOf(t *testing.T, comment string) string {
	t.Helper()
	var issue string
	if err := f.Database.Pool.QueryRow(t.Context(), `select issue_key from comments where id = $1::uuid`, comment).Scan(&issue); err != nil {
		t.Fatalf("read the issue of comment %s: %v", comment, err)
	}
	return issue
}

func (f checkInFixture) send(t *testing.T, method, target string, body map[string]any, as string) *httptest.ResponseRecorder {
	t.Helper()
	if body == nil && method != http.MethodGet {
		body = map[string]any{}
	}
	if strings.HasPrefix(as, "session-") {
		body["actor"] = apitest.AnswersActor(as)
		return apitest.SessionRequest(t, f.Handler, method, target, body)
	}
	if body == nil {
		return apitest.DispatchRequest(t, f.Handler, method, target, nil, as)
	}
	return apitest.DispatchRequest(t, f.Handler, method, target, body, as)
}

func (f checkInFixture) thread(t *testing.T, body string) string {
	t.Helper()
	return f.Comment(t, map[string]any{"body": body}, "alice")
}

func (f checkInFixture) turnOn(t *testing.T, thread, session, as string) checkInView {
	t.Helper()
	response := f.setCheckIn(t, f.issueOf(t, thread), map[string]any{"thread_id": thread, "session_id": session}, as)
	requireStatus(t, "turn on a check-in", response, http.StatusOK, "")
	return checkInOf(t, response)
}

func (f checkInFixture) changes(t *testing.T) []model.CheckInChangedPayload {
	t.Helper()
	rows, err := f.Database.Pool.Query(t.Context(), `select payload from events where type = $1 and issue_key = $2 order by id`, model.CheckInChanged, f.Issue)
	if err != nil {
		t.Fatalf("read the check_in.changed events: %v", err)
	}
	defer rows.Close()
	var changes []model.CheckInChangedPayload
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			t.Fatalf("scan a check_in.changed event: %v", err)
		}
		var payload model.CheckInChangedPayload
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode a check_in.changed event %s: %v", raw, err)
		}
		changes = append(changes, payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the check_in.changed events: %v", err)
	}
	return changes
}

func requireStatus(t *testing.T, step string, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("%s: status=%d body=%s, want %d", step, response.Code, response.Body.String(), status)
	}
	if code != "" {
		if got := apitest.RefusalCode(response.Body.Bytes()); got != code {
			t.Fatalf("%s: code=%q body=%s, want %s", step, got, response.Body.String(), code)
		}
	}
}

const approvedDefaultPrompt = "What merged or reached production since the last check-in? Give links. How did the critical path move? " +
	"What stands in the way of the next step, and what do you do about it? What do you need, and from whom?"

func TestAPersonTurnsOnACheckInAndJoinsTheThreadRead(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here on the hour.")
	reply := f.reply(t, thread, "A reply in the thread.", "alice")

	turned := f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"thread_id": reply, "session_id": apitest.AnswersSession}), "bob")
	requireStatus(t, "turn on a check-in by a reply of the thread", turned, http.StatusOK, "")
	view := checkInOf(t, turned)
	if view.ThreadID != thread || view.IssueKey != f.Issue || view.Owner != "bob" || view.SessionID != apitest.AnswersSession ||
		view.State != model.CheckInStateActive {
		t.Fatalf("the new check-in reads %+v, want the thread's first comment %s", view, thread)
	}
	if view.Prompt != approvedDefaultPrompt || view.IntervalHours != 2 {
		t.Fatalf("the new check-in has the prompt %q every %d hours, want the approved default prompt every 2 hours", view.Prompt, view.IntervalHours)
	}
	if !view.Now.Equal(checkInStart) || view.NextDueAt == nil || !view.NextDueAt.Equal(checkInStart.Add(2*time.Hour)) {
		t.Fatalf("the new check-in reads now %s and next due %v, want %s and two hours later", view.Now, view.NextDueAt, checkInStart)
	}
	changes := f.changes(t)
	if len(changes) != 1 || changes[0].Change != model.CheckInChangeCreated || changes[0].CheckInID != view.ID ||
		changes[0].SessionID != apitest.AnswersSession || changes[0].ThreadID != thread || changes[0].State != model.CheckInStateActive {
		t.Fatalf("the create wrote the check_in.changed events %+v, want one with change created", changes)
	}
	var unread bool
	if err := f.Database.Pool.QueryRow(t.Context(), `select unread from user_threads where login = 'bob' and thread_id = $1`, thread).Scan(&unread); err != nil {
		t.Fatalf("read bob's place in the thread: %v", err)
	}
	if unread {
		t.Fatal("the owner's thread is unread after the create")
	}
	var prompt string
	var hours int
	if err := f.Database.Pool.QueryRow(t.Context(), `select prompt, interval_hours from check_ins where id = $1::uuid`, view.ID).Scan(&prompt, &hours); err != nil {
		t.Fatalf("read the check-in's row: %v", err)
	}
	if prompt != approvedDefaultPrompt || hours != 2 {
		t.Fatalf("the check-in's row holds %q every %d hours, want the approved default prompt every 2 hours", prompt, hours)
	}
}

func TestAPromptOfUpToTheLimitFitsTheCheckIn(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here on the hour."), apitest.AnswersSession, "bob")
	for _, length := range []int{2500, 4000} {
		prompt := strings.Repeat("é", length)
		changed := f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"prompt": prompt}), "bob")
		requireStatus(t, fmt.Sprintf("a prompt of %d characters", length), changed, http.StatusOK, "")
		if got := checkInOf(t, changed); got.ID != view.ID || got.Prompt != prompt {
			t.Fatalf("after a prompt of %d characters the check-in reads %d characters", length, len([]rune(got.Prompt)))
		}
	}
	requireStatus(t, "a prompt of 4001 characters, one over the limit", f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"prompt": strings.Repeat("é", 4001)}), "bob"), http.StatusBadRequest, "CAP_EXCEEDED")
}

func TestOnlyTheOwnerChangesACheckIn(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here on the hour.")
	other := f.thread(t, "Another thread.")
	f.turnOn(t, thread, apitest.AnswersSession, "bob")
	target := checkInTarget(f.Issue)

	for name, body := range map[string]map[string]any{
		"pause":                   {"state": "paused"},
		"resume":                  {"state": "active"},
		"agent change":            {"session_id": apitest.AnswersOther},
		"agent change and pause":  {"session_id": apitest.AnswersOther, "state": "paused"},
		"prompt and interval":     {"prompt": "Say what you did.", "interval_hours": 4},
		"move":                    {"thread_id": other},
		"turn-on in another one":  {"thread_id": other, "session_id": apitest.AnswersOther},
		"turn-on in the same one": {"thread_id": thread, "session_id": apitest.AnswersOther},
	} {
		requireStatus(t, "carol's "+name, f.send(t, http.MethodPatch, target, checkInBody(body), "carol"), http.StatusForbidden, "CHECK_IN_NOT_OWNER")
	}
	requireStatus(t, "carol's delete", f.send(t, http.MethodPatch, target, checkInBody(nil), "carol"), http.StatusForbidden, "CHECK_IN_NOT_OWNER")
	for name, checkIn := range map[string]map[string]any{"turn-on": {"thread_id": other, "session_id": apitest.AnswersSession}, "removal": nil} {
		response := f.setCheckIn(t, f.Issue, checkIn, apitest.AnswersSession)
		requireStatus(t, "the agent's "+name, response, http.StatusForbidden, "OAUTH_SCOPE_REQUIRED")
	}
	if changes := f.changes(t); len(changes) != 1 {
		t.Fatalf("the refused writes wrote check_in.changed events %+v, want the create's alone", changes)
	}

	paused := f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"state": "paused"}), "bob")
	requireStatus(t, "bob's pause", paused, http.StatusOK, "")
	if view := checkInOf(t, paused); view.State != model.CheckInStatePaused || view.NextDueAt != nil || view.Mark.Kind != "paused" {
		t.Fatalf("the paused check-in reads %+v", view)
	}
	moved := f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"session_id": apitest.AnswersOther}), "bob")
	requireStatus(t, "bob's agent change", moved, http.StatusOK, "")
	changes := f.changes(t)
	if last := changes[len(changes)-1]; last.Change != model.CheckInChangeAgent || last.SessionID != apitest.AnswersOther || last.PreviousSessionID != apitest.AnswersSession {
		t.Fatalf("the agent change wrote %+v", last)
	}
	requireStatus(t, "bob's delete", f.send(t, http.MethodPatch, target, checkInBody(nil), "bob"), http.StatusOK, "")
	changes = f.changes(t)
	if last := changes[len(changes)-1]; last.Change != model.CheckInChangeRemoved || last.State != model.CheckInStateRemoved {
		t.Fatalf("the delete wrote %+v", last)
	}
	if view := f.turnOn(t, other, apitest.AnswersOther, "carol"); view.Owner != "carol" {
		t.Fatalf("carol's check-in after bob's removal reads %+v", view)
	}
}

func TestTwoPersonsWhoTurnACheckInOnAtOnceGetOneCheckIn(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	const rounds = 20
	for round := range rounds {
		created := apitest.DispatchRequest(t, f.Handler, http.MethodPost, "/api/v1/issues", map[string]any{
			"project": "ANS", "title": fmt.Sprintf("Race %d", round), "spec": "Two turn-ons at once.", "force": true,
		}, "alice")
		requireStatus(t, fmt.Sprintf("create race %d", round), created, http.StatusCreated, "")
		issue := apitest.DecodeBody[model.Issue](t, created).Key
		threads := []string{f.threadOn(t, issue, "Bob's thread."), f.threadOn(t, issue, "Carol's thread.")}
		start := make(chan struct{})
		answers := make([]*httptest.ResponseRecorder, 2)
		var wait sync.WaitGroup
		for index, person := range []string{"bob", "carol"} {
			wait.Add(1)
			go func() {
				defer wait.Done()
				<-start
				answers[index] = apitest.DispatchRequest(t, f.Handler, http.MethodPatch, checkInTarget(issue), checkInBody(map[string]any{"thread_id": threads[index], "session_id": apitest.AnswersSession}), person)
			}()
		}
		close(start)
		wait.Wait()
		statuses := map[int]int{}
		for _, answer := range answers {
			statuses[answer.Code]++
			if answer.Code == http.StatusForbidden && apitest.RefusalCode(answer.Body.Bytes()) != "CHECK_IN_NOT_OWNER" {
				t.Fatalf("round %d: the loser answers %s, want CHECK_IN_NOT_OWNER", round, answer.Body.String())
			}
		}
		if statuses[http.StatusOK] != 1 || statuses[http.StatusForbidden] != 1 {
			t.Fatalf("round %d: two turn-ons at once answered %d %s and %d %s, want one 200 and one 403",
				round, answers[0].Code, answers[0].Body.String(), answers[1].Code, answers[1].Body.String())
		}
		if live := apitest.CountRows(t, f.Database, `select count(*) from check_ins where issue_key = $1 and state <> 'removed'`, issue); live != 1 {
			t.Fatalf("round %d: %s holds %d live check-ins, want 1", round, issue, live)
		}
	}
}

func TestACheckInResumeStartsANewIntervalAndAnAgentChangeKeepsIt(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	f.turnOn(t, f.thread(t, "Report here on the hour."), apitest.AnswersSession, "bob")
	target := checkInTarget(f.Issue)

	requireStatus(t, "bob's pause", f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"state": "paused"}), "bob"), http.StatusOK, "")
	f.clock.Advance(30 * time.Minute)
	resumedAt := checkInStart.Add(30 * time.Minute)
	requireStatus(t, "bob's resume", f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"state": "active"}), "bob"), http.StatusOK, "")
	if got := f.readIssue(t, f.Issue, "alice").CheckIn; got == nil || got.NextDueAt == nil || !got.NextDueAt.Equal(resumedAt.Add(2*time.Hour)) {
		t.Fatalf("after the resume at %s the check-in reads %+v, want next_due_at two hours after the resume", resumedAt, got)
	}

	f.clock.Advance(15 * time.Minute)
	requireStatus(t, "bob's agent change", f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"session_id": apitest.AnswersOther}), "bob"), http.StatusOK, "")
	got := f.readIssue(t, f.Issue, "alice").CheckIn
	if got == nil || got.SessionID != apitest.AnswersOther || got.NextDueAt == nil || !got.NextDueAt.Equal(resumedAt.Add(2*time.Hour)) {
		t.Fatalf("after the agent change the check-in reads %+v, want %s due two hours after the resume at %s", got, apitest.AnswersOther, resumedAt)
	}
}

func TestAPromptAndIntervalChangeKeepsTheStartOfTheInterval(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here on the hour."), apitest.AnswersSession, "bob")
	f.clock.Advance(30 * time.Minute)

	const prompt = "Say what merged, with links."
	changed := f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"prompt": prompt, "interval_hours": 4}), "bob")
	requireStatus(t, "bob's change of the prompt and the interval", changed, http.StatusOK, "")
	got := checkInOf(t, changed)
	if got.ID != view.ID || got.Prompt != prompt || got.IntervalHours != 4 || got.NextDueAt == nil || !got.NextDueAt.Equal(checkInStart.Add(4*time.Hour)) {
		t.Fatalf("after the change the check-in reads %+v, want the new prompt, every 4 hours from its start", got)
	}
	changes := f.changes(t)
	if last := changes[len(changes)-1]; len(changes) != 2 || last.Change != model.CheckInChangeSettings || last.CheckInID != view.ID {
		t.Fatalf("the change wrote %+v, want one settings change after the create", changes)
	}
	requireStatus(t, "the same prompt and interval again", f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"prompt": prompt, "interval_hours": 4, "thread_id": view.ThreadID}), "bob"), http.StatusOK, "")
	if again := f.changes(t); len(again) != 2 {
		t.Fatalf("a body that changes nothing wrote %+v", again[2:])
	}
}

func TestACheckInRefusesASessionDispatchDoesNotKnow(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here on the hour.")
	target := checkInTarget(f.Issue)
	const stranger = "session-no-one-has-seen"

	requireStatus(t, "a check-in for a session Dispatch does not know", f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"thread_id": thread, "session_id": stranger}), "bob"),
		http.StatusBadRequest, "INVALID_INPUT")
	if got := f.readIssue(t, f.Issue, "alice"); got.CheckIn != nil {
		t.Fatalf("the refused create left the check-in %+v", got.CheckIn)
	}
	f.turnOn(t, thread, apitest.AnswersSession, "bob")
	requireStatus(t, "an agent change to a session Dispatch does not know", f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"session_id": stranger}), "bob"),
		http.StatusBadRequest, "INVALID_INPUT")
	if got := f.readIssue(t, f.Issue, "alice").CheckIn; got == nil || got.SessionID != apitest.AnswersSession {
		t.Fatalf("after the refused agent change the check-in reads %+v, want %s", got, apitest.AnswersSession)
	}
	if changes := f.changes(t); len(changes) != 1 {
		t.Fatalf("the refused writes wrote check_in.changed events %+v, want the create's alone", changes)
	}
}

func TestACheckInRefusesAHiddenSessionAsAnUnknownOne(t *testing.T) {
	t.Parallel()
	const live, stranger = "session-only-envoy-knows", "session-no-one-has-seen"
	f := newCheckInFixtureOn(t, checkInStart, nil, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/sessions" {
			return false
		}
		_, _ = w.Write([]byte(`[{"session_id":"` + live + `","title":"Connected","state":"live"}]`))
		return true
	})
	requireStatus(t, "alice creates a project", f.send(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": "PRIV", "name": "Private"}, "alice"), http.StatusCreated, "")
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "PRIV")
	testserver.SeedMember(t, f.Database, f.Deps, "mallory", "full", "")
	thread, target := f.thread(t, "Report here on the hour."), checkInTarget(f.Issue)
	name := func(who, session string) *httptest.ResponseRecorder {
		t.Helper()
		return f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"thread_id": thread, "session_id": session}), who)
	}
	apitest.SeedExec(t, f.Database, "place the live session in the open project", `insert into session_projects (session_id, project_key) values ($1, 'ANS')`, live)
	requireStatus(t, "mallory names a session of the open project", name("mallory", apitest.AnswersSession), http.StatusOK, "")
	requireStatus(t, "mallory names the live session of the open project", name("mallory", live), http.StatusOK, "")
	requireStatus(t, "mallory names a session of no private project", name("mallory", apitest.AnswersOther), http.StatusOK, "")

	apitest.SeedExec(t, f.Database, "place both sessions in the private project too", `insert into session_projects (session_id, project_key) values ($1, 'PRIV'), ($2, 'PRIV')`, apitest.AnswersSession, live)
	unknown := name("mallory", stranger)
	requireStatus(t, "mallory names a session that nobody knows", unknown, http.StatusBadRequest, "INVALID_INPUT")
	for _, hidden := range []string{apitest.AnswersSession, live} {
		got := name("mallory", hidden)
		requireStatus(t, "mallory names the hidden session "+hidden, got, http.StatusBadRequest, "INVALID_INPUT")
		if want := strings.ReplaceAll(unknown.Body.String(), stranger, hidden); got.Body.String() != want {
			t.Fatalf("the hidden session %s answers %s, want %s as for an unknown one", hidden, got.Body.String(), want)
		}
	}
	if got := f.issueCheckIn(t, f.Issue, thread).SessionID; got != apitest.AnswersOther {
		t.Fatalf("after the refused changes the check-in names %q, want %q", got, apitest.AnswersOther)
	}
	requireStatus(t, "mallory removes the check-in", f.send(t, http.MethodPatch, target, checkInBody(nil), "mallory"), http.StatusOK, "")
	requireStatus(t, "alice, who sees the project, names its session", name("alice", apitest.AnswersSession), http.StatusOK, "")
	requireStatus(t, "alice names its live session", name("alice", live), http.StatusOK, "")
}

func TestACheckInFindsSessionsInTheLiveRosterOnAMiss(t *testing.T) {
	t.Parallel()
	const live = "session-newly-connected"
	var rosterReads atomic.Int32
	var unavailable atomic.Bool
	f := newCheckInFixtureOn(t, checkInStart, nil, func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodGet || r.URL.Path != "/v1/sessions" {
			return false
		}
		rosterReads.Add(1)
		if unavailable.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return true
		}
		_, _ = w.Write([]byte(`[{"session_id":"` + live + `","title":"Connected","state":"live"}]`))
		return true
	})
	thread := f.thread(t, "Report here on the hour.")
	before := rosterReads.Load()
	f.turnOn(t, thread, apitest.AnswersSession, "bob")
	if got := rosterReads.Load(); got != before {
		t.Fatalf("the session in Dispatch's history caused %d live roster reads", got-before)
	}

	target := checkInTarget(f.Issue)
	response := f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"session_id": live}), "bob")
	requireStatus(t, "the session only Envoy knows", response, http.StatusOK, "")
	if view := checkInOf(t, response); view.SessionID != live {
		t.Fatalf("the check-in names %q, want %q", view.SessionID, live)
	}
	if got := rosterReads.Load(); got != before+1 {
		t.Fatalf("there were %d live roster reads after the miss, want one", got-before)
	}

	unavailable.Store(true)
	requireStatus(t, "a stranger while the listener is unavailable", f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"session_id": "session-never-registered"}), "bob"), http.StatusBadRequest, "INVALID_INPUT")
	if got := rosterReads.Load(); got != before+2 {
		t.Fatalf("there were %d live roster reads after the second miss, want two", got-before)
	}
	if got := f.issueCheckIn(t, f.Issue, thread).SessionID; got != live {
		t.Fatalf("after the refused change the check-in names %q, want %q", got, live)
	}
}

func TestACheckInTakesEverySessionIDEnvoyRoutes(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	const slashed, listedOnly, dotted, starred = "session-pod/answers", "session-only-listed", "session.answers", "session*answers"
	longest, tooLong := strings.Repeat("s", native.NativeSessionIDMaxBytes), strings.Repeat("s", native.NativeSessionIDMaxBytes+1)
	var listed []map[string]string
	for _, session := range []string{slashed, listedOnly, dotted, starred, longest, tooLong} {
		listed = append(listed, map[string]string{"session_id": session, "title": "", "state": "live"})
	}
	roster, err := json.Marshal(listed)
	if err != nil {
		t.Fatalf("encode the registry copy: %v", err)
	}
	apitest.SeedExec(t, f.Database, "the registry copy lists every session", `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, $1::jsonb, now(), now() + interval '1 hour')
		on conflict (id) do update set answered = excluded.answered, sessions = excluded.sessions, sent_at = excluded.sent_at, expires_at = excluded.expires_at`,
		string(roster))
	name := func(session string) string { return session[:min(len(session), 24)] }

	for _, session := range []string{slashed, listedOnly, longest} {
		issue := f.secondIssue(t, "Report here, "+name(session)+".")
		view := f.turnOn(t, f.threadOn(t, issue, "Report here."), session, "bob")
		if view.SessionID != session {
			t.Fatalf("the check-in of %s names %s", name(session), name(view.SessionID))
		}
		if listed := f.listOf(t, session); len(listed.CheckIns) != 1 || listed.CheckIns[0].ID != view.ID {
			t.Fatalf("%s lists %+v, want its check-in %s", name(session), listed.CheckIns, view.ID)
		}
		f.clock.Advance(2 * time.Hour)
		key := "record-" + view.ID
		first := f.recordAs(t, "agent-token", issue, view.ID, session, key)
		requireStatus(t, name(session)+" records a reminder", first, http.StatusCreated, "")
		replayed := f.recordAs(t, "agent-token", issue, view.ID, session, key)
		requireStatus(t, name(session)+" replays the reminder", replayed, http.StatusCreated, "")
		if a, b := apitest.DecodeBody[recordedReminder](t, first), apitest.DecodeBody[recordedReminder](t, replayed); a.Reminder.ID != b.Reminder.ID {
			t.Fatalf("%s replays reminder %s, want %s", name(session), b.Reminder.ID, a.Reminder.ID)
		}
	}
	thread := f.thread(t, "Report here.")
	target := checkInTarget(f.Issue)
	for _, session := range []string{dotted, starred, tooLong} {
		requireStatus(t, "a check-in for "+name(session), f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"thread_id": thread, "session_id": session}), "bob"),
			http.StatusBadRequest, "INVALID_INPUT")
	}
	f.turnOn(t, thread, apitest.AnswersSession, "bob")
	requireStatus(t, "an agent change to "+dotted, f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"session_id": dotted}), "bob"),
		http.StatusBadRequest, "INVALID_INPUT")
	requireStatus(t, "an agent change to "+slashed, f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"session_id": slashed}), "bob"), http.StatusOK, "")
	if got := f.readIssue(t, f.Issue, "alice").CheckIn; got == nil || got.SessionID != slashed {
		t.Fatalf("after the agent change the check-in reads %+v, want %s", got, slashed)
	}
	requireStatus(t, "GET /agents/known of "+slashed, f.send(t, http.MethodGet, "/api/v1/agents/known?id="+slashed, nil, "alice"),
		http.StatusBadRequest, "INVALID_QUERY")
}

func TestTheReminderHistoryGivesTheNewestRemindersOldestFirst(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here on the hour.")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	const recorded = 205
	apitest.SeedExec(t, f.Database, "record more reminders than a read answers", `
		insert into events (type, actor, notify, seq, payload)
		select 'check_in.reminded', jsonb_build_object('kind', 'session', 'id', $2::text), false, 0,
			jsonb_build_object('check_in_id', $1::text, 'session_id', $2::text, 'issue', $5::text, 'thread_id', $6::text,
				'due_at', $3::timestamptz + make_interval(hours => n), 'recorded_at', $3::timestamptz + make_interval(hours => n),
				'inserted_at', to_char((clock_timestamp() + make_interval(secs => n)) at time zone 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'),
				'text', 'reminder ' || n)
		from generate_series(0, $4::int - 1) n`, view.ID, apitest.AnswersSession, checkInStart, recorded, f.Issue, thread)

	reminders := f.readReminders(t, f.Issue, "alice")
	if len(reminders) != 200 {
		t.Fatalf("the issue's history answers %d reminders of %d, want 200", len(reminders), recorded)
	}
	for index, reminder := range reminders {
		if want := fmt.Sprintf("reminder %d", recorded-200+index); reminder.Text != want {
			t.Fatalf("the issue's history answers %q at position %d, want %q", reminder.Text, index, want)
		}
		if reminder.ThreadID != thread {
			t.Fatalf("the reminder %s names the thread %s, want %s", reminder.Text, reminder.ThreadID, thread)
		}
	}
}

func TestTheIssuesCheckInReadFailsOnTwoLiveCheckIns(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here on the hour."), apitest.AnswersSession, "bob")
	other := f.thread(t, "Another thread.")
	apitest.SeedExec(t, f.Database, "drop the one-per-issue index", `drop index check_ins_one_per_issue`)
	apitest.SeedExec(t, f.Database, "a second live check-in on the issue", `
		insert into check_ins (issue_key, thread_id, owner_login, session_id, prompt, interval_hours, state, anchor_at, created_at, updated_at)
		select issue_key, $2::uuid, 'carol', $3, prompt, interval_hours, state, anchor_at, created_at, updated_at from check_ins where id = $1::uuid`,
		view.ID, other, apitest.AnswersOther)

	response := f.send(t, http.MethodGet, checkInReadTarget(f.Issue), nil, "alice")
	if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), `"check_in"`) {
		t.Fatalf("the read of an issue with two live check-ins: status=%d body=%s, want 500 and no check-in", response.Code, response.Body.String())
	}
}

func TestAnIssueHasOneCheckInAtATime(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	first, second := f.thread(t, "Report here on the hour."), f.thread(t, "Or here.")
	target := checkInTarget(f.Issue)
	view := f.turnOn(t, first, apitest.AnswersSession, "bob")

	again := f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"thread_id": second, "session_id": apitest.AnswersSession}), "bob")
	requireStatus(t, "bob's second turn-on, in another thread", again, http.StatusOK, "")
	if moved := checkInOf(t, again); moved.ID == view.ID || moved.ThreadID != second || moved.State != model.CheckInStateActive {
		t.Fatalf("the second turn-on reads %+v, want a new check-in in %s", moved, second)
	}
	if live := apitest.CountRows(t, f.Database, `select count(*) from check_ins where issue_key = $1 and state <> 'removed'`, f.Issue); live != 1 {
		t.Fatalf("the issue holds %d live check-ins after a second turn-on, want 1", live)
	}
	requireStatus(t, "bob's delete", f.send(t, http.MethodPatch, target, checkInBody(nil), "bob"), http.StatusOK, "")
	again = f.send(t, http.MethodPatch, target, checkInBody(nil), "bob")
	requireStatus(t, "a second delete", again, http.StatusOK, "")
	if got := members(t, again); string(got["check_in"]) != "null" {
		t.Fatalf("a second delete answers %s, want check_in null", again.Body)
	}
	if after := f.turnOn(t, first, apitest.AnswersOther, "carol"); after.Owner != "carol" || after.SessionID != apitest.AnswersOther {
		t.Fatalf("the create after the delete reads %+v", after)
	}
}

func TestAMoveEndsTheOldThreadsCheckInAndStartsTheNewOne(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	old, next := f.thread(t, "Report here on the hour."), f.thread(t, "Report here from now on.")
	view := f.turnOn(t, old, apitest.AnswersSession, "bob")
	f.clock.Advance(2*time.Hour + time.Minute)
	f.recorded(t, "the reminder in the old thread", f.Issue, view.ID, apitest.AnswersSession)
	if got := f.readIssue(t, f.Issue, "alice").CheckIn; got == nil || got.Mark.Kind != model.CheckInMarkSilent {
		t.Fatalf("before the move the check-in reads %+v, want silent", got)
	}

	f.clock.Advance(30 * time.Minute)
	movedAt := checkInStart.Add(2*time.Hour + 31*time.Minute)
	const prompt = "Say what moved, with links."
	response := f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"thread_id": next, "prompt": prompt}), "bob")
	requireStatus(t, "bob's move", response, http.StatusOK, "")
	moved := checkInOf(t, response)
	if moved.ID == view.ID || moved.ThreadID != next || moved.SessionID != apitest.AnswersSession || moved.Prompt != prompt ||
		moved.IntervalHours != 2 || moved.State != model.CheckInStateActive || moved.Owner != "bob" {
		t.Fatalf("the moved check-in reads %+v", moved)
	}
	if moved.NextDueAt == nil || !moved.NextDueAt.Equal(movedAt.Add(2*time.Hour)) || moved.Mark.Kind != "" {
		t.Fatalf("the moved check-in reads next due %v and mark %+v, want one interval after the move at %s and no silence", moved.NextDueAt, moved.Mark, movedAt)
	}
	var oldState string
	if err := f.Database.Pool.QueryRow(t.Context(), `select state from check_ins where id = $1::uuid`, view.ID).Scan(&oldState); err != nil || oldState != model.CheckInStateRemoved {
		t.Fatalf("the old thread's check-in is %q (%v), want removed", oldState, err)
	}
	if got := f.readIssue(t, f.Issue, "alice").CheckIn; got == nil || got.ID != moved.ID {
		t.Fatalf("after the move the issue's check-in reads %+v, want the new check-in %s", got, moved.ID)
	}
	if reminders := f.readReminders(t, f.Issue, "alice"); len(reminders) != 1 || reminders[0].ThreadID != old {
		t.Fatalf("after the move the issue's history reads %+v, want the reminder from the old thread %s", reminders, old)
	}
	changes := f.changes(t)
	if last := changes[len(changes)-1]; len(changes) != 2 || last.Change != model.CheckInChangeMoved || last.CheckInID != moved.ID ||
		last.ThreadID != next || last.PreviousThreadID != old || last.SessionID != apitest.AnswersSession || last.PreviousSessionID != "" {
		t.Fatalf("the move wrote %+v, want one moved change from %s to %s", changes, old, next)
	}
	if got := f.listOf(t, apitest.AnswersSession).CheckIns; len(got) != 1 || got[0].ID != moved.ID {
		t.Fatalf("the session lists %+v after the move, want the new check-in alone", got)
	}

	again := f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"thread_id": old, "session_id": apitest.AnswersOther}), "bob")
	requireStatus(t, "bob's move back, to another agent", again, http.StatusOK, "")
	changes = f.changes(t)
	if last := changes[len(changes)-1]; len(changes) != 3 || last.Change != model.CheckInChangeMoved || last.SessionID != apitest.AnswersOther ||
		last.PreviousSessionID != apitest.AnswersSession || last.ThreadID != old || last.PreviousThreadID != next {
		t.Fatalf("the move to another agent wrote %+v, want one moved change that names both sessions", changes)
	}
	if got := f.readIssue(t, f.Issue, "alice").CheckIn; got == nil || got.Mark.Kind != "" {
		t.Fatalf("after the move back the check-in reads %+v, want no silence from the old thread's reminder", got)
	}
	requireStatus(t, "bob's removal", f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(nil), "bob"), http.StatusOK, "")
	if got := f.readIssue(t, f.Issue, "alice").CheckIn; got != nil {
		t.Fatalf("after the removal the issue's check-in reads %+v, want null", got)
	}
	if reminders := f.readReminders(t, f.Issue, "alice"); len(reminders) != 1 || reminders[0].ThreadID != old {
		t.Fatalf("after the removal the issue's history reads %+v, want the reminder from the old thread %s", reminders, old)
	}
}

func TestACheckInRefusesAThreadWhoseFirstCommentIsDeleted(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here on the hour.")
	reply := f.reply(t, thread, "A reply that stays.", "alice")
	requireStatus(t, "alice deletes the thread's first comment", f.send(t, http.MethodDelete, "/api/v2/comments/"+thread, nil, "alice"), http.StatusOK, "")
	for name, id := range map[string]string{"the deleted first comment": thread, "a reply of the thread": reply} {
		requireStatus(t, "a turn-on on "+name, f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"thread_id": id, "session_id": apitest.AnswersSession}), "bob"), http.StatusBadRequest, "INVALID_INPUT")
	}
	f.turnOn(t, f.thread(t, "Report here instead."), apitest.AnswersSession, "bob")
	requireStatus(t, "a move to the thread", f.send(t, http.MethodPatch, checkInTarget(f.Issue), checkInBody(map[string]any{"thread_id": reply}), "bob"),
		http.StatusBadRequest, "INVALID_INPUT")
	if changes := f.changes(t); len(changes) != 1 {
		t.Fatalf("the refused writes wrote check_in.changed events %+v, want the create's alone", changes)
	}
}

func TestDeletingTheThreadsFirstCommentRemovesItsCheckIn(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here on the hour.")
	reply := f.reply(t, thread, "A reply in the thread.", "alice")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	requireStatus(t, "alice deletes a reply", f.send(t, http.MethodDelete, "/api/v2/comments/"+reply, nil, "alice"), http.StatusOK, "")
	if got := f.readIssue(t, f.Issue, "bob").CheckIn; got == nil || got.ID != view.ID || got.State != model.CheckInStateActive {
		t.Fatalf("after a reply's delete the issue's check-in reads %+v, want %s active", got, view.ID)
	}

	f.deleteRemoves(t, view, "alice", model.Actor{Kind: "user", ID: "alice"})
	if got := f.readIssue(t, f.Issue, "bob").CheckIn; got != nil {
		t.Fatalf("after the first comment's delete the issue's check-in reads %+v, want none", got)
	}
	changes := f.changes(t)
	if last := changes[len(changes)-1]; len(changes) != 2 || last.Change != model.CheckInChangeRemoved || last.CheckInID != view.ID ||
		last.State != model.CheckInStateRemoved || last.SessionID != apitest.AnswersSession || last.ThreadID != thread {
		t.Fatalf("the delete wrote check_in.changed events %+v, want one removed change of %s", changes, view.ID)
	}
	f.clock.Advance(2*time.Hour + time.Minute)
	requireStatus(t, "the session's record after the delete", f.record(t, f.Issue, view.ID, apitest.AnswersSession), http.StatusConflict, "CHECK_IN_REMOVED")
	if listed := f.listOf(t, apitest.AnswersSession).CheckIns; len(listed) != 0 {
		t.Fatalf("the session lists %+v after the delete, want no check-in", listed)
	}
	agents := f.Comment(t, map[string]any{"body": "Report here from now on."}, apitest.AnswersSession)
	next := f.turnOn(t, agents, apitest.AnswersSession, "bob")
	f.deleteRemoves(t, next, apitest.AnswersSession, model.Actor{Kind: "session", ID: apitest.AnswersSession})
	f.turnOn(t, f.thread(t, "Report here at last."), apitest.AnswersSession, "bob")
}

func (f checkInFixture) deleteRemoves(t *testing.T, view checkInView, as string, actor model.Actor) {
	t.Helper()
	published, stop := f.Deps.Events.Subscribe()
	defer stop()
	requireStatus(t, as+" deletes the thread's first comment", f.send(t, http.MethodDelete, "/api/v2/comments/"+view.ThreadID, nil, as), http.StatusOK, "")
	var stored model.Actor
	if err := f.Database.Pool.QueryRow(t.Context(), `select actor from events where type = $1 and payload->>'check_in_id' = $2 and payload->>'change' = $3`,
		model.CheckInChanged, view.ID, model.CheckInChangeRemoved).Scan(&stored); err != nil {
		t.Fatalf("read the actor of the removed change of %s: %v", view.ID, err)
	}
	if stored.Kind != actor.Kind || stored.ID != actor.ID {
		t.Fatalf("the removed change of %s stores actor %+v, want %s %s", view.ID, stored, actor.Kind, actor.ID)
	}
	for {
		event := testwait.Receive(t, "the live check_in.changed that removes "+view.ID, published)
		if event.Type == "" {
			t.Fatalf("the event subscription closed before the removed change of %s was published", view.ID)
		}
		if event.Type != model.CheckInChanged {
			continue
		}
		raw, err := json.Marshal(event.Payload)
		if err != nil {
			t.Fatalf("encode a published check_in.changed payload: %v", err)
		}
		var change model.CheckInChangedPayload
		if err := json.Unmarshal(raw, &change); err != nil {
			t.Fatalf("decode a published check_in.changed payload %s: %v", raw, err)
		}
		if change.CheckInID != view.ID || change.Change != model.CheckInChangeRemoved {
			continue
		}
		if event.Actor.Kind != actor.Kind || event.Actor.ID != actor.ID {
			t.Fatalf("the published removed change of %s has actor %+v, want %s %s", view.ID, event.Actor, actor.Kind, actor.ID)
		}
		return
	}
}

func TestACheckInRefusesAThreadOffTheIssueAndABadBody(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	target := checkInTarget(f.Issue)
	ask := f.Ask(t, apitest.AnswersSession, "Which store?")
	reply := f.Comment(t, map[string]any{"body": "Postgres, I think.", "ask_id": ask}, "alice")
	elsewhere := f.threadOn(t, f.secondIssue(t, "Another issue"), "A thread of another issue.")
	for name, threadID := range map[string]string{
		"an ask's thread":         reply,
		"another issue's comment": elsewhere,
		"an unknown comment":      "00000000-0000-4000-8000-000000000000",
		"no comment id":           "thread",
	} {
		requireStatus(t, "a check-in on "+name, f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"thread_id": threadID, "session_id": apitest.AnswersSession}), "bob"), http.StatusBadRequest, "INVALID_INPUT")
	}

	thread := f.thread(t, "Report here on the hour.")
	requireStatus(t, "a check-in on a UUID URN", f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"thread_id": "urn:uuid:" + thread, "session_id": apitest.AnswersSession}), "bob"), http.StatusBadRequest, "INVALID_INPUT")
	for name, body := range map[string]map[string]any{
		"every 3 hours":   {"thread_id": thread, "session_id": apitest.AnswersSession, "interval_hours": 3},
		"no session":      {"thread_id": thread},
		"no thread":       {"session_id": apitest.AnswersSession},
		"an empty body":   {},
		"a removed state": {"thread_id": thread, "session_id": apitest.AnswersSession, "state": "removed"},
	} {
		requireStatus(t, "a turn-on with "+name, f.send(t, http.MethodPatch, target, checkInBody(body), "bob"), http.StatusBadRequest, "INVALID_INPUT")
	}
	f.turnOn(t, thread, apitest.AnswersSession, "bob")
	requireStatus(t, "a change to every 3 hours", f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"interval_hours": 3}), "bob"),
		http.StatusBadRequest, "INVALID_INPUT")
	requireStatus(t, "a change with an empty body", f.send(t, http.MethodPatch, target, checkInBody(map[string]any{}), "bob"),
		http.StatusBadRequest, "INVALID_INPUT")
	requireStatus(t, "a move to another issue's comment", f.send(t, http.MethodPatch, target, checkInBody(map[string]any{"thread_id": elsewhere}), "bob"),
		http.StatusBadRequest, "INVALID_INPUT")
	if changes := f.changes(t); len(changes) != 1 {
		t.Fatalf("the refused writes wrote check_in.changed events %+v, want the create's alone", changes)
	}
}

func TestAReminderWaitingForTheRowLockIsUnansweredByAnEarlierPost(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	thread := f.thread(t, "Report here every two hours.")
	view := f.turnOn(t, thread, apitest.AnswersSession, "bob")
	f.clock.Advance(2 * time.Hour)

	held := apitest.HoldGateRow(t, f.Database, "the check-in's row", `select id from check_ins where id = $1 for update`, view.ID)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answered <- f.record(t, f.Issue, view.ID, apitest.AnswersSession)
	}()
	storetest.WaitForLockWaiters(t, held.Tx, 1)

	var postedAt time.Time
	if err := held.Tx.QueryRow(t.Context(), `insert into comments (issue_key, author, body, reply_to, created_at)
		values ($1, jsonb_build_object('kind', 'session', 'id', $2::text), 'A post before the reminder.', $3::uuid, clock_timestamp())
		returning created_at`, f.Issue, apitest.AnswersSession, thread).Scan(&postedAt); err != nil {
		t.Fatalf("post in the thread while the reminder waits: %v", err)
	}
	held.Commit(t)
	response := testwait.Receive(t, "the reminder after release of the check-in row", answered)
	requireStatus(t, "record the reminder after the post commits", response, http.StatusCreated, "")
	reminder := apitest.DecodeBody[recordedReminder](t, response).Reminder
	var transactionStarted, insertedAt time.Time
	if err := f.Database.Pool.QueryRow(t.Context(), `select created_at, (payload->>'inserted_at')::timestamptz
		from events where type = 'check_in.reminded' and id = $1::text::bigint`, reminder.ID).Scan(&transactionStarted, &insertedAt); err != nil {
		t.Fatalf("read both clocks from the reminder event: %v", err)
	}
	if !transactionStarted.Before(postedAt) || insertedAt.Before(postedAt) {
		t.Fatalf("the post at %s must fall after the reminder transaction started at %s and no later than the reminder was inserted at %s", postedAt, transactionStarted, insertedAt)
	}
	mark := f.issueCheckIn(t, f.Issue, thread).Mark
	if mark.Kind != model.CheckInMarkSilent || mark.Since == nil || !mark.Since.Equal(reminder.RecordedAt) {
		t.Fatalf("the post at %s did not answer the later reminder: got %+v, want silent since %s", postedAt, mark, reminder.RecordedAt)
	}
}

func TestTheReminderHistoryReadsSessionTitlesInItsSnapshot(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here on the hour."), apitest.AnswersSession, "bob")
	f.clock.Advance(2 * time.Hour)
	reminder := f.recorded(t, "the reminder for the session", f.Issue, view.ID, apitest.AnswersSession).Reminder
	const oldTitle, newTitle = "The original session title", "The new session title"
	apitest.SeedExec(t, f.Database, "the original session title",
		`insert into session_titles (session_id, title, titled_at) values ($1, $2, now())
		on conflict (session_id) do update set title = excluded.title`, apitest.AnswersSession, oldTitle)
	read := func() *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, f.Handler, http.MethodGet, checkInRemindersReadTarget(f.Issue), nil, "alice")
	}
	requireTitle := func(step string, response *httptest.ResponseRecorder, want string) {
		t.Helper()
		requireStatus(t, step, response, http.StatusOK, "")
		got := apitest.DecodeBody[issueCheckInReminders](t, response).Reminders
		if len(got) != 1 || got[0].ID != reminder.ID || got[0].SessionTitle != want {
			t.Fatalf("%s reads %+v, want reminder %s with session title %q", step, got, reminder.ID, want)
		}
	}
	requireTitle("the history before the title update", read(), oldTitle)

	held := apitest.HoldGateRow(t, f.Database, "the session titles", `lock table session_titles in access exclusive mode`)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- read() }()
	apitest.WaitForLockWait(t, f.Database, "%from session_titles where session_id%", answered)
	if _, err := held.Tx.Exec(t.Context(), `update session_titles set title = $2 where session_id = $1`, apitest.AnswersSession, newTitle); err != nil {
		t.Fatalf("change the title while the history read waits: %v", err)
	}
	held.Commit(t)
	requireTitle("the history whose snapshot predates the title update", testwait.Receive(t, "the history after release", answered), oldTitle)
	requireTitle("the history after the title update", read(), newTitle)
}

const checkInOutsider = "check-in-outsider@example.com"

func noGateHandler(t *testing.T, f checkInFixture, method, pattern string) http.Handler {
	t.Helper()
	for _, route := range api.ServerRoutesForTest(f.Served) {
		if route.Method != method || route.Pattern != pattern {
			continue
		}
		route.Sight = core.SightFilteredForTest
		if route.IDs != nil && api.ServerHeldByTheHiddenTargetCheckForTest(f.Served, route) {
			ids := *route.IDs
			ids.Kind = ""
			route.IDs = &ids
		}
		if api.ServerHeldByTheHiddenTargetCheckForTest(f.Served, route) {
			t.Fatalf("the hidden-target check still holds %s %s", method, pattern)
		}
		mux := http.NewServeMux()
		mux.Handle(method+" "+pattern, api.ServerRouteHandlerForTest(f.Served, route))
		return mux
	}
	t.Fatalf("the server mounts no %s %s", method, pattern)
	return nil
}

func TestAReaderWhoCannotSeeAnIssueDoesNotSeeItsCheckIn(t *testing.T) {
	t.Parallel()
	f := newCheckInFixture(t)
	view := f.turnOn(t, f.thread(t, "Report here on the hour."), apitest.AnswersSession, "bob")
	testserver.SeedMember(t, f.Database, f.Deps, checkInOutsider, "restricted", "")

	if got := f.readIssue(t, f.Issue, "alice").CheckIn; got == nil || got.ID != view.ID {
		t.Fatalf("alice reads the issue's check-in as %+v, want %s", got, view.ID)
	}
	if got := f.readReminders(t, f.Issue, "alice"); got == nil || len(got) != 0 {
		t.Fatalf("alice reads the issue's reminder history as %#v, want an empty array", got)
	}
	f.clock.Advance(2 * time.Hour)
	f.recorded(t, "the reminder before the outsider's reads", f.Issue, view.ID, apitest.AnswersSession)
	for _, path := range []string{checkInReadTarget(f.Issue), checkInRemindersReadTarget(f.Issue)} {
		for name, handler := range map[string]http.Handler{
			"the route":                f.Handler,
			"the handler with no gate": noGateHandler(t, f, http.MethodGet, "/api/v2/issues/{key}"),
		} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, path, nil, checkInOutsider)
			if name == "the route" && (response.Code != http.StatusNotFound || apitest.RefusalCode(response.Body.Bytes()) != "ISSUE_NOT_FOUND") {
				t.Errorf("%s at %s answers the outsider %d %s, want 404 ISSUE_NOT_FOUND", name, path, response.Code, response.Body.String())
			}
			if name != "the route" && response.Code == http.StatusOK {
				got := members(t, response)
				if checkIn, held := got["check_in"]; held && string(checkIn) != "null" {
					t.Errorf("%s at %s gives the outsider the check-in %s, want null", name, path, checkIn)
				}
				if reminders, held := got["check_in_reminders"]; held && string(reminders) != "[]" {
					t.Errorf("%s at %s gives the outsider the reminders %s, want []", name, path, reminders)
				}
			}
			if strings.Contains(response.Body.String(), apitest.AnswersSession) {
				t.Errorf("%s at %s names the check-in's session to the outsider: %s", name, path, response.Body.String())
			}
		}
	}
}
