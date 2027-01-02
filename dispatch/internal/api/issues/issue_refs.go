package issues

import (
	"net/http"

	"context"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/issues/issuekit"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"slices"
)

func (s *Server) resolveIssue(w http.ResponseWriter, r *http.Request) {
	key, err := s.ResolveSeenIssueRef(r.Context(), r.URL.Query().Get("ref"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, issuekit.IssueRefResolved{Key: key})
}

// ResolveSeenIssueRef is ResolveIssueRef among the issues the context's viewer sees.
func (s *Server) ResolveSeenIssueRef(ctx context.Context, ref string) (string, error) {
	keys, err := s.IssueRefKeys(ctx, ref)
	if err != nil {
		return "", err
	}
	return issuekit.OneIssueRefKey(ref, keys)
}

func (s *Server) IssueRefKeys(ctx context.Context, ref string) ([]string, error) {
	keys, err := issuekit.IssueRefKeysOn(ctx, s.Deps.Store.Pool, ref)
	if err != nil {
		return nil, err
	}
	seen := core.IssueKeySeen(ctx)
	return slices.DeleteFunc(keys, func(key string) bool { return !seen(key) }), nil
}
