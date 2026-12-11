package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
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

// On a build that creates math, each other write of a text a reader is shown as the tree the
// server reads it into keeps every byte of the body of its display formula, as a comment's creation
// does: an edited comment's body, a message's body, an edited message's body, an ask's answer, an
// ask's question and option description, opened and edited, a resolution's reason, a decline's
// note, an approval request's summary, a priority's description, written and edited over the
// description it read, the reason an issue is not architectural, written and edited, a question's
// words, a constraint's five fields, a lens's verdict and finding, a finding added to a lens, a
// risk's three texts and a result's reading are each stored with the formula's CR LF and lone
// carriage return as they were sent and each other line ending a line feed, trimmed where the write
// trims, and the display read of what is stored gives the formula the source it was sent with.
func TestEachBodyWriteKeepsEachCarriageReturnOfItsDisplayFormula(t *testing.T) {
	// Not parallel: CreateStagedForTest changes pmdoc's process-wide creation policy.
	handler, _ := blockAskHandler(t)
	defer pmdoc.CreateStagedForTest()()
	rig := newReasoningRig(t)
	const sent = "Lead.\r\n\r\n$$\r\na\r\nb\rc\n$$\r\n\r\nAfter.\r\n"
	const stored = "Lead.\n\n$$\na\r\nb\rc\n$$\n\nAfter.\n"
	projects := 0
	issueOn := func(t *testing.T, handler http.Handler) (key, artifactID string) {
		t.Helper()
		projects++
		created := createInteractionIssue(t, handler, fmt.Sprintf("FBA%c", 'A'+projects), "line endings of a formula", "Intro.\n")
		return created.Key, created.PrimaryArtifactID
	}
	issueKey := func(t *testing.T) string {
		t.Helper()
		key, _ := issueOn(t, handler)
		return key
	}
	answered := func(t *testing.T, response *httptest.ResponseRecorder, status int, what string) *httptest.ResponseRecorder {
		t.Helper()
		if response.Code != status {
			t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), status)
		}
		return response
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
	// askTexts is the question of the ask id names and the description of its first option, as a
	// reader of the ask reads them.
	askTexts := func(t *testing.T, id string) []string {
		t.Helper()
		ask := readBlockAsk(t, handler, id)
		if len(ask.Options) != 2 {
			t.Fatalf("the ask holds the options %#v, want the two written", ask.Options)
		}
		return []string{ask.Question, ask.Options[0].Description}
	}
	options := []map[string]string{{"label": "Ship", "description": sent}, {"label": "Hold"}}
	// resolutionReason is the reason the resolution of the ask id names holds, as a reader of the
	// ask reads it.
	resolutionReason := func(t *testing.T, id string) []string {
		t.Helper()
		ask := readBlockAsk(t, rig.handler, id)
		if ask.Resolution == nil {
			t.Fatalf("ask %s holds no resolution", id)
		}
		return []string{ask.Resolution.Reason}
	}
	componentsReason := func(t *testing.T, key string) string {
		t.Helper()
		components := readTestIssue(t, rig.handler, key).Components
		if components.Reason == nil {
			t.Fatalf("issue %s holds the components %+v, want a reason it is not architectural", key, components)
		}
		return *components.Reason
	}
	// constraintTexts is the five fields of the constraint written under the rig's issue from body,
	// as the issue's constraints read gives them, each it holds none of read as "".
	constraintTexts := func(t *testing.T, body map[string]any) []string {
		t.Helper()
		written := decodeBody[constraintRead](t, answered(t, rig.post("/constraints", body, "alice"), http.StatusCreated, "write the constraint"))
		listed := answered(t, dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/issues/"+rig.issue+"/constraints", nil, "alice"), http.StatusOK, "list the constraints")
		for _, constraint := range decodeBody[issueConstraints](t, listed).Constraints {
			if constraint.ID != written.ID {
				continue
			}
			var texts []string
			for _, field := range []*string{constraint.Standard, constraint.Reference, constraint.Measurement, constraint.Value, constraint.TakenWhere} {
				if field != nil {
					texts = append(texts, *field)
				}
			}
			return texts
		}
		t.Fatalf("the constraints read of %s lists no constraint %s", rig.issue, written.ID)
		return nil
	}
	for _, entry := range []struct {
		name string
		// trimmed is whether the write trims the text it stores.
		trimmed bool
		write   func(t *testing.T) []string
	}{
		{"an edited comment body", false, func(t *testing.T) []string {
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
			return []string{listedComment(t, key)}
		}},
		{"a message body", false, func(t *testing.T) []string {
			key := issueKey(t)
			posted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/messages", map[string]any{"body": sent}, "alice")
			if posted.Code != http.StatusCreated {
				t.Fatalf("create message: status=%d body=%s", posted.Code, posted.Body.String())
			}
			return []string{listedMessage(t, key)}
		}},
		{"an edited message body", false, func(t *testing.T) []string {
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
			return []string{listedMessage(t, key)}
		}},
		{"an ask answer", false, func(t *testing.T) []string {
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
			return []string{*read.Answer.Text}
		}},
		{"an ask's question and option description", false, func(t *testing.T) []string {
			opened := answered(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey(t)+"/asks", map[string]any{
				"question": sent, "options": options,
			}, "alice"), http.StatusCreated, "open the ask")
			return askTexts(t, decodeBody[model.Ask](t, opened).ID)
		}},
		{"an edited ask's question and option description", false, func(t *testing.T) []string {
			ask := createChangeableAsk(t, handler, issueKey(t))
			answered(t, sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+ask.ID, map[string]any{
				"question": sent, "options": options, "actor": sessionActor(),
			}), http.StatusOK, "edit the ask")
			return askTexts(t, ask.ID)
		}},
		{"a resolution's reason", true, func(t *testing.T) []string {
			key, _ := issueOn(t, rig.handler)
			askID := openAskAs(t, rig.handler, key, "session-asking", "Which transport ships first?")
			answered(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+askID+"/resolve", map[string]any{
				"kind": "resolved", "reason": sent,
			}, "alice"), http.StatusOK, "resolve the ask")
			return resolutionReason(t, askID)
		}},
		{"a decline's note", true, func(t *testing.T) []string {
			key, _ := issueOn(t, rig.handler)
			askID := openAskAs(t, rig.handler, key, "session-asking", "Which transport ships last?")
			answered(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+askID+"/decline", map[string]any{
				"note": sent,
			}, "alice"), http.StatusOK, "decline the ask")
			return resolutionReason(t, askID)
		}},
		{"an approval request's summary", true, func(t *testing.T) []string {
			_, artifactID := issueOn(t, rig.handler)
			requested := answered(t, sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/approval-requests", map[string]any{
				"actor": sessionActor(), "summary": sent,
			}), http.StatusCreated, "request approval")
			askID := decodeBody[struct {
				Ask struct {
					ID string `json:"id"`
				} `json:"ask"`
			}](t, requested).Ask.ID
			summary, err := docs.ApprovalAskSummary(readBlockAsk(t, rig.handler, askID))
			if err != nil {
				t.Fatalf("read the summary of approval request %s: %v", askID, err)
			}
			return []string{summary}
		}},
		{"a priority's description, written and edited over the description it read", false, func(t *testing.T) []string {
			created := answered(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/priorities", map[string]any{
				"title": "Line endings of a description's formula", "description": sent,
			}, "alice"), http.StatusCreated, "create the priority")
			id := decodeBody[struct {
				ID string `json:"id"`
			}](t, created).ID
			written := readTestPriority(t, rig.handler, id).Description
			answered(t, dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/priorities/"+id, map[string]any{
				"description": sent, "expected": map[string]any{"description": sent},
			}, "alice"), http.StatusOK, "edit the description over the one the writer read")
			return []string{written, readTestPriority(t, rig.handler, id).Description}
		}},
		{"the reason an issue is not architectural, written and edited", true, func(t *testing.T) []string {
			key, _ := issueOn(t, rig.handler)
			notArchitectural := map[string]any{"mode": "none", "reason": sent}
			created := answered(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues", map[string]any{
				"project": strings.Split(key, "-")[0], "title": "Not architectural", "force": true, "components": notArchitectural,
			}, "alice"), http.StatusCreated, "create the issue")
			answered(t, dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{
				"components": notArchitectural,
			}, "alice"), http.StatusOK, "edit the issue's components")
			return []string{componentsReason(t, decodeBody[model.Issue](t, created).Key), componentsReason(t, key)}
		}},
		{"a question's words", true, func(t *testing.T) []string {
			asked := answered(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/going/requests", map[string]any{
				"words": sent,
			}, "alice"), http.StatusCreated, "ask the question")
			return []string{decodeBody[struct {
				Words string `json:"words"`
			}](t, asked).Words}
		}},
		{"a constraint's standard and reference", false, func(t *testing.T) []string {
			return constraintTexts(t, map[string]any{"standard": sent, "reference": sent})
		}},
		{"a constraint's measurement, value and where it was taken", false, func(t *testing.T) []string {
			return constraintTexts(t, map[string]any{"measurement": sent, "value": sent, "taken_where": sent})
		}},
		{"a lens's verdict and finding", false, func(t *testing.T) []string {
			invoked := rig.invoke(rig.spec, "trade-off", "alice", map[string]any{"verdict": sent, "findings": []string{sent}})
			if invoked.Verdict == nil || len(invoked.Findings) != 1 {
				t.Fatalf("the lens answers the verdict %v and the findings %+v, want the verdict and the one finding written", invoked.Verdict, invoked.Findings)
			}
			return []string{*invoked.Verdict, invoked.Findings[0].Text}
		}},
		{"a finding added to a lens", false, func(t *testing.T) []string {
			invoked := rig.invoke(rig.spec, "trade-off", "alice", nil)
			added := answered(t, rig.post(nodePath("lens/"+invoked.ID, "findings"), map[string]any{"text": sent}, "alice"), http.StatusCreated, "add a finding")
			return []string{decodeBody[lensFinding](t, added).Text}
		}},
		{"a risk's heading, early warning and prevention", false, func(t *testing.T) []string {
			premortem := rig.invoke(rig.spec, graphstore.LensKindPreMortem, "alice", nil)
			risk := decodeBody[riskWritten](t, answered(t, rig.post("/risks", map[string]any{
				"lens": premortem.Address, "heading": sent, "early_warning": sent, "prevention": sent,
			}, "alice"), http.StatusCreated, "write the risk"))
			return []string{risk.Heading, risk.EarlyWarning, risk.Prevention}
		}},
		{"a result's reading", false, func(t *testing.T) []string {
			key, _ := issueOn(t, rig.handler)
			uploadDocument(t, rig.handler, "/api/v1/issues/"+key, "verification.md", twoChecks)
			body := resultBody("k1", "pass", headCommit, map[string]any{"observed": sent})
			delete(body, "role")
			recorded := answered(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/results", body, "alice"), http.StatusCreated, "record the result")
			return []string{decodeBody[recordedResult](t, recorded).Result.Observed}
		}},
	} {
		t.Run(entry.name, func(t *testing.T) {
			want := stored
			if entry.trimmed {
				want = strings.TrimSpace(stored)
			}
			for _, text := range entry.write(t) {
				if text != want {
					t.Fatalf("the store holds %q, want %q", text, want)
				}
				var sources []string
				pmdoc.Walk(pmdoc.ReadForDisplay(text, pmdoc.DisplayBody), func(node *pmdoc.Node) bool {
					if node.Type == "math_block" {
						sources = append(sources, pmdoc.MathSource(node))
					}
					return true
				})
				if want := []string{"a\r\nb\rc"}; !slices.Equal(sources, want) {
					t.Errorf("the stored text %q draws the display sources %q, want %q", text, sources, want)
				}
			}
		})
	}
}

// An approval request's summary stands after "Approve …?" on its question's first line
// (docs.ApprovalQuestion), so a `$$` that starts the summary opens no display formula there: the
// line endings after it are prose, converted as the question reads them, while a formula on a
// later line of the summary keeps its body's carriage returns.
func TestAnApprovalSummaryIsReadWhereItsQuestionHoldsIt(t *testing.T) {
	// Not parallel: CreateStagedForTest changes pmdoc's process-wide creation policy.
	defer pmdoc.CreateStagedForTest()()
	for _, row := range []struct{ name, summary, want string }{
		{"a summary that starts with $$", "$$\r\na\r\nb\n$$", "$$\na\nb\n$$"},
		{"a formula on a later line", "Lead.\r\n\r\n$$\r\na\r\nb\n$$", "Lead.\n\n$$\na\r\nb\n$$"},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := approvalSummaryLineFeeds(row.summary)
			if err != nil {
				t.Fatalf("approvalSummaryLineFeeds(%q): %v", row.summary, err)
			}
			if got != row.want {
				t.Errorf("approvalSummaryLineFeeds(%q) = %q, want %q", row.summary, got, row.want)
			}
		})
	}
}
