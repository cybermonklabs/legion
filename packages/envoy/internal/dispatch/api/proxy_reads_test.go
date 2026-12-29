package api

import (
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func checkInboxKeys(t *testing.T, row map[string]json.RawMessage, extras ...string) {
	t.Helper()
	keys := append([]string{"id", "issue_key", "artifact_id", "project", "kind", "created_at", "edited_at", "revision"}, extras...)
	for key := range row {
		if !slices.Contains(keys, key) {
			t.Errorf("Inbox keys exposed %q: %s", key, row[key])
		}
	}
	for _, key := range keys {
		if _, ok := row[key]; !ok {
			t.Errorf("Inbox keys omitted %q", key)
		}
	}
}

func TestInboxCanReadOnlyWaitingItemKeys(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	live := createInteractionIssue(t, handler, "LIVE", "Ready for release", "A release spec")
	off := createInteractionIssue(t, handler, "OFF", "Outside scope", "Another spec")
	const asker = "session-0123456789abcdef"
	request := requestApproval(t, handler, live.PrimaryArtifactID)
	question := openAskAs(t, handler, live.Key, asker, "Should the export ship?")
	graph := openAskAs(t, handler, live.Key, asker, "Owner proxy graph item: controller change")
	agentTurn := openAskAs(t, handler, live.Key, asker, "Still preparing")
	otherPerson := openAskAs(t, handler, live.Key, asker, "A question for Bob")
	otherProject := openAskAs(t, handler, off.Key, asker, "An off-project question")
	handAskOn(t, handler, otherPerson, "bob", "alice")
	requireTaken(t, "hand the turn to the agent", sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+live.Key+"/comments", map[string]any{
		"body": "I am still investigating.", "ask_id": agentTurn, "turn": "agent", "actor": sessionActor(),
	}), http.StatusCreated)
	closed := openAskAs(t, handler, live.Key, asker, "Already answered")
	requireTaken(t, "answer the closed question", dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+closed+"/answer",
		map[string]any{"selected": []string{"Yes"}}, "alice"), http.StatusOK)

	read := func(login, query string, wantIDs ...string) []map[string]json.RawMessage {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox"+query, nil, login)
		requireTaken(t, "read Inbox "+query+" as "+login, response, http.StatusOK)
		rows := decodeBody[[]map[string]json.RawMessage](t, response)
		got := make([]string, len(rows))
		for i, row := range rows {
			if err := json.Unmarshal(row["id"], &got[i]); err != nil {
				t.Fatalf("read Inbox id: %v", err)
			}
		}
		slices.Sort(got)
		slices.Sort(wantIDs)
		if !slices.Equal(got, wantIDs) {
			t.Errorf("%s as %s listed %v, want %v", query, login, got, wantIDs)
		}
		return rows
	}

	const filter = "?assignee=me&kind=ask&waiting_on=human&exclude_question_prefix=Owner+proxy+graph+item%3A+"
	for _, row := range read("alice", filter+"&exclude_project=OTHER&exclude_project=OFF&view=keys", question) {
		checkInboxKeys(t, row)
		if string(row["kind"]) != `"question"` || string(row["project"]) != `"LIVE"` ||
			string(row["issue_key"]) != strconv.Quote(live.Key) || string(row["artifact_id"]) != `null` ||
			string(row["edited_at"]) != `null` || len(row["created_at"]) == 0 || len(row["revision"]) == 0 {
			t.Errorf("Inbox keys must carry only the question's identity, revision, and arrival: %v", row)
		}
	}
	read("alice", filter+"&project=LIVE&project=OFF&view=keys", question, otherProject)
	read("alice", "?assignee=me&kind=ask&waiting_on=agent&project=LIVE&view=keys", agentTurn)
	for _, row := range read("alice", "?assignee=me&kind=approval&waiting_on=human&project=OFF&project=LIVE&view=keys", request.ID) {
		const version = `1`
		checkInboxKeys(t, row, "approval")
		if string(row["kind"]) != `"approval"` {
			t.Errorf("approval keys are not a body-free projection: %v", row)
		}
		var approval map[string]json.RawMessage
		if err := json.Unmarshal(row["approval"], &approval); err != nil {
			t.Errorf("decode approval keys: %v", err)
			continue
		}
		if len(approval) != 3 || string(approval["artifact_id"]) != strconv.Quote(live.PrimaryArtifactID) || string(approval["version"]) != version {
			t.Errorf("approval keys do not identify the requested version: %v", approval)
		}
		var documents []map[string]json.RawMessage
		if err := json.Unmarshal(approval["documents"], &documents); err != nil || len(documents) != 1 || len(documents[0]) != 3 ||
			string(documents[0]["artifact_id"]) != strconv.Quote(live.PrimaryArtifactID) ||
			string(documents[0]["version"]) != version || string(documents[0]["slug"]) != `"spec"` {
			t.Errorf("approval keys do not identify the requested document without opening it: %s", approval["documents"])
		}
	}
	for _, row := range read("alice", filter+"&project=LIVE", question) {
		if string(row["question"]) != `"Should the export ship?"` || len(row["thread"]) == 0 {
			t.Errorf("a filtered full read lost the question or thread: %v", row)
		}
		if len(row["approval_gate"]) != 0 {
			t.Errorf("a question-only read exposed an approval gate: %s", row["approval_gate"])
		}
	}
	for _, row := range read("alice", "?project=LIVE", request.ID, question, graph, agentTurn, otherPerson) {
		if string(row["id"]) == strconv.Quote(question) && len(row["approval_gate"]) == 0 {
			t.Errorf("the default read lost the question's approval gate: %v", row)
		}
	}
	read("bob", filter+"&project=LIVE&view=keys", otherPerson)
	read("alice", filter+"&project=OFF&view=keys", otherProject)

	read("alice", filter+"&project=LIVE&view=keys&confirm_empty=true", question)
	requireTaken(t, "answer the last scoped question", dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+question+"/answer",
		map[string]any{"selected": []string{"Yes"}}, "alice"), http.StatusOK)
	for _, view := range []string{"", "&view=keys"} {
		path := "/api/v1/inbox" + filter + "&project=LIVE" + view
		read("alice", filter+"&project=LIVE"+view)
		response := dispatchRequest(t, handler, http.MethodGet, path+"&confirm_empty=true", nil, "alice")
		requireTaken(t, "confirm the scoped Inbox is empty", response, http.StatusOK)
		var receipt struct {
			Status string `json:"status"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &receipt); err != nil || receipt.Status != "none_waiting" {
			t.Errorf("expected explicit empty receipt from %s, got %s", path, response.Body.String())
		}
	}
	for _, query := range []string{"kind=thread", "waiting_on=unknown", "view=unknown"} {
		requireTaken(t, "reject "+query, dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox?"+query, nil, "alice"), http.StatusBadRequest)
	}
}

func TestInboxKeysIdentifyProjectDocumentWithoutOpeningIt(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	createInteractionIssue(t, handler, "LIVE", "Set up the project", "Issue content")
	document := createProjectDocument(t, handler, "LIVE", "Release notes", "Unpublished notes")
	opened := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/asks", map[string]any{
		"question": "Can we publish these notes?", "actor": sessionActor(),
	})
	requireTaken(t, "open a project document question", opened, http.StatusCreated)
	ask := decodeBody[struct {
		ID            string `json:"id"`
		OpenedEventID int64  `json:"opened_event_id"`
	}](t, opened)
	response := dispatchRequest(t, handler, http.MethodGet,
		"/api/v1/inbox?assignee=me&kind=ask&waiting_on=human&project=LIVE&view=keys", nil, "alice")
	requireTaken(t, "list keys for a question on a project document", response, http.StatusOK)
	rows := decodeBody[[]map[string]json.RawMessage](t, response)
	if len(rows) != 1 {
		t.Fatalf("document question keys = %s, want one row", response.Body)
	}
	row := rows[0]
	checkInboxKeys(t, row, "artifact_slug")
	if string(row["id"]) != strconv.Quote(ask.ID) || string(row["issue_key"]) != `null` ||
		string(row["artifact_id"]) != strconv.Quote(document.ID) || string(row["artifact_slug"]) != `"release-notes"` {
		t.Errorf("document question keys = %s, want the ask ID and the owner document's ID and slug with no body", response.Body)
	}

	requireTaken(t, "change the project default after opening the document question",
		dispatchRequest(t, handler, http.MethodPut, "/api/v1/projects/LIVE/default-assignee",
			map[string]string{"assignee": "bob"}, "alice"), http.StatusOK)
	settleServed(t, served)
	if ask.OpenedEventID <= 0 {
		t.Fatalf("created document question has no event id: %s", opened.Body)
	}
	path := "/api/v2/events/" + strconv.FormatInt(ask.OpenedEventID, 10) + "?assignee=me&kind=ask&project=LIVE"
	detail := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
	requireTaken(t, "read the document question event as the original project default", detail, http.StatusOK)
	got := decodeBody[struct {
		Payload struct {
			ArtifactSlug string `json:"artifact_slug"`
		} `json:"payload"`
	}](t, detail)
	if got.Payload.ArtifactSlug != "release-notes" {
		t.Errorf("document question event has no document slug for the first wake: %s", detail.Body)
	}
	requireTaken(t, "exclude the new project default from the earlier turn",
		dispatchRequest(t, handler, http.MethodGet, path, nil, "bob"), http.StatusNotFound)
}

func TestEventLogMetadataAndScopedDetailPreserveAskRouting(t *testing.T) {
	t.Parallel()
	handler, _, _, served := newRegisteredTestServer(t, testServerOptions{})
	live := createInteractionIssue(t, handler, "LIVE", "Ready for release", "A release spec")
	request := requestApproval(t, handler, live.PrimaryArtifactID)
	const asker = "session-0123456789abcdef"
	question := openAskAs(t, handler, live.Key, asker, "The question with an answer")
	graph := openAskAs(t, handler, live.Key, asker, "Owner proxy graph item: controller change")
	agentTurn := openAskAs(t, handler, live.Key, asker, "First wait for Alice")
	requireTaken(t, "hand the question to the agent", sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+live.Key+"/comments", map[string]any{
		"body": "I am still investigating.", "ask_id": agentTurn, "turn": "agent", "actor": sessionActor(),
	}), http.StatusCreated)
	requireTaken(t, "edit the question while it waits on the agent", sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+agentTurn,
		map[string]any{"question": "Still waiting on the agent", "actor": sessionActor()}), http.StatusOK)
	requireTaken(t, "answer approval", dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+request.ID+"/answer",
		map[string]any{"selected": []string{"Approve"}}, "alice"), http.StatusOK)
	requireTaken(t, "answer question", dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+question+"/answer",
		map[string]any{"selected": []string{"Yes"}}, "alice"), http.StatusOK)
	closed := openAskAs(t, handler, live.Key, asker, "Closed by the asker")
	requireTaken(t, "retract open question", sessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+closed+"/resolve",
		map[string]any{"kind": "retracted", "reason": "No longer needed", "actor": sessionActor()}), http.StatusOK)
	requireTaken(t, "reassign the issue after all turns", dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+live.Key,
		map[string]any{"assignee": "bob"}, "alice"), http.StatusOK)
	settleServed(t, served)

	full := dispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log", nil, "alice")
	requireTaken(t, "read the default event log", full, http.StatusOK)
	events := decodeBody[[]model.Event](t, full)
	metadata := dispatchRequest(t, handler, http.MethodGet, "/api/v1/events/log?view=ids", nil, "alice")
	requireTaken(t, "read event ids without opening bodies", metadata, http.StatusOK)
	ids := decodeBody[[]map[string]json.RawMessage](t, metadata)
	if len(ids) != len(events) {
		t.Fatalf("metadata listed %d events, want the same %d as the default feed", len(ids), len(events))
	}
	for i, row := range ids {
		if string(row["id"]) != strconv.FormatInt(events[i].ID, 10) || string(row["type"]) != strconv.Quote(events[i].Type) {
			t.Errorf("metadata row %d does not identify the event at the same log position: %v", i, row)
		}
		for key := range row {
			if key != "id" && key != "type" && key != "kind" && key != "project" {
				t.Errorf("metadata row %d exposes %q", i, key)
			}
		}
		if events[i].Type == "issue.created" {
			if len(row) != 2 {
				t.Errorf("non-ask event exposes more than its id and type: %v", row)
			}
			path := "/api/v2/events/" + strconv.FormatInt(events[i].ID, 10) + "?assignee=me&kind=ask"
			requireTaken(t, "exclude non-ask event detail", dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"), http.StatusNotFound)
		}
	}
	for _, item := range []struct {
		ask, event, queryKind, wireKind, question string
	}{
		{question, "ask.opened", "ask", "question", "The question with an answer"},
		{question, "ask.answered", "ask", "question", "The question with an answer"},
		{request.ID, "ask.answered", "approval", "approval", "Approve spec.md (version 1)?"},
		{closed, "ask.resolved", "ask", "question", "Closed by the asker"},
		{graph, "ask.opened", "ask", "question", "Owner proxy graph item: controller change"},
	} {
		position := slices.IndexFunc(events, func(event model.Event) bool {
			payload, _ := event.Payload.(map[string]any)
			return event.Type == item.event && payload["id"] == item.ask
		})
		if position < 0 {
			t.Fatalf("the default log is missing %s for %s", item.event, item.ask)
		}
		event := events[position]
		row := ids[position]
		if string(row["kind"]) != strconv.Quote(item.wireKind) || string(row["project"]) != `"LIVE"` {
			t.Errorf("metadata for %s / %s cannot scope the detail: %v", item.event, item.wireKind, row)
		}
		path := "/api/v2/events/" + strconv.FormatInt(event.ID, 10)
		filter := "?assignee=me&kind=" + item.queryKind
		accepted := dispatchRequest(t, handler, http.MethodGet, path+filter+"&project=OFF&project=LIVE", nil, "alice")
		requireTaken(t, "read the event routed to Alice before the issue was reassigned", accepted, http.StatusOK)
		if got := decodeBody[model.Event](t, accepted); got.ID != event.ID ||
			!strings.Contains(accepted.Body.String(), strconv.Quote(item.question)) {
			t.Errorf("event detail does not match the requested id and body: %s", accepted.Body)
		}
		if item.queryKind == "approval" {
			detail := decodeBody[struct {
				Payload struct {
					Approval struct {
						Documents []struct {
							ID   string `json:"artifact_id"`
							Slug string `json:"slug"`
						} `json:"documents"`
					} `json:"approval"`
				} `json:"payload"`
			}](t, accepted)
			docs := detail.Payload.Approval.Documents
			if len(docs) != 1 || docs[0].ID != live.PrimaryArtifactID || docs[0].Slug != "spec" {
				t.Errorf("approval event does not identify its document by slug: %s", accepted.Body)
			}
		}
		wrongKind := "approval"
		if item.queryKind == "approval" {
			wrongKind = "ask"
		}
		for _, wrong := range []struct{ login, query string }{
			{"bob", filter},
			{"alice", filter + "&project=OFF"},
			{"alice", filter + "&exclude_project=OFF&exclude_project=LIVE"},
			{"alice", "?assignee=me&kind=" + wrongKind},
		} {
			requireTaken(t, "refuse event detail outside its scope", dispatchRequest(t, handler, http.MethodGet, path+wrong.query, nil, wrong.login), http.StatusNotFound)
		}
		if item.ask == graph {
			requireTaken(t, "exclude asks with the graph question prefix", dispatchRequest(t, handler, http.MethodGet,
				path+filter+"&exclude_question_prefix=Owner+proxy+graph+item%3A+", nil, "alice"), http.StatusNotFound)
		}
	}

	position := slices.IndexFunc(events, func(event model.Event) bool {
		payload, _ := event.Payload.(map[string]any)
		return event.Type == "ask.edited" && payload["id"] == agentTurn
	})
	if position < 0 {
		t.Fatalf("the default log is missing the edit on the agent's turn for %s", agentTurn)
	}
	path := "/api/v2/events/" + strconv.FormatInt(events[position].ID, 10)
	requireTaken(t, "keep edits that waited on agents out of the person's feed",
		dispatchRequest(t, handler, http.MethodGet, path+"?assignee=me&kind=ask", nil, "alice"), http.StatusNotFound)
	for _, query := range []string{"", "?assignee=bob&kind=ask", "?assignee=me&kind=unknown"} {
		requireTaken(t, "reject absent or unknown scope "+query,
			dispatchRequest(t, handler, http.MethodGet, path+query, nil, "alice"), http.StatusBadRequest)
	}
	requireTaken(t, "reject unknown event log view", dispatchRequest(t, handler, http.MethodGet,
		"/api/v1/events/log?view=unknown", nil, "alice"), http.StatusBadRequest)
	after := "/api/v1/events/log?view=ids&after=" + strconv.FormatInt(events[len(events)-1].ID, 10)
	empty := dispatchRequest(t, handler, http.MethodGet, after, nil, "alice")
	requireTaken(t, "read ids after the last visible event", empty, http.StatusOK)
	if strings.TrimSpace(empty.Body.String()) != "[]" {
		t.Errorf("metadata after the head = %s, want []", empty.Body)
	}
}
