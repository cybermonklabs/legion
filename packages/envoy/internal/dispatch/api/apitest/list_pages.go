//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
)

// ListPage is one page of a list, with each record as the server wrote it.
type ListPage struct {
	Items []json.RawMessage `json:"items"`
	Total int               `json:"total"`
	Next  *string           `json:"next"`
}

// ReadListPage answers the page that request asks for.
func ReadListPage(t *testing.T, handler http.Handler, request *http.Request) ListPage {
	t.Helper()
	page := DecodeBody[ListPage](t, listAnswer(t, handler, request))
	if page.Items == nil {
		t.Fatalf("GET %s answers null for its items", request.URL)
	}
	return page
}

// RequireListPagesTheWhole reads the list at address with pages of one record, of two, of all of them and
// of one more, and requires each time the records that the member named member of the answer at whole holds.
// It answers those records.
func RequireListPagesTheWhole(t *testing.T, handler http.Handler, address, whole, member string, request func(target string) *http.Request) []string {
	t.Helper()
	answer := listAnswer(t, handler, request(whole))
	rows := DecodeBody[map[string]json.RawMessage](t, answer)[member]
	var stored []json.RawMessage
	if err := json.Unmarshal(rows, &stored); err != nil {
		t.Fatalf("%s has no list %s: %v", whole, member, err)
	}
	records := make([]string, len(stored))
	for i, row := range stored {
		records[i] = string(row)
	}
	for _, limit := range slices.Compact([]int{1, 2, max(2, len(records)), len(records) + 1}) {
		if got := pagedRecords(t, handler, limit, address, request); !slices.Equal(got, records) {
			t.Errorf("the pages of %s with limit=%d hold\n%s\nwant\n%s", address, limit, strings.Join(got, "\n"), strings.Join(records, "\n"))
		}
	}
	if count := ReadListPage(t, handler, request(address+"&limit=0")); len(count.Items) != 0 || count.Total != len(records) || count.Next != nil {
		t.Errorf("%s with limit=0 answers %+v, want the total %d alone", address, count, len(records))
	}
	return records
}

func pagedRecords(t *testing.T, handler http.Handler, limit int, address string, request func(target string) *http.Request) []string {
	t.Helper()
	records := []string{}
	target := fmt.Sprintf("%s&limit=%d", address, limit)
	for {
		page := ReadListPage(t, handler, request(target))
		for _, item := range page.Items {
			records = append(records, string(item))
		}
		if page.Next == nil {
			if len(records) != page.Total {
				t.Errorf("the pages of %s hold %d records, and the total is %d", address, len(records), page.Total)
			}
			return records
		}
		if len(page.Items) != limit {
			t.Fatalf("%s holds %d records and names a next page, want %d on each page but the last", target, len(page.Items), limit)
		}
		if *page.Next == target {
			t.Fatalf("%s names itself as its next page", target)
		}
		target = *page.Next
	}
}

func listAnswer(t *testing.T, handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	t.Helper()
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s, want 200", request.URL, response.Code, response.Body)
	}
	return response
}
