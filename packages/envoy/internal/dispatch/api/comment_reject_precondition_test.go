package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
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
// them before it rejects.
type suggestionToReject struct {
	documentService *docs.Service
	handler         http.Handler
	database        *store.Store
	artifactID      string
	comment         model.Comment
	spanned         string
	token           string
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
	blocks := listedBlocks(t, handler, issue.PrimaryArtifactID)
	other := ""
	for _, block := range blocks {
		switch {
		case block.ID == fixture.spanned:
			fixture.token = block.Token
		case block.Type == "paragraph":
			other = block.ID
		}
	}
	if fixture.token == "" || other == "" {
		t.Fatalf("the spec's blocks = %#v, want the suggestion's paragraph %s with its token, and another paragraph", blocks, fixture.spanned)
	}
	return fixture
}

// heldToRead is the precondition that holds a reject to the suggestion's paragraph at the token
// the reader's view read.
func (f suggestionToReject) heldToRead() model.EditPrecondition {
	return model.EditPrecondition{Blocks: []model.EditBlockPrecondition{{ID: f.spanned, Token: f.token}}}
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

// rejectHeld sends the held reject of comment id, POST /api/v2/comments/{id}/rejections, with
// body as its body.
func rejectHeld(t *testing.T, handler http.Handler, id string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return dispatchRequest(t, handler, http.MethodPost, "/api/v2/comments/"+id+"/rejections", body, "alice")
}

// heldRejectionBody is the held reject's body holding it to precondition.
func heldRejectionBody(precondition model.EditPrecondition) map[string]any {
	return map[string]any{"precondition": precondition}
}

// A held reject, POST /api/v2/comments/{id}/rejections, holds the reject to the token of the
// paragraph its suggestion stands in, as the reader's view read it. Another writer's change inside
// that paragraph after the read refuses it 409 PRECONDITION_FAILED with the edit route's body - the
// mismatch and the token the paragraph carries now - and writes nothing: the suggestion stays
// pending, its words stay in the document, and no version is written. A change in the other
// paragraph leaves the precondition met, and the reject applies and writes the document's next
// version in its own request (the service settles nothing on its own here: its settle delay is an
// hour).
//
// Controls: commentActionAs passing nil to RejectSuggestion, so the precondition never reaches the
// write, fails the "inside" row at its 409 expectation, the reject answering 200; commentActionAs
// with its settleVersionInRequest call dropped fails the "other" row at "want the version the
// reject wrote in its own request".
func TestAHeldRejectIsRefusedOnAChangeInsideTheBlockItsSuggestionStandsIn(t *testing.T) {
	t.Parallel()
	t.Run("inside: a change in the spanned block refuses it and writes nothing", func(t *testing.T) {
		t.Parallel()
		f := newSuggestionToReject(t)
		f.edit(t, "fox", "dog")
		before := latestVersion(t, f.database, f.artifactID).Number

		response := rejectHeld(t, f.handler, f.comment.ID, heldRejectionBody(f.heldToRead()))

		if response.Code != http.StatusConflict {
			t.Fatalf("the held reject after a change in its paragraph: status=%d body=%s, want 409 PRECONDITION_FAILED", response.Code, response.Body.String())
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

		response := rejectHeld(t, f.handler, f.comment.ID, heldRejectionBody(f.heldToRead()))

		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"accepted":false`) {
			t.Fatalf("the held reject after a change in the other paragraph: status=%d body=%s, want 200 with the suggestion rejected", response.Code, response.Body.String())
		}
		if text := f.text(t); strings.Contains(text, rejectedWords) {
			t.Fatalf("the spec after the reject = %q, want the suggestion's words taken out", text)
		}
		if after := latestVersion(t, f.database, f.artifactID).Number; after != before+1 {
			t.Fatalf("the latest version after the reject = %d, want the version the reject wrote in its own request, %d", after, before+1)
		}
	})
}

// The held reject's answer and the accept's answer say what each did to the document's tokens:
// the paragraph the suggestion stands in at the token it carried before the write, the one the
// reader read, and at the token it carries after, as the blocks read answers it then; and the
// document's token before and after.
//
// Control: commentActionAs answering without the write's tokens (`Tokens` left nil in
// `heldRejection` and `acceptedComment`) fails at "want the paragraph's tokens before and after".
func TestAHeldRejectAndAnAcceptAnswerTheTokensTheirWriteChanged(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name   string
		decide func(t *testing.T, f suggestionToReject) *httptest.ResponseRecorder
	}{
		{
			name: "POST /api/v2/comments/{id}/rejections",
			decide: func(t *testing.T, f suggestionToReject) *httptest.ResponseRecorder {
				return rejectHeld(t, f.handler, f.comment.ID, heldRejectionBody(f.heldToRead()))
			},
		},
		{
			name: "POST /api/v1/comments/{id}/accept",
			decide: func(t *testing.T, f suggestionToReject) *httptest.ResponseRecorder {
				return dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/comments/"+f.comment.ID+"/accept", map[string]any{}, "alice")
			},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			f := newSuggestionToReject(t)

			response := test.decide(t, f)

			if response.Code != http.StatusOK {
				t.Fatalf("the decision: status=%d body=%s, want 200", response.Code, response.Body.String())
			}
			answer := decodeBody[struct {
				Tokens *model.WriteTokens `json:"tokens"`
			}](t, response)
			after := ""
			for _, block := range listedBlocks(t, f.handler, f.artifactID) {
				if block.ID == f.spanned {
					after = block.Token
				}
			}
			want := model.BlockTokenChange{ID: f.spanned, Before: f.token, After: after}
			if answer.Tokens == nil || !slices.Contains(answer.Tokens.Blocks, want) ||
				answer.Tokens.Document.Before == "" || answer.Tokens.Document.Before == answer.Tokens.Document.After {
				t.Fatalf("the answer's tokens = %#v, want the paragraph's tokens before and after, %#v, and the document's", answer.Tokens, want)
			}
		})
	}
}

// The reject routes that take no precondition are unchanged: a body carrying one to POST
// /api/v1/comments/{id}/reject or to PUT /api/v2/comments/{id}/state {state: rejected} is decoded
// without it, as every member those routes do not declare is, so a reject held to a token the
// document no longer carries still applies, and writes no version, leaving that to the settlement,
// as the reject always has.
//
// Control: either route taking the member - its body type declaring precondition and commentAction
// or putCommentStateV2 passing it to commentActionAs - refuses the reject 409 PRECONDITION_FAILED,
// and its row fails at its 200 expectation.
func TestTheRejectRoutesWithoutAPreconditionIgnoreOneSent(t *testing.T) {
	t.Parallel()
	for _, route := range []struct {
		name   string
		method string
		path   func(id string) string
		body   map[string]any
	}{
		{"POST /api/v1/comments/{id}/reject", http.MethodPost, func(id string) string { return "/api/v1/comments/" + id + "/reject" }, map[string]any{}},
		{"PUT /api/v2/comments/{id}/state", http.MethodPut, func(id string) string { return "/api/v2/comments/" + id + "/state" }, map[string]any{"state": "rejected"}},
	} {
		t.Run(route.name, func(t *testing.T) {
			t.Parallel()
			f := newSuggestionToReject(t)
			f.edit(t, "fox", "dog")
			before := latestVersion(t, f.database, f.artifactID).Number
			route.body["precondition"] = f.heldToRead()

			response := dispatchRequest(t, f.handler, route.method, route.path(f.comment.ID), route.body, "alice")

			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"accepted":false`) {
				t.Fatalf("the reject carrying a stale precondition: status=%d body=%s, want 200 with the suggestion rejected, the member ignored", response.Code, response.Body.String())
			}
			if text := f.text(t); strings.Contains(text, rejectedWords) {
				t.Fatalf("the spec after the reject = %q, want the suggestion's words taken out", text)
			}
			if after := latestVersion(t, f.database, f.artifactID).Number; after != before {
				t.Fatalf("the latest version after the reject = %d, want no version written in the reject's request (%d)", after, before)
			}
		})
	}
}

// joinedRuns is a spec whose insert suggestion's two runs, "QQ" and "ZZ", meet across the end of
// one paragraph and the start of the next: one span of the mark, across both paragraphs.
const joinedRuns = "Intro paragraph.\n\nHelloQQ\n\nZZ world."

// splitRuns is a spec whose insert suggestion's two runs sit in two paragraphs with unmarked text
// after the first: two spans of the mark, one in each paragraph.
const splitRuns = "Intro paragraph.\n\nHelloQQ more\n\nZZ world."

// joinSuggestion is an insert suggestion whose two marked runs, "QQ" and "ZZ", sit in two
// document-level paragraphs of spec, the shape of a suggestion that split a block: its reject
// takes both runs out. spanned is those two paragraphs, each at the token it carried once the
// suggestion was made.
type joinSuggestion struct {
	documentService *docs.Service
	handler         http.Handler
	database        *store.Store
	artifactID      string
	comment         model.Comment
	spanned         []model.EditBlockPrecondition
}

func newJoinSuggestion(t *testing.T, spec string) joinSuggestion {
	t.Helper()
	documentService, handler, database := browserDocumentService(t)
	issue := createInteractionIssue(t, handler, "TEST", "A reject across blocks", spec)
	for _, run := range []string{"QQ", "ZZ"} {
		writeBrowserMark(t, database, documentService, issue.PrimaryArtifactID, docs.MarkSpec{
			Kind:  docs.MarkSuggestion,
			ID:    "m-join",
			Attrs: browserSuggestionAttrs("m-join", "user:alice", "insert"),
		}, run)
	}
	comment := createThreadComment(t, handler, issue.Key, map[string]any{
		"body":       "Split this paragraph.",
		"anchor":     map[string]any{"artifact": "spec", "mark_id": "m-join"},
		"suggestion": map[string]string{"replace_with": "QQ ZZ"},
	}, "alice")
	if comment.Anchor == nil {
		t.Fatalf("the suggestion's anchor = %#v, want it tied to its mark", comment.Anchor)
	}
	var paragraphs []model.EditBlockPrecondition
	for _, block := range listedBlocks(t, handler, issue.PrimaryArtifactID) {
		if block.Type == "paragraph" {
			paragraphs = append(paragraphs, model.EditBlockPrecondition{ID: block.ID, Token: block.Token})
		}
	}
	if len(paragraphs) != 3 {
		t.Fatalf("the spec's paragraphs = %#v, want the intro and the two the suggestion spans", paragraphs)
	}
	return joinSuggestion{
		documentService: documentService, handler: handler, database: database,
		artifactID: issue.PrimaryArtifactID, comment: comment, spanned: paragraphs[1:],
	}
}

// refusedAndUnwritten fails t unless the join suggestion is still pending, the spec reads want,
// and the latest version is before: what a refused reject leaves.
func (f joinSuggestion) refusedAndUnwritten(t *testing.T, want string, before int) {
	t.Helper()
	text, err := f.documentService.Text(context.Background(), f.artifactID)
	if err != nil || text != want {
		t.Fatalf("the spec after the refused reject = %q, %v; want %q, both paragraphs kept", text, err, want)
	}
	if read := readThreadComment(t, f.handler, f.comment.ID); read.Resolved || read.Suggestion == nil || read.Suggestion.Accepted != nil {
		t.Fatalf("the suggestion after the refused reject = resolved %t, suggestion %#v; want it pending", read.Resolved, read.Suggestion)
	}
	if after := latestVersion(t, f.database, f.artifactID).Number; after != before {
		t.Fatalf("the latest version after the refused reject = %d, want %d: a refused reject writes nothing", after, before)
	}
}

// A held reject of a suggestion across two paragraphs, held to both of them at the tokens the
// reader's view read. Another writer's change in the second paragraph after that read refuses it
// 409 PRECONDITION_FAILED, naming that paragraph, and it writes nothing: the document keeps both
// paragraphs with the change, the suggestion stays pending and no version is written.
//
// Control: the same reject sent with no precondition, to PUT /api/v2/comments/{id}/state
// {state: rejected} as every reject was sent before, is applied over the change it was never
// shown - it answers 200 and joins the paragraphs into "Hello earth." - so this row, sent that
// way, fails at its 409 expectation.
func TestAHeldRejectThatJoinsBlocksIsHeldToEveryBlockItSpans(t *testing.T) {
	t.Parallel()
	f := newJoinSuggestion(t, joinedRuns)
	if f.comment.Anchor.BlockID != nil {
		t.Fatalf("the suggestion's anchor names block %q, want none: its runs sit in two paragraphs", *f.comment.Anchor.BlockID)
	}
	if response := editDocument(t, f.handler, f.artifactID, map[string]any{
		"ops": []map[string]any{{"op": "replace", "find": "world", "with": "earth"}},
	}); response.Code != http.StatusOK {
		t.Fatalf("the edit of the second spanned paragraph: status=%d body=%s", response.Code, response.Body.String())
	}
	before := latestVersion(t, f.database, f.artifactID).Number

	response := rejectHeld(t, f.handler, f.comment.ID, heldRejectionBody(model.EditPrecondition{Blocks: f.spanned}))

	if response.Code != http.StatusConflict {
		t.Fatalf("the held reject after a change in a paragraph it spans: status=%d body=%s, want 409 PRECONDITION_FAILED", response.Code, response.Body.String())
	}
	refusal := decodeBody[editPreconditionError](t, response)
	if refusal.Code != "PRECONDITION_FAILED" || len(refusal.Mismatches) != 1 || refusal.Mismatches[0].BlockID != f.spanned[1].ID {
		t.Fatalf("the refusal = %#v, want PRECONDITION_FAILED naming the changed paragraph %s", refusal, f.spanned[1].ID)
	}
	f.refusedAndUnwritten(t, "Intro paragraph.\n\nHelloQQ\n\nZZ earth.\n", before)
}

// A held reject whose block guard leaves out a block the suggestion spans is refused 400
// INVALID_PRECONDITION and writes nothing, judged on the live tree the reject is computed from (a
// guard written from a list of blocks read before a paragraph split is one such): here it names
// only the first of the two paragraphs the suggestion spans, at the token that paragraph carries.
//
// Control: applySuggestion with its requireRejectCoverage call dropped takes the guard as met and
// joins the paragraphs, and the row fails at its 400 expectation, the reject answering 200.
func TestAHeldRejectWhoseGuardLeavesOutABlockItSpansIsRefused(t *testing.T) {
	t.Parallel()
	f := newJoinSuggestion(t, joinedRuns)
	before := latestVersion(t, f.database, f.artifactID).Number

	response := rejectHeld(t, f.handler, f.comment.ID, heldRejectionBody(model.EditPrecondition{Blocks: f.spanned[:1]}))

	if code, text := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_PRECONDITION" || !strings.Contains(text, f.spanned[1].ID) {
		t.Fatalf("the held reject naming one of the two paragraphs it spans: status=%d body=%s, want 400 INVALID_PRECONDITION naming %s", response.Code, response.Body.String(), f.spanned[1].ID)
	}
	f.refusedAndUnwritten(t, "Intro paragraph.\n\nHelloQQ\n\nZZ world.\n", before)
}

// An insert whose runs are split by unmarked text into two paragraphs is two spans of one mark,
// and its reject takes out both. A guard naming only the paragraph of the first span is refused
// 400 INVALID_PRECONDITION, naming the paragraph of the second, and writes nothing.
//
// Control: requireRejectCoverage judging the first span only (`spans[:1]`) takes the guard as
// covering the reject, which then takes both runs out, and the row fails at its 400 expectation.
func TestAHeldRejectIsHeldToEverySpanOfItsSuggestion(t *testing.T) {
	t.Parallel()
	f := newJoinSuggestion(t, splitRuns)
	before := latestVersion(t, f.database, f.artifactID).Number

	response := rejectHeld(t, f.handler, f.comment.ID, heldRejectionBody(model.EditPrecondition{Blocks: f.spanned[:1]}))

	if code, text := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_PRECONDITION" || !strings.Contains(text, f.spanned[1].ID) {
		t.Fatalf("the held reject naming the paragraph of its first span alone: status=%d body=%s, want 400 INVALID_PRECONDITION naming %s", response.Code, response.Body.String(), f.spanned[1].ID)
	}
	f.refusedAndUnwritten(t, splitRuns+"\n", before)
}

// gappedRuns is a spec whose insert suggestion's two runs, "QQ" and "ZZ", sit in two paragraphs
// with a block that holds no text between them, a thematic break: no text without the mark lies
// between the runs, so they are one span of the mark (pmdoc.MarkSpans), across all three blocks.
const gappedRuns = "Intro paragraph.\n\nHelloQQ\n\n***\n\nZZ world."

// A held reject of a suggestion whose one span runs across a block holding none of its text, as
// an empty paragraph between its runs does, is held to that block too: the reject rewrites every
// block its span runs across. A guard naming only the two paragraphs that hold the suggestion's
// text is refused 400 INVALID_PRECONDITION and writes nothing.
//
// Control: requireRejectCoverage skipping the blocks that hold no text takes the guard as
// covering the reject, which then takes both runs out, and the row fails at its 400 expectation.
func TestAHeldRejectIsHeldToABlockItsSpanRunsAcrossThatHoldsNoText(t *testing.T) {
	t.Parallel()
	f := newJoinSuggestion(t, gappedRuns)
	before := latestVersion(t, f.database, f.artifactID).Number

	response := rejectHeld(t, f.handler, f.comment.ID, heldRejectionBody(model.EditPrecondition{Blocks: f.spanned}))

	if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_PRECONDITION" {
		t.Fatalf("the held reject naming only the paragraphs holding its text: status=%d body=%s, want 400 INVALID_PRECONDITION", response.Code, response.Body.String())
	}
	text, err := f.documentService.Text(context.Background(), f.artifactID)
	if err != nil || !strings.Contains(text, "HelloQQ") || !strings.Contains(text, "ZZ world.") {
		t.Fatalf("the spec after the refused reject = %q, %v; want the suggestion's runs kept", text, err)
	}
	if read := readThreadComment(t, f.handler, f.comment.ID); read.Resolved || read.Suggestion == nil || read.Suggestion.Accepted != nil {
		t.Fatalf("the suggestion after the refused reject = resolved %t, suggestion %#v; want it pending", read.Resolved, read.Suggestion)
	}
	if after := latestVersion(t, f.database, f.artifactID).Number; after != before {
		t.Fatalf("the latest version after the refused reject = %d, want %d: a refused reject writes nothing", after, before)
	}
}

// A held reject with a missing or malformed precondition is refused 400 INVALID_PRECONDITION
// before it writes anything, the reject of a suggestion with no anchor among them, which writes no
// document for the write to judge the precondition on: the suggestion stays pending.
//
// Control: postCommentRejectionV2 with its ValidateEditPrecondition call skipped takes each reject
// of the suggestion with no anchor, and the rows fail at their 400 expectation, the reject
// answering 200.
func TestAHeldRejectWithAMalformedPreconditionIsRefusedBeforeItWrites(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name string
		body map[string]any
	}{
		{"no precondition", map[string]any{}},
		{"both document and blocks", heldRejectionBody(model.EditPrecondition{
			Document: "sha256:" + strings.Repeat("0", 64),
			Blocks:   []model.EditBlockPrecondition{{ID: "b-1", Token: "sha256:" + strings.Repeat("0", 64)}},
		})},
		{"a block with no token", heldRejectionBody(model.EditPrecondition{Blocks: []model.EditBlockPrecondition{{ID: "b-1"}}})},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			_, handler, _ := browserDocumentService(t)
			issue := createInteractionIssue(t, handler, "TEST", "An unanchored suggestion", "Some words.")
			comment := createThreadComment(t, handler, issue.Key, map[string]any{
				"body": "Say it another way.", "suggestion": map[string]string{"replace_with": "Other words."},
			}, "alice")

			response := rejectHeld(t, handler, comment.ID, test.body)

			if code, _ := refusalOf(t, response); response.Code != http.StatusBadRequest || code != "INVALID_PRECONDITION" {
				t.Fatalf("the held reject with %s: status=%d body=%s, want 400 INVALID_PRECONDITION", test.name, response.Code, response.Body.String())
			}
			if read := readThreadComment(t, handler, comment.ID); read.Resolved || read.Suggestion == nil || read.Suggestion.Accepted != nil {
				t.Fatalf("the suggestion after the refused reject = resolved %t, suggestion %#v; want it pending", read.Resolved, read.Suggestion)
			}
		})
	}
}
