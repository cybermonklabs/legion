package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

func (s *server) authorizeStoredDeploy(w http.ResponseWriter, r *http.Request, status int, body []byte) bool {
	if status < 200 || status > 299 {
		return true
	}
	var saved deployResponse
	if err := json.Unmarshal(body, &saved); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read a saved deploy answer: %w", err))
		return false
	}
	return s.admitSavedDeploy(w, r, saved.Deploy)
}

func (s *server) authorizeStoredDeployV2(w http.ResponseWriter, r *http.Request, status int, body []byte) bool {
	if status < 200 || status > 299 {
		return true
	}
	var saved displaymodel.Deploy
	if err := json.Unmarshal(body, &saved); err != nil {
		s.writeHandlerError(w, r, fmt.Errorf("read a saved deploy answer: %w", err))
		return false
	}
	return s.admitSavedDeploy(w, r, saved)
}

func (s *server) admitSavedDeploy(w http.ResponseWriter, r *http.Request, deploy displaymodel.Deploy) bool {
	if actor, _, err := s.optionalActor(r); err == nil && s.deps.DeployRecorderRows.allows(actor, deploy.Repo, deploy.Program) {
		return true
	}
	admitted, err := s.deployAdmitted(r.Context(), deploy.ID)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	if !admitted {
		s.writeKeyedPathMissing(w, r)
		return false
	}
	return true
}

func (s *server) hidesDeploy(ctx context.Context, id int64) (bool, error) {
	if !viewerHidesRows(ctx) {
		noteRefusalItem(ctx, refusalItem{Table: "deploys", ID: strconv.FormatInt(id, 10)})
		return false, nil
	}
	admitted, err := s.deployAdmitted(ctx, id)
	if err != nil {
		return false, err
	}
	if admitted {
		noteRefusalItem(ctx, refusalItem{Table: "deploys", ID: strconv.FormatInt(id, 10)})
	}
	return !admitted, nil
}

func (s *server) deployAdmitted(ctx context.Context, id int64) (bool, error) {
	ctx, tx, viewer, err := s.beginItemRead(ctx)
	if err != nil {
		return false, err
	}
	defer tx.Rollback(ctx)
	admitted, err := s.admittedDeploys(ctx, tx, viewer, []int64{id})
	if err != nil {
		return false, err
	}
	return admitted[id], nil
}
