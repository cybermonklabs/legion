package sightkit

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/listenerwire"
)

// AgentSession is what the lists of agents answer of a session: envoy.Session without the projects of its registration,
// which only decide who sees the row (access.RosterFieldsClause) and reach no reader.
type AgentSession struct {
	SessionID    string                  `json:"session_id"`
	Title        string                  `json:"title"`
	Dir          string                  `json:"dir"`
	MachineID    string                  `json:"machine_id"`
	Host         string                  `json:"host"`
	MachineLabel string                  `json:"machine_label,omitempty"`
	TmuxPlace    *listenerwire.TmuxPlace `json:"tmux_place,omitempty"`
	Roles        []string                `json:"roles"`
	Capabilities []string                `json:"capabilities"`
	LastSeen     int64                   `json:"last_seen"`
	State        string                  `json:"state"`
	FromRecord   bool                    `json:"from_record,omitempty"`
}

// AgentSessionOf is the row of session that a list of agents answers.
func AgentSessionOf(session envoy.Session) AgentSession {
	return AgentSession{
		SessionID: session.SessionID, Title: session.Title, Dir: session.Dir, MachineID: session.MachineID,
		Host: session.Host, MachineLabel: session.MachineLabel, TmuxPlace: session.TmuxPlace, Roles: session.Roles,
		Capabilities: session.Capabilities, LastSeen: session.LastSeen, State: session.State, FromRecord: session.FromRecord,
	}
}

type AgentResponse struct {
	AgentSession
	OpenAsks       int           `json:"open_asks"`
	LastActivity   *string       `json:"last_activity"`
	HeldMessages   *HeldMessages `json:"held_messages,omitempty"`
	SuspendedSince *string       `json:"suspended_since,omitempty"`
}

// HeldMessages is what a session reported it holds because its own message records do not answer
// (PATCH /api/v2/agents/{session_id}): how many, and why. A count of 0 holds nothing and has no
// reason.
type HeldMessages struct {
	Count  int    `json:"count" required:"true" minimum:"0"`
	Reason string `json:"reason,omitempty" closedset:"held_reason,v1"`
}

// SessionHeldText tells the reader of a list of sessions what HeldMessages adds to each row.
const SessionHeldText = "held_messages: {count, reason}, the number of messages the session holds because its own " +
	"message records do not answer, and why, as the session last reported them (PATCH " +
	"/api/v2/agents/{session_id}); left out while it holds none, and while the session is not live."

const AgentRosterScope = "Project-based visibility fails closed while private projects exist and the session-project " +
	"backfill is unfinished. A signed-in person can still see their own session when a fresh, trusted pod binding " +
	"matches it and there is no project evidence for the session. A stored session owner takes precedence over " +
	"the owner attested by the pod."

const AgentFromRecordText = "from_record is true on a session that the listener knows by its stored record alone, with " +
	"no registration, and on a suspended session that Dispatch lists from the record of its actor's owner alone, and is " +
	"left out of every other row; such a session takes every delivery mode where its capabilities are empty."

// OwnedPodSessionsStatement answers the sessions of $1 that no project shows and that are the caller's own, by their owner or their
// pod's. A pod_owner of null stands for bindings that are not read yet, and rules no session out.
const OwnedPodSessionsStatement = `select listed.id
	from unnest($1::text[], $2::text[]) as listed (id, pod_owner)
	where not exists (select from session_projects where session_id = listed.id)
		and not exists (select from session_reached_projects where session_id = listed.id)
		and coalesce((select bool_and(login = $3) from session_owners where session_id = listed.id), listed.pod_owner = $3, true)
		and not (coalesce(($4::jsonb->>'open')::boolean, false) and exists (
			select from agent_sessions used
			where used.id = listed.id and not (($4::jsonb->'sees') ?& (used.target_project_keys || used.project_key))))`

type AgentStatesQuery struct {
	wirekit.PageQuery `dispatch:"private"`
	ID                []string `query:"id"`
	Role              []string `query:"role"`
}

func CheckAgentStatesQuery(query AgentStatesQuery) error {
	if len(query.ID)+len(query.Role) == 0 {
		return wirekit.Errorf(apicode.InvalidQuery,
			"id or role is required: name each session a page draws in an id parameter of its own and each role in a "+
				"role parameter of its own, 1 to %d values in all", contracts.KnownSessionsMax)
	}
	return CheckNamedAgents("id", query.ID, query.Role, apicode.InvalidQuery, apicode.InvalidQuery)
}

func CheckNamedAgents(idKey string, ids, roles []string, invalid, pastBound apicode.Code) error {
	if named := len(ids) + len(roles); named > contracts.KnownSessionsMax {
		return wirekit.Errorf(pastBound,
			"%s and role name at most %d values in all (%d named)", idKey, contracts.KnownSessionsMax, named)
	}
	for _, parameter := range []struct {
		key    string
		values []string
	}{{idKey, ids}, {"role", roles}} {
		for _, value := range parameter.values {
			switch {
			case value == "":
				return wirekit.Errorf(invalid, "%s holds an empty value", parameter.key)
			case len(value) > KnownSessionIDMax:
				return wirekit.Errorf(pastBound,
					"%s names a value of %d bytes, and no reference in text names one longer than %d",
					parameter.key, len(value), KnownSessionIDMax)
			}
		}
	}
	return nil
}
