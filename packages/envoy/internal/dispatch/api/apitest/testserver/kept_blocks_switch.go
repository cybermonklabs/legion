//go:build testhooks

package testserver

import (
	"net/http"
	"net/url"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

// RequireKeptBlocksAcrossTheSwitch stores a comment, a message and a question with a table right under
// a paragraph, the first two in the blocks that an older release divided such a text into. Each keeps
// its blocks, and a link to one of them its place, while the servers read with the codec on, with the
// Go code again, and with both at one time.
func RequireKeptBlocksAcrossTheSwitch(t *testing.T, on doctext.Codec) {
	t.Helper()
	const lead, last = "See the table 😀:\n| a |\n|---|\n| 1 |", "Done."
	const body = lead + "\n\n" + last
	for name, codec := range map[string]doctext.Codec{"the Go code": doctext.Go(), "the other codec": on} {
		if blocks, err := itemblocks.Split(t.Context(), doctext.NewTexts(codec), body); err != nil || len(blocks) != 3 {
			t.Fatalf("%s divides the text into %+v (%v), want the three blocks that no old release stored", name, blocks, err)
		}
	}
	old, database, _, _, _ := DirectConversationFrom(t, "alice")
	issue := apitest.CreateInteractionIssue(t, old, "TEST", "Stored before the switch", "A spec")
	sent := apitest.PostAgentMessage(t, old, "s1", map[string]any{"body": body, "delivery": "aside"}, "alice")
	if sent.Code != http.StatusCreated {
		t.Fatalf("send a message: status=%d body=%s", sent.Code, sent.Body)
	}
	message := apitest.DecodeBody[model.Message](t, sent).ID
	AwaitIntentsSettled(t, database, message)
	comment := apitest.CreateThreadComment(t, old, issue.Key, map[string]any{"body": body}, "alice").ID
	question := apitest.CreateIssueAsk(t, old, issue.Key, lead)
	items := []struct{ kind, id string }{{"comment", comment}, {"message", message}, {"ask", question}}
	for _, item := range items[:2] {
		for _, write := range []struct {
			statement string
			args      []any
		}{
			{`delete from ` + item.kind + `_blocks where ` + item.kind + `_id = $1 and block_id = 'b3'`, []any{item.id}},
			{`update ` + item.kind + `_blocks set type = 'text', text_sha256 = $2 where ` + item.kind + `_id = $1 and block_id = 'b1'`, []any{item.id, itemblocks.Hash(lead)}},
			{`update ` + item.kind + `_blocks set type = 'text', text_sha256 = $2 where ` + item.kind + `_id = $1 and block_id = 'b2'`, []any{item.id, itemblocks.Hash(last)}},
		} {
			if tag, err := database.Pool.Exec(t.Context(), write.statement, write.args...); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("store the blocks of an older release: %s: %v (%v)", write.statement, tag, err)
			}
		}
	}
	read := func(server http.Handler) []string {
		t.Helper()
		var shown []string
		for _, path := range []string{"/api/v1/comments/" + comment + "/blocks", "/api/v1/messages/" + message + "/blocks"} {
			response := apitest.DispatchRequest(t, server, http.MethodGet, path, nil, "alice")
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body)
			}
			shown = append(shown, apitest.DescribeItemBlocks(apitest.DecodeBody[displaymodel.ItemBlocks](t, response).Blocks))
		}
		for _, block := range []string{"comment/" + comment + "#b-b1", "comment/" + comment + "#b-b2", "ask/" + question + "#b-b1"} {
			link := "dispatch://" + issue.Key + "/" + block
			shown = append(shown, link+" "+apitest.ReadGraph(t, server, url.Values{"to": {link}}).Node.Text)
		}
		return shown
	}
	link := "dispatch://" + issue.Key + "/comment/" + comment + "#b-"
	want := read(old)
	if stored := "b1:text:0-35:1:" + lead + ":" + link + "b1 | b2:text:37-42:1:" + last + ":" + link + "b2"; want[0] != stored {
		t.Fatalf("the blocks before the switch = %q, want %q", want[0], stored)
	}
	serve := func(codec doctext.Codec) http.Handler {
		server, _, _ := NewTestServer(t, TestServerOptions{Store: database, DocumentsTestOptions: apitest.DocumentsTestOptions{Text: codec}})
		return server
	}
	switched, back := serve(on), serve(doctext.Go())
	for _, step := range []struct {
		name    string
		servers []http.Handler
		indexes []doctext.Codec
	}{
		{"with the other codec", []http.Handler{switched}, []doctext.Codec{on}},
		{"with the Go code again", []http.Handler{back}, []doctext.Codec{doctext.Go()}},
		{"with both at one time", []http.Handler{switched, back}, []doctext.Codec{on, doctext.Go(), on}},
	} {
		for _, codec := range step.indexes {
			for _, item := range items {
				owed := apitest.OweBlockGrammar(t, database, item.kind, item.id)
				if done, err := refs.ReindexOwed(t.Context(), database.Pool.Begin, doctext.NewTexts(codec), owed, apitest.TestOrigins); err != nil || !done {
					t.Fatalf("%s: index the %s again = %v (%v), want it done", step.name, item.kind, done, err)
				}
			}
			for _, server := range step.servers {
				if got := read(server); !slices.Equal(got, want) {
					t.Errorf("%s the items read\n%q\nwant what they read before the switch,\n%q", step.name, got, want)
				}
			}
		}
	}
}
