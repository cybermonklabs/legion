//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// DecodeThread decodes an answer that carries its root's own fields beside replies, where post
// gives the field of Read that holds the root.
func DecodeThread[Read any](t testing.TB, body []byte, post func(*Read) any) Read {
	t.Helper()
	var read Read
	for _, target := range []any{&read, post(&read)} {
		if err := json.Unmarshal(body, target); err != nil {
			t.Fatalf("decode the thread %s: %v", body, err)
		}
	}
	return read
}

func ReadWholeList[Item any](t testing.TB, handler http.Handler, target, login string) []Item {
	t.Helper()
	items := []Item{}
	for {
		path := WithQuery(target, fmt.Sprintf("limit=200&offset=%d", len(items)))
		response := DispatchRequest(t, handler, http.MethodGet, path, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: status=%d body=%s", path, login, response.Code, response.Body.String())
		}
		page := DecodeBody[core.Page[Item]](t, response)
		items = append(items, page.Items...)
		if len(items) == page.Total {
			return items
		}
		if len(page.Items) == 0 || len(items) > page.Total {
			t.Fatalf("GET %s: %d items read of a total of %d", path, len(items), page.Total)
		}
	}
}

func ListIssueComments(t testing.TB, handler http.Handler, issueKey string) []model.Comment {
	t.Helper()
	return ReadWholeList[model.Comment](t, handler, "/api/v2/issues/"+issueKey+"/comments", "alice")
}
