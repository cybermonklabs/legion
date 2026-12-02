package api

import (
	"context"
	"encoding/json"
	"log/slog"
	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/deliverymask"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A reader reads about a session it does not see (access.SessionClause) what it would read about a
// session id that does not exist (spec R7 of INFRA-6668), in the form package deliverymask writes:
// a mention's or a message's delivery state and error, on the post (deliveries[], and a comment's
// mentions[]) and in its receipt (comment.delivery, message.delivery), name no title, capability
// or pin of that session, and its message.accepted is not read. The mask is applied to what a
// reader is answered and to nothing else: the send, the stored attempt and every reader of it that
// delivers keep the true state, and so does a reader who sees the session. With no private project
// a viewer sees every session (model.Viewer.SeesEveryProject), and no read here costs a statement.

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
// whose session the request's viewer does not see (deliverymask.MaskComments): the comment reads every reader
// is answered (hydrateCommentSideTables).
func maskCommentDeliveryReads(ctx context.Context, q queryer, comments ...*model.Comment) error {
	hidden, err := hiddenDeliverySessions(ctx, q, deliverymask.CommentSessions(comments))
	if err != nil {
		return err
	}
	deliverymask.MaskComments(hidden, comments)
	return nil
}

// maskCommentDeliveryAnswer is maskCommentDeliveryReads for the answer of a write that has
// committed: the comment a write created and a Retry of its mention
// (hiddenDeliverySessionsOfAnswer).
func maskCommentDeliveryAnswer(ctx context.Context, q queryer, comments ...*model.Comment) {
	deliverymask.MaskComments(hiddenDeliverySessionsOfAnswer(ctx, q, deliverymask.CommentSessions(comments)), comments)
}

// queuesForUnknownSessions is whether this server queues a message for a session no store of the
// listener's holds (mayQueueForUnknownSession).
func (s *server) queuesForUnknownSessions() bool {
	return s.deps.AgentPublisher != nil
}

// maskMessageDeliveryReads masks, in each of messages, every delivery attempt whose session the
// request's viewer does not see (deliverymask.MaskMessages): every message read a reader is answered.
func (s *server) maskMessageDeliveryReads(ctx context.Context, q queryer, messages ...*model.Message) error {
	hidden, err := hiddenDeliverySessions(ctx, q, deliverymask.MessageSessions(messages))
	if err != nil || hidden == nil {
		return err
	}
	facts, err := deliverymask.ReadMessageFacts(ctx, q, deliverymask.HiddenMessageAttempts(hidden, messages))
	if err != nil {
		return err
	}
	deliverymask.MaskMessages(hidden, facts, s.queuesForUnknownSessions(), messages)
	return nil
}

// maskMessageDeliveryAnswer is maskMessageDeliveryReads for the answer of a write that has
// committed: the message a write created and a Retry of it (hiddenDeliverySessionsOfAnswer). Where
// the facts of a hidden attempt could not be read, it reads as a session route's queue, which names
// no session either.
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

// messagePointers is a pointer to each of messages, for a mask that rewrites them in place.
func messagePointers(messages []model.Message) []*model.Message {
	pointers := make([]*model.Message, len(messages))
	for index := range messages {
		pointers[index] = &messages[index]
	}
	return pointers
}

// maskDeliveryEvents is events as the request's viewer reads them: each receipt of a session the
// viewer does not see as the receipt of a session id that does not exist (deliverymask.MaskPayload), each mention row and attempt a comment or message event carries of one
// masked as the post's own read masks it, and no message.accepted of one, in events' own order.
// changed reports, for each event answered, whether its payload was rewritten, so a caller holding
// an encoding of the event (the live events socket) encodes that one again. With no viewer, or one
// that sees every project, it answers events as they are and reads nothing. A stored event is never
// rewritten: the log is the record of what happened, and only what is read is masked.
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
	}
	hidden, err := hiddenDeliverySessions(ctx, q, ids)
	if err != nil || hidden == nil {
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
		if rewritten {
			event.Payload = payload
		}
		masked = append(masked, event)
		changed = append(changed, rewritten)
	}
	return masked, changed, nil
}

// treatHiddenAsMissing makes each of targets, a broadcast's selected sessions as
// resolveBroadcastTargets judged them, whose session the request's viewer does not see the target
// a session id that does not exist is: left out with "no live session" and no title. Such a
// session is sent nothing: a copy to it would be a direct message to a session its writer cannot
// see, which row security refuses its writer, and BroadcastClause hides every broadcast with such a
// copy from her.
func treatHiddenAsMissing(ctx context.Context, q queryer, targets []broadcastTarget) error {
	ids := make([]string, len(targets))
	for index, target := range targets {
		ids[index] = target.sessionID
	}
	hidden, err := hiddenDeliverySessions(ctx, q, ids)
	if err != nil || hidden == nil {
		return err
	}
	for index, target := range targets {
		if hidden[target.sessionID] {
			targets[index].title, targets[index].reason = "", noLiveSessionPrefix
		}
	}
	return nil
}
