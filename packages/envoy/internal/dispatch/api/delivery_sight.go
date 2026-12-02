package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A reader reads about a session it does not see (access.SessionClause) what it would read about a
// session id that does not exist (spec R7 of INFRA-6668): a mention's or a message's delivery state
// and error, on the post (deliveries[], and a comment's mentions[]) and in its receipt
// (comment.delivery, message.delivery), name no title, capability or pin of that session, and a
// session that does not exist accepts no message, so its message.accepted is not read either. The
// mask is applied to what a reader is answered and to nothing else: the send, the stored attempt
// and every reader of it that delivers (the sender, the sweep, retryableDeliveryFailure, the outbox)
// keep the true state, and so does a reader who sees the session. With no private project a viewer
// sees every session (model.Viewer.SeesEveryProject), and no read here costs a statement.
//
// What a session id that does not exist reads is what Dispatch stores for one, field by field:
//   - a mention of session:<id> resolves to no session (resolveDeliveryTarget's "no live session
//     <id>", which resolveMentionTarget keeps as the resolve error and pins no session for), sends
//     with that failure (sendResolvedDelivery) and settles failed with it once the take-over window
//     ends (retryableDeliveryFailure): no session_id, envelope, duplicate or reply. A mention of a
//     role whose holder the reader does not see reads as a role no session holds, whose lookup
//     answers the listener client's not-found (deliveryErrorText of dispatchenvoy.ErrNotFound).
//   - a message to session:<id> fails its send the same way, and Dispatch then queues it itself
//     (mayQueueForUnknownSession, queueForUnknownSession): queued with no error, its attempt still
//     naming the id, unless the send asks for a running session (connected_only, or a model or
//     thinking switch: isSessionSwitch), which keeps "no live session <id>", or the message's
//     project is one a session with no record does not see (a private one: no tie, list or reach
//     covers it), which withheldFromSession fails with the withheld text. Its receipt names no
//     title, and nothing accepts it or replies to it. A message to a role whose holder the reader
//     does not see reads as a role no session holds: failed with the lookup's not-found, naming no
//     session.
//
// A pending attempt stays pending: a missing id's is pending too until its send settles.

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

// missingTargetFailure is the failure a delivery to target records where no session the reader may
// learn of holds it: "no live session <id>" for a session route (resolveDeliveryTarget), and the
// listener client's not-found for a role route, the answer a role no session holds gets.
func missingTargetFailure(target string) string {
	route, err := model.ParseRoute(target)
	if err != nil {
		return noLiveSessionPrefix
	}
	if route.Kind == "role" {
		return deliveryErrorText(dispatchenvoy.ErrNotFound)
	}
	return noLiveSessionPrefix + " " + route.ID
}

// mentionAttemptSession is the session a mention's attempt or mention row counts under
// (model.MentionSession): its pin, else the session its session:<id> target names.
func mentionAttemptSession(sessionID *string, target string) (string, bool) {
	return model.MentionSession(deref(sessionID), target)
}

// missingMention is attempt as a mention of its target reads where no session holds it. An attempt
// with no state is one a read at a past time leaves out (leaveOutUndatedAttempts), and stays as it
// is.
func missingMention(attempt model.CommentDelivery) model.CommentDelivery {
	if attempt.State == "" {
		return attempt
	}
	failure := missingTargetFailure(attempt.Target)
	attempt.SessionID = nil
	attempt.EnvelopeID = nil
	attempt.Duplicate = false
	attempt.ReplyID = nil
	attempt.ResolveError = &failure
	if attempt.State == "pending" {
		attempt.Error = nil
		return attempt
	}
	attempt.State = "failed"
	attempt.Error = &failure
	return attempt
}

// maskCommentDeliveryReads masks, in each of comments, every delivery attempt and mention row
// whose session the request's viewer does not see (missingMention): the comment reads every reader
// is answered (hydrateCommentSideTables).
func maskCommentDeliveryReads(ctx context.Context, q queryer, comments ...*model.Comment) error {
	hidden, err := hiddenDeliverySessions(ctx, q, commentDeliverySessions(comments))
	if err != nil {
		return err
	}
	maskCommentDeliveries(hidden, comments)
	return nil
}

// maskCommentDeliveryAnswer is maskCommentDeliveryReads for the answer of a write that has
// committed: the comment a write created and a Retry of its mention
// (hiddenDeliverySessionsOfAnswer).
func maskCommentDeliveryAnswer(ctx context.Context, q queryer, comments ...*model.Comment) {
	maskCommentDeliveries(hiddenDeliverySessionsOfAnswer(ctx, q, commentDeliverySessions(comments)), comments)
}

// commentDeliverySessions is every session comments' attempts and mention rows count under.
func commentDeliverySessions(comments []*model.Comment) []string {
	ids := []string{}
	for _, comment := range comments {
		for _, attempt := range comment.Deliveries {
			if id, ok := mentionAttemptSession(attempt.SessionID, attempt.Target); ok {
				ids = append(ids, id)
			}
		}
		for _, mention := range comment.Mentions {
			if id, ok := mentionAttemptSession(mention.SessionID, mention.Target); ok {
				ids = append(ids, id)
			}
		}
	}
	return ids
}

// maskCommentDeliveries masks each attempt and mention row of comments whose session is hidden.
func maskCommentDeliveries(hidden map[string]bool, comments []*model.Comment) {
	if hidden == nil {
		return
	}
	for _, comment := range comments {
		for index, attempt := range comment.Deliveries {
			if id, ok := mentionAttemptSession(attempt.SessionID, attempt.Target); ok && hidden[id] {
				comment.Deliveries[index] = missingMention(attempt)
			}
		}
		for index, mention := range comment.Mentions {
			if id, ok := mentionAttemptSession(mention.SessionID, mention.Target); ok && hidden[id] {
				comment.Mentions[index].SessionID = nil
			}
		}
	}
}

// messageAttempt names one attempt of one message.
type messageAttempt struct {
	messageID string
	attempt   int
}

// missingMessageFacts is what a send of one attempt to a session id that does not exist turns on
// (missingMessageOutcome): the attempt row's connected_only, the stored message a model or
// thinking switch is judged on (isSessionSwitch), and the project of the message's issue with
// whether it is public, the one kind of project a session with no record sees.
type missingMessageFacts struct {
	connectedOnly bool
	message       model.Message
	project       string
	public        bool
}

// missingMessageFactsQuery reads missingMessageFacts for each attempt of $1 (message ids) and $2
// (attempt numbers), through the request's viewer, who reads the message.
const missingMessageFactsQuery = `
	select k.message_id::text, k.attempt, coalesce(d.connected_only is not null, false),
	       m.issue_key, m.broadcast_id, m.author, m.body,
	       coalesce(p.key, ''), coalesce(p.visibility = 'public', true)
	from unnest($1::uuid[], $2::int[]) as k (message_id, attempt)
	join messages m on m.id = k.message_id
	left join message_deliveries d on d.message_id = k.message_id and d.attempt = k.attempt
	left join issues i on i.key = m.issue_key
	left join projects p on p.key = i.project_key`

// readMissingMessageFacts reads missingMessageFacts for attempts, in one statement.
func readMissingMessageFacts(ctx context.Context, q queryer, attempts []messageAttempt) (map[messageAttempt]missingMessageFacts, error) {
	facts := make(map[messageAttempt]missingMessageFacts, len(attempts))
	if len(attempts) == 0 {
		return facts, nil
	}
	messageIDs := make([]string, len(attempts))
	numbers := make([]int32, len(attempts))
	for index, attempt := range attempts {
		messageIDs[index] = attempt.messageID
		numbers[index] = int32(attempt.attempt)
	}
	rows, err := q.Query(ctx, missingMessageFactsQuery, messageIDs, numbers)
	if err != nil {
		return nil, fmt.Errorf("read how a send to a session the reader does not see would settle: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var key messageAttempt
		var fact missingMessageFacts
		var author []byte
		if err := rows.Scan(&key.messageID, &key.attempt, &fact.connectedOnly,
			&fact.message.IssueKey, &fact.message.BroadcastID, &author, &fact.message.Body,
			&fact.project, &fact.public); err != nil {
			return nil, fmt.Errorf("scan how a send to a session the reader does not see would settle: %w", err)
		}
		if err := json.Unmarshal(author, &fact.message.Author); err != nil {
			return nil, fmt.Errorf("decode the author of message %s: %w", key.messageID, err)
		}
		facts[key] = fact
	}
	return facts, rows.Err()
}

// missingMessageOutcome is how an attempt of a message to target in mode delivery, settled in
// state, reads where no session the reader may learn of holds target (the package comment above):
// its state and its failure, "" for none. queues is whether this server queues a message for a
// session no store of the listener's holds (it has a publisher: mayQueueForUnknownSession).
func missingMessageOutcome(target, delivery, state string, fact missingMessageFacts, queues bool) (string, string) {
	if state == "" || state == "pending" {
		return state, ""
	}
	route, err := model.ParseRoute(target)
	if err != nil || route.Kind != "session" {
		return "failed", missingTargetFailure(target)
	}
	if !queues || fact.connectedOnly || isSessionSwitch(fact.message, delivery) {
		return "failed", missingTargetFailure(target)
	}
	if fact.project != "" && !fact.public {
		return "failed", projectWithheldPrefix + "session " + route.ID + " does not see project " + fact.project + ", so nothing was sent"
	}
	return "queued", ""
}

// missingMessage is attempt, of a message to target, as it reads where no session the reader may
// learn of holds target (missingMessageOutcome): naming the session a session route names, and
// none for a role route, with nothing duplicate, accepted or replied. An attempt with no state is
// one a read at a past time leaves out, and stays as it is.
func missingMessage(target string, attempt model.MessageDelivery, fact missingMessageFacts, queues bool) model.MessageDelivery {
	if attempt.State == "" {
		return attempt
	}
	state, failure := missingMessageOutcome(target, attempt.Delivery, attempt.State, fact, queues)
	attempt.State = state
	attempt.Error = nil
	if failure != "" {
		// A failed send minted no envelope and repeated nothing (sendResolvedDelivery).
		attempt.Error = &failure
		attempt.EnvelopeID = nil
		attempt.Duplicate = false
	}
	// A queued one keeps its envelope and its duplicate: the stream answers a repeat under the
	// attempt's key the same way whoever the key names (queueForUnknownSession), as the listener
	// does for a session it holds.
	if route, err := model.ParseRoute(target); err != nil || route.Kind != "session" {
		attempt.SessionID = ""
	}
	attempt.ReplyID = nil
	attempt.AcceptedAt = nil
	attempt.AcceptedAs = nil
	return attempt
}

// queuesForUnknownSessions is whether this server queues a message for a session no store of the
// listener's holds (mayQueueForUnknownSession).
func (s *server) queuesForUnknownSessions() bool {
	return s.deps.AgentPublisher != nil
}

// maskMessageDeliveryReads masks, in each of messages, every delivery attempt whose session the
// request's viewer does not see (missingMessage): every message read a reader is answered.
func (s *server) maskMessageDeliveryReads(ctx context.Context, q queryer, messages ...*model.Message) error {
	hidden, err := hiddenDeliverySessions(ctx, q, messageDeliverySessions(messages))
	if err != nil || hidden == nil {
		return err
	}
	facts, err := readMissingMessageFacts(ctx, q, hiddenMessageAttempts(hidden, messages))
	if err != nil {
		return err
	}
	maskMessageDeliveries(hidden, facts, s.queuesForUnknownSessions(), messages)
	return nil
}

// maskMessageDeliveryAnswer is maskMessageDeliveryReads for the answer of a write that has
// committed: the message a write created and a Retry of it (hiddenDeliverySessionsOfAnswer). Where
// the facts of a hidden attempt could not be read, it reads as a session route's queue, which names
// no session either.
func (s *server) maskMessageDeliveryAnswer(ctx context.Context, q queryer, messages ...*model.Message) {
	hidden := hiddenDeliverySessionsOfAnswer(ctx, q, messageDeliverySessions(messages))
	if hidden == nil {
		return
	}
	facts, err := readMissingMessageFacts(ctx, q, hiddenMessageAttempts(hidden, messages))
	if err != nil {
		slog.Warn("dispatch: a written message's answer could not read how its hidden deliveries would settle", "error", err)
	}
	maskMessageDeliveries(hidden, facts, s.queuesForUnknownSessions(), messages)
}

// messagePointers is a pointer to each of messages, for a mask that rewrites them in place.
func messagePointers(messages []model.Message) []*model.Message {
	pointers := make([]*model.Message, len(messages))
	for index := range messages {
		pointers[index] = &messages[index]
	}
	return pointers
}

// messageDeliverySessions is every session messages' attempts name.
func messageDeliverySessions(messages []*model.Message) []string {
	ids := []string{}
	for _, message := range messages {
		for _, attempt := range message.Deliveries {
			ids = append(ids, attempt.SessionID)
		}
	}
	return ids
}

// hiddenMessageAttempts is each attempt of messages whose session is hidden.
func hiddenMessageAttempts(hidden map[string]bool, messages []*model.Message) []messageAttempt {
	keys := []messageAttempt{}
	for _, message := range messages {
		for _, attempt := range message.Deliveries {
			if hidden[attempt.SessionID] {
				keys = append(keys, messageAttempt{message.ID, attempt.Attempt})
			}
		}
	}
	return keys
}

// maskMessageDeliveries masks each attempt of messages whose session is hidden.
func maskMessageDeliveries(hidden map[string]bool, facts map[messageAttempt]missingMessageFacts, queues bool, messages []*model.Message) {
	for _, message := range messages {
		for index, attempt := range message.Deliveries {
			if hidden[attempt.SessionID] {
				message.Deliveries[index] = missingMessage(messageTarget(message.Target), attempt,
					facts[messageAttempt{message.ID, attempt.Attempt}], queues)
			}
		}
	}
}

// postedDeliveries is what one event's payload holds of deliveries: the session a receipt names (a
// comment.delivery's pin, else the session its target names; a message.delivery's and a
// message.accepted's session_id), and the mention rows and attempts a comment or a message event
// carries with its post (model.CommentEventPayload and model.MessageEventPayload embed the post).
type postedDeliveries struct {
	receiptSession string
	receipt        bool
	// A message receipt's attempt, which the facts of a hidden one are read for.
	receiptAttempt messageAttempt
	mentions       []model.Mention
	comments       []model.CommentDelivery
	messageID      string
	messageTarget  string
	messages       []model.MessageDelivery
}

// readPostedDeliveries reads what event's payload holds of deliveries; nothing for an event of any
// other kind, and for a payload that does not decode.
func readPostedDeliveries(event model.Event) postedDeliveries {
	payload := eventPayloadJSON(event)
	var found postedDeliveries
	switch {
	case event.Type == "comment.delivery":
		var receipt model.CommentDeliveryEventPayload
		if json.Unmarshal(payload, &receipt) == nil {
			found.receiptSession, found.receipt = mentionAttemptSession(receipt.SessionID, receipt.Target)
		}
	case event.Type == "message.delivery" || event.Type == "message.accepted":
		var receipt struct {
			MessageID string `json:"message_id"`
			Attempt   int    `json:"attempt"`
			SessionID string `json:"session_id"`
		}
		if json.Unmarshal(payload, &receipt) == nil && receipt.SessionID != "" {
			found.receiptSession, found.receipt = receipt.SessionID, true
			found.receiptAttempt = messageAttempt{receipt.MessageID, receipt.Attempt}
		}
	case strings.HasPrefix(event.Type, "comment.") || strings.HasPrefix(event.Type, "suggestion."):
		var post struct {
			Mentions   []model.Mention         `json:"mentions"`
			Deliveries []model.CommentDelivery `json:"deliveries"`
		}
		if json.Unmarshal(payload, &post) == nil {
			found.mentions, found.comments = post.Mentions, post.Deliveries
		}
	case strings.HasPrefix(event.Type, "message."):
		var post struct {
			ID         string                  `json:"id"`
			Target     *string                 `json:"target"`
			Deliveries []model.MessageDelivery `json:"deliveries"`
		}
		if json.Unmarshal(payload, &post) == nil {
			found.messageID, found.messageTarget, found.messages = post.ID, messageTarget(post.Target), post.Deliveries
		}
	}
	return found
}

// sessions is every session found names, beside the message attempts among them.
func (found postedDeliveries) sessions() []string {
	ids := []string{}
	if found.receipt {
		ids = append(ids, found.receiptSession)
	}
	for _, mention := range found.mentions {
		if id, ok := mentionAttemptSession(mention.SessionID, mention.Target); ok {
			ids = append(ids, id)
		}
	}
	for _, attempt := range found.comments {
		if id, ok := mentionAttemptSession(attempt.SessionID, attempt.Target); ok {
			ids = append(ids, id)
		}
	}
	for _, attempt := range found.messages {
		ids = append(ids, attempt.SessionID)
	}
	return ids
}

// hiddenAttempts is each message attempt found names whose session is hidden.
func (found postedDeliveries) hiddenAttempts(eventType string, hidden map[string]bool) []messageAttempt {
	keys := []messageAttempt{}
	if found.receipt && eventType == "message.delivery" && hidden[found.receiptSession] {
		keys = append(keys, found.receiptAttempt)
	}
	for _, attempt := range found.messages {
		if hidden[attempt.SessionID] {
			keys = append(keys, messageAttempt{found.messageID, attempt.Attempt})
		}
	}
	return keys
}

// maskDeliveryEvents is events as the request's viewer reads them: each receipt of a session the
// viewer does not see as the receipt of a session id that does not exist (missingMention,
// missingMessageOutcome), each mention row and attempt a comment or message event carries of one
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
	found := make([]postedDeliveries, len(events))
	ids := []string{}
	for index, event := range events {
		found[index] = readPostedDeliveries(event)
		ids = append(ids, found[index].sessions()...)
	}
	hidden, err := hiddenDeliverySessions(ctx, q, ids)
	if err != nil || hidden == nil {
		return events, nil, err
	}
	keys := []messageAttempt{}
	for index, event := range events {
		keys = append(keys, found[index].hiddenAttempts(event.Type, hidden)...)
	}
	facts, err := readMissingMessageFacts(ctx, q, keys)
	if err != nil {
		return nil, nil, err
	}
	queues := s.queuesForUnknownSessions()
	masked := make([]model.Event, 0, len(events))
	changed := make([]bool, 0, len(events))
	for index, event := range events {
		payload, rewritten, drop, err := maskEventPayload(event, found[index], hidden, facts, queues)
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

// maskEventPayload is event's payload as its reader reads it (maskDeliveryEvents): rewritten where
// it names a delivery to a hidden session, with its other keys as stored so a key a later release
// adds stays, and drop for a message.accepted of a hidden session.
func maskEventPayload(
	event model.Event, found postedDeliveries, hidden map[string]bool,
	facts map[messageAttempt]missingMessageFacts, queues bool,
) (payload json.RawMessage, rewritten, drop bool, err error) {
	if found.receipt && hidden[found.receiptSession] && event.Type == "message.accepted" {
		return nil, false, true, nil
	}
	var keys map[string]json.RawMessage
	decode := func() error {
		if keys != nil {
			return nil
		}
		return json.Unmarshal(eventPayloadJSON(event), &keys)
	}
	set := func(key string, value any) error {
		if err := decode(); err != nil {
			return err
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			return err
		}
		keys[key] = encoded
		return nil
	}
	if found.receipt && hidden[found.receiptSession] {
		if err := decode(); err != nil {
			return nil, false, false, fmt.Errorf("decode %s %d: %w", event.Type, event.ID, err)
		}
		switch event.Type {
		case "comment.delivery":
			var receipt model.CommentDeliveryEventPayload
			if err := json.Unmarshal(eventPayloadJSON(event), &receipt); err != nil {
				return nil, false, false, fmt.Errorf("decode comment.delivery %d: %w", event.ID, err)
			}
			delete(keys, "duplicate")
			err = errors.Join(set("session_id", nil), set("state", "failed"),
				set("error", missingTargetFailure(receipt.Target)), set("reply_id", nil))
		case "message.delivery":
			var receipt model.MessageDeliveryEventPayload
			if err := json.Unmarshal(eventPayloadJSON(event), &receipt); err != nil {
				return nil, false, false, fmt.Errorf("decode message.delivery %d: %w", event.ID, err)
			}
			state, failure := missingMessageOutcome(receipt.Target, receipt.Delivery, receipt.State,
				facts[messageAttempt{receipt.MessageID, receipt.Attempt}], queues)
			err = errors.Join(set("state", state), set("title", ""))
			if failure == "" {
				delete(keys, "error")
			} else {
				delete(keys, "duplicate")
				err = errors.Join(err, set("error", failure))
			}
			if route, parseErr := model.ParseRoute(receipt.Target); parseErr != nil || route.Kind != "session" {
				err = errors.Join(err, set("session_id", ""))
			}
		}
		if err != nil {
			return nil, false, false, fmt.Errorf("encode %s %d: %w", event.Type, event.ID, err)
		}
		rewritten = true
	}
	post := model.Comment{Mentions: slices.Clone(found.mentions), Deliveries: slices.Clone(found.comments)}
	if len(post.Mentions)+len(post.Deliveries) > 0 {
		maskCommentDeliveries(hidden, []*model.Comment{&post})
		if !slices.Equal(mentionPins(post.Mentions), mentionPins(found.mentions)) {
			if err := set("mentions", post.Mentions); err != nil {
				return nil, false, false, fmt.Errorf("encode %s %d: %w", event.Type, event.ID, err)
			}
			rewritten = true
		}
		if !slices.EqualFunc(post.Deliveries, found.comments, sameCommentAttempt) {
			if err := set("deliveries", post.Deliveries); err != nil {
				return nil, false, false, fmt.Errorf("encode %s %d: %w", event.Type, event.ID, err)
			}
			rewritten = true
		}
	}
	if len(found.messages) > 0 {
		target := found.messageTarget
		message := model.Message{ID: found.messageID, Target: &target, Deliveries: slices.Clone(found.messages)}
		maskMessageDeliveries(hidden, facts, queues, []*model.Message{&message})
		if !slices.EqualFunc(message.Deliveries, found.messages, sameMessageAttempt) {
			if err := set("deliveries", message.Deliveries); err != nil {
				return nil, false, false, fmt.Errorf("encode %s %d: %w", event.Type, event.ID, err)
			}
			rewritten = true
		}
	}
	if !rewritten {
		return nil, false, false, nil
	}
	encoded, err := json.Marshal(keys)
	if err != nil {
		return nil, false, false, fmt.Errorf("encode %s %d: %w", event.Type, event.ID, err)
	}
	return encoded, true, false, nil
}

// mentionPins is each mention row's pin, "" for none, which is all a mask changes of a row.
func mentionPins(mentions []model.Mention) []string {
	pins := make([]string, len(mentions))
	for index, mention := range mentions {
		pins[index] = deref(mention.SessionID)
	}
	return pins
}

// sameCommentAttempt and sameMessageAttempt report whether a mask left an attempt as it was: the
// fields a mask changes are the ones compared.
func sameCommentAttempt(a, b model.CommentDelivery) bool {
	return a.State == b.State && deref(a.Error) == deref(b.Error) && deref(a.ResolveError) == deref(b.ResolveError) &&
		deref(a.SessionID) == deref(b.SessionID) && deref(a.EnvelopeID) == deref(b.EnvelopeID) &&
		a.Duplicate == b.Duplicate && deref(a.ReplyID) == deref(b.ReplyID)
}

func sameMessageAttempt(a, b model.MessageDelivery) bool {
	return a.State == b.State && deref(a.Error) == deref(b.Error) && a.SessionID == b.SessionID &&
		deref(a.EnvelopeID) == deref(b.EnvelopeID) && a.Duplicate == b.Duplicate &&
		deref(a.ReplyID) == deref(b.ReplyID) && (a.AcceptedAt == nil) == (b.AcceptedAt == nil)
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
