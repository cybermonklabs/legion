package issues

import (
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire"
)

// PrioritiesQuery is the query of GET /api/v2/priorities: one page of the live priorities, the
// projects whose work is counted, and the parts to include, such as fault_issues.
type PrioritiesQuery struct {
	dispatchwire.PageQuery
	Project []string `query:"project"`
	Include []string `query:"include,comma"`
}

// Values encodes the query. It leaves out an offset of 0.
func (q PrioritiesQuery) Values() url.Values {
	values := url.Values{"limit": {strconv.Itoa(q.Limit)}}
	if q.Offset > 0 {
		values.Set("offset", strconv.Itoa(q.Offset))
	}
	if len(q.Include) > 0 {
		values.Set("include", strings.Join(q.Include, ","))
	}
	if len(q.Project) > 0 {
		values["project"] = slices.Clone(q.Project)
	}
	return values
}

// Priorities is the answer of GET /api/v2/priorities: one page of the live priorities in rank
// order, beside the two faults, which count all the work and not the page. T is Priority, or
// json.RawMessage for a reader that passes each priority on as Dispatch wrote it. Empty is the
// sentence that says why no priority is live.
type Priorities[T any] struct {
	dispatchwire.Page[T]
	WorkUnderNoPriority PriorityFault `json:"work_under_no_priority"`
	PriorityWorkParked  PriorityFault `json:"priority_work_parked"`
	Empty               *string       `json:"empty,omitempty"`
}

// Priority is what a reader of the list reads of one live priority: its id, title and owner, and
// the work that advances it.
type Priority struct {
	ID    string       `json:"id"`
	Title string       `json:"title"`
	Owner string       `json:"owner"`
	Work  PriorityWork `json:"work"`
}

// PriorityWork is the work that advances one priority: the open issues in each status, how many
// of them a session holds, their open asks, the issues closed in the past seven days, and the
// time of the newest event, null when none of the issues has one.
type PriorityWork struct {
	ByStatus        map[string]int `json:"by_status"`
	Claimed         int            `json:"claimed"`
	OpenAsks        int            `json:"open_asks"`
	ClosedLast7Days int            `json:"closed_last_7_days"`
	NewestEventAt   *string        `json:"newest_event_at"`
}

// PriorityFault is one fault of the priorities: the work under no priority, counted by project,
// or the priority work in backlog or icebox, counted by priority. Issues holds the newest rows
// only with include=fault_issues, so it can hold fewer rows than Count.
type PriorityFault struct {
	Count      int              `json:"count"`
	ByProject  *map[string]int  `json:"by_project,omitempty"`
	ByPriority *map[string]int  `json:"by_priority,omitempty"`
	Issues     *[]PriorityIssue `json:"issues,omitempty"`
}

// PriorityIssue is one row of a fault: the issue, its project and status, who holds it, when it
// last changed, the priorities it advances, and when and by whom it was moved to backlog or icebox.
type PriorityIssue struct {
	Key       string    `json:"key"`
	Title     string    `json:"title"`
	Project   string    `json:"project"`
	Status    string    `json:"status"`
	Assignee  *string   `json:"assignee"`
	Claim     *Claim    `json:"claim"`
	ChangedAt string    `json:"changed_at"`
	Advances  []Advance `json:"advances"`
	MovedAt   *string   `json:"moved_at"`
	MovedBy   *Actor    `json:"moved_by"`
}
