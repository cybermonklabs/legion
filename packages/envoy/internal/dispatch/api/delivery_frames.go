package api

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"

	"github.com/sjawhar/envoy/internal/dispatch/deliverymask"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// A frame Dispatch sends itself - a comment mention's and a message's, through the listener
// (sendResolvedDelivery), and the copy of a message it queues for a session no store of the
// listener's holds (queueForUnknownSession) - is a copy of an event bound for one destination: the
// session's own subject, or, for a role route, the role's kept lane, whose copy whoever holds the
// role takes. So it carries another session as the outbox's copy to the same destination carries
// it, by the one rule both read (deliverymask.Readers): truly where the frame's reader sees that
// session, and else in the form of a session id that does not exist, with no pin, title or
// capability (deliverymask.MaskPayload). With no private project and no limited member, and for a
// frame whose event names no session but its reader, a frame is sent as it was before, and only a
// frame that names another session reads anything.

// outboundFrame is one frame Dispatch sends: the event it delivers and its delivery's own fields
// (attempt, mode and the like), encoded as {"event":..., "delivery":...}. issueKey and artifactID
// name the event's owner, whose project a frame on a role route is read for (frameReader); they
// are not encoded.
type outboundFrame struct {
	Event    model.Event `json:"event"`
	Delivery any         `json:"delivery"`

	issueKey   *string
	artifactID *string
}

// encodeFrame is frame as the reader of its send on route to session reads it (frameEvent),
// encoded.
func (s *server) encodeFrame(ctx context.Context, frame outboundFrame, route, session string) ([]byte, error) {
	event, err := s.frameEvent(ctx, frame, route, session)
	if err != nil {
		return nil, err
	}
	frame.Event = event
	encoded, err := json.Marshal(frame)
	if err != nil {
		return nil, fmt.Errorf("encode the delivery frame of %s: %w", frame.Event.Type, err)
	}
	return encoded, nil
}

// frameEvent is frame's event as the reader of its send on route to session may read it (the
// file's comment). A masked payload is decoded into the Go type of the payload it masks, so the
// frame lists its keys as the same frame about a session id that does not exist does.
func (s *server) frameEvent(ctx context.Context, frame outboundFrame, route, session string) (model.Event, error) {
	event := frame.Event
	payload := eventPayloadJSON(event)
	found := deliverymask.ReadPosted(event.Type, payload)
	named := found.Sessions()
	if len(named) == 0 {
		return event, nil
	}
	reader, err := s.frameReader(ctx, frame, route, session)
	if err != nil {
		return event, err
	}
	pool, err := s.sightPool()
	if err != nil {
		return event, err
	}
	hidden, err := deliverymask.NewReaders(pool).Hidden(ctx, reader, named)
	if err != nil || len(hidden) == 0 {
		return event, err
	}
	facts, err := deliverymask.ReadMessageFacts(ctx, pool, found.HiddenAttempts(event.Type, hidden))
	if err != nil {
		return event, err
	}
	masked, rewritten, _, err := deliverymask.MaskPayload(event.Type, event.ID, payload, found, hidden, facts, s.queuesForUnknownSessions())
	if err != nil || !rewritten {
		return event, err
	}
	value := reflect.New(reflect.TypeOf(event.Payload))
	if err := json.Unmarshal(masked, value.Interface()); err != nil {
		return event, fmt.Errorf("decode the masked payload of %s: %w", event.Type, err)
	}
	event.Payload = value.Elem().Interface()
	return event, nil
}

// frameReader is who reads frame sent on route to session: the session itself, on its own
// subject, and, for a route to a role, whoever holds the role next, since the listener may keep
// the copy on the role's kept lane for its holder (sendResolvedDelivery): the reader of a subject
// many sessions may read, for the event's project, as the outbox reads its copy on that lane.
func (s *server) frameReader(ctx context.Context, frame outboundFrame, route, session string) (deliverymask.Reader, error) {
	if routeRole(route) == "" {
		return deliverymask.SessionReader(session), nil
	}
	project, err := s.deliveryProject(ctx, frame.issueKey, frame.artifactID)
	if err != nil {
		return deliverymask.Reader{}, err
	}
	return deliverymask.SharedReader(project), nil
}

// frameUnreadFailure is the failure a send records when Dispatch could not read what session may
// learn of from its frame (encodeFrame): a sight read, which the next try makes again
// (sightUnreadPrefix).
func frameUnreadFailure(session string, err error) string {
	return sightUnreadPrefix + "could not read what session " + session + " may learn of from its frame, so nothing was sent: " + err.Error()
}
