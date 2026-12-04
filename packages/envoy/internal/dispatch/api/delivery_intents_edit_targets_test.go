package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// An edit stores the text it is given, as it did at the base: before dispatch://INFRA-7343 the
// edit of a comment (editCommentAs) wrote no mention row and refused no body for the parties it
// names, and the clients already deployed (the web app's editor, the dispatch command) edit a
// comment on that contract. INFRA-7343's R1 adds only that the edit commits an intent for each
// delivery target it adds, and this branch's own rule for the edit is that it "refuses nothing for
// the parties its body names, as it never has" (TestACommentEditThatAddsAReferenceThatIsNoDelivery
// TargetStoresItAndSendsNothing). So an edit whose body names more delivery targets than a
// comment's create takes (maxCommentMentions) is stored, on /api/v1 and on /api/v2, and is not
// answered 400 MENTION_INPUT - a code the committed /api/v2 document does not list for
// PATCH /api/v2/comments/{id} at all. Which of the targets it adds as mentions is not this test's
// to say.
func TestACommentEditNamingMoreTargetsThanACreateTakesIsStoredAsAtTheBase(t *testing.T) {
	t.Parallel()
	listener, _ := partyListener(t)
	defer listener.Close()
	handler, _ := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "An edit names eleven targets", "before")

	names := make([]string, 0, maxCommentMentions+1)
	for index := range maxCommentMentions + 1 {
		names = append(names, fmt.Sprintf("[s%d](dispatch://agent/s-eleven-%d)", index, index))
	}
	body := "Text after the edit, naming " + strings.Join(names, ", ") + "."
	for _, route := range []string{"/api/v1/comments/", "/api/v2/comments/"} {
		created := decodeMentionedComment(t, postMentionedComment(t, handler, issue.Key, map[string]any{
			"body": "Text before the edit, naming nobody.",
		}))
		response := dispatchRequest(t, handler, http.MethodPatch, route+created.ID, map[string]any{"body": body}, "alice")
		if response.Code != http.StatusOK {
			t.Errorf("PATCH %s{id} with a body naming %d delivery targets answered %d %s, want 200 and the body stored: the edit stored any text at the base",
				route, maxCommentMentions+1, response.Code, strings.TrimSpace(response.Body.String()))
			continue
		}
		got := dispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+created.ID, nil, "alice")
		if got.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/comments/%s: status=%d body=%s", created.ID, got.Code, got.Body.String())
		}
		read := decodeBody[mentionedCommentRead](t, got)
		if read.Body != body {
			t.Errorf("after PATCH %s{id} the comment's body reads %q, want the text the edit sent", route, read.Body)
		}
	}
}
