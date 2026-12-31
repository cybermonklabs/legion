package issues

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// SeesTheCheckOf is whether the caller sees the issue of the check that a kept result is of, which can be the parent of
// the issue in the path. A result that doesn't say counts as one that they don't see.
func (s *Server) SeesTheCheckOf(ctx context.Context, stored []byte) (bool, error) {
	var recorded checkResultRecorded
	if json.Unmarshal(stored, &recorded) != nil || recorded.Result.CheckIssueKey == "" {
		return false, nil
	}
	seen, err := core.SeenIssueKeys(ctx, s.Deps.Store.Pool, []string{recorded.Result.CheckIssueKey})
	return len(seen) != 0, err
}

// FindsTheCheckThatStands is whether the check that a result's request names is the same one, or the same refusal, for
// its caller as for a reader who sees every issue. It reads the request's body.
func (s *Server) FindsTheCheckThatStands(r *http.Request) (bool, error) {
	ctx := r.Context()
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return false, fmt.Errorf("read which check a repeated result names: %w", err)
	}
	var input struct {
		Check string `json:"check"`
	}
	if json.Unmarshal(body, &input) != nil || input.Check == "" {
		return true, nil
	}
	project, _, err := s.CallerProject(r)
	if err != nil {
		return false, err
	}
	seen, seenErr := s.ResolveCheckRows(ctx, s.Deps.Store.Pool, r.PathValue("key"), project, input.Check)
	stands, standsErr := s.ResolveCheckRows(core.WithHeldViewer(ctx, *model.ServerViewer), s.Deps.Store.Pool, r.PathValue("key"), "", input.Check)
	for _, err := range []error{seenErr, standsErr} {
		if refusal := (*apicode.Refused)(nil); err != nil && !errors.As(err, &refusal) {
			return false, err
		}
	}
	if seenErr != nil && standsErr != nil {
		return seenErr.Error() == standsErr.Error(), nil
	}
	return seenErr == nil && standsErr == nil && seen.CheckBlockRef == stands.CheckBlockRef, nil
}
