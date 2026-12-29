package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type eventLogRow struct {
	ID         int64   `json:"id"`
	Type       string  `json:"type"`
	IssueKey   *string `json:"issue_key"`
	ArtifactID *string `json:"artifact_id"`
	Project    string  `json:"project"`
}

func readEventLogPage(t *testing.T, handler http.Handler, query string) ([]eventLogRow, map[int64]json.RawMessage) {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log"+query, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/events/log%s: status=%d body=%s", query, response.Code, response.Body.String())
	}
	raw := decodeBody[[]json.RawMessage](t, response)
	rows := make([]eventLogRow, len(raw))
	byID := make(map[int64]json.RawMessage, len(raw))
	for index, event := range raw {
		if err := json.Unmarshal(event, &rows[index]); err != nil {
			t.Fatalf("decode event %s: %v", event, err)
		}
		byID[rows[index].ID] = event
	}
	return rows, byID
}

func readEventLogBehindHorizon(t *testing.T, handler http.Handler, database *store.Store, what string, holds func([]eventLogRow) bool) ([]eventLogRow, map[int64]json.RawMessage) {
	t.Helper()
	type page struct {
		rows []eventLogRow
		byID map[int64]json.RawMessage
	}
	read := awaitHorizonRead(t, database, what, func() page {
		rows, byID := readEventLogPage(t, handler, "")
		return page{rows: rows, byID: byID}
	}, func(read page) bool { return holds(read.rows) }, func(read page) string { return fmt.Sprintf("%+v", read.rows) })
	return read.rows, read.byID
}

func TestEventLogPagesEveryEventAcrossOwnersInIDOrder(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "CORE", "Logged issue", "A spec")
	response := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which path?",
		"actor":    sessionActor(),
	})
	if response.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", response.Code, response.Body.String())
	}
	ask := decodeBody[model.Ask](t, response)
	document := createProjectDocument(t, handler, "CORE", "Design notes", "# Design notes\n")

	owners := func(rows []eventLogRow) (sawProject, sawIssue, sawDocument bool) {
		for _, row := range rows {
			switch {
			case row.Type == "project.created" && row.IssueKey == nil && row.ArtifactID == nil && row.Project == "CORE":
				sawProject = true
			case row.IssueKey != nil && *row.IssueKey == issue.Key:
				sawIssue = true
			case row.Type == "artifact.created" && row.IssueKey == nil && row.ArtifactID != nil && *row.ArtifactID == document.ID:
				sawDocument = true
			}
		}
		return sawProject, sawIssue, sawDocument
	}
	rows, logged := readEventLogBehindHorizon(t, handler, database, "the event log, with the project's, the issue's and the document's events", func(rows []eventLogRow) bool {
		sawProject, sawIssue, sawDocument := owners(rows)
		return sawProject && sawIssue && sawDocument
	})
	for index, row := range rows {
		if index > 0 && row.ID <= rows[index-1].ID {
			t.Fatalf("event %d has id %d after id %d; want ascending ids", index, row.ID, rows[index-1].ID)
		}
		var fields struct {
			QuestionDocument    json.RawMessage `json:"question_document"`
			AskQuestionDocument json.RawMessage `json:"ask_question_document"`
		}
		if err := json.Unmarshal(logged[row.ID], &fields); err != nil {
			t.Fatalf("decode logged event %d: %v", row.ID, err)
		}
		if len(fields.QuestionDocument) != 0 || len(fields.AskQuestionDocument) != 0 {
			t.Fatalf("global event %d carries reader-specific fields: %s", row.ID, logged[row.ID])
		}
	}

	askDocument, err := json.Marshal(issue.PrimaryArtifactID)
	if err != nil {
		t.Fatalf("encode the spec's id: %v", err)
	}
	sawAsk := false
	for _, owner := range []string{"/api/v1/issues/" + issue.Key + "/events", "/api/v1/artifacts/" + document.ID + "/events"} {
		response := dispatchRequest(t, handler, http.MethodGet, owner, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", owner, response.Code, response.Body.String())
		}
		listed := decodeBody[[]json.RawMessage](t, response)
		if len(listed) == 0 {
			t.Fatalf("GET %s listed no events", owner)
		}
		for _, event := range listed {
			var row struct {
				eventLogRow
				Payload struct {
					ID json.RawMessage `json:"id"`
				} `json:"payload"`
			}
			if err := json.Unmarshal(event, &row); err != nil {
				t.Fatalf("decode %s event %s: %v", owner, event, err)
			}
			got, ok := logged[row.ID]
			if !ok {
				t.Fatalf("event %d is %s on %s and not in the event log", row.ID, event, owner)
			}
			readerOnly := ""
			if row.Type == "ask.opened" && string(row.Payload.ID) == `"`+ask.ID+`"` {
				readerOnly, sawAsk = `,"question_document":`+string(askDocument), true
			}
			if want := strings.TrimSuffix(string(got), "}") + readerOnly + "}"; string(event) != want {
				t.Fatalf("event %d is %s on %s, want %s: the event log's %s with the members its reader alone is answered", row.ID, event, owner, want, got)
			}
		}
	}
	if !sawAsk {
		t.Fatalf("GET /api/v1/issues/%s/events listed no ask.opened event of ask %s", issue.Key, ask.ID)
	}
}

func TestEventLogPagesByAfterWithoutGapOrRepeat(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "CORE", "Paged issue", "A spec")
	for index := range 3 {
		if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": fmt.Sprintf("comment %d", index),
		}, "alice"); response.Code != http.StatusCreated {
			t.Fatalf("create comment: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	createProjectDocument(t, handler, "CORE", "Paged notes", "# Paged notes\n")

	whole, _ := readEventLogBehindHorizon(t, handler, database, "the event log, at least 5 events to page", func(rows []eventLogRow) bool {
		return len(rows) >= 5
	})
	var paged []eventLogRow
	after := int64(0)
	for {
		page, _ := readEventLogPage(t, handler, fmt.Sprintf("?after=%d&limit=2", after))
		paged = append(paged, page...)
		if len(page) < 2 {
			break
		}
		after = page[len(page)-1].ID
	}
	if len(paged) != len(whole) {
		t.Fatalf("paged %d events, one page holds %d", len(paged), len(whole))
	}
	for index := range whole {
		if paged[index].ID != whole[index].ID {
			t.Fatalf("paged event %d has id %d; one page has %d there", index, paged[index].ID, whole[index].ID)
		}
	}

	from := whole[1].ID
	rest, _ := readEventLogPage(t, handler, fmt.Sprintf("?after=%d", from))
	if len(rest) != len(whole)-2 || rest[0].ID != whole[2].ID {
		t.Fatalf("after=%d answered %+v; want the events after it, starting at id %d", from, rest, whole[2].ID)
	}
}

func TestEventLogAnswersAnEventThatCommitsLateOnceAndInOrder(t *testing.T) {
	t.Parallel()
	for _, base := range []string{"/api/v1/events/log", "/api/v2/events"} {
		t.Run(base, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			handler, database, deps := newTestServer(t, testServerOptions{clock: fake})
			first := createPlainIssue(t, handler, "TEST")
			second := createPlainIssue(t, handler, "OTHER")
			low, high, commitLow := appendOutOfOrder(t, database, deps.Events, first, second)

			requireLateEventOnceInOrder(t, fake, handler, low, high, commitLow, func(after int64) string {
				return fmt.Sprintf("%s?after=%d&limit=1", base, after)
			}, func(response *httptest.ResponseRecorder) []int64 {
				var rows []eventLogRow
				if base == "/api/v2/events" {
					rows = decodeBody[logPage[eventLogRow]](t, response).Items
				} else {
					rows = decodeBody[[]eventLogRow](t, response)
				}
				var ids []int64
				for _, row := range rows {
					ids = append(ids, row.ID)
				}
				return ids
			})
		})
	}
}

func TestEventLogRefusesAnInvalidQuery(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	for _, query := range []string{"?after=-1", "?after=x", "?limit=0", "?limit=1001", "?limit=x"} {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log"+query, nil, "alice")
		if response.Code != http.StatusBadRequest {
			t.Fatalf("GET /api/v1/events/log%s: status=%d body=%s; want 400", query, response.Code, response.Body.String())
		}
		if code := decodeBody[map[string]any](t, response)["code"]; code != "INVALID_QUERY" {
			t.Fatalf("GET /api/v1/events/log%s: code=%v; want INVALID_QUERY", query, code)
		}
	}
}

func TestEventLogRefusesAnUnauthenticatedCallerAsTheLiveSocketDoes(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithStore(t)
	socket := dispatchRequest(t, handler, http.MethodGet, "/ws/live", nil, "")
	log := dispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log", nil, "")
	if socket.Code != http.StatusUnauthorized || log.Code != socket.Code || log.Body.String() != socket.Body.String() {
		t.Fatalf("anonymous event log: %d %s; the live socket answers %d %s", log.Code, log.Body.String(), socket.Code, socket.Body.String())
	}
	if response := sessionRequest(t, handler, http.MethodGet, "/api/v1/events/log", nil); response.Code != http.StatusOK {
		t.Fatalf("bearer event log: status=%d body=%s", response.Code, response.Body.String())
	}
}
