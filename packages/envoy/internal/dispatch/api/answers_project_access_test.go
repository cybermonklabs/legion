package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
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

const answersAccessPath = "/api/v2/me/answers"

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
	keeperOpenMark int64
	keeperHidden   string
	keeperMark     int64
	keeperBoth     string
	keeperOpenOnly string
}

func answersAccessPage(t *testing.T, read answersReader, target string) ([]json.RawMessage, int) {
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
	if err := json.Unmarshal(page["items"], &items); err != nil {
		t.Fatalf("decode %s's items: %v (%s)", target, err, response.Body.String())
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
			EventID   *int64 `json:"event_id"`
			Agreement *struct {
				Change *struct {
					AnswerEventID int64 `json:"answer_event_id"`
				} `json:"change"`
			} `json:"agreement"`
		}
		if err := json.Unmarshal(item, &row); err != nil {
			t.Fatalf("decode an item %s: %v", item, err)
		}
		if row.EventID != nil {
			events = append(events, *row.EventID)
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
	leaverOpenMark := answer(answersLeaver, open1)
	hidden1Event := answer(answersLeaver, hidden1)
	answer(answersLeaver, open2)
	hiddenDocumentEvent := answer(answersLeaver, hiddenDocumentAsk)
	answer(answersLeaver, open3)
	hiddenReply := reply(answersLeaver, hiddenIssue, hiddenReplied, "The leaver's reply on HUSH.")
	reply(answersLeaver, openIssue, open2, "The leaver's reply on OPEN.")
	agreeWith(t, handler, answersLeaver, open1, leaverOpenMark, true)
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
	items, _ := answersAccessPage(t, leaver, answersAccessPath+"?limit=200")
	if held := f.heldOfHidden(t, items); len(held) == 0 {
		t.Fatalf("UNKNOWN: while on HUSH's list the leaver reads nothing of HUSH: %s", items)
	}
	if removed := dispatchRequest(t, handler, http.MethodDelete, "/api/v2/projects/"+answersHiddenProject+"/access/persons/"+answersLeaver,
		nil, "alice"); removed.Code != http.StatusOK {
		t.Fatalf("take the leaver off HUSH's list: status=%d body=%s", removed.Code, removed.Body.String())
	}
	return f
}

func TestAMemberWhoLostAPrivateProjectReadsNoneOfItsAnswersOrMarks(t *testing.T) {
	t.Parallel()
	f := newAnswersAccessFixture(t)
	leaver := answersBrowser(f.handler, answersLeaver)
	items, total := answersAccessPage(t, leaver, answersAccessPath+"?limit=200")
	if held := f.heldOfHidden(t, items); len(held) != 0 {
		t.Errorf("the leaver reads %v of HUSH: %s", held, items)
	}
	if len(items) != 4 || total != 4 {
		t.Errorf("the leaver reads %d items with total %d, want the 4 of OPEN", len(items), total)
	}
}

func TestAPersonTokenThatDoesNotListAPrivateProjectReadsNoneOfItsAnswersOrMarks(t *testing.T) {
	t.Parallel()
	f := newAnswersAccessFixture(t)
	token := answersToken(f.handler, f.keeperOpenOnly)
	items, total := answersAccessPage(t, token, answersAccessPath+"?limit=200")
	if held := f.heldOfHidden(t, items); len(held) != 0 {
		t.Errorf("the keeper's OPEN-only token reads %v of HUSH: %s", held, items)
	}
	events := answersEventsOf(t, items)
	if len(items) != 1 || total != 1 || len(events) != 1 || events[0] != f.keeperOpenMark {
		t.Errorf("the keeper's OPEN-only token reads %d items with total %d and answer events %v, want the OPEN answer %d alone",
			len(items), total, events, f.keeperOpenMark)
	}
}

// The browser and a token listing HUSH are positive controls for the token listing OPEN alone.
func TestAMemberWhoKeepsAPrivateProjectStillReadsItsAnswersAndMarks(t *testing.T) {
	t.Parallel()
	f := newAnswersAccessFixture(t)
	for name, read := range map[string]answersReader{
		"browser":                     answersBrowser(f.handler, answersKeeper),
		"token listing OPEN and HUSH": answersToken(f.handler, f.keeperBoth),
	} {
		items, total := answersAccessPage(t, read, answersAccessPath+"?limit=200")
		events := answersEventsOf(t, items)
		if joined, _ := json.Marshal(items); len(items) != 2 || total != 2 || !strings.Contains(string(joined), f.keeperHidden) {
			t.Errorf("the keeper's %s reads %d items with total %d, want both answers, the HUSH one among them: %s",
				name, len(items), total, items)
		}
		if !slices.Contains(events, f.keeperMark) || !slices.Contains(events, f.keeperOpenMark) {
			t.Errorf("the keeper's %s reads answer events %v, want %d and %d", name, events, f.keeperMark, f.keeperOpenMark)
		}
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

// HUSH rows fall between OPEN rows so a filter applied after paging leaves gaps.
func TestTheAnswersReadsCountAndPageOnlyTheRowsTheReaderSees(t *testing.T) {
	t.Parallel()
	f := newAnswersAccessFixture(t)
	leaver := answersBrowser(f.handler, answersLeaver)
	whole, total := answersAccessPage(t, leaver, answersAccessPath+"?limit=200")
	if total != 4 || len(whole) != 4 {
		t.Errorf("the leaver's whole read holds %d items with total %d, want the 4 of OPEN", len(whole), total)
	}
	for _, size := range []int{1, 2} {
		for offset := 0; offset <= len(whole); offset += size {
			page, pageTotal := answersAccessPage(t, leaver, answersAccessPath+"?limit="+strconv.Itoa(size)+"&offset="+strconv.Itoa(offset))
			if held := f.heldOfHidden(t, page); len(held) != 0 {
				t.Errorf("at limit %d offset %d the leaver reads %v of HUSH", size, offset, held)
			}
			got, _ := json.Marshal(page)
			want, _ := json.Marshal(whole[offset:min(offset+size, len(whole))])
			if string(got) != string(want) || pageTotal != total {
				t.Errorf("at limit %d offset %d the leaver reads %s with total %d, want %s with total %d",
					size, offset, got, pageTotal, want, total)
			}
		}
	}
}
