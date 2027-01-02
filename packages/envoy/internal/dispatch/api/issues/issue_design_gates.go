package issues

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
)

type issueDesignGateInput struct {
	// kept for one release: steps-write-admits
	Step       string `json:"step" enum:"decisions,criteria,spec" required:"true"`
	ArtifactID string `json:"artifact_id" required:"true"`
	Holds      *bool  `json:"holds"`
}

func gatesOpenSent(raw json.RawMessage) (open *bool, sent bool, err error) {
	return apiform.TriState(raw, nil, func(raw json.RawMessage) (*bool, error) {
		var open bool
		err := json.Unmarshal(raw, &open)
		return &open, err
	})
}

func refuseDesignGateWriter(ctx context.Context, q core.Queryer, writer core.IssueWriter, key string) error {
	defer core.AuthTimeOf(ctx).Span()()
	var project string
	if err := q.QueryRow(ctx, `select project_key from issues where key = $1`, key).Scan(&project); err != nil {
		return core.IssueNotFoundOf(err, key)
	}
	if writer.ProvesProjectDaemon(project) {
		return nil
	}
	return core.Errorf(apicode.StepWriter,
		"only the Legion daemon of project %s writes the design gates of %s and whether they are open: session %s, on its own broker token that names the project and holds %s",
		project, key, core.LegionDaemonSessionPrefix+project, model.ScopeLegionStatus)
}

func (s *Server) repeatsDesignGates(w http.ResponseWriter, r *http.Request) bool {
	writer, err := s.RequestWriter(r, core.V2Body[PatchIssueV2Input](r).Actor)
	if err == nil {
		err = refuseDesignGateWriter(r.Context(), s.Deps.Store.Pool, writer, r.PathValue("key"))
	}
	if err != nil {
		s.WriteHandlerError(&core.ReplayedRefusal{ResponseWriter: w}, r, err)
		return false
	}
	return true
}

func DesignGatesOf(published []issueDesignGateInput, warn func(string, ...string)) ([]core.IssueDesignGate, error) {
	gates := make([]core.IssueDesignGate, 0, len(published))
	for _, entry := range published {
		gates = append(gates, core.IssueDesignGate(entry))
	}
	for index, gate := range gates {
		// kept for one release: steps-write-admits
		if gate.Step != inboxsql.RetiredDecisionsStep && !slices.Contains(model.GatedStepsKnown, gate.Step) {
			return nil, core.Errorf(apicode.InvalidIssue,
				"%q is not a design-gate step: gates names %s", gate.Step, strings.Join(model.GatedStepsKnown, ", "))
		}
		if slices.ContainsFunc(gates[:index], func(earlier core.IssueDesignGate) bool { return earlier.Step == gate.Step }) {
			return nil, core.Errorf(apicode.InvalidIssue,
				"%q is named twice: gates names each design-gate step once, with the one document that step records", gate.Step)
		}
		if gate.ArtifactID == "" {
			return nil, core.Errorf(apicode.InvalidIssue,
				"%q names no document: artifact_id is the document that step's gate recorded", gate.Step)
		}
		if warn != nil {
			warn("artifact_id", gate.ArtifactID)
		}
	}
	// kept for one release: steps-write-admits
	gates = slices.DeleteFunc(gates, func(gate core.IssueDesignGate) bool { return gate.Step == inboxsql.RetiredDecisionsStep })
	slices.SortFunc(gates, func(left, right core.IssueDesignGate) int {
		return slices.Index(model.GatedStepsKnown, left.Step) - slices.Index(model.GatedStepsKnown, right.Step)
	})
	return gates, nil
}
