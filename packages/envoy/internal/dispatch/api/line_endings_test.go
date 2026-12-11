package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/modeltest"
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
// ask's question and option description, opened and edited, an ask's option label, a resolution's
// reason, a review's reason, the review reason of an approval request's answer, a decline's note,
// an approval request's summary, a priority's description, written and edited over the
// description it read, the reason an issue is not architectural, written and edited, a question's
// words, a constraint's five fields, a lens's verdict and finding, a finding added to a lens, a
// risk's three texts and a result's reading are each stored with the formula's CR LF and lone
// carriage return as they were sent and each other line ending a line feed, trimmed where the write
// trims, and the display read of what is stored gives the formula the source it was sent with. A
// write that trims a text it stores as a text of its own - an option's label, a resolution's or a
// review's reason, a decline's note, the reason an issue is not architectural and a question's
// words - trims it before it reads its formulas, so those it keeps are the formulas of the text it
// stores, whatever an indented line the trim moves to the margin opens there: a code fence or a
// display formula.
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
	// trimming is how a write trims the text it stores: not at all; as a text of its own, which it
	// trims before it reads the text's formulas (trimmedFirst); or where a question holds it, as an
	// approval request's summary, whose formulas are read there (docs.ApprovalQuestionText).
	type trimming int
	const (
		untrimmed trimming = iota
		trimmedAlone
		trimmedInQuestion
	)
	// sending is a text a write is sent, the text it then stores and the display sources of that.
	type sending struct {
		sent, stored string
		sources      []string
	}
	// trimmedFirst is each other text a write that trims a text of its own is sent. Read before the
	// trim, the first's indented backticks would be code and its formula's lone carriage return
	// kept, which the trim would then leave in the code fence it opens; and the second's indented
	// `$$` would be code and its formula's carriage return a line feed, which the trim would then
	// leave in the formula it opens. So each fails a write that reads the text before it trims it.
	trimmedFirst := []sending{
		{"    ```\n$$\na\rb\n$$", "```\n$$\na\nb\n$$", nil},
		{"    $$\na\rb\n$$", "$$\na\rb\n$$", []string{"a\rb"}},
	}
	for _, entry := range []struct {
		name  string
		trim  trimming
		write func(t *testing.T, sent string) []string
	}{
		{"an edited comment body", untrimmed, func(t *testing.T, sent string) []string {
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
		{"a message body", untrimmed, func(t *testing.T, sent string) []string {
			key := issueKey(t)
			posted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+key+"/messages", map[string]any{"body": sent}, "alice")
			if posted.Code != http.StatusCreated {
				t.Fatalf("create message: status=%d body=%s", posted.Code, posted.Body.String())
			}
			return []string{listedMessage(t, key)}
		}},
		{"an edited message body", untrimmed, func(t *testing.T, sent string) []string {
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
		{"an ask answer", untrimmed, func(t *testing.T, sent string) []string {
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
		{"an ask's question and option description", untrimmed, func(t *testing.T, sent string) []string {
			opened := answered(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey(t)+"/asks", map[string]any{
				"question": sent, "options": options,
			}, "alice"), http.StatusCreated, "open the ask")
			return askTexts(t, decodeBody[model.Ask](t, opened).ID)
		}},
		{"an edited ask's question and option description", untrimmed, func(t *testing.T, sent string) []string {
			ask := createChangeableAsk(t, handler, issueKey(t))
			answered(t, sessionRequest(t, handler, http.MethodPatch, "/api/v1/asks/"+ask.ID, map[string]any{
				"question": sent, "options": options, "actor": sessionActor(),
			}), http.StatusOK, "edit the ask")
			return askTexts(t, ask.ID)
		}},
		{"an ask's option label", trimmedAlone, func(t *testing.T, sent string) []string {
			opened := answered(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issueKey(t)+"/asks", map[string]any{
				"question": "Which way?", "options": []map[string]string{{"label": sent}, {"label": "Hold"}},
			}, "alice"), http.StatusCreated, "open the ask")
			ask := readBlockAsk(t, handler, decodeBody[model.Ask](t, opened).ID)
			if len(ask.Options) != 2 {
				t.Fatalf("the ask holds the options %#v, want the two written", ask.Options)
			}
			return []string{ask.Options[0].Label}
		}},
		{"a resolution's reason", trimmedAlone, func(t *testing.T, sent string) []string {
			key, _ := issueOn(t, rig.handler)
			askID := openAskAs(t, rig.handler, key, "session-asking", "Which transport ships first?")
			answered(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+askID+"/resolve", map[string]any{
				"kind": "resolved", "reason": sent,
			}, "alice"), http.StatusOK, "resolve the ask")
			return resolutionReason(t, askID)
		}},
		{"a review's reason", trimmedAlone, func(t *testing.T, sent string) []string {
			_, artifactID := issueOn(t, handler)
			answered(t, dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/reviews", map[string]any{
				"state": "changes_requested", "reason": sent,
			}, "alice"), http.StatusCreated, "request changes")
			reason := readApproval(t, handler, artifactID).Approval.Reason
			if reason == nil {
				t.Fatalf("the review of %s holds no reason", artifactID)
			}
			return []string{*reason}
		}},
		{"the review reason of an approval request's answer", trimmedAlone, func(t *testing.T, sent string) []string {
			_, artifactID := issueOn(t, rig.handler)
			requested := answered(t, sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/approval-requests", map[string]any{
				"actor": sessionActor(), "summary": "Approve the plan.",
			}), http.StatusCreated, "request approval")
			askID := decodeBody[struct {
				Ask struct {
					ID string `json:"id"`
				} `json:"ask"`
			}](t, requested).Ask.ID
			answered(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+askID+"/answer", map[string]any{
				"selected": []string{docs.ApprovalOptionRequestChanges}, "text": sent, "expected_answer_at": nil,
			}, "alice"), http.StatusOK, "answer the approval request")
			reason := readApproval(t, rig.handler, artifactID).Approval.Reason
			if reason == nil {
				t.Fatalf("the review of %s the answer wrote holds no reason", artifactID)
			}
			return []string{*reason}
		}},
		{"a decline's note", trimmedAlone, func(t *testing.T, sent string) []string {
			key, _ := issueOn(t, rig.handler)
			askID := openAskAs(t, rig.handler, key, "session-asking", "Which transport ships last?")
			answered(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/asks/"+askID+"/decline", map[string]any{
				"note": sent,
			}, "alice"), http.StatusOK, "decline the ask")
			return resolutionReason(t, askID)
		}},
		{"an approval request's summary", trimmedInQuestion, func(t *testing.T, sent string) []string {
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
		{"a priority's description, written and edited over the description it read", untrimmed, func(t *testing.T, sent string) []string {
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
		{"the reason an issue is not architectural, written and edited", trimmedAlone, func(t *testing.T, sent string) []string {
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
		{"a question's words", trimmedAlone, func(t *testing.T, sent string) []string {
			asked := answered(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/going/requests", map[string]any{
				"words": sent,
			}, "alice"), http.StatusCreated, "ask the question")
			return []string{decodeBody[struct {
				Words string `json:"words"`
			}](t, asked).Words}
		}},
		{"a constraint's standard and reference", untrimmed, func(t *testing.T, sent string) []string {
			return constraintTexts(t, map[string]any{"standard": sent, "reference": sent})
		}},
		{"a constraint's measurement, value and where it was taken", untrimmed, func(t *testing.T, sent string) []string {
			return constraintTexts(t, map[string]any{"measurement": sent, "value": sent, "taken_where": sent})
		}},
		{"a lens's verdict and finding", untrimmed, func(t *testing.T, sent string) []string {
			invoked := rig.invoke(rig.spec, "trade-off", "alice", map[string]any{"verdict": sent, "findings": []string{sent}})
			if invoked.Verdict == nil || len(invoked.Findings) != 1 {
				t.Fatalf("the lens answers the verdict %v and the findings %+v, want the verdict and the one finding written", invoked.Verdict, invoked.Findings)
			}
			return []string{*invoked.Verdict, invoked.Findings[0].Text}
		}},
		{"a finding added to a lens", untrimmed, func(t *testing.T, sent string) []string {
			invoked := rig.invoke(rig.spec, "trade-off", "alice", nil)
			added := answered(t, rig.post(nodePath("lens/"+invoked.ID, "findings"), map[string]any{"text": sent}, "alice"), http.StatusCreated, "add a finding")
			return []string{decodeBody[lensFinding](t, added).Text}
		}},
		{"a risk's heading, early warning and prevention", untrimmed, func(t *testing.T, sent string) []string {
			premortem := rig.invoke(rig.spec, graphstore.LensKindPreMortem, "alice", nil)
			risk := decodeBody[riskWritten](t, answered(t, rig.post("/risks", map[string]any{
				"lens": premortem.Address, "heading": sent, "early_warning": sent, "prevention": sent,
			}, "alice"), http.StatusCreated, "write the risk"))
			return []string{risk.Heading, risk.EarlyWarning, risk.Prevention}
		}},
		{"a result's reading", untrimmed, func(t *testing.T, sent string) []string {
			key, _ := issueOn(t, rig.handler)
			uploadDocument(t, rig.handler, "/api/v1/issues/"+key, "verification.md", twoChecks)
			body := resultBody("k1", "pass", headCommit, map[string]any{"observed": sent})
			delete(body, "role")
			recorded := answered(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues/"+key+"/results", body, "alice"), http.StatusCreated, "record the result")
			return []string{decodeBody[recordedResult](t, recorded).Result.Observed}
		}},
	} {
		t.Run(entry.name, func(t *testing.T) {
			sends := []sending{{sent, stored, []string{"a\r\nb\rc"}}}
			if entry.trim != untrimmed {
				sends[0].stored = strings.TrimSpace(stored)
			}
			if entry.trim == trimmedAlone {
				sends = append(sends, trimmedFirst...)
			}
			for _, send := range sends {
				for _, text := range entry.write(t, send.sent) {
					if text != send.stored {
						t.Fatalf("sent %q, the store holds %q, want %q", send.sent, text, send.stored)
					}
					var sources []string
					pmdoc.Walk(pmdoc.ReadForDisplay(text, pmdoc.DisplayBody), func(node *pmdoc.Node) bool {
						if node.Type == "math_block" {
							sources = append(sources, pmdoc.MathSource(node))
						}
						return true
					})
					if !slices.Equal(sources, send.sources) {
						t.Errorf("the stored text %q draws the display sources %q, want %q", text, sources, send.sources)
					}
				}
			}
		})
	}
}

// On a build that creates math, each compare of a sent text with the text a write stored reads both
// as the write stores them, a display formula's carriage returns kept: the same reason or note sent
// again through PUT /api/v2/asks/{id}/state over the resolution or the decline it wrote, and the
// same summary sent again over the approval request it opened, are retries that change nothing,
// while each with its formula's CR LF written as a line feed is another text, which the route
// answers as it answers any other there: 409 ASK_RESOLVED over the closed ask, and 409
// APPROVAL_WAITS_ON_HUMAN over the request waiting on its person. A priority's description edited
// over an expected description whose formula holds a line feed where the stored one's holds a CR LF
// is refused 409 PRIORITY_CHANGED, and taken over the description as stored. A model's rewrite of a
// question that is no decision block stores its body's formula with its carriage returns. Read with
// line feeds alone on both sides (pmdoc.LineFeeds), each text with the formula's CR LF written as a
// line feed reads as the one sent first, so each row fails where its site reads so.
func TestACompareOrRewriteReadsADisplayFormulaAsItsWriteStoresIt(t *testing.T) {
	// Not parallel: CreateStagedForTest changes pmdoc's process-wide creation policy.
	defer pmdoc.CreateStagedForTest()()
	rig := newReasoningRig(t)
	const (
		sent = "Lead.\r\n\r\n$$\r\na\r\nb\rc\n$$\r\n\r\nAfter.\r\n"
		// relined is sent with its formula's CR LF written as a line feed: read with line feeds
		// alone the two are one text, and read as a write stores them, two.
		relined = "Lead.\r\n\r\n$$\r\na\nb\rc\n$$\r\n\r\nAfter.\r\n"
	)
	projects := 0
	issue := func(t *testing.T) (key, artifactID string) {
		t.Helper()
		projects++
		created := createInteractionIssue(t, rig.handler, fmt.Sprintf("FCA%c", 'A'+projects), "a formula compared", "Intro.\n")
		return created.Key, created.PrimaryArtifactID
	}
	answered := func(t *testing.T, response *httptest.ResponseRecorder, status int, what string) {
		t.Helper()
		if response.Code != status {
			t.Fatalf("%s: status=%d body=%s, want %d", what, response.Code, response.Body.String(), status)
		}
	}
	// closedAgain closes an ask of a new issue in state through PUT /api/v2/asks/{id}/state with
	// sent as its reason, sends sent again, a retry that writes nothing, and then relined, another
	// reason, which the route refuses as it refuses any reason sent over a closed ask. It then
	// closes an ask with each text whose indentation the trim takes, and sends it again: a retry
	// only where the route trims the reason sent before it reads its formulas, as the close did.
	closedAgain := func(t *testing.T, state string) {
		key, _ := issue(t)
		askID := openAskAs(t, rig.handler, key, "session-asking", "Which transport ships first?")
		put := func(reason string) *httptest.ResponseRecorder {
			t.Helper()
			return dispatchRequest(t, rig.handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", map[string]any{
				"state": state, "reason": reason,
			}, "alice")
		}
		resolutions := func() int64 {
			t.Helper()
			return countRows(t, rig.database, `select count(*) from events where issue_key = $1 and type = 'ask.resolved'`, key)
		}
		answered(t, put(sent), http.StatusOK, "close the ask "+state)
		stored := storedAskResolution(t, rig.database, askID).Reason
		answered(t, put(sent), http.StatusOK, "close the ask "+state+" again with the same reason")
		if count := resolutions(); count != 1 {
			t.Errorf("the same reason sent again left %d ask.resolved events, want the 1 that closed the ask", count)
		}
		requireRefused(t, put(relined), http.StatusConflict, apicode.AskResolved.Name())
		if count := resolutions(); count != 1 {
			t.Errorf("the reason with its formula's CR LF as a line feed left %d ask.resolved events, want the 1 that closed the ask", count)
		}
		if reason := storedAskResolution(t, rig.database, askID).Reason; reason != stored {
			t.Errorf("the ask's resolution holds the reason %q, want %q as the close stored it", reason, stored)
		}
		for _, indented := range []string{"    ```\n$$\na\rb\n$$", "    $$\na\rb\n$$"} {
			key, _ := issue(t)
			askID := openAskAs(t, rig.handler, key, "session-asking", "Which transport ships last?")
			put := func() *httptest.ResponseRecorder {
				t.Helper()
				return dispatchRequest(t, rig.handler, http.MethodPut, "/api/v2/asks/"+askID+"/state", map[string]any{
					"state": state, "reason": indented,
				}, "alice")
			}
			answered(t, put(), http.StatusOK, "close the ask "+state+" with an indented reason")
			answered(t, put(), http.StatusOK, "close the ask "+state+" again with the same indented reason")
			if count := countRows(t, rig.database, `select count(*) from events where issue_key = $1 and type = 'ask.resolved'`, key); count != 1 {
				t.Errorf("the indented reason %q sent again left %d ask.resolved events, want 1", indented, count)
			}
		}
	}
	for _, entry := range []struct {
		name  string
		check func(t *testing.T)
	}{
		// Fails where putAskStateV2's resolved arm reads both reasons with line feeds alone:
		// relined is then the reason stored, a retry answered 200.
		{"PUT /api/v2/asks/{id}/state resolved again", func(t *testing.T) { closedAgain(t, "resolved") }},
		// Fails where its declined arm reads both notes with line feeds alone, as the row above.
		{"PUT /api/v2/asks/{id}/state declined again", func(t *testing.T) { closedAgain(t, "declined") }},
		// Fails where renewApprovalAsk reads both summaries with line feeds alone: relined is then
		// the summary the request holds, a retry answered 200.
		{"POST /api/v1/artifacts/{id}/approval-requests again over the request it opened", func(t *testing.T) {
			_, artifactID := issue(t)
			request := func(summary string) *httptest.ResponseRecorder {
				t.Helper()
				return sessionRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+artifactID+"/approval-requests", map[string]any{
					"actor": sessionActor(), "summary": summary,
				})
			}
			answered(t, request(sent), http.StatusCreated, "request approval")
			answered(t, request(sent), http.StatusOK, "request approval again with the same summary")
			// The request waits on its person, whose card another summary would rewrite.
			requireRefused(t, request(relined), http.StatusConflict, apicode.ApprovalWaitsOnHuman.V1Name())
		}},
		// Fails where patchExpected and priorityChangedRefusal read a description with line feeds
		// alone: relined is then the description stored, and the edit is taken.
		{"PATCH /api/v1/priorities/{id} over an expected description", func(t *testing.T) {
			created := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/priorities", map[string]any{
				"title": "A description's formula compared", "description": sent,
			}, "alice")
			answered(t, created, http.StatusCreated, "create the priority")
			id := decodeBody[struct {
				ID string `json:"id"`
			}](t, created).ID
			stored := readTestPriority(t, rig.handler, id).Description
			patch := func(expected string) *httptest.ResponseRecorder {
				t.Helper()
				return dispatchRequest(t, rig.handler, http.MethodPatch, "/api/v1/priorities/"+id, map[string]any{
					"description": "Edited.", "expected": map[string]any{"description": expected},
				}, "alice")
			}
			requireRefused(t, patch(relined), http.StatusConflict, apicode.PriorityChanged.V1Name())
			if description := readTestPriority(t, rig.handler, id).Description; description != stored {
				t.Fatalf("the refused edit left the description %q, want %q as it was", description, stored)
			}
			answered(t, patch(stored), http.StatusOK, "edit the description over the one stored")
		}},
		// Fails where rewriteWording reads the rewrite's body with line feeds alone: the stored
		// question then holds each carriage return of the formula as a line feed.
		{"a model's rewrite of a question that is no decision block", func(t *testing.T) {
			body := rewriteBody + "\n\n$$\na\r\nb\rc\n$$"
			rewriter := newRewriteRig(t, []string{"steer"}, modeltest.Rule{
				Contains: rewriteMarker,
				Reply:    modeltest.Reply{Text: rewriteJSON(t, body, false, option("Ship it", "Release it today."), option("Do not file", "Wait."))},
			})
			id := rewriter.ask(rewriteQuestion)
			rewriter.rewrite(id)
			rewriter.waitRewrite(id, model.RewriteRewritten)
			question := rewriter.question(id)
			if question != body {
				t.Fatalf("the rewritten ask asks %q, want the rewrite's body %q", question, body)
			}
			var sources []string
			pmdoc.Walk(pmdoc.ReadForDisplay(question, pmdoc.DisplayBody), func(node *pmdoc.Node) bool {
				if node.Type == "math_block" {
					sources = append(sources, pmdoc.MathSource(node))
				}
				return true
			})
			if want := []string{"a\r\nb\rc"}; !slices.Equal(sources, want) {
				t.Errorf("the rewritten question %q draws the display sources %q, want %q", question, sources, want)
			}
		}},
	} {
		t.Run(entry.name, entry.check)
	}
}
