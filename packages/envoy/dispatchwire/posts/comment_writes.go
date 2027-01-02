package posts

import "github.com/sjawhar/envoy/dispatchwire/issues"

// PostAct is the body of a write on one post that carries nothing but its writer: a resolve, a
// reopen, an accept or a reject of a comment, a delete of a comment or a message, and a follow or
// an unfollow of a comment thread. Actor is nil when the credential names the writer.
type PostAct struct {
	Actor *issues.Actor `json:"actor,omitempty"`
}

// PostEdit is the body of an edit of a comment or a message: the whole new body and its writer.
type PostEdit struct {
	Body  string        `json:"body"`
	Actor *issues.Actor `json:"actor,omitempty"`
}

// CommentPost is a new comment of an issue or a project document with its writer, the body of
// POST /api/v1/issues/{key}/comments and POST /api/v2/artifacts/{id}/comments.
type CommentPost struct {
	CommentCreate
	Actor *issues.Actor `json:"actor,omitempty"`
}

// MessagePost is a new message of an issue, the body of POST /api/v2/issues/{key}/messages.
type MessagePost struct {
	Body           string        `json:"body"`
	InReplyTo      *string       `json:"in_reply_to,omitempty"`
	InReplyToBlock *string       `json:"in_reply_to_block,omitempty"`
	Actor          *issues.Actor `json:"actor,omitempty"`
}

// MessageAnswer is a session's answer to one delivery of a message of a direct conversation with
// its writer, the body of POST /api/v1/messages/{id}/reply.
type MessageAnswer struct {
	Body    string        `json:"body"`
	Attempt int           `json:"attempt"`
	Actor   *issues.Actor `json:"actor,omitempty"`
}

// AgentMessage is a message to one session in its own conversation, the body of POST
// /api/v2/agents/{session_id}/messages. Delivery is btw, aside or steer.
type AgentMessage struct {
	Body      string  `json:"body"`
	Delivery  string  `json:"delivery"`
	InReplyTo *string `json:"in_reply_to,omitempty"`
}

// Follower is one session that follows a comment thread. How is the first reason that applies:
// explicit, writer, document or spec.
type Follower struct {
	SessionID string  `json:"session_id"`
	How       string  `json:"how"`
	Title     *string `json:"title,omitempty"`
}

// CommentFollowers is the answer of GET /api/v1/comments/{id}/followers.
type CommentFollowers struct {
	Followers []Follower `json:"followers"`
}

// Subscriber is one session subscribed to an issue. State is live, unresponsive or stopped, or
// nil when unknown.
type Subscriber struct {
	SessionID            string  `json:"session_id"`
	State                *string `json:"state,omitempty"`
	Title                *string `json:"title,omitempty"`
	LastSeen             int64   `json:"last_seen"`
	UnsubscribeRequested *bool   `json:"unsubscribe_requested,omitempty"`
}

// SubscriberPage is one page of GET /api/v2/issues/{key}/subscribers.
type SubscriberPage struct {
	Items []Subscriber `json:"items"`
	Total int          `json:"total"`
}

// SuggestionPost is a new suggestion with its writer: the anchor of the quoted text, the
// replacement and an optional rationale, the body of the comment routes of an issue and a project
// document.
type SuggestionPost struct {
	Body       *string          `json:"body,omitempty"`
	Anchor     *AnchorInput     `json:"anchor"`
	Suggestion SuggestionChange `json:"suggestion"`
	Actor      *issues.Actor    `json:"actor,omitempty"`
}

// SuggestionChange is the replacement text of a suggestion.
type SuggestionChange struct {
	ReplaceWith string `json:"replace_with"`
}
