package api

import (
	"cmp"
	"fmt"
	"net/http"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

func (s *server) planVerificationBranches(w http.ResponseWriter, r *http.Request, issue string) ([]plan.CheckBranches, bool) {
	ctx := r.Context()
	artifacts, err := s.dispatch.Artifacts(ctx, issue)
	if err != nil {
		s.refuseDispatchRead(w, r, "the Verification document of "+issue, registerPlanRoute)
		return nil, false
	}
	for _, artifact := range artifacts {
		if !artifact.Document() || artifact.Role != dispatch.ArtifactRoleVerification || artifact.LatestVersion < 1 {
			continue
		}
		approved, _, err := s.dispatch.ApprovedVersionBefore(ctx, artifact.ID, artifact.LatestVersion+1)
		if err != nil {
			s.refuseDispatchRead(w, r, "the approvals of "+artifact.ID, registerPlanRoute)
			return nil, false
		}
		version := cmp.Or(approved, artifact.LatestVersion)
		checks, err := intake.ReadVerificationBranches(ctx, s.dispatch, issue, artifact.ID, version)
		if err != nil {
			s.refuseDispatchRead(w, r, fmt.Sprintf("%s at version %d", artifact.ID, version), registerPlanRoute)
			return nil, false
		}
		return checks, true
	}
	return nil, true
}
