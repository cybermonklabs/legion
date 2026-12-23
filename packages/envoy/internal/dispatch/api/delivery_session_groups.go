package api

import (
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type createDeliverySessionGroupInput struct {
	Name     string       `json:"name" required:"true"`
	Sessions []string     `json:"sessions" required:"true"`
	Actor    *model.Actor `json:"actor"`
}

func (s *server) createDeliverySessionGroup(w http.ResponseWriter, r *http.Request) {
	var input createDeliverySessionGroupInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.createDeliverySessionGroupFrom(w, r, input)
}

func (s *server) createDeliverySessionGroupFrom(w http.ResponseWriter, r *http.Request, input createDeliverySessionGroupInput) {
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	if err := loneCRSessionGroupNameRefusal(input.Name); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	name := strings.TrimSpace(input.Name)
	if name == "" {
		writeError(w, r, apicode.SessionGroupInput, "name is required")
		return
	}
	sessions, ok := sessionGroupSessions(w, r, "sessions", input.Sessions)
	if !ok {
		return
	}
	if len(sessions) == 0 {
		writeError(w, r, apicode.SessionGroupInput, "sessions must name at least one session")
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	group, err := delivery.CreateSessionGroup(r.Context(), tx, name, sessions, actor)
	if err != nil {
		s.writeSessionGroupError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, group)
}

type updateDeliverySessionGroupInput struct {
	Name   *string      `json:"name"`
	Add    []string     `json:"add"`
	Remove []string     `json:"remove"`
	Actor  *model.Actor `json:"actor"`
}

func (s *server) updateDeliverySessionGroup(w http.ResponseWriter, r *http.Request) {
	var input updateDeliverySessionGroupInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.updateDeliverySessionGroupFrom(w, r, input)
}

func (s *server) updateDeliverySessionGroupFrom(w http.ResponseWriter, r *http.Request, input updateDeliverySessionGroupInput) {
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	id, ok := sessionGroupID(w, r)
	if !ok {
		return
	}
	update := delivery.SessionGroupUpdate{}
	if input.Name != nil {
		if err := loneCRSessionGroupNameRefusal(*input.Name); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		name := strings.TrimSpace(*input.Name)
		if name == "" {
			writeError(w, r, apicode.SessionGroupInput, "name must not be blank")
			return
		}
		update.Name = &name
	}
	if update.Add, ok = sessionGroupSessions(w, r, "add", input.Add); !ok {
		return
	}
	if update.Remove, ok = sessionGroupSessions(w, r, "remove", input.Remove); !ok {
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	group, err := delivery.UpdateSessionGroup(r.Context(), tx, id, update, actor)
	if err != nil {
		s.writeSessionGroupError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, group)
}

func (s *server) deleteDeliverySessionGroup(w http.ResponseWriter, r *http.Request) {
	var input actorInput
	if !s.decodeOptionalJSON(w, r, &input) {
		return
	}
	s.deleteDeliverySessionGroupAs(w, r, input)
}

func (s *server) deleteDeliverySessionGroupAs(w http.ResponseWriter, r *http.Request, input actorInput) {
	if _, ok := s.requireActor(w, r, input.Actor); !ok {
		return
	}
	id, ok := sessionGroupID(w, r)
	if !ok {
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	if err := delivery.DeleteSessionGroup(r.Context(), tx, id); err != nil {
		s.writeSessionGroupError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func sessionGroupID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		writeError(w, r, apicode.SessionGroupIDInput, "session group ids are UUIDs")
		return "", false
	}
	return id, true
}

func sessionGroupSessions(w http.ResponseWriter, r *http.Request, field string, values []string) ([]string, bool) {
	if err := loneCRSessionGroupSessionsRefusal(field, values); err != nil {
		writeAPIError(w, r, err)
		return nil, false
	}
	sessions := make([]string, 0, len(values))
	for _, value := range values {
		session := strings.TrimSpace(value)
		if session == "" {
			writeError(w, r, apicode.SessionGroupInput, field+" holds a blank session id")
			return nil, false
		}
		if !slices.Contains(sessions, session) {
			sessions = append(sessions, session)
		}
	}
	return sessions, true
}

func (s *server) writeSessionGroupError(w http.ResponseWriter, r *http.Request, err error) {
	var inGroup *delivery.SessionInGroupError
	var taken *delivery.SessionGroupNameTakenError
	var titled *delivery.SessionGroupNameIsTitleError
	switch {
	case errors.Is(err, delivery.ErrSessionGroupNotFound):
		writeError(w, r, apicode.SessionGroupNotFound, err.Error())
	case errors.Is(err, delivery.ErrSessionGroupEmpty):
		writeError(w, r, apicode.SessionGroupInput, err.Error())
	case errors.As(err, &inGroup):
		writeError(w, r, apicode.SessionInGroup, err.Error())
	case errors.As(err, &taken):
		writeError(w, r, apicode.SessionGroupNameTaken, err.Error())
	case errors.As(err, &titled):
		writeError(w, r, apicode.SessionGroupNameIsSessionTitle, err.Error())
	default:
		s.writeHandlerError(w, r, err)
	}
}
