package api

import (
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestACommentEditNamingMoreTargetsThanACreateTakesIsStoredAsAtTheBase(t *testing.T) {
	t.Parallel()
	listener, _ := partyListener(t)
	defer listener.Close()
	handler, database := newTargetedMessageHandler(t, listener.URL)
	issue := createInteractionIssue(t, handler, "TEST", "An edit names eleven targets", "before")

	names := make([]string, 0, maxCommentMentions+1)
	targets := make([]string, 0, maxCommentMentions+1)
	for index := range maxCommentMentions + 1 {
		names = append(names, fmt.Sprintf("[s%d](dispatch://agent/s-eleven-%d)", index, index))
		targets = append(targets, fmt.Sprintf("session:s-eleven-%d", index))
	}
	body := "Text after the edit, naming " + strings.Join(names, ", ") + "."
	held := slices.Sorted(slices.Values(targets[:maxCommentMentions]))
	targetsOf := func(mentions []commentMentionRead) []string {
		out := make([]string, 0, len(mentions))
		for _, mention := range mentions {
			out = append(out, mention.Target)
		}
		return slices.Sorted(slices.Values(out))
	}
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
		if route == "/api/v1/comments/" {
			if answered := targetsOf(decodeBody[mentionedCommentRead](t, response).Mentions); !slices.Equal(answered, held) {
				t.Errorf("PATCH %s{id} answered the mentions %q, want the first %d targets of the body: %q", route, answered, maxCommentMentions, held)
			}
		}
		got := dispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+created.ID, nil, "alice")
		if got.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/comments/%s: status=%d body=%s", created.ID, got.Code, got.Body.String())
		}
		read := decodeBody[struct {
			Comment mentionedCommentRead `json:"comment"`
		}](t, got).Comment
		if read.Body != body {
			t.Errorf("after PATCH %s{id} the comment's body reads %q, want the text the edit sent", route, read.Body)
		}
		if mentions := targetsOf(read.Mentions); !slices.Equal(mentions, held) {
			t.Errorf("after PATCH %s{id} the comment holds the mentions %q, want the first %d targets of the body: %q", route, mentions, maxCommentMentions, held)
		}
		var intended []string
		for _, intent := range intentsOf(t, database, created.ID) {
			intended = append(intended, intent.Target)
		}
		if intended = slices.Sorted(slices.Values(intended)); !slices.Equal(intended, held) {
			t.Errorf("after PATCH %s{id} the comment's delivery intents target %q, want one for each of the first %d targets: %q", route, intended, maxCommentMentions, held)
		}
	}
}
