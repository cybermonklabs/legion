package api

import (
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func handAskTo(t *testing.T, handler http.Handler, askID, askedOf, login string) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPut, "/api/v1/asks/"+askID+"/asked-of",
		map[string]any{"asked_of": askedOf}, login)
}

func handAskOn(t *testing.T, handler http.Handler, askID, askedOf, login string) model.Ask {
	t.Helper()
	moved := handAskTo(t, handler, askID, askedOf, login)
	if moved.Code != http.StatusOK {
		t.Fatalf("hand ask %s to %q: status=%d body=%s", askID, askedOf, moved.Code, moved.Body.String())
	}
	return decodeBody[model.Ask](t, moved)
}

func askedOfColumns(t *testing.T, database *store.Store, askID string) (askedOf, askedOfBy *string, askedOfAt *time.Time) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select asked_of, asked_of_by, asked_of_at from asks where id = $1
	`, askID).Scan(&askedOf, &askedOfBy, &askedOfAt); err != nil {
		t.Fatalf("read the asked_of columns of %s: %v", askID, err)
	}
	return askedOf, askedOfBy, askedOfAt
}

func askedOfPerson(t *testing.T, handler http.Handler, askID string) (waitingOn string, askedOf *string) {
	t.Helper()
	ask := readBlockAsk(t, handler, askID)
	return ask.WaitingOnPerson, ask.AskedOf
}

func askEventPayloads(t *testing.T, database *store.Store, issueKey string) map[string][]map[string]json.RawMessage {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select type, payload from events where issue_key = $1 and type like 'ask.%' order by seq
	`, issueKey)
	if err != nil {
		t.Fatalf("read the ask events of %s: %v", issueKey, err)
	}
	defer rows.Close()
	payloads := map[string][]map[string]json.RawMessage{}
	for rows.Next() {
		var eventType string
		var raw []byte
		if err := rows.Scan(&eventType, &raw); err != nil {
			t.Fatalf("scan an ask event of %s: %v", issueKey, err)
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatalf("decode the %s payload of %s: %v", eventType, issueKey, err)
		}
		payloads[eventType] = append(payloads[eventType], payload)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the ask events of %s: %v", issueKey, err)
	}
	return payloads
}

func TestAskAskedOf(t *testing.T) {
	t.Parallel()
	t.Run("the shared agent bearer and an anonymous caller are refused", func(t *testing.T) {
		handler, database := newTestHandlerWithStore(t)
		issue := createInteractionIssue(t, handler, "SCOPE", "Who may hand an ask on", "A spec")
		askID := createIssueAsk(t, handler, issue.Key, "Which transport?")
		target := "/api/v1/asks/" + askID + "/asked-of"

		bearer := sessionRequest(t, handler, http.MethodPut, target, map[string]any{"asked_of": "bob"})
		if bearer.Code != http.StatusForbidden || !strings.Contains(bearer.Body.String(), `"code":"`+apicode.OAuthScopeRequired.V1Name()+`"`) {
			t.Fatalf("the deployment's shared bearer: status=%d body=%s, want 403 %s",
				bearer.Code, bearer.Body.String(), apicode.OAuthScopeRequired.V1Name())
		}
		if anonymous := handAskTo(t, handler, askID, "bob", ""); anonymous.Code != http.StatusUnauthorized {
			t.Fatalf("an anonymous caller: status=%d body=%s, want 401", anonymous.Code, anonymous.Body.String())
		}
		askedOf, by, at := askedOfColumns(t, database, askID)
		if askedOf != nil || by != nil || at != nil {
			t.Fatalf("the refused ask holds asked_of=%v asked_of_by=%v asked_of_at=%v, want all three empty", askedOf, by, at)
		}
	})

	t.Run("a person-scoped caller moves the ask and the login is canonical", func(t *testing.T) {
		handler, database := newTestHandlerWithStore(t)
		seedPeople(t, database, "bob@example.com")
		issue := createInteractionIssue(t, handler, "MOVE", "A question for somebody else", "A spec")
		askID := createIssueAsk(t, handler, issue.Key, "Which transport?")
		token := personalTokenHolding(t, database, model.ScopePerson)

		moved := agentRequest(t, handler, http.MethodPut, "/api/v1/asks/"+askID+"/asked-of",
			map[string]any{"asked_of": "  BoB@Example.COM  "}, token)
		if moved.Code != http.StatusOK {
			t.Fatalf("hand the ask on with a person's token: status=%d body=%s", moved.Code, moved.Body.String())
		}
		answered := decodeBody[model.Ask](t, moved)
		if answered.AskedOf == nil || *answered.AskedOf != "bob@example.com" ||
			answered.AskedOfBy == nil || *answered.AskedOfBy != "alice" || answered.AskedOfAt == nil {
			t.Fatalf("the hand-on answered asked_of=%v asked_of_by=%v asked_of_at=%v, want bob@example.com handed on by alice",
				answered.AskedOf, answered.AskedOfBy, answered.AskedOfAt)
		}
		askedOf, by, at := askedOfColumns(t, database, askID)
		if askedOf == nil || *askedOf != "bob@example.com" || by == nil || *by != "alice" || at == nil {
			t.Fatalf("the row holds asked_of=%v asked_of_by=%v asked_of_at=%v, want the canonical login handed on by alice", askedOf, by, at)
		}
		if waits, stored := askedOfPerson(t, handler, askID); waits != "bob@example.com" || stored == nil || *stored != "bob@example.com" {
			t.Fatalf("the ask read waits on %q with asked_of %v, want bob@example.com both", waits, stored)
		}
	})

	t.Run("the answer says whom the ask waits on, after a hand-on and after a hand-back", func(t *testing.T) {
		handler, _ := newTestHandlerWithStore(t)
		issue := createInteractionIssue(t, handler, "ANSWER", "A question handed to and fro", "A spec")
		askID := createIssueAsk(t, handler, issue.Key, "Which transport?")

		handedOn := handAskOn(t, handler, askID, "bob", "alice")
		if handedOn.WaitingOnPerson != "bob" || handedOn.WaitingOn != "human" {
			t.Fatalf("the hand-on answered waiting_on_person=%q waiting_on=%q, want bob and human",
				handedOn.WaitingOnPerson, handedOn.WaitingOn)
		}
		handedBack := handAskOn(t, handler, askID, "alice", "alice")
		if handedBack.AskedOf != nil || handedBack.WaitingOnPerson != "alice" || handedBack.WaitingOn != "human" {
			t.Fatalf("the hand-back answered asked_of=%v waiting_on_person=%q waiting_on=%q, want nothing stored and alice",
				handedBack.AskedOf, handedBack.WaitingOnPerson, handedBack.WaitingOn)
		}
	})

	t.Run("a body naming nobody is refused", func(t *testing.T) {
		handler, database := newTestHandlerWithStore(t)
		issue := createInteractionIssue(t, handler, "EMPTY", "A question handed to nobody", "A spec")
		askID := createIssueAsk(t, handler, issue.Key, "Which transport?")
		target := "/api/v1/asks/" + askID + "/asked-of"

		for _, body := range []map[string]any{{}, {"asked_of": nil}, {"asked_of": ""}} {
			refused := dispatchRequest(t, handler, http.MethodPut, target, body, "alice")
			if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"code":"INVALID_ASK"`) {
				t.Fatalf("hand the ask on with %v: status=%d body=%s, want 400 INVALID_ASK",
					body, refused.Code, refused.Body.String())
			}
		}
		if askedOf, by, at := askedOfColumns(t, database, askID); askedOf != nil || by != nil || at != nil {
			t.Fatalf("the refused ask holds asked_of=%v asked_of_by=%v asked_of_at=%v, want all three empty", askedOf, by, at)
		}
	})

	t.Run("a login nobody has signed in with is refused", func(t *testing.T) {
		handler, database := newTestHandlerWithStore(t)
		issue := createInteractionIssue(t, handler, "UNKNOWN", "A question for a stranger", "A spec")
		askID := createIssueAsk(t, handler, issue.Key, "Which transport?")

		refused := handAskTo(t, handler, askID, "mallory@example.com", "alice")
		if refused.Code != http.StatusBadRequest || !strings.Contains(refused.Body.String(), `"code":"ASSIGNEE_NOT_ALLOWED"`) {
			t.Fatalf("hand the ask to a stranger: status=%d body=%s, want 400 ASSIGNEE_NOT_ALLOWED",
				refused.Code, refused.Body.String())
		}
		if askedOf, _, _ := askedOfColumns(t, database, askID); askedOf != nil {
			t.Fatalf("the refused ask holds asked_of %q, want none", *askedOf)
		}
	})

	t.Run("a create names its recipient without hand-on attribution", func(t *testing.T) {
		handler, database := newTestHandlerWithStore(t)
		issue := createInteractionIssue(t, handler, "CREATE", "An ask names a recipient", "A spec")
		document := createProjectDocument(t, handler, "CREATE", "Design notes", "# Design notes\n")

		for _, target := range []string{
			"/api/v1/issues/" + issue.Key + "/asks",
			"/api/v1/artifacts/" + document.ID + "/asks",
		} {
			created := sessionRequest(t, handler, http.MethodPost, target, map[string]any{
				"question": "Who decides?", "asked_of": "bob", "actor": sessionActor(),
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("create an ask on %s naming asked_of: status=%d body=%s, want 201",
					target, created.Code, created.Body.String())
			}
			id := decodeBody[struct {
				ID string `json:"id"`
			}](t, created).ID
			if id == "" {
				t.Fatalf("create an ask on %s naming asked_of: the answer names no id: %s", target, created.Body.String())
			}
			askedOf, askedOfBy, askedOfAt := askedOfColumns(t, database, id)
			if askedOf == nil || *askedOf != "bob" || askedOfBy != nil || askedOfAt != nil {
				t.Fatalf("the ask created on %s holds asked_of=%v asked_of_by=%v asked_of_at=%v, want bob without hand-on attribution",
					target, askedOf, askedOfBy, askedOfAt)
			}
		}
		opened := createIssueAsk(t, handler, issue.Key, "Which transport?")
		ask := readBlockAsk(t, handler, opened)
		if ask.AskedOf != nil || ask.AskedOfBy != nil || ask.AskedOfAt != nil {
			t.Fatalf("the opened ask holds asked_of=%v asked_of_by=%v asked_of_at=%v, want all three empty",
				ask.AskedOf, ask.AskedOfBy, ask.AskedOfAt)
		}
	})

	t.Run("an empty field follows the issue assignee and a filled one does not", func(t *testing.T) {
		handler, database := newTestHandlerWithStore(t)
		seedPeople(t, database, "carol")
		issue := createInteractionIssue(t, handler, "FOLLOW", "A question that follows its issue", "A spec")
		askID := createIssueAsk(t, handler, issue.Key, "Which transport?")

		if waits, askedOf := askedOfPerson(t, handler, askID); waits != "alice" || askedOf != nil {
			t.Fatalf("the new ask waits on %q with asked_of %v, want its issue's assignee and no stored person", waits, askedOf)
		}
		reassign := func(login string) {
			t.Helper()
			moved := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
				map[string]any{"assignee": login}, "alice")
			if moved.Code != http.StatusOK {
				t.Fatalf("assign %s to %q: status=%d body=%s", issue.Key, login, moved.Code, moved.Body.String())
			}
		}
		reassign("bob")
		if waits, askedOf := askedOfPerson(t, handler, askID); waits != "bob" || askedOf != nil {
			t.Fatalf("after the reassignment the ask waits on %q with asked_of %v, want bob and no stored person", waits, askedOf)
		}

		handAskOn(t, handler, askID, "alice", "bob")
		reassign("carol")
		if waits, askedOf := askedOfPerson(t, handler, askID); waits != "alice" || askedOf == nil || *askedOf != "alice" {
			t.Fatalf("the handed-on ask waits on %q with asked_of %v after its issue moved, want alice both", waits, askedOf)
		}

		handAskOn(t, handler, askID, "carol", "alice")
		if waits, askedOf := askedOfPerson(t, handler, askID); waits != "carol" || askedOf != nil {
			t.Fatalf("handed to the issue's own assignee the ask waits on %q with asked_of %v, want carol and no stored person", waits, askedOf)
		}
		if _, by, at := askedOfColumns(t, database, askID); by == nil || *by != "alice" || at == nil {
			t.Fatalf("the emptied field records asked_of_by=%v asked_of_at=%v, want the person who handed it back", by, at)
		}
	})

	t.Run("a document ask is handed on and refused nothing", func(t *testing.T) {
		handler, _ := newTestHandlerWithStore(t)
		if created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
			"key": "DOCS", "name": "Docs",
		}, "alice"); created.Code != http.StatusCreated {
			t.Fatalf("create the DOCS project: status=%d body=%s", created.Code, created.Body.String())
		}
		document := createProjectDocument(t, handler, "DOCS", "Design notes", "# Design notes\n")
		askID := createSnoozeAsk(t, handler, "/api/v1/artifacts/"+document.ID+"/asks", "Document question")

		moved := handAskOn(t, handler, askID, "bob", "alice")
		if moved.AskedOf == nil || *moved.AskedOf != "bob" || moved.IssueKey != nil {
			t.Fatalf("the handed-on document ask = %#v, want bob on an ask with no issue", moved)
		}
		if waits, askedOf := askedOfPerson(t, handler, askID); waits != "bob" || askedOf == nil || *askedOf != "bob" {
			t.Fatalf("the document ask waits on %q with asked_of %v, want bob both", waits, askedOf)
		}
	})

	t.Run("an answered ask is refused", func(t *testing.T) {
		handler, _ := newTestHandlerWithStore(t)
		issue := createInteractionIssue(t, handler, "SETTLED", "An answered question", "A spec")
		askID := createIssueAsk(t, handler, issue.Key, "Which transport?")
		if answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer",
			map[string]any{"text": "REST."}, "alice"); answered.Code != http.StatusOK {
			t.Fatalf("answer the ask: status=%d body=%s", answered.Code, answered.Body.String())
		}

		refused := handAskTo(t, handler, askID, "bob", "alice")
		if refused.Code != http.StatusConflict || !strings.Contains(refused.Body.String(), `"code":"ASK_NOT_OPEN"`) {
			t.Fatalf("hand an answered ask on: status=%d body=%s, want 409 ASK_NOT_OPEN", refused.Code, refused.Body.String())
		}
	})

	t.Run("an issue ask on a closed issue is refused", func(t *testing.T) {
		handler, _ := newTestHandlerWithStore(t)
		issue := createInteractionIssue(t, handler, "CLOSED", "A question on a closed issue", "A spec")
		askID := createIssueAsk(t, handler, issue.Key, "Which transport?")
		closeIssue(t, handler, issue.Key)

		assertRefusedOnClosedIssue(t, "a hand-on", handAskTo(t, handler, askID, "bob", "alice"))
	})

	t.Run("the person survives the reopen of a closed issue", func(t *testing.T) {
		handler, _ := newTestHandlerWithStore(t)
		issue := createInteractionIssue(t, handler, "REOPEN", "A question reopened with its issue", "A spec")
		askID := createIssueAsk(t, handler, issue.Key, "Which transport?")
		handAskOn(t, handler, askID, "bob", "alice")

		closeIssue(t, handler, issue.Key)
		if withdrawn := readBlockAsk(t, handler, askID); withdrawn.State != "resolved" {
			t.Fatalf("the ask after the close is %q, want the close to have withdrawn it", withdrawn.State)
		}
		reopened := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
			map[string]any{"status": "todo"}, "alice")
		if reopened.Code != http.StatusOK {
			t.Fatalf("reopen the issue: status=%d body=%s", reopened.Code, reopened.Body.String())
		}
		restored := readBlockAsk(t, handler, askID)
		if restored.State != "open" || restored.AskedOf == nil || *restored.AskedOf != "bob" || restored.WaitingOnPerson != "bob" {
			t.Fatalf("the restored ask = %q waiting on %q with asked_of %v, want an open ask still waiting on bob",
				restored.State, restored.WaitingOnPerson, restored.AskedOf)
		}
	})

	t.Run("the person survives a block settlement's restore", func(t *testing.T) {
		handler, _, documentService := blockAskHandlerWithDocuments(t)
		issue, askID := seedBlockAsk(t, handler, "A block ask handed on", "decision", transportAsk, "Which transport?")
		handAskOn(t, handler, askID, "bob", "alice")

		removeBlockAsABrowserDoes(t, documentService, issue.PrimaryArtifactID, "decision")
		settleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-delete")
		if retracted := readBlockAsk(t, handler, askID); retracted.State != "resolved" {
			t.Fatalf("the ask whose block was deleted is %q, want the settlement to have retracted it", retracted.State)
		}
		if restoring := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits",
			map[string]any{"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": transportAsk}}},
			"alice"); restoring.Code != http.StatusOK {
			t.Fatalf("write the ask block back: status=%d body=%s", restoring.Code, restoring.Body.String())
		}
		settleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-restore")

		restored := readBlockAsk(t, handler, askID)
		if restored.State != "open" || restored.AskedOf == nil || *restored.AskedOf != "bob" || restored.WaitingOnPerson != "bob" {
			t.Fatalf("the restored block ask = %q waiting on %q with asked_of %v, want an open ask still waiting on bob",
				restored.State, restored.WaitingOnPerson, restored.AskedOf)
		}
	})

	t.Run("the ask read and every ask event the census lists carry the field", func(t *testing.T) {
		var documentService *docs.Service
		handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
			documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour, MarkWait: 50 * time.Millisecond})
			testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
			return documentService
		})
		issue := createInteractionIssue(t, handler, "EVENTS", "Every ask event", "The quick brown fox")

		anchored := decodeBody[model.Ask](t, sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": "What about fox?", "anchor": map[string]any{"artifact": "spec", "quote": "fox"},
			"actor": sessionActor(),
		}))
		suggestion := decodeBody[model.Comment](t, sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
			"body": "Later suggestion.", "anchor": map[string]any{"artifact": "spec", "quote": "brown fox"},
			"suggestion": map[string]string{"replace_with": "brown dog"}, "actor": sessionActor(),
		}))
		if accepted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+suggestion.ID+"/accept",
			map[string]any{}, "alice"); accepted.Code != http.StatusOK {
			t.Fatalf("accept the suggestion: status=%d body=%s", accepted.Code, accepted.Body.String())
		}

		handAskOn(t, handler, anchored.ID, "bob", "alice")
		if edited := sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+anchored.ID, map[string]any{
			"question": "What about the fox?", "actor": sessionActor(),
		}); edited.Code != http.StatusOK {
			t.Fatalf("edit the ask: status=%d body=%s", edited.Code, edited.Body.String())
		}
		if answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+anchored.ID+"/answer", map[string]any{
			"text": "The fox.", "expected_edited_at": readBlockAsk(t, handler, anchored.ID).EditedAt,
		}, "alice"); answered.Code != http.StatusOK {
			t.Fatalf("answer the ask: status=%d body=%s", answered.Code, answered.Body.String())
		}

		retracted := createIssueAsk(t, handler, issue.Key, "Which transport?")
		if resolved := sessionRequest(t, handler, http.MethodPost, "/api/v1/asks/"+retracted+"/resolve", map[string]any{
			"kind": "retracted", "reason": "No longer needed", "actor": sessionActor(),
		}); resolved.Code != http.StatusOK {
			t.Fatalf("retract the ask: status=%d body=%s", resolved.Code, resolved.Body.String())
		}

		requestApproval := func(summary string) *httptest.ResponseRecorder {
			return sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
				map[string]any{"actor": sessionActor(), "summary": summary})
		}
		if requested := requestApproval("Caps retries at three attempts."); requested.Code != http.StatusCreated {
			t.Fatalf("request approval: status=%d body=%s", requested.Code, requested.Body.String())
		}
		if _, err := replaceDocumentText(database, documentService, issue.PrimaryArtifactID, "A revised spec",
			model.Actor{Kind: "session", ID: "session-0123456789abcdef"}); err != nil {
			t.Fatalf("revise the document: %v", err)
		}
		if named := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/versions",
			map[string]string{"summary": "revised"}, "alice"); named.Code != http.StatusCreated {
			t.Fatalf("name the revised version: status=%d body=%s", named.Code, named.Body.String())
		}
		if handedBack := requestApproval("Adds the rollback budget."); handedBack.Code != http.StatusCreated {
			t.Fatalf("hand the approval request back: status=%d body=%s", handedBack.Code, handedBack.Body.String())
		}

		read := readBlockAsk(t, handler, anchored.ID)
		if read.AskedOf == nil || *read.AskedOf != "bob" || read.AskedOfBy == nil || *read.AskedOfBy != "alice" || read.AskedOfAt == nil {
			t.Fatalf("the ask read carries asked_of=%v asked_of_by=%v asked_of_at=%v, want bob handed on by alice",
				read.AskedOf, read.AskedOfBy, read.AskedOfAt)
		}

		payloads := askEventPayloads(t, database, issue.Key)
		for _, eventType := range slices.Sorted(maps.Keys(payloads)) {
			if !askEventKinds[eventType] {
				continue
			}
			events := payloads[eventType]
			for index, payload := range events {
				for _, field := range []string{"asked_of", "asked_of_by", "asked_of_at"} {
					if _, carried := payload[field]; !carried {
						t.Fatalf("%s event %d carries no %s: %v", eventType, index, field, payload)
					}
				}
			}
		}
		handOn := payloads["ask.asked_of"]
		if len(handOn) != 1 || string(handOn[0]["asked_of"]) != `"bob"` {
			t.Fatalf("the ask.asked_of payloads = %v, want one naming bob", handOn)
		}
	})

	t.Run("the hand-on appends one ask.asked_of and no ask.edited", func(t *testing.T) {
		handler, database := newTestHandlerWithStore(t)
		issue := createInteractionIssue(t, handler, "THREAD", "A question handed to bob", "A spec")
		askID := createIssueAsk(t, handler, issue.Key, "Which transport?")
		before := readBlockAsk(t, handler, askID)

		handAskOn(t, handler, askID, "bob", "alice")

		counts := askEventCounts(t, handler, issue.Key, askID)
		if counts["ask.asked_of"] != 1 || counts["ask.edited"] != 0 {
			t.Fatalf("the ask's events after the hand-on = %#v, want one ask.asked_of and no ask.edited", counts)
		}
		payload := askEventPayloads(t, database, issue.Key)["ask.asked_of"]
		if len(payload) != 1 {
			t.Fatalf("the ask.asked_of events = %v, want one", payload)
		}
		var threadLogins []string
		if err := json.Unmarshal(payload[0]["thread_logins"], &threadLogins); err != nil {
			t.Fatalf("decode the ask.asked_of thread_logins: %v", err)
		}
		if !slices.Equal(threadLogins, []string{"alice", "bob"}) {
			t.Fatalf("the ask.asked_of thread_logins = %v, want the person it moved from and the one it moved to", threadLogins)
		}

		after := dispatchRequest(t, handler, http.MethodGet, "/api/v1/asks/"+askID, nil, "alice")
		if after.Code != http.StatusOK {
			t.Fatalf("read the handed-on ask: status=%d body=%s", after.Code, after.Body.String())
		}
		read := decodeBody[struct {
			Ask   model.Ask       `json:"ask"`
			Edits []model.AskEdit `json:"edits"`
		}](t, after)
		if read.Ask.Question != before.Question || read.Ask.EditedAt != nil || len(read.Edits) != 0 {
			t.Fatalf("after the hand-on the ask reads %q edited at %v with %d edits, want the wording it opened with and no edit",
				read.Ask.Question, read.Ask.EditedAt, len(read.Edits))
		}
	})
}

func TestAHandOnOfAHiddenAskAnswersAsAnIDNoAskHas(t *testing.T) {
	t.Parallel()
	const project = "VEILED"
	f := newAccessFixture(t, testServerOptions{})
	issue := f.project(t, project)
	opened := f.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/asks",
		map[string]string{"question": "Where are the notes?", "asked_of": accessFull}, accessOwner)
	requireTaken(t, "open the ask of the private project", opened, http.StatusCreated)
	hiddenID := decodeBody[model.Ask](t, opened).ID
	f.makePrivate(t, project)

	sameAnswer := func(t *testing.T, what string, hidden, missing *httptest.ResponseRecorder, asHidden *strings.Replacer) {
		t.Helper()
		if hidden.Code != missing.Code || hidden.Body.String() != asHidden.Replace(missing.Body.String()) {
			t.Errorf("%s: the hidden ask answered %d %s and an id no ask has %d %s, want one answer",
				what, hidden.Code, hidden.Body.String(), missing.Code, missing.Body.String())
		}
		wantHeaders := missing.Header().Clone()
		for name, values := range wantHeaders {
			for i, value := range values {
				wantHeaders[name][i] = asHidden.Replace(value)
			}
		}
		if !reflect.DeepEqual(hidden.Header(), wantHeaders) {
			t.Errorf("%s: the hidden ask answered headers %#v and an id no ask has %#v, want every header line equal", what, hidden.Header(), wantHeaders)
		}
	}
	t.Run("v1", func(t *testing.T) {
		for _, c := range []struct {
			by, named string
			status    int
			refusal   refusalAnswer
		}{
			{accessRestricted, accessFull, http.StatusBadRequest,
				refusalAnswer{Code: "ASSIGNEE_NOT_ALLOWED", Error: `"full@example.com" is not an available assignee on this project`}},
			{accessRestricted, accessRestricted, http.StatusNotFound, refusalAnswer{Code: "NOT_FOUND", Error: "not found"}},
			{accessFull, "mallory@example.com", http.StatusBadRequest,
				refusalAnswer{Code: "ASSIGNEE_NOT_ALLOWED", Error: `"mallory@example.com" has not signed in to Dispatch`}},
			{accessFull, accessRestricted, http.StatusNotFound, refusalAnswer{Code: "NOT_FOUND", Error: "not found"}},
		} {
			hidden, missing := handAskTo(t, f.handler, hiddenID, c.named, c.by), handAskTo(t, f.handler, missingAsk, c.named, c.by)
			if refusal := gateRefusalOf(missing); missing.Code != c.status || refusal != c.refusal {
				t.Errorf("%s names %s on an id no ask has: %d %s, want %d %+v", c.by, c.named, missing.Code, missing.Body.String(), c.status, c.refusal)
			}
			sameAnswer(t, c.by+" names "+c.named, hidden, missing, strings.NewReplacer(missingAsk, hiddenID))
		}
	})

	t.Run("v2", func(t *testing.T) {
		const hiddenKey, missingKey = "hand-on-hidden", "hand-on-missing"
		want := refusalAnswer{Code: "ASK_NOT_FOUND", Error: "no ask has the id " + missingAsk}
		for _, sent := range []struct{ what, hiddenKey, missingKey, replayed string }{
			{what: "with no key"},
			{what: "under a key", hiddenKey: hiddenKey, missingKey: missingKey},
			{what: "repeated under its key", hiddenKey: hiddenKey, missingKey: missingKey, replayed: "?1"},
		} {
			send := func(id, key string) *httptest.ResponseRecorder {
				return keyedRequest(t, f.handler, http.MethodPatch, "/api/v2/asks/"+id, map[string]any{"asked_of": accessFull}, accessRestricted, key)
			}
			hidden, missing := send(hiddenID, sent.hiddenKey), send(missingAsk, sent.missingKey)
			if refusal := gateRefusalOf(missing); missing.Code != http.StatusNotFound || refusal != want {
				t.Errorf("%s, on an id no ask has: %d %s, want 404 %+v", sent.what, missing.Code, missing.Body.String(), want)
			}
			if replayed := missing.Header().Get(contracts.IdempotencyReplayedHeader); replayed != sent.replayed {
				t.Errorf("%s, on an id no ask has: %s %q, want %q", sent.what, contracts.IdempotencyReplayedHeader, replayed, sent.replayed)
			}
			sameAnswer(t, sent.what, hidden, missing, strings.NewReplacer(missingAsk, hiddenID, missingKey, hiddenKey))
		}
	})

	askedOf, by, at := askedOfColumns(t, f.database, hiddenID)
	if askedOf == nil || *askedOf != accessFull || by != nil || at != nil {
		t.Fatalf("the refused ask holds asked_of=%v asked_of_by=%v asked_of_at=%v, want %s as it was opened", askedOf, by, at, accessFull)
	}

	t.Run("a member who reads the ask names the person its project allows", func(t *testing.T) {
		requireTaken(t, "list the restricted member", f.send(t, http.MethodPut,
			"/api/v2/projects/"+project+"/access/persons/"+accessRestricted, nil, accessOwner), http.StatusOK)
		moved := handAskOn(t, f.handler, hiddenID, accessFull, accessRestricted)
		if moved.AskedOf == nil || *moved.AskedOf != accessFull || moved.AskedOfBy == nil || *moved.AskedOfBy != accessRestricted {
			t.Fatalf("the hand-on answered asked_of=%v asked_of_by=%v, want %s handed on by %s", moved.AskedOf, moved.AskedOfBy, accessFull, accessRestricted)
		}
	})
}
