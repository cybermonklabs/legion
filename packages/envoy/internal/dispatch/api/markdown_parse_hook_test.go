package api

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// markdownParseHookPaths are the parse hook's two paths, its /api/v1 declaration and the
// /api/v2/_test path the router serves it at too.
var markdownParseHookPaths = []string{"/api/v1/markdown/_test/parse", "/api/v2/_test/markdown/parse"}

// The parse hook answers the tree the server's parse makes of a text before an upload takes
// anything off it: an anchor span reads as the comment mark it is, which an upload strips. The text
// is read with line feeds alone, as an upload reads it, so an ask block written with CRLF line
// endings, which an upload takes, is an ask block here too, whether its question is one line or
// two, and the CRLF inside a question reads as a space with no carriage return left in the text. A
// text the parse refuses is refused as an upload of it is, in status and code.
func TestTheParseHookAnswersTheParseBeforeTheUploadStripsIt(t *testing.T) {
	t.Parallel()
	handler, _ := newTestHandlerWithTestHooks(t)
	const anchored = "before <span data-proof=\"comment\" data-id=\"c1\" data-by=\"user:alice\">marked</span> after\n"
	const crlfAsk = ":::ask{urgency=\"med\"}\r\nWhich\r\ntransport?\r\n\r\n- REST: own\r\n- gRPC: streaming\r\n:::\r\n"
	const crlfOneLineAsk = ":::ask{urgency=\"med\"}\r\nWhich transport?\r\n\r\n- REST: own\r\n- gRPC: streaming\r\n:::\r\n"
	const refused = "<div>\nblock HTML\n</div>\n"
	upload := dispatchRequest(t, handler, http.MethodPost, "/api/v1/markdown/round-trip", map[string]any{"markdown": refused}, "alice")
	uploadRefusal := decodeBody[apiErrorBody](t, upload)
	if upload.Code != http.StatusBadRequest || uploadRefusal.Code != "INVALID_MARKDOWN" {
		t.Fatalf("the upload's round trip of block HTML = %d %+v, want 400 INVALID_MARKDOWN", upload.Code, uploadRefusal)
	}
	for _, markdown := range []string{crlfAsk, crlfOneLineAsk} {
		if taken := dispatchRequest(t, handler, http.MethodPost, "/api/v1/markdown/round-trip", map[string]any{"markdown": markdown}, "alice"); taken.Code != http.StatusOK {
			t.Fatalf("the upload's round trip of the CRLF ask block %q = %d %s, want 200", markdown, taken.Code, taken.Body.String())
		}
	}
	parse := func(t *testing.T, path, markdown string) *pmdoc.Node {
		t.Helper()
		parsed := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"markdown": markdown}, "alice")
		if parsed.Code != http.StatusOK {
			t.Fatalf("the hook of %q = %d %s, want 200", markdown, parsed.Code, parsed.Body.String())
		}
		answer := decodeBody[struct {
			Doc json.RawMessage `json:"doc"`
		}](t, parsed)
		doc, err := pmdoc.FromJSON(answer.Doc)
		if err != nil {
			t.Fatalf("the hook's doc %s is no tree of the schema: %v", answer.Doc, err)
		}
		return doc
	}
	for _, path := range markdownParseHookPaths {
		t.Run(path, func(t *testing.T) {
			if _, quote, found := pmdoc.FindMark(parse(t, path, anchored), "proofComment", "c1"); !found || quote != "marked" {
				t.Errorf("the hook's doc holds proofComment c1 %t over %q, want it over \"marked\": the anchor span was stripped", found, quote)
			}
			ask := parse(t, path, crlfAsk)
			if len(ask.Children) != 1 || ask.Children[0].Type != "ask" {
				t.Errorf("the hook read the CRLF ask block as %+v, want one ask block", ask.Children)
			} else if blocks := ask.Children[0].Children; len(blocks) == 0 || len(blocks[0].Children) != 1 || blocks[0].Children[0].Text != "Which transport?" {
				t.Errorf("the hook read the CRLF ask block's blocks as %+v, want a question of the text \"Which transport?\"", blocks)
			}
			if ask := parse(t, path, crlfOneLineAsk); len(ask.Children) != 1 || ask.Children[0].Type != "ask" {
				t.Errorf("the hook read the CRLF ask block of a one-line question as %+v, want one ask block", ask.Children)
			}

			refusal := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"markdown": refused}, "alice")
			if got := decodeBody[apiErrorBody](t, refusal); refusal.Code != upload.Code || got.Code != uploadRefusal.Code {
				t.Errorf("the hook refused block HTML %d %s, want the upload's %d %s", refusal.Code, got.Code, upload.Code, uploadRefusal.Code)
			}

			unauthenticated := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"markdown": anchored}, "")
			if unauthenticated.Code != http.StatusUnauthorized {
				t.Errorf("no credential = %d %s, want 401", unauthenticated.Code, unauthenticated.Body.String())
			}
		})
	}
}

// The parse hook reads no record, but a server without test hooks mounts neither path.
func TestTheParseHookIsAbsentWithoutTestHooks(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	for _, path := range markdownParseHookPaths {
		if response := dispatchRequest(t, handler, http.MethodPost, path, map[string]any{"markdown": "x\n"}, "alice"); response.Code != http.StatusNotFound {
			t.Errorf("%s without test hooks = %d %s, want 404", path, response.Code, response.Body.String())
		}
	}
}
