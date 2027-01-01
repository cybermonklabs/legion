//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
)

// MyThreadsV2 is a page of GET /api/v2/me/threads. It has no total of the dismissed threads.
type MyThreadsV2 struct {
	core.LogPage[displaymodel.MyReplyRow]
	AsOf time.Time `json:"as_of"`
}

func GetMyThreadsV2(t *testing.T, handler http.Handler, login, query string) MyThreadsV2 {
	t.Helper()
	response := DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/threads"+query, nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("list my threads%s: status=%d body=%s", query, response.Code, response.Body.String())
	}
	return DecodeBody[MyThreadsV2](t, response)
}

func ThreadRowV2(t *testing.T, page MyThreadsV2, threadID string) displaymodel.MyReplyRow {
	t.Helper()
	for _, row := range page.Items {
		if row.ThreadID == threadID {
			return row
		}
	}
	t.Fatalf("thread %s is not on the page: %#v", threadID, page.Items)
	return displaymodel.MyReplyRow{}
}

func ThreadsTotalV2(t *testing.T, page MyThreadsV2) int {
	t.Helper()
	if page.Total == nil {
		t.Fatalf("the page has no total: %#v", page)
	}
	return *page.Total
}

func ListsThreadV2(page MyThreadsV2, threadID string) bool {
	return slices.ContainsFunc(page.Items, func(row displaymodel.MyReplyRow) bool { return row.ThreadID == threadID })
}

// ThreadsInStateV2 lists, by id, the threads of both kinds in one state. It fails where they are more
// than the largest page holds.
func ThreadsInStateV2(t *testing.T, handler http.Handler, login, state string) []string {
	t.Helper()
	page := GetMyThreadsV2(t, handler, login, "?kind=reply,agent&limit=200&state="+state)
	if len(page.Items) == page.Limit {
		t.Fatalf("%s has a full page of %d threads in state=%s, so there can be more", login, page.Limit, state)
	}
	threads := []string{}
	for _, row := range page.Items {
		threads = append(threads, row.ThreadID)
	}
	slices.Sort(threads)
	return threads
}

func UnreadThreadsV2(t *testing.T, handler http.Handler, login string) []string {
	t.Helper()
	return ThreadsInStateV2(t, handler, login, "unread")
}

// MarkedV2 names the target of a mark: a thread, or the message that an agent's thread starts with.
type MarkedV2 struct{ Kind, ID string }

func ThreadV2(id string) MarkedV2 { return MarkedV2{Kind: "thread", ID: id} }

func MessageV2(id string) MarkedV2 { return MarkedV2{Kind: "message", ID: id} }

func PatchMarksV2(t *testing.T, handler http.Handler, login string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks", body, login)
}

func MarksUpdatedV2(t *testing.T, response *httptest.ResponseRecorder) int {
	t.Helper()
	return DecodeBody[struct {
		Updated int `json:"updated"`
	}](t, response).Updated
}

func RestoreV2(t *testing.T, handler http.Handler, login string, marked ...MarkedV2) int {
	t.Helper()
	items := make([]map[string]any, len(marked))
	for index, mark := range marked {
		items[index] = map[string]any{"kind": mark.Kind, "id": mark.ID, "dismissed": false}
	}
	return updateMarksV2(t, handler, login, map[string]any{"items": items})
}

// SetThroughV2 is the body that sets member, read_through or dismissed_through, to at on each thread
// that filter keeps.
func SetThroughV2(member string, at time.Time, filter map[string]any) map[string]any {
	return filteredMarksV2(filter, map[string]any{member: at.UTC().Format(time.RFC3339Nano)})
}

func filteredMarksV2(filter, set map[string]any) map[string]any {
	if filter == nil {
		filter = map[string]any{}
	}
	return map[string]any{"filter": filter, "set": set}
}

func ReadThroughV2(t *testing.T, handler http.Handler, login string, at time.Time, filter map[string]any) int {
	t.Helper()
	return updateMarksV2(t, handler, login, SetThroughV2("read_through", at, filter))
}

func DismissThroughV2(t *testing.T, handler http.Handler, login string, at time.Time, filter map[string]any) int {
	t.Helper()
	return updateMarksV2(t, handler, login, SetThroughV2("dismissed_through", at, filter))
}

func RestoreThroughV2(t *testing.T, handler http.Handler, login string, at time.Time, filter map[string]any) int {
	t.Helper()
	return updateMarksV2(t, handler, login, filteredMarksV2(filter, map[string]any{
		"dismissed_through": at.UTC().Format(time.RFC3339Nano), "dismissed": false,
	}))
}

func updateMarksV2(t *testing.T, handler http.Handler, login string, body map[string]any) int {
	t.Helper()
	response := PatchMarksV2(t, handler, login, body)
	if response.Code != http.StatusOK {
		t.Fatalf("%#v: status=%d body=%s", body, response.Code, response.Body.String())
	}
	return MarksUpdatedV2(t, response)
}

func MarkThreadReadV2(t *testing.T, handler http.Handler, login, threadID string, through time.Time) *httptest.ResponseRecorder {
	t.Helper()
	return DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/marks/thread/"+threadID, map[string]string{
		"read_through": through.UTC().Format(time.RFC3339Nano),
	}, login)
}
