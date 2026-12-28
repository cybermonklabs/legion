package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/jackc/pgx/v5"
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

// kept for one release: steps-write-admits
// kept for one release: check-narrowings
func gatedStepsWithout(steps []string) []string {
	if !slices.Contains(steps, inboxsql.RetiredDecisionsStep) {
		return steps
	}
	kept := slices.DeleteFunc(slices.Clone(steps), func(step string) bool { return step == inboxsql.RetiredDecisionsStep })
	if len(kept) == 0 {
		return []string{model.GatedStepSpec}
	}
	return kept
}

func (s *server) putProjectGatedSteps(w http.ResponseWriter, r *http.Request) {
	var input projectGatedStepsInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	steps, ok := validGatedSteps(w, r, "steps", input.Steps)
	if !ok {
		return
	}

	project := model.Project{Key: r.PathValue("key")}

	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	event, err := s.writeProjectGatedSteps(r.Context(), tx, actor, &project, steps)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if event == nil {
		WriteJSON(w, http.StatusOK, projectGatedSteps{Project: project.Key, Steps: steps})
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), *event)
	WriteJSON(w, http.StatusOK, projectGatedSteps{Project: project.Key, Steps: project.GatedSteps})
}

func validGatedSteps(w http.ResponseWriter, r *http.Request, member string, sent *[]string) ([]string, bool) {
	if sent == nil {
		writeError(w, r, apicode.InvalidProject, fmt.Sprintf(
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
			writeError(w, r, apicode.InvalidProject, fmt.Sprintf(
				"%q is not a design-gate step: %s names %s", step, member, strings.Join(model.GatedStepsKnown, ", ")))
			return nil, false
		}
		if slices.Contains(steps[:index], step) {
			writeError(w, r, apicode.InvalidProject, fmt.Sprintf(
				"%q is named twice: %s names each design-gate step once, in the order this deployment gates them", step, member))
			return nil, false
		}
	}
	// kept for one release: steps-write-admits
	steps = gatedStepsWithout(steps)
	return steps, true
}

func (s *server) writeProjectGatedSteps(ctx context.Context, tx pgx.Tx, actor model.Actor, project *model.Project, steps []string) (*model.Event, error) {
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(project.Key)); err != nil {
		return nil, err
	}
	read, err := s.loadProject(ctx, tx, project.Key)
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
	event, err := s.appendEvent(ctx, tx, projectOwner(project.Key).event("project.updated", actor, *project))
	if err != nil {
		return nil, err
	}
	return &event, nil
}
