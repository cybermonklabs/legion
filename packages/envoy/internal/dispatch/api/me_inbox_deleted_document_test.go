package api

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheOneReadKeepsDocumentDeleteRestoreParity(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	const project = "IDEL"
	const person = mentionedPerson
	createReferenceAPIProject(t, handler, project)
	readMeInboxAs(t, handler, person, nil)
	putDefaultAssignee(t, handler, project, person)
	document := uploadDocument(t, handler, "/api/v1/projects/"+project, "notes.md",
		documentOf("Notes", "The records stay.\n", askBlockText("waiting", "Which store keeps the records?"))).Artifact
	awaitSettled(t, database, document.ID)
	base := "/api/v1/artifacts/" + document.ID
	waiting := askOfBlock(t, handler, base+"/asks", document.ID, "waiting")
	passageResponse := dispatchRequest(t, handler, http.MethodPost, base+"/asks", map[string]any{
		"question": "Does this passage stay in the record?",
		"anchor":   map[string]any{"artifact": document.Slug, "quote": "The records stay."},
	}, "alice")
	if passageResponse.Code != http.StatusCreated {
		t.Fatalf("create passage ask: status=%d body=%s", passageResponse.Code, passageResponse.Body.String())
	}
	passage := decodeBody[model.Ask](t, passageResponse)
	comment := func(login, body, replyTo string) model.Comment {
		t.Helper()
		input := map[string]any{"body": body}
		if replyTo != "" {
			input["reply_to"] = replyTo
		}
		response := dispatchRequest(t, handler, http.MethodPost, base+"/comments", input, login)
		if response.Code != http.StatusCreated {
			t.Fatalf("create document comment: status=%d body=%s", response.Code, response.Body.String())
		}
		return decodeBody[model.Comment](t, response)
	}
	thread := comment(person, "A thread I take part in.", "")
	comment("bob", "The thread's unread reply.", thread.ID)
	mention := comment("alice", "Ask dispatch://person/"+person+" about the record.", "")
	comment(person, "I have read the mention.", mention.ID)
	comment("bob", "The mentioned thread's unread reply.", mention.ID)
	dismissed := comment(person, "A thread I will dismiss.", "")
	comment("bob", "The dismissed thread's reply.", dismissed.ID)
	inbox := readMeInboxAs(t, handler, person, url.Values{"state": {myRepliesStateInbox}})
	entry, found := meInboxEntryOfNode(inbox, graphstore.KindComment, dismissed.ID)
	if !found || entry.Thread == nil || entry.Thread.Version == nil {
		t.Fatalf("live state=inbox dismissed comment has no thread version: %+v", entry)
	}
	response := postInboxDismiss(t, handler, person, map[string]any{
		"threads": []string{inboxDismissReplyPrefix + dismissed.ID},
		"seen_replies": map[string]any{
			inboxDismissReplyPrefix + dismissed.ID: map[string]any{"version": *entry.Thread.Version},
		},
	})
	if response.Code != http.StatusOK {
		t.Fatalf("dismiss document comment: status=%d body=%s", response.Code, response.Body.String())
	}

	rows := []struct{ name, kind, id string }{
		{"block ask", graphstore.KindAsk, waiting},
		{"passage ask", graphstore.KindAsk, passage.ID},
		{"participating comment", graphstore.KindComment, thread.ID},
		{"mention comment", graphstore.KindComment, mention.ID},
		{"dismissed comment", graphstore.KindComment, dismissed.ID},
	}
	check := func(phase string, blockListed bool, inboxTotal int) {
		t.Helper()
		oldInboxResponse := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox?assignee=me&project="+project, nil, person)
		if oldInboxResponse.Code != http.StatusOK {
			t.Fatalf("%s state=inbox open-ask read: status=%d body=%s", phase, oldInboxResponse.Code, oldInboxResponse.Body.String())
		}
		oldInbox := decodeBody[[]model.Ask](t, oldInboxResponse)
		for _, state := range []struct {
			name  string
			want  []bool
			total int
		}{
			{myRepliesStateInbox, []bool{blockListed, true, true, true, false}, inboxTotal},
			{myRepliesStateUnread, []bool{false, false, true, true, false}, 2},
			{myRepliesStateDismissed, []bool{false, false, false, false, true}, 1},
		} {
			answer := readMeInboxAs(t, handler, person, url.Values{"state": {state.name}})
			oldReplies := getMyReplies(t, handler, person, "?state="+state.name)
			for index, row := range rows {
				_, present := meInboxEntryOfNode(answer, row.kind, row.id)
				if present != state.want[index] {
					t.Errorf("%s state=%s %s present=%t, want %t", phase, state.name, row.name, present, state.want[index])
				}
				legacyPresent := listsThread(oldReplies, row.id)
				if state.name == myRepliesStateInbox {
					legacyPresent = legacyPresent || slices.ContainsFunc(oldInbox, func(ask model.Ask) bool { return ask.ID == row.id })
				}
				if legacyPresent != state.want[index] {
					t.Errorf("%s state=%s %s legacy present=%t, want %t", phase, state.name, row.name, legacyPresent, state.want[index])
				}
			}
			if answer.Total != state.total || len(answer.Entries) != state.total {
				t.Errorf("%s state=%s document rows total=%d entries=%d, want %d", phase, state.name, answer.Total, len(answer.Entries), state.total)
			}
			legacyTotal := oldReplies.Total
			if state.name == myRepliesStateInbox {
				legacyTotal += len(oldInbox)
			}
			if legacyTotal != state.total {
				t.Errorf("%s state=%s document rows legacy total=%d, want %d", phase, state.name, legacyTotal, state.total)
			}
		}
		walk := readMeInboxAs(t, handler, person, nil)
		for _, row := range rows {
			if _, present := meInboxEntryOfNode(walk, row.kind, row.id); !present {
				t.Errorf("%s state=all %s lost its permanent relation", phase, row.name)
			}
		}
		mentioned, _ := meInboxEntryOfNode(walk, graphstore.KindComment, mention.ID)
		if !slices.Contains(meInboxKinds(mentioned), graphstore.TupleMentions+"/"+meInboxInbound) {
			t.Errorf("%s state=all mention comment lost its mentions relation: %v", phase, meInboxKinds(mentioned))
		}
	}

	check("live", true, 4)
	removedDocument(t, handler, document.ID)
	check("deleted", false, 3)
	if refused := dispatchRequest(t, handler, http.MethodPost, base+"/asks", map[string]any{"question": "A new ask on a deleted document?"}, "alice"); refused.Code != http.StatusGone {
		t.Errorf("deleted state=inbox new ask write: status=%d body=%s, want 410", refused.Code, refused.Body.String())
	}
	restoredDocument(t, handler, document.ID)
	awaitSettled(t, database, document.ID)
	check("restored", true, 4)
}
