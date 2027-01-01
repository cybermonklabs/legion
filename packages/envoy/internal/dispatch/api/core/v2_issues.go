package core

import (
	"net/http"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/workflowstore"
)

func MissingResultV2(id string) error {
	return Errorf(apicode.ResultNotFound, "no check result has the id %s", id)
}

func (s *Server) RequireResultV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.RequireReadV2(w, r, id, MissingResultV2(id), ProjectPathResultForAPI)
}

func PlanHeld(sent PlanRecordInput, stored workflowstore.Plan) PlanRecordInput {
	held := sent
	if sent.Generation != nil {
		held.Generation = &stored.Generation
	}
	if sent.Source != nil {
		held.Source = &stored.Source
	}
	if sent.PlanGroup != "" {
		held.PlanGroup = stored.Group
	}
	if sent.ProductionCheckRole != nil {
		held.ProductionCheckRole = &stored.ProductionCheckRole
	}
	var document workflowstore.PlanDocument
	if stored.Document != nil {
		document = *stored.Document
	}
	if sent.ArtifactID != nil && *sent.ArtifactID != "" {
		held.ArtifactID = &document.ArtifactID
	}
	if sent.Version != nil && *sent.Version != 0 {
		held.Version = &document.Version
	}
	if sent.Tasks != nil {
		held.Tasks = make([]report.PlanTaskInput, len(stored.Tasks))
		for index, task := range stored.Tasks {
			held.Tasks[index] = planTaskInputOf(task)
		}
	}
	return held
}
