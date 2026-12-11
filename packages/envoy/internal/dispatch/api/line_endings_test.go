package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// Text a caller writes reaches the document with line feeds alone: a CR LF and a lone carriage
// return are each written as a line feed wherever text enters a document - a spec seeding it, an
// upload making a new document or a new version, an edit's insert (a block, or rows into a table),
// replace (in text and in code) and retype (its attributes), an accepted suggestion, a block ask's
// edited text, and an answer written into its ask block. Each stores the document the same text
// written with line feeds stores, so the browser editor, which reads both line endings as a line
// feed, reads it the same way.
func TestWrittenTextReachesTheDocumentWithLineFeeds(t *testing.T) {
	t.Parallel()
	handler, _ := blockAskHandler(t)
	projects := 0
	issue := func(t *testing.T, spec string) (key, artifactID string) {
		t.Helper()
		projects++
		created := createInteractionIssue(t, handler, fmt.Sprintf("LE%c%c", 'A'+projects/26, 'A'+projects%26), "line endings", spec)
		return created.Key, created.PrimaryArtifactID
	}
	ok := func(t *testing.T, response *httptest.ResponseRecorder, what string) {
		t.Helper()
		if response.Code != http.StatusOK && response.Code != http.StatusCreated {
			t.Fatalf("%s: status=%d body=%s", what, response.Code, response.Body.String())
		}
	}
	const document = "# Title\n\nIntro.\n\nOne\ntwo.\n\n```\na\nb\n```\n"
	entries := []struct {
		name  string
		write func(t *testing.T, eol func(string) string) string
	}{
		{"a spec seeding the document", func(t *testing.T, eol func(string) string) string {
			_, artifactID := issue(t, eol(document))
			return documentMarkdown(t, handler, artifactID)
		}},
		{"an upload making a new document, then a new version", func(t *testing.T, eol func(string) string) string {
			key, _ := issue(t, "Intro.\n")
			var uploaded struct {
				Artifact model.Artifact `json:"artifact"`
			}
			for _, content := range []string{"First.\n", document} {
				response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", map[string]any{
					"name": "notes.md", "content": eol(content),
					"precondition": uploadBaseNamed(t, handler, "/api/v1/issues/"+key+"/artifacts", "notes.md"),
				}, "alice")
				ok(t, response, "upload")
				uploaded = decodeBody[struct {
					Artifact model.Artifact `json:"artifact"`
				}](t, response)
			}
			return documentMarkdown(t, handler, uploaded.Artifact.ID)
		}},
		{"an insert", func(t *testing.T, eol func(string) string) string {
			_, artifactID := issue(t, "Intro.\n")
			ok(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "insert", "after": "end", "markdown": eol(document)}},
			}, "alice"), "insert")
			return documentMarkdown(t, handler, artifactID)
		}},
		{"a replace in text", func(t *testing.T, eol func(string) string) string {
			_, artifactID := issue(t, "Intro.\n\nBody.\n")
			ok(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "replace", "find": "Body.", "with": eol("One\ntwo.")}},
			}, "alice"), "replace")
			return documentMarkdown(t, handler, artifactID)
		}},
		{"a replace in code", func(t *testing.T, eol func(string) string) string {
			_, artifactID := issue(t, "Intro.\n\n```\nfoo\n```\n")
			ok(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "replace", "find": "foo", "with": eol("a\nb")}},
			}, "alice"), "replace in code")
			return documentMarkdown(t, handler, artifactID)
		}},
		{"an accepted suggestion", func(t *testing.T, eol func(string) string) string {
			key, artifactID := issue(t, "Intro.\n\nBody.\n")
			created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{
				"body": "suggest", "anchor": map[string]any{"artifact": "spec", "quote": "Body."},
				"suggestion": map[string]string{"replace_with": eol("One\ntwo.")}, "actor": sessionActor(),
			})
			ok(t, created, "create suggestion")
			comment := decodeBody[model.Comment](t, created)
			ok(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice"), "accept")
			return documentMarkdown(t, handler, artifactID)
		}},
		{"an insert of rows into a table", func(t *testing.T, eol func(string) string) string {
			_, artifactID := issue(t, "| h |\n| :- |\n| old |\n")
			ok(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "insert", "after": "old", "markdown": eol("| a |\n| b |\n")}},
			}, "alice"), "insert rows")
			return documentMarkdown(t, handler, artifactID)
		}},
		{"a retype's attributes", func(t *testing.T, eol func(string) string) string {
			_, artifactID := issue(t, "Question here\n")
			blocks := decodeBody[[]model.ArtifactBlock](t, dispatchRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+artifactID+"/blocks", nil, "alice"))
			ok(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
				"ops": []map[string]any{{"op": "retype", "block": blocks[0].ID, "type": "callout", "attributes": map[string]any{"kind": "note", "title": eol("One\ntwo")}}},
			}, "alice"), "retype")
			return strings.ReplaceAll(documentMarkdown(t, handler, artifactID), blocks[0].ID, "block")
		}},
		{"an answer written into its ask block", func(t *testing.T, eol func(string) string) string {
			key, artifactID := issue(t, "Context\n")
			blockID := "decision-" + strings.ToLower(key)
			ok(t, sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
				"actor": sessionActor(),
				"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": strings.Replace(transportAsk, "#decision", "#"+blockID, 1)}},
			}), "write ask block")
			awaitIndexedAskBlock(t, handler, artifactID, blockID, "Which transport?")
			ok(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+blockAskID(t, handler, key, blockID)+"/answer", map[string]any{
				"selected": []string{"REST"}, "text": eol("REST\nfirst."), "expected_edited_at": nil,
			}, "alice"), "answer")
			markdown := strings.ReplaceAll(documentMarkdown(t, handler, artifactID), blockID, "decision")
			return answeredAt.ReplaceAllString(markdown, `answered_at="…"`)
		}},
		{"a block ask's edited text", func(t *testing.T, eol func(string) string) string {
			key, artifactID := issue(t, "Context\n")
			// Each issue's ask block has its own id, since the inbox lists them all.
			blockID := "decision-" + strings.ToLower(key)
			ok(t, sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/edits", map[string]any{
				"actor": sessionActor(),
				"ops":   []map[string]string{{"op": "insert", "after": "end", "markdown": strings.Replace(transportAsk, "#decision", "#"+blockID, 1)}},
			}), "write ask block")
			awaitIndexedAskBlock(t, handler, artifactID, blockID, "Which transport?")
			ok(t, sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+blockAskID(t, handler, key, blockID), map[string]any{
				"question": eol("Which transport\nships first?\n\nPick one."),
				"options":  []map[string]string{{"label": "REST", "description": eol("Ship\nnow")}, {"label": "gRPC"}},
				"actor":    sessionActor(),
			}), "edit ask")
			return strings.ReplaceAll(documentMarkdown(t, handler, artifactID), blockID, "decision")
		}},
	}
	for _, entry := range entries {
		t.Run(entry.name, func(t *testing.T) {
			lineFeeds := entry.write(t, func(text string) string { return text })
			for _, ending := range []struct{ name, eol string }{{"CR LF", "\r\n"}, {"a lone carriage return", "\r"}} {
				stored := entry.write(t, func(text string) string { return strings.ReplaceAll(text, "\n", ending.eol) })
				if stored != lineFeeds {
					t.Fatalf("with %s the document stores %q, want %q, what the same text with line feeds stores", ending.name, stored, lineFeeds)
				}
			}
			if strings.Contains(lineFeeds, "\r") {
				t.Fatalf("the document stores a carriage return: %q", lineFeeds)
			}
		})
	}
}

// answeredAt is an answered ask block's timestamp attribute, which differs between writes.
var answeredAt = regexp.MustCompile(`answered_at="[^"]*"`)

// A message's body and a comment's body are stored with line feeds alone too, though neither is a
// document: a person or an agent writing through a Windows client sends CRLF, and a lone carriage
// return reaches the store the same way. Each body is markdown a reader is shown, and the display
// read is held to the line endings a stored text carries
// (pmdoc's TestReadForDisplayEndsAnUnknownBlocksLinesAtEveryLineEnding), so every write
// normalises what it stores (pmdoc.LineFeeds in validateCreateMessage, createCommentFor,
// editComment and editMessage) and every reader of one body is shown one text.
func TestAMessageAndACommentBodyAreStoredWithLineFeeds(t *testing.T) {
	t.Parallel()
	handler, _ := blockAskHandler(t)
	projects := 0
	issueKey := func(t *testing.T) string {
		t.Helper()
		projects++
		created := createInteractionIssue(t, handler, fmt.Sprintf("MB%c%c", 'A'+projects/26, 'A'+projects%26), "line endings of a body", "Intro.\n")
		return created.Key
	}
	// An unknown directive's fence lines, the shape whose reading the line endings decide.
	const body = "Lead **bold**\n\n:::a\nbody words\n:::\n\nAfter"
	for _, entry := range []struct {
		name  string
		write func(t *testing.T, sent string) string
	}{
		{"a message's body", func(t *testing.T, sent string) string {
			key := issueKey(t)
			posted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/messages", map[string]any{"body": sent}, "alice")
			if posted.Code != http.StatusCreated {
				t.Fatalf("create message: status=%d body=%s", posted.Code, posted.Body.String())
			}
			rows := issueMessageRows(t, handler, key)
			if len(rows) != 1 {
				t.Fatalf("the issue lists %d messages, want the one sent", len(rows))
			}
			return rows[0].Message.Body
		}},
		{"a comment's body", func(t *testing.T, sent string) string {
			key := issueKey(t)
			written := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": sent}, "alice")
			if written.Code != http.StatusCreated {
				t.Fatalf("create comment: status=%d body=%s", written.Code, written.Body.String())
			}
			listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/comments", nil, "alice")
			if listed.Code != http.StatusOK {
				t.Fatalf("list comments: status=%d body=%s", listed.Code, listed.Body.String())
			}
			comments := decodeBody[[]model.Comment](t, listed)
			if len(comments) != 1 {
				t.Fatalf("the issue lists %d comments, want the one written", len(comments))
			}
			return comments[0].Body
		}},
		{"an edited comment's body", func(t *testing.T, sent string) string {
			key := issueKey(t)
			written := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Before the edit.\n"}, "alice")
			if written.Code != http.StatusCreated {
				t.Fatalf("create comment: status=%d body=%s", written.Code, written.Body.String())
			}
			created := decodeBody[model.Comment](t, written)
			edited := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+created.ID, map[string]any{"body": sent}, "alice")
			if edited.Code != http.StatusOK {
				t.Fatalf("edit comment: status=%d body=%s", edited.Code, edited.Body.String())
			}
			listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/comments", nil, "alice")
			if listed.Code != http.StatusOK {
				t.Fatalf("list comments: status=%d body=%s", listed.Code, listed.Body.String())
			}
			comments := decodeBody[[]model.Comment](t, listed)
			if len(comments) != 1 {
				t.Fatalf("the issue lists %d comments, want the one written", len(comments))
			}
			return comments[0].Body
		}},
		{"an edited message's body", func(t *testing.T, sent string) string {
			key := issueKey(t)
			posted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/messages", map[string]any{"body": "Before the edit.\n"}, "alice")
			if posted.Code != http.StatusCreated {
				t.Fatalf("create message: status=%d body=%s", posted.Code, posted.Body.String())
			}
			created := decodeBody[model.Message](t, posted)
			edited := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/messages/"+created.ID, map[string]any{"body": sent}, "alice")
			if edited.Code != http.StatusOK {
				t.Fatalf("edit message: status=%d body=%s", edited.Code, edited.Body.String())
			}
			rows := issueMessageRows(t, handler, key)
			if len(rows) != 1 {
				t.Fatalf("the issue lists %d messages, want the one sent", len(rows))
			}
			return rows[0].Message.Body
		}},
	} {
		t.Run(entry.name, func(t *testing.T) {
			lineFeeds := entry.write(t, body)
			if lineFeeds != body {
				t.Fatalf("the store holds %q, want the text as it was sent, %q", lineFeeds, body)
			}
			for _, ending := range []struct{ name, eol string }{{"CR LF", "\r\n"}, {"a lone carriage return", "\r"}} {
				stored := entry.write(t, strings.ReplaceAll(body, "\n", ending.eol))
				if stored != lineFeeds {
					t.Fatalf("with %s the store holds %q, want %q, what the same text with line feeds stores", ending.name, stored, lineFeeds)
				}
			}
		})
	}
}

// On a build that creates math, a comment's body keeps every byte of the body of its display
// formula, a CR LF and a lone carriage return among them, and is stored with each other line
// ending a line feed: the body a later read lists, and the display read of it a reader is shown,
// give the formula the source it was sent with.
func TestACommentBodyKeepsEachCarriageReturnOfItsDisplayFormula(t *testing.T) {
	// Not parallel: CreateStagedForTest changes pmdoc's process-wide creation policy.
	handler, _ := blockAskHandler(t)
	defer pmdoc.CreateStagedForTest()()
	key := createInteractionIssue(t, handler, "CRLF", "line endings of a formula", "Intro.\n").Key
	const sent = "Lead.\r\n\r\n$$\r\na\r\nb\rc\n$$\r\n\r\nAfter.\r\n"
	written := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": sent}, "alice")
	if written.Code != http.StatusCreated {
		t.Fatalf("create comment: status=%d body=%s", written.Code, written.Body.String())
	}
	listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/comments", nil, "alice")
	if listed.Code != http.StatusOK {
		t.Fatalf("list comments: status=%d body=%s", listed.Code, listed.Body.String())
	}
	comments := decodeBody[[]model.Comment](t, listed)
	if len(comments) != 1 {
		t.Fatalf("the issue lists %d comments, want the one written", len(comments))
	}
	const stored = "Lead.\n\n$$\na\r\nb\rc\n$$\n\nAfter.\n"
	if body := comments[0].Body; body != stored {
		t.Fatalf("the store holds %q, want %q", body, stored)
	}
	var sources []string
	pmdoc.Walk(pmdoc.ReadForDisplay(comments[0].Body, pmdoc.DisplayBody), func(node *pmdoc.Node) bool {
		if node.Type == "math_block" {
			sources = append(sources, pmdoc.MathSource(node))
		}
		return true
	})
	if want := []string{"a\r\nb\rc"}; !slices.Equal(sources, want) {
		t.Errorf("the stored body %q draws the display sources %q, want %q", comments[0].Body, sources, want)
	}
}

// On a build that creates math, each other write of a body a reader is shown keeps every byte of
// the body of its display formula, as a comment's creation does: an edited comment's body, a
// message's body, an edited message's body and an ask's answer are each stored with the formula's
// CR LF and lone carriage return as they were sent and each other line ending a line feed, and the
// display read of what is stored gives the formula the source it was sent with.
func TestEachBodyWriteKeepsEachCarriageReturnOfItsDisplayFormula(t *testing.T) {
	// Not parallel: CreateStagedForTest changes pmdoc's process-wide creation policy.
	handler, _ := blockAskHandler(t)
	defer pmdoc.CreateStagedForTest()()
	const sent = "Lead.\r\n\r\n$$\r\na\r\nb\rc\n$$\r\n\r\nAfter.\r\n"
	const stored = "Lead.\n\n$$\na\r\nb\rc\n$$\n\nAfter.\n"
	projects := 0
	issueKey := func(t *testing.T) string {
		t.Helper()
		projects++
		return createInteractionIssue(t, handler, fmt.Sprintf("FBA%c", 'A'+projects), "line endings of a formula", "Intro.\n").Key
	}
	listedComment := func(t *testing.T, key string) string {
		t.Helper()
		listed := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+key+"/comments", nil, "alice")
		if listed.Code != http.StatusOK {
			t.Fatalf("list comments: status=%d body=%s", listed.Code, listed.Body.String())
		}
		comments := decodeBody[[]model.Comment](t, listed)
		if len(comments) != 1 {
			t.Fatalf("the issue lists %d comments, want the one written", len(comments))
		}
		return comments[0].Body
	}
	listedMessage := func(t *testing.T, key string) string {
		t.Helper()
		rows := issueMessageRows(t, handler, key)
		if len(rows) != 1 {
			t.Fatalf("the issue lists %d messages, want the one sent", len(rows))
		}
		return rows[0].Message.Body
	}
	for _, entry := range []struct {
		name  string
		write func(t *testing.T) string
	}{
		{"an edited comment body", func(t *testing.T) string {
			key := issueKey(t)
			written := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/comments", map[string]any{"body": "Before the edit.\n"}, "alice")
			if written.Code != http.StatusCreated {
				t.Fatalf("create comment: status=%d body=%s", written.Code, written.Body.String())
			}
			created := decodeBody[model.Comment](t, written)
			edited := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/comments/"+created.ID, map[string]any{"body": sent}, "alice")
			if edited.Code != http.StatusOK {
				t.Fatalf("edit comment: status=%d body=%s", edited.Code, edited.Body.String())
			}
			return listedComment(t, key)
		}},
		{"a message body", func(t *testing.T) string {
			key := issueKey(t)
			posted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/messages", map[string]any{"body": sent}, "alice")
			if posted.Code != http.StatusCreated {
				t.Fatalf("create message: status=%d body=%s", posted.Code, posted.Body.String())
			}
			return listedMessage(t, key)
		}},
		{"an edited message body", func(t *testing.T) string {
			key := issueKey(t)
			posted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/messages", map[string]any{"body": "Before the edit.\n"}, "alice")
			if posted.Code != http.StatusCreated {
				t.Fatalf("create message: status=%d body=%s", posted.Code, posted.Body.String())
			}
			created := decodeBody[model.Message](t, posted)
			edited := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/messages/"+created.ID, map[string]any{"body": sent}, "alice")
			if edited.Code != http.StatusOK {
				t.Fatalf("edit message: status=%d body=%s", edited.Code, edited.Body.String())
			}
			return listedMessage(t, key)
		}},
		{"an ask answer", func(t *testing.T) string {
			ask := createChangeableAsk(t, handler, issueKey(t))
			answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer", map[string]any{
				"selected": []string{"Ship"}, "text": sent, "expected_answer_at": nil,
			}, "alice")
			if answered.Code != http.StatusOK {
				t.Fatalf("answer the ask: status=%d body=%s", answered.Code, answered.Body.String())
			}
			read := decodeBody[model.Ask](t, answered)
			if read.Answer == nil || read.Answer.Text == nil {
				t.Fatalf("the answered ask holds no answer text: %+v", read.Answer)
			}
			return *read.Answer.Text
		}},
	} {
		t.Run(entry.name, func(t *testing.T) {
			body := entry.write(t)
			if body != stored {
				t.Fatalf("the store holds %q, want %q", body, stored)
			}
			var sources []string
			pmdoc.Walk(pmdoc.ReadForDisplay(body, pmdoc.DisplayBody), func(node *pmdoc.Node) bool {
				if node.Type == "math_block" {
					sources = append(sources, pmdoc.MathSource(node))
				}
				return true
			})
			if want := []string{"a\r\nb\rc"}; !slices.Equal(sources, want) {
				t.Errorf("the stored body %q draws the display sources %q, want %q", body, sources, want)
			}
		})
	}
}
