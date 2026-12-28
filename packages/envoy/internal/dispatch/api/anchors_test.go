package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestQuoteAnchorWritesServerMark(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := newInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := createInteractionIssue(t, handler, "TEST", "Quote anchor", "The quick brown fox")

	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Why brown?",
		"anchor":   map[string]any{"artifact": "spec", "quote": "brown"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create quote anchor: status=%d body=%s", created.Code, created.Body.String())
	}
	ask := decodeBody[struct {
		ID     string `json:"id"`
		Anchor struct {
			ArtifactID string `json:"artifact_id"`
			MarkID     string `json:"mark_id"`
			Version    int    `json:"version"`
			Quote      string `json:"quote"`
			Orphaned   bool   `json:"orphaned"`
		} `json:"anchor"`
	}](t, created)
	if ask.Anchor.ArtifactID != issue.PrimaryArtifactID || ask.Anchor.MarkID != ask.ID || ask.Anchor.Version != 1 || ask.Anchor.Quote != "brown" || ask.Anchor.Orphaned {
		t.Fatalf("quote anchor = %#v, want mark-backed brown at version 1", ask.Anchor)
	}
	if anchored, err := documentService.VerifyMark(context.Background(), issue.PrimaryArtifactID, docs.MarkAsk, ask.ID); err != nil || anchored.Quote != "brown" {
		t.Fatalf("server-written ask mark = %q, %v", anchored.Quote, err)
	}
	text := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil, "alice")
	if text.Code != http.StatusOK || strings.Contains(text.Body.String(), "<span") {
		t.Fatalf("marked document text: status=%d body=%s", text.Code, text.Body.String())
	}
}

func TestBlockRangeAnchorChecksTheIntendedBlockAndOffsets(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Block range", "A ledger moves.\n\n📒 ledger stays.")
	blocks := decodeBody[[]model.ArtifactBlock](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil, "alice"))
	if len(blocks) != 2 || blocks[1].ID == "" {
		t.Fatalf("expected two named blocks, got %+v", blocks)
	}
	second := blocks[1].ID
	path := "/api/v1/issues/" + issue.Key + "/comments"
	post := func(id string, from, to int) *httptest.ResponseRecorder {
		return dispatchRequest(t, handler, http.MethodPost, path, map[string]any{
			"body": "Why this ledger?",
			"anchor": map[string]any{
				"artifact":    "spec",
				"block_range": map[string]any{"block_id": id, "from": from, "to": to, "quote": "ledger"},
			},
		}, "alice")
	}
	for _, refusal := range []*httptest.ResponseRecorder{post(second, 2, 8), post("removed-block", 3, 9)} {
		if refusal.Code != http.StatusConflict {
			t.Errorf("stale block range: status=%d body=%s", refusal.Code, refusal.Body.String())
		}
	}
	created := post(second, 3, 9)
	if created.Code != http.StatusCreated {
		t.Fatalf("exact block range: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := decodeBody[model.Comment](t, created)
	if comment.Anchor == nil || comment.Anchor.BlockID == nil || *comment.Anchor.BlockID != second || comment.Anchor.Quote != "ledger" {
		t.Fatalf("anchor %+v did not name the second block's ledger", comment.Anchor)
	}
	comments := decodeBody[[]model.Comment](t, dispatchRequest(t, handler, http.MethodGet, path, nil, "alice"))
	if len(comments) != 1 || comments[0].ID != comment.ID {
		t.Fatalf("saved comments = %+v, want only the identified quote", comments)
	}
}

func TestProjectQuoteSourceRangeAcrossAPIVersions(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	project := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects", map[string]string{
		"key": "TEST", "name": "Quote source project",
	}, "alice")
	if project.Code != http.StatusCreated {
		t.Fatalf("project: %d %s", project.Code, project.Body.String())
	}
	upload := dispatchRequest(t, handler, http.MethodPost, "/api/v1/projects/TEST/artifacts", map[string]any{
		"name": "selected passage.md", "content": "## 📒 ledger\n\nmirror follows\n\nDistant paragraph.\n",
	}, "alice")
	if upload.Code != http.StatusCreated {
		t.Fatalf("upload: %d %s", upload.Code, upload.Body.String())
	}
	artifact := decodeBody[model.Artifact](t, upload)
	blocks := decodeBody[[]model.ArtifactBlock](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifact.ID+"/blocks", nil, "alice"))
	if len(blocks) != 3 || blocks[0].ID == "" || blocks[1].ID == "" {
		t.Fatalf("expected three named blocks, got %+v", blocks)
	}
	first, last := blocks[0].ID, blocks[1].ID
	point := func(id string, offset int) map[string]any { return map[string]any{"block_id": id, "offset": offset} }
	encoding := fmt.Sprintf(`[[%q,3],[%q,6],[[0,"heading",%q,"",["2"],null],[1,"text","","ledger",null,null],[0,"paragraph",%q,"",null,null],[1,"text","","mirror",null,null]]]`+"\n", first, last, first, last)
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(encoding)))
	edit := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifact.ID+"/edits", map[string]any{
		"ops": []model.EditOp{{Op: "replace", Find: "Distant paragraph.", With: "A longer distant paragraph."}},
	}, "alice")
	if edit.Code != http.StatusOK {
		t.Fatalf("distant edit: %d %s", edit.Code, edit.Body.String())
	}
	body := "> ## ledger\n>\n> mirror\n\nMy reply."
	for _, version := range []string{"v1", "v2"} {
		t.Run(version, func(t *testing.T) {
			path := "/api/" + version + "/artifacts/" + artifact.ID + "/comments"
			for _, row := range []struct {
				name      string
				rangeData map[string]any
				extra     map[string]any
				status    int
			}{
				{"forged extent", map[string]any{"start": point(first, 2), "end": point(last, 6), "sha256": digest}, nil, http.StatusConflict},
				{"malformed digest", map[string]any{"start": point(first, 3), "end": point(last, 6), "sha256": "not a digest"}, nil, http.StatusBadRequest},
				{"missing offset", map[string]any{"start": map[string]any{"block_id": first}, "end": point(last, 6), "sha256": digest}, nil, http.StatusBadRequest},
				{"ambiguous forms", map[string]any{"start": point(first, 3), "end": point(last, 6), "sha256": digest}, map[string]any{"source_snapshot": "AAA="}, http.StatusBadRequest},
				{"unchanged", map[string]any{"start": point(first, 3), "end": point(last, 6), "sha256": digest}, nil, http.StatusCreated},
			} {
				t.Run(row.name, func(t *testing.T) {
					anchor := map[string]any{"artifact": artifact.ID, "source_range": row.rangeData}
					for key, value := range row.extra {
						anchor[key] = value
					}
					response := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"body": body, "anchor": anchor}, "alice")
					if response.Code != row.status {
						t.Fatalf("comment: got %d, want %d: %s", response.Code, row.status, response.Body.String())
					}
					if row.status == http.StatusCreated {
						comment := decodeBody[model.Comment](t, response)
						if comment.Body != body || comment.Anchor != nil {
							t.Errorf("comment got body %q, anchor %+v", comment.Body, comment.Anchor)
						}
					}
				})
			}
		})
	}
}

func TestQuoteSourceRangeIsDocumentedInBothAPIVersions(t *testing.T) {
	t.Parallel()
	eachOpenAPIVersion(t, func(t *testing.T, version apiVersion) {
		_, doc := readOpenAPI(t, version)
		var anchor struct {
			Properties map[string]json.RawMessage `json:"properties"`
		}
		if err := json.Unmarshal(doc.Components.Schemas["AnchorInput"], &anchor); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(anchor.Properties["source_range"]), "/AnchorSourceRange") ||
			!strings.Contains(string(anchor.Properties["source_snapshot"]), `"type": "string"`) {
			t.Errorf("AnchorInput properties = %s", doc.Components.Schemas["AnchorInput"])
		}
	})
}

func TestMarkAnchorVerifiesBrowserMark(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := createInteractionIssue(t, handler, "TEST", "Browser mark", "The quick brown fox")
	writeBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
		Kind: docs.MarkComment,
		ID:   "m-1",
		By:   model.Actor{Kind: "user", ID: "alice"},
	}, "quick")

	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body":   "why",
		"anchor": map[string]any{"artifact": "spec", "mark_id": "m-1"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("record browser mark: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := decodeBody[struct {
		ID     string `json:"id"`
		Anchor struct {
			MarkID string `json:"mark_id"`
			Quote  string `json:"quote"`
		} `json:"anchor"`
	}](t, created)
	if comment.Anchor.MarkID != "m-1" || comment.Anchor.Quote != "quick" {
		t.Fatalf("browser-mark anchor = %#v, want m-1 / quick", comment.Anchor)
	}
	if projection := awaitMarkProjection(t, database, issue.PrimaryArtifactID, "m-1"); projection["text"] != "why" {
		t.Fatalf("browser-mark projection = %#v, want m-1 record", projection)
	}
	if _, found := findMarkProjection(t, database, issue.PrimaryArtifactID, comment.ID); found {
		t.Fatalf("browser-mark projection unexpectedly uses row id %q", comment.ID)
	}
}

func writeBrowserMark(t testing.TB, database *store.Store, documentService *docs.Service, artifactID string, mark docs.MarkSpec, quote string) {
	t.Helper()
	tx, err := database.Pool.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin browser mark: %v", err)
	}
	defer tx.Rollback(context.Background())
	ctx, ledger := documentService.Join(context.Background(), tx)
	defer ledger.Discard()
	if _, err := documentService.MarkQuote(ctx, artifactID, mark, quote, nil); err != nil {
		t.Fatalf("write browser mark: %v", err)
	}
	if err := ledger.Commit(context.Background()); err != nil {
		t.Fatalf("commit browser mark: %v", err)
	}
}

func browserSuggestionAttrs(id, by, kind string) *pmdoc.MarkAttrs {
	return &pmdoc.MarkAttrs{Core: pmdoc.SuggestionMarkAttrs{
		ID: pmdoc.Some(id), By: pmdoc.Some(by), Kind: pmdoc.Some(kind),
	}}
}

func TestMarkAnchorSuggestionProjectsBrowserKind(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := createInteractionIssue(t, handler, "TEST", "Browser suggestion", "The quick brown fox")
	writeBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
		Kind:  docs.MarkSuggestion,
		ID:    "m-insert",
		Attrs: browserSuggestionAttrs("m-insert", "user:alice", "insert"),
	}, "quick")

	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body":       "new text",
		"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-insert"},
		"suggestion": map[string]string{"replace_with": "new text"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("record browser insert suggestion: status=%d body=%s", created.Code, created.Body.String())
	}
	if projection := loadMarkProjection(t, database, issue.PrimaryArtifactID, "m-insert"); projection["kind"] != "insert" {
		t.Fatalf("browser insert projection = %#v, want kind insert", projection)
	}
}

func TestQuoteAnchorCommentSpansParagraphs(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := newInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := createInteractionIssue(t, handler, "TEST", "Cross-block comment", "one\n\ntwo")
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "why", "anchor": map[string]any{"artifact": "spec", "quote": "one two"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create cross-block comment: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := decodeBody[model.Comment](t, created)
	if comment.Anchor == nil || comment.Anchor.Quote != "one two" {
		t.Fatalf("cross-block comment anchor = %#v, want one two", comment.Anchor)
	}
}

func TestSuggestionAcceptSpansParagraphs(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, _ := newInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour, MarkWait: 50 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := createInteractionIssue(t, handler, "TEST", "Cross-block suggestion", "one\n\ntwo")
	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "replace both", "anchor": map[string]any{"artifact": "spec", "quote": "one two"},
		"suggestion": map[string]string{"replace_with": "replacement"}, "actor": sessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create cross-block suggestion: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := decodeBody[model.Comment](t, created)
	accepted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")
	if accepted.Code != http.StatusOK {
		t.Fatalf("accept cross-block suggestion: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	if markdown, err := documentService.Text(context.Background(), issue.PrimaryArtifactID); err != nil || markdown != "replacement\n" {
		t.Fatalf("accepted cross-block document = %q (%v), want replacement", markdown, err)
	}
	if _, err := documentService.VerifyMark(context.Background(), issue.PrimaryArtifactID, docs.MarkSuggestion, comment.Anchor.MarkID); !errors.Is(err, docs.ErrAnchorMissing) {
		t.Fatalf("cross-block suggestion mark = %v, want missing", err)
	}
}

const malformedAsk = ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n\n```\ncode\n```\n:::\n"

func browserDocumentService(t *testing.T) (*docs.Service, http.Handler, *store.Store) {
	t.Helper()
	documentService, handler, database, _ := browserDocumentServer(t)
	return documentService, handler, database
}

func browserDocumentServer(t testing.TB) (*docs.Service, http.Handler, *store.Store, *server) {
	t.Helper()
	return browserDocumentServerLoggingTo(t, nil)
}

func browserDocumentServerLoggingTo(t testing.TB, logger *slog.Logger) (*docs.Service, http.Handler, *store.Store, *server) {
	t.Helper()
	var documentService *docs.Service
	handler, database, _, served := newInteractionServer(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{
			Store: database, Settle: time.Hour, MarkWait: 50 * time.Millisecond,
			Identity: headerIdentity(database), Logger: logger,
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	return documentService, handler, database, served
}

func browserDocumentServiceOn(t *testing.T, settles *clocktest.Fake) (*docs.Service, http.Handler, *store.Store) {
	t.Helper()
	var documentService *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{
			Store: database, Settle: time.Hour, MarkWait: 50 * time.Millisecond,
			Identity: headerIdentity(database), Clock: settles,
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		return documentService
	})
	return documentService, handler, database
}

func writeBrowserDocument(t *testing.T, documentService *docs.Service, artifactID, markdown string) {
	t.Helper()
	written, err := pmdoc.Parse(markdown)
	if err != nil {
		t.Fatalf("parse the browser's document: %v", err)
	}
	peer := connectBrowserPeer(t, documentService, artifactID)
	testcleanup.Add(t, peer.close)
	peer.edit(t, func(tree *pmdoc.Node) error {
		tree.Children = written.Children
		return nil
	})
	rendered, err := pmdoc.Render(written)
	if err != nil {
		t.Fatalf("render the browser's document: %v", err)
	}
	waitForLiveText(t, documentService, artifactID, rendered)
}

func TestSuggestionActionsAreRefusedOnlyForAnAskAnAcceptBroke(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name, seed, browser, quote, replaceWith, action, want string
		browserInsert                                         bool
	}{
		{name: "a typo fix beside the ask", seed: "Intro typo.\n", browser: "Intro typo.\n\n" + malformedAsk,
			quote: "typo", replaceWith: "fixed", action: "accept", want: "Intro fixed."},
		{name: "a block accept beside the ask", seed: "Intro typo.\n", browser: "Intro typo.\n\n" + malformedAsk,
			quote: "Intro typo.", replaceWith: "Intro fixed.\n\nMore.\n", action: "accept", want: "Intro fixed.\n\nMore."},
		{name: "a reject of a browser insert", seed: "The quick brown fox\n", browser: "The quick brown fox\n\n" + malformedAsk,
			quote: "quick ", action: "reject", want: "The brown fox", browserInsert: true},
		{name: "a typo fix inside an ask already malformed", seed: "Intro.\n", browser: "Intro.\n\n" + malformedAsk,
			quote: "one", replaceWith: "two", action: "accept", want: "Which two?"},
		{name: "a reject that empties the question it inserted", seed: "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n",
			quote: "Which one?", action: "reject", want: "Intro.", browserInsert: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			documentService, handler, database := browserDocumentService(t)
			issue := createInteractionIssue(t, handler, "TEST", "Beside a malformed ask", test.seed)
			if test.browser != "" {
				writeBrowserDocument(t, documentService, issue.PrimaryArtifactID, test.browser)
			}
			anchor := map[string]any{"artifact": "spec", "quote": test.quote}
			if test.browserInsert {
				writeBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
					Kind: docs.MarkSuggestion, ID: "m-insert", Attrs: browserSuggestionAttrs("m-insert", "user:alice", "insert"),
				}, test.quote)
				anchor = map[string]any{"artifact": "spec", "mark_id": "m-insert"}
			}
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "suggested", "anchor": anchor, "suggestion": map[string]string{"replace_with": test.replaceWith},
			}, "alice")
			if created.Code != http.StatusCreated {
				t.Fatalf("create the suggestion: status=%d body=%s", created.Code, created.Body.String())
			}
			comment := decodeBody[model.Comment](t, created)

			acted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/"+test.action, map[string]any{}, "alice")

			if acted.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", test.action, acted.Code, acted.Body.String())
			}
			if text, err := documentService.Text(context.Background(), issue.PrimaryArtifactID); err != nil || !strings.Contains(text, test.want) {
				t.Fatalf("document after the %s = %q (%v), want it to hold %q", test.action, text, err, test.want)
			}
		})
	}
}

func TestSuggestionAcceptKeepsTheCalloutItLandsIn(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, replaceWith, body string }{
		{name: "a rule", replaceWith: "***\n", body: "---\n"},
		{name: "a list", replaceWith: "- a\n", body: "- a\n"},
		{name: "a heading", replaceWith: "# h\n", body: "# h\n"},
		{name: "a blockquote", replaceWith: "> q\n", body: "> q\n"},
		{name: "a code block", replaceWith: "```\ncode\n```\n", body: "```\ncode\n```\n"},
		{name: "two paragraphs", replaceWith: "a\n\nb\n", body: "a\n\nb\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var documentService *docs.Service
			handler, _ := newInteractionHandler(t, func(database *store.Store) docs.API {
				documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour, MarkWait: 50 * time.Millisecond})
				testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
				return documentService
			})
			issue := createInteractionIssue(t, handler, "TEST", "A callout's only paragraph",
				"Intro.\n\n:::callout{#c1 kind=\"warning\" title=\"T\"}\nOnly.\n:::\n")
			created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": "Only."},
				"suggestion": map[string]string{"replace_with": test.replaceWith}, "actor": sessionActor(),
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("create the suggestion: status=%d body=%s", created.Code, created.Body.String())
			}
			comment := decodeBody[model.Comment](t, created)

			accepted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")

			if accepted.Code != http.StatusOK {
				t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
			}
			want := "Intro.\n\n:::callout{#c1 kind=\"warning\" title=\"T\"}\n" + test.body + ":::\n"
			if text, err := documentService.Text(context.Background(), issue.PrimaryArtifactID); err != nil || text != want {
				t.Fatalf("document after the accept = %q (%v), want %q", text, err, want)
			}
		})
	}
}

func TestSuggestionAcceptKeepsTheAskItLandsIn(t *testing.T) {
	t.Parallel()
	handler, _ := blockAskHandler(t)
	issue, askID := seedBlockAsk(t, handler, "Two paragraphs in a question", "decision", transportAsk, "Which transport?")
	read := readBlockAsk(t, handler, askID)
	if answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
		"selected": []string{"REST"}, "text": "REST first.", "expected_edited_at": read.EditedAt,
	}, "alice"); answered.Code != http.StatusOK {
		t.Fatalf("answer the ask: status=%d body=%s", answered.Code, answered.Body.String())
	}
	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": "transport"},
		"suggestion": map[string]string{"replace_with": "one\n\ntwo\n"}, "actor": sessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the suggestion: status=%d body=%s", created.Code, created.Body.String())
	}
	comment := decodeBody[model.Comment](t, created)

	accepted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")

	if accepted.Code != http.StatusOK {
		t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
	}
	settleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-accept")
	asks := decodeBody[[]model.Ask](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks?state=all", nil, "alice"))
	if len(asks) != 2 {
		t.Fatalf("asks after the accept = %+v, want the answered ask and settleDocument's marker", asks)
	}
	ask := readBlockAsk(t, handler, askID)
	if ask.BlockID == nil || *ask.BlockID != "decision" || ask.State != "answered" || len(ask.Options) != 2 ||
		ask.Question != "Which transport?" {
		t.Fatalf("the answered ask after the accept: block=%v state=%q options=%d question=%q",
			ask.BlockID, ask.State, len(ask.Options), ask.Question)
	}
	if text := documentMarkdown(t, handler, issue.PrimaryArtifactID); !strings.Contains(text, "\nWhich transport?\n") {
		t.Fatalf("the document after the accept holds no decided question written back:\n%s", text)
	}
}

func TestSuggestionAcceptRewritesOnlyTheTypedBlockUnderItsOwnID(t *testing.T) {
	t.Parallel()
	minted := regexp.MustCompile(`#[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)
	for _, test := range []struct{ name, spec, quote, replaceWith, want string }{
		{name: "a callout under no id", spec: "Intro.\n\n:::callout{#c1 kind=\"note\" title=\"\"}\nA note.\n:::\n",
			quote: "A note.", replaceWith: ":::callout{kind=\"note\"}\nReworded.\n:::\n",
			want: "Intro.\n\n::::callout{#c1 kind=\"note\" title=\"\"}\n:::callout{#<minted> kind=\"note\" title=\"\"}\nReworded.\n:::\n::::\n"},
		{name: "a callout under no id, in a list item inside a callout",
			spec:  "::::callout{#outer kind=\"note\" title=\"\"}\n- Lead.\n\n  :::callout{#c1 kind=\"note\" title=\"\"}\n  A note.\n  :::\n::::\n",
			quote: "A note.", replaceWith: ":::callout{kind=\"note\"}\nReworded.\n:::\n",
			want: ":::::callout{#outer kind=\"note\" title=\"\"}\n- Lead.\n\n  ::::callout{#c1 kind=\"note\" title=\"\"}\n  :::callout{#<minted> kind=\"note\" title=\"\"}\n  Reworded.\n  :::\n  ::::\n:::::\n"},
		{name: "a callout under no id, in a blockquote inside a callout",
			spec:  ":::callout{#outer kind=\"note\" title=\"\"}\n> :::callout{#c1 kind=\"note\" title=\"\"}\n> A note.\n> :::\n:::\n",
			quote: "A note.", replaceWith: ":::callout{kind=\"note\"}\nReworded.\n:::\n",
			want: ":::callout{#outer kind=\"note\" title=\"\"}\n> ::::callout{#c1 kind=\"note\" title=\"\"}\n> :::callout{#<minted> kind=\"note\" title=\"\"}\n> Reworded.\n> :::\n> ::::\n:::\n"},
		{name: "the inner of two callouts under its own id",
			spec:  ":::callout{#outer kind=\"note\" title=\"\"}\nOuter.\n\n:::callout{#inner kind=\"note\" title=\"\"}\nWhich one?\n:::\n",
			quote: "Which one?", replaceWith: ":::callout{#inner kind=\"warning\" title=\"\"}\nReworded.\n:::\n",
			want: "::::callout{#outer kind=\"note\" title=\"\"}\nOuter.\n\n:::callout{#inner kind=\"warning\" title=\"\"}\nReworded.\n:::\n::::\n"},
		{name: "the inner of two callouts under its own id, and a paragraph after it",
			spec:  ":::callout{#outer kind=\"note\" title=\"\"}\nOuter.\n\n:::callout{#inner kind=\"note\" title=\"\"}\nWhich one?\n:::\n",
			quote: "Which one?", replaceWith: ":::callout{#inner kind=\"warning\" title=\"\"}\nReworded.\n:::\n\nTail.\n",
			want: "::::callout{#outer kind=\"note\" title=\"\"}\nOuter.\n\n:::callout{#inner kind=\"warning\" title=\"\"}\nReworded.\n:::\n\nTail.\n::::\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			var documentService *docs.Service
			handler, _ := newInteractionHandler(t, func(database *store.Store) docs.API {
				documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour, MarkWait: 50 * time.Millisecond})
				testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
				return documentService
			})
			issue := createInteractionIssue(t, handler, "TEST", "A typed block rewritten", test.spec)
			created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": test.quote},
				"suggestion": map[string]string{"replace_with": test.replaceWith}, "actor": sessionActor(),
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("create the suggestion: status=%d body=%s", created.Code, created.Body.String())
			}
			comment := decodeBody[model.Comment](t, created)

			accepted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")

			if accepted.Code != http.StatusOK {
				t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
			}
			text, err := documentService.Text(context.Background(), issue.PrimaryArtifactID)
			if got := minted.ReplaceAllString(text, "#<minted>"); err != nil || got != test.want {
				t.Fatalf("document after the accept = %q (%v), want %q", got, err, test.want)
			}
		})
	}
}

func TestSuggestionAcceptRewritesATypedBlockInPlaceBesideOtherBlocks(t *testing.T) {
	t.Parallel()
	const (
		ask     = ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n"
		callout = ":::callout{#c1 kind=\"note\" title=\"\"}\nWhich one?\n:::\n"
		newAsk  = ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nReworded?\n:::\n"
		newNote = ":::callout{#c1 kind=\"warning\" title=\"\"}\nReworded?\n:::\n"
	)
	answeredA1 := regexp.MustCompile(`#a1 state="answered" answered_by="alice" answered_at="[^"]*" selected=\[\] answer="Go\."`)
	inList := func(block string) string {
		return "- Lead.\n\n  " + strings.ReplaceAll(strings.TrimSuffix(block, "\n"), "\n", "\n  ") + "\n"
	}
	inQuote := func(block string) string {
		return "> " + strings.ReplaceAll(strings.TrimSuffix(block, "\n"), "\n", "\n> ") + "\n"
	}
	for _, test := range []struct {
		name, spec, replaceWith, want string
		answered                      bool
	}{
		{name: "an ask and a paragraph after it", spec: "Intro.\n\n" + ask, replaceWith: newAsk + "\nTail.\n", want: "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\"}\nReworded?\n:::\n\nTail.\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an ask in a list item and a paragraph after it", spec: inList(ask), replaceWith: newAsk + "\nTail.\n", want: "- Lead.\n\n  :::ask{#a1 urgency=\"med\" multiple=\"false\"}\n  Reworded?\n  :::\n\n  Tail.\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an ask in a quote and a paragraph after it", spec: inQuote(ask), replaceWith: newAsk + "\nTail.\n", want: "> :::ask{#a1 urgency=\"med\" multiple=\"false\"}\n> Reworded?\n> :::\n>\n> Tail.\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an answered ask and a paragraph after it", spec: "Intro.\n\n" + ask, replaceWith: newAsk + "\nTail.\n", answered: true, want: "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\"}\nWhich one?\n:::\n\nTail.\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an answered ask in a list item and a paragraph after it", spec: inList(ask), replaceWith: newAsk + "\nTail.\n", answered: true, want: "- Lead.\n\n  :::ask{#a1 urgency=\"med\" multiple=\"false\"}\n  Which one?\n  :::\n\n  Tail.\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an answered ask in a quote and a paragraph after it", spec: inQuote(ask), replaceWith: newAsk + "\nTail.\n", answered: true, want: "> :::ask{#a1 urgency=\"med\" multiple=\"false\"}\n> Which one?\n> :::\n>\n> Tail.\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "a callout and a paragraph after it", spec: "Intro.\n\n" + callout, replaceWith: newNote + "\nTail.\n", want: "Intro.\n\n:::callout{#c1 kind=\"warning\" title=\"\"}\nReworded?\n:::\n\nTail.\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "a callout in a list item and a paragraph after it", spec: inList(callout), replaceWith: newNote + "\nTail.\n", want: "- Lead.\n\n  :::callout{#c1 kind=\"warning\" title=\"\"}\n  Reworded?\n  :::\n\n  Tail.\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "a callout in a quote and a paragraph after it", spec: inQuote(callout), replaceWith: newNote + "\nTail.\n", want: "> :::callout{#c1 kind=\"warning\" title=\"\"}\n> Reworded?\n> :::\n>\n> Tail.\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an ask and a paragraph before it", spec: "Intro.\n\n" + ask, replaceWith: "Lead.\n\n" + newAsk, want: "Intro.\n\nLead.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\"}\nReworded?\n:::\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an ask and a list after it", spec: "Intro.\n\n" + ask, replaceWith: newAsk + "\n- x\n- y\n", want: "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\"}\nReworded?\n:::\n\n- x\n- y\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an ask and a heading after it", spec: "Intro.\n\n" + ask, replaceWith: newAsk + "\n# Heading\n", want: "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\"}\nReworded?\n:::\n\n# Heading\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an ask and another ask after it", spec: "Intro.\n\n" + ask,
			replaceWith: newAsk + "\n:::ask{#a2 urgency=\"med\" multiple=\"false\" state=\"open\"}\nOther?\n:::\n", want: "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\"}\nReworded?\n:::\n\n:::ask{#a2 urgency=\"med\" multiple=\"false\"}\nOther?\n:::\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "a callout rewritten inside a blockquote", spec: "Intro.\n\n" + callout,
			replaceWith: "> " + strings.ReplaceAll(strings.TrimSuffix(newNote, "\n"), "\n", "\n> ") + "\n", want: "Intro.\n\n> :::callout{#c1 kind=\"warning\" title=\"\"}\n> Reworded?\n> :::\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an ask rewritten inside a list item", spec: "Intro.\n\n" + ask,
			replaceWith: "- item\n\n  " + strings.ReplaceAll(strings.TrimSuffix(newAsk, "\n"), "\n", "\n  ") + "\n", want: "Intro.\n\n- item\n\n  :::ask{#a1 urgency=\"med\" multiple=\"false\"}\n  Reworded?\n  :::\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
		{name: "an ask rewritten inside a callout under another id", spec: "Intro.\n\n" + ask,
			replaceWith: ":::callout{#c9 kind=\"note\" title=\"\"}\n" + newAsk, want: "Intro.\n\n::::callout{#c9 kind=\"note\" title=\"\"}\n:::ask{#a1 urgency=\"med\" multiple=\"false\"}\nReworded?\n:::\n::::\n\n:::ask{#after-accept urgency=\"low\" multiple=\"false\"}\nMarker after-accept?\n:::\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			handler, _ := blockAskHandler(t)
			issue := createInteractionIssue(t, handler, "TEST", "Rewritten in place", test.spec)
			if strings.Contains(test.spec, ":::ask") {
				awaitIndexedAskBlock(t, handler, issue.PrimaryArtifactID, "a1", "Which one?")
			}
			var askID string
			if strings.Contains(test.spec, ":::ask") {
				askID = blockAskID(t, handler, issue.Key, "a1")
			}
			if test.answered {
				read := readBlockAsk(t, handler, askID)
				if answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
					"selected": []string{}, "text": "Go.", "expected_edited_at": read.EditedAt,
				}, "alice"); answered.Code != http.StatusOK {
					t.Fatalf("answer the ask: status=%d body=%s", answered.Code, answered.Body.String())
				}
			}
			created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": "Which one?"},
				"suggestion": map[string]string{"replace_with": test.replaceWith}, "actor": sessionActor(),
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("create the suggestion: status=%d body=%s", created.Code, created.Body.String())
			}
			comment := decodeBody[model.Comment](t, created)

			accepted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")

			if accepted.Code != http.StatusOK {
				t.Fatalf("accept: status=%d body=%s", accepted.Code, accepted.Body.String())
			}
			settleDocument(t, handler, issue.PrimaryArtifactID, issue.Key, "after-accept")
			text := decodeBody[struct {
				Markdown string `json:"markdown"`
			}](t, textRead(t, handler, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", true))
			if text.Markdown != test.want {
				t.Fatalf("document after the accept = %q, want %q", text.Markdown, test.want)
			}
			if shown := agentText(t, handler, issue.PrimaryArtifactID); test.answered && !answeredA1.MatchString(shown) {
				t.Fatalf("the answered ask after the accept reads in the text's asks:\n%s\nwant it answered by alice with Go.", shown)
			}
			wantQuestion := "Reworded?"
			if test.answered {
				wantQuestion = "Which one?"
			}
			if askID != "" {
				if held := blockAskID(t, handler, issue.Key, "a1"); held != askID {
					t.Fatalf("block a1 holds ask %s after the accept, want %s", held, askID)
				}
				if ask := readBlockAsk(t, handler, askID); ask.Question != wantQuestion {
					t.Fatalf("the ask's question after the accept = %q, want %q", ask.Question, wantQuestion)
				}
			}
			if test.answered {
				if ask := readBlockAsk(t, handler, askID); ask.State != "answered" || ask.Answer == nil ||
					ask.Answer.Text == nil || *ask.Answer.Text != "Go." {
					t.Fatalf("the answered ask after the accept: state=%q answer=%+v question=%q", ask.State, ask.Answer, ask.Question)
				}
			}
		})
	}
}

const askSpec = "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n\nAfter.\n"

func TestSuggestionAcceptRefusals(t *testing.T) {
	t.Parallel()
	codeQuestion := "Which?\n\n```\ncode\n```\n"
	for _, test := range []struct {
		name, spec, browser, quote, replaceWith, code, reason string
		sameThroughEdits                                      bool
	}{
		{name: "a question given a code block", spec: askSpec, quote: "Which one?", replaceWith: codeQuestion,
			code: "INVALID_ASK_BLOCK", reason: `ask block \"a1\" has unsupported body node \"code_block\"`, sameThroughEdits: true},
		{name: "a question given a code block beside a malformed ask", quote: "Which one?", replaceWith: codeQuestion, spec: askSpec,
			browser: askSpec + "\n" + strings.NewReplacer("#a1", "#a2", "Which one?", "Ship it?").Replace(malformedAsk),
			code:    "INVALID_ASK_BLOCK", reason: `ask block \"a1\" has unsupported body node \"code_block\"`, sameThroughEdits: true},
		{name: "a paragraph after a free-text ask's new options", spec: askSpec, quote: "Which one?",
			replaceWith: "Which database?\n\n- Postgres\n- SQLite\n\nPick one by Friday.\n",
			code:        "INVALID_ASK_BLOCK", reason: `holds a paragraph after its options`},
		{name: "a second bullet list in an ask with options", quote: "Which one?", replaceWith: "Which?\n\n- X\n",
			spec: "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n\n- A\n- B\n:::\n",
			code: "INVALID_ASK_BLOCK", reason: `holds a second bullet list`},
		{name: "an ask's only question replaced by a heading", spec: askSpec, quote: "Which one?", replaceWith: "# h\n",
			code: "INVALID_ASK_BLOCK", reason: `ask block \"a1\" has unsupported body node \"heading\"`},
		{name: "an ask's whole question deleted", spec: askSpec, quote: "Which one?", replaceWith: "",
			code: "INVALID_ASK_BLOCK", reason: `ask block \"a1\" has an empty question`},
		{name: "an ask under a held id", spec: "Intro typo.\n\n" + askSpec, quote: "Intro typo.",
			replaceWith: ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nOther?\n:::\n",
			code:        "INVALID_MARKDOWN", reason: `block id \"a1\" would name two blocks`},
		{name: "an ask under an id held malformed", spec: "Intro typo.\n", browser: "Intro typo.\n\n" + malformedAsk, quote: "Intro typo.",
			replaceWith: ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nOther?\n:::\n",
			code:        "INVALID_MARKDOWN", reason: `block id \"a1\" would name two blocks`},
		{name: "an ask rewritten under another id", spec: askSpec, quote: "Which one?",
			replaceWith: ":::ask{#a2 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one, first?\n:::\n",
			code:        "INVALID_ASK_BLOCK", reason: `ask block \"a1\" has unsupported body node \"ask\"`},
		{name: "an ask rewritten under no id", spec: askSpec, quote: "Which one?",
			replaceWith: ":::ask{urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one, first?\n:::\n",
			code:        "INVALID_ASK_BLOCK", reason: `ask block \"a1\" has unsupported body node \"ask\"`},
		{name: "text from one ask's question into the next's", spec: "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n\n" +
			":::ask{#a2 urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n",
			quote: "one? Ship", replaceWith: "x", code: "INVALID_OP", reason: `field \"anchor\"`},
		{name: "text from one ask's question into the next's, deleted", spec: "Intro.\n\n:::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n\n" +
			":::ask{#a2 urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n",
			quote: "one? Ship", replaceWith: "", code: "INVALID_OP", reason: `field \"anchor\"`},
		{name: "text from one callout into the next", spec: ":::callout{#c1}\nWhich one?\n:::\n\n:::callout{#c2}\nShip it?\n:::\n",
			quote: "one? Ship", replaceWith: "x", code: "INVALID_OP", reason: `field \"anchor\"`},
		{name: "text from one ask into the next inside a blockquote", quote: "one? Ship", replaceWith: "x",
			spec: ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n\n" + "> :::ask{#a2 urgency=\"med\" multiple=\"false\" state=\"open\"}\n> Ship it?\n> :::\n", code: "INVALID_OP", reason: `field \"anchor\"`},
		{name: "text from one ask into the next inside a list item", quote: "one? Lead. Ship", replaceWith: "x",
			spec: ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n\n" + "- Lead.\n\n  :::ask{#a2 urgency=\"med\" multiple=\"false\" state=\"open\"}\n  Ship it?\n  :::\n", code: "INVALID_OP", reason: `field \"anchor\"`},
		{name: "text from one callout into the next inside a blockquote", quote: "one? Ship", replaceWith: "x",
			spec: ":::callout{#c1}\nWhich one?\n:::\n\n> :::callout{#c2}\n> Ship it?\n> :::\n", code: "INVALID_OP", reason: `field \"anchor\"`},
		{name: "text from one ask into an ask that is a callout's only content", quote: "one? Ship", replaceWith: "x",
			spec: ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n\n" + ":::callout{#c2}\n:::ask{#a2 urgency=\"med\" multiple=\"false\" state=\"open\"}\nShip it?\n:::\n:::\n", code: "INVALID_OP", reason: `field \"anchor\"`},
		{name: "text from one ask into a callout nested in a list item", quote: "one? Lead. Ship", replaceWith: "x",
			spec: ":::ask{#a1 urgency=\"med\" multiple=\"false\" state=\"open\"}\nWhich one?\n:::\n\n- Lead.\n\n  :::callout{#c2}\n  Ship it?\n  :::\n",
			code: "INVALID_OP", reason: `field \"anchor\"`},
		{name: "a code block over a table cell's whole text", spec: "| head |\n| :--- |\n| a target c |\n", quote: "a target c",
			replaceWith: "```\ncode\n```\n", code: "INVALID_OP", reason: `field \"replace_with\"`},
	} {
		t.Run(test.name, func(t *testing.T) {
			documentService, handler, _ := browserDocumentService(t)
			issue := createInteractionIssue(t, handler, "TEST", "A refused accept", test.spec)
			if test.browser != "" {
				writeBrowserDocument(t, documentService, issue.PrimaryArtifactID, test.browser)
			}
			before, err := documentService.Text(context.Background(), issue.PrimaryArtifactID)
			if err != nil {
				t.Fatal(err)
			}
			created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
				"body": "suggested", "anchor": map[string]any{"artifact": "spec", "quote": test.quote},
				"suggestion": map[string]string{"replace_with": test.replaceWith}, "actor": sessionActor(),
			})
			if created.Code != http.StatusCreated {
				t.Fatalf("create the suggestion: status=%d body=%s", created.Code, created.Body.String())
			}
			comment := decodeBody[model.Comment](t, created)

			accepted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")

			if accepted.Code != http.StatusBadRequest || !strings.Contains(accepted.Body.String(), `"code":"`+test.code+`"`) ||
				!strings.Contains(accepted.Body.String(), test.reason) {
				t.Fatalf("accept: status=%d body=%s, want 400 %s naming %s", accepted.Code, accepted.Body.String(), test.code, test.reason)
			}
			if after, err := documentService.Text(context.Background(), issue.PrimaryArtifactID); err != nil || after != before {
				t.Fatalf("document after the refused accept = %q (%v), want it unchanged: %q", after, err, before)
			}
			if _, err := documentService.VerifyMark(context.Background(), issue.PrimaryArtifactID, docs.MarkSuggestion, comment.Anchor.MarkID); err != nil {
				t.Fatalf("suggestion mark after the refused accept: %v, want it still in place", err)
			}
			stored := decodeBody[struct {
				Comment model.Comment `json:"comment"`
			}](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/comments/"+comment.ID, nil, "alice")).Comment
			if stored.Resolved || stored.Suggestion == nil || stored.Suggestion.Accepted != nil {
				t.Fatalf("suggestion after the refused accept = %#v, want it open and unactioned", stored)
			}
			if !test.sameThroughEdits {
				return
			}
			edited := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "replace", "find": test.quote, "with": test.replaceWith}},
			}, "alice")
			if edited.Code != http.StatusBadRequest || !strings.Contains(edited.Body.String(), `"code":"`+test.code+`"`) ||
				!strings.Contains(edited.Body.String(), test.reason) {
				t.Fatalf("the same text through the edit route: status=%d body=%s, want 400 %s naming %s",
					edited.Code, edited.Body.String(), test.code, test.reason)
			}
			if after, err := documentService.Text(context.Background(), issue.PrimaryArtifactID); err != nil || after != before {
				t.Fatalf("document after the refused edit = %q (%v), want it unchanged", after, err)
			}
		})
	}
}

func TestMarkAnchorMissingAfterWaitIs409(t *testing.T) {
	t.Parallel()
	var documentService *docs.Service
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{Store: database, Settle: time.Hour, MarkWait: 50 * time.Millisecond})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), documentService) })
		return documentService
	})
	issue := createInteractionIssue(t, handler, "TEST", "Missing browser mark", "The quick brown fox")

	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body":   "why",
		"anchor": map[string]any{"artifact": "spec", "mark_id": "ghost"},
	}, "alice")
	if created.Code != http.StatusConflict || !strings.Contains(created.Body.String(), `"code":"ANCHOR_MISSING"`) {
		t.Fatalf("record missing browser mark: status=%d body=%s", created.Code, created.Body.String())
	}
	var comments int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from comments where issue_key = $1`, issue.Key).Scan(&comments); err != nil {
		t.Fatalf("count comments: %v", err)
	}
	if comments != 0 {
		t.Fatalf("missing browser mark recorded %d comments", comments)
	}
}

func TestAnchorInputRequiresQuoteXorMarkID(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		anchor map[string]any
		code   string
	}{
		{name: "artifact only", anchor: map[string]any{"artifact": "spec"}, code: "INVALID_ANCHOR"},
		{name: "quote and mark id", anchor: map[string]any{"artifact": "spec", "quote": "brown", "mark_id": "m-1"}, code: "INVALID_ANCHOR"},
		{name: "empty quote", anchor: map[string]any{"artifact": "spec", "quote": ""}, code: "INVALID_ANCHOR"},
		{name: "legacy range", anchor: map[string]any{"artifact": "spec", "from": 0, "to": 3}, code: "INVALID_ANCHOR"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			handler := newTestHandler(t)
			issue := createInteractionIssue(t, handler, "TEST", "Invalid anchor", "The quick brown fox")
			created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
				"question": "Why?",
				"anchor":   test.anchor,
			}, "alice")
			if created.Code != http.StatusBadRequest || !strings.Contains(created.Body.String(), `"code":"`+test.code+`"`) {
				t.Fatalf("invalid anchor: status=%d body=%s", created.Code, created.Body.String())
			}
			asks := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key+"/asks", nil, "alice")
			if asks.Code != http.StatusOK || strings.TrimSpace(asks.Body.String()) != "[]" {
				t.Fatalf("asks after a refused anchor: status=%d body=%s, want none", asks.Code, asks.Body.String())
			}
		})
	}
}

func TestAnchorQuoteNotFoundIs404(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Missing quote", "The quick brown fox")
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Why purple?",
		"anchor":   map[string]any{"artifact": "spec", "quote": "purple"},
	}, "alice")
	if created.Code != http.StatusNotFound || !strings.Contains(created.Body.String(), `"code":"TARGET_NOT_FOUND"`) {
		t.Fatalf("create missing quote anchor: status=%d body=%s", created.Code, created.Body.String())
	}
}

func TestAnUploadMovingAnOpenAsksQuoteIntoACodeBlockIs400(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Ask into code", "Intro.\n\nrun the tests\n")
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which tests?",
		"anchor":   map[string]any{"artifact": "spec", "quote": "run the tests"},
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the anchored ask: status=%d body=%s", created.Code, created.Body.String())
	}
	artifact := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID, nil, "alice")
	if artifact.Code != http.StatusOK {
		t.Fatalf("read the spec: status=%d body=%s", artifact.Code, artifact.Body.String())
	}
	name := decodeBody[struct {
		Name string `json:"name"`
	}](t, artifact).Name
	before := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil, "alice").Body.String()

	upload := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/artifacts", map[string]any{
		"name": name, "content": "Intro.\n\n```\nrun the tests\n```\n", "summary": "Fence the command",
		"precondition": uploadBase(t, handler, issue.PrimaryArtifactID),
	}, "alice")
	if upload.Code != http.StatusBadRequest || !strings.Contains(upload.Body.String(), `"code":"INVALID_MARKDOWN"`) ||
		!strings.Contains(upload.Body.String(), `the open ask anchored on \"run the tests\"`) {
		t.Fatalf("upload moving the ask's quote into a code block: status=%d body=%s, want 400 INVALID_MARKDOWN naming the ask", upload.Code, upload.Body.String())
	}
	if after := dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil, "alice").Body.String(); after != before {
		t.Fatalf("the spec after the refused upload = %s, want %s", after, before)
	}
}

func TestReplyMayNotCarryAnAnchor(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Anchored reply", "The quick brown fox")
	root := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{"body": "root"}, "alice")
	if root.Code != http.StatusCreated {
		t.Fatalf("create root comment: status=%d body=%s", root.Code, root.Body.String())
	}
	comment := decodeBody[struct {
		ID string `json:"id"`
	}](t, root)
	ask := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{"question": "Why?"}, "alice")
	if ask.Code != http.StatusCreated {
		t.Fatalf("create ask: status=%d body=%s", ask.Code, ask.Body.String())
	}
	askID := decodeBody[struct {
		ID string `json:"id"`
	}](t, ask).ID

	for _, body := range []map[string]any{
		{"body": "reply", "reply_to": comment.ID, "anchor": map[string]any{"artifact": "spec", "quote": "quick"}},
		{"body": "answer", "ask_id": askID, "anchor": map[string]any{"artifact": "spec", "quote": "quick"}},
	} {
		created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", body, "alice")
		if created.Code != http.StatusBadRequest || !strings.Contains(created.Body.String(), `"code":"INVALID_COMMENT"`) {
			t.Fatalf("anchored reply: status=%d body=%s", created.Code, created.Body.String())
		}
	}
}
