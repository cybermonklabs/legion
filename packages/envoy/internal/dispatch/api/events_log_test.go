package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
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

func TestEventLogsKeepHiddenProjectsOutOfPresentAndPastPages(t *testing.T) {
	t.Parallel()
	rig := newPrivateProjectRig(t, testServerOptions{})
	after := eventHead(t, rig.database)
	visible := rig.issue(t, brokerTestProject, "Visible log history", nil)
	hidden := rig.issue(t, privateTestProject, "Hidden log history", nil)
	document := createProjectDocument(t, rig.handler, privateTestProject, "Hidden document history", "Private document words.")
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	records := []model.Event{
		{
			Type: model.PlanRecordedEventType, Actor: model.Actor{Kind: "session", ID: legionDaemonSessionOf(hidden)},
			Payload: model.PlanRecordedEventPayload{
				PlanRecord: model.PlanRecord{ID: "840ac691-2a06-4a34-8b1f-c855040fd621", Issue: hidden, Generation: 1, Source: "default", ArtifactID: &document.ID},
				Changed:    []string{"issue", "generation", "source"},
			},
		},
		{
			Type: model.StepRecordedEventType, Actor: model.Actor{Kind: "session", ID: legionDaemonSessionOf(hidden)},
			Payload: model.StepRecordedEventPayload{
				StepRecord: model.StepRecord{
					ID: "ecc45d22-b37c-442f-88dd-dd6755108788", Issue: hidden, Task: "default", Step: 1, Kind: "step", Role: "implementer",
					Session: legionDaemonSessionOf(hidden), RatingReason: new("Keep this unrelated record detail."),
				},
				Changed: []string{"issue", "role"},
			},
		},
	}
	for i := range records {
		records[i], err = rig.deps.Events.Append(t.Context(), tx, records[i])
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	type recordRow struct {
		ID      int64           `json:"id"`
		Actor   model.Actor     `json:"actor"`
		Payload json.RawMessage `json:"payload"`
	}
	storedRecords := func() []recordRow {
		t.Helper()
		stored := make([]recordRow, len(records))
		for i, record := range records {
			var actor []byte
			if err := rig.database.Pool.QueryRow(t.Context(), `select id, actor, payload::text from events where id = $1`,
				record.ID).Scan(&stored[i].ID, &actor, &stored[i].Payload); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal(actor, &stored[i].Actor); err != nil {
				t.Fatal(err)
			}
		}
		return stored
	}
	before := storedRecords()
	child := rig.issue(t, privateTestProject, "Hidden child history", nil)
	requireTaken(t, "link the private child to the visible parent",
		rig.asPerson(t, http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"parent": visible}), http.StatusOK)
	marker := rig.issue(t, brokerTestProject, "Visible log horizon", nil)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	seedMember(t, rig.database, rig.deps, "restricted-event-reader@example.com", "restricted", brokerTestProject)
	settleServed(t, rig.served)
	cut := databaseCut(t, rig.database)
	rig.makePrivate(t)
	awaitDatabasePast(t, rig.database, cut.Time())
	later := rig.issue(t, brokerTestProject, "Visible history after the cut", nil)
	settleServed(t, rig.served)
	readers := []struct {
		name   string
		get    func(string) *httptest.ResponseRecorder
		inside bool
	}{
		{"project owner", func(path string) *httptest.ResponseRecorder {
			return rig.asPerson(t, http.MethodGet, path, nil)
		}, true},
		{"full outsider", func(path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
		}, false},
		{"project credential", func(path string) *httptest.ResponseRecorder {
			return rig.send(t, scopedToken, http.MethodGet, path, nil)
		}, false},
		{"restricted member", func(path string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "restricted-event-reader@example.com")
		}, false},
	}
	for _, route := range []struct {
		path string
		past bool
	}{{"/api/v1/events/log", false}, {"/api/v2/events", false}, {"/api/v1/events/log", true}} {
		for _, reader := range readers {
			name := fmt.Sprintf("%s past=%t %s", route.path, route.past, reader.name)
			t.Run(name, func(t *testing.T) {
				path := fmt.Sprintf("%s?after=%d&limit=1000", route.path, after)
				if route.past {
					path = withAsOf(t, path, cut)
				}
				response := reader.get(path)
				requireTaken(t, "read the protected event log", response, http.StatusOK)
				var events []eventLogRow
				if route.path == "/api/v2/events" {
					events = decodeBody[struct {
						Items []eventLogRow `json:"items"`
					}](t, response).Items
				} else {
					events = decodeBody[[]eventLogRow](t, response)
				}
				issues := map[string]bool{}
				sawDocument, sawChild := false, false
				for _, event := range events {
					if event.IssueKey != nil {
						issues[*event.IssueKey] = true
					}
					sawDocument = sawDocument || event.ArtifactID != nil && *event.ArtifactID == document.ID
					if event.Type == "child.added" {
						sawChild = true
						if event.IssueKey == nil || *event.IssueKey != visible || event.Project != brokerTestProject {
							t.Fatalf("child event lost its visible parent owner: %+v", event)
						}
					}
				}
				if !issues[visible] || !issues[marker] || issues[later] == route.past {
					t.Fatalf("visible events or cut differ: issues=%v past=%t body=%s", issues, route.past, response.Body)
				}
				if issues[hidden] != reader.inside || issues[child] != reader.inside || sawDocument != reader.inside || sawChild != reader.inside {
					t.Fatalf("project visibility differs: private issue=%t child=%t document=%t child event=%t inside=%t body=%s",
						issues[hidden], issues[child], sawDocument, sawChild, reader.inside, response.Body)
				}
				var recordRows []recordRow
				if route.path == "/api/v2/events" {
					recordRows = decodeBody[struct {
						Items []recordRow `json:"items"`
					}](t, response).Items
				} else {
					recordRows = decodeBody[[]recordRow](t, response)
				}
				for _, record := range before {
					found := false
					for _, event := range recordRows {
						if event.ID != record.ID {
							continue
						}
						found = true
						var fields, original map[string]any
						if err := json.Unmarshal(event.Payload, &fields); err != nil {
							t.Fatalf("decode projected record %d payload %s: %v", event.ID, event.Payload, err)
						}
						if err := json.Unmarshal(record.Payload, &original); err != nil {
							t.Fatal(err)
						}
						if reader.inside {
							if !event.Actor.SameAs(record.Actor) || !reflect.DeepEqual(fields, original) {
								t.Fatalf("authorized reader lost record identity or payload: %+v payload=%s want=%s", event.Actor, event.Payload, record.Payload)
							}
<<<<<<< 05a4f6ee
						} else {
							if _, named := fields["issue"]; named || event.Actor.ID != contracts.DispatchHiddenWorkflowActorID || event.Actor.Kind != "system" {
								t.Fatalf("visible record disclosed hidden identities: actor=%+v payload=%s", event.Actor, event.Payload)
							}
							delete(original, "issue")
							if !reflect.DeepEqual(fields, original) {
								t.Fatalf("record projection changed unrelated fields: %s want=%s", event.Payload, record.Payload)
							}
||||||| d853902591c6066fe414bd7f2036c97f2a665487
						} else {
							if _, named := fields["issue"]; named || event.Actor.ID != "" || event.Actor.Kind != "session" {
								t.Fatalf("visible record disclosed hidden identities: actor=%+v payload=%s", event.Actor, event.Payload)
							}
							delete(original, "issue")
							if !reflect.DeepEqual(fields, original) {
								t.Fatalf("record projection changed unrelated fields: %s want=%s", event.Payload, record.Payload)
							}
=======
>>>>>>> origin/legion/i19-e812
						}
					}
					if found != reader.inside {
						t.Fatalf("private issue record %d visible=%t, want %t: %s", record.ID, found, reader.inside, response.Body)
					}
				}
				if !reader.inside {
					for _, secret := range []string{hidden, child, document.ID, "Hidden document history", "Private document words."} {
						if strings.Contains(response.Body.String(), secret) {
							t.Fatalf("event page disclosed %q: %s", secret, response.Body)
						}
					}
				}
				if route.past && response.Header().Get(contracts.DispatchAsOfHeader) != cut.String() {
					t.Fatalf("historical event page has no cut header: %v", response.Header())
				}
			})
		}
	}
	for _, version := range []string{"v1", "v2"} {
		for _, reader := range readers {
			t.Run(version+" document "+reader.name, func(t *testing.T) {
				path := "/api/" + version + "/artifacts/" + document.ID + "/events"
				response := reader.get(path)
				if reader.inside {
					requireTaken(t, "read the private document's event history", response, http.StatusOK)
					if !strings.Contains(response.Body.String(), "artifact.created") {
						t.Fatalf("document history lost its creation event: %s", response.Body)
					}
					return
				}
				missing := reader.get("/api/" + version + "/artifacts/00000000-0000-4000-8000-0000000000ff/events")
				if response.Code != http.StatusNotFound || missing.Code != response.Code ||
					decodeBody[errorBody](t, response).Code != decodeBody[errorBody](t, missing).Code {
					t.Fatalf("hidden document differs from missing: hidden=%d %s missing=%d %s",
						response.Code, response.Body, missing.Code, missing.Body)
				}
			})
		}
	}
	for i, record := range storedRecords() {
		if !record.Actor.SameAs(before[i].Actor) || string(record.Payload) != string(before[i].Payload) {
			t.Fatalf("event projection rewrote stored history: %+v payload=%s before=%s", record.Actor, record.Payload, before[i].Payload)
		}
	}
}

func TestEventLogUsesPersonPartiesNotTheAddressedSession(t *testing.T) {
	t.Parallel()
	listener := newRoleRouteListener(t)
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.server.URL})
	const recipient = "event-party-recipient"
	const words = "An unplaced conversation's party-owned words."
	seedExec(t, rig.database, "an unplaced shared recipient", `insert into agent_sessions (id, person) values ($1, null)`, recipient)
	id := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/agents/"+recipient+"/messages", map[string]any{
		"body": words, "delivery": "btw",
	}))
	seedMember(t, rig.database, rig.deps, "alice", "restricted", brokerTestProject)
	seedMember(t, rig.database, rig.deps, "bob", "restricted", brokerTestProject)
	settleServed(t, rig.served)
	for _, person := range []string{"alice", "bob", ""} {
		ctx := store.WithViewer(t.Context(), store.Viewer{Person: person, Sees: []string{brokerTestProject}})
		var role string
		var count int
		err := rig.served.deps.Store.Pool.QueryRow(ctx, `
			select current_user::text, count(*) from events
			where type = 'message.created' and payload ->> 'id' = $1
		`, id).Scan(&role, &count)
		want := 0
		if person == "alice" {
			want = 1
		}
		if err != nil || role != store.RequestRole || count != want {
			t.Fatalf("raw event party %q: role=%q count=%d error=%v, want %s and %d", person, role, count, err, store.RequestRole, want)
		}
	}
	for _, path := range []string{"/api/v1/events/log", "/api/v2/events"} {
		for _, person := range []string{"alice", "bob"} {
			response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, person)
			requireTaken(t, "read the party-owned event log", response, http.StatusOK)
			if visible := strings.Contains(response.Body.String(), words); visible != (person == "alice") {
				t.Fatalf("%s as %s: party event visible=%t: %s", path, person, visible, response.Body)
			}
			if person == "bob" && strings.Contains(response.Body.String(), id) {
				t.Fatalf("nonparty event log disclosed the message id: %s", response.Body)
			}
		}
	}
}
