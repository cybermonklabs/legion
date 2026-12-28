package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	answersOpenProject   = "OPEN"
	answersHiddenProject = "HUSH"
	answersLeaver        = "leaver@example.com"
	answersKeeper        = "keeper@example.com"
	answersAskingSession = "session-answers-access"
)

var answersAccessReads = []struct{ path, list string }{
	{"/api/v1/me/answers", "rows"},
	{"/api/v2/me/answers", "items"},
	{"/api/v1/me/agreements", "rows"},
}

func init() { sightWalkSeeds = append(sightWalkSeeds, seedHiddenAnswers) }

func seedHiddenAnswers(t *testing.T, tour *routeTour, f *sightFixture) {
	t.Helper()
	seedExec(t, tour.database, "sign "+sightOutsider+" in", `insert into people (email) values ($1) on conflict (email) do nothing`, sightOutsider)
	for _, login := range []string{sightOutsider, sightControl} {
		asked := dispatchRequest(t, tour.handler, http.MethodPost, "/api/v1/issues/"+f.hidden.issue+"/asks", map[string]any{
			"question": "Which way does " + login + " take in HIDDEN?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
		}, "alice")
		wantStatus(t, "ask "+login+" on HIDDEN's issue", asked, http.StatusCreated)
		ask := decodeBody[model.Ask](t, asked).ID
		browserAnswer(t, tour.handler, ask, login, "Yes", nil)
		agreeWith(t, tour.handler, login, ask, answerEventIDsOf(t, tour.database, ask)[0], true)
		f.walkMarkers = append(f.walkMarkers, ask)
	}
}

type answersReader func(t *testing.T, target string) *httptest.ResponseRecorder

func answersBrowser(handler http.Handler, login string) answersReader {
	return func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, handler, http.MethodGet, target, nil, login)
	}
}

func answersToken(handler http.Handler, token string) answersReader {
	return func(t *testing.T, target string) *httptest.ResponseRecorder {
		t.Helper()
		return agentRequest(t, handler, http.MethodGet, target, nil, token)
	}
}

type answersAccessFixture struct {
	handler        http.Handler
	hidden         []string
	hiddenEvents   map[int64]bool
	leaverOpenMark int64
	keeperOpenMark int64
	keeperHidden   string
	keeperMark     int64
	keeperBoth     string
	keeperOpenOnly string
}

func answersAccessPage(t *testing.T, read answersReader, target, list string) ([]json.RawMessage, int) {
	t.Helper()
	response := read(t, target)
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	var page map[string]json.RawMessage
	if err := json.Unmarshal(response.Body.Bytes(), &page); err != nil {
		t.Fatalf("decode %s: %v", target, err)
	}
	var items []json.RawMessage
	if err := json.Unmarshal(page[list], &items); err != nil {
		t.Fatalf("decode %s's %s: %v (%s)", target, list, err, response.Body.String())
	}
	var total int
	if err := json.Unmarshal(page["total"], &total); err != nil {
		t.Fatalf("decode %s's total: %v (%s)", target, err, response.Body.String())
	}
	return items, total
}

func answersEventsOf(t *testing.T, items []json.RawMessage) []int64 {
	t.Helper()
	var events []int64
	for _, item := range items {
		var row struct {
			EventID       *int64 `json:"event_id"`
			AnswerEventID *int64 `json:"answer_event_id"`
			Agreement     *struct {
				Change *struct {
					AnswerEventID int64 `json:"answer_event_id"`
				} `json:"change"`
			} `json:"agreement"`
		}
		if err := json.Unmarshal(item, &row); err != nil {
			t.Fatalf("decode an item %s: %v", item, err)
		}
		for _, event := range []*int64{row.EventID, row.AnswerEventID} {
			if event != nil {
				events = append(events, *event)
			}
		}
		if row.Agreement != nil && row.Agreement.Change != nil {
			events = append(events, row.Agreement.Change.AnswerEventID)
		}
	}
	return events
}

func (f answersAccessFixture) heldOfHidden(t *testing.T, items []json.RawMessage) []string {
	t.Helper()
	var held []string
	for _, item := range items {
		for _, marker := range f.hidden {
			if strings.Contains(string(item), marker) {
				held = append(held, marker)
			}
		}
	}
	for _, event := range answersEventsOf(t, items) {
		if f.hiddenEvents[event] {
			held = append(held, "answer event "+strconv.FormatInt(event, 10))
		}
	}
	return held
}

func newAnswersAccessFixture(t *testing.T) answersAccessFixture {
	t.Helper()
	handler, database, deps := newTestServer(t, testServerOptions{})
	createTestProject(t, handler, answersOpenProject, answersHiddenProject)
	issueIn := func(project string) string {
		return requireCreatedIssue(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
			"project": project, "title": project + " work", "spec": "A spec",
		}, "alice")).Key
	}
	openIssue, hiddenIssue := issueIn(answersOpenProject), issueIn(answersHiddenProject)
	document := createProjectDocument(t, handler, answersHiddenProject, "hush-notes.md", "# Notes\n")
	documentAsked := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Which HUSH note stays?",
		"options":  []map[string]string{{"label": "Yes"}, {"label": "No"}},
		"actor":    map[string]any{"kind": "session", "id": answersAskingSession},
	})
	if documentAsked.Code != http.StatusCreated {
		t.Fatalf("ask on HUSH's document: status=%d body=%s", documentAsked.Code, documentAsked.Body.String())
	}
	hiddenDocumentAsk := decodeBody[model.Ask](t, documentAsked).ID
	asked := func(issue, question string) string {
		return openAskAs(t, handler, issue, answersAskingSession, question)
	}
	open1, hidden1, open2 := asked(openIssue, "First OPEN question?"), asked(hiddenIssue, "First HUSH question?"), asked(openIssue, "Second OPEN question?")
	open3, hiddenReplied := asked(openIssue, "Third OPEN question?"), asked(hiddenIssue, "A HUSH question replied to?")
	keeperOpen, keeperHidden := asked(openIssue, "The keeper's OPEN question?"), asked(hiddenIssue, "The keeper's HUSH question?")

	by := model.Actor{Kind: "user", ID: "alice"}
	accessWrite(t, database, "make HUSH private", func(tx pgx.Tx) error {
		if _, _, err := access.SetOwner(t.Context(), tx, deps.Events, answersHiddenProject, "alice", by); err != nil {
			return err
		}
		_, _, err := access.SetVisibility(t.Context(), tx, deps.Events, answersHiddenProject, model.ProjectPrivate, by)
		return err
	})
	seedMember(t, database, deps, answersLeaver, "full", answersHiddenProject)
	seedMember(t, database, deps, answersKeeper, "full", answersHiddenProject)

	answer := func(login, ask string) int64 {
		browserAnswer(t, handler, ask, login, "Yes", nil)
		return answerEventIDsOf(t, database, ask)[0]
	}
	reply := func(login, issue, ask, body string) string {
		replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]string{
			"ask_id": ask, "body": body,
		}, login)
		if replied.Code != http.StatusCreated {
			t.Fatalf("%s replies on ask %s: status=%d body=%s", login, ask, replied.Code, replied.Body.String())
		}
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, replied).ID
	}
	f := answersAccessFixture{handler: handler, hiddenEvents: map[int64]bool{}, keeperHidden: keeperHidden}
	f.leaverOpenMark = answer(answersLeaver, open1)
	hidden1Event := answer(answersLeaver, hidden1)
	answer(answersLeaver, open2)
	hiddenDocumentEvent := answer(answersLeaver, hiddenDocumentAsk)
	answer(answersLeaver, open3)
	hiddenReply := reply(answersLeaver, hiddenIssue, hiddenReplied, "The leaver's reply on HUSH.")
	reply(answersLeaver, openIssue, open2, "The leaver's reply on OPEN.")
	agreeWith(t, handler, answersLeaver, open1, f.leaverOpenMark, true)
	agreeWith(t, handler, answersLeaver, hidden1, hidden1Event, true)

	f.keeperOpenMark = answer(answersKeeper, keeperOpen)
	f.keeperMark = answer(answersKeeper, keeperHidden)
	agreeWith(t, handler, answersKeeper, keeperOpen, f.keeperOpenMark, true)
	agreeWith(t, handler, answersKeeper, keeperHidden, f.keeperMark, true)
	mint := func(name string, projects ...string) string {
		minted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
			"name": name, "scopes": []string{model.ScopePerson}, "projects": projects,
		}, answersKeeper)
		if minted.Code != http.StatusCreated {
			t.Fatalf("mint the keeper's %q token: status=%d body=%s", name, minted.Code, minted.Body.String())
		}
		return decodeBody[agentTokenResponse](t, minted).Token
	}
	f.keeperOpenOnly = mint("keeper-open-only", answersOpenProject)
	f.keeperBoth = mint("keeper-open-and-private", answersOpenProject, answersHiddenProject)

	f.hidden = []string{answersHiddenProject, hidden1, hiddenDocumentAsk, hiddenReplied, keeperHidden, hiddenReply, document.ID, document.Slug}
	f.hiddenEvents = map[int64]bool{hidden1Event: true, hiddenDocumentEvent: true, f.keeperMark: true}

	leaver := answersBrowser(handler, answersLeaver)
	for _, read := range answersAccessReads {
		items, _ := answersAccessPage(t, leaver, read.path+"?limit=200", read.list)
		if held := f.heldOfHidden(t, items); len(held) == 0 {
			t.Fatalf("UNKNOWN: while on HUSH's list the leaver reads nothing of HUSH from %s: %s", read.path, items)
		}
	}
	if removed := dispatchRequest(t, handler, http.MethodDelete, "/api/v2/projects/"+answersHiddenProject+"/access/persons/"+answersLeaver,
		nil, "alice"); removed.Code != http.StatusOK {
		t.Fatalf("take the leaver off HUSH's list: status=%d body=%s", removed.Code, removed.Body.String())
	}
	return f
}

// A full member who answered, replied and marked in a private project while on its list and was
// then taken off it reads nothing of that project from GET /api/v1/me/answers, GET
// /api/v2/me/answers or GET /api/v1/me/agreements: no row, question, ask, reply, document or
// answer event of it, no mark on it, and no count of it in total. Each read held the project's
// rows while the member was on the list (newAnswersAccessFixture).
func TestAMemberWhoLostAPrivateProjectReadsNoneOfItsAnswersOrMarks(t *testing.T) {
	t.Parallel()
	f := newAnswersAccessFixture(t)
	leaver := answersBrowser(f.handler, answersLeaver)
	want := map[string]int{"/api/v1/me/answers": 4, "/api/v2/me/answers": 4, "/api/v1/me/agreements": 1}
	for _, read := range answersAccessReads {
		items, total := answersAccessPage(t, leaver, read.path+"?limit=200", read.list)
		if held := f.heldOfHidden(t, items); len(held) != 0 {
			t.Errorf("the leaver reads %v of HUSH from %s: %s", held, read.path, items)
		}
		if len(items) != want[read.path] || total != want[read.path] {
			t.Errorf("the leaver's %s holds %d items with total %d, want the %d of OPEN", read.path, len(items), total, want[read.path])
		}
	}
	marks, _ := answersAccessPage(t, leaver, "/api/v1/me/agreements?limit=200", "rows")
	if events := answersEventsOf(t, marks); len(events) != 1 || events[0] != f.leaverOpenMark {
		t.Errorf("the leaver's agreements name answer events %v, want only the OPEN mark %d", events, f.leaverOpenMark)
	}
	items, total := answersAccessPage(t, leaver, "/api/v1/me/answers?project="+answersHiddenProject, "rows")
	if len(items) != 0 || total != 0 {
		t.Errorf("the leaver's /api/v1/me/answers?project=HUSH holds %d rows with total %d, want none", len(items), total)
	}
}

// A person token whose list leaves out a private project reads nothing of it from the answers and
// agreements reads, though its person is on the project's list: the keeper's token listing only
// OPEN reads the keeper's OPEN answer and mark, and nothing of HUSH.
func TestAPersonTokenThatDoesNotListAPrivateProjectReadsNoneOfItsAnswersOrMarks(t *testing.T) {
	t.Parallel()
	f := newAnswersAccessFixture(t)
	token := answersToken(f.handler, f.keeperOpenOnly)
	for _, read := range answersAccessReads {
		items, total := answersAccessPage(t, token, read.path+"?limit=200", read.list)
		if held := f.heldOfHidden(t, items); len(held) != 0 {
			t.Errorf("the keeper's OPEN-only token reads %v of HUSH from %s: %s", held, read.path, items)
		}
		events := answersEventsOf(t, items)
		if len(items) != 1 || total != 1 || len(events) != 1 || events[0] != f.keeperOpenMark {
			t.Errorf("the keeper's OPEN-only token reads %d items with total %d and answer events %v from %s, want the OPEN answer %d alone",
				len(items), total, events, read.path, f.keeperOpenMark)
		}
	}
}

// A member who stays on a private project's list still reads their answer there and their mark on
// it, at a browser and through a person token that lists the project: each read holds the HUSH
// answer, the v2 answer carries the mark, and the agreements read names it.
func TestAMemberWhoKeepsAPrivateProjectStillReadsItsAnswersAndMarks(t *testing.T) {
	t.Parallel()
	f := newAnswersAccessFixture(t)
	for name, read := range map[string]answersReader{
		"browser":                     answersBrowser(f.handler, answersKeeper),
		"token listing OPEN and HUSH": answersToken(f.handler, f.keeperBoth),
	} {
		for _, route := range answersAccessReads {
			items, total := answersAccessPage(t, read, route.path+"?limit=200", route.list)
			events := answersEventsOf(t, items)
			if joined, _ := json.Marshal(items); len(items) != 2 || total != 2 || !strings.Contains(string(joined), f.keeperHidden) {
				t.Errorf("the keeper's %s reads %d items with total %d from %s, want both answers, the HUSH one among them: %s",
					name, len(items), total, route.path, items)
			}
			held := map[int64]bool{}
			for _, event := range events {
				held[event] = true
			}
			if !held[f.keeperMark] || !held[f.keeperOpenMark] {
				t.Errorf("the keeper's %s reads answer events %v from %s, want %d and %d", name, events, route.path, f.keeperMark, f.keeperOpenMark)
			}
		}
		items, _ := answersAccessPage(t, read, "/api/v2/me/answers?limit=200", "items")
		for _, item := range items {
			var answer struct {
				EventID   int64            `json:"event_id"`
				Agreement *json.RawMessage `json:"agreement"`
			}
			if err := json.Unmarshal(item, &answer); err != nil {
				t.Fatalf("decode %s: %v", item, err)
			}
			if answer.Agreement == nil {
				t.Errorf("the keeper's %s reads answer event %d with no mark, want the mark the keeper made", name, answer.EventID)
			}
		}
	}
}

// The answers and agreements reads count and page only the rows their reader sees: the leaver's
// rows of HUSH lie between the OPEN ones, the whole read holds OPEN's rows alone with their count
// as its total, every page of one or two items is the whole read's items at its offset with that
// total, and the page past the last item holds none. GET /api/v1/me/answers and GET
// /api/v1/me/agreements answer that last page with total 0, as they did before.
func TestTheAnswersReadsCountAndPageOnlyTheRowsTheReaderSees(t *testing.T) {
	t.Parallel()
	f := newAnswersAccessFixture(t)
	leaver := answersBrowser(f.handler, answersLeaver)
	want := map[string]int{"/api/v1/me/answers": 4, "/api/v2/me/answers": 4, "/api/v1/me/agreements": 1}
	for _, read := range answersAccessReads {
		whole, total := answersAccessPage(t, leaver, read.path+"?limit=200", read.list)
		if total != want[read.path] || len(whole) != want[read.path] {
			t.Errorf("the leaver's whole %s holds %d items with total %d, want the %d of OPEN", read.path, len(whole), total, want[read.path])
		}
		for _, size := range []int{1, 2} {
			for offset := 0; offset <= len(whole); offset += size {
				page, pageTotal := answersAccessPage(t, leaver, read.path+"?limit="+strconv.Itoa(size)+"&offset="+strconv.Itoa(offset), read.list)
				if held := f.heldOfHidden(t, page); len(held) != 0 {
					t.Errorf("%s at limit %d offset %d reads %v of HUSH", read.path, size, offset, held)
				}
				wantTotal := total
				if offset == len(whole) && read.path != "/api/v2/me/answers" {
					wantTotal = 0
				}
				got, _ := json.Marshal(page)
				wanted, _ := json.Marshal(whole[offset:min(offset+size, len(whole))])
				if string(got) != string(wanted) || pageTotal != wantTotal {
					t.Errorf("%s at limit %d offset %d = %s with total %d, want %s with total %d",
						read.path, size, offset, got, pageTotal, wanted, wantTotal)
				}
			}
		}
	}
}
