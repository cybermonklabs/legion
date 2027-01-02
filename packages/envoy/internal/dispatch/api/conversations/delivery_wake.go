package conversations

import "github.com/sjawhar/envoy/internal/dispatch/model"

// deliveryWake is the wake flag of a delivery of event (listenerwire.MessageBody.Wake): true for a
// person's own comment, message, mention, reply or answer to an ask, and false for every other
// event, such as an edit, a resolution, a receipt, an issue update or anything an agent wrote. A
// person's credential acting for a session writes as that session (model.Actor.ActingSession), so
// what it writes wakes nobody either. The relay judges a comment's edit by the event it frames: an
// edit that names someone new is framed as a comment.created of the editor's, so a person's edit
// that mentions a session wakes it, and an agent's own edit does not.
func deliveryWake(event model.Event) bool {
	if event.Actor.Kind != "user" || event.Actor.ActingSession() != "" {
		return false
	}
	switch event.Type {
	case model.CommentCreated.Type(), model.CommentAnswered.Type(),
		model.MessageCreated.Type(), model.MessageAnswered.Type(),
		model.AskAnswered.Type():
		return true
	}
	return false
}
