package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestARelationAnswersPastAnUnreadableNodeOnlyTheOtherDirectionLinks(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "UNREAD")
	issue := createReferenceAPIIssue(t, handler, "UNREAD")
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "UNREAD", "title": "Supporting dossier",
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("create linked issue: status=%d body=%s", response.Code, response.Body.String())
	}
	other := decodeBody[model.Issue](t, response)
	document := uploadDocument(t, handler, "/api/v1/issues/"+other.Key, "linked.md", "# Linked\n\nA document the issue links to.\n").Artifact
	linked := createReferenceAPIComment(t, handler, other.Key, "A comment the issue links to.")
	createReferenceAPIComment(t, handler, issue.Key,
		"It links dispatch://"+other.Key+"/comment/"+linked.ID+" and dispatch://"+other.Key+"/artifact/"+document.Slug+".")
	citing := createReferenceAPIComment(t, handler, other.Key, "It cites dispatch://"+issue.Key+".")
	createReferenceAPIComment(t, handler, other.Key, "It cites dispatch://"+issue.Key+" as well.")

	v1, v2 := "/api/v1/issues/"+issue.Key+"/references", "/api/v2/issues/"+issue.Key+"/references"
	const out, in, both, neither = "out", "in", "both", ""
	reads := []struct{ name, target, fails string }{
		{"the v1 whole read", v1, both},
		{"the v1 counts", v1 + "?counts=only", both},
		{"a v1 page out", v1 + "?direction=out&limit=1", both},
		{"a v1 page in", v1 + "?direction=in&limit=1", both},
		{"a v1 page in past its end", v1 + "?direction=in&offset=50", both},
		{"the v2 links", v2 + "?relation=links", out},
		{"a v2 links page past its end", v2 + "?relation=links&offset=50", neither},
		{"the v2 members", v2 + "?relation=members", neither},
		{"the v2 linked_from", v2 + "?relation=linked_from", in},
		{"a v2 linked_from page past its end", v2 + "?relation=linked_from&offset=50", neither},
	}
	send := func(target string) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	}
	readable := make([]*httptest.ResponseRecorder, len(reads))
	for index, read := range reads {
		readable[index] = send(read.target)
		if readable[index].Code != http.StatusOK {
			t.Fatalf("%s before any author is broken: status=%d body=%s", read.name, readable[index].Code, readable[index].Body.String())
		}
	}
	for _, rows := range []struct {
		relation string
		total    int
	}{{"links", 2}, {"members", 1}, {"linked_from", 2}} {
		if total := decodeBody[page[referenceRowV2]](t, send(v2+"?relation="+rows.relation)).Total; total != rows.total {
			t.Fatalf("the v2 %s of %s holds %d rows, want the fixture's %d", rows.relation, issue.Key, total, rows.total)
		}
	}

	for _, broken := range []struct {
		direction, comment string
	}{{out, linked.ID}, {in, citing.ID}} {
		restore := breakCommentAuthor(t, database, broken.comment)
		for index, read := range reads {
			got := send(read.target)
			if read.fails == both || read.fails == broken.direction {
				if got.Code != http.StatusInternalServerError {
					t.Errorf("%s with the author of the comment %s, %s, broken: status=%d body=%s, want 500 as before",
						read.name, broken.comment, broken.direction, got.Code, got.Body.String())
				}
				continue
			}
			want := readable[index]
			if got.Code != http.StatusOK || !bytes.Equal(got.Body.Bytes(), want.Body.Bytes()) || got.Header().Get("ETag") != want.Header().Get("ETag") {
				t.Errorf("%s with the author of the comment %s, %s, broken: status=%d ETag %s body=%s; want 200, ETag %s and the bytes it answered before: %s",
					read.name, broken.comment, broken.direction, got.Code, got.Header().Get("ETag"), got.Body.String(),
					want.Header().Get("ETag"), want.Body.String())
			}
		}
		restore()
	}
}

func breakCommentAuthor(t *testing.T, database *store.Store, comment string) (restore func()) {
	t.Helper()
	ctx := context.Background()
	var author string
	if err := database.Pool.QueryRow(ctx, `select author::text from comments where id = $1::uuid`, comment).Scan(&author); err != nil {
		t.Fatalf("read the author of the comment %s: %v", comment, err)
	}
	if tag, err := database.Pool.Exec(ctx, `update comments set author = '"alice"'::jsonb where id = $1::uuid`, comment); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("write an author that is no actor on the comment %s: %v", comment, err)
	}
	return func() {
		t.Helper()
		if tag, err := database.Pool.Exec(ctx, `update comments set author = $2::jsonb where id = $1::uuid`, comment, author); err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("restore the author of the comment %s: %v", comment, err)
		}
	}
}
