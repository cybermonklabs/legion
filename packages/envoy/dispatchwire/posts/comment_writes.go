package posts

import "github.com/sjawhar/envoy/dispatchwire/issues"

// Mention is one party that a post names, a session, a role or a person, as a target such as
// role:reviewer or person:someone.
type Mention = struct {
	Target string `json:"target" required:"true"`
}

// PostAct is the body of a write on one post that carries nothing but its writer, such as the
// delete of a message. Actor is nil when the credential names the writer.
type PostAct struct {
	Actor *issues.Actor `json:"actor,omitempty"`
}

// PostEdit is the body of an edit of a comment or a message: the whole new body and its writer.
type PostEdit struct {
	Body  string        `json:"body"`
	Actor *issues.Actor `json:"actor,omitempty"`
}

// CommentPost is a new comment of an issue or a project document with its writer, the body of
// POST /api/v2/issues/{key}/comments and POST /api/v2/artifacts/{id}/comments.
type CommentPost struct {
	CommentCreate
	Actor *issues.Actor `json:"actor,omitempty"`
}

// AgentComment is a post to one session in its own conversation, the body of POST
// /api/v2/agents/{session_id}/comments: the body, the post it replies to and the block of that
// post, the parties it names, and how it arrives, btw, aside or steer. It has no actor: the
// signed-in person writes it.
type AgentComment struct {
	Body         string    `json:"body"`
	ReplyTo      *string   `json:"reply_to,omitempty"`
	ReplyToBlock *string   `json:"reply_to_block,omitempty"`
	Mentions     []Mention `json:"mentions,omitempty"`
	Delivery     string    `json:"delivery,omitempty"`
}

// MessagePost is a new message of an issue, the body of POST /api/v2/issues/{key}/messages.
type MessagePost struct {
	Body           string        `json:"body"`
	InReplyTo      *string       `json:"in_reply_to,omitempty"`
	InReplyToBlock *string       `json:"in_reply_to_block,omitempty"`
	Actor          *issues.Actor `json:"actor,omitempty"`
}

// MessageAnswer is a session's answer to one delivery of a message of a direct conversation with
// its writer, the body of POST /api/v2/messages/{id}/replies.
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
