package issues

import (
	"net/http"

	"context"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/text"
	"strings"
)

func (s *Server) resolveIssue(w http.ResponseWriter, r *http.Request) {
	key, err := issuekit.Of(s.Server).ResolveIssueRef(r.Context(), r.URL.Query().Get("ref"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, issuekit.IssueRefResolved{Key: key})
}

func (s *Server) IssueRefKeys(ctx context.Context, ref string) ([]string, error) {
	return issuekit.IssueRefKeysOn(ctx, s.Deps.Store.Pool, ref)
}

func validateIssueRef(ref string) error {
	ref = strings.TrimSpace(ref)
	if text.IsIssueKey(ref) {
		return nil
	}
	_, _, err := issuekit.ExternalRef(ref)
	return err
}
