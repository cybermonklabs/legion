// comment_actions_id_input_test.go is what the four action routes of a comment thread answer a
// path id that is no id at all: the resolve, the accept and the reject of a suggestion, and the
// reopen. Since dispatch://INFRA-6654 every credential that may write a project reaches the
// accept, the reject and the reopen, as it reached the resolve before. Each route must refuse a
// path id that is no uuid and no id written short with 400 COMMENT_ID_INPUT (requireUUIDPath), as
// the comment's edit, delete and reads do (post_corrections_id_input_test.go): a value that
// reaches a `::uuid` column as written answers 500, which says the server broke where the request
// was.
package api

import (
	"net/http"
	"testing"
)

// Each action route of a comment refuses a path id that is no id before it reads anything, for
// the shared token naming its session and for a person at a browser alike.
func TestEveryCommentActionRouteRefusesAPathIDThatIsNoID(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, action := range []string{"resolve", "accept", "reject", "reopen"} {
		for _, id := range []string{"not-a-uuid", "0000000"} {
			target := "/api/v1/comments/" + id + "/" + action
			t.Run(action+" "+id+" from the shared token", func(t *testing.T) {
				response := sessionRequest(t, handler, http.MethodPost, target, map[string]any{"actor": sessionActor()})
				code, _ := refusalOf(t, response)
				if response.Code != http.StatusBadRequest || code != "COMMENT_ID_INPUT" {
					t.Fatalf("POST %s: status=%d body=%s, want 400 COMMENT_ID_INPUT", target, response.Code, response.Body.String())
				}
			})
			t.Run(action+" "+id+" from a person", func(t *testing.T) {
				response := dispatchRequest(t, handler, http.MethodPost, target, map[string]any{}, "alice")
				code, _ := refusalOf(t, response)
				if response.Code != http.StatusBadRequest || code != "COMMENT_ID_INPUT" {
					t.Fatalf("POST %s as alice: status=%d body=%s, want 400 COMMENT_ID_INPUT", target, response.Code, response.Body.String())
				}
			})
		}
	}
}
