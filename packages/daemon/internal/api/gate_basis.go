package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

func artifactVersionFields(artifact string, version int) []slog.Attr {
	return []slog.Attr{slog.String("artifact", artifact), slog.Int("version", version)}
}

func (s *server) refuseDispatchRead(w http.ResponseWriter, r *http.Request, what, operation string, err error, fields ...slog.Attr) {
	s.refuseDispatchReadDetail(w, r, what, operation, dispatch.ReadFailureDetail(err), fields...)
}

func (s *server) refuseDispatchReadDetail(w http.ResponseWriter, r *http.Request, what, operation, detail string, fields ...slog.Attr) {
	s.log.LogAttrs(r.Context(), slog.LevelWarn, "api: Dispatch read failed",
		append([]slog.Attr{slog.String("operation", operation), slog.String("read", what), slog.String("cause", detail)}, fields...)...)
	s.writeFailure(w, r, http.StatusBadGateway, "DISPATCH_FAILED", fmt.Sprintf("Dispatch read of %s failed (%s); retry %s", what, detail, operation))
}

func registrationIssueReadError(issue dispatch.Issue, path string) error {
	switch {
	case !claim.IsIssueKey(issue.Key):
		return dispatch.InvalidRead(path, "the issue row contains an invalid issue key")
	case issue.Parent != nil && *issue.Parent != "" && !claim.IsIssueKey(*issue.Parent):
		return dispatch.InvalidRead(path, "the issue row contains an invalid parent issue key")
	case issue.PrimaryArtifactID != "" && !validUUID(issue.PrimaryArtifactID):
		return dispatch.InvalidRead(path, "the issue row contains an invalid primary artifact ID")
	case issue.VerificationArtifactID != "" && !validUUID(issue.VerificationArtifactID):
		return dispatch.InvalidRead(path, "the issue row contains an invalid verification artifact ID")
	}
	return nil
}

func (s *server) registrationApproval(ctx context.Context, artifactID string) (dispatch.Approval, error) {
	approval, err := s.dispatch.Approval(ctx, artifactID)
	if err == nil && approval.IssueKey != "" && !claim.IsIssueKey(approval.IssueKey) {
		return dispatch.Approval{}, dispatch.InvalidRead(dispatch.ArtifactPath(artifactID), "the approval contains an invalid issue key")
	}
	return approval, err
}
