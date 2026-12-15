package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The Delivery page's session groups (LEGION-682): a group is a stable id, a name and the agent
// sessions it holds, and a pull request whose first session is a member shows the group as its
// Parent agent (api/delivery.go). The timeline carries every group, so these routes only write.
// Access is the delivery settings' rule, any signed-in person or agent (putDeliverySettings) but a
// restricted member, whom the sight gate refuses (sightOpenOnly), and, as there, no event is
// appended: a group has no project, issue or artifact to own one. What a write answers is held to
// what its caller sees, as the timeline holds the groups (deliveryPopulationSeen): a session the
// caller does not see is not named, nor is the group it is in, and a group none of whose sessions
// the caller sees answers as a group nobody holds (sessionGroupWriter).

// createDeliverySessionGroupInput is the body of POST /api/v1/delivery/session-groups and of POST
// /api/v2/session-groups (createSessionGroupV2).
type createDeliverySessionGroupInput struct {
	Name     string       `json:"name" required:"true"`
	Sessions []string     `json:"sessions" required:"true"`
	Actor    *model.Actor `json:"actor"`
}

// createDeliverySessionGroup answers POST /api/v1/delivery/session-groups.
func (s *server) createDeliverySessionGroup(w http.ResponseWriter, r *http.Request) {
	var input createDeliverySessionGroupInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.createDeliverySessionGroupFrom(w, r, input)
}

// createDeliverySessionGroupFrom creates the group input names, the write both versions of the
// create route make once each has read its body.
func (s *server) createDeliverySessionGroupFrom(w http.ResponseWriter, r *http.Request, input createDeliverySessionGroupInput) {
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	warnOfALoneCR(r, "name", input.Name)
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
	if actor.Viewer, ok = s.sessionGroupWriter(w, r); !ok {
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
	if group, err = sessionGroupAnswer(r.Context(), tx, actor.Viewer, group, sessions); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusCreated, group)
}

// updateDeliverySessionGroupInput is the body of PATCH /api/v1/delivery/session-groups/{id} and of
// PATCH /api/v2/session-groups/{id} (updateSessionGroupV2).
type updateDeliverySessionGroupInput struct {
	Name   *string      `json:"name"`
	Add    []string     `json:"add"`
	Remove []string     `json:"remove"`
	Actor  *model.Actor `json:"actor"`
}

// updateDeliverySessionGroup answers PATCH /api/v1/delivery/session-groups/{id}: a new name,
// sessions to add and sessions to remove, each optional.
func (s *server) updateDeliverySessionGroup(w http.ResponseWriter, r *http.Request) {
	var input updateDeliverySessionGroupInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.updateDeliverySessionGroupFrom(w, r, input)
}

// updateDeliverySessionGroupFrom writes the edit input names to the path's group, the write both
// versions of the edit route make once each has read its body.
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
		warnOfALoneCR(r, "name", *input.Name)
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
	if actor.Viewer, ok = s.sessionGroupWriter(w, r); !ok {
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	hidden, err := sessionGroupHidden(r.Context(), tx, actor.Viewer, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if hidden {
		s.writeSessionGroupError(w, r, delivery.ErrSessionGroupNotFound)
		return
	}
	group, err := delivery.UpdateSessionGroup(r.Context(), tx, id, update, actor)
	if err != nil {
		s.writeSessionGroupError(w, r, err)
		return
	}
	if group, err = sessionGroupAnswer(r.Context(), tx, actor.Viewer, group, update.Add); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, group)
}

// deleteDeliverySessionGroup answers DELETE /api/v1/delivery/session-groups/{id}: the group and
// its memberships go, and its sessions show as themselves again.
func (s *server) deleteDeliverySessionGroup(w http.ResponseWriter, r *http.Request) {
	var input actorInput
	if !s.decodeOptionalJSON(w, r, &input) {
		return
	}
	s.deleteDeliverySessionGroupAs(w, r, input)
}

// deleteDeliverySessionGroupAs deletes the path's group for the actor input names, the delete both
// versions of the route make once each has read its body.
func (s *server) deleteDeliverySessionGroupAs(w http.ResponseWriter, r *http.Request, input actorInput) {
	if _, ok := s.requireActor(w, r, input.Actor); !ok {
		return
	}
	id, ok := sessionGroupID(w, r)
	if !ok {
		return
	}
	writer, ok := s.sessionGroupWriter(w, r)
	if !ok {
		return
	}
	tx, err := s.begin(r.Context())
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(r.Context())
	hidden, err := sessionGroupHidden(r.Context(), tx, writer, id)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if hidden {
		s.writeSessionGroupError(w, r, delivery.ErrSessionGroupNotFound)
		return
	}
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

// sessionGroupWriter is what the caller of a group write sees (callerViewer), which the write's
// refusals and its answer are held to, or nil for a caller who sees every row, whose writes are
// answered as they were before a project could be private, with no read of what it sees. A viewer
// that cannot be read is a failed write, written to w, and ok is false.
func (s *server) sessionGroupWriter(w http.ResponseWriter, r *http.Request) (writer *model.Viewer, ok bool) {
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	if viewerSeesEveryRow(viewer) {
		return nil, true
	}
	return &viewer, true
}

// sessionGroupHidden reports whether the group id holds sessions and writer sees none of them
// (access.SessionClause): such a group is one the timeline leaves out for writer
// (deliveryPopulationSeen), so a write of writer's answers it as a group nobody holds. A writer of
// nil sees every group, and reads nothing.
func sessionGroupHidden(ctx context.Context, q queryer, writer *model.Viewer, id string) (bool, error) {
	if writer == nil {
		return false, nil
	}
	var hidden bool
	err := q.QueryRow(ctx, `
		select exists (select 1 from delivery_session_group_members m where m.group_id = $1::uuid)
			and not exists (select 1 from delivery_session_group_members m where m.group_id = $1::uuid
				and `+access.SessionClause("m.session_id", "$2")+`)
	`, id, access.VisibilityArgument(*writer)).Scan(&hidden)
	if err != nil {
		return false, fmt.Errorf("read whether the caller sees a session of group %s: %w", id, err)
	}
	return hidden, nil
}

// sessionGroupAnswer is group as a write of writer's answers it: the sessions it holds that writer
// sees (sessionsSeenBy) or that the write itself named, so the answer names no session the caller
// does not see that it did not send. A writer of nil reads the group whole, and reads nothing.
func sessionGroupAnswer(ctx context.Context, q queryer, writer *model.Viewer, group delivery.SessionGroup, named []string) (delivery.SessionGroup, error) {
	if writer == nil {
		return group, nil
	}
	seen, err := sessionsSeenBy(ctx, q, *writer, group.Sessions)
	if err != nil {
		return delivery.SessionGroup{}, err
	}
	sessions := make([]string, 0, len(group.Sessions))
	for _, session := range group.Sessions {
		if seen[session] || slices.Contains(named, session) {
			sessions = append(sessions, session)
		}
	}
	group.Sessions = sessions
	return group, nil
}

// sessionGroupID is the {id} path value, refusing one that is not a uuid before it reaches the
// table's uuid column, where the cast would answer 500. The route resolves no id prefix, but
// the prefix layer canonicalizes its {id} all the same (canonicalizeUUIDPath), so the value
// read here is the one spelling of it: Postgres refuses `urn:uuid:<uuid>`, and the raw value
// would answer 500 where the canonical one answers the 404 of a group nothing holds.
func sessionGroupID(w http.ResponseWriter, r *http.Request) (string, bool) {
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		writeError(w, r, apicode.SessionGroupIDInput, "session group ids are UUIDs")
		return "", false
	}
	return id, true
}

// sessionGroupSessions trims each session id the field names and drops repeats, refusing a blank
// one.
func sessionGroupSessions(w http.ResponseWriter, r *http.Request, field string, values []string) ([]string, bool) {
	warnOfALoneCR(r, field, values...)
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

// writeSessionGroupError answers a group write's refusal with its code, naming what it refers to:
// a group gone before the write could make it is a group nothing holds, 404 NOT_FOUND on /api/v1
// and SESSION_GROUP_NOT_FOUND on /api/v2 (apicode.SessionGroupNotFound).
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
