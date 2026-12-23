package api

import (
	"net/http"
	"net/url"
	"testing"
)

// Each read is made while the post it gives the words of stands, and again after its author
// deletes it. A comment's blocks read then says the comment is deleted and gives no block; the
// related-item check and the document's citing rows no longer find the post at all, since the
// delete took the words they found it by.
func TestEveryReadThatGivesADeletedPostsWordsAsPartOfAnotherGivesNoneOfThem(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "TEST", "Posts other reads quote", "before")
	cited := createProjectDocument(t, handler, "TEST", "Cited notes", "# Cited notes\n\nAlpha bravo.\n")
	related := func(match string) string {
		return "/api/v1/projects/TEST/related?" + url.Values{"title": {match + " calibration"}, "keywords_only": {"true"}}.Encode()
	}
	comment := func(t *testing.T, body string) (postCopies, func()) {
		created := createThreadComment(t, handler, issue.Key, map[string]any{"body": body}, "alice")
		return postCopies{kind: "comment", id: created.ID, by: "alice"}, func() { deleteThreadComment(t, handler, created.ID, "alice") }
	}
	message := func(t *testing.T, body string) (postCopies, func()) {
		created := createIssueMessage(t, handler, issue.Key, map[string]any{"body": body}, "alice")
		return postCopies{kind: "message", id: created.ID, by: "alice"}, func() { deleteIssueMessage(t, handler, created.ID, "alice") }
	}

	rows := []struct {
		read  string
		write func(t *testing.T, letter, phrase string) (post postCopies, path string, withdraw func())
	}{
		{"1.6 GET /api/v1/comments/{id}/blocks", func(t *testing.T, _, phrase string) (postCopies, string, func()) {
			post, withdraw := comment(t, phrase+" as written.\n\nThe second paragraph.")
			post.posts = 1
			return post, "/api/v1/comments/" + post.id + "/blocks", withdraw
		}},
		{"1.22 GET /api/v1/projects/{key}/related, a comment it finds", func(t *testing.T, letter, phrase string) (postCopies, string, func()) {
			match := "quokkafound" + letter
			post, withdraw := comment(t, match+" calibration drifted, "+phrase+".")
			refreshTermStats(t, database, "TEST")
			post.absent = true
			return post, related(match), withdraw
		}},
		{"1.22 GET /api/v1/projects/{key}/related, a message it finds", func(t *testing.T, letter, phrase string) (postCopies, string, func()) {
			match := "quokkafound" + letter
			post, withdraw := message(t, match+" calibration drifted, "+phrase+".")
			refreshTermStats(t, database, "TEST")
			post.absent = true
			return post, related(match), withdraw
		}},
		{"1.24 GET /api/v1/artifacts/{id}/references, a comment that cites it", func(t *testing.T, _, phrase string) (postCopies, string, func()) {
			post, withdraw := comment(t, phrase+" is in dispatch://TEST/artifact/"+cited.Slug)
			post.absent = true
			return post, "/api/v1/artifacts/" + cited.ID + "/references", withdraw
		}},
		{"1.24 GET /api/v1/artifacts/{id}/references, a message that cites it", func(t *testing.T, _, phrase string) (postCopies, string, func()) {
			post, withdraw := message(t, phrase+" is in dispatch://TEST/artifact/"+cited.Slug)
			post.absent = true
			return post, "/api/v1/artifacts/" + cited.ID + "/references", withdraw
		}},
	}
	for index, row := range rows {
		t.Run(row.read, func(t *testing.T) {
			letter := string(rune('a' + index))
			phrase := "zarquonquoted" + letter
			post, path, withdraw := row.write(t, letter, phrase)
			before := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			if before.Code != http.StatusOK {
				t.Fatalf("%s before the delete: status=%d body=%s", row.read, before.Code, before.Body.String())
			}
			requireStandingPostRead(t, row.read, before.Body.Bytes(), phrase, post)

			withdraw()

			after := dispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
			if after.Code != http.StatusOK {
				t.Fatalf("%s after the delete: status=%d body=%s", row.read, after.Code, after.Body.String())
			}
			requireDeletedPostRead(t, row.read, after.Body.Bytes(), phrase, post)
		})
	}
}
