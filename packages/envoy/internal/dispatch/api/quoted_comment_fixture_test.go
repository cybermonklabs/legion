package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type quotedCommentRig struct {
	handler   http.Handler
	database  *store.Store
	documents *docs.Service
	issue     string
	artifact  string
}

func newQuotedCommentRig(t *testing.T, markdown string) quotedCommentRig {
	t.Helper()
	handler, database, documents := sourceDocumentServer(t, nil)
	issue := createInteractionIssue(t, handler, "TEST", t.Name(), markdown)
	return quotedCommentRig{handler, database, documents, issue.Key, issue.PrimaryArtifactID}
}

func (r quotedCommentRig) issueRoute() string {
	return "/api/v2/issues/" + r.issue + "/quoted-comments"
}

func (r quotedCommentRig) artifactRoute() string {
	return "/api/v2/artifacts/" + r.artifact + "/quoted-comments"
}

func (r quotedCommentRig) textRoute() string {
	return "/api/v1/artifacts/" + r.artifact + "/text"
}

func (r quotedCommentRig) peer(t *testing.T) *syncedPeer {
	t.Helper()
	peer := connectBrowserPeer(t, r.documents, r.artifact)
	t.Cleanup(peer.close)
	return peer
}

func (r quotedCommentRig) edit(t *testing.T, ops ...map[string]any) {
	t.Helper()
	path := "/api/v1/artifacts/" + r.artifact + "/edits"
	res := dispatchRequest(t, r.handler, http.MethodPost, path, map[string]any{"ops": ops}, "alice")
	if res.Code != http.StatusOK {
		t.Fatalf("POST %s: status=%d body=%s", path, res.Code, res.Body.String())
	}
}

type quotedCommentText struct {
	sourceTextAnswer
	Version   *int `json:"version"`
	Unsettled bool `json:"unsettled"`
}

func (r quotedCommentRig) read(t *testing.T) quotedCommentText {
	t.Helper()
	return decodeBody[quotedCommentText](t, r.readTree(t, r.textRoute()))
}

func (r quotedCommentRig) readPinned(t *testing.T, version int) *sourceTextNode {
	t.Helper()
	path := fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", r.artifact, version)
	answer := decodeBody[struct {
		Number int             `json:"number"`
		Tree   *sourceTextNode `json:"markdown_tree"`
	}](t, r.readTree(t, path))
	if answer.Number != version || answer.Tree == nil {
		t.Fatalf("GET %s: version=%d tree=%v, want version %d and its tree", path, answer.Number, answer.Tree, version)
	}
	return answer.Tree
}

func (r quotedCommentRig) readTree(t *testing.T, path string) *httptest.ResponseRecorder {
	t.Helper()
	req := newDispatchRequest(t, http.MethodGet, path, nil, "alice")
	req.Header.Set("Dispatch-Trees", "1")
	res := httptest.NewRecorder()
	r.handler.ServeHTTP(res, req)
	if res.Code != http.StatusOK {
		t.Fatalf("GET %s with Dispatch-Trees: 1: status=%d body=%s", path, res.Code, res.Body.String())
	}
	return res
}

func (text quotedCommentText) pinnedVersion(t *testing.T) int {
	t.Helper()
	if text.Unsettled || text.Version == nil {
		t.Fatalf("text read returned unsettled=%t version=%v for %q, want a settled version", text.Unsettled, text.Version, text.Markdown)
	}
	return *text.Version
}

func quotedBlock(t *testing.T, tree *sourceTextNode, at int) (id, text string) {
	t.Helper()
	if tree == nil || len(tree.Content) <= at {
		t.Fatalf("served tree lacks top-level block %d: %#v", at, tree)
	}
	block := tree.Content[at]
	id, _ = block.Attrs[pmdoc.BlockIDAttr].(string)
	var words strings.Builder
	walkQuotedText(block, func(node sourceTextNode) { words.WriteString(node.Text) })
	return id, words.String()
}

func (text quotedCommentText) block(t *testing.T, at int) (id, words string) {
	t.Helper()
	id, words = quotedBlock(t, text.Tree, at)
	if id == "" || words == "" {
		t.Fatalf("served block %d needs an ID and text, got blockId=%q text=%q", at, id, words)
	}
	return id, words
}

func walkQuotedText(node sourceTextNode, text func(sourceTextNode)) {
	if node.Type == "text" {
		text(node)
	}
	for _, child := range node.Content {
		walkQuotedText(child, text)
	}
}

func quotedPlace(first, last, prefix, suffix string) map[string]any {
	return map[string]any{"first_block": first, "last_block": last, "prefix": prefix, "suffix": suffix}
}

func quotedToken(artifact, quote, token string, place map[string]any) map[string]any {
	return map[string]any{"artifact": artifact, "quote": quote, "token": token, "place": place}
}

func quotedOccurrence(quote string, version, occurrence int) map[string]any {
	return map[string]any{"artifact": "spec", "quote": quote, "version": version, "occurrence": occurrence}
}

func quotedBody(quoted map[string]any) map[string]any {
	return map[string]any{"body": "Comment on the selected words", "quoted": quoted}
}

type quotedMarkPiece struct{ block, before, text string }

func (r quotedCommentRig) lands(t *testing.T, path string, quoted map[string]any, want ...quotedMarkPiece) (*sourceTextNode, string) {
	t.Helper()
	res := dispatchRequest(t, r.handler, http.MethodPost, path, quotedBody(quoted), "alice")
	if res.Code != http.StatusCreated {
		t.Fatalf("POST %s: status=%d body=%s, want 201 with a mark on the quoted place", path, res.Code, strings.TrimSpace(res.Body.String()))
	}
	comment := decodeBody[model.Comment](t, res)
	a := comment.Anchor
	if comment.ID == "" || a == nil || a.ArtifactID != r.artifact || a.MarkID == "" || a.Version <= 0 || a.Orphaned ||
		strings.Join(strings.Fields(a.Quote), " ") != strings.Join(strings.Fields(quoted["quote"].(string)), " ") {
		t.Fatalf("comment %q anchor = %#v, want a mark-backed quote on %s for %q", comment.ID, a, r.artifact, quoted["quote"])
	}
	// The response can name a nested block (for example, a paragraph inside a callout).
	// The served mark below checks which top-level block holds the quote.
	if len(want) == 1 && (a.BlockID == nil || *a.BlockID == "") {
		t.Errorf("anchor = %#v, want a containing block", a)
	}
	tree := r.read(t).Tree
	if tree == nil {
		t.Fatal("no markdown_tree in the text read after writing the mark")
	}
	var got []quotedMarkPiece
	for _, block := range tree.Content {
		id, _ := block.Attrs[pmdoc.BlockIDAttr].(string)
		var preceding strings.Builder
		marked := false
		walkQuotedText(block, func(node sourceTextNode) {
			for _, mark := range node.Marks {
				if mark.Type != string(docs.MarkComment) || mark.Attrs["id"] != a.MarkID {
					continue
				}
				if marked {
					last := &got[len(got)-1]
					last.text += node.Text
				} else {
					got = append(got, quotedMarkPiece{id, preceding.String(), node.Text})
					marked = true
				}
				preceding.WriteString(node.Text)
				return
			}
			marked = false
			preceding.WriteString(node.Text)
		})
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("served mark %s (block, preceding text, marked text) = %#v, want %#v", a.MarkID, got, want)
	}
	return tree, a.MarkID
}

type quotedCommentWrites struct {
	comments, versions int
	marks              []docs.TextAnchorSegment
}

func (r quotedCommentRig) writes(t *testing.T) quotedCommentWrites {
	t.Helper()
	var got quotedCommentWrites
	// Count every comment: a wrong implementation could write an unanchored comment or write it to a wrong owner.
	if err := r.database.Pool.QueryRow(t.Context(), `select (select count(*) from comments),
		(select count(*) from artifact_versions where artifact_id = $1)`, r.artifact).Scan(&got.comments, &got.versions); err != nil {
		t.Fatalf("read comment and version counts: %v", err)
	}
	// The HTTP tree omits a mark that has no readable comment. Check the live sources as well,
	// so an orphan mark written before a refusal does not pass the row.
	text, err := r.documents.TextWithAsks(docs.WithTextSources(t.Context()), r.artifact, false)
	if err != nil {
		t.Fatalf("read raw anchor marks: %v", err)
	}
	got.marks = text.Sources.Anchors
	return got
}

func (r quotedCommentRig) refuses(t *testing.T, path string, body map[string]any, status int, code string, names ...string) {
	t.Helper()
	before := r.writes(t)
	res := dispatchRequest(t, r.handler, http.MethodPost, path, body, "alice")
	if after := r.writes(t); !reflect.DeepEqual(after, before) {
		t.Errorf("POST %s changed comments, versions or marks: before=%+v after=%+v", path, before, after)
	}
	if res.Code != status || !json.Valid(res.Body.Bytes()) {
		t.Fatalf("POST %s: status=%d body=%s, want %d %s", path, res.Code, strings.TrimSpace(res.Body.String()), status, code)
	}
	expectRefusal(t, "POST "+path, res, status, code, names...)
}
