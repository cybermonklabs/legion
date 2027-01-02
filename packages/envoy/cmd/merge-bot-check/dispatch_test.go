package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strconv"
	"testing"
)

// serveList answers r with one page of rows as Dispatch answers a list under /api/internal. A page
// holds two rows, fewer than any limit asks for, so a reader has every row only when it follows next.
func serveList(t *testing.T, w http.ResponseWriter, r *http.Request, rows any) {
	t.Helper()
	raw, err := json.Marshal(rows)
	if err != nil {
		t.Errorf("the rows of %s: %v", r.URL, err)
		return
	}
	items := []json.RawMessage{}
	if err := json.Unmarshal(raw, &items); err != nil {
		t.Errorf("the rows of %s are no list: %v", r.URL, err)
		return
	}
	query := r.URL.Query()
	if query.Get("limit") != dispatchPage {
		t.Errorf("%s asks for no page of %s rows", r.URL, dispatchPage)
	}
	from := 0
	if token := query.Get("page_token"); token != "" {
		if from, err = strconv.Atoi(token); err != nil {
			t.Errorf("%s names a page that no answer gave", r.URL)
			return
		}
	}
	to := min(from+2, len(items))
	page := map[string]any{"items": items[from:to], "total": len(items), "next": nil}
	if to < len(items) {
		query.Set("page_token", strconv.Itoa(to))
		page["next"] = r.URL.Path + "?" + query.Encode()
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(page)
}

func TestDispatchGetNamesTheReadByItsPath(t *testing.T) {
	t.Parallel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if query := r.URL.Query(); r.URL.Path != "/api/internal/merge-bot/journal" || query.Get("repo") != "acme/widgets" || query.Get("day") != "2026-12-07" {
			t.Errorf("unexpected request %s", r.URL)
		}
		switch r.Header.Get("Authorization") {
		case "Bearer refused":
			http.Error(w, "forbidden", http.StatusForbidden)
		case "Bearer garbled":
			_, _ = w.Write([]byte("{"))
		case "Bearer good":
			serveList(t, w, r, []any{})
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	for _, tc := range []struct{ name, url, token, want string }{
		{"no URL", "", "", "DISPATCH_URL is unset for merge-bot/journal"},
		{"absent", server.URL, "", "Dispatch merge-bot/journal: HTTP 404"},
		{"refused", server.URL, "refused", "Dispatch merge-bot/journal: HTTP 403"},
		{"not JSON", server.URL, "garbled", "Dispatch merge-bot/journal: invalid JSON"},
		{"answered", server.URL, "good", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &apiClient{http: server.Client(), dispatch: tc.url, dispatchToken: tc.token}
			var journal struct {
				Entries []writerJournalRow `json:"entries"`
			}
			err := c.dispatchGet(t.Context(), "journal", "acme/widgets", "2026-12-07", &journal)
			if got := errorText(err); got != tc.want {
				t.Errorf("error %q, want %q", got, tc.want)
			}
		})
	}
}

func TestDispatchRowsReadsEveryPageOrNone(t *testing.T) {
	t.Parallel()
	const first = `{"items":[1],"total":2,"next":"/api/internal/workflow-changes?day=2026-12-07&limit=200&page_token=b"}`
	for _, tc := range []struct {
		name  string
		pages map[string]string
		rows  []json.RawMessage
		want  string
	}{
		{"two pages", map[string]string{"": first, "b": `{"items":[2],"total":2,"next":null}`}, []json.RawMessage{[]byte("1"), []byte("2")}, ""},
		{"no row", map[string]string{"": `{"items":[],"total":0,"next":null}`}, []json.RawMessage{}, ""},
		{"a row that left the day between two pages", map[string]string{"": first, "b": `{"items":[],"total":1,"next":null}`}, []json.RawMessage{[]byte("1")}, ""},
		{"a row that came before the page already read", map[string]string{"": first, "b": `{"items":[2],"total":3,"next":null}`}, nil, "Dispatch workflow-changes: the pages hold 2 of 3 rows"},
		{"a later page without its list", map[string]string{"": first, "b": `{"total":2,"next":null}`}, nil, "Dispatch workflow-changes: the answer holds no items list"},
		{"a page that names itself as the next", map[string]string{"": first, "b": first}, nil, `Dispatch workflow-changes: no page follows "/api/internal/workflow-changes?day=2026-12-07&limit=200&page_token=b"`},
		{"a next page of another list", map[string]string{"": `{"items":[1],"total":2,"next":"/api/v2/events?page_token=b"}`}, nil, `Dispatch workflow-changes: no page follows "/api/v2/events?page_token=b"`},
		{"an answer in the form of /api/v2", map[string]string{"": `{"changes":[]}`}, nil, "Dispatch workflow-changes: the answer holds no items list"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				query := r.URL.Query()
				if r.URL.Path != "/api/internal/workflow-changes" || query.Get("day") != "2026-12-07" || query.Get("limit") != dispatchPage {
					t.Errorf("unexpected request %s", r.URL)
				}
				_, _ = w.Write([]byte(tc.pages[query.Get("page_token")]))
			}))
			t.Cleanup(server.Close)
			c := &apiClient{http: server.Client(), dispatch: server.URL}
			query := url.Values{"day": {"2026-12-07"}}
			rows, err := c.dispatchRows(t.Context(), "workflow-changes", query)
			if got := errorText(err); got != tc.want || !reflect.DeepEqual(rows, tc.rows) {
				t.Errorf("read %s and the error %q, want %s and %q", rows, got, tc.rows, tc.want)
			}
			if len(query) != 1 {
				t.Errorf("the read changed its caller's query to %v", query)
			}
		})
	}
}

func errorText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
