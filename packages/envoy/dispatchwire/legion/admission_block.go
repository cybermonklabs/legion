package legion

import "time"

// ProjectAdmissionBlock is the newest admission block that Dispatch stored of a project's daemon.
type ProjectAdmissionBlock struct {
	Project    string           `json:"project"`
	Admission  ProjectAdmission `json:"admission"`
	ObservedAt *time.Time       `json:"observed_at" description:"When Dispatch read the block from the daemon, where the answer says it."`
}

// ProjectAdmission is which issues of a project run, which wait and what holds each. A daemon older
// than a member leaves it out, as it does a list that is empty.
type ProjectAdmission struct {
	Active    []string               `json:"active,omitempty" nullable:"false"`
	Blocked   []ProjectIssueBlocked  `json:"blocked,omitempty" nullable:"false"`
	Cap       *int                   `json:"cap,omitempty"`
	P0Holders *int                   `json:"p0Holders,omitempty"`
	Rank      *ProjectAdmissionOrder `json:"rank,omitempty"`
	Trees     []string               `json:"trees,omitempty" nullable:"false"`
	Waiting   []string               `json:"waiting,omitempty" nullable:"false"`
}

// ProjectAdmissionOrder is the order in which a daemon starts the issues of its project. Unread says
// why it has read no newer one.
type ProjectAdmissionOrder struct {
	Order   []string                `json:"order" nullable:"false"`
	ReadAt  *time.Time              `json:"readAt"`
	Setting string                  `json:"setting,omitempty" enum:"priority_first,board_rank_alone"`
	Unread  *ProjectAdmissionUnread `json:"unread"`
}

// ProjectAdmissionUnread is why a daemon could not read the order, and since when.
type ProjectAdmissionUnread struct {
	Reason string    `json:"reason"`
	Since  time.Time `json:"since"`
}

// ProjectIssueBlocked is an issue that waits for others.
type ProjectIssueBlocked struct {
	BlockedBy []string `json:"blockedBy,omitzero" nullable:"false"`
	Issue     string   `json:"issue"`
}
