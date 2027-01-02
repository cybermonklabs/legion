package gateway

import (
	"fmt"
	"strings"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
)

// admit holds an input to its caller's authority before anything commits. Only the relay caller
// attaches a reply grant, and the input's delivery id then derives from the grant, so the same
// delivery is one input and one turn however often the relay sends it; no other input may take a
// delivery id of that form. Only the assigning caller gives Legion-assigned work. A relayed input
// that acts for the target session itself, or an Envoy message that the session sent to itself,
// is the session's own post, which starts no turn of it.
func (c *conn) admit(in *event.Input, sid uuid.UUID, actor event.Actor, origin *listenerwire.AnswerOrigin, attempt int) error {
	relay := c.g.opts.RelayActor
	relayed := event.Relayed(actor, relay)
	if relayed && actor.Kind == event.ActorSession && actor.ID == sid.String() {
		return actorRefusal(sid.String(), legionacp.ErrOwnInput, "the input acts for the session itself: its own post starts no turn")
	}
	if in.Source == event.SourceAssignment && (c.g.opts.AssignActor == (event.Actor{}) || actor != c.g.opts.AssignActor) {
		return actorRefusal(sid.String(), legionacp.ErrForbidden, fmt.Sprintf("%s may not give assigned work", actor))
	}
	if origin == nil {
		if strings.HasPrefix(in.DeliveryID, event.AnswerDeliveryPrefix) {
			return actorRefusal(sid.String(), legionacp.ErrForbidden, fmt.Sprintf(
				"the delivery id %q is of the form the relay's messages take; an input without an answer origin may not use it", in.DeliveryID))
		}
		return nil
	}
	if !relayed {
		return actorRefusal(sid.String(), legionacp.ErrForbidden, fmt.Sprintf("%s may not attach an answer origin; only the relay may", actor))
	}
	if !origin.Valid() {
		return invalidParams("the answer origin %+v does not name a recipient, a delivery, a known route and a destination", *origin)
	}
	if origin.Route == listenerwire.AnswerEnvoySend && origin.Origin == sid.String() {
		return actorRefusal(sid.String(), legionacp.ErrOwnInput, "the Envoy message came from the session itself: its own post starts no turn")
	}
	if want := event.AnswerSource(origin.Route); in.Source != want {
		return invalidParams("a message whose reply takes %s has source %s, not %s", origin.Route, want, in.Source)
	}
	if in.Source == event.SourceDispatch && attempt < 1 {
		return invalidParams("a message answered in Dispatch needs its delivery attempt, 1 or more; got %d", attempt)
	}
	grant := *origin
	in.AnswerOrigin, in.AnswerAttempt, in.DeliveryID = &grant, attempt, event.AnswerDeliveryID(grant)
	return nil
}
