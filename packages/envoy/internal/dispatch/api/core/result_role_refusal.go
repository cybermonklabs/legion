package core

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// NamedRoleRefusalLog is the INFO line Dispatch logs for each result write it refuses because the
// body names a role.
const NamedRoleRefusalLog = "dispatch: refused a result write that named its role"

const namedRoleRefusalText = "role is not an input of a result. Dispatch records the role that the session holds on the issue. " +
	"An old dispatch command always sends a role. Ask the person who started this session to start it again on " +
	"pi-envoy 21.110.0 or claude-envoy 6.113.0 or later. Then record the result again without --role."

// NamedRoleRefusal is the 400 RESULT_INPUT for a result body with a top-level member named role in
// any case, or nil for a body with none. A body that is not a JSON object names no member.
func NamedRoleRefusal(body []byte) error {
	var members map[string]json.RawMessage
	if json.Unmarshal(body, &members) == nil {
		for member := range members {
			if strings.EqualFold(member, "role") {
				return Errorf(apicode.ResultInput, namedRoleRefusalText)
			}
		}
	}
	return nil
}

// RefuseResultRole answers a result write whose body names a role with ResultRoleRefusal and says whether
// it answered. target is "issue" or "project", and the key is the path's. supplied is the body's actor,
// which names the session of a bearer caller.
func (s *Server) RefuseResultRole(w http.ResponseWriter, r *http.Request, body []byte, supplied *model.Actor, target string) bool {
	if NamedRoleRefusal(body) == nil {
		return false
	}
	caller, human, _ := AdmittedCallerOf(r)
	actor := caller
	if target == "issue" {
		if recorded, actorErr := s.RecordedActor(r, caller, human, supplied); actorErr == nil {
			actor = recorded
		}
	}
	s.WriteHandlerError(w, r, s.ResultRoleRefusal(r.Context(), body, actor, target, r.PathValue("key")))
	return true
}

// ResultRoleRefusal is NamedRoleRefusal for a result of the issue or project (target) key. For a refusal it
// logs NamedRoleRefusalLog with the target, the session or actor and the route, and keeps no keyed answer.
func (s *Server) ResultRoleRefusal(ctx context.Context, body []byte, actor model.Actor, target, key string) error {
	err := NamedRoleRefusal(body)
	if err == nil {
		return nil
	}
	caller, _, _ := AdmittedCallerIn(ctx)
	who, id := "actor", actor.ID
	switch {
	case actor.Kind == "session" && actor.ID != "":
		who = "session"
	case caller.Credential != nil && caller.Credential.Session != "":
		who, id = "session", caller.Credential.Session
	case actor.Service != nil && id == "":
		id = *actor.Service
	}
	s.Log().InfoContext(ctx, NamedRoleRefusalLog, target, key, who, id, "route", RouteName(ctx))
	DropKeyedAnswer(ctx)
	return err
}
