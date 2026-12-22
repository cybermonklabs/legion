package api

import (
	"net/http"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

var _ = declareRoute(routeDecl{
	Method:      http.MethodPost,
	Pattern:     "/api/v1/results/_test/history-fill",
	Auth:        authAny,
	Description: "Test hook: run one batch of the existing results history fill in this Dispatch process.",
	Handler:     (*server).fillResultsHistoryHook,
	TestHook:    true,
	WriteClass:  scopeDeployment,
	Shape:       routeShape{Status: http.StatusOK, Response: resultsHistoryFillHookAnswer{}},
})

type resultsHistoryFillHookAnswer struct {
	Completed int    `json:"completed"`
	Exhausted bool   `json:"exhausted"`
	Phase     string `json:"phase"`
	Error     string `json:"error,omitempty"`
}

func (s *server) fillResultsHistoryHook(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	limit := 24
	if raw := r.URL.Query().Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > 240 {
			http.Error(w, "limit must be between 1 and 240", http.StatusBadRequest)
			return
		}
		limit = parsed
	}
	ctx := delivery.WithReadID(r.Context(), accesslog.LogID(r.Context()))
	result, err := delivery.FillResultsHistory(ctx, s.deps.Store.Pool, s.deps.GitHub, s.deps.Events,
		s.deps.Attributor, s.resultsNow().Add(-30*24*time.Hour), limit, s.gitHubDeadline())
	answer := resultsHistoryFillHookAnswer{Completed: result.Completed, Exhausted: result.Exhausted, Phase: result.Phase}
	if err != nil {
		answer.Error = err.Error()
	}
	WriteJSON(w, http.StatusOK, answer)
}
