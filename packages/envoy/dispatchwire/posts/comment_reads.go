package posts

import (
	"encoding/json"

	"github.com/sjawhar/envoy/dispatchwire/issues"
)

// CommentRead is the answer of GET /api/v1/comments/{id}: the comment that the id names.
type CommentRead struct {
	Comment Comment `json:"comment"`
}

// Comment is a comment as Dispatch answers a read or a write of it. IssueKey names the issue that
// owns it, ArtifactID the project document, and DirectSessionID the session of a direct
// conversation. Lost, on an accepted suggestion, is true when a change made at the same time took
// the replacement out of the live document, and null when Dispatch could not confirm it.
type Comment struct {
	ID              string           `json:"id"`
	IssueKey        *string          `json:"issue_key"`
	ArtifactID      *string          `json:"artifact_id,omitempty"`
	Anchor          *CommentAnchor   `json:"anchor,omitempty"`
	BlockArtifact   *CommentArtifact `json:"block_artifact,omitempty"`
	DirectSessionID *string          `json:"direct_session_id,omitempty"`
	ReplyTo         *string          `json:"reply_to,omitempty"`
	Answers         *string          `json:"answers,omitempty"`
	Body            string           `json:"body"`
	Author          *issues.Actor    `json:"author,omitempty"`
	Deliveries      []Delivery       `json:"deliveries,omitempty"`
	Under           *string          `json:"under,omitempty"`
	JoinedThread    *string          `json:"joined_thread,omitempty"`
	AskID           *string          `json:"ask_id,omitempty"`
	AskWaitingOn    *string          `json:"ask_waiting_on,omitempty"`
	Duplicate       *bool            `json:"duplicate,omitempty"`
	Lost            json.RawMessage  `json:"lost,omitempty"`
}

// CommentAnchor is the document passage that a comment marks.
type CommentAnchor struct {
	ArtifactID string `json:"artifact_id"`
}

// CommentArtifact names the document of the block that a comment answers.
type CommentArtifact struct {
	ID string `json:"id"`
}

// Delivery is one attempt to deliver a post to a session.
type Delivery struct {
	Attempt     int     `json:"attempt"`
	Target      string  `json:"target,omitempty"`
	State       string  `json:"state"`
	Delivery    string  `json:"delivery"`
	Error       *string `json:"error,omitempty"`
	SessionID   *string `json:"session_id,omitempty"`
	AcceptedAs  *string `json:"accepted_as,omitempty"`
	WithdrawnAt *string `json:"withdrawn_at,omitempty"`
}

// MessageRead is the answer of GET /api/v1/messages/{id}, and one item of GET
// /api/v1/issues/{key}/messages: a message and its replies.
type MessageRead struct {
	Message Message   `json:"message"`
	Replies []Message `json:"replies,omitempty"`
}

// Message is a message as Dispatch answers a read or a write of it. IssueKey is null for a message
// of a direct conversation.
type Message struct {
	ID         string        `json:"id"`
	IssueKey   *string       `json:"issue_key"`
	Body       string        `json:"body"`
	InReplyTo  *string       `json:"in_reply_to,omitempty"`
	Author     *issues.Actor `json:"author,omitempty"`
	Deliveries []Delivery    `json:"deliveries,omitempty"`
	Duplicate  *bool         `json:"duplicate,omitempty"`
}

// CommentDocument is the part of GET /api/v2/artifacts/{id} that names a comment's document: its
// project and slug, and the issue that owns it, or nil for a project document.
type CommentDocument struct {
	ID       string  `json:"id"`
	Project  string  `json:"project"`
	Slug     string  `json:"slug"`
	IssueKey *string `json:"issue_key,omitempty"`
}
