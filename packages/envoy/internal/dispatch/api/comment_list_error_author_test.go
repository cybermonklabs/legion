package api

import (
	"log/slog"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestTheAuthorOfAnOlderErrorTextLeavesTheCommentListUnchanged: a reader that holds the list from before the key fill is
// told that nothing changed. The control has the trigger function from before the fill's step.
func TestTheAuthorOfAnOlderErrorTextLeavesTheCommentListUnchanged(t *testing.T) {
	t.Parallel()
	for _, mark := range []struct {
		name    string
		earlier bool
		want    int
	}{{"the fill", false, http.StatusNotModified}, {"control: the earlier function", true, http.StatusOK}} {
		t.Run(mark.name, func(t *testing.T) {
			t.Parallel()
			handler, database, _, _ := newRegisteredTestServer(t, testServerOptions{})
			issue := createInteractionIssue(t, handler, "OLDERR", "An older error text", "A spec")
			comment := createReferenceAPIComment(t, handler, issue.Key, "A comment that an agent could not take.")
			seedExec(t, database, "the failed delivery", `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, error)
				values ($1, 'session:ses_older', 1, 'steer', 'ses_older', 'failed', 'No active model on session')`, comment.ID)
			seedExec(t, database, "its receipt", `with bumped as (update issues set last_seq = last_seq + 1 where key = $1 returning last_seq)
				insert into events (issue_key, seq, type, actor, payload, notify)
				select $1, last_seq, 'comment.delivery', '{"kind":"session","id":"ses_older"}', jsonb_build_object('comment_id', $2::text,
					'target', 'session:ses_older', 'attempt', 1, 'state', 'failed', 'error', 'No active model on session'), false from bumped`, issue.Key, comment.ID)
			if mark.earlier {
				function, err := store.RowSecurityErrorAuthorMarkDownSQL()
				if err != nil {
					t.Fatal(err)
				}
				seedExec(t, database, "the earlier function", function)
			}
			target := commentListOf(issue.Key)
			held := commentListValidator(t, handler, target, "GET "+target)

			if err := database.FillKeys(t.Context(), slog.New(slog.DiscardHandler)); err != nil {
				t.Fatal(err)
			}
			if named := countRows(t, database, `select count(*) from comment_deliveries where comment_id = $1 and error_author ->> 'id' = 'ses_older'`, comment.ID); named != 1 {
				t.Fatalf("the fill named the author of %d error texts, want 1", named)
			}
			if again := listRead(t, handler, target, listReadOptions{trees: true, etag: held}); again.Code != mark.want {
				t.Errorf("after the fill the comment list answers %d to its earlier ETag, want %d", again.Code, mark.want)
			}
		})
	}
}
