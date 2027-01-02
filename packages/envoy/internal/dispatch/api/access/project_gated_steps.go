package access

import (
	"context"
	"fmt"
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
	project, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, r.PathValue("key"))
	if err == nil {
		err = s.refuseGatedStepsWriter(r, actor, project.Key)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	steps, ok := validGatedSteps(w, r, "steps", input.Steps)
	if !ok {
		return
	}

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

func (s *Server) keyedProjectPatch(r *http.Request) (core.KeyedRoute, bool) {
	return core.KeyedRoute{ReadsRow: s.repeatsGatedSteps}, core.V2Body[PatchProjectV2Input](r).GatedSteps != nil
}

func (s *Server) repeatsGatedSteps(w http.ResponseWriter, r *http.Request) bool {
	project, err := s.LoadProject(r.Context(), s.Deps.Store.Pool, r.PathValue("key"))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	actor, ok := s.RequireActor(w, r, core.V2Body[PatchProjectV2Input](r).Actor)
	if !ok {
		return false
	}
	if err := s.refuseGatedStepsWriter(r, actor, project.Key); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

func (s *Server) refuseGatedStepsWriter(r *http.Request, actor model.Actor, project string) error {
	caller, _, ok := core.AdmittedCallerOf(r)
	if !ok {
		return core.ErrNoAdmittedCaller
	}
	writer, err := s.IssueWriterAs(r, caller, actor)
	if err != nil {
		return err
	}
	if writer.ProvesProjectDaemon(project) {
		return nil
	}
	core.DropKeyedAnswer(r.Context())
	return core.Errorf(apicode.StepWriter,
		"only the Legion daemon of project %s writes its gated steps: session %s, on its own broker token that names the project and holds %s",
		project, core.LegionDaemonSessionPrefix+project, model.ScopeLegionStatus)
}

func validGatedSteps(w http.ResponseWriter, r *http.Request, member string, sent *[]string) ([]string, bool) {
	if sent == nil {
		core.WriteError(w, r, apicode.InvalidProject, fmt.Sprintf(
			"%s is required: the design-gate steps this deployment gates (%s), in the order it gates them, or [] for a deployment that gates none",
			member, strings.Join(model.GatedStepsKnown, ", ")))
		return nil, false
	}
	steps := *sent
	if steps == nil {
		steps = []string{}
	}
	for index, step := range steps {
		// kept for one release: steps-write-admits
		if step != inboxsql.RetiredDecisionsStep && !slices.Contains(model.GatedStepsKnown, step) {
			core.WriteError(w, r, apicode.InvalidProject, fmt.Sprintf(
				"%q is not a design-gate step: %s names %s", step, member, strings.Join(model.GatedStepsKnown, ", ")))
			return nil, false
		}
		if slices.Contains(steps[:index], step) {
			core.WriteError(w, r, apicode.InvalidProject, fmt.Sprintf(
				"%q is named twice: %s names each design-gate step once, in the order this deployment gates them", step, member))
			return nil, false
		}
	}
	// kept for one release: steps-write-admits
	steps = core.GatedStepsWithout(steps)
	return steps, true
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
