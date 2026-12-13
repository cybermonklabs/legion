package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/wire"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestTheOneReadPreservesTheSidebarUnreadCount(t *testing.T) {
	t.Parallel()
	const viewer = mentionedPerson
	broker := newFakeBrokerRig(t)
	pendingBody, err := json.Marshal(wire.PendingResponse{Pending: []wire.PendingEntry{{
		RecordID: "sidebar-parity", Kind: "agent_secret", State: "pending",
		Identifiers: []string{"example/TOKEN"},
		RequestedAt: time.Date(2026, 11, 17, 8, 0, 0, 0, time.UTC),
		ExpiresAt:   time.Date(2099, 11, 17, 8, 0, 0, 0, time.UTC),
		ApproveURL:  "https://secrets.example/approve/sidebar-parity",
	}}})
	if err != nil {
		t.Fatalf("encode the pending credential request: %v", err)
	}
	broker.bodyByRoute["GET /v1/pending"] = string(pendingBody)
	handler, database, agentRoot, reply, _ := directConversationOn(t, viewer, testServerOptions{agentSecretsURL: broker.server.URL})
	answered := reply("The dashboard is ready.")
	if answered.Code != http.StatusCreated {
		t.Fatalf("reply to the direct message: status=%d body=%s", answered.Code, answered.Body.String())
	}
	agentReply := decodeBody[model.Message](t, answered)
	if agentRoot.Author.Kind != "user" || agentRoot.Author.ID != viewer || agentRoot.IssueKey != nil ||
		agentRoot.InReplyTo != nil || agentRoot.Target == nil || *agentRoot.Target != "session:s1" ||
		agentReply.Author.Kind != "session" || agentReply.Author.ID != "s1" ||
		agentReply.InReplyTo == nil || *agentReply.InReplyTo != agentRoot.ID {
		t.Fatalf("agent fixture: root=%+v reply=%+v, want the viewer's one-off message and s1's reply under it", agentRoot, agentReply)
	}

	issue := createTestIssue(t, handler, "PARITY", "Sidebar count parity")
	assignIssue(t, handler, issue, viewer)
	ask := createPersonAsk(t, handler, issue, "bob", "May the release proceed?")
	askReadThrough := createThreadComment(t, handler, issue, map[string]any{
		"body": "Which checks remain?", "ask_id": ask.ID,
	}, viewer)
	askReply := sessionComment(t, handler, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "The checks passed; please decide.", "ask_id": ask.ID, "turn": "human",
	})
	root := createThreadComment(t, handler, issue, map[string]any{"body": "Where are the release notes?"}, viewer)
	threadReply := sessionComment(t, handler, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "The release notes are ready.", "reply_to": root.ID,
	})
	mention := createThreadComment(t, handler, issue, map[string]any{
		"body": "For dispatch://person/" + viewer + ": the release is ready.",
	}, "bob")
	if mention.ID == root.ID || mention.ID == ask.ID || mention.ReplyTo != nil || mention.AskID != nil ||
		mention.Author.Kind != "user" || mention.Author.ID != "bob" {
		t.Fatalf("mention fixture = %+v, want Bob's separate root comment", mention)
	}
	if logins := threadRowLogins(t, database, mention.ID); slices.Contains(logins, viewer) {
		t.Fatalf("the mention-only thread has rows for %v, want no row for %s, who never wrote in it", logins, viewer)
	}
	requireRelationStands(t, database, "the separate comment mentions the viewer",
		graphstore.KindComment, mention.ID, graphstore.TupleMentions, graphstore.KindPerson, viewer)
	states := threadStates(t, database, viewer, []string{ask.ID, root.ID})
	for _, want := range []struct {
		name, id string
		through  time.Time
	}{
		{"the waiting ask", ask.ID, askReadThrough.CreatedAt},
		{"the Reply thread", root.ID, root.CreatedAt},
	} {
		state := states[want.id]
		if !state.unread || state.dismissedAt != nil || !state.readThrough.Equal(want.through) {
			t.Fatalf("%s state = %+v, want unread, not dismissed, read through %s", want.name, state, want.through)
		}
	}

	lastEvent := writeEventOf(t, database, "comment.created", mention.ID)
	all := awaitHorizonRead(t, database, "the four sidebar fixtures", func() meInboxResponse {
		return readMeInboxAs(t, handler, viewer, nil)
	}, func(answer meInboxResponse) bool {
		return answer.Horizon >= lastEvent
	}, func(answer meInboxResponse) string {
		return fmt.Sprintf("horizon=%d, want at least %d; nodes=%v", answer.Horizon, lastEvent, meInboxNodes(answer))
	})
	mentionEntry, found := meInboxEntryOfNode(all, graphstore.KindComment, mention.ID)
	if !found || !slices.Contains(meInboxKinds(mentionEntry), graphstore.TupleMentions+"/"+meInboxInbound) ||
		mentionEntry.Ask != nil || mentionEntry.Thread != nil || mentionEntry.Agent != nil {
		t.Fatalf("mention entry = %+v (found=%t), want its inbound mention and no page row", mentionEntry, found)
	}
	inbox := readMeInboxAs(t, handler, viewer, url.Values{"state": {"inbox"}})
	askEntry, found := meInboxEntryOfNode(inbox, graphstore.KindAsk, ask.ID)
	if !found || askEntry.Ask == nil || askEntry.Thread != nil || askEntry.Agent != nil {
		t.Fatalf("waiting ask entry = %+v (found=%t), want its Ask row alone", askEntry, found)
	}
	if row := askEntry.Ask; row.ID != ask.ID || row.State != "open" || row.WaitingOn != "human" ||
		row.WaitingOnPerson != viewer || row.SnoozedUntil != nil || row.Issue == nil || row.Issue.Key != issue ||
		row.LastReply == nil || row.LastReply.Author.Kind != askReply.Author.Kind || row.LastReply.Author.ID != askReply.Author.ID {
		t.Fatalf("waiting ask = %+v, want the unread open ask waiting on %s after the session's reply", row, viewer)
	}

	waitingResponse := dispatchRequest(t, handler, http.MethodGet, "/api/v1/me/asks/waiting-count", nil, viewer)
	if waitingResponse.Code != http.StatusOK {
		t.Fatalf("waiting count: status=%d body=%s", waitingResponse.Code, waitingResponse.Body.String())
	}
	waiting := decodeBody[asksWaitingCount](t, waitingResponse)
	if waiting.Count != 1 {
		t.Fatalf("waiting count = %d, want the one unread ask waiting on %s", waiting.Count, viewer)
	}
	credentialResponse := dispatchRequest(t, handler, http.MethodGet, "/api/v1/credential-requests?approver=me", nil, viewer)
	if credentialResponse.Code != http.StatusOK {
		t.Fatalf("credential requests: status=%d body=%s", credentialResponse.Code, credentialResponse.Body.String())
	}
	credentials := decodeBody[wire.PendingResponse](t, credentialResponse)
	if len(credentials.Pending) != 1 || credentials.Pending[0].RecordID != "sidebar-parity" || credentials.Pending[0].State != "pending" {
		t.Fatalf("credential requests = %+v, want the one pending request", credentials.Pending)
	}
	credentialCount := len(credentials.Pending)

	legacy := getMyReplies(t, handler, viewer, "?kind=reply,agent&limit=1")
	current := readMeInboxAs(t, handler, viewer, url.Values{"state": {"unread"}, "limit": {"1"}})
	if legacy.Total != 2 || len(legacy.Rows) != 1 || legacy.Limit != 1 {
		t.Errorf("legacy count page = %+v, want total 2 and one row", legacy)
	}
	if current.Total != 2 || len(current.Entries) != 1 || current.Limit != 1 || current.Person != viewer {
		t.Errorf("one-read count page = %+v, want total 2 and one entry for %s", current, viewer)
	}
	if current.Total != legacy.Total {
		t.Errorf("one-read unread count = %d, want legacy unread count %d", current.Total, legacy.Total)
	}
	legacySidebar := waiting.Count + credentialCount + legacy.Total
	currentSidebar := waiting.Count + credentialCount + current.Total
	if legacySidebar != 4 {
		t.Errorf("legacy sidebar count = %d, want 4: one waiting ask, one credential request and two unread threads", legacySidebar)
	}
	if currentSidebar != 4 || currentSidebar != legacySidebar {
		t.Errorf("one-read sidebar count = %d, want 4 and legacy sidebar count %d: one waiting ask, one credential request and two unread threads", currentSidebar, legacySidebar)
	}

	legacyRows := getMyReplies(t, handler, viewer, "?kind=reply,agent")
	unread := readMeInboxAs(t, handler, viewer, url.Values{"state": {"unread"}})
	if legacyRows.Total != 2 || len(legacyRows.Rows) != 2 || unread.Total != 2 || len(unread.Entries) != 2 {
		t.Fatalf("unread rows: legacy=%+v one-read=%+v, want exactly the Reply and Agent threads", legacyRows, unread)
	}
	for _, id := range []string{ask.ID, mention.ID} {
		if listsThread(legacyRows, id) {
			t.Errorf("legacy unread rows include %s, want neither the waiting ask nor the mention-only thread", id)
		}
	}
	for _, want := range []struct{ kind, id string }{{graphstore.KindAsk, ask.ID}, {graphstore.KindComment, mention.ID}} {
		if entry, found := meInboxEntryOfNode(unread, want.kind, want.id); found {
			t.Errorf("one-read unread rows include %+v, want neither the waiting ask nor the mention-only thread", entry)
		}
	}
	legacyThread := replyRow(t, legacyRows, root.ID)
	threadEntry, found := meInboxEntryOfNode(unread, graphstore.KindComment, root.ID)
	if !found || threadEntry.Thread == nil || threadEntry.Ask != nil || threadEntry.Agent != nil {
		t.Fatalf("Reply entry = %+v (found=%t), want the comment root's Thread row alone", threadEntry, found)
	}
	for _, row := range []displaymodel.MyReplyRow{legacyThread, *threadEntry.Thread} {
		if row.ThreadID != root.ID || row.Kind != "comment" || row.Reply.ID != threadReply.ID ||
			!row.Unread || row.UnreadCount != 1 || row.ReadThrough == nil || !row.ReadThrough.Equal(root.CreatedAt) {
			t.Errorf("Reply row = %+v, want the viewer's comment root and its one unread session reply", row)
		}
	}
	legacyAgent := replyRow(t, legacyRows, agentRoot.ID)
	agentEntry, found := meInboxEntryOfNode(unread, graphstore.KindMessage, agentRoot.ID)
	if !found || agentEntry.Agent == nil || agentEntry.Ask != nil || agentEntry.Thread != nil {
		t.Fatalf("Agent entry = %+v (found=%t), want the direct message root's Agent row alone", agentEntry, found)
	}
	for _, row := range []displaymodel.MyReplyRow{legacyAgent, agentEntry.Agent.MyReplyRow} {
		if row.ThreadID != agentRoot.ID || row.Kind != "agent" || row.Reply.ID != agentReply.ID ||
			!row.Unread || row.UnreadCount != 1 || row.Session == nil || row.Session.ID != "s1" ||
			!slices.Equal(row.UnreadReplyIDs, []string{agentReply.ID}) {
			t.Errorf("Agent row = %+v, want the viewer's direct message root and its one unread s1 reply", row)
		}
	}
}
