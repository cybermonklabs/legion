package humaserve_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/humaserve"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// TestAFlushSendsNothingOfAHeldAnswer: a flush inside a write whose recipients are named would send a 200
// before the write's own status.
func TestAFlushSendsNothingOfAHeldAnswer(t *testing.T) {
	t.Parallel()
	facts := declared[struct{}](routing.Policy{Versions: routing.OnlyV2}, http.MethodPost, "/things")
	route, _ := humaserve.RouteAt(facts, core.ApiV2)
	answer := httptest.NewRecorder()
	humaserve.Handler(route, facts, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Errorf("the flush gave %v, want none", err)
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusCreated)
		io.WriteString(w, `{"name":"red"}`)
	}))(answer, httptest.NewRequest(http.MethodPost, "/api/v2/things", nil))
	if answer.Flushed || answer.Code != http.StatusCreated || strings.TrimSpace(answer.Body.String()) != `{"name":"red"}` {
		t.Errorf("the write answered %d %s, flushed: %t, want 201 and its body, sent once", answer.Code, answer.Body, answer.Flushed)
	}
}
