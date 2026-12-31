// Package legion holds the public JSON shapes of what Dispatch stores of a Legion daemon.
package legion

import (
	"encoding/json"
	"time"
)

// ProjectControllerWrite names the sessions of a project's controller, without the member actor,
// which names its writer. Dispatch tells a null member from an absent one.
type ProjectControllerWrite struct {
	Session       json.RawMessage `json:"session" required:"true"`
	StatusSession json.RawMessage `json:"status_session"`
	Revision      json.RawMessage `json:"revision"`
}

// ProjectControllerRecord is a project's controller as Dispatch stores it.
type ProjectControllerRecord struct {
	Session       *string    `json:"session"`
	StatusSession *string    `json:"status_session"`
	WrittenAt     *time.Time `json:"written_at"`
	Revision      *int64     `json:"revision" minimum:"0"`
}

// OutageInput starts or ends an outage that a daemon met.
type OutageInput struct {
	Action    string `json:"action" required:"true"`
	Item      int64  `json:"item" required:"true"`
	Effect    int64  `json:"effect" required:"true"`
	Kind      string `json:"kind,omitempty"`
	Subject   string `json:"subject,omitempty"`
	Episode   int64  `json:"episode,omitempty"`
	LastError string `json:"last_error,omitempty"`
}

// OutageRecord names the issue that Dispatch holds for an outage.
type OutageRecord struct {
	Project string `json:"project"`
	Item    int64  `json:"item"`
	Issue   string `json:"issue"`
	Ended   bool   `json:"ended"`
}

// AdmissionBlocks lists each project that has a Legion daemon setting.
type AdmissionBlocks struct {
	Projects []AdmissionBlock `json:"projects" nullable:"false"`
}

// AdmissionBlock is the newest admission block that Dispatch stored of a project, or nil if it has
// none.
type AdmissionBlock struct {
	Project    string     `json:"project"`
	Admission  *Admission `json:"admission"`
	ObservedAt *time.Time `json:"observed_at"`
}

// Admission is what a project's daemon admitted, and what waits.
type Admission struct {
	Active    []string       `json:"active,omitempty"`
	Blocked   []BlockedIssue `json:"blocked,omitempty"`
	Cap       *int           `json:"cap,omitempty"`
	P0Holders *int           `json:"p0Holders,omitempty"`
	Rank      *AdmissionRank `json:"rank,omitempty"`
	Trees     []string       `json:"trees,omitempty"`
	Waiting   []string       `json:"waiting,omitempty"`
}

// AdmissionRank is the order that the daemon admitted by.
type AdmissionRank struct {
	Order   []string    `json:"order" nullable:"false"`
	ReadAt  *time.Time  `json:"readAt"`
	Setting string      `json:"setting,omitempty" enum:"priority_first,board_rank_alone"`
	Unread  *RankUnread `json:"unread"`
}

// BlockedIssue is a waiting issue and the open issues that block it.
type BlockedIssue struct {
	BlockedBy []string `json:"blockedBy,omitzero"`
	Issue     string   `json:"issue"`
}

// RankUnread says since when the daemon could read no order, and why.
type RankUnread struct {
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
}
