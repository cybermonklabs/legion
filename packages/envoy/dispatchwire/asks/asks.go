// Package asks holds the public JSON shapes of Dispatch's asks: the bodies that open, reword,
// close, answer and follow an ask, and the answers that those routes and the ask lists give.
package asks

import (
	"github.com/sjawhar/envoy/dispatchwire/issues"
	"github.com/sjawhar/envoy/dispatchwire/posts"
)

// Option is one selectable option of an ask.
type Option struct {
	ID          string `json:"id,omitempty"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// Create opens an ask on an issue or on a document, and says what its writer made of the
// comparison with earlier answers.
type Create struct {
	Question   string             `json:"question"`
	Options    []Option           `json:"options,omitempty"`
	Multiple   *bool              `json:"multiple,omitempty"`
	Urgency    string             `json:"urgency,omitempty"`
	Anchor     *posts.AnchorInput `json:"anchor,omitempty"`
	Under      *string            `json:"under,omitempty"`
	After      *string            `json:"after,omitempty"`
	RespondsTo *string            `json:"responds_to,omitempty"`
	Comparison string             `json:"comparison,omitempty"`
	Force      bool               `json:"force,omitempty"`
	Unread     bool               `json:"unread,omitempty"`
	Actor      *issues.Actor      `json:"actor,omitempty"`
}

// Edit rewords an open ask. A member that is nil stays as it is.
type Edit struct {
	Question    *string       `json:"question,omitempty"`
	Options     *[]Option     `json:"options,omitempty"`
	Multiple    *bool         `json:"multiple,omitempty"`
	Urgency     *string       `json:"urgency,omitempty"`
	DeleteCount *int64        `json:"delete_count,omitempty"`
	Actor       *issues.Actor `json:"actor,omitempty"`
}

// Resolve closes an ask with no answer: state is retracted or resolved.
type Resolve struct {
	State  string        `json:"state"`
	Reason string        `json:"reason"`
	Actor  *issues.Actor `json:"actor,omitempty"`
}

// AnswerInput records a person's answer to an ask. ExpectedEditedAt is the version of the
// question that the answer was given to, and is null when the ask was never edited.
type AnswerInput struct {
	State            string        `json:"state"`
	Selected         []string      `json:"selected"`
	Text             *string       `json:"text"`
	ExpectedEditedAt *string       `json:"expected_edited_at"`
	Actor            *issues.Actor `json:"actor,omitempty"`
}

// Follower is the body of a follow or an unfollow: the session acts through its actor.
type Follower struct {
	Actor *issues.Actor `json:"actor,omitempty"`
}

// Act names the agent that gave a person's answer for them.
type Act struct {
	Session   string `json:"session,omitempty"`
	TokenID   string `json:"token_id,omitempty"`
	TokenName string `json:"token_name,omitempty"`
	Agent     string `json:"agent,omitempty"`
	Run       string `json:"run,omitempty"`
}

// Answer is a person's answer to an ask.
type Answer struct {
	ID       string   `json:"id,omitempty"`
	User     string   `json:"user"`
	At       string   `json:"at,omitempty"`
	Selected []string `json:"selected"`
	Text     *string  `json:"text"`
	Act      *Act     `json:"act,omitempty"`
}

// Resolution is why an ask was closed with no answer.
type Resolution struct {
	Reason string `json:"reason"`
	At     string `json:"at,omitempty"`
}

// Approval is the approval request that an ask carries, where it is one.
type Approval struct {
	ArtifactID       string `json:"artifact_id,omitempty"`
	Name             string `json:"name,omitempty"`
	Version          *int   `json:"version,omitempty"`
	RequestedVersion *int   `json:"requested_version,omitempty"`
}

// Ask is one ask as Dispatch's reads and writes answer it.
type Ask struct {
	ID              string      `json:"id"`
	IssueKey        *string     `json:"issue_key"`
	ArtifactID      *string     `json:"artifact_id,omitempty"`
	BlockID         *string     `json:"block_id,omitempty"`
	Question        string      `json:"question,omitempty"`
	Kind            string      `json:"kind,omitempty"`
	State           string      `json:"state,omitempty"`
	Urgency         string      `json:"urgency,omitempty"`
	Under           *string     `json:"under,omitempty"`
	WaitingOn       string      `json:"waiting_on,omitempty"`
	WaitingOnPerson string      `json:"waiting_on_person,omitempty"`
	EditedAt        *string     `json:"edited_at,omitempty"`
	Answer          *Answer     `json:"answer,omitempty"`
	Resolution      *Resolution `json:"resolution,omitempty"`
	Approval        *Approval   `json:"approval,omitempty"`
	BlockArtifact   *Artifact   `json:"block_artifact,omitempty"`
}

// Artifact names the document an ask stands on.
type Artifact struct {
	ID      string `json:"id"`
	Project string `json:"project,omitempty"`
	Slug    string `json:"slug,omitempty"`
	Name    string `json:"name,omitempty"`
	Primary bool   `json:"primary,omitempty"`
}

// Read is the answer to a read of one ask.
type Read struct {
	Ask Ask `json:"ask"`
}

// Text is the live text of a document, with the count of deletes that a reword of an ask in its
// text names.
type Text struct {
	Markdown    string `json:"markdown"`
	DeleteCount *int64 `json:"delete_count,omitempty"`
}

// OpenAskOwner is the issue or the document an open ask stands on.
type OpenAskOwner struct {
	Issue    *OpenAskIssue    `json:"issue,omitempty"`
	Document *OpenAskDocument `json:"document,omitempty"`
}

// OpenAskIssue names the issue of an open ask.
type OpenAskIssue struct {
	Key   string `json:"key"`
	Title string `json:"title"`
}

// OpenAskDocument names the document of an open ask.
type OpenAskDocument struct {
	Project string `json:"project"`
	Name    string `json:"name"`
	Slug    string `json:"slug,omitempty"`
}

// OpenAsk is one ask that still waits.
type OpenAsk struct {
	ID               string       `json:"id"`
	Ref              string       `json:"ref"`
	Question         string       `json:"question"`
	Kind             string       `json:"kind"`
	Urgency          string       `json:"urgency"`
	AgeSeconds       int64        `json:"age_seconds"`
	Priority         *int         `json:"priority"`
	ResolvedPriority *int         `json:"resolved_priority"`
	PriorityFrom     *string      `json:"priority_from"`
	Owner            OpenAskOwner `json:"owner"`
	WaitingOn        string       `json:"waiting_on"`
	WaitingOnPerson  string       `json:"waiting_on_person"`
}

// OpenAsks is the answer to a list of the open asks of a session or of a project.
type OpenAsks struct {
	SessionID      string    `json:"session_id,omitempty"`
	AsOf           string    `json:"as_of,omitempty"`
	Count          int       `json:"count"`
	WaitingOnHuman int       `json:"waiting_on_human"`
	WaitingOnAgent int       `json:"waiting_on_agent"`
	Asks           []OpenAsk `json:"asks"`
}
