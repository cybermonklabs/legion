package dispatch

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
)

func TestEventsPageReadsCoverageWithoutChangingTheVisibleCursor(t *testing.T) {
	const visible = `[{"seq":8,"type":"issue.updated","issue_key":"LEGION-1"}]`
	for _, tc := range []struct {
		name    string
		headers []string
		body    string
		last    int64
		covered int64
		invalid bool
	}{
		{name: "old server", body: visible, last: 8},
		{name: "hidden tail", headers: []string{"9"}, body: visible, last: 8, covered: 9},
		{name: "only a hidden event", headers: []string{"8"}, body: `[]`, last: 7, covered: 8},
		{name: "no next revision", headers: []string{"7"}, body: `[]`, last: 7, covered: 7},
		{name: "bound behind a visible event", headers: []string{"7"}, body: visible, invalid: true},
		{name: "bound exceeds the page limit", headers: []string{"208"}, body: visible, invalid: true},
		{name: "empty header", headers: []string{""}, body: visible, invalid: true},
		{name: "duplicate headers", headers: []string{"8", "9"}, body: visible, invalid: true},
		{name: "null body", headers: []string{"9"}, body: `null`, invalid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/issues/LEGION-1/events" || r.URL.Query().Get("after") != "7" ||
					r.URL.Query().Get("limit") != "200" || r.URL.Query().Get("coverage") != "1" {
					t.Errorf("history request = %s %s", r.Method, r.URL)
				}
				for _, header := range tc.headers {
					w.Header().Add("Dispatch-Events-Covered-Through", header)
				}
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			page, err := New(server.URL, dispatchtest.Contract, BearerTransport(dispatchToken, nil)).EventsPage(t.Context(), "LEGION-1", 7)
			if tc.invalid {
				if err == nil || !strings.Contains(err.Error(), "event coverage header does not match the page") {
					t.Fatalf("invalid coverage returned %+v, %v", page, err)
				}
				return
			}
			if err != nil || page.Last != tc.last || page.More ||
				tc.covered == 0 && page.CoveredThrough != nil ||
				tc.covered != 0 && (page.CoveredThrough == nil || *page.CoveredThrough != tc.covered) {
				t.Fatalf("page = %+v, %v, want last %d and coverage %d", page, err, tc.last, tc.covered)
			}
		})
	}
}
