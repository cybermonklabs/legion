package api

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// TestAMessageOnAnIssueAnswersOnlyWithinThatIssue holds what keeps a second project out of each table that copies issues'
// messages alone (quotesWithinItsIssue, store/row_security_classes.go): a message on an issue cannot answer a message of another
// issue or of a conversation. So it cannot quote one either, since a quote names a block of the answered message.
func TestAMessageOnAnIssueAnswersOnlyWithinThatIssue(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	here := createInteractionIssue(t, handler, "TEST", "The issue that is written on", "A spec")
	other := createInteractionIssue(t, handler, "TEST", "Another issue", "A spec")
	write := func(issue string) string {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/messages", map[string]any{"body": "A message to answer."}, "alice")
		requireTaken(t, "write on "+issue, response, http.StatusCreated)
		return decodeBody[struct {
			ID string `json:"id"`
		}](t, response).ID
	}
	var conversation string
	if err := database.Pool.QueryRow(t.Context(), `insert into messages (author, body, target)
		values ('{"kind": "user", "id": "alice"}', 'A message to answer.', 'session:an-agent') returning id::text`).Scan(&conversation); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, answered string
		taken          bool
	}{
		{"a message of the same issue", write(here.Key), true},
		{"a message of another issue", write(other.Key), false},
		{"a message of a conversation", conversation, false},
	} {
		for _, version := range []apiVersion{apiV1, apiV2} {
			_, want, _ := codePair(version, apicode.MessageInput)
			if row.taken {
				want = http.StatusCreated
			}
			path := fmt.Sprintf("/api/v%d/issues/%s/messages", version, here.Key)
			response := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
				"body": "An answer.", "in_reply_to": row.answered,
			}, "alice")
			if response.Code != want {
				t.Errorf("%s answers %s: %d %s, want %d", path, row.name, response.Code, response.Body.String(), want)
			}
			if row.taken {
				continue
			}
			var stored int
			if err := database.Pool.QueryRow(t.Context(), `select count(*) from messages where in_reply_to = $1::uuid`, row.answered).Scan(&stored); err != nil {
				t.Fatal(err)
			}
			if stored != 0 {
				t.Errorf("%s stores %d answers to %s, want none", path, stored, row.name)
			}
		}
	}
}
