package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The Delivery page's session groups (LEGION-682): a group is a stable id, a name and the agent
// sessions it holds, and a pull request whose first session is a member shows the group as its
// Parent agent (api/delivery.go). The timeline carries every group, so these routes only write.
// Access is the delivery settings' rule, any signed-in person or agent (putDeliverySettings) but a
// restricted member, whom the sight gate refuses (sightOpenOnly), and, as there, no event is
// appended: a group has no project, issue or artifact to own one. A write is held to what its
// caller sees, as the timeline holds the groups (deliveryPopulationSeen): a session the caller
// does not see is one it neither names nor changes, a group none of whose sessions it sees answers
// as a group nobody holds, and a write answers no session the caller does not see
// (delivery.CreateSessionGroup, UpdateSessionGroup and DeleteSessionGroupAs, through
// sessionGroupWriter).

// sessionGroupSightText is what the session-group writes of both versions say of a caller who
// does not see every row (sessionGroupWriter), and of the one answer that is the same for it as
// for every caller (delivery's refuseTakenName).
const sessionGroupSightText = "A caller who does not see every row writes as if the sessions it does not see did " +
	"not exist: it names, adds and removes none of them, a group holding none it sees answers as an id no group " +
	"carries, a delete takes out only the sessions it sees, and the answer names none it does not see. A name " +
	"another group holds is still 409 SESSION_GROUP_NAME_TAKEN, naming the name sent, where the caller sees none " +
	"of that group's sessions: names are unique across the deployment."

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
	if err := groupWritersSeen(r.Context(), tx, actor.Viewer, &group); err != nil {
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
	group, err := delivery.UpdateSessionGroup(r.Context(), tx, id, update, actor)
	if err != nil {
		s.writeSessionGroupError(w, r, err)
		return
	}
	if err := groupWritersSeen(r.Context(), tx, actor.Viewer, &group); err != nil {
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
	actor, ok := s.requireActor(w, r, input.Actor)
	if !ok {
		return
	}
	id, ok := sessionGroupID(w, r)
	if !ok {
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
	if err := delivery.DeleteSessionGroupAs(r.Context(), tx, id, actor); err != nil {
		s.writeSessionGroupError(w, r, err)
		return
	}
	if err := tx.Commit(r.Context()); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// sessionGroupWriter is what the caller of a group write sees (callerViewer), which the write is
// held to (actor.Viewer of the delivery package's group writes), or nil for a caller who sees every
// row, whose writes are made and answered as they were before a project could be private, with no
// read of what it sees. A viewer that cannot be read is a failed write, written to w, and ok is
// false.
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

// groupWritersSeen blanks the writers of group that are sessions writer does not see
// (actorsSeenBy), as the timeline answers the group to that caller; with writer nil, a caller who
// sees every row, it reads nothing.
func groupWritersSeen(ctx context.Context, q queryer, writer *model.Viewer, group *delivery.SessionGroup) error {
	if writer == nil {
		return nil
	}
	return actorsSeenBy(ctx, q, *writer, []*model.Actor{&group.CreatedBy, &group.UpdatedBy})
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
	case errors.Is(err, delivery.ErrSessionGroupEmpty), errors.Is(err, delivery.ErrSessionGroupNoSessionSeen):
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
