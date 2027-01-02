package issues

import (
	"net/url"
	"slices"
	"time"

	"github.com/sjawhar/envoy/dispatchwire"
)

// Claim is the session or person that works an issue, and since when.
type Claim struct {
	Actor Actor     `json:"actor"`
	At    time.Time `json:"at"`
}

// ClaimLiveness is what a read says of the holder of a claim: its state, when it was last seen and
// when another session may take the claim, each null where the read does not know it.
type ClaimLiveness struct {
	HolderState *string    `json:"holder_state"`
	LastSeen    *time.Time `json:"last_seen"`
	TakeableAt  *time.Time `json:"takeable_at"`
}

// Advance is one priority that an issue advances, and whether the issue inherits it from an issue
// above it.
type Advance struct {
	ID        string `json:"id"`
	Inherited bool   `json:"inherited"`
}

// AgentStatePage is one page of GET /api/v2/agents/states: the state of each named session that
// the listener lists for the caller.
type AgentStatePage struct {
	Items []AgentState `json:"items"`
}

// AgentState is one session of GET /api/v2/agents/states: its id, title, state (live or
// unresponsive) and when it was last seen, in Unix milliseconds.
type AgentState struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
	State     string `json:"state"`
	LastSeen  *int64 `json:"last_seen"`
}

// AgentStatesQuery names the sessions of GET /api/v2/agents/states, by id or by the role each holds,
// and one page of them.
type AgentStatesQuery struct {
	dispatchwire.PageQuery `dispatch:"private"`
	ID                     []string `query:"id"`
	Role                   []string `query:"role"`
}

// Values encodes the page, where it is set, and one parameter for each id and each role.
func (q AgentStatesQuery) Values() url.Values {
	values := q.PageQuery.Values()
	if len(q.ID) != 0 {
		values["id"] = slices.Clone(q.ID)
	}
	if len(q.Role) != 0 {
		values["role"] = slices.Clone(q.Role)
	}
	return values
}
