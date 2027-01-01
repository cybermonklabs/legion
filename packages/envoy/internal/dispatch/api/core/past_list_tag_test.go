package core

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

func TestTheTagOfAPastListNamesTheBodyThatIsSent(t *testing.T) {
	t.Parallel()
	const whole = `[{"id":1,"payload":{"body":"Held.","deleted_at":null}}]` + "\n"
	const without = `[{"id":1,"payload":{"deleted_at":null}}]` + "\n"
	read := func(etag string, leftOut ...string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/CORE-1/events", nil)
		if etag != "" {
			request.Header.Set("If-None-Match", etag)
		}
		response := httptest.NewRecorder()
		answer := &PastAnswer{
			ResponseWriter: response, Route: "GET /api/v1/issues/{key}/events", Absent: []asof.AbsentField{{Pointer: "/*/payload/body"}},
			Cut: asof.CutAt(time.Date(2026, time.November, 10, 9, 0, 0, 0, time.UTC)), Misnamed: func(_, problem string) { t.Error(problem) },
		}
		answer.Serve(request, func(w http.ResponseWriter, r *http.Request) {
			asof.LeaveOut(r.Context(), leftOut...)
			(&Server{}).WritePastListAnswer(w, r, answer.Cut, ListAnswerBytes(whole), false)
		})
		return response
	}
	first := read("")
	if first.Code != http.StatusOK || first.Body.String() != whole {
		t.Fatalf("the first read: %d %s, want 200 with the whole list", first.Code, first.Body.String())
	}
	second := read(first.Header().Get("ETag"), "/0/payload/body")
	if second.Code != http.StatusOK || second.Body.String() != without {
		t.Fatalf("the read that leaves out a member, with the ETag of the whole list: %d %q, want 200 with %q", second.Code, second.Body.String(), without)
	}
	if same := read(second.Header().Get("ETag"), "/0/payload/body"); same.Code != http.StatusNotModified {
		t.Errorf("the same read with its own ETag: %d %q, want 304", same.Code, same.Body.String())
	}
	if again := read(second.Header().Get("ETag")); again.Code != http.StatusOK || again.Body.String() != whole {
		t.Errorf("the whole list with the ETag of the shorter one: %d %q, want 200 with the whole list", again.Code, again.Body.String())
	}
}
