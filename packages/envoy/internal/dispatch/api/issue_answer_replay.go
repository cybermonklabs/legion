package api

import (
	"encoding/json"
	"fmt"

	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func (s *server) authorizeStoredIssueCreate(w http.ResponseWriter, r *http.Request, body []byte) bool {
	var issue struct {
		Key string `json:"key"`
	}
	if err := json.Unmarshal(body, &issue); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if issue.Key == "" {
		s.WriteHandlerError(w, r, fmt.Errorf("read a kept issue create: answer has no issue key"))
		return false
	}
	viewer, err := s.CallerViewer(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	readable, err := core.ReadsEveryIssue(r.Context(), s.Deps.Store.Pool, viewer, []string{issue.Key})
	if err == nil && !readable {
		err = pgx.ErrNoRows
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}
