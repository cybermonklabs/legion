package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/vectorsets"
	"github.com/sjawhar/envoy/internal/testwait"
)

// deletedSearchWord is the word every document of a deleted-document fixture holds and no other
// text of it does, so a keyword search for it finds exactly those documents.
const deletedSearchWord = "quollsurvey"

// deletedDecisionsHeading is the heading of the one section of the fixture's decisions.md: the
// block the /api/v2 Keep names.
const deletedDecisionsHeading = "## Keep the store"

// deletedSubjectKind is which document of the fixture a route of deletedDocumentAnswers is driven
// against: the issue's document and the project's document, which DELETE /api/v1/artifacts/{id}
// deletes, and the issue's decisions.md, to drive the routes that read an issue's decisions.
// decisions.md is seeded below the routes, as a release before this one stored it, since an issue
// takes no new decisions document (409 DECISIONS_ARE_NODES), and the test writes its deleted mark
// in its row, as a delete writes it.
type deletedSubjectKind int

const (
	deletedIssueDocument deletedSubjectKind = iota
	deletedProjectDocument
	deletedDecisionsDocument
)

// deletedSubject is one document of a deleted-document fixture: its row, its dispatch:// address,
// its block ask's block and ask, a suggestion anchored in it (the issue's document alone), the
// address of the document of the same owner that links to it, the address of alice's pre-mortem
// lens on it (the issue's document alone: a lens stands under an issue), and, for decisions.md, the
// heading block that opens its section, which the /api/v2 Keep names.
type deletedSubject struct {
	kind       deletedSubjectKind
	name       string
	artifact   model.Artifact
	ref        string
	block      string
	decision   string
	ask        string
	suggestion string
	linkRef    string
	lens       string
	latest     int
}

// deletedFixture is a project, an issue of it, and the documents a test deletes: the issue's and
// the project's, each written twice, the second version holding a block ask, each with a comment, a
// review, alice's read mark and a link from another document of its owner, a pre-mortem lens on
// the issue's, and the issue's decisions.md.
type deletedFixture struct {
	handler   http.Handler
	database  *store.Store
	project   string
	issue     string
	issueDoc  deletedSubject
	projDoc   deletedSubject
	decisions deletedSubject
}

// deletedDocumentText is the second version of a fixture's document: a paragraph holding the
// words a suggestion and an anchor quote, the search word, and a block ask whose block id is block.
func deletedDocumentText(title, block string) string {
	return "# " + title + "\n\nThe second version of the design, which the review reads: the marbled " + deletedSearchWord +
		" counts.\n\n:::ask{#" + block + " urgency=\"med\" multiple=\"false\"}\nWhich store keeps the records of " + title +
		"?\n\n- Postgres: The store Dispatch runs on.\n- Files: A directory beside it.\n:::\n"
}

// askOfBlock is the id of the ask the read at asks lists for block of document, failing the test
// where it lists none.
func askOfBlock(t *testing.T, handler http.Handler, asks, document, block string) string {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, asks, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("read %s: status=%d body=%s", asks, response.Code, response.Body.String())
	}
	var rows []struct {
		ID            string `json:"id"`
		BlockID       string `json:"block_id"`
		BlockArtifact struct {
			ID string `json:"id"`
		} `json:"block_artifact"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &rows); err != nil {
		t.Fatalf("decode %s: %v; body=%s", asks, err, response.Body.String())
	}
	for _, row := range rows {
		if row.BlockID == block && row.BlockArtifact.ID == document {
			return row.ID
		}
	}
	t.Fatalf("%s lists no ask of block %s of %s: %s", asks, block, document, response.Body.String())
	return ""
}

// awaitLinked waits until GET /api/v1/references?to=ref holds an edge from the document linkID.
func awaitLinked(t *testing.T, handler http.Handler, ref, linkID string) {
	t.Helper()
	testwait.UntilPolling(t, 20*time.Millisecond, "the reference index to hold the link to "+ref, func() (string, bool) {
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/references?to="+url.QueryEscape(ref), nil, "alice")
		if response.Code != http.StatusOK {
			return response.Body.String(), false
		}
		return response.Body.String(), slices.ContainsFunc(decodeBody[model.GraphReferences](t, response).Edges,
			func(edge model.GraphEdge) bool { return edgeFrom(edge, linkID) })
	})
}

// edgeFrom reports whether edge's far end is the document id or a block of it, as a mention a
// document's text writes is.
func edgeFrom(edge model.GraphEdge, id string) bool {
	return edge.Node.ID == id || (edge.Node.Parent != nil && edge.Node.Parent.ID == id)
}

// newDeletedFixture builds the fixture on a server of its own, named by key, every document
// settled and every link indexed, nothing deleted yet. The server holds a stand-in model group for
// Rewrite and Define that answers nothing, so a Define the walk sends reaches the route's own
// refusal of a deleted document rather than the refusal of a server with no model group.
func newDeletedFixture(t *testing.T, key string) *deletedFixture {
	t.Helper()
	stand := modeltest.New(t)
	handler, database, deps := newTestServer(t, testServerOptions{
		rewriteDefine: NewRewriteDefine(RewriteDefineConfig{Model: standInModel(stand.URL), Rules: reviewer.DefaultRules}),
	})
	issue := createInteractionIssue(t, handler, key, "Documents a delete takes", "The spec.\n")
	f := &deletedFixture{handler: handler, database: database, project: key, issue: issue.Key}
	issueOwner, projectOwner := "/api/v1/issues/"+issue.Key, "/api/v1/projects/"+key
	build := func(kind deletedSubjectKind, owner, refOwner, name, block string) deletedSubject {
		uploadDocument(t, handler, owner, name, "# "+name+"\n\nThe first version of the design.\n")
		artifact := uploadDocument(t, handler, owner, name, deletedDocumentText(name, block)).Artifact
		return deletedSubject{
			kind: kind, name: name, artifact: artifact, block: block,
			ref: "dispatch://" + refOwner + "/artifact/" + artifact.Slug, latest: 2,
		}
	}
	f.issueDoc = build(deletedIssueDocument, issueOwner, issue.Key, "design.md", "design_ask")
	f.projDoc = build(deletedProjectDocument, projectOwner, key, "notes.md", "notes_ask")
	// decisions.md, seeded below the routes, whose one section's heading the /api/v2 Keep names.
	documents := deps.Docs.(*docs.Service)
	decisions := seedDecisionsDocument(t, database, documents, issue.Key, "# Decisions\n\n"+deletedDecisionsHeading+"\n\nWe keep Postgres.\n")
	settleIssue(t, documents, issue.Key)
	heading := blockIDsByText(t, handler, decisions)[deletedDecisionsHeading]
	if heading == "" {
		t.Fatalf("decisions.md's heading %q has no block id", deletedDecisionsHeading)
	}
	f.decisions = deletedSubject{kind: deletedDecisionsDocument, name: "decisions.md",
		ref: "dispatch://" + issue.Key + "/artifact/" + refs.RetiredDecisionsSlug, decision: heading,
		artifact: model.Artifact{ID: decisions, Slug: refs.RetiredDecisionsSlug, Name: "decisions.md"}}
	awaitSettled(t, database, f.issueDoc.artifact.ID, f.projDoc.artifact.ID, decisions)

	f.issueDoc.ask = askOfBlock(t, handler, issueOwner+"/asks", f.issueDoc.artifact.ID, f.issueDoc.block)
	f.projDoc.ask = askOfBlock(t, handler, "/api/v1/artifacts/"+f.projDoc.artifact.ID+"/asks", f.projDoc.artifact.ID, f.projDoc.block)
	suggestion := dispatchRequest(t, handler, http.MethodPost, issueOwner+"/comments", map[string]any{
		"body": "Say it plainly.", "anchor": map[string]any{"artifact": f.issueDoc.artifact.Slug, "quote": "second version"},
		"suggestion": map[string]any{"replace_with": "next version"},
	}, "alice")
	if suggestion.Code != http.StatusCreated {
		t.Fatalf("suggest a change to design.md: status=%d body=%s", suggestion.Code, suggestion.Body.String())
	}
	f.issueDoc.suggestion = decodeBody[writtenRecord](t, suggestion).ID
	lens := dispatchRequest(t, handler, http.MethodPost, issueOwner+"/lenses",
		map[string]any{"on": f.issueDoc.ref, "kind": graphstore.LensKindPreMortem}, "alice")
	if lens.Code != http.StatusCreated {
		t.Fatalf("invoke a pre-mortem on design.md: status=%d body=%s", lens.Code, lens.Body.String())
	}
	f.issueDoc.lens = decodeBody[lensInvoked](t, lens).Address
	if comment := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+f.projDoc.artifact.ID+"/comments",
		map[string]any{"body": "The notes read well."}, "alice"); comment.Code != http.StatusCreated {
		t.Fatalf("comment on notes.md: status=%d body=%s", comment.Code, comment.Body.String())
	}
	for _, subject := range []*deletedSubject{&f.issueDoc, &f.projDoc} {
		id := subject.artifact.ID
		if review := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+id+"/reviews",
			map[string]any{"state": "approved", "reason": "It reads well."}, "alice"); review.Code != http.StatusCreated {
			t.Fatalf("review %s: status=%d body=%s", subject.name, review.Code, review.Body.String())
		}
		if mark := dispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/document/"+id,
			map[string]any{"read_version": 1}, "alice"); mark.Code != http.StatusOK {
			t.Fatalf("mark %s read: status=%d body=%s", subject.name, mark.Code, mark.Body.String())
		}
		owner, refOwner := issueOwner, issue.Key
		if subject.kind == deletedProjectDocument {
			owner, refOwner = projectOwner, key
		}
		link := uploadDocument(t, handler, owner, "links-"+subject.name, "The design lives at "+subject.ref+".\n").Artifact
		subject.linkRef = "dispatch://" + refOwner + "/artifact/" + link.Slug
		awaitLinked(t, handler, subject.ref, link.ID)
	}
	// The related-item checks read the project's term statistics, which no write refreshes: one
	// pass counts every document above, so those checks list each before the delete.
	refreshTermStatsPass(t, database, key)
	return f
}

// deleteSubjects deletes the issue's and the project's documents as alice, and marks the issue's
// decisions.md deleted by alice in its row of artifact_deletions, as a delete marks a document,
// since the fixture also stores that document below the routes.
func (f *deletedFixture) deleteSubjects(t *testing.T) {
	t.Helper()
	removedDocument(t, f.handler, f.issueDoc.artifact.ID)
	removedDocument(t, f.handler, f.projDoc.artifact.ID)
	if _, err := f.database.Pool.Exec(context.Background(), `
		insert into artifact_deletions (artifact_id, deleted_at, deleted_by) values ($1, now(), '{"kind": "user", "id": "alice"}')
		on conflict (artifact_id) do update set deleted_at = excluded.deleted_at, deleted_by = excluded.deleted_by`,
		f.decisions.artifact.ID); err != nil {
		t.Fatalf("mark decisions.md deleted: %v", err)
	}
}

// requireDeletedAnswer fails unless response is 410 ARTIFACT_DELETED naming alice as the user
// who deleted the document, when, and dispatch artifact-restore.
func requireDeletedAnswer(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	var body struct {
		Code      string       `json:"code"`
		Error     string       `json:"error"`
		DeletedAt *time.Time   `json:"deleted_at"`
		DeletedBy *model.Actor `json:"deleted_by"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &body)
	if response.Code != http.StatusGone || body.Code != "ARTIFACT_DELETED" || body.DeletedAt == nil ||
		body.DeletedBy == nil || body.DeletedBy.Kind != "user" || body.DeletedBy.ID != "alice" ||
		!strings.Contains(body.Error, "dispatch artifact-restore") {
		t.Errorf("%s: status=%d body=%s, want 410 ARTIFACT_DELETED naming user alice, when, and dispatch artifact-restore",
			what, response.Code, response.Body.String())
	}
}

// deletedRoute is how a route of deletedDocumentAnswers is sent for one subject: the kinds of
// subject it is sent for, its target and its body (nil for none).
type deletedRoute struct {
	kinds  []deletedSubjectKind
	target func(f *deletedFixture, s deletedSubject) string
	body   func(f *deletedFixture, s deletedSubject) any
}

var (
	bothDocuments = []deletedSubjectKind{deletedIssueDocument, deletedProjectDocument}
	issueDocument = []deletedSubjectKind{deletedIssueDocument}
	projectOnly   = []deletedSubjectKind{deletedProjectDocument}
	decisionsOnly = []deletedSubjectKind{deletedDecisionsDocument}
)

// fixed is a body that is the same for every subject.
func fixed(body any) func(*deletedFixture, deletedSubject) any {
	return func(*deletedFixture, deletedSubject) any { return body }
}

// byID is a route under /api/<version>/artifacts/{id} for both documents.
func byID(version, suffix string, body func(*deletedFixture, deletedSubject) any) deletedRoute {
	return deletedRoute{kinds: bothDocuments, body: body, target: func(_ *deletedFixture, s deletedSubject) string {
		return "/api/" + version + "/artifacts/" + s.artifact.ID + strings.ReplaceAll(suffix, "{block_id}", s.block)
	}}
}

// bySlug is a route under /api/v1/<owner>/{key}/artifacts/{slug} for the document of kind.
func bySlug(kind deletedSubjectKind, suffix string, body func(*deletedFixture, deletedSubject) any) deletedRoute {
	return deletedRoute{kinds: []deletedSubjectKind{kind}, body: body, target: func(f *deletedFixture, s deletedSubject) string {
		owner := "/api/v1/issues/" + f.issue
		if kind == deletedProjectDocument {
			owner = "/api/v1/projects/" + f.project
		}
		return owner + "/artifacts/" + s.artifact.Slug + suffix
	}}
}

// sentAt is a route of kinds whose target target names.
func sentAt(kinds []deletedSubjectKind, target func(f *deletedFixture, s deletedSubject) string, body func(*deletedFixture, deletedSubject) any) deletedRoute {
	return deletedRoute{kinds: kinds, target: target, body: body}
}

// The bodies the route walk sends.
var (
	walkAsk = map[string]any{
		"question": "Which day does the walk end?", "options": []map[string]any{{"label": "Monday"}, {"label": "Friday"}},
	}
	walkComment = map[string]any{"body": "A comment the walk writes."}
	walkEdit    = map[string]any{"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": "A line the walk adds."}}}
	walkVersion = map[string]any{"summary": "Named by the walk."}
	walkReview  = map[string]any{"state": "approved", "reason": "Approved."}
	walkDigest  = strings.Repeat("0", 64)
)

// rename is the title correction the walk sends a document.
func rename(_ *deletedFixture, s deletedSubject) any {
	return map[string]any{"name": "renamed-" + s.name}
}

// upload is an upload under the deleted document's own name.
func upload(_ *deletedFixture, s deletedSubject) any {
	return map[string]any{"name": s.name, "content": "A text under a deleted name.\n"}
}

// anchored is body with an anchor on the deleted document's words.
func anchored(body map[string]any) func(*deletedFixture, deletedSubject) any {
	return func(_ *deletedFixture, s deletedSubject) any {
		out := map[string]any{"anchor": map[string]any{"artifact": s.artifact.Slug, "quote": "which the review reads"}}
		for key, value := range body {
			out[key] = value
		}
		return out
	}
}

// issueTarget is target under the fixture's issue, /api/<version>/issues/{key}.
func issueTarget(version, suffix string) func(*deletedFixture, deletedSubject) string {
	return func(f *deletedFixture, _ deletedSubject) string {
		return "/api/" + version + "/issues/" + f.issue + suffix
	}
}

// projectTarget is target under the fixture's project, /api/<version>/projects/{key}.
func projectTarget(version, suffix string) func(*deletedFixture, deletedSubject) string {
	return func(f *deletedFixture, _ deletedSubject) string {
		return "/api/" + version + "/projects/" + f.project + suffix
	}
}

// fixedTarget is a target that is the same for every subject.
func fixedTarget(target string) func(*deletedFixture, deletedSubject) string {
	return func(*deletedFixture, deletedSubject) string { return target }
}

// relatedText is the related-item check's subject, the fixture's search word.
var relatedText = map[string]any{"title": "The marbled " + deletedSearchWord, "text": "The marbled " + deletedSearchWord + " counts."}

// deletedRoutes is how the walk sends each route of deletedDocumentAnswers.
// TestADeletedDocumentAnswersEachRouteOfTheTable holds the two to each other, so a route added
// there fails until it is sent here.
var deletedRoutes = map[string]deletedRoute{
	"GET /api/v1/artifacts/{id}":                             byID("v1", "", nil),
	"PATCH /api/v1/artifacts/{id}":                           byID("v1", "", rename),
	"POST /api/v1/artifacts/{id}/approval-requests":          byID("v1", "/approval-requests", fixed(map[string]any{"summary": "Approve the walk."})),
	"GET /api/v1/artifacts/{id}/asks":                        byID("v1", "/asks", nil),
	"POST /api/v1/artifacts/{id}/asks":                       byID("v1", "/asks", fixed(walkAsk)),
	"GET /api/v1/artifacts/{id}/blocks":                      byID("v1", "/blocks", nil),
	"GET /api/v1/artifacts/{id}/blocks/{block_id}":           byID("v1", "/blocks/{block_id}", nil),
	"POST /api/v1/artifacts/{id}/blocks/{block_id}/keep":     byID("v1", "/blocks/{block_id}/keep", fixed(map[string]any{"text_sha256": walkDigest})),
	"GET /api/v1/artifacts/{id}/changes":                     byID("v1", "/changes?from=1&to=2", nil),
	"GET /api/v1/artifacts/{id}/comments":                    byID("v1", "/comments", nil),
	"POST /api/v1/artifacts/{id}/comments":                   byID("v1", "/comments", fixed(walkComment)),
	"POST /api/v1/artifacts/{id}/edits":                      byID("v1", "/edits", fixed(walkEdit)),
	"GET /api/v1/artifacts/{id}/events":                      byID("v1", "/events?limit=200", nil),
	"POST /api/v1/artifacts/{id}/plan-reviews":               byID("v1", "/plan-reviews", fixed(map[string]any{"version": 1})),
	"POST /api/v1/artifacts/{id}/rebuild":                    byID("v1", "/rebuild", fixed(map[string]any{})),
	"GET /api/v1/artifacts/{id}/references":                  byID("v1", "/references", nil),
	"GET /api/v1/artifacts/{id}/reviews":                     byID("v1", "/reviews", nil),
	"POST /api/v1/artifacts/{id}/reviews":                    byID("v1", "/reviews", fixed(walkReview)),
	"GET /api/v1/artifacts/{id}/spec-form":                   byID("v1", "/spec-form", nil),
	"GET /api/v1/artifacts/{id}/subscribers":                 byID("v1", "/subscribers", nil),
	"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}": byID("v1", "/subscribers/ses-walk-0123456789", nil),
	"GET /api/v1/artifacts/{id}/text":                        byID("v1", "/text", nil),
	"POST /api/v1/artifacts/{id}/versions":                   byID("v1", "/versions", fixed(walkVersion)),
	"GET /api/v1/artifacts/{id}/versions/{number}":           byID("v1", "/versions/1", nil),
	"POST /api/v1/artifacts/{id}/versions/{number}/reviews":  byID("v1", "/versions/2/reviews", fixed(walkReview)),
	"GET /api/v2/artifacts/{id}":                             byID("v2", "", nil),
	"PATCH /api/v2/artifacts/{id}":                           byID("v2", "", rename),
	"GET /api/v2/artifacts/{id}/asks":                        byID("v2", "/asks", nil),
	"GET /api/v2/artifacts/{id}/comments":                    byID("v2", "/comments", nil),
	"GET /api/v2/artifacts/{id}/events":                      byID("v2", "/events", nil),
	"GET /api/v2/artifacts/{id}/references":                  byID("v2", "/references", nil),
	"GET /api/v2/artifacts/{id}/reviews":                     byID("v2", "/reviews", nil),
	"POST /api/v2/artifacts/{id}/asks":                       byID("v2", "/asks", fixed(walkAsk)),
	"POST /api/v2/artifacts/{id}/comments":                   byID("v2", "/comments", fixed(walkComment)),
	"POST /api/v2/artifacts/{id}/reviews":                    byID("v2", "/reviews", fixed(walkReview)),
	"POST /api/v2/artifacts/{id}/edits":                      byID("v2", "/edits", fixed(walkEdit)),
	"POST /api/v2/artifacts/{id}/versions":                   byID("v2", "/versions", fixed(walkVersion)),
	"POST /api/v2/artifacts/{id}/approval-requests":          byID("v2", "/approval-requests", fixed(map[string]any{"summary": "Approve the walk."})),
	"POST /api/v2/artifacts/{id}/plan-reviews":               byID("v2", "/plan-reviews", fixed(map[string]any{"version": 1})),
	"POST /api/v2/artifacts/{id}/rebuilds":                   byID("v2", "/rebuilds", fixed(map[string]any{})),
	"GET /api/v2/artifacts/{id}/blocks/{block_id}":           byID("v2", "/blocks/{block_id}", nil),
	"GET /api/v2/artifacts/{id}/changes":                     byID("v2", "/changes?version_from=1&version_to=2", nil),
	"GET /api/v2/artifacts/{id}/versions":                    byID("v2", "/versions", nil),
	"GET /api/v2/artifacts/{id}/versions/{number}":           byID("v2", "/versions/1", nil),
	"GET /api/v2/artifacts/{id}/subscribers":                 byID("v2", "/subscribers", nil),
	"DELETE /api/v2/artifacts/{id}/subscribers/{session_id}": byID("v2", "/subscribers/ses-walk-0123456789", nil),

	"GET /api/v1/issues/{key}/artifacts/{slug}":                   bySlug(deletedIssueDocument, "", nil),
	"GET /api/v1/issues/{key}/artifacts/{slug}/blocks":            bySlug(deletedIssueDocument, "/blocks", nil),
	"GET /api/v1/issues/{key}/artifacts/{slug}/text":              bySlug(deletedIssueDocument, "/text", nil),
	"GET /api/v1/issues/{key}/artifacts/{slug}/versions/{number}": bySlug(deletedIssueDocument, "/versions/1", nil),
	"POST /api/v1/issues/{key}/artifacts/{slug}/edits":            bySlug(deletedIssueDocument, "/edits", fixed(walkEdit)),
	"POST /api/v1/issues/{key}/artifacts/{slug}/versions":         bySlug(deletedIssueDocument, "/versions", fixed(walkVersion)),
	// A dry run, so the walk writes nothing should the conversion take the document; design.md is
	// no pre-mortem, and the delete's refusal comes before the document's text is read.
	"POST /api/v1/issues/{key}/artifacts/{slug}/premortem-convert": bySlug(deletedIssueDocument, "/premortem-convert",
		fixed(map[string]any{"prevented_by": []any{}, "dry_run": true})),
	"GET /api/v1/projects/{key}/artifacts/{slug}":                   bySlug(deletedProjectDocument, "", nil),
	"GET /api/v1/projects/{key}/artifacts/{slug}/blocks":            bySlug(deletedProjectDocument, "/blocks", nil),
	"GET /api/v1/projects/{key}/artifacts/{slug}/text":              bySlug(deletedProjectDocument, "/text", nil),
	"GET /api/v1/projects/{key}/artifacts/{slug}/summary":           bySlug(deletedProjectDocument, "/summary", nil),
	"GET /api/v1/projects/{key}/artifacts/{slug}/versions/{number}": bySlug(deletedProjectDocument, "/versions/1", nil),
	"POST /api/v1/projects/{key}/artifacts/{slug}/edits":            bySlug(deletedProjectDocument, "/edits", fixed(walkEdit)),
	"POST /api/v1/projects/{key}/artifacts/{slug}/versions":         bySlug(deletedProjectDocument, "/versions", fixed(walkVersion)),

	"GET /api/v1/issues/{key}/artifacts":    sentAt(issueDocument, issueTarget("v1", "/artifacts"), nil),
	"GET /api/v2/issues/{key}/artifacts":    sentAt(issueDocument, issueTarget("v2", "/artifacts"), nil),
	"GET /api/v1/projects/{key}/artifacts":  sentAt(bothDocuments, projectTarget("v1", "/artifacts"), nil),
	"GET /api/v2/projects/{key}/artifacts":  sentAt(bothDocuments, projectTarget("v2", "/artifacts"), nil),
	"GET /api/v1/issues/{key}":              sentAt(issueDocument, issueTarget("v1", ""), nil),
	"GET /api/v2/issues/{key}":              sentAt(issueDocument, issueTarget("v2", ""), nil),
	"GET /api/v1/issues/{key}/summary":      sentAt(issueDocument, issueTarget("v1", "/summary"), nil),
	"POST /api/v1/issues/{key}/artifacts":   sentAt(issueDocument, issueTarget("v1", "/artifacts"), upload),
	"POST /api/v1/projects/{key}/artifacts": sentAt(projectOnly, projectTarget("v1", "/artifacts"), upload),
	"POST /api/v2/issues/{key}/artifacts":   sentAt(issueDocument, issueTarget("v2", "/artifacts"), upload),
	"POST /api/v2/projects/{key}/artifacts": sentAt(projectOnly, projectTarget("v2", "/artifacts"), upload),

	"POST /api/v1/comments/{id}/accept": sentAt(issueDocument, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/comments/" + s.suggestion + "/accept"
	}, fixed(map[string]any{})),
	"POST /api/v1/comments/{id}/reject": sentAt(issueDocument, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/comments/" + s.suggestion + "/reject"
	}, fixed(map[string]any{})),
	"PUT /api/v2/comments/{id}/state": sentAt(issueDocument, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/comments/" + s.suggestion + "/state"
	}, fixed(map[string]any{"state": "accepted"})),
	"GET /api/v1/issues/{key}/decisions": sentAt(decisionsOnly, issueTarget("v1", "/decisions"), nil),
	"GET /api/v2/issues/{key}/decisions": sentAt(decisionsOnly, issueTarget("v2", "/decisions"), nil),
	"PUT /api/v2/issues/{key}/decisions/{block_id}/state": sentAt(decisionsOnly, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v2/issues/" + f.issue + "/decisions/" + s.decision + "/state"
	}, fixed(map[string]any{"state": "kept", "text_sha256": walkDigest})),
	"GET /api/v1/me/documents/{id}/read": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/me/documents/" + s.artifact.ID + "/read"
	}, nil),
	"PUT /api/v1/me/documents/{id}/read": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/me/documents/" + s.artifact.ID + "/read"
	}, fixed(map[string]any{"version": 1})),
	"GET /api/v2/me/marks/{kind}/{id}": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/me/marks/document/" + s.artifact.ID
	}, nil),
	"PATCH /api/v2/me/marks/{kind}/{id}": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/me/marks/document/" + s.artifact.ID
	}, fixed(map[string]any{"read_version": 1})),
	"GET /api/v2/me/marks": sentAt(bothDocuments, fixedTarget("/api/v2/me/marks?kind=document"), nil),
	"PATCH /api/v2/me/marks": sentAt(bothDocuments, fixedTarget("/api/v2/me/marks"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"items": []map[string]any{{"kind": "document", "id": s.artifact.ID, "read_version": 1}}}
	}),
	"GET /api/v1/references/questions": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/references/questions?kind=artifact&id=" + s.artifact.ID
	}, nil),
	"GET /api/v1/references": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/references?to=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v2/references": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/references?to=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v1/issues/{key}/references": sentAt(issueDocument, issueTarget("v1", "/references"), nil),
	"GET /api/v2/issues/{key}/references": sentAt(issueDocument, issueTarget("v2", "/references"), nil),
	"GET /api/v1/block-links": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/block-links?from=" + url.QueryEscape(s.linkRef) + "&to=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v2/block-links": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/block-links?from=" + url.QueryEscape(s.linkRef) + "&to=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v1/reference-targets": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v1/reference-targets?ref=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v2/reference-targets": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/reference-targets?ref=" + url.QueryEscape(s.ref)
	}, nil),
	"GET /api/v2/nodes":                 sentAt(issueDocument, fixedTarget("/api/v2/nodes?person=alice"), nil),
	"GET /api/v1/people/{login}/nodes":  sentAt(issueDocument, fixedTarget("/api/v1/people/alice/nodes"), nil),
	"GET /api/v1/issues/{key}/comments": sentAt(issueDocument, issueTarget("v1", "/comments"), nil),
	"GET /api/v2/issues/{key}/comments": sentAt(issueDocument, issueTarget("v2", "/comments"), nil),
	"GET /api/v1/issues/{key}/asks":     sentAt(issueDocument, issueTarget("v1", "/asks"), nil),
	"GET /api/v2/issues/{key}/asks":     sentAt(issueDocument, issueTarget("v2", "/asks"), nil),
	"GET /api/v1/issues/{key}/results":  sentAt(issueDocument, issueTarget("v1", "/results"), nil),
	"GET /api/v2/issues/{key}/checks":   sentAt(issueDocument, issueTarget("v2", "/checks"), nil),
	"GET /api/v1/search":                sentAt(bothDocuments, nil, nil),
	"GET /api/v1/search/results":        sentAt(bothDocuments, nil, nil),
	"GET /api/v2/search-results":        sentAt(bothDocuments, nil, nil),
	"GET /api/v1/projects/{key}/related": sentAt(bothDocuments,
		projectTarget("v1", "/related?title=The+marbled+"+deletedSearchWord+"&text=The+marbled+"+deletedSearchWord+"+counts."), nil),
	"POST /api/v1/projects/{key}/related":          sentAt(bothDocuments, projectTarget("v1", "/related"), fixed(relatedText)),
	"POST /api/v2/projects/{key}/related-searches": sentAt(bothDocuments, projectTarget("v2", "/related-searches"), fixed(relatedText)),

	"PATCH /api/v1/asks/{id}": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v1/asks/" + s.ask },
		fixed(map[string]any{"question": "Which store keeps the walk's records, reworded?"})),
	"PATCH /api/v2/asks/{id}": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v2/asks/" + s.ask },
		fixed(map[string]any{"question": "Which store keeps the walk's records, reworded again?"})),
	// A Rewrite is refused for the deleted document before its run starts (startAskRewrite).
	"POST /api/v1/asks/{id}/rewrites": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v1/asks/" + s.ask + "/rewrites" }, nil),
	"POST /api/v2/asks/{id}/rewrites": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v2/asks/" + s.ask + "/rewrites" }, nil),
	// A Define is refused for the deleted document before its model call (defineSubject): of the
	// document named by its id at /api/v1, and of its block ask at /api/v2.
	"POST /api/v1/definitions": sentAt(bothDocuments, fixedTarget("/api/v1/definitions"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"document": s.artifact.ID, "words": []string{"design"}}
	}),
	"POST /api/v2/definitions": sentAt(bothDocuments, fixedTarget("/api/v2/definitions"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"ask_id": s.ask, "words": []string{"store"}}
	}),
	// The ask transitions are sent to the document's block ask, which the delete withdrew: each is
	// refused for the deleted document before the ask's state is read (transitionAskTx).
	"POST /api/v1/asks/{id}/answer": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v1/asks/" + s.ask + "/answer" },
		fixed(map[string]any{"selected": []string{"Postgres"}, "expected_edited_at": nil})),
	"POST /api/v1/asks/{id}/decline": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v1/asks/" + s.ask + "/decline" },
		fixed(map[string]any{"note": "The walk declines it."})),
	"POST /api/v1/asks/{id}/resolve": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v1/asks/" + s.ask + "/resolve" },
		fixed(map[string]any{"kind": "resolved", "reason": "The walk resolves it."})),
	"PUT /api/v2/asks/{id}/state": sentAt(bothDocuments, func(_ *deletedFixture, s deletedSubject) string { return "/api/v2/asks/" + s.ask + "/state" },
		fixed(map[string]any{"state": "answered", "selected": []string{"Postgres"}, "expected_edited_at": nil})),
	"POST /api/v1/issues/{key}/comments": sentAt(issueDocument, issueTarget("v1", "/comments"), anchored(map[string]any{"body": "A comment the walk anchors."})),
	"POST /api/v2/issues/{key}/comments": sentAt(issueDocument, issueTarget("v2", "/comments"), anchored(map[string]any{"body": "A comment the walk anchors."})),
	"POST /api/v1/issues/{key}/asks":     sentAt(issueDocument, issueTarget("v1", "/asks"), anchored(walkAsk)),
	"POST /api/v2/issues/{key}/asks":     sentAt(issueDocument, issueTarget("v2", "/asks"), anchored(walkAsk)),
	// A lens invoked before the delete stays readable with all its data.
	"GET /api/v2/lenses": sentAt(issueDocument, func(_ *deletedFixture, s deletedSubject) string {
		return "/api/v2/lenses?on=" + url.QueryEscape(s.ref)
	}, nil),
	// A new lens on the deleted document, and a finding and a risk under the pre-mortem alice
	// invoked on it before its delete (refuseDeletedDocumentParents).
	"POST /api/v1/issues/{key}/lenses": sentAt(issueDocument, issueTarget("v1", "/lenses"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"on": s.ref, "kind": "trade-off"}
	}),
	"POST /api/v2/issues/{key}/lenses": sentAt(issueDocument, issueTarget("v2", "/lenses"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"on": s.ref, "kind": "trade-off"}
	}),
	"POST /api/v1/issues/{key}/nodes/{id}/findings": sentAt(issueDocument, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v1/issues/" + f.issue + nodePath(s.lens, "findings")
	}, fixed(map[string]any{"text": "A finding the walk adds."})),
	"POST /api/v1/issues/{key}/risks": sentAt(issueDocument, issueTarget("v1", "/risks"), func(_ *deletedFixture, s deletedSubject) any {
		return map[string]any{"lens": s.lens, "heading": "The walk stalls.", "early_warning": "Rows stop.", "prevention": "Batch it."}
	}),
	// The state and the settle of the deleted document's own node, and a pointer out of the
	// pre-mortem alice invoked on it before its delete (refuseDeletedStandingDocument): the settle
	// is refused before it reads that the node is not proposed, and the pointer before the store
	// holds a pre-mortem's kind to pre-mortem.
	"POST /api/v1/issues/{key}/nodes/{id}/state": sentAt(issueDocument, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v1/issues/" + f.issue + nodePath(s.ref, "state")
	}, fixed(map[string]any{"state": graphstore.StateOvertaken})),
	"POST /api/v1/issues/{key}/nodes/{id}/settle": sentAt(issueDocument, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v1/issues/" + f.issue + nodePath(s.ref, "settle")
	}, fixed(map[string]any{})),
	"POST /api/v1/issues/{key}/nodes/{id}/pointers": sentAt(issueDocument, func(f *deletedFixture, s deletedSubject) string {
		return "/api/v1/issues/" + f.issue + nodePath(s.lens, "pointers")
	}, fixed(map[string]any{"kind": graphstore.TupleHasKind, "action": pointerRetarget, "from": graphstore.LensKindPreMortem, "to": "trade-off"})),
}

// The search routes' targets, which deletedRoutes names by a placeholder: each reads the
// fixture's project for its search word.
var deletedSearchTargets = map[string]string{
	"GET /api/v1/search":         "/api/v1/search?q=" + deletedSearchWord + "&project=",
	"GET /api/v1/search/results": "/api/v1/search/results?q=" + deletedSearchWord + "&keywords_only=true&project=",
	"GET /api/v2/search-results": "/api/v2/search-results?q=" + deletedSearchWord + "&project=",
}

// target is the route's target for the subject, with a search route's own.
func (route deletedRoute) targetOf(name string, f *deletedFixture, s deletedSubject) string {
	if search, ok := deletedSearchTargets[name]; ok {
		return search + f.project
	}
	return route.target(f, s)
}

// send sends the route named name for s as alice.
func (route deletedRoute) send(t *testing.T, name string, f *deletedFixture, s deletedSubject) *httptest.ResponseRecorder {
	t.Helper()
	method, _, _ := strings.Cut(name, " ")
	var body any
	if route.body != nil {
		body = route.body(f, s)
	}
	return dispatchRequest(t, f.handler, method, route.targetOf(name, f, s), body, "alice")
}

// subjects is the fixture's subjects of the kinds the route is sent for.
func (f *deletedFixture) subjects(kinds []deletedSubjectKind) []deletedSubject {
	var subjects []deletedSubject
	for _, subject := range []deletedSubject{f.issueDoc, f.projDoc, f.decisions} {
		if slices.Contains(kinds, subject.kind) {
			subjects = append(subjects, subject)
		}
	}
	return subjects
}

// listing reports whether the answer body of a list, an issue read or a search lists s.
type listing func(body []byte, s deletedSubject) bool

// listedIn is a listing of the objects of the array member names, the top level for "", whose id
// is the subject's.
func listedIn(member string) listing {
	return func(body []byte, s deletedSubject) bool {
		var items []map[string]any
		if member == "" {
			_ = json.Unmarshal(body, &items)
		} else {
			var object map[string]json.RawMessage
			_ = json.Unmarshal(body, &object)
			_ = json.Unmarshal(object[member], &items)
		}
		return slices.ContainsFunc(items, func(item map[string]any) bool { return item["id"] == s.artifact.ID })
	}
}

// documentHit is a listing of a search's or a check's answer: any object of it of kind document
// whose id is the subject's.
func documentHit(body []byte, s deletedSubject) bool {
	var value any
	_ = json.Unmarshal(body, &value)
	var walk func(any) bool
	walk = func(node any) bool {
		switch typed := node.(type) {
		case map[string]any:
			if typed["kind"] == "document" && typed["id"] == s.artifact.ID {
				return true
			}
			for _, child := range typed {
				if walk(child) {
					return true
				}
			}
		case []any:
			return slices.ContainsFunc(typed, walk)
		}
		return false
	}
	return walk(value)
}

// decisionsListed is a listing of a decisions read: the decisions document it names, which is
// the subject's address.
func decisionsListed(body []byte, s deletedSubject) bool {
	var answer struct {
		Document *string `json:"document"`
	}
	_ = json.Unmarshal(body, &answer)
	return answer.Document != nil && *answer.Document == s.ref
}

// deletedListings is how each answerListed route of deletedDocumentAnswers lists a subject, and
// whether the fixture's subject is listed before the delete: every route lists it, the
// related-item checks once the fixture has refreshed the term statistics they read.
var deletedListings = map[string]struct {
	listed listing
	before bool
}{
	"GET /api/v1/issues/{key}/artifacts":           {listedIn(""), true},
	"GET /api/v2/issues/{key}/artifacts":           {listedIn("items"), true},
	"GET /api/v1/projects/{key}/artifacts":         {listedIn(""), true},
	"GET /api/v2/projects/{key}/artifacts":         {listedIn("items"), true},
	"GET /api/v1/issues/{key}":                     {listedIn("artifacts"), true},
	"GET /api/v2/issues/{key}":                     {listedIn("artifacts"), true},
	"GET /api/v1/issues/{key}/summary":             {listedIn("documents"), true},
	"GET /api/v1/issues/{key}/decisions":           {decisionsListed, true},
	"GET /api/v2/issues/{key}/decisions":           {decisionsListed, true},
	"GET /api/v2/me/marks":                         {listedIn("items"), true},
	"GET /api/v1/search":                           {documentHit, true},
	"GET /api/v1/search/results":                   {documentHit, true},
	"GET /api/v2/search-results":                   {documentHit, true},
	"GET /api/v1/projects/{key}/related":           {documentHit, true},
	"POST /api/v1/projects/{key}/related":          {documentHit, true},
	"POST /api/v2/projects/{key}/related-searches": {documentHit, true},
}

// uuidPattern is a uuid as an answer writes one.
var uuidPattern = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// deletedReadAnswer is what a Live route answered before the delete: its status and every uuid it
// named.
type deletedReadAnswer struct {
	status int
	ids    []string
	body   string
}

// deletedAnswerOf is response as deletedReadAnswer keeps it.
func deletedAnswerOf(response *httptest.ResponseRecorder) deletedReadAnswer {
	ids := uuidPattern.FindAllString(response.Body.String(), -1)
	slices.Sort(ids)
	return deletedReadAnswer{status: response.Code, ids: slices.Compact(ids), body: response.Body.String()}
}

// TestADeletedDocumentAnswersEachRouteOfTheTable drives every route of deletedDocumentAnswers
// through the handler for a deleted document of an issue and one of a project, at /api/v1 and
// /api/v2 alike: each answer410 route answers 410 ARTIFACT_DELETED naming who deleted the
// document, when, and the restore; each answerLive route answers as it did for the live
// document, its status and every id it named; each answerListed route leaves the document out,
// where it listed it before. The routes that read an issue's decisions are driven against its
// decisions.md marked deleted in its row, the /api/v2
// Keep at the heading that opens its section; a deleted ordinary document's typed decision is
// TestTheDecisionsReadsLeaveOutADeletedDocumentsDecisions'. A read by filename is refused as one
// by slug is. The ask transitions are sent to the document's block
// ask, which its delete withdrew. The delete and the restore themselves (answerDelete,
// answerRestore) are the writes the walk makes, which artifact_removal_test.go holds to their own
// answers.
func TestADeletedDocumentAnswersEachRouteOfTheTable(t *testing.T) {
	t.Parallel()
	for route, answer := range deletedDocumentAnswers {
		if answer == answerDelete || answer == answerRestore {
			continue
		}
		if _, sent := deletedRoutes[route]; !sent {
			t.Errorf("%s is a route of deletedDocumentAnswers the walk does not send", route)
		}
	}
	for route := range deletedRoutes {
		if _, classed := deletedDocumentAnswers[route]; !classed {
			t.Errorf("%s is sent by the walk and is no route of deletedDocumentAnswers", route)
		}
		if deletedDocumentAnswers[route] == answerListed {
			if _, ok := deletedListings[route]; !ok {
				t.Errorf("%s is answerListed and deletedListings says nothing of how it lists a document", route)
			}
		}
	}
	if t.Failed() {
		return
	}

	f := newDeletedFixture(t, "DELW")
	routes := slices.Sorted(func(yield func(string) bool) {
		for route := range deletedRoutes {
			if !yield(route) {
				return
			}
		}
	})
	before := map[string]deletedReadAnswer{}
	for _, route := range routes {
		walk := deletedRoutes[route]
		for _, subject := range f.subjects(walk.kinds) {
			switch deletedDocumentAnswers[route] {
			case answerLive:
				response := walk.send(t, route, f, subject)
				before[route+" "+subject.name] = deletedAnswerOf(response)
				if route == "GET /api/v2/lenses" {
					answer := decodeBody[nodeLenses](t, response)
					if response.Code != http.StatusOK || answer.On.Address != subject.ref ||
						len(answer.Lenses) != 1 || answer.Lenses[0].Address != subject.lens {
						t.Fatalf("%s before the delete: status=%d body=%s, want 200 listing the pre-delete lens %s on %s",
							route, response.Code, response.Body.String(), subject.lens, subject.ref)
					}
				}
			case answerListed:
				response := walk.send(t, route, f, subject)
				if listing := deletedListings[route]; listing.before && (response.Code != http.StatusOK || !listing.listed(response.Body.Bytes(), subject)) {
					t.Fatalf("%s for %s before the delete: status=%d, want 200 listing it: %s", route, subject.name, response.Code, response.Body.String())
				}
			}
		}
	}

	f.deleteSubjects(t)

	for _, route := range routes {
		walk := deletedRoutes[route]
		subjects := f.subjects(walk.kinds)
		if len(subjects) == 0 {
			t.Errorf("%s is sent for no subject of the fixture", route)
		}
		for _, subject := range subjects {
			response := walk.send(t, route, f, subject)
			what := route + " for the deleted " + subject.name
			switch deletedDocumentAnswers[route] {
			case answer410:
				requireDeletedAnswer(t, what, response)
			case answerLive:
				was, now := before[route+" "+subject.name], deletedAnswerOf(response)
				if now.status != was.status {
					t.Errorf("%s: status=%d body=%s, want %d as for the live document: %s", what, now.status, now.body, was.status, was.body)
				}
				for _, id := range was.ids {
					if !slices.Contains(now.ids, id) {
						t.Errorf("%s no longer names %s, which it named for the live document: %s", what, id, now.body)
					}
				}
				if route == "GET /api/v2/lenses" && !jsonEqual(t, response.Body.Bytes(), was.body) {
					t.Errorf("%s changed the retained lens's data:\n  before: %s\n  after: %s", what, was.body, now.body)
				}
			case answerListed:
				if response.Code != http.StatusOK || deletedListings[route].listed(response.Body.Bytes(), subject) {
					t.Errorf("%s: status=%d body=%s, want 200 leaving it out", what, response.Code, response.Body.String())
				}
			default:
				t.Errorf("%s is classed %d, which the walk does not send", route, deletedDocumentAnswers[route])
			}
		}
	}

	// By filename: the same reads as by slug, which resolve the name to the deleted document.
	for _, target := range []string{
		"/api/v1/issues/" + f.issue + "/artifacts/" + url.PathEscape(f.issueDoc.name),
		"/api/v1/issues/" + f.issue + "/artifacts/" + url.PathEscape(f.issueDoc.name) + "/text",
		"/api/v1/projects/" + f.project + "/artifacts/" + url.PathEscape(f.projDoc.name),
		"/api/v1/projects/" + f.project + "/artifacts/" + url.PathEscape(f.projDoc.name) + "/summary",
	} {
		requireDeletedAnswer(t, "GET "+target+" by the deleted document's filename",
			dispatchRequest(t, f.handler, http.MethodGet, target, nil, "alice"))
	}

	// Block references: a read of a deleted document's block, pinned or not, answers 410
	// ARTIFACT_DELETED, as every other read of its text does, at both versions and for an issue's
	// and a project's document alike.
	for _, subject := range []deletedSubject{f.issueDoc, f.projDoc} {
		blockRef := refs.BlockRef(subject.ref, subject.block)
		for _, version := range []string{"v1", "v2"} {
			for _, target := range []string{blockRef, fmt.Sprintf("%s@v%d", blockRef, subject.latest)} {
				path := "/api/" + version + "/references?to=" + url.QueryEscape(target)
				requireDeletedAnswer(t, "GET "+path+" for the deleted "+subject.name,
					dispatchRequest(t, f.handler, http.MethodGet, path, nil, "alice"))
			}
		}
	}
}

// listedIDs is the ids of the artifacts the list read at target answers, at member ("" for an
// array at the top), and the whole of each, failing the test on any answer but 200.
func listedIDs(t *testing.T, handler http.Handler, target, member string) map[string]map[string]any {
	t.Helper()
	response := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: status=%d body=%s", target, response.Code, response.Body.String())
	}
	var items []map[string]any
	if member == "" {
		_ = json.Unmarshal(response.Body.Bytes(), &items)
	} else {
		var object map[string]json.RawMessage
		_ = json.Unmarshal(response.Body.Bytes(), &object)
		_ = json.Unmarshal(object[member], &items)
	}
	listed := map[string]map[string]any{}
	for _, item := range items {
		if id, ok := item["id"].(string); ok {
			listed[id] = item
		}
	}
	return listed
}

// requireListedDeleted fails unless item is a deleted document's row naming alice as its deleter,
// with its deleted_at and no text.
func requireListedDeleted(t *testing.T, what string, item map[string]any) {
	t.Helper()
	by, _ := item["deleted_by"].(map[string]any)
	_, holdsText := item["markdown"]
	if item == nil || item["deleted_at"] == nil || by["kind"] != "user" || by["id"] != "alice" || holdsText {
		t.Errorf("%s lists %v, want the deleted document with deleted_at, deleted_by user alice and no markdown", what, item)
	}
}

// TestTheListsLeaveOutADeletedDocument: an issue's and a project's lists of documents, at /api/v1
// and /api/v2, leave out a deleted document, and with include_deleted=true list it with its
// mark, who deleted it and when, and no text, beside a live document that carries its text where
// the list is asked for text; include_deleted=true and unlinked=true (issue=none at /api/v2) list
// the project's own deleted document alone. The issue's reads (/api/v1, /api/v2 and the summary)
// leave it out; a value of include_deleted that is no boolean (1, yes, TRUE) is refused 400
// INVALID_QUERY on both lists at both versions; and the restore lists it again.
func TestTheListsLeaveOutADeletedDocument(t *testing.T) {
	t.Parallel()
	handler, _, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "DELL", "Lists of documents", "The spec.\n")
	issueOwner, projectOwner := "/api/v1/issues/"+issue.Key, "/api/v1/projects/DELL"
	design := uploadDocument(t, handler, issueOwner, "design.md", "# Design\n\nThe design.\n").Artifact
	notes := uploadDocument(t, handler, projectOwner, "notes.md", "# Notes\n\nThe notes.\n").Artifact
	kept := uploadDocument(t, handler, issueOwner, "kept.md", "# Kept\n\nThe kept text.\n").Artifact
	removedDocument(t, handler, design.ID)
	removedDocument(t, handler, notes.ID)

	for _, read := range []struct{ target, member string }{
		{issueOwner + "/artifacts", ""}, {"/api/v2/issues/" + issue.Key + "/artifacts", "items"},
		{projectOwner + "/artifacts", ""}, {"/api/v2/projects/DELL/artifacts", "items"},
		{issueOwner, "artifacts"}, {"/api/v2/issues/" + issue.Key, "artifacts"}, {issueOwner + "/summary", "documents"},
	} {
		listed := listedIDs(t, handler, read.target, read.member)
		if _, held := listed[design.ID]; held {
			t.Errorf("GET %s lists the deleted design.md", read.target)
		}
		if _, held := listed[notes.ID]; held {
			t.Errorf("GET %s lists the deleted notes.md", read.target)
		}
		if _, held := listed[kept.ID]; !held && !strings.HasPrefix(read.target, projectOwner) && !strings.HasPrefix(read.target, "/api/v2/projects") {
			t.Errorf("GET %s leaves out the live kept.md", read.target)
		}
	}

	v1 := listedIDs(t, handler, issueOwner+"/artifacts?include_deleted=true", "")
	requireListedDeleted(t, "the /api/v1 issue list with include_deleted=true", v1[design.ID])
	v2 := listedIDs(t, handler, "/api/v2/issues/"+issue.Key+"/artifacts?include_deleted=true&include=text", "items")
	requireListedDeleted(t, "the /api/v2 issue list with include_deleted=true&include=text", v2[design.ID])
	if text, ok := v2[kept.ID]["markdown"].(string); !ok || !strings.Contains(text, "The kept text.") {
		t.Errorf("the /api/v2 issue list with include=text gives the live kept.md %v, want its text", v2[kept.ID])
	}
	for _, read := range []struct{ target, member string }{
		{projectOwner + "/artifacts?include_deleted=true", ""}, {"/api/v2/projects/DELL/artifacts?include_deleted=true", "items"},
	} {
		listed := listedIDs(t, handler, read.target, read.member)
		requireListedDeleted(t, "GET "+read.target+" of design.md", listed[design.ID])
		requireListedDeleted(t, "GET "+read.target+" of notes.md", listed[notes.ID])
	}
	for _, read := range []struct{ target, member string }{
		{projectOwner + "/artifacts?include_deleted=true&unlinked=true", ""},
		{"/api/v2/projects/DELL/artifacts?include_deleted=true&issue=none", "items"},
	} {
		listed := listedIDs(t, handler, read.target, read.member)
		requireListedDeleted(t, "GET "+read.target+" of notes.md", listed[notes.ID])
		if _, held := listed[design.ID]; held {
			t.Errorf("GET %s lists the issue's design.md, want the project's own documents alone", read.target)
		}
	}
	for _, list := range []string{
		issueOwner + "/artifacts", projectOwner + "/artifacts",
		"/api/v2/issues/" + issue.Key + "/artifacts", "/api/v2/projects/DELL/artifacts",
	} {
		for _, value := range []string{"", "1", "yes", "TRUE", "true&include_deleted=x", "true&include_deleted=true"} {
			target := list + "?include_deleted=" + value
			refused := dispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
			if code, _ := refusalOf(t, refused); refused.Code != http.StatusBadRequest || code != "INVALID_QUERY" {
				t.Errorf("GET %s: status=%d body=%s, want 400 INVALID_QUERY", target, refused.Code, refused.Body.String())
			}
		}
	}

	restoredDocument(t, handler, design.ID)
	if _, held := listedIDs(t, handler, issueOwner+"/artifacts", "")[design.ID]; !held {
		t.Error("the issue's list leaves out design.md after its restore")
	}
}

// wordEmbedder embeds every text that holds word near the query word's own vector, and every
// other text far from it, so the meaning arm finds exactly the texts that hold word.
type wordEmbedder struct {
	fakeEmbedder
	word string
}

func (e *wordEmbedder) Embed(_ context.Context, texts []string, _ embed.InputType) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for index, text := range texts {
		out[index] = defaultVector()
		if strings.Contains(text, e.word) {
			out[index] = queryVector()
		}
	}
	return out, nil
}

// hasDocumentHit reports whether the search response holds a hit of the document id, of the
// meaning arm where meaning holds (a hit naming a block of it), of either arm otherwise.
func hasDocumentHit(response displaymodel.SearchResponse, id string, meaning bool) bool {
	return slices.ContainsFunc(response.Results, func(result displaymodel.SearchResult) bool {
		return result.Kind == "document" && result.ID == id && (!meaning || result.BlockID != nil)
	})
}

// TestTheSearchArmsLeaveOutADeletedDocument: a document found by the keyword arm and by the
// meaning arm is found by neither once it is deleted, and both find it again once it is restored,
// with nothing written to the index in between. The keyword arm is read at the present, at /api/v1
// and /api/v2. The meaning arm is read at a past time, at a cut taken after the last write:
// "Meaning search of the present reads no comment or document window"
// (every meaning statement of the present leaves the document arm out,
// searchMeaningUnindexedKinds), and "A search at a past time (`as_of`) still reads comment and
// document windows by meaning" (cmd/dispatch/README.md). So only a meaning search at a cut can find
// the document or leave it out: at a cut after the delete its document arm reads the delete's mark
// from the artifact_deletions shadow (searchAsOfMeaningBody's document_row) and leaves the document out, and
// at a cut after the restore it finds it again. Only /api/v1 searches at a cut: /api/v2 declares no
// as_of (400 QUERY_KEY_UNKNOWN).
func TestTheSearchArmsLeaveOutADeletedDocument(t *testing.T) {
	t.Parallel()
	t.Run("embeddings", func(t *testing.T) {
		t.Parallel()
		searchArmsLeaveOutADeletedDocument(t, false)
	})
	t.Run("embedding_set_rows", func(t *testing.T) {
		t.Parallel()
		searchArmsLeaveOutADeletedDocument(t, true)
	})
}

func searchArmsLeaveOutADeletedDocument(t *testing.T, newStore bool) {
	t.Helper()
	const meaningWord = "wibbleflorp"
	var embedder embed.Embedder = &wordEmbedder{word: meaningWord}
	database := storetest.Open(t)
	options := testServerOptions{store: database, embedder: embedder}
	if newStore {
		embedder = nextSetEmbedder{markers: []nextSetMarker{{meaningWord, 0.9}}}
		sets, err := vectorsets.Register(t.Context(), database, vectorsets.Setup{
			Current: searchKey(nextSetKey, embedder, vectorsets.DefaultFloor),
		})
		if err != nil {
			t.Fatalf("register the new-store set: %v", err)
		}
		if set := sets.Snapshot().Set; set.Store != vectorsets.SetRowsStore {
			t.Fatalf("registered %s, want a set of the new store", set)
		}
		options.embedder, options.vectorSets = nil, sets
	}
	handler, _, deps, served := newRegisteredTestServer(t, options)
	// The margin goes on the store the server reads before the first request reads it, so each
	// search at a cut waits that much less on the database's clock (fillTextVersionsPast).
	database.TextVersionsReachMargin = asOfReachMargin
	issue := createInteractionIssue(t, handler, "DELS", "Searches of a deleted document", "The spec.\n")
	document := uploadSearchDocument(t, handler, issue.Key, "field-notes.md",
		"# Field notes\n\nThe "+deletedSearchWord+" counted the burrows.\n\nA "+meaningWord+" of the ridge.\n")
	windowOwedOwners(t, deps)
	if newStore {
		embedSet(t, database, options.vectorSets.Snapshot().Set, embedder, 0)
	} else {
		processAllPending(t, database, embedder)
	}

	// meaningAtACut is the meaning search at a cut taken once every write so far has settled, read
	// once the keyword table's fill, which a search at a cut reads, has reached the cut.
	meaningAtACut := func(when, project, author string) displaymodel.SearchResponse {
		t.Helper()
		settleServed(t, served)
		cut := databaseCut(t, database)
		fillTextVersionsPast(t, database, cut)
		query := url.Values{"q": {meaningWord}, asOfParameter: {cut.String()}}
		if project != "" {
			query.Set("project", project)
		}
		if author != "" {
			query.Set("author", author)
		}
		answer := searchResponse(t, handler, query.Encode())
		if answer.Degraded != "" {
			t.Fatalf("%s the search at the cut %s answered degraded %q: its meaning arms did not run", when, cut, answer.Degraded)
		}
		return answer
	}
	find := func(when string, want bool) {
		t.Helper()
		keyword := searchResponse(t, handler, "q="+deletedSearchWord+"&keywords_only=true")
		if hasDocumentHit(keyword, document.ID, false) != want {
			t.Errorf("%s the keyword arm finds the document %t, want %t: %+v", when, !want, want, keyword.Results)
		}
		for _, project := range []string{"", "DELS"} {
			for _, author := range []string{"", "alice"} {
				meaning := meaningAtACut(when, project, author)
				if hasDocumentHit(meaning, document.ID, true) != want {
					t.Errorf("%s the meaning arm at a cut after it, project %q, author %q, finds the document %t, want %t: %+v",
						when, project, author, !want, want, meaning.Results)
				}
			}
		}
		v2 := dispatchRequest(t, handler, http.MethodGet, "/api/v2/search-results?q="+deletedSearchWord, nil, "alice")
		if v2.Code != http.StatusOK || documentHit(v2.Body.Bytes(), deletedSubject{artifact: document}) != want {
			t.Errorf("%s GET /api/v2/search-results: status=%d, finds the document %t, want %t: %s", when, v2.Code, !want, want, v2.Body.String())
		}
	}
	find("before the delete,", true)
	removedDocument(t, handler, document.ID)
	find("after the delete,", false)
	restoredDocument(t, handler, document.ID)
	find("after the restore,", true)
}

// deletedReferenceTargets is the members GET /api/<version>/reference-targets answers for references.
func deletedReferenceTargets(t *testing.T, handler http.Handler, version string, trees bool, references ...string) []displaymodel.ReferenceTarget {
	t.Helper()
	query := url.Values{"ref": references}
	response := listRead(t, handler, "/api/"+version+"/reference-targets?"+query.Encode(), listReadOptions{trees: trees})
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/%s/reference-targets (trees %t): status=%d body=%s", version, trees, response.Code, response.Body.String())
	}
	answer := decodeBody[struct {
		Targets []displaymodel.ReferenceTarget `json:"targets"`
		Items   []displaymodel.ReferenceTarget `json:"items"`
	}](t, response)
	return append(answer.Targets, answer.Items...)
}

// TestTheReferenceReadsMarkADeletedDocument: a link to the document or to a block of it stays
// and reads as deleted, without giving the block's text even when requested. A dedicated block
// read is still refused. The restore clears the marks and brings back the live name and text.
func TestTheReferenceReadsMarkADeletedDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "DELF", "References of a deleted document", "The spec.\n")
	owner := "/api/v1/issues/" + issue.Key
	design := uploadDocument(t, handler, owner, "design.md", deletedDocumentText("design.md", "design_ask")).Artifact
	awaitSettled(t, database, design.ID)
	ref := "dispatch://" + issue.Key + "/artifact/" + design.Slug
	blockRef := refs.BlockRef(ref, "design_ask")
	pinnedBlockRef := blockRef + "@v1"
	missingBlockRef := refs.BlockRef(ref, "never_held")
	link := uploadDocument(t, handler, owner, "links.md", "The design lives at "+ref+".\n").Artifact
	awaitLinked(t, handler, ref, link.ID)

	read := func(when string, deleted bool) {
		t.Helper()
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v1/references?to="+url.QueryEscape(ref), nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("%s GET /api/v1/references: status=%d body=%s", when, response.Code, response.Body.String())
		}
		answer := decodeBody[model.GraphReferences](t, response)
		marked := answer.Node.DeletedAt != nil && answer.Node.DeletedBy != nil && answer.Node.DeletedBy.ID == "alice"
		if marked != deleted || (!deleted && answer.Node.DeletedBy != nil) {
			t.Errorf("%s the node of design.md is %+v, want it marked deleted %t", when, answer.Node, deleted)
		}
		if !slices.ContainsFunc(answer.Edges, func(edge model.GraphEdge) bool { return edgeFrom(edge, link.ID) }) {
			t.Errorf("%s GET /api/v1/references no longer holds the link from links.md: %s", when, response.Body.String())
		}
		for _, version := range []string{"v1", "v2"} {
			for _, trees := range []bool{false, true} {
				what := fmt.Sprintf("%s /api/%s/reference-targets (trees %t)", when, version, trees)
				targets := deletedReferenceTargets(t, handler, version, trees, ref, blockRef, pinnedBlockRef, missingBlockRef)
				if len(targets) != 4 {
					t.Fatalf("%s answers %d members, want 4: %+v", what, len(targets), targets)
				}
				document := targets[0]
				if document.Gone || document.Name != "design.md" {
					t.Errorf("%s names design.md %+v, want it not gone and named", what, document)
				}
				if deleted {
					if document.DeletedAt == nil || document.DeletedBy == nil || document.DeletedBy.Kind != "user" || document.DeletedBy.ID != "alice" {
						t.Errorf("%s names design.md %+v, want a delete mark naming alice and when", what, document)
					}
				} else if document.DeletedAt != nil || document.DeletedBy != nil {
					t.Errorf("%s marks the live document deleted: %+v", what, document)
				}
				for _, block := range targets[1:3] {
					if block.Gone || block.Kind != "block" {
						t.Errorf("%s answers %s with gone=%t and kind=%q, want a block that is not gone", what, block.Ref, block.Gone, block.Kind)
					}
					if deleted {
						if block.DeletedAt == nil || document.DeletedAt == nil || !block.DeletedAt.Equal(*document.DeletedAt) ||
							block.DeletedBy == nil || document.DeletedBy == nil ||
							block.DeletedBy.Kind != document.DeletedBy.Kind || block.DeletedBy.ID != document.DeletedBy.ID {
							t.Errorf("%s answers %s without the document's delete mark", what, block.Ref)
						}
						if block.Name != "" || len(block.TextTree) != 0 {
							t.Errorf("%s gives deleted block text for %s: name=%q tree=%s", what, block.Ref, block.Name, block.TextTree)
						}
					} else if block.DeletedAt != nil || block.DeletedBy != nil || block.Name == "" ||
						trees != strings.Contains(string(block.TextTree), "Which store keeps the records") {
						t.Errorf("%s answers the live block %s with marks or wrong text: name=%q tree=%s", what, block.Ref, block.Name, block.TextTree)
					}
				}
				missing := targets[3]
				if !missing.Gone || missing.Name != "" || missing.DeletedAt != nil || missing.DeletedBy != nil || len(missing.TextTree) != 0 {
					t.Errorf("%s answers a block the document never held as %+v, want gone without a name, mark or tree", what, missing)
				}
			}
			if deleted {
				for _, reference := range []string{blockRef, pinnedBlockRef} {
					target := "/api/" + version + "/references?to=" + url.QueryEscape(reference)
					requireDeletedAnswer(t, target, dispatchRequest(t, handler, http.MethodGet, target, nil, "alice"))
				}
			}
		}
	}
	read("before the delete,", false)
	removedDocument(t, handler, design.ID)
	read("after the delete,", true)
	restoredDocument(t, handler, design.ID)
	read("after the restore,", false)
}

// TestAReadAtACutGivesTheDocumentAsItStood: a read at a cut before the delete answers the
// document live and lists it, one at a cut between the delete and the restore answers 410
// ARTIFACT_DELETED naming who deleted it and leaves it out, and one at a cut after the restore
// answers it live and lists it again, each decided on the mark as of the cut.
func TestAReadAtACutGivesTheDocumentAsItStood(t *testing.T) {
	t.Parallel()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "DELC", "A document read at a cut", "The spec.\n")
	owner := "/api/v1/issues/" + issue.Key
	design := uploadDocument(t, handler, owner, "design.md", "# Design\n\nThe design.\n").Artifact
	settleServed(t, served)
	cut := func() asof.Cut {
		settleServed(t, served)
		at := databaseCut(t, database)
		time.Sleep(5 * time.Millisecond)
		return at
	}
	live := cut()
	removedDocument(t, handler, design.ID)
	deleted := cut()
	restoredDocument(t, handler, design.ID)
	restored := cut()

	for _, step := range []struct {
		name    string
		at      asof.Cut
		deleted bool
	}{{"before the delete", live, false}, {"between the delete and the restore", deleted, true}, {"after the restore", restored, false}} {
		// /api/v1 alone answers as_of: /api/v2 declares no such key.
		for _, target := range []string{"/api/v1/artifacts/" + design.ID, "/api/v1/artifacts/" + design.ID + "/text", owner + "/artifacts/" + design.Slug} {
			response := dispatchRequest(t, handler, http.MethodGet, withAsOf(t, target, step.at), nil, "alice")
			if step.deleted {
				requireDeletedAnswer(t, "GET "+target+" at a cut "+step.name, response)
				continue
			}
			if response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"deleted_at"`) {
				t.Errorf("GET %s at a cut %s: status=%d body=%s, want the document live", target, step.name, response.Code, response.Body.String())
			}
		}
		listed := listedIDs(t, handler, withAsOf(t, owner+"/artifacts", step.at), "")
		if _, held := listed[design.ID]; held == step.deleted {
			t.Errorf("GET %s/artifacts at a cut %s lists design.md %t, want %t", owner, step.name, held, !step.deleted)
		}
	}
}

// TestAnUploadUnderADeletedNameIsRefused: an upload under the name or the slug of a deleted
// document, to an issue or a project, at /api/v1 and /api/v2, is refused 410 ARTIFACT_DELETED
// naming dispatch artifact-restore, and the deleted document keeps its versions, no more.
func TestAnUploadUnderADeletedNameIsRefused(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "DELU", "Uploads under a deleted name", "The spec.\n")
	issueDoc := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "design.md", "# Design\n\nThe design.\n").Artifact
	projectDoc := uploadDocument(t, handler, "/api/v1/projects/DELU", "notes.md", "# Notes\n\nThe notes.\n").Artifact
	removedDocument(t, handler, issueDoc.ID)
	removedDocument(t, handler, projectDoc.ID)
	for _, upload := range []struct {
		document model.Artifact
		owners   []string
	}{
		{issueDoc, []string{"/api/v1/issues/" + issue.Key, "/api/v2/issues/" + issue.Key}},
		{projectDoc, []string{"/api/v1/projects/DELU", "/api/v2/projects/DELU"}},
	} {
		for _, owner := range upload.owners {
			for _, name := range []string{upload.document.Name, upload.document.Slug} {
				response := dispatchRequest(t, handler, http.MethodPost, owner+"/artifacts",
					map[string]any{"name": name, "content": "A text under a deleted name.\n"}, "alice")
				requireDeletedAnswer(t, "POST "+owner+"/artifacts under "+name, response)
			}
		}
		if versions := specVersionCount(t, database, upload.document.ID); versions != 1 {
			t.Errorf("%s holds %d versions after the refused uploads, want its one", upload.document.Name, versions)
		}
	}
}

// TestTheRestoreBringsBackEveryVersionCommentAskAndLink: a document with two versions, a block
// ask, an anchored suggestion, a review and a link from another document is deleted and restored,
// and each read of what it holds answers what it answered before the delete.
func TestTheRestoreBringsBackEveryVersionCommentAskAndLink(t *testing.T) {
	t.Parallel()
	f := newDeletedFixture(t, "DELB")
	document := f.issueDoc
	blockRef := refs.BlockRef(document.ref, document.block)
	pinnedBlockRef := fmt.Sprintf("%s@v%d", blockRef, document.latest)
	reads := []string{
		"/api/v2/artifacts/" + document.artifact.ID + "/versions",
		"/api/v1/artifacts/" + document.artifact.ID + "/text",
		"/api/v1/artifacts/" + document.artifact.ID + "/reviews",
		"/api/v1/issues/" + f.issue + "/comments",
		"/api/v1/issues/" + f.issue + "/asks",
		"/api/v1/references?to=" + url.QueryEscape(document.ref),
		"/api/v1/references?to=" + url.QueryEscape(blockRef),
		"/api/v1/references?to=" + url.QueryEscape(pinnedBlockRef),
	}
	before := make([]deletedReadAnswer, len(reads))
	for index, target := range reads {
		before[index] = deletedAnswerOf(dispatchRequest(t, f.handler, http.MethodGet, target, nil, "alice"))
		if before[index].status != http.StatusOK {
			t.Fatalf("GET %s before the delete: status=%d body=%s", target, before[index].status, before[index].body)
		}
	}
	removedDocument(t, f.handler, document.artifact.ID)
	restoredDocument(t, f.handler, document.artifact.ID)
	for index, target := range reads {
		after := deletedAnswerOf(dispatchRequest(t, f.handler, http.MethodGet, target, nil, "alice"))
		if after.status != http.StatusOK || !slices.Equal(after.ids, before[index].ids) {
			t.Errorf("GET %s after the restore: status=%d ids %v, want 200 and the ids it named before the delete, %v: %s",
				target, after.status, after.ids, before[index].ids, after.body)
		}
	}
	if ask := askOfBlock(t, f.handler, "/api/v1/issues/"+f.issue+"/asks", document.artifact.ID, document.block); ask != document.ask {
		t.Errorf("the restored document's block ask is %s, want %s", ask, document.ask)
	}
}

// The typed decision TestTheDecisionsReadsLeaveOutADeletedDocumentsDecisions deletes with its
// document: the decision block of an ordinary document of the issue and the reading inside it.
const (
	deletedDecisionBlock = "keep_store"
	deletedReadingBlock  = "keep_store_reading"
)

// deletedDecisionText is that ordinary document's text: one typed decision, with a reading inside
// it.
const deletedDecisionText = "# Choices\n\n::::decision{#" + deletedDecisionBlock + "}\nWe keep the records in Postgres.\n\n" +
	":::reading{#" + deletedReadingBlock + "}\nEvery record of the issue stays in Postgres.\n:::\n::::\n"

// deletedSourceAsk is an ask of one document of the issue, and deletedCopiedAsk a copy of it in a
// separate document, holding a reading (TestTheDecisionsReadsLeaveOutAReadingOfADeletedDocument).
const (
	deletedSourceAsk = ":::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n:::\n"
	deletedCopiedAsk = "::::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich transport?\n\n- REST: Plain HTTP\n- gRPC: Streaming\n\n" +
		":::reading{#g1}\nThe agent reads the copied answer as REST.\n:::\n::::\n"
)

// deletedShapedTarget is a separate document of the issue holding the block t1 that a decision
// shaped (TestTheDecisionsReadsLeaveOutAShapedLinkIntoADeletedDocument).
const deletedShapedTarget = "# Target\n\n:::callout{#t1 kind=\"note\" title=\"\"}\nThe corpus lives in one database.\n:::\n"

// decisionsRowsNaming is every row of the two Decisions reads of issue, read as alice, that names
// document, the issue's document whose dispatch:// address is ref: an /api/v1 entry of a node of
// it, at its address or shown by its block; a reading of it under any entry; a shaped link of an
// entry into it; a decision of the old decisions member at its address or linking into it; and an
// /api/v2 item at its address or linking into it. Each row is described by the member that holds
// it, the rows sorted, so two reads that name the document alike answer equal lists.
func decisionsRowsNaming(t *testing.T, handler http.Handler, issue string, document decisionDocument, ref string) []string {
	t.Helper()
	ofDocument := func(node string) bool { return strings.HasPrefix(node, document.refKey+"#") }
	ofAddress := func(held string) bool { return held == ref || strings.HasPrefix(held, ref+"#") }
	into := func(link model.DecisionLink) bool {
		return ofDocument(link.To.ID) || ofAddress(link.To.Document) || ofAddress(link.To.Ref)
	}
	var rows []string
	view := readIssueDecisions(t, handler, issue)
	for _, entry := range view.Entries {
		if ofDocument(entry.Node.ID) || ofAddress(entry.Ref) || (entry.Document != nil && entry.Document.ArtifactID == document.id) {
			rows = append(rows, "v1 entry "+entry.Node.ID)
		}
		for _, reading := range entry.Readings {
			if ofDocument(reading.Node.ID) || (reading.ArtifactID != nil && *reading.ArtifactID == document.id) {
				rows = append(rows, "v1 reading "+reading.Node.ID+" of "+entry.Node.ID)
			}
		}
		for _, link := range entry.Shaped {
			if into(link) {
				rows = append(rows, "v1 shaped "+link.To.ID+" of "+entry.Node.ID)
			}
		}
	}
	for _, decision := range view.Decisions {
		if ofAddress(decision.Ref) {
			rows = append(rows, "v1 decision "+decision.Ref)
		}
		for _, link := range decision.Links {
			if into(link) {
				rows = append(rows, "v1 decision link "+link.To.ID+" of "+decision.Ref)
			}
		}
	}
	response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue+"/decisions", nil, "alice")
	if response.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/issues/%s/decisions: status=%d body=%s", issue, response.Code, response.Body.String())
	}
	for _, item := range decodeBody[struct {
		Items []displaymodel.Decision `json:"items"`
	}](t, response).Items {
		if ofAddress(item.Ref) {
			rows = append(rows, "v2 item "+item.Ref)
		}
		for _, link := range item.Links {
			if into(link) {
				rows = append(rows, "v2 item link "+link.To.ID+" of "+item.Ref)
			}
		}
	}
	slices.Sort(rows)
	return rows
}

// requireLeftOutWhileDeleted deletes document, the issue's document at ref, as alice, and
// restores it, holding the rows of the Decisions reads that name it (decisionsRowsNaming) to each
// step: before the delete they hold each of want; while it is deleted they hold none, and
// whileDeleted runs its own checks; once it is restored they are the rows they held before the
// delete.
func requireLeftOutWhileDeleted(t *testing.T, handler http.Handler, issue string, document decisionDocument, ref string, whileDeleted func(), want ...string) {
	t.Helper()
	before := decisionsRowsNaming(t, handler, issue, document, ref)
	for _, row := range want {
		if !slices.Contains(before, row) {
			t.Fatalf("before the delete of %s the Decisions reads hold %q, want %s among them", ref, before, row)
		}
	}
	removedDocument(t, handler, document.id)
	if held := decisionsRowsNaming(t, handler, issue, document, ref); len(held) != 0 {
		t.Errorf("while %s is deleted the Decisions reads still hold %q, want no row of it", ref, held)
	}
	whileDeleted()
	restoredDocument(t, handler, document.id)
	if after := decisionsRowsNaming(t, handler, issue, document, ref); !slices.Equal(after, before) {
		t.Errorf("after the restore of %s the Decisions reads hold %q, want %q, the rows they held before the delete", ref, after, before)
	}
}

// TestTheDecisionsReadsLeaveOutADeletedDocumentsDecisions: an ordinary document of an issue holds
// a typed decision with a reading inside it. Before its delete both Decisions reads hold them:
// /api/v1's entries hold the decision's node and the reading among its readings, and /api/v1's old
// decisions member and /api/v2's items hold the decision's address. While the document is
// deleted no row of either read names it, and the /api/v2 Keep of the decision answers 410
// ARTIFACT_DELETED: the issue's path names no document, and no document that is not deleted holds
// the decision, so the Keep finds it in the deleted document (issueDecisionOf). The restore brings
// each row back.
func TestTheDecisionsReadsLeaveOutADeletedDocumentsDecisions(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "DELD", "A decision a delete takes", "The spec.\n")
	choices := uploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "choices.md", deletedDecisionText).Artifact
	awaitSettled(t, database, choices.ID)
	document := readDecisionDocument(t, database, issue.Key, choices.Slug)
	ref := "dispatch://" + issue.Key + "/artifact/" + choices.Slug
	decision, reading := refs.BlockAddress(document.refKey, deletedDecisionBlock), refs.BlockAddress(document.refKey, deletedReadingBlock)
	address := refs.BlockRef(ref, deletedDecisionBlock)
	keep := "/api/v2/issues/" + issue.Key + "/decisions/" + deletedDecisionBlock + "/state"
	requireLeftOutWhileDeleted(t, handler, issue.Key, document, ref, func() {
		requireDeletedAnswer(t, "PUT "+keep+" for the deleted "+choices.Name,
			dispatchRequest(t, handler, http.MethodPut, keep, map[string]any{"state": "kept", "text_sha256": walkDigest}, "alice"))
	}, "v1 entry "+decision, "v1 reading "+reading+" of "+decision, "v1 decision "+address, "v2 item "+address)
}

// TestTheDecisionsReadsLeaveOutAReadingOfADeletedDocument: a separate document of the issue,
// copy.md, holds a copy of an answered ask with a reading inside it, whose part_of is the source
// ask's node, so the source ask's entry lists the reading. While copy.md is deleted the read still
// answers the ask's entry, whose own document stands, and leaves the reading out; the restore
// lists it again, from the node and the tuples the delete kept.
func TestTheDecisionsReadsLeaveOutAReadingOfADeletedDocument(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour})
	documents := deps.Docs.(*docs.Service)
	issue := createInteractionIssue(t, handler, "DELR", "A reading a delete takes", "The spec.\n")
	uploadAs(t, handler, issue.Key, "asks.md", deletedSourceAsk, "alice")
	settleIssue(t, documents, issue.Key)
	ask := blockAskID(t, handler, issue.Key, "a1")
	answerDecisionBlock(t, handler, ask, "alice", []string{"REST"}, "", nil)
	uploadAs(t, handler, issue.Key, "copy.md", deletedCopiedAsk, "alice")
	copied := readDecisionDocument(t, database, issue.Key, "copy-md")
	requireLeftOutWhileDeleted(t, handler, issue.Key, copied, "dispatch://"+issue.Key+"/artifact/copy-md", func() {
		if view := readIssueDecisions(t, handler, issue.Key); !slices.ContainsFunc(view.Entries, func(entry decisionEntry) bool { return entry.Node.ID == ask }) {
			t.Errorf("while copy.md is deleted the Decisions read holds no entry of the ask %s, whose own document stands: %#v", ask, view.Entries)
		}
	}, "v1 reading "+refs.BlockAddress(copied.refKey, "g1")+" of "+ask)
}

// TestTheDecisionsReadsLeaveOutAShapedLinkIntoADeletedDocument: a decision of choices.md shaped a
// block of a separate document of the issue, target.md. While target.md is deleted both Decisions
// reads still answer the decision, whose own document stands, and leave the link out: /api/v1's
// entry's shaped, its old decisions member's links and /api/v2's item's links. The restore answers
// the link again, from the shaped tuple the delete kept.
func TestTheDecisionsReadsLeaveOutAShapedLinkIntoADeletedDocument(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "DELL", "A link a delete takes", "The spec.\n")
	owner := "/api/v1/issues/" + issue.Key
	target := uploadDocument(t, handler, owner, "target.md", deletedShapedTarget).Artifact
	targetRef := "dispatch://" + issue.Key + "/artifact/" + target.Slug
	choices := uploadDocument(t, handler, owner, "choices.md",
		":::decision{#d1 shaped=\""+refs.BlockRef(targetRef, "t1")+"\"}\nWe keep one database.\n:::\n").Artifact
	awaitSettled(t, database, target.ID, choices.ID)
	targeted, deciding := readDecisionDocument(t, database, issue.Key, target.Slug), readDecisionDocument(t, database, issue.Key, choices.Slug)
	decision, shaped := refs.BlockAddress(deciding.refKey, "d1"), refs.BlockAddress(targeted.refKey, "t1")
	address := refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+choices.Slug, "d1")
	requireLeftOutWhileDeleted(t, handler, issue.Key, targeted, targetRef, func() {
		if view := readIssueDecisions(t, handler, issue.Key); !slices.ContainsFunc(view.Entries, func(entry decisionEntry) bool { return entry.Node.ID == decision }) {
			t.Errorf("while target.md is deleted the Decisions read holds no entry of the decision %s, whose own document stands: %#v", decision, view.Entries)
		}
	}, "v1 shaped "+shaped+" of "+decision, "v1 decision link "+shaped+" of "+address, "v2 item link "+shaped+" of "+address)
}

// TestTheV2KeepTakesALiveDecisionOverADeletedOneOfTheSameBlock: two documents of an issue hold a
// decision at the block d1, the older a.md and the newer b.md. Once a.md is deleted, the /api/v2
// Keep of d1, whose path names no document, keeps b.md's decision, the one the Decisions read
// lists, and not a.md's deleted one (issueDecisionOf). Once b.md is deleted too, the Keep is
// refused 410 ARTIFACT_DELETED.
func TestTheV2KeepTakesALiveDecisionOverADeletedOneOfTheSameBlock(t *testing.T) {
	t.Parallel()
	handler, database, _ := newTestServer(t, testServerOptions{})
	createReferenceAPIProject(t, handler, "DELK")
	issue := createSpecIssue(t, handler, "DELK", "A spec to decide about.\n")
	upload := func(name, words string) model.Artifact {
		t.Helper()
		uploaded := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
			"name": name, "actor": sessionActor(), "content": ":::decision{#d1}\n" + words + "\n:::\n",
		})
		requireAgentWrite(t, "the agent's "+name, uploaded, http.StatusCreated)
		return decodeBody[artifactUploadResponse](t, uploaded).Artifact
	}
	older := upload("a.md", "We keep one database.")
	newer := upload("b.md", "We keep two databases.")
	awaitSettled(t, database, older.ID, newer.ID)
	removedDocument(t, handler, older.ID)

	newerRef := refs.BlockRef("dispatch://"+issue.Key+"/artifact/"+newer.Slug, "d1")
	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+issue.Key+"/decisions", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("GET the decisions: status=%d body=%s", listed.Code, listed.Body.String())
	}
	var live *displaymodel.Decision
	items := decodeBody[struct {
		Items []displaymodel.Decision `json:"items"`
	}](t, listed).Items
	for index := range items {
		if items[index].Ref == newerRef {
			live = &items[index]
		}
	}
	if live == nil {
		t.Fatalf("the Decisions read lists no decision at %s: %s", newerRef, listed.Body.String())
	}
	keep := "/api/v2/issues/" + issue.Key + "/decisions/d1/state"
	kept := dispatchRequest(t, handler, http.MethodPut, keep, map[string]any{"state": "kept", "text_sha256": live.TextSHA256}, "alice")
	if kept.Code != http.StatusOK {
		t.Fatalf("PUT %s with b.md's sum while a.md is deleted: status=%d body=%s, want 200", keep, kept.Code, kept.Body.String())
	}
	if got := decodeBody[model.DecisionKeep](t, kept); got.ArtifactID != newer.ID || got.BlockID != "d1" {
		t.Fatalf("the Keep = %#v, want d1 of b.md (%s)", got, newer.ID)
	}

	removedDocument(t, handler, newer.ID)
	requireDeletedAnswer(t, "PUT "+keep+" once both documents are deleted",
		dispatchRequest(t, handler, http.MethodPut, keep, map[string]any{"state": "kept", "text_sha256": live.TextSHA256}, "alice"))
}
