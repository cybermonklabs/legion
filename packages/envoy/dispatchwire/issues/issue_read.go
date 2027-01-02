package issues

import (
	"net/url"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/dispatchwire/legion"
)

// IssueStart carries only live wait facts read by Dispatch.
type IssueStart[Legion any] struct {
	Legion          *Legion `json:"legion,omitempty"`
	StartWait       string  `json:"start_wait,omitempty" enum:"daemon_not_configured,daemon_unreachable,dependency,capacity,approval,held,awaiting_daemon"`
	StartHoldReason string  `json:"start_hold_reason,omitempty"`
}

// IssueReadFields holds the issue fields a command needs to display a summary.
type IssueReadFields[Artifact, Ask any] struct {
	IssueAddress
	IssueStart[legion.LegionIssueRead]
	IssueArtifacts[Artifact]
	Project          string              `json:"project"`
	Title            string              `json:"title"`
	Status           string              `json:"status"`
	Parent           *string             `json:"parent"`
	BlockedBy        []string            `json:"blocked_by"`
	UnmetBlockers    []string            `json:"unmet_blockers,omitzero"`
	LastSeq          int                 `json:"last_seq"`
	Labels           []string            `json:"labels"`
	Assignee         *string             `json:"assignee"`
	ResolvedPriority *int                `json:"resolved_priority"`
	PriorityFrom     *string             `json:"priority_from"`
	Route            *string             `json:"route"`
	ResolvedRepo     *string             `json:"resolved_repo"`
	DueDate          *string             `json:"due_date"`
	ExternalLinks    []IssueExternalLink `json:"external_links"`
	OpenAsks         *[]Ask              `json:"open_asks,omitempty"`
	Children         *[]IssueChild       `json:"children,omitempty"`
}

// IssueExternalLink is a link from a Dispatch issue to another tracker.
type IssueExternalLink struct {
	URL  string `json:"url"`
	Kind string `json:"kind,omitempty"`
}

// IssueChild is the summary of one visible child of the issue.
type IssueChild struct {
	Key    string `json:"key"`
	Title  string `json:"title"`
	Status string `json:"status"`
}

// IssueReadV2Query selects fields or a historical cut for an issue.
type IssueReadV2Query struct {
	dispatchwire.AsOfQuery `dispatch:"private"`
	Include                []string `query:"include,comma" enum:"blocks,comment_count,open_asks,children,progress,design_gates,reach,referenced_by_count,legion,blocker_evidence,plan_needs,pull_request,approval_gate,conversation_nodes,check_in,check_in_reminders,timeline,milestones"`
	Exclude                []string `query:"exclude,comma" enum:"artifacts"`
}

// Values encodes the requested issue parts.
func (q IssueReadV2Query) Values() url.Values {
	values := make(url.Values)
	if q.AsOf != "" {
		values.Set("as_of", q.AsOf)
	}
	if len(q.Include) != 0 {
		values.Set("include", strings.Join(q.Include, ","))
	}
	if len(q.Exclude) != 0 {
		values.Set("exclude", strings.Join(q.Exclude, ","))
	}
	return values
}
