package core

import (
	"encoding/json"
	"net/http"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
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

// RefuseResultRole answers a result write whose body names a role with NamedRoleRefusal, logs
// NamedRoleRefusalLog with the issue or project (target is "issue" or "project", and the key is the
// path's), the session or actor and the route, keeps no keyed answer for the refusal, and says
// whether it answered. supplied is the body's actor, which names the session of a bearer caller.
func (s *Server) RefuseResultRole(w http.ResponseWriter, r *http.Request, body []byte, supplied *model.Actor, target string) bool {
	err := NamedRoleRefusal(body)
	if err == nil {
		return false
	}
	caller, human, _ := AdmittedCallerOf(r)
	actor := caller
	if target == "issue" {
		if recorded, actorErr := s.RecordedActor(r, caller, human, supplied); actorErr == nil {
			actor = recorded
		}
	}
	who, id := "actor", actor.ID
	switch {
	case actor.Kind == "session" && actor.ID != "":
		who = "session"
	case caller.Credential != nil && caller.Credential.Session != "":
		who, id = "session", caller.Credential.Session
	case actor.Service != nil && id == "":
		id = *actor.Service
	}
	s.Log().InfoContext(r.Context(), NamedRoleRefusalLog, target, r.PathValue("key"), who, id, "route", r.Pattern)
	DropKeyedAnswer(r.Context())
	s.WriteHandlerError(w, r, err)
	return true
}
