//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode/utf16"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func CommentBodyAnswer(t *testing.T, step string, response *httptest.ResponseRecorder) (conversations.CommentBodyV2ForTest, string, int) {
	t.Helper()
	return CommentBodyAnswerFor(t, step, response, false)
}

func CommentBodyAnswerFor(t *testing.T, step string, response *httptest.ResponseRecorder, write bool) (conversations.CommentBodyV2ForTest, string, int) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: status=%d body=%s", step, response.Code, response.Body.String())
	}
	all := apitest.DecodeBody[map[string]json.RawMessage](t, response)
	want := []string{"blocks", "body", "id", "indexed"}
	if write {
		want = append(want, "write_recipients")
	}
	if keys := slices.Sorted(maps.Keys(all)); !slices.Equal(keys, want) {
		t.Fatalf("%s: the answer holds the members %v, want %v: %s", step, keys, want, response.Body.String())
	}
	members := apitest.DecodeBody[struct {
		Blocks []map[string]json.RawMessage `json:"blocks"`
	}](t, response)
	for index, block := range members.Blocks {
		if keys := slices.Sorted(maps.Keys(block)); !slices.Equal(keys, []string{"from", "id", "text", "to"}) {
			t.Fatalf("%s: block %d holds the members %v, want from, id, text and to: %s", step, index, keys, response.Body.String())
		}
	}
	answer := apitest.DecodeBody[conversations.CommentBodyV2ForTest](t, response)
	units := utf16.Encode([]rune(answer.Body))
	for _, block := range answer.Blocks {
		if block.From < 0 || block.From > block.To || block.To > len(units) || string(utf16.Decode(units[block.From:block.To])) != block.Text {
			t.Fatalf("%s: block %s at %d-%d holds %q, which is not the body's text there: %s", step, block.ID, block.From, block.To, block.Text, response.Body.String())
		}
	}
	etag := response.Header().Get("ETag")
	digits, _, cut := strings.Cut(strings.TrimPrefix(etag, `"`), "-")
	revision, err := strconv.Atoi(digits)
	(*conversations.CommentBodyV2RevisionForTest(&answer)) = revision
	if !cut || err != nil || revision < 0 || etag != conversations.CommentBodyV2EtagForTest(answer) {
		t.Fatalf("%s: ETag %q, want the answer's own strong tag, \"<revision>-<digest>\": %s", step, etag, conversations.CommentBodyV2EtagForTest(answer))
	}
	return answer, etag, revision
}

func CommentBodyRead(t *testing.T, handler http.Handler, id string) (conversations.CommentBodyV2ForTest, string) {
	t.Helper()
	target := "/api/v2/comments/" + id + "/body"
	answer, etag, _ := CommentBodyAnswer(t, "GET "+target, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"))
	return answer, etag
}

func CommentBodyState(t *testing.T, handler http.Handler, database *store.Store, issueKey, id string) string {
	t.Helper()
	stored := ReadThreadComment(t, handler, id)
	layout, revision := apitest.CommentBlockLayout(t, database, id)
	var replaced int
	if err := database.Pool.QueryRow(context.Background(),
		`select count(*) from post_body_history where comment_id = $1`, id).Scan(&replaced); err != nil {
		t.Fatalf("count the bodies the history of comment %s keeps: %v", id, err)
	}
	edits := 0
	for _, event := range apitest.CommentEventTypes(t, handler, issueKey) {
		if event == "comment.edited" {
			edits++
		}
	}
	return fmt.Sprintf("body %q edited at %q; blocks %s at revision %d; %d replaced bodies; %d comment.edited",
		stored.Body, core.DerefForTest(stored.EditedAt), layout, revision, replaced, edits)
}
