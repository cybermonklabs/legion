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
	const project = "IDEL"
	const person = mentionedPerson
	handler, database, agentRoot, reply, _ := directConversationFrom(t, person)
	agentReplyResponse := reply("The direct conversation survives the document delete.")
	if agentReplyResponse.Code != http.StatusCreated {
		t.Fatalf("reply to direct message: status=%d body=%s", agentReplyResponse.Code, agentReplyResponse.Body.String())
	}
	agentReply := decodeBody[model.Message](t, agentReplyResponse)
	createReferenceAPIProject(t, handler, project)
	readMeInboxAs(t, handler, person, nil)
	putDefaultAssignee(t, handler, project, person)
	document := uploadDocument(t, handler, "/api/v1/projects/"+project, "notes.md",
		documentOf("Notes", "The records stay.\n", askBlockText("waiting", "Which store keeps the records?"))).Artifact
	awaitSettled(t, database, document.ID)
	base := "/api/v1/artifacts/" + document.ID
	waiting := askOfBlock(t, handler, base+"/asks", document.ID, "waiting")
	approval := requestApproval(t, handler, document.ID).ID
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
		{"approval ask", graphstore.KindAsk, approval},
		{"passage ask", graphstore.KindAsk, passage.ID},
		{"participating comment", graphstore.KindComment, thread.ID},
		{"mention comment", graphstore.KindComment, mention.ID},
		{"dismissed comment", graphstore.KindComment, dismissed.ID},
		{"agent conversation", graphstore.KindMessage, agentRoot.ID},
	}
	check := func(phase string, asksListed bool, inboxTotal int) {
		t.Helper()
		oldInboxResponse := dispatchRequest(t, handler, http.MethodGet, "/api/v1/inbox?assignee=me", nil, person)
		if oldInboxResponse.Code != http.StatusOK {
			t.Fatalf("%s state=inbox open-ask read: status=%d body=%s", phase, oldInboxResponse.Code, oldInboxResponse.Body.String())
		}
		oldInbox := decodeBody[[]model.Ask](t, oldInboxResponse)
		conversations := map[string]agentConversationRead{}
		for _, session := range []string{"s1", sessionActor()["id"].(string)} {
			response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/"+session+"/messages", nil, person)
			if response.Code != http.StatusOK {
				t.Fatalf("%s session=%s agent-messages read: status=%d body=%s", phase, session, response.Code, response.Body.String())
			}
			for _, conversation := range decodeBody[[]agentConversationRead](t, response) {
				conversations[conversation.Message.ID] = conversation
			}
		}
		conversation, found := conversations[agentRoot.ID]
		if !found || !slices.ContainsFunc(conversation.Replies, func(message agentConversationMessage) bool { return message.ID == agentReply.ID }) {
			t.Errorf("%s agent-messages read lost root id=%s or reply id=%s", phase, agentRoot.ID, agentReply.ID)
		}
		for _, state := range []struct {
			name  string
			want  []bool
			total int
		}{
			{myRepliesStateInbox, []bool{asksListed, asksListed, true, true, true, false, true}, inboxTotal},
			{myRepliesStateUnread, []bool{false, false, false, true, true, false, true}, 3},
			{myRepliesStateDismissed, []bool{false, false, false, false, false, true, false}, 1},
		} {
			answer := readMeInboxAs(t, handler, person, url.Values{"state": {state.name}})
			oldReplies := getMyReplies(t, handler, person, "?kind=reply,agent&state="+state.name)
			var legacyNodes []string
			if state.name == myRepliesStateInbox {
				for _, ask := range oldInbox {
					legacyNodes = append(legacyNodes, graphstore.KindAsk+":"+ask.ID)
				}
			}
			for _, row := range oldReplies.Rows {
				if row.Kind != "agent" {
					legacyNodes = append(legacyNodes, row.Kind+":"+row.ThreadID)
					continue
				}
				legacyNodes = append(legacyNodes, graphstore.KindMessage+":"+row.ThreadID)
				// Replies selects the state's eligible Agent roots; the session read holds
				// their conversations, whose reply ids are not separate Inbox entries.
				conversation, found := conversations[row.ThreadID]
				if !found {
					t.Errorf("%s state=%s agent thread id=%s is missing from the legacy session read", phase, state.name, row.ThreadID)
					continue
				}
				legacyNodes = append(legacyNodes, graphstore.KindMessage+":"+conversation.Message.ID)
			}
			legacyNodes = slices.Compact(sorted(legacyNodes))
			oneNodes := sorted(meInboxNodes(answer))
			for _, id := range oneNodes {
				if !slices.Contains(legacyNodes, id) {
					t.Errorf("%s state=%s id=%s is in the one read but missing from the union of the three replaced reads", phase, state.name, id)
				}
			}
			for _, id := range legacyNodes {
				if !slices.Contains(oneNodes, id) {
					t.Errorf("%s state=%s id=%s is in the union of the three replaced reads but missing from the one read", phase, state.name, id)
				}
			}
			for index, row := range rows {
				_, present := meInboxEntryOfNode(answer, row.kind, row.id)
				if present != state.want[index] {
					t.Errorf("%s state=%s %s id=%s present=%t, want %t", phase, state.name, row.name, row.id, present, state.want[index])
				}
				legacyPresent := listsThread(oldReplies, row.id)
				if state.name == myRepliesStateInbox {
					legacyPresent = legacyPresent || slices.ContainsFunc(oldInbox, func(ask model.Ask) bool { return ask.ID == row.id })
				}
				if legacyPresent != state.want[index] {
					t.Errorf("%s state=%s %s id=%s legacy present=%t, want %t", phase, state.name, row.name, row.id, legacyPresent, state.want[index])
				}
			}
			if answer.Total != state.total || len(answer.Entries) != state.total {
				t.Errorf("%s state=%s rows total=%d entries=%d, want %d", phase, state.name, answer.Total, len(answer.Entries), state.total)
			}
			if len(legacyNodes) != state.total {
				t.Errorf("%s state=%s union rows=%d, want %d", phase, state.name, len(legacyNodes), state.total)
			}
		}
		walk := readMeInboxAs(t, handler, person, nil)
		for _, row := range rows {
			if _, present := meInboxEntryOfNode(walk, row.kind, row.id); !present {
				t.Errorf("%s state=all %s id=%s lost its permanent relation", phase, row.name, row.id)
			}
		}
		mentioned, _ := meInboxEntryOfNode(walk, graphstore.KindComment, mention.ID)
		if !slices.Contains(meInboxKinds(mentioned), graphstore.TupleMentions+"/"+meInboxInbound) {
			t.Errorf("%s state=all mention comment lost its mentions relation: %v", phase, meInboxKinds(mentioned))
		}
	}

	check("before-delete", true, 6)
	removedDocument(t, handler, document.ID)
	requireDeleteWithdrawn(t, handler, waiting, "notes.md's open block ask", "notes.md")
	requireDeleteWithdrawn(t, handler, approval, "notes.md's open approval request", "notes.md")
	check("after-delete", false, 4)
	if refused := dispatchRequest(t, handler, http.MethodPost, base+"/asks", map[string]any{"question": "A new ask on a deleted document?"}, "alice"); refused.Code != http.StatusGone {
		t.Errorf("deleted state=inbox new ask write: status=%d body=%s, want 410", refused.Code, refused.Body.String())
	}
	restoredDocument(t, handler, document.ID)
	awaitSettled(t, database, document.ID)
	check("after-restore", true, 6)
}
