package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"slices"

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
// capability (deliverymask.MaskPayload). On a role route that reader is the role's next holder,
// unknown, so a holder can be sent its own role mention with no pin, as a copy kept on the lane
// is. Each try reads the paired private-project and limited-member facts in its existing claim
// statement (dispatch_delivery_frame_limits), as the owner with search_path pinned, and passes
// them only to that try's frame. A failed fact read sends nothing and takes the existing
// frameUnreadFailure retry. With no private project and no limited member the frame keeps its
// bytes and masking adds no statement, including a session-authored frame to another session.

// outboundFrame is one frame Dispatch sends: the event it delivers and its delivery's own fields
// (attempt, mode and the like), encoded as {"event":..., "delivery":...}. A frame on a role route
// is read for the project of the event's owner (model.Event.IssueKey, ArtifactID; frameReader).
type outboundFrame struct {
	Event    model.Event `json:"event"`
	Delivery any         `json:"delivery"`
}

// encodeFrame is frame as the reader of its send to session reads it (frameEvent), encoded. role
// is the role the send is marked with, "" for none (routeRole).
func (s *server) encodeFrame(ctx context.Context, frame outboundFrame, role, session string, limits deliverymask.Limits) ([]byte, error) {
	if limits.Failure != "" {
		return nil, fmt.Errorf("read the delivery frame's limits: %s", limits.Failure)
	}
	event, err := s.frameEvent(ctx, frame.Event, role, session, limits)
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

// frameEvent is event as the reader of its send to session, marked with role, may read it (the
// file's comment): each delivery of a session the reader may not learn of in the form of a
// session id that does not exist (deliverymask.MaskPayload), and so each actor and act of such a
// session, the event's own and each its payload holds where the event contracts place one, a
// reply's quote of a deleted post among them (deliverymask.ReduceActor,
// deliverymask.MaskPayloadActors). A masked payload is decoded into the Go type of the payload it
// masks, so the frame lists its keys as the same frame about a session id that does not exist does.
func (s *server) frameEvent(ctx context.Context, event model.Event, role, session string, limits deliverymask.Limits) (model.Event, error) {
	payload := eventPayloadJSON(event)
	found := deliverymask.ReadPosted(event.Type, payload)
	named := deliverymask.AppendActorSessions(found.Sessions(), event.Actor)
	actors, err := deliverymask.PayloadActorSessions(event.Type, payload)
	if err != nil {
		return event, fmt.Errorf("read the sessions the frame of %s names: %w", event.Type, err)
	}
	named = append(named, actors...)
	if role == "" {
		// A session always sees itself, so a frame on its own subject that names no other session
		// is judged by nothing.
		named = slices.DeleteFunc(named, func(id string) bool { return id == "" || id == session })
	}
	if len(named) == 0 {
		return event, nil
	}
	pool, err := s.sightPool()
	if err != nil {
		return event, err
	}
	readers := deliverymask.NewReadersWithLimits(pool, limits)
	if hides, err := readers.MayHide(ctx); err != nil || !hides {
		return event, err
	}
	reader, err := s.frameReader(ctx, event, role, session)
	if err != nil {
		return event, err
	}
	hidden, err := readers.Hidden(ctx, reader, named)
	if err != nil || len(hidden) == 0 {
		return event, err
	}
	facts, err := deliverymask.ReadMessageFacts(ctx, pool, found.HiddenAttempts(event.Type, hidden))
	if err != nil {
		return event, err
	}
	masked, rewritten, _, err := deliverymask.MaskPayload(event.Type, event.ID, payload, found, hidden, facts, s.queuesForUnknownSessions())
	if err != nil {
		return event, err
	}
	if !rewritten {
		masked = payload
	}
	reducedActors, actorsRewritten, err := deliverymask.MaskPayloadActors(event.Type, masked, hidden)
	if err != nil {
		return event, err
	}
	if actorsRewritten {
		masked, rewritten = reducedActors, true
	}
	if actor, reduced := deliverymask.ReduceActor(hidden, event.Actor); reduced {
		event.Actor = actor
	}
	if !rewritten {
		return event, nil
	}
	value := reflect.New(reflect.TypeOf(event.Payload))
	if err := json.Unmarshal(masked, value.Interface()); err != nil {
		return event, fmt.Errorf("decode the masked payload of %s: %w", event.Type, err)
	}
	event.Payload = value.Elem().Interface()
	return event, nil
}

// frameReader is who reads event's frame sent to session, marked with role: the session itself,
// on its own subject, and, for a send marked with a role, whoever holds the role next, since the
// listener may keep the copy on the role's kept lane for its holder (sendResolvedDelivery): the
// reader of a subject many sessions may read, for the project of the event's owner, as the outbox
// reads its copy on that lane.
func (s *server) frameReader(ctx context.Context, event model.Event, role, session string) (deliverymask.Reader, error) {
	if role == "" {
		return deliverymask.SessionReader(session), nil
	}
	project, err := s.deliveryProject(ctx, event.IssueKey, event.ArtifactID)
	if err != nil {
		return deliverymask.Reader{}, err
	}
	return deliverymask.SharedReader(project), nil
}

// frameUnreadFailure is the failure a send records when Dispatch could not judge or encode what
// session may learn of from its frame (encodeFrame): nothing was sent, and the next try judges it
// again (sightUnreadPrefix). The recorded text names the session alone, since the attempt's error
// reaches every reader of the delivery and err can name a person a reader's sight was read for;
// err is logged.
func frameUnreadFailure(session string, err error) string {
	slog.Warn("dispatch: a delivery frame was not judged, so nothing was sent", "session", session, "error", err)
	return sightUnreadPrefix + "could not judge what session " + session + " may learn of from its frame, so nothing was sent"
}
