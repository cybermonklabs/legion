package core

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// HiddenAuthorReadScope says in a route's description how it reads by an author that its caller may not see.
const HiddenAuthorReadScope = "A session that the caller may not see is an author of nothing. " +
	"An entry whose writer the caller sees as Dispatch is found by no author. "

// HideStepSessions empties the session of each step that ctx's reader may not see.
func (s *Server) HideStepSessions(ctx context.Context, tasks []model.StepTask) error {
	var ids []string
	for _, task := range tasks {
		for _, step := range task.Steps {
			if step.Session != "" {
				ids = append(ids, step.Session)
			}
		}
	}
	shown, err := s.ShownSessions(ctx, ids)
	if err != nil {
		return err
	}
	for _, task := range tasks {
		for index := range task.Steps {
			if step := &task.Steps[index]; step.Session != "" && !shown(step.Session) {
				step.Session = ""
			}
		}
	}
	return nil
}
