package api

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/deliverymask"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A reader reads about a session it does not see (access.SessionClause) what it would read about a
// session id that does not exist, in the form package deliverymask writes: a mention's or a
// message's delivery state and error, on the post (deliveries[], and a comment's mentions[]) and in
// its receipt (comment.delivery, message.delivery), name no title, capability or pin of that
// session, and neither its message.accepted nor its message.withdrawn is read, nor the withdrawal
// on its attempt. The mask is applied to what a reader is answered and to nothing else: the send,
// the stored attempt and every reader of it that delivers keep the true state, and so does a
// reader who sees the session. A stop's withdrawal of a message its stopper does not read is
// stored too, on the attempt and in its message.withdrawn, while the stop's answer leaves it out
// as it leaves out a message that does not exist (recordWithdrawals). With no private project and
// no limited member a viewer sees every session (model.Viewer.SeesEveryProject), and no read here
// costs a statement.

// hiddenDeliverySessions is the set of sessionIDs the request's viewer does not see: those
// sessionsSeenThrough does not answer, read through q, which sends the viewer. It is nil, and
// reads nothing, for a context with no viewer (the server's own work, the relay's page) or a viewer
// that sees every project. A session id that no store holds is in it too, and its delivery reads
// as it was stored: the mask of a missing id is what a missing id stores.
func hiddenDeliverySessions(ctx context.Context, q queryer, sessionIDs []string) (map[string]bool, error) {
	viewer, ok := store.ViewerFrom(ctx)
	if !ok || viewer.SeesEveryProject() {
		return nil, nil
	}
	ids := slices.Compact(slices.Sorted(slices.Values(sessionIDs)))
	if len(ids) > 0 && ids[0] == "" {
		ids = ids[1:]
	}
	if len(ids) == 0 {
		return nil, nil
	}
	seen, err := sessionsSeenThrough(ctx, q, ids)
	if err != nil {
		return nil, err
	}
	hidden := map[string]bool{}
	for _, id := range ids {
		if !seen[id] {
			hidden[id] = true
		}
	}
	if len(hidden) == 0 {
		return nil, nil
	}
	return hidden, nil
}

// hiddenDeliverySessionsOfAnswer is hiddenDeliverySessions for the answer of a write that has
// committed, which a failed read can no longer refuse: it then counts every one of sessionIDs as
// hidden, so the answer names none the reader may not see, and logs why.
func hiddenDeliverySessionsOfAnswer(ctx context.Context, q queryer, sessionIDs []string) map[string]bool {
	hidden, err := hiddenDeliverySessions(ctx, q, sessionIDs)
	if err == nil {
		return hidden
	}
	slog.Warn("dispatch: a written post's answer could not read which delivery sessions its writer sees, so it masks every one", "error", err)
	hidden = map[string]bool{}
	for _, id := range sessionIDs {
		if id != "" {
			hidden[id] = true
		}
	}
	return hidden
}

// maskCommentDeliveryReads masks, in each of comments, every delivery attempt and mention row
// whose session the request's viewer does not see (deliverymask.MaskComments), and reduces each
// actor of such a session that it carries (reduceCommentActors), in one read of the sessions
// both turn on: the comment reads every reader is answered (hydrateCommentSideTables). A keyed
// write's run reduces no actor here (keyedRun): its key keeps them whole, and the keyed layer
// reduces them as it delivers the answer.
func maskCommentDeliveryReads(ctx context.Context, q queryer, comments ...*model.Comment) error {
	sessions := deliverymask.CommentSessions(comments)
	keyed := keyedRun(ctx)
	if !keyed {
		sessions = commentActorSessions(sessions, comments)
	}
	hidden, err := hiddenDeliverySessions(ctx, q, sessions)
	if err != nil {
		return err
	}
	deliverymask.MaskComments(hidden, comments)
	if !keyed {
		reduceCommentActors(hidden, comments)
	}
	return nil
}

// keyedRun reports whether ctx is a keyed write's run of its handler (keyedWrites). Hydration
// leaves its actors whole for the key; WriteJSON sends a reduced copy to the reader.
func keyedRun(ctx context.Context) bool {
	_, keyed := ctx.Value(requestKeyClaimKey{}).(requestKeyClaim)
	return keyed
}

// maskCommentDeliveryAnswer is maskCommentDeliveryReads's delivery mask for the answer of a write
// that has committed: the comment a write created and a Retry of its mention
// (hiddenDeliverySessionsOfAnswer). WriteJSON reduces the answer's actors while keeping the
// unreduced bytes for a keyed write.
func maskCommentDeliveryAnswer(ctx context.Context, q queryer, comments ...*model.Comment) {
	deliverymask.MaskComments(hiddenDeliverySessionsOfAnswer(ctx, q, deliverymask.CommentSessions(comments)), comments)
}

// commentActorSessions is sessions with each session appended whose sight decides how an actor of
// comments reads (deliverymask.AppendActorSessions): each one's author, resolver and deleter, and
// the deleter of the post its reply quotes.
func commentActorSessions(sessions []string, comments []*model.Comment) []string {
	for _, comment := range comments {
		sessions = deliverymask.AppendActorSessions(sessions, comment.Author)
		sessions = appendActorSessionsOf(sessions, comment.ResolvedBy, comment.DeletedBy)
		if comment.ReplyBlock != nil {
			sessions = appendActorSessionsOf(sessions, comment.ReplyBlock.DeletedBy)
		}
	}
	return sessions
}

// reduceCommentActors sets each actor of comments that commentActorSessions reads to what a reader
// that does not see hidden reads (deliverymask.ReduceActor): a new actor, and a new reply block for
// a quote whose deleter it reduces, so nothing a published value shares is written.
func reduceCommentActors(hidden map[string]bool, comments []*model.Comment) {
	if len(hidden) == 0 {
		return
	}
	for _, comment := range comments {
		comment.Author, _ = deliverymask.ReduceActor(hidden, comment.Author)
		comment.ResolvedBy = reducedActorOf(hidden, comment.ResolvedBy)
		comment.DeletedBy = reducedActorOf(hidden, comment.DeletedBy)
		comment.ReplyBlock = reducedReplyBlock(hidden, comment.ReplyBlock)
	}
}

// queuesForUnknownSessions is whether this server queues a message for a session no store of the
// listener's holds (mayQueueForUnknownSession).
func (s *server) queuesForUnknownSessions() bool {
	return s.deps.AgentPublisher != nil
}

// maskMessageDeliveryReads masks, in each of messages, every delivery attempt whose session the
// request's viewer does not see (deliverymask.MaskMessages), and reduces each actor of such a
// session that it carries (reduceMessageActors), in one read of the sessions both turn on: every
// message read a reader is answered. A keyed write's run reduces no actor here, as a comment's
// does not (maskCommentDeliveryReads).
func (s *server) maskMessageDeliveryReads(ctx context.Context, q queryer, messages ...*model.Message) error {
	sessions := deliverymask.MessageSessions(messages)
	keyed := keyedRun(ctx)
	if !keyed {
		sessions = messageActorSessions(sessions, messages)
	}
	hidden, err := hiddenDeliverySessions(ctx, q, sessions)
	if err != nil || hidden == nil {
		return err
	}
	facts, err := deliverymask.ReadMessageFacts(ctx, q, deliverymask.HiddenMessageAttempts(hidden, messages))
	if err != nil {
		return err
	}
	deliverymask.MaskMessages(hidden, facts, s.queuesForUnknownSessions(), messages)
	if !keyed {
		reduceMessageActors(hidden, messages)
	}
	return nil
}

// maskMessageDeliveryAnswer is maskMessageDeliveryReads's delivery mask for the answer of a write
// that has committed: the message a write created and a Retry of it (hiddenDeliverySessionsOfAnswer).
// Where the facts of a hidden attempt could not be read, it reads as a session route's queue, which
// names no session either. The answer's actors are reduced where it is delivered, as a comment's
// are (maskCommentDeliveryAnswer).
func (s *server) maskMessageDeliveryAnswer(ctx context.Context, q queryer, messages ...*model.Message) {
	hidden := hiddenDeliverySessionsOfAnswer(ctx, q, deliverymask.MessageSessions(messages))
	if hidden == nil {
		return
	}
	facts, err := deliverymask.ReadMessageFacts(ctx, q, deliverymask.HiddenMessageAttempts(hidden, messages))
	if err != nil {
		slog.Warn("dispatch: a written message's answer could not read how its hidden deliveries would settle", "error", err)
	}
	deliverymask.MaskMessages(hidden, facts, s.queuesForUnknownSessions(), messages)
}

// messageActorSessions is sessions with each session appended whose sight decides how an actor of
// messages reads: each one's author and deleter, the sender who asked for each of its attempts, and
// the deleter of the post its reply quotes.
func messageActorSessions(sessions []string, messages []*model.Message) []string {
	for _, message := range messages {
		sessions = deliverymask.AppendActorSessions(sessions, message.Author)
		sessions = appendActorSessionsOf(sessions, message.DeletedBy)
		for _, attempt := range message.Deliveries {
			sessions = appendActorSessionsOf(sessions, attempt.RequestedBy)
		}
		if message.ReplyBlock != nil {
			sessions = appendActorSessionsOf(sessions, message.ReplyBlock.DeletedBy)
		}
	}
	return sessions
}

// reduceMessageActors sets each actor of messages that messageActorSessions reads to what a reader
// that does not see hidden reads: a new actor, a new list of attempts where one's sender is
// reduced, and a new reply block for a quote whose deleter is, so nothing a published value shares
// is written.
func reduceMessageActors(hidden map[string]bool, messages []*model.Message) {
	if len(hidden) == 0 {
		return
	}
	for _, message := range messages {
		message.Author, _ = deliverymask.ReduceActor(hidden, message.Author)
		message.DeletedBy = reducedActorOf(hidden, message.DeletedBy)
		message.ReplyBlock = reducedReplyBlock(hidden, message.ReplyBlock)
		copied := false
		for index, attempt := range message.Deliveries {
			requestedBy := reducedActorOf(hidden, attempt.RequestedBy)
			if requestedBy == attempt.RequestedBy {
				continue
			}
			if !copied {
				message.Deliveries, copied = slices.Clone(message.Deliveries), true
			}
			message.Deliveries[index].RequestedBy = requestedBy
		}
	}
}

// appendActorSessionsOf is sessions with each session appended whose sight decides how each of
// actors, nil or not, reads.
func appendActorSessionsOf(sessions []string, actors ...*model.Actor) []string {
	for _, actor := range actors {
		if actor != nil {
			sessions = deliverymask.AppendActorSessions(sessions, *actor)
		}
	}
	return sessions
}

// reducedActorOf is actor as a reader that does not see hidden reads it: actor itself, nil
// included, where that changes nothing, and else a new actor.
func reducedActorOf(hidden map[string]bool, actor *model.Actor) *model.Actor {
	if actor == nil {
		return nil
	}
	reduced, changed := deliverymask.ReduceActor(hidden, *actor)
	if !changed {
		return actor
	}
	return &reduced
}

// reducedReplyBlock is block, a reply's quote, as a reader that does not see hidden reads it: the
// block itself where its deleter reads whole, and else a copy with its deleter reduced.
func reducedReplyBlock(hidden map[string]bool, block *model.ReplyBlock) *model.ReplyBlock {
	if block == nil {
		return nil
	}
	deletedBy := reducedActorOf(hidden, block.DeletedBy)
	if deletedBy == block.DeletedBy {
		return block
	}
	copied := *block
	copied.DeletedBy = deletedBy
	return &copied
}

// attachMessageDeliveries sets on each of messages its attempts of deliveries, read by message id
// (loadMessageDeliveries), and masks them as every message read a reader is answered is masked: an
// attempt to a session the reader does not see reads as one to a session id that does not exist
// (maskMessageDeliveryReads).
func (s *server) attachMessageDeliveries(
	ctx context.Context, q queryer, deliveries map[string][]model.MessageDelivery, messages ...*model.Message,
) error {
	for _, message := range messages {
		message.Deliveries = deliveries[message.ID]
	}
	return s.maskMessageDeliveryReads(ctx, q, messages...)
}

// pointersOf is a pointer to each of items, for a mask that rewrites them in place.
func pointersOf[T any](items []T) []*T {
	pointers := make([]*T, len(items))
	for index := range items {
		pointers[index] = &items[index]
	}
	return pointers
}

// maskDeliveryEvents is events as the request's viewer reads them: each receipt of a session the
// viewer does not see as the receipt of a session id that does not exist
// (deliverymask.MaskPayload), each mention row and attempt a comment or message event carries of
// one masked as the post's own read masks it, and no message.accepted or message.withdrawn of one,
// in events' own order. Each event's actor, and each actor, act and role holder its payload holds
// where the event contracts place one (deliverymask.EventActorSites), reads as one of a session id
// that does not exist too: an actor of such a session as its kind and id alone, an act as its
// session alone (deliverymask.ReduceActor, deliverymask.MaskPayloadActors), and a role holder
// left out of its list. The sessions all of it turns on are read in one statement.
// The payload of every comment, suggestion and message event (eventTypeHoldsBody), the only events
// whose payload names a delivery session (deliverymask.ReadPosted), is answered in jsonb's key
// order (deliverymask.Canonical), rewritten or not, and whether it names a session or not. A stored
// payload is in jsonb's order, and so is one the mask rewrites, but attachPostMarks encodes again,
// through a map that lists its keys in alphabetical order, each event of an edited or a deleted post
// whose kind carries the post's body (postBodyEventKinds): the order of its keys would otherwise
// tell a post that names a hidden session, or a role whose holder is hidden, which the mask
// rewrites, from one that names a session id that does not exist or a role nobody holds, which it
// leaves as it is. So is a payload of any other event whose sites the mask reads that is held as
// the typed value a write published rather than as the bytes the database returned. changed
// reports, for each event answered, whether its payload or its actor was rewritten or its payload
// put in that order, so a caller holding an encoding of the event (the live events socket) encodes
// that one again. With no viewer, or one that sees every project, it answers events as they are
// and reads nothing. A stored event is never rewritten: the log is the record of what happened,
// and only what is read is masked.
func (s *server) maskDeliveryEvents(ctx context.Context, q queryer, events []model.Event) ([]model.Event, []bool, error) {
	viewer, ok := store.ViewerFrom(ctx)
	if !ok || viewer.SeesEveryProject() {
		return events, nil, nil
	}
	found := make([]deliverymask.Posted, len(events))
	payloads := make([]json.RawMessage, len(events))
	ids := []string{}
	for index, event := range events {
		payloads[index] = eventPayloadJSON(event)
		found[index] = deliverymask.ReadPosted(event.Type, payloads[index])
		ids = append(ids, found[index].Sessions()...)
		ids = deliverymask.AppendActorSessions(ids, event.Actor)
		actors, err := deliverymask.PayloadActorSessions(event.Type, payloads[index])
		if err != nil {
			return events, nil, fmt.Errorf("read the sessions %s %d names: %w", event.Type, event.ID, err)
		}
		ids = append(ids, actors...)
	}
	hidden, err := hiddenDeliverySessions(ctx, q, ids)
	if err != nil {
		return events, nil, err
	}
	keys := []deliverymask.MessageAttempt{}
	for index, event := range events {
		keys = append(keys, found[index].HiddenAttempts(event.Type, hidden)...)
	}
	facts, err := deliverymask.ReadMessageFacts(ctx, q, keys)
	if err != nil {
		return nil, nil, err
	}
	queues := s.queuesForUnknownSessions()
	masked := make([]model.Event, 0, len(events))
	changed := make([]bool, 0, len(events))
	for index, event := range events {
		payload, rewritten, drop, err := deliverymask.MaskPayload(event.Type, event.ID, payloads[index], found[index], hidden, facts, queues)
		if err != nil {
			return nil, nil, err
		}
		if drop {
			continue
		}
		if !rewritten {
			payload = payloads[index]
		}
		actors, actorsRewritten, err := deliverymask.MaskPayloadActors(event.Type, payload, hidden)
		if err != nil {
			return nil, nil, fmt.Errorf("mask the actors of %s %d: %w", event.Type, event.ID, err)
		}
		if actorsRewritten {
			payload, rewritten = actors, true
		}
		_, raw := event.Payload.(json.RawMessage)
		switch {
		case rewritten:
			event.Payload = payload
		case eventTypeHoldsBody(event.Type) || (!raw && len(deliverymask.EventActorSites[event.Type]) > 0):
			ordered, err := deliverymask.Canonical(payloads[index])
			if err != nil {
				return nil, nil, fmt.Errorf("order the payload of %s %d: %w", event.Type, event.ID, err)
			}
			event.Payload, rewritten = ordered, true
		}
		if actor, reduced := deliverymask.ReduceActor(hidden, event.Actor); reduced {
			event.Actor, rewritten = actor, true
		}
		masked = append(masked, event)
		changed = append(changed, rewritten)
	}
	return masked, changed, nil
}
