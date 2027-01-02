package posts

import "github.com/sjawhar/envoy/dispatchwire/issues"

// CommentState is a state that PUT /api/v2/comments/{id}/state sets on a comment's thread.
type CommentState string

const (
	// CommentOpen reopens the thread of a comment.
	CommentOpen CommentState = "open"
	// CommentResolved resolves the thread of a comment.
	CommentResolved CommentState = "resolved"
	// CommentAccepted accepts a suggestion: its replacement goes into the document as a new
	// version, and its thread is resolved.
	CommentAccepted CommentState = "accepted"
	// CommentRejected rejects a suggestion: it leaves the document, and its thread is resolved.
	CommentRejected CommentState = "rejected"
)

// CommentStateChange is the body of PUT /api/v2/comments/{id}/state: the new state of the
// comment's thread and its writer. Actor is nil when the credential names the writer.
type CommentStateChange struct {
	State CommentState  `json:"state"`
	Actor *issues.Actor `json:"actor,omitempty"`
}
