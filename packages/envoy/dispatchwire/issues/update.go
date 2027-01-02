package issues

import (
	"encoding/json"
	"net/url"
	"strconv"
)

// UpdateInput is the body of PATCH /api/v2/issues/{key} that dispatch issue update sends: the
// fields other than the state, a fold with its status and reason, or the keys whose blocked-by
// links the write adds or removes. Priority, Assignee, Repo, Parent and DueDate send JSON null when
// the caller clears them.
type UpdateInput struct {
	Status           *string              `json:"status,omitempty"`
	FoldedInto       *string              `json:"folded_into,omitempty"`
	FoldReason       *string              `json:"fold_reason,omitempty"`
	Title            *string              `json:"title,omitempty"`
	Labels           *[]string            `json:"labels,omitempty"`
	LabelsAdd        *[]string            `json:"labels_add,omitempty"`
	Priority         Clearable[int]       `json:"priority,omitzero"`
	Assignee         Clearable[string]    `json:"assignee,omitzero"`
	Route            *string              `json:"route,omitempty"`
	ExternalLinks    *[]IssueExternalLink `json:"external_links,omitempty"`
	Repo             Clearable[string]    `json:"repo,omitzero"`
	Parent           Clearable[string]    `json:"parent,omitzero"`
	Advances         *[]string            `json:"advances,omitempty"`
	AdvancesRevision *int64               `json:"advances_revision,omitempty"`
	Components       json.RawMessage      `json:"components,omitempty"`
	DueDate          Clearable[string]    `json:"due_date,omitzero"`
	Rank             *Rank                `json:"rank,omitempty"`
	ExpectedSeq      *int64               `json:"expected_sequence,omitempty"`
	NeedsAdd         *[]string            `json:"needs_add,omitempty"`
	NeedsRemove      *[]string            `json:"needs_remove,omitempty"`
	Actor            *Actor               `json:"actor,omitempty"`
}

// Rank places an issue on the board directly above Before, directly below After, or between the
// two.
type Rank struct {
	Before *string `json:"before,omitempty"`
	After  *string `json:"after,omitempty"`
}

// UpdateBasis is the part of GET /api/v2/issues/{key} that dispatch issue update reads before it
// writes. AdvancesRevision and DueDate say whether the server sent the member: a server older than
// priorities or due dates sends neither. ClosedAt is null on an open issue, and Children is the
// issue's visible children when the read asked for them.
type UpdateBasis struct {
	Key              string              `json:"key"`
	Project          string              `json:"project"`
	Status           string              `json:"status"`
	Parent           *string             `json:"parent"`
	LastSeq          int64               `json:"last_seq"`
	Labels           []string            `json:"labels"`
	ExternalLinks    []IssueExternalLink `json:"external_links"`
	AdvancesRevision Clearable[int64]    `json:"advances_revision"`
	DueDate          Clearable[string]   `json:"due_date"`
	ClosedAt         *string             `json:"closed_at"`
	Children         *[]IssueChild       `json:"children,omitempty"`
}

// Updated is the answer of PATCH /api/v2/issues/{key}: the issue after the write, its last event
// sequence, its blocked-by links, the advice of the write, and NeedsChange, the keys that a write of
// needs_add or needs_remove added or removed. A server older than those members sends no
// needs_change.
type Updated[Advice any] struct {
	Written
	LastSeq     *int64       `json:"last_seq"`
	Needs       *[]string    `json:"needs"`
	BlockedBy   []string     `json:"blocked_by"`
	NeedsChange *NeedsChange `json:"needs_change"`
	Advice      *Advice      `json:"advice"`
}

// NeedsChange is the keys whose blocked-by links a write added and removed.
type NeedsChange struct {
	Added   []string `json:"added"`
	Removed []string `json:"removed"`
}

// StateChanged is the answer of PUT /api/v2/issues/{key}/state: the named issue after the write,
// and each issue whose status or parent the write changed.
type StateChanged struct {
	Issue   Written       `json:"issue"`
	Changed []StateChange `json:"changed"`
}

// StateChange is one issue that a state write changed: its status after the write and its parent,
// null when the write unlinked it.
type StateChange struct {
	Key    string  `json:"key"`
	Status string  `json:"status"`
	Parent *string `json:"parent"`
}

// CloseInput is the body of POST /api/v2/issues/{key}/close, the reasoned close of an ended issue.
type CloseInput struct {
	RequestID        string `json:"request_id"`
	ExpectedRevision int64  `json:"expected_revision"`
	Reason           string `json:"reason"`
}

// CloseRecord is the answer of POST /api/v2/issues/{key}/close.
type CloseRecord struct {
	RequestID string `json:"request_id"`
	Outcome   string `json:"outcome"`
	Reason    string `json:"reason"`
	Revision  int64  `json:"revision"`
}

// IssueRow is one row of GET /api/v2/issues as dispatch issue update reads it: the key, the status
// and the parent.
type IssueRow struct {
	Key    string  `json:"key"`
	Status string  `json:"status"`
	Parent *string `json:"parent"`
}

// ArchitectureSource is one row of GET /api/v2/projects/{key}/architecture-sources.
type ArchitectureSource struct {
	Repo string `json:"repo"`
}

// ResolveQuery asks GET /api/v2/issues for the issues that import the external issue Ref.
type ResolveQuery struct {
	Ref string
}

// Values encodes the reference.
func (q ResolveQuery) Values() url.Values {
	return url.Values{"ref": {q.Ref}}
}

// ListPageQuery asks a list for the page of at most Limit rows that starts at Offset, in the
// project Project when it is not empty.
type ListPageQuery struct {
	Project string
	Limit   int
	Offset  int
}

// Values encodes the project, the limit and the offset.
func (q ListPageQuery) Values() url.Values {
	values := url.Values{"limit": {strconv.Itoa(q.Limit)}, "offset": {strconv.Itoa(q.Offset)}}
	if q.Project != "" {
		values.Set("project", q.Project)
	}
	return values
}

// DuplicateRefusal is the body of the 409 POSSIBLE_DUPLICATE that POST /api/v2/issues answers
// when the new issue is a near copy of open issues: Candidates names each of them.
type DuplicateRefusal struct {
	Code       string               `json:"code"`
	Candidates []DuplicateCandidate `json:"candidates"`
}
