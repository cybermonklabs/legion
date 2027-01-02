package issues

import (
	"encoding/json"
	"time"
)

// ListPage is one page of GET /api/v2/issues as a client reads it: the rows, the count of every
// row the filters match (null under changed_after), the limit and offset of the page, and Next,
// the address of the next page to send as it stands, null on the last page. ChangedThrough and
// ChangedComplete are present only on a page read with changed_after.
type ListPage struct {
	Items           []ListItem `json:"items"`
	Total           *int       `json:"total"`
	Limit           int        `json:"limit"`
	Offset          int        `json:"offset"`
	Next            *string    `json:"next"`
	ChangedThrough  *int64     `json:"changed_through,omitempty"`
	ChangedComplete *bool      `json:"changed_complete,omitempty"`
}

// ListItem is one row of GET /api/v2/issues as a client reads it. Eligible is false when an
// unfinished blocker holds the issue. PlanFacts is present with include=plan_facts.
type ListItem struct {
	Key               string         `json:"key"`
	Title             string         `json:"title"`
	Status            string         `json:"status"`
	Priority          *int           `json:"priority"`
	ResolvedPriority  *int           `json:"resolved_priority"`
	PriorityFrom      *string        `json:"priority_from"`
	Parent            *string        `json:"parent"`
	Labels            []string       `json:"labels"`
	OpenAsks          int            `json:"open_asks"`
	Claim             *Claim         `json:"claim"`
	ClaimLiveness     *ClaimLiveness `json:"claim_liveness,omitempty"`
	Route             *string        `json:"route"`
	RouteStatus       *string        `json:"route_status"`
	RouteHolder       *string        `json:"route_holder"`
	RouteStatusReason *string        `json:"route_status_reason"`
	UpdatedAt         time.Time      `json:"updated_at"`
	ClosedAt          *time.Time     `json:"closed_at"`
	Progress          Progress       `json:"progress"`
	Eligible          *bool          `json:"eligible,omitempty"`
	PlanFacts         *PlanFacts     `json:"plan_facts,omitempty"`
}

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

// Progress counts the task items of an issue's spec and its direct children, each null where the
// issue has none.
type Progress struct {
	Tasks    *ProgressCount `json:"tasks"`
	Children *ProgressCount `json:"children"`
}

// ProgressCount is done of total.
type ProgressCount struct {
	Done  int `json:"done"`
	Total int `json:"total"`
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

// RawListPage is a page of GET /api/v2/issues whose rows stay the server's bytes, so a list
// printed as JSON keeps each member a newer server adds.
type RawListPage struct {
	Items []json.RawMessage `json:"items"`
	Next  json.RawMessage   `json:"next"`
}
