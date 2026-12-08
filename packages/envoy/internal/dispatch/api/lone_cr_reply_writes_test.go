package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

// A free text a caller writes with a lone carriage return, or that a write copies out of a tree
// holding a CR its markdown spelled as &#13;, is stored with a line feed there, as a body is
// (TestBodyWritesStoreLineFeeds): the error a session reports in place of its reply, to a
// comment's mention and to a message's delivery; the words a reply quotes of a block whose text
// holds a CR, on a comment, a mention's reply, a message and a delivery's reply; and an anchor's
// quote of such text, a comment's and an ask's, and the quotes an edit's refresh writes back over
// ones an earlier write stored with their carriage returns, in each row and its event. Each is
// written through /api/v1, and through /api/v2 where both serve it, and read back from the row it
// is stored in. An identifier's lone carriage return is refused instead
// (TestSessionAndGateIdentifierWritesRefuseALoneCR, TestDocumentAndDeliveryIdentifierWritesRefuseALoneCR).
func TestReplyAndAnchorWritesStoreLineFeeds(t *testing.T) {
	t.Parallel()
	listener := newQueueingListener(t, map[string]fakeSession{
		"s1": {title: "planner", capabilities: queuedModes},
	})
	rig := newControllerAPIRig(t, testServerOptions{envoyURL: listener.url})
	handler, database := rig.handler, rig.database
	// sent is a text with a lone carriage return; crBlock spells its CR as the character reference
	// &#13;, so the tree a reader makes of crBlock holds sent as its text.
	const sent, crBlock = "One\rtwo.", "One&#13;two."
	projects := 0
	issue := func(t *testing.T, spec string) (key, artifactID string) {
		t.Helper()
		projects++
		created := createInteractionIssue(t, handler, fmt.Sprintf("CR%c%c", 'A'+projects/26, 'A'+projects%26), "Line feeds of a reply or an anchor", spec)
		return created.Key, created.PrimaryArtifactID
	}
	answered := func(t *testing.T, response *httptest.ResponseRecorder, status int, what string) *httptest.ResponseRecorder {
		t.Helper()
		return wantStatus(t, what, response, status)
	}
	stored := func(t *testing.T, what, query string, args ...any) string {
		t.Helper()
		var text string
		if err := database.Pool.QueryRow(t.Context(), query, args...).Scan(&text); err != nil {
			t.Fatalf("read %s: %v", what, err)
		}
		return text
	}
	replies := map[string]string{"/api/v1": "reply", "/api/v2": "replies"}
	session := map[string]any{"kind": "session", "id": "s1"}
	key, _ := issue(t, "Intro.\n")
	// mentioned is a comment on key that mentions s1, its attempt settled; targeted is a message
	// on key delivered to s1.
	mentioned := func(t *testing.T, body string) string {
		t.Helper()
		comment := decodeMentionedComment(t, postMentionedComment(t, handler, key, map[string]any{
			"body": body, "delivery": "btw", "mentions": []map[string]any{{"target": "session:s1"}},
		}))
		settledCommentDeliveries(t, database, comment.ID)
		return comment.ID
	}
	targeted := func(t *testing.T, body string) string {
		t.Helper()
		return createIssueMessage(t, handler, key, map[string]any{"body": body, "target": "session:s1", "delivery": "btw"}, "alice").ID
	}
	replyQuote := func(t *testing.T, table, id string) string {
		t.Helper()
		return stored(t, "the reply's quote", `select replies_to_quote from `+table+` where id = $1::uuid`, id)
	}
	anchorQuote := func(t *testing.T, table, id string) string {
		t.Helper()
		return stored(t, "the anchor's quote", `select anchor->>'quote' from `+table+` where id = $1::uuid`, id)
	}

	mentionError := func(t *testing.T, prefix string) {
		comment := mentioned(t, "Can this ship?")
		answered(t, bearerRequest(t, handler, http.MethodPost, prefix+"/comments/"+comment+"/"+replies[prefix], map[string]any{
			"actor": session, "attempt": 1, "error": sent,
		}), http.StatusOK, "report the error the session met")
		requireLineFeeds(t, "the attempt's error", stored(t, "the attempt's error",
			`select error from comment_deliveries where comment_id = $1::uuid and attempt = 1`, comment), sent)
	}
	deliveryError := func(t *testing.T, prefix string) {
		message := targeted(t, "Ship tonight?")
		answered(t, bearerRequest(t, handler, http.MethodPost, prefix+"/messages/"+message+"/"+replies[prefix], map[string]any{
			"actor": session, "attempt": 1, "error": sent,
		}), http.StatusOK, "report the error the session met")
		requireLineFeeds(t, "the attempt's error", stored(t, "the attempt's error",
			`select error from message_deliveries where message_id = $1::uuid and attempt = 1`, message), sent)
	}
	quoteOfComment := func(t *testing.T, prefix string) {
		comment := createdID(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": crBlock}, "alice"))
		reply := createdID(t, dispatchRequest(t, handler, http.MethodPost, prefix+"/issues/"+key+"/comments",
			withQuote(map[string]any{"body": "On the first words.", "reply_to": comment}, "reply_to_block", "b1", sent, -1), "alice"))
		requireLineFeeds(t, "the reply's quote", replyQuote(t, "comments", reply), sent)
	}
	quoteOfMention := func(t *testing.T, prefix string) {
		comment := mentioned(t, crBlock)
		reply := createdID(t, bearerRequest(t, handler, http.MethodPost, prefix+"/comments/"+comment+"/"+replies[prefix],
			callbackAs("s1", withQuote(map[string]any{"body": "The session on the first words."}, "reply_to_block", "b1", sent, -1))))
		requireLineFeeds(t, "the reply's quote", replyQuote(t, "comments", reply), sent)
	}
	quoteOfMessage := func(t *testing.T, prefix string) {
		message := createIssueMessage(t, handler, key, map[string]any{"body": crBlock}, "alice").ID
		reply := createdID(t, dispatchRequest(t, handler, http.MethodPost, prefix+"/issues/"+key+"/messages",
			withQuote(map[string]any{"body": "On the first words.", "in_reply_to": message}, "in_reply_to_block", "b1", sent, -1), "alice"))
		requireLineFeeds(t, "the reply's quote", replyQuote(t, "messages", reply), sent)
	}
	quoteOfDelivery := func(t *testing.T, prefix string) {
		message := targeted(t, crBlock)
		reply := createdID(t, bearerRequest(t, handler, http.MethodPost, prefix+"/messages/"+message+"/"+replies[prefix],
			callbackAs("s1", withQuote(map[string]any{"body": "The session on the first words."}, "in_reply_to_block", "b1", sent, -1))))
		requireLineFeeds(t, "the reply's quote", replyQuote(t, "messages", reply), sent)
	}
	const crSpec = "Intro.\n\n" + crBlock + "\n"
	anchor := map[string]any{"artifact": "spec", "quote": sent}
	anchoredComment := func(t *testing.T, prefix string) {
		anchored, _ := issue(t, crSpec)
		comment := createdID(t, dispatchRequest(t, handler, http.MethodPost, prefix+"/issues/"+anchored+"/comments", map[string]any{
			"body": "On the first words.", "anchor": anchor,
		}, "alice"))
		requireLineFeeds(t, "the comment's anchor", anchorQuote(t, "comments", comment), sent)
	}
	anchoredAsk := func(t *testing.T, prefix string) {
		anchored, _ := issue(t, crSpec)
		ask := createdID(t, dispatchRequest(t, handler, http.MethodPost, prefix+"/issues/"+anchored+"/asks", map[string]any{
			"question": "Why these words?", "anchor": anchor,
		}, "alice"))
		requireLineFeeds(t, "the ask's anchor", anchorQuote(t, "asks", ask), sent)
	}
	anchorRefresh := func(t *testing.T, prefix string) {
		const askQuote = "Three\rfour."
		anchored, artifactID := issue(t, crSpec+"\nThree&#13;four.\n")
		rows := []struct{ kind, table, id, quote string }{
			{"comment", "comments", createdID(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+anchored+"/comments", map[string]any{
				"body": "On the first words.", "anchor": anchor,
			}, "alice")), sent},
			{"ask", "asks", createdID(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+anchored+"/asks", map[string]any{
				"question": "Why the last words?", "anchor": map[string]any{"artifact": "spec", "quote": askQuote},
			}, "alice")), askQuote},
		}
		// Each row's quote as a write before this one stored it, with the CR its mark covers.
		for _, row := range rows {
			seedExec(t, database, "the "+row.kind+"'s quote with a raw CR",
				`update `+row.table+` set anchor = jsonb_set(anchor, '{quote}', to_jsonb($2::text)) where id = $1::uuid`, row.id, row.quote)
		}
		answered(t, dispatchRequest(t, handler, http.MethodPost, prefix+"/artifacts/"+artifactID+"/edits", map[string]any{
			"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "Another paragraph."}},
		}, "alice"), http.StatusOK, "edit the spec")
		for _, row := range rows {
			requireLineFeeds(t, "the "+row.kind+"'s refreshed quote", anchorQuote(t, row.table, row.id), row.quote)
			requireLineFeeds(t, "the "+row.kind+".anchor_refreshed event's quote", stored(t, "the "+row.kind+".anchor_refreshed event's quote", `
				select payload->'anchor'->>'quote' from events where type = $1 and payload->>'id' = $2
				order by id desc limit 1`, row.kind+".anchor_refreshed", row.id), row.quote)
		}
	}

	for _, entry := range []struct {
		name, at string
		write    func(t *testing.T, at string)
	}{
		{"POST /api/v1/comments/{id}/reply: error", "/api/v1", mentionError},
		{"POST /api/v2/comments/{id}/replies: error", "/api/v2", mentionError},
		{"POST /api/v1/messages/{id}/reply: error", "/api/v1", deliveryError},
		{"POST /api/v2/messages/{id}/replies: error", "/api/v2", deliveryError},
		{"POST /api/v1/issues/{key}/comments: quote of a block holding a CR", "/api/v1", quoteOfComment},
		{"POST /api/v2/issues/{key}/comments: quote of a block holding a CR", "/api/v2", quoteOfComment},
		{"POST /api/v1/comments/{id}/reply: quote of a block holding a CR", "/api/v1", quoteOfMention},
		{"POST /api/v2/comments/{id}/replies: quote of a block holding a CR", "/api/v2", quoteOfMention},
		{"POST /api/v1/issues/{key}/messages: quote of a block holding a CR", "/api/v1", quoteOfMessage},
		{"POST /api/v2/issues/{key}/messages: quote of a block holding a CR", "/api/v2", quoteOfMessage},
		{"POST /api/v1/messages/{id}/reply: quote of a block holding a CR", "/api/v1", quoteOfDelivery},
		{"POST /api/v2/messages/{id}/replies: quote of a block holding a CR", "/api/v2", quoteOfDelivery},
		{"POST /api/v1/issues/{key}/comments: anchor quote of text holding a CR", "/api/v1", anchoredComment},
		{"POST /api/v2/issues/{key}/comments: anchor quote of text holding a CR", "/api/v2", anchoredComment},
		{"POST /api/v1/issues/{key}/asks: anchor quote of text holding a CR", "/api/v1", anchoredAsk},
		{"POST /api/v2/issues/{key}/asks: anchor quote of text holding a CR", "/api/v2", anchoredAsk},
		{"POST /api/v1/artifacts/{id}/edits: anchor quotes the refresh writes over ones stored with a raw CR, in each row and event", "/api/v1", anchorRefresh},
		{"POST /api/v2/artifacts/{id}/edits: anchor quotes the refresh writes over ones stored with a raw CR, in each row and event", "/api/v2", anchorRefresh},
	} {
		t.Run(entry.name, func(t *testing.T) { entry.write(t, entry.at) })
	}
}
