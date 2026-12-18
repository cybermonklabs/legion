package api

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type projectVisibilityTestInput struct {
	Visibility string `json:"visibility" required:"true" enum:"public,private"`
}

// setProjectVisibilityForTest changes the stored visibility and appends its access-change event
// in one transaction. Publishing after commit makes the change visible to every serving process.
// Its route is mounted only with Deps.TestHooksEnabled.
func (s *server) setProjectVisibilityForTest(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.requireActor(w, r, nil)
	if !ok {
		return
	}
	var input projectVisibilityTestInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.Visibility != model.ProjectPublic && input.Visibility != model.ProjectPrivate {
		writeError(w, r, apicode.InvalidBody, `visibility must be "public" or "private"`)
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	answer, event, err := access.SetVisibility(r.Context(), tx, s.deps.Events, r.PathValue("key"), input.Visibility, actor)
	if errors.Is(err, access.ErrProjectNotFound) {
		err = errProjectNotFound()
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), event)
	WriteJSON(w, http.StatusOK, answer)
}
