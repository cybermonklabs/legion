package access

import (
	"context"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

type projectGatedSteps struct {
	Project string   `json:"project"`
	Steps   []string `json:"steps"`
}

type projectGatedStepsInput struct {
	// kept for one release: steps-write-admits
	Steps *[]string    `json:"steps" required:"true" enum:"decisions,criteria,spec"`
	Actor *model.Actor `json:"actor"`
}

func (s *Server) putProjectGatedSteps(w http.ResponseWriter, r *http.Request) {
	var input projectGatedStepsInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	actor, ok := s.RequireActor(w, r, input.Actor)
	if !ok {
		return
	}
	steps, err := validGatedSteps("steps", input.Steps)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}

	project := model.Project{Key: r.PathValue("key")}

	tx, err := s.BeginProjectWrite(r.Context(), project.Key)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	event, err := s.writeProjectGatedSteps(r.Context(), tx, actor, &project, steps)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if event == nil {
		routing.WriteJSON(w, http.StatusOK, projectGatedSteps{Project: project.Key, Steps: steps})
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), *event)
	routing.WriteJSON(w, http.StatusOK, projectGatedSteps{Project: project.Key, Steps: project.GatedSteps})
}

func validGatedSteps(member string, sent *[]string) ([]string, error) {
	if sent == nil {
		return nil, core.Errorf(apicode.InvalidProject,
			"%s is required: the design-gate steps this deployment gates (%s), in the order it gates them, or [] for a deployment that gates none",
			member, strings.Join(model.GatedStepsKnown, ", "))
	}
	steps := *sent
	if steps == nil {
		steps = []string{}
	}
	for index, step := range steps {
		// kept for one release: steps-write-admits
		if step != inboxsql.RetiredDecisionsStep && !slices.Contains(model.GatedStepsKnown, step) {
			return nil, core.Errorf(apicode.InvalidProject,
				"%q is not a design-gate step: %s names %s", step, member, strings.Join(model.GatedStepsKnown, ", "))
		}
		if slices.Contains(steps[:index], step) {
			return nil, core.Errorf(apicode.InvalidProject,
				"%q is named twice: %s names each design-gate step once, in the order this deployment gates them", step, member)
		}
	}
	// kept for one release: steps-write-admits
	steps = core.GatedStepsWithout(steps)
	return steps, nil
}

func (s *Server) writeProjectGatedSteps(ctx context.Context, tx pgx.Tx, actor model.Actor, project *model.Project, steps []string) (*model.Event, error) {
	read, err := s.LoadProject(ctx, tx, project.Key)
	if err != nil {
		return nil, err
	}
	*project = read
	written, err := tx.Exec(ctx, `
		update projects set gated_steps = $2
		where key = $1 and gated_steps is distinct from $2
	`, project.Key, steps)
	if err != nil {
		return nil, err
	}
	if written.RowsAffected() == 0 {
		return nil, nil
	}
	project.GatedSteps = steps
	event, err := s.AppendEvent(ctx, tx, model.ProjectUpdated.New(model.Event{ProjectKey: &project.Key}, actor, model.ProjectUpdatedEventPayload{Project: *project}))
	if err != nil {
		return nil, err
	}
	return &event, nil
}
