package api

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testwait"
)

type outsideRig struct {
	handler   http.Handler
	database  *store.Store
	documents *docs.Service
	settles   *clocktest.Fake
}

func newOutsideRig(t *testing.T) outsideRig {
	t.Helper()
	handler, database, documents, settles := newClosedSettlementHandler(t)
	return outsideRig{handler: handler, database: database, documents: documents, settles: settles}
}

func (rig outsideRig) settle(t *testing.T, document string) {
	t.Helper()
	settleNow(t, rig.documents, rig.database, document, rig.settles)
}

type outsideCaller struct{ person, session string }

func outsidePerson(login string) outsideCaller { return outsideCaller{person: login} }

func outsideSession(id string) outsideCaller { return outsideCaller{session: id} }

func (caller outsideCaller) actor() outsideActor {
	if caller.session != "" {
		return outsideActor{Kind: "session", ID: caller.session}
	}
	return outsideActor{Kind: "user", ID: caller.person}
}

func (caller outsideCaller) send(t testing.TB, handler http.Handler, method, target string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	if caller.session == "" {
		return dispatchRequest(t, handler, method, target, body, caller.person)
	}
	body = maps.Clone(body)
	if body == nil {
		body = map[string]any{}
	}
	body["actor"] = map[string]any{"kind": "session", "id": caller.session}
	return sessionRequest(t, handler, method, target, body)
}

func (caller outsideCaller) must(t testing.TB, handler http.Handler, method, target string, body map[string]any, status int) *httptest.ResponseRecorder {
	t.Helper()
	response := caller.send(t, handler, method, target, body)
	if response.Code != status {
		t.Fatalf("%s %s: status=%d body=%s, want %d", method, target, response.Code, response.Body.String(), status)
	}
	return response
}

func outsideRead[T any](t testing.TB, handler http.Handler, target string) T {
	t.Helper()
	return decodeBody[T](t, outsidePerson("alice").must(t, handler, http.MethodGet, target, nil, http.StatusOK))
}

type outsideActor struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type outsideOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

type outsideApprovalDocument struct {
	ArtifactID       string `json:"artifact_id"`
	Name             string `json:"name"`
	Version          int    `json:"version"`
	RequestedVersion int    `json:"requested_version"`
}

type outsideAsk struct {
	ID            string          `json:"id"`
	Kind          string          `json:"kind"`
	Author        outsideActor    `json:"author"`
	Question      string          `json:"question"`
	Options       []outsideOption `json:"options"`
	Multiple      bool            `json:"multiple"`
	Urgency       string          `json:"urgency"`
	State         string          `json:"state"`
	WaitingOn     string          `json:"waiting_on"`
	Ref           string          `json:"ref"`
	BlockID       string          `json:"block_id"`
	EditedAt      *string         `json:"edited_at"`
	OpenedEventID int64           `json:"opened_event_id"`
	Anchor        *struct {
		MarkID string `json:"mark_id"`
		Quote  string `json:"quote"`
	} `json:"anchor"`
	Answer *struct {
		User     string   `json:"user"`
		Selected []string `json:"selected"`
		Text     string   `json:"text"`
	} `json:"answer"`
	Approval *struct {
		Documents []outsideApprovalDocument `json:"documents"`
	} `json:"approval"`
	Thread *struct {
		Answers []struct {
			Text string `json:"text"`
		} `json:"answers"`
		Followers []struct {
			SessionID string `json:"session_id"`
		} `json:"followers"`
	} `json:"thread"`
}

func (ask outsideAsk) followers() []string {
	followers := []string{}
	if ask.Thread != nil {
		for _, follower := range ask.Thread.Followers {
			followers = append(followers, follower.SessionID)
		}
	}
	slices.Sort(followers)
	return followers
}

type outsideAskPage struct {
	Items []outsideAsk `json:"items"`
	Total int          `json:"total"`
}

func outsideAsksOf(t testing.TB, handler http.Handler, issue, state string) []outsideAsk {
	t.Helper()
	page := outsideRead[outsideAskPage](t, handler, "/api/v2/issues/"+issue+"/asks?limit=20&include=thread&state="+state)
	if len(page.Items) != page.Total {
		t.Fatalf("the %s asks of %s: %d items of a total of %d, want one page", state, issue, len(page.Items), page.Total)
	}
	return page.Items
}

func outsideAskAt(t testing.TB, handler http.Handler, id string) outsideAsk {
	t.Helper()
	return outsideRead[outsideAsk](t, handler, "/api/v2/asks/"+id+"?include=thread")
}

type outsideEvent struct {
	ID      int64        `json:"id"`
	Type    string       `json:"type"`
	Actor   outsideActor `json:"actor"`
	Payload struct {
		ID         string `json:"id"`
		BlockID    string `json:"block_id"`
		ArtifactID string `json:"artifact_id"`
		Reason     string `json:"reason"`
		Text       string `json:"text"`
		State      string `json:"state"`
		Version    any    `json:"version"`
	} `json:"payload"`
}

func outsideEventsOf(t testing.TB, handler http.Handler, issue string) []outsideEvent {
	t.Helper()
	return outsideRead[[]outsideEvent](t, handler, "/api/v1/issues/"+issue+"/events?limit=200")
}

func outsideEventsOfType(events []outsideEvent, eventType string) []outsideEvent {
	return slices.DeleteFunc(slices.Clone(events), func(event outsideEvent) bool { return event.Type != eventType })
}

func outsideEventLines(events []outsideEvent) []string {
	lines := make([]string, len(events))
	for index, event := range events {
		lines[index] = event.Type
		if event.Payload.BlockID != "" {
			lines[index] += " " + event.Payload.BlockID
		}
	}
	return lines
}

type outsideIssue struct {
	Key  string `json:"key"`
	Spec string `json:"primary_artifact_id"`
}

func createOutsideIssue(t testing.TB, handler http.Handler, project, title, spec string) outsideIssue {
	t.Helper()
	if project := outsidePerson("alice").send(t, handler, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": project, "name": project + " project"}); project.Code != http.StatusCreated && project.Code != http.StatusConflict {
		t.Fatalf("create the project: status=%d body=%s", project.Code, project.Body.String())
	}
	return decodeBody[outsideIssue](t, outsidePerson("alice").must(t, handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": title, "spec": spec, "force": true}, http.StatusCreated))
}

func outsideAskBlock(id, body string) string {
	return ":::ask{#" + id + "}\n" + body + "\n:::\n"
}

func outsideInsert(markdown string) map[string]any {
	return map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": markdown}}}
}

func requireOutsideRefusal(t testing.TB, what string, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	refusal := decodeBody[struct {
		Code string `json:"code"`
	}](t, response)
	if response.Code != status || refusal.Code != code {
		t.Fatalf("%s: status=%d body=%s, want %d %s", what, response.Code, response.Body.String(), status, code)
	}
}

func outsideAtOnce(t testing.TB, what string, sends ...func() *httptest.ResponseRecorder) []*httptest.ResponseRecorder {
	t.Helper()
	answers := make([]*httptest.ResponseRecorder, len(sends))
	start, done := make(chan struct{}), make(chan int, len(sends))
	for index, send := range sends {
		go func() {
			<-start
			answers[index] = send()
			done <- index
		}()
	}
	close(start)
	for range sends {
		testwait.Receive(t, what, done)
	}
	return answers
}

func outsideReferences(t testing.TB, handler http.Handler, ask outsideAsk, kinds string) []string {
	t.Helper()
	read := outsideRead[struct {
		Edges []struct {
			Kind string `json:"kind"`
			Node struct {
				Kind string `json:"kind"`
				ID   string `json:"id"`
			} `json:"node"`
		} `json:"edges"`
		UnknownKinds []string `json:"unknown_kinds"`
	}](t, handler, "/api/v1/references?"+url.Values{"from": {ask.Ref}, "kind": {kinds}}.Encode())
	if len(read.UnknownKinds) > 0 {
		t.Fatalf("the references read knows no kind %v", read.UnknownKinds)
	}
	edges := make([]string, len(read.Edges))
	for index, edge := range read.Edges {
		edges[index] = edge.Kind + " " + edge.Node.Kind + " " + edge.Node.ID
	}
	slices.Sort(edges)
	return edges
}

func outsideJSON(t testing.TB, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatalf("encode %T: %v", value, err)
	}
	return string(encoded)
}

func outsideNames(prefix string, count int) []string {
	names := make([]string, count)
	for index := range names {
		names[index] = fmt.Sprintf("%s-%02d", prefix, index)
	}
	return names
}

type outsideTextAsk struct {
	BlockID    string `json:"block_id"`
	State      string `json:"state"`
	AnsweredBy string `json:"answered_by"`
	Answer     string `json:"answer"`
}

type outsideText struct {
	Markdown string           `json:"markdown"`
	Asks     []outsideTextAsk `json:"asks"`
}

func outsideTextOf(t testing.TB, handler http.Handler, document string) outsideText {
	t.Helper()
	return outsideRead[outsideText](t, handler, "/api/v1/artifacts/"+document+"/text")
}

type askAtOdds struct {
	issue outsideIssue
	ask   outsideAsk
}

type asksAtOdds struct{ closedIssue, openRow, openNode askAtOdds }

func seedAsksAtOdds(t *testing.T, handler http.Handler, database *store.Store, project string) asksAtOdds {
	t.Helper()
	ask := func(title string) askAtOdds {
		issue := createOutsideIssue(t, handler, project, title, "A spec.\n")
		return askAtOdds{issue: issue, ask: decodeBody[outsideAsk](t, outsideSession("session-asks-at-odds").must(t, handler, http.MethodPost,
			"/api/v2/issues/"+issue.Key+"/asks", map[string]any{"question": title + "?"}, http.StatusCreated))}
	}
	seeded := asksAtOdds{
		closedIssue: ask("An open ask on a closed issue"),
		openRow:     ask("An ask open in its row and answered in its node"),
		openNode:    ask("An ask answered in its row and open in its node"),
	}
	outsidePerson("alice").must(t, handler, http.MethodPut, "/api/v2/asks/"+seeded.openNode.ask.ID+"/state",
		map[string]any{"state": "answered", "text": "Answered.", "expected_edited_at": nil}, http.StatusOK)
	seedExec(t, database, "the node's answer moved to an ask with an open row", `
		update graph_tuples set from_id = $2
		where from_kind = 'ask' and from_id = $1 and kind in ('answer_state', 'answer', 'answered_at', 'answered_by', 'selected')
	`, seeded.openNode.ask.ID, seeded.openRow.ask.ID)
	seedExec(t, database, "the issue closed under its open ask", `update issues set status = 'done', closed_at = now() where key = $1`, seeded.closedIssue.issue.Key)
	return seeded
}
