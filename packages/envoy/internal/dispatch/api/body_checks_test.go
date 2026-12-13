package api

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// POST /api/v2/body-checks answers each body exactly as the comment and message routes answer
// it, which is what the Legion daemon relies on when it checks a post before recording it: a
// body those routes take answers 200 {}, and a body they refuse answers the same status, code and
// words - a block past the unit bound, a body past the count bound, an ask block, and a post with
// the outbox's HTML comment after an ask block, which the parser refuses and the reader still
// draws a card for. The check stores nothing.
func TestTheBodyCheckAnswersAsTheCommentAndMessageRoutes(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "BCHK", "Body checks", "before")
	for _, tc := range []struct{ name, body string }{
		{"a body of two paragraphs", paragraphBody(2, 20_000)},
		{"a paragraph one unit past the block bound", paragraphBody(1, 10) + "\n\n" + strings.Repeat("b", contracts.DispatchBlockUnits+1)},
		{"one block past the count bound", paragraphBody(contracts.DispatchItemBlocks+1, 1)},
		{"an ask block", "Lead text.\n\n" + theDecisionBlock + "\n"},
		{"an ask block under the outbox's marker", "Lead text.\n\n" + theDecisionBlock + "\n\n<!-- legion-outbox:9223372036854775807 -->"},
		{"an open code fence one unit past the block bound", "see log\n\n```\n" + strings.Repeat("y", contracts.DispatchBlockUnits)},
		{"a paragraph of CRLF lines past the block bound only with its carriage returns", strings.Repeat(strings.Repeat("a", 99)+"\r\n", contracts.DispatchBlockUnits/100-1)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := countCommentRows(t, handler, issue.Key)
			checked := dispatchRequest(t, handler, http.MethodPost, "/api/v2/body-checks", map[string]any{"body": tc.body}, "alice")
			if after := countCommentRows(t, handler, issue.Key); after != before {
				t.Fatalf("the check wrote %d comments, want none", after-before)
			}
			for _, route := range []string{"comments", "messages"} {
				posted := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/"+route, map[string]any{"body": tc.body}, "alice")
				if posted.Code == http.StatusCreated {
					if checked.Code != http.StatusOK || strings.TrimSpace(checked.Body.String()) != "{}" {
						t.Fatalf("%s took the body, and the check answered %d %s, want 200 {}", route, checked.Code, checked.Body.String())
					}
					continue
				}
				want, got := decodeBody[apiErrorBody](t, posted), decodeBody[apiErrorBody](t, checked)
				if checked.Code != posted.Code || got.Code != want.Code || got.Error != want.Error {
					t.Fatalf("%s refused the body %d %s %q, and the check answered %d %s %q", route, posted.Code, want.Code, want.Error, checked.Code, got.Code, got.Error)
				}
			}
		})
	}
}

// The check answers 200 {} for an empty body and for a request that names no body, as the
// route's description promises the daemon.
func TestTheBodyCheckAcceptsAnEmptyOrMissingBody(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, input := range []map[string]any{{}, {"body": ""}} {
		response := dispatchRequest(t, handler, http.MethodPost, "/api/v2/body-checks", input, "alice")
		if response.Code != http.StatusOK || strings.TrimSpace(response.Body.String()) != "{}" {
			t.Errorf("body check of %v = %d %s, want 200 {}", input, response.Code, response.Body.String())
		}
	}
}

// The body check and the Markdown write store nothing, and still take only a credential that may
// write: a request with none is 401, and a read-only personal token is 403 READ_ONLY_TOKEN, while
// a personal token that may write is answered. The table walks hold every other limited token
// (approve-only, results-only, a cut) to its refusal on every row.
func TestTheBodyCheckAndTheMarkdownWriteTakeOnlyACredentialThatMayWrite(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	reader := mintPersonalToken(t, handler, "alice", "reader", []string{model.ScopeRead}).Token
	writer := mintPersonalToken(t, handler, "alice", "writer", []string{model.ScopePerson}).Token
	doc := map[string]any{"type": "doc", "content": []any{
		map[string]any{"type": "paragraph", "content": []any{map[string]any{"type": "text", "text": "Hello."}}},
	}}
	for _, route := range []struct {
		path string
		body map[string]any
	}{
		{"/api/v2/body-checks", map[string]any{"body": "Hello."}},
		{"/api/v2/markdown-writes", map[string]any{"doc": doc}},
	} {
		if response := dispatchRequest(t, handler, http.MethodPost, route.path, route.body, ""); response.Code != http.StatusUnauthorized {
			t.Errorf("POST %s with no credential = %d %s, want 401", route.path, response.Code, response.Body.String())
		}
		response := agentRequest(t, handler, http.MethodPost, route.path, route.body, reader)
		if refusal := decodeBody[refusalAnswer](t, response); response.Code != http.StatusForbidden || refusal.Code != contracts.DispatchReadOnlyToken {
			t.Errorf("POST %s with a read-only token = %d %s, want 403 %s", route.path, response.Code, response.Body.String(), contracts.DispatchReadOnlyToken)
		}
		if response := agentRequest(t, handler, http.MethodPost, route.path, route.body, writer); response.Code != http.StatusOK {
			t.Errorf("POST %s with a token that may write = %d %s, want 200", route.path, response.Code, response.Body.String())
		}
	}
}
