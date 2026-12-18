package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// rejectedWords is the text the insert suggestion of these rows put in the spec.
const rejectedWords = "zarquonrejected"

// suggestionToReject is a pending insert suggestion on a browser's insert mark around
// rejectedWords, in the first paragraph of a spec of two, with the id of the paragraph it stands
// in and the token that paragraph carried once the suggestion was made, as a reader's view read
// them before it rejects, and the id of the other paragraph.
type suggestionToReject struct {
	documentService *docs.Service
	handler         http.Handler
	database        *store.Store
	artifactID      string
	comment         model.Comment
	spanned         string
	token           string
	other           string
}

func newSuggestionToReject(t *testing.T) suggestionToReject {
	t.Helper()
	documentService, handler, database := browserDocumentService(t)
	issue := createInteractionIssue(t, handler, "TEST", "A reject held to its block",
		"The "+rejectedWords+" brown fox\n\nThe second paragraph.")
	writeBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
		Kind:  docs.MarkSuggestion,
		ID:    "m-insert",
		Attrs: browserSuggestionAttrs("m-insert", "user:alice", "insert"),
	}, rejectedWords+" ")
	comment := createThreadComment(t, handler, issue.Key, map[string]any{
		"body":       "Add this word.",
		"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-insert"},
		"suggestion": map[string]string{"replace_with": rejectedWords + " "},
	}, "alice")
	if comment.Anchor == nil || comment.Anchor.BlockID == nil {
		t.Fatalf("the suggestion's anchor = %#v, want it naming the paragraph it stands in", comment.Anchor)
	}
	fixture := suggestionToReject{
		documentService: documentService, handler: handler, database: database,
		artifactID: issue.PrimaryArtifactID, comment: comment, spanned: *comment.Anchor.BlockID,
	}
	blocks := decodeBody[[]model.ArtifactBlock](t, dispatchRequest(
		t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	for _, block := range blocks {
		switch {
		case block.ID == fixture.spanned:
			fixture.token = block.Token
		case block.Type == "paragraph":
			fixture.other = block.ID
		}
	}
	if fixture.token == "" || fixture.other == "" {
		t.Fatalf("the spec's blocks = %#v, want the suggestion's paragraph %s with its token, and another paragraph", blocks, fixture.spanned)
	}
	return fixture
}

// edit applies a replace of find with with to the spec, as another writer's edit does after the
// reader's view read it.
func (f suggestionToReject) edit(t *testing.T, find, with string) {
	t.Helper()
	if response := editDocument(t, f.handler, f.artifactID, map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": find, "with": with}},
	}); response.Code != http.StatusOK {
		t.Fatalf("the edit of %q: status=%d body=%s", find, response.Code, response.Body.String())
	}
}

// text is the spec's live markdown.
func (f suggestionToReject) text(t *testing.T) string {
	t.Helper()
	markdown, err := f.documentService.Text(context.Background(), f.artifactID)
	if err != nil {
		t.Fatalf("read the spec: %v", err)
	}
	return markdown
}

// rejectRoutes are the two routes of a reject, each sending precondition in its body where it is
// not nil.
var rejectRoutes = []struct {
	name   string
	reject func(t *testing.T, handler http.Handler, id string, precondition *model.EditPrecondition) *httptest.ResponseRecorder
}{
	{
		name: "POST /api/v1/comments/{id}/reject",
		reject: func(t *testing.T, handler http.Handler, id string, precondition *model.EditPrecondition) *httptest.ResponseRecorder {
			body := map[string]any{}
			if precondition != nil {
				body["precondition"] = precondition
			}
			return dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+id+"/reject", body, "alice")
		},
	},
	{
		name: "PUT /api/v2/comments/{id}/state",
		reject: func(t *testing.T, handler http.Handler, id string, precondition *model.EditPrecondition) *httptest.ResponseRecorder {
			body := map[string]any{"state": "rejected"}
			if precondition != nil {
				body["precondition"] = precondition
			}
			return dispatchRequest(t, handler, http.MethodPut, "/api/v2/comments/"+id+"/state", body, "alice")
		},
	},
}

// A reject held to the token of the paragraph its suggestion stands in, as the reader's view read
// it, on both routes. Another writer's change inside that paragraph after the read refuses the
// reject 409 PRECONDITION_FAILED with the edit route's body - the mismatch and the token the
// paragraph carries now - and writes nothing: the suggestion stays pending, its words stay in the
// document, and no version is written. A change in the other paragraph leaves the precondition
// met, and the reject applies and writes the document's next version in its own request (the
// service settles nothing on its own here: its settle delay is an hour). A reject with no
// precondition is today's reject: a change inside its paragraph does not stop it, and it writes no
// version, leaving that to the settlement.
//
// Controls: commentActionAs passing nil to RejectSuggestion, so the precondition never reaches the
// write, fails the "inside" rows at their 409 expectation, the reject answering 200; commentActionAs
// with its SettleVersion call dropped fails the "other" rows at "want the version the reject wrote
// in its own request"; that call made for every reject, its precondition gate dropped, fails the
// "none" rows at "want no version written in the reject's request".
func TestARejectIsHeldToTheTokenOfTheBlockItsSuggestionStandsIn(t *testing.T) {
	t.Parallel()
	for _, route := range rejectRoutes {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			t.Run("inside: a change in the spanned block refuses it and writes nothing", func(t *testing.T) {
				t.Parallel()
				f := newSuggestionToReject(t)
				f.edit(t, "fox", "dog")
				before := latestVersion(t, f.database, f.artifactID).Number

				response := route.reject(t, f.handler, f.comment.ID, &model.EditPrecondition{
					Blocks: []model.EditBlockPrecondition{{ID: f.spanned, Token: f.token}},
				})

				if response.Code != http.StatusConflict {
					t.Fatalf("the reject after a change in its paragraph: status=%d body=%s, want 409 PRECONDITION_FAILED", response.Code, response.Body.String())
				}
				refusal := decodeBody[editPreconditionError](t, response)
				if refusal.Code != "PRECONDITION_FAILED" || len(refusal.Mismatches) != 1 || refusal.Mismatches[0].BlockID != f.spanned {
					t.Fatalf("the refusal = %#v, want PRECONDITION_FAILED naming the suggestion's paragraph %s", refusal, f.spanned)
				}
				if len(refusal.Current.Blocks) != 1 || refusal.Current.Blocks[0].ID != f.spanned || refusal.Current.Blocks[0].Token == f.token {
					t.Fatalf("the refusal's current blocks = %#v, want paragraph %s at the token it carries now", refusal.Current.Blocks, f.spanned)
				}
				if read := readThreadComment(t, f.handler, f.comment.ID); read.Resolved || read.Suggestion == nil || read.Suggestion.Accepted != nil {
					t.Fatalf("the suggestion after the refused reject = resolved %t, suggestion %#v; want it pending", read.Resolved, read.Suggestion)
				}
				if text := f.text(t); !strings.Contains(text, rejectedWords) {
					t.Fatalf("the spec after the refused reject = %q, want the suggestion's words kept", text)
				}
				if after := latestVersion(t, f.database, f.artifactID).Number; after != before {
					t.Fatalf("the latest version after the refused reject = %d, want %d: a refused reject writes nothing", after, before)
				}
			})
			t.Run("other: a change in another block lets it apply and it writes its version", func(t *testing.T) {
				t.Parallel()
				f := newSuggestionToReject(t)
				f.edit(t, "second", "other")
				before := latestVersion(t, f.database, f.artifactID).Number

				response := route.reject(t, f.handler, f.comment.ID, &model.EditPrecondition{
					Blocks: []model.EditBlockPrecondition{{ID: f.spanned, Token: f.token}},
				})

				if response.Code != http.StatusOK {
					t.Fatalf("the reject after a change in the other paragraph: status=%d body=%s, want 200", response.Code, response.Body.String())
				}
				if read := readThreadComment(t, f.handler, f.comment.ID); read.Suggestion == nil || read.Suggestion.Accepted == nil || *read.Suggestion.Accepted {
					t.Fatalf("the suggestion after the reject = %#v, want it rejected", read.Suggestion)
				}
				if text := f.text(t); strings.Contains(text, rejectedWords) {
					t.Fatalf("the spec after the reject = %q, want the suggestion's words taken out", text)
				}
				if after := latestVersion(t, f.database, f.artifactID).Number; after != before+1 {
					t.Fatalf("the latest version after the reject = %d, want the version the reject wrote in its own request, %d", after, before+1)
				}
			})
			t.Run("none: a reject with no precondition is today's", func(t *testing.T) {
				t.Parallel()
				f := newSuggestionToReject(t)
				f.edit(t, "fox", "dog")
				before := latestVersion(t, f.database, f.artifactID).Number

				response := route.reject(t, f.handler, f.comment.ID, nil)

				if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"accepted":false`) {
					t.Fatalf("the reject with no precondition: status=%d body=%s, want 200 with the suggestion rejected", response.Code, response.Body.String())
				}
				if text := f.text(t); strings.Contains(text, rejectedWords) {
					t.Fatalf("the spec after the reject = %q, want the suggestion's words taken out", text)
				}
				if after := latestVersion(t, f.database, f.artifactID).Number; after != before {
					t.Fatalf("the latest version after the reject = %d, want no version written in the reject's request (%d): the settlement writes it", after, before)
				}
			})
		})
	}
}
