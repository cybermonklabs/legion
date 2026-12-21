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
		return s.verificationBranches(w, r, issue, artifact.ID, cmp.Or(approved, artifact.LatestVersion), registerPlanRoute)
	}
	return nil, true
}

func (s *server) verificationBranches(w http.ResponseWriter, r *http.Request, issue, artifact string, version int, operation string) ([]plan.CheckBranches, bool) {
	checks, err := intake.ReadVerificationBranches(r.Context(), s.dispatch, issue, artifact, version)
	if err != nil {
		s.refuseDispatchRead(w, r, fmt.Sprintf("%s at version %d", artifact, version), operation)
		return nil, false
	}
	return checks, true
}
