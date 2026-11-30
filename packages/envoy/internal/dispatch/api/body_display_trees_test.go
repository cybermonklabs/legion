package api

import (
	"encoding/json"
	"html"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// bodyTreeFooter is the footer an agent's session appends to what it writes: an HTML comment,
// which GitHub draws as nothing and a body reading must draw as nothing too (pmdoc.DisplayBody).
const bodyTreeFooter = `<!-- legion: {"session":"s1","phase":"retro"} -->`

// footedBody is a body ending in bodyTreeFooter as a block of its own, its words made a text no
// reader of this process has been shown (unshownText), so its tree is the table's or the read's
// and never the display cache's leftover from another test.
func footedBody(words string) string {
	return unshownText(words) + "\n\n" + bodyTreeFooter
}

// treeStrings is every string the encoded tree holds - each text node's text and each attribute's
// value, an `html` node's among them - decoded, so a `<` the encoding wrote as `\u003c` is read
// as the character it is.
func treeStrings(t *testing.T, tree json.RawMessage) []string {
	t.Helper()
	var decoded any
	if err := json.Unmarshal(tree, &decoded); err != nil {
		t.Fatalf("decode the tree %s: %v", tree, err)
	}
	var held []string
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case string:
			held = append(held, value)
		case []any:
			for _, item := range value {
				walk(item)
			}
		case map[string]any:
			for _, item := range value {
				walk(item)
			}
		}
	}
	walk(decoded)
	return held
}

// requireBodyTreeWithoutTheFooter fails unless the answer carries a tree at treePath that holds
// one of words - the body was read - and holds no HTML comment and no word of the footer anywhere:
// the body reading drew the footer as nothing.
func requireBodyTreeWithoutTheFooter(t *testing.T, what string, answer *httptest.ResponseRecorder, treePath string, words ...string) {
	t.Helper()
	tree, held := valueAt(t, answer, treePath)
	if !held {
		t.Fatalf("%s carries no %s:\n\t%s", what, treePath, answer.Body.String())
	}
	requireTreeWithoutTheFooter(t, what, tree, words...)
}

// requireTreeWithoutTheFooter is requireBodyTreeWithoutTheFooter for a tree in hand.
func requireTreeWithoutTheFooter(t *testing.T, what string, tree json.RawMessage, words ...string) {
	t.Helper()
	found := false
	for _, text := range treeStrings(t, tree) {
		if strings.Contains(text, "<!--") || strings.Contains(text, "legion:") {
			t.Errorf("%s's body tree holds the footer as %q, want it drawn as nothing:\n\t%s", what, text, tree)
		}
		for _, word := range words {
			found = found || text == word
		}
	}
	if !found {
		t.Errorf("%s's body tree holds no text node of %q, want the body's own words kept:\n\t%s", what, words, tree)
	}
}

// R1 for stored bodies (c-r1-stored). A comment, a message and a reply a person reads on the
// Answers page, each ending in Legion's footer as a block of its own, are answered with a body
// tree that holds no HTML comment - the body reading, which draws the footer as nothing, as the
// browser draws a body it parses itself - by the read of each one, by the write's own answer, and
// by the event log's tree of the post's payload. The comment's tree is read back from text_trees
// too: the write stored the body reading (mode 2) and no latest-mode row, so a read after a restart
// serves those bytes.
//
// A document is the control. It keeps an HTML comment byte for byte and writes it back as written,
// so its tree - the latest reading, which documents are read in - keeps the comment's node. A
// document's write refuses a block of HTML (pmdoc.ErrBlockHTML), so the document holds the same
// footer inline, the one place a document can hold it.
func TestBodyTreeOfAStoredCommentMessageAndReplyDrawsTheFooterAsNothing(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	spec := "# Spec\n\nThe plan is written here. " + bodyTreeFooter + "\n"
	issue := createInteractionIssue(t, handler, "BODYT", "Body trees", spec)

	commentBody := footedBody("A **stored** comment")
	commented := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": commentBody}, "alice")
	if commented.Code != http.StatusCreated {
		t.Fatalf("create the comment: status=%d body=%s", commented.Code, commented.Body.String())
	}
	comment := decodeBody[model.Comment](t, commented)
	if comment.Body != commentBody {
		t.Fatalf("the comment stored %q, want %q", comment.Body, commentBody)
	}

	messageBody := footedBody("A **stored** message")
	messaged := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
		map[string]any{"body": messageBody}, "alice")
	if messaged.Code != http.StatusCreated {
		t.Fatalf("create the message: status=%d body=%s", messaged.Code, messaged.Body.String())
	}
	message := decodeBody[model.Message](t, messaged)

	asked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Ship the release today?", "options": []map[string]string{{"label": "Yes"}},
	}, "alice")
	if asked.Code != http.StatusCreated {
		t.Fatalf("create the ask: status=%d body=%s", asked.Code, asked.Body.String())
	}
	replyBody := footedBody("A **stored** reply")
	replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": replyBody, "ask_id": decodeBody[model.Ask](t, asked).ID}, "alice")
	if replied.Code != http.StatusCreated {
		t.Fatalf("reply to the ask: status=%d body=%s", replied.Code, replied.Body.String())
	}

	t.Run("the write stored the body reading", func(t *testing.T) {
		stored, held := storedBodyTreeOf(t, database, commentBody)
		if !held {
			t.Fatalf("the comment's write stored no body-mode tree of %q", commentBody)
		}
		requireTreeWithoutTheFooter(t, "the comment's stored row", stored, "stored")
		if _, latest := storedTreeOf(t, database, commentBody); latest {
			t.Errorf("the comment's write stored a latest-mode tree of %q, which no reader of a body asks for", commentBody)
		}
	})

	for _, read := range []struct{ name, target, treePath, words string }{
		{"a stored comment", "/api/v1/comments/" + comment.ID, "comment.body_tree", "stored"},
		{"the issue's comment list", "/api/v1/issues/" + issue.Key + "/comments", "0.body_tree", "stored"},
		{"a stored message", "/api/v1/messages/" + message.ID, "message.body_tree", "stored"},
		{"a reply on the Answers page", "/api/v1/me/answers", "rows.0.reply.body_tree", "stored"},
	} {
		t.Run(read.name, func(t *testing.T) {
			requireBodyTreeWithoutTheFooter(t, read.name, treesRequest(t, handler, read.target, true), read.treePath, read.words)
		})
	}

	t.Run("a write's own answer", func(t *testing.T) {
		request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": footedBody("A **written** comment")}, "alice")
		request.Header.Set(displayTreesHeader, "1")
		written := httptest.NewRecorder()
		handler.ServeHTTP(written, request)
		if written.Code != http.StatusCreated {
			t.Fatalf("create the comment: status=%d body=%s", written.Code, written.Body.String())
		}
		requireBodyTreeWithoutTheFooter(t, "the comment write's answer", written, "body_tree", "written")
	})

	t.Run("the event log", func(t *testing.T) {
		var events []struct {
			Type  string                     `json:"type"`
			Trees map[string]json.RawMessage `json:"trees"`
		}
		answer := treesRequest(t, handler, "/api/v1/issues/"+issue.Key+"/events", true)
		if err := json.Unmarshal(answer.Body.Bytes(), &events); err != nil {
			t.Fatalf("decode the event log: %v", err)
		}
		posts := 0
		for _, event := range events {
			if event.Type != "comment.created" && event.Type != "message.created" {
				continue
			}
			posts++
			tree, held := event.Trees["payload.body"]
			if !held {
				t.Errorf("the event log's %s carries no trees[payload.body]", event.Type)
				continue
			}
			requireTreeWithoutTheFooter(t, "the event log's "+event.Type, tree, "stored", "written")
		}
		if posts == 0 {
			t.Fatalf("the event log carried no comment.created or message.created: %s", answer.Body.String())
		}
	})

	t.Run("a document keeps the comment", func(t *testing.T) {
		answer := treesRequest(t, handler, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", true)
		tree, held := valueAt(t, answer, "markdown_tree")
		if !held {
			t.Fatalf("the document's text carries no markdown_tree:\n\t%s", answer.Body.String())
		}
		kept := false
		for _, text := range treeStrings(t, tree) {
			kept = kept || text == bodyTreeFooter
		}
		if !kept {
			t.Errorf("the document's tree holds no %q, want the comment kept as its author wrote it:\n\t%s", bodyTreeFooter, tree)
		}
	})
}

// A title cut from a comment's or a message's body - an Inbox row's subject (GET /api/v1/me/replies)
// and an ambiguous id prefix's candidate first line (writeAmbiguousID) - is read in the body mode,
// so an HTML comment on that first line draws as nothing. An ask's question keeps the latest mode,
// so its HTML comment stays.
func TestBodyModeReachesReplySubjectsAndAmbiguousFirstLines(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	issue := createInteractionIssue(t, handler, "BODYCUT", "Body cuts", "# Spec\n\nA passage.")

	t.Run("an Inbox row's subject", func(t *testing.T) {
		commented := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": "A **comment** subject " + bodyTreeFooter + "\n\nMore words."}, "alice")
		if commented.Code != http.StatusCreated {
			t.Fatalf("create root comment: status=%d body=%s", commented.Code, commented.Body.String())
		}
		rootComment := decodeBody[model.Comment](t, commented)
		if replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": "A reply from bob.", "reply_to": rootComment.ID}, "bob"); replied.Code != http.StatusCreated {
			t.Fatalf("reply to root comment: status=%d body=%s", replied.Code, replied.Body.String())
		}

		messaged := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
			map[string]any{"body": "A **message** subject " + bodyTreeFooter + "\n\nMore words."}, "alice")
		if messaged.Code != http.StatusCreated {
			t.Fatalf("create root message: status=%d body=%s", messaged.Code, messaged.Body.String())
		}
		rootMessage := decodeBody[model.Message](t, messaged)
		if replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
			map[string]any{"body": "A reply from bob.", "in_reply_to": rootMessage.ID}, "bob"); replied.Code != http.StatusCreated {
			t.Fatalf("reply to root message: status=%d body=%s", replied.Code, replied.Body.String())
		}

		asked := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
			"question": "An **ask** subject " + bodyTreeFooter,
			"options":  []map[string]string{{"label": "Yes"}},
		}, "alice")
		if asked.Code != http.StatusCreated {
			t.Fatalf("create ask: status=%d body=%s", asked.Code, asked.Body.String())
		}
		ask := decodeBody[model.Ask](t, asked)
		if answered := dispatchRequest(t, handler, http.MethodPost, "/api/v1/asks/"+ask.ID+"/answer",
			map[string]any{"text": "Yes."}, "alice"); answered.Code != http.StatusOK {
			t.Fatalf("answer ask: status=%d body=%s", answered.Code, answered.Body.String())
		}
		if replied := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
			map[string]any{"body": "A reply from bob.", "ask_id": ask.ID}, "bob"); replied.Code != http.StatusCreated {
			t.Fatalf("reply to ask: status=%d body=%s", replied.Code, replied.Body.String())
		}

		answer := treesRequest(t, handler, "/api/v1/me/replies", true)
		var list model.MyRepliesResponse
		if err := json.Unmarshal(answer.Body.Bytes(), &list); err != nil {
			t.Fatalf("decode /api/v1/me/replies: %v", err)
		}
		seen := map[string]bool{}
		for _, row := range list.Rows {
			seen[row.Kind] = true
			switch row.Kind {
			case "comment", "message":
				requireTreeWithoutTheFooter(t, "Inbox "+row.Kind+" row", json.RawMessage(row.SubjectTree), row.Kind)
			case "ask":
				kept := false
				for _, text := range treeStrings(t, json.RawMessage(row.SubjectTree)) {
					kept = kept || text == bodyTreeFooter
				}
				if !kept {
					t.Errorf("Inbox ask row's subject_tree holds no %q, want ask subjects read in latest mode:\n\t%s", bodyTreeFooter, row.SubjectTree)
				}
			}
		}
		for _, kind := range []string{"comment", "message", "ask"} {
			if !seen[kind] {
				t.Errorf("/api/v1/me/replies had no %s row: %s", kind, answer.Body.String())
			}
		}
	})

	t.Run("an ambiguous prefix's first line", func(t *testing.T) {
		for nth := 1; nth <= 2; nth++ {
			seedAsk(t, database, issue.Key, chosenID("ab000001", nth), "An **ask** line "+bodyTreeFooter)
			seedExec(t, database, "a comment", `
				insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)
			`, chosenID("ab000002", nth), issue.Key, idPrefixAuthor, "A **comment** line "+bodyTreeFooter)
			seedExec(t, database, "a message", `
				insert into messages (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, $4)
			`, chosenID("ab000003", nth), issue.Key, idPrefixAuthor, "A **message** line "+bodyTreeFooter)
		}
		for _, route := range []struct {
			kind, path, word string
			bodyMode         bool
		}{
			{"comment", "/api/v1/comments/ab000002", "comment", true},
			{"message", "/api/v1/messages/ab000003", "message", true},
			{"ask", "/api/v1/asks/ab000001", "ask", false},
		} {
			for _, candidate := range ambiguousCandidates(t, handler, route.path, false, true) {
				if route.bodyMode {
					requireTreeWithoutTheFooter(t, route.kind+" candidate "+candidate.ID, json.RawMessage(candidate.FirstLineTree), route.word)
					continue
				}
				kept := false
				for _, text := range treeStrings(t, json.RawMessage(candidate.FirstLineTree)) {
					kept = kept || text == bodyTreeFooter
				}
				if !kept {
					t.Errorf("%s candidate %s's first_line_tree holds no %q, want latest mode:\n\t%s", route.kind, candidate.ID, bodyTreeFooter, candidate.FirstLineTree)
				}
			}
		}
	})
}

// R1 for search hits (c-r1-stored): a comment hit and a message hit whose bodies end in Legion's
// footer answer a snippet_tree in DisplayBody - no string holding `<!--` or `legion:`, formatted
// words and search highlight intact - while the raw snippet field of the comment hit still holds
// the footer's text. A document hit whose paragraph holds the same comment inline keeps it in its
// snippet_tree (DisplayLatest).
func TestBodyModeSearchHitSnippetsDrawTheFooterAsNothing(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	const term = "sextantbody"
	spec := "# Spec\n\nA **document** citing " + term + " here. " + bodyTreeFooter + "\n"
	issue := createInteractionIssue(t, handler, "SRCHB", "Search body trees", spec)

	commentBody := "A **formatted** comment citing " + term + "\n\n" + bodyTreeFooter
	if res := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments",
		map[string]any{"body": commentBody}, "alice"); res.Code != http.StatusCreated {
		t.Fatalf("create the comment: status=%d body=%s", res.Code, res.Body.String())
	}

	messageBody := "A **formatted** message citing " + term + "\n\n" + bodyTreeFooter
	if res := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/messages",
		map[string]any{"body": messageBody}, "alice"); res.Code != http.StatusCreated {
		t.Fatalf("create the message: status=%d body=%s", res.Code, res.Body.String())
	}

	var answer model.SearchResponse
	raw := treesRequest(t, handler, "/api/v1/search?q="+term, true)
	if err := json.Unmarshal(raw.Body.Bytes(), &answer); err != nil {
		t.Fatalf("decode the search answer: %v", err)
	}
	byKind := make(map[string]model.SearchResult, len(answer.Results))
	for _, result := range answer.Results {
		byKind[result.Kind] = result
	}
	for _, kind := range []string{"comment", "message", "document"} {
		if _, ok := byKind[kind]; !ok {
			t.Fatalf("search for %q returned kinds %v, want %q: %s", term, byKind, kind, raw.Body.String())
		}
	}

	for _, kind := range []string{"comment", "message"} {
		t.Run(kind+" hit drops footer", func(t *testing.T) {
			hit := byKind[kind]
			if hit.SnippetTree == nil {
				t.Fatalf("%s hit carries no snippet_tree", kind)
			}
			requireTreeWithoutTheFooter(t, kind+" snippet", json.RawMessage(hit.SnippetTree), "formatted")
			highlighted := strings.Join(highlightedText(t, json.RawMessage(hit.SnippetTree)), " ")
			if !strings.Contains(strings.ToLower(highlighted), term) {
				t.Errorf("%s hit highlights %q, want %q: %s", kind, highlighted, term, hit.SnippetTree)
			}
		})
	}

	if !strings.Contains(html.UnescapeString(byKind["comment"].Snippet), bodyTreeFooter) {
		t.Errorf("comment hit's snippet = %q, want the footer kept in the raw snippet field", byKind["comment"].Snippet)
	}

	t.Run("document hit keeps comment", func(t *testing.T) {
		hit := byKind["document"]
		if hit.SnippetTree == nil {
			t.Fatalf("document hit carries no snippet_tree")
		}
		kept := false
		for _, text := range treeStrings(t, json.RawMessage(hit.SnippetTree)) {
			kept = kept || text == bodyTreeFooter
		}
		if !kept {
			t.Errorf("document hit's snippet_tree holds no %q, want latest mode:\n\t%s", bodyTreeFooter, hit.SnippetTree)
		}
	})
}
