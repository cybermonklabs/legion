package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// A broadcast is one human's message to many sessions. It is a grouping over the targeted
// messages Dispatch already sends, not a second delivery mechanism: every recipient gets an
// ordinary issue-less message aimed at its own session, carrying the broadcast's id, so each
// recipient's thread, retry and reply work exactly as they do for a message sent from one
// agent card. Nothing reads a broadcast to deliver it; the broadcast row only records what
// the recipients share, and GET /api/v1/broadcasts/{id} and GET /api/v2/broadcasts/{id} read
// their messages back (getBroadcast).
//
// A selected session that does not advertise the chosen mode is never switched to another
// one: it is excluded before anything is written, and named in the create response. The mode
// a human picked is part of what they said - a steer interrupts an agent and a btw waits for
// an answer - so silently downgrading it would deliver a different message than the one the
// sender composed. Exclusions are not stored with the broadcast:
// the browser excludes them at compose time from the
// same capability list, and the response covers the race where a session's capabilities or
// liveness changed in between. What the broadcast persists is who was actually sent to.
//
// Broadcasting needs the person scope (its route's OAuthScopes, at /api/v1 its declaration's and
// at /api/v2 the row's), like the one-session route it is built from.

// broadcastResolveConcurrency is how many per-session listener reads a send has in flight
// while it resolves its recipients, and broadcastResolveTimeout is how long the whole
// resolution may take. See resolveBroadcastSessions for why a send needs both.
const broadcastResolveConcurrency = 8

// broadcastResolveTimeout runs on the server's clock (Deps.Clock), as the listener client's
// window on each read does: a test whose stand-in holds a read runs the server on a clocktest
// fake and holds it still, so that neither the budget nor the window ends the read before the
// test lets the listener answer.
const broadcastResolveTimeout = 5 * time.Second

// broadcastResolveAllowance is the budget a send's recipient resolution runs under, on the
// server's clock: broadcastResolveTimeout on every server the deployment builds, since register
// sets no broadcastResolveBudget, and whatever a test set otherwise.
func (s *server) broadcastResolveAllowance() time.Duration {
	return cmp.Or(s.broadcastResolveBudget, broadcastResolveTimeout)
}

// broadcast is what a send's recipients share: who sent it, the body they were all sent, the
// mode it was sent in, and when.
type broadcast struct {
	ID     string      `json:"id"`
	Author model.Actor `json:"author"`
	Body   string      `json:"body"`
	// BodyTree is the ProseMirror tree Body is shown as, present only for a caller that sent
	// `Dispatch-Trees: 1`.
	BodyTree  displaymodel.DisplayTree `json:"body_tree,omitempty"`
	Delivery  string                   `json:"delivery"`
	CreatedAt time.Time                `json:"created_at"`
}

// attachTrees registers the broadcast's body with the request's reader, which fills the tree
// from the table's row of that text or, where there is none, from a reading of it. A broadcast is
// a message, so its body is read in the body mode (displayTreeReader.body), as each recipient's
// copy of it is (shapedMessage.shape).
func (b *broadcast) attachTrees(reader *displayTreeReader) {
	reader.body(&b.BodyTree, b.Body)
}

// broadcastSummary is one row of the broadcast list: the send, how many sessions it reached,
// and how many of them have answered.
type broadcastSummary struct {
	broadcast
	Recipients int `json:"recipients"`
	Replies    int `json:"replies"`
}

// broadcastRecipient is one session's copy of a broadcast: the message it was sent, with its
// delivery attempts, and the replies threaded under it.
type broadcastRecipient struct {
	SessionID string          `json:"session_id"`
	Message   shapedMessage   `json:"message"`
	Replies   []shapedMessage `json:"replies"`
}

// broadcastRead is a broadcast with every recipient's state.
type broadcastRead struct {
	broadcast
	Recipients []broadcastRecipient `json:"recipients"`
}

// broadcastExclusion is a session the sender selected that was not sent to, and why.
type broadcastExclusion struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
	Reason    string `json:"reason"`
}

// broadcastCreated is the create response: what was sent, and what was left out of it.
type broadcastCreated struct {
	broadcastRead
	Excluded []broadcastExclusion `json:"excluded"`
}

// broadcastTarget is one selected session the send resolved: the live row it matched, or the
// reason it was excluded.
type broadcastTarget struct {
	sessionID string
	title     string
	reason    string
}

// createBroadcastInput is the body of POST /api/v1/broadcasts.
type createBroadcastInput struct {
	Body       string   `json:"body" required:"true"`
	Delivery   string   `json:"delivery" required:"true"`
	SessionIDs []string `json:"session_ids" required:"true"`
	// `idempotency_key` stays declared, though the key is the Idempotency-Key header now,
	// so that a body still carrying one - a tab opened before the cutover, which sends the
	// member and no header - is refused by name rather than ignored: a send whose key was
	// dropped would be sent a second time by the press that meant to replay the first.
	IdempotencyKey json.RawMessage `json:"idempotency_key"`
}

// POST /api/v1/broadcasts. A send under an Idempotency-Key commits its broadcast as the key's
// recovery point, and a repeat is answered from it (replayBroadcast) before the registry is read:
// a retry of a send that landed owes nothing to the registry and must not fail because the
// listener is down.
func (s *server) createBroadcast(w http.ResponseWriter, r *http.Request) {
	actor, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	var input createBroadcastInput
	if err := decodeJSON(r, &input); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if input.IdempotencyKey != nil {
		writeError(w, r, apicode.InvalidJSON,
			"idempotency_key is the Idempotency-Key header, not a body member")
		return
	}
	s.sendBroadcast(w, r, actor, input.Body, input.Delivery, input.SessionIDs)
}

// sendBroadcast sends body in mode delivery to each session of sessionIDs that can take it, as
// the person actor, once the route has read its body: the work of POST /api/v1/broadcasts and
// POST /api/v2/broadcasts. It answers 201 the broadcast once it is committed, each recipient's
// copy committed with its delivery intent, which the outbox relays behind the answer, with the
// sessions it left out; or the refusal.
func (s *server) sendBroadcast(w http.ResponseWriter, r *http.Request, actor model.Actor, body, delivery string, sessionIDs []string) {
	body = pmdoc.LineFeeds(body)
	warnOfALoneCR(r, "session_ids", sessionIDs...)
	requested, err := validateBroadcastInput(body, delivery, sessionIDs)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if s.deps.Envoy == nil {
		writeError(w, r, apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
		return
	}
	// Each selected session is judged against the session store by its own id, one read each.
	// The listener's live list is one process's in-memory cache of the registry, so a session
	// that is working while that cache refills is simply absent from it, and judging a whole
	// selection against that one view excluded such a session with "no live session" - a
	// message the human composed for it, dropped because Dispatch asked the wrong question.
	// A per-session read asks the store the question the exclusion claims to answer, and the
	// selection is the sender's, not a set the list has to be scanned for, so there is nothing
	// a single list read buys that is worth that.
	sessions, err := s.resolveBroadcastSessions(r.Context(), requested)
	if err != nil {
		// Nothing is written when a read did not answer, or the budget ended before every
		// selected session was read, not even the recipients whose reads answered:
		// a broadcast commits under its idempotency key, whose recovery point keeps the send's
		// exclusions and answers every repeat of that key with them, so a transient refusal
		// turned into a recipient's absence would be frozen into that key forever - the sender's
		// retry would be told the session was left out on purpose, and no retry of theirs could
		// ever reach it.
		if errors.Is(err, dispatchenvoy.ErrUnavailable) {
			writeError(w, r, apicode.EnvoyUnavailable, err.Error())
			return
		}
		s.writeHandlerError(w, r, err)
		return
	}
	targets := resolveBroadcastTargets(requested, delivery, sessions)
	recipients := make([]broadcastTarget, 0, len(targets))
	excluded := make([]broadcastExclusion, 0)
	for _, target := range targets {
		if target.reason != "" {
			excluded = append(excluded, broadcastExclusion{
				SessionID: target.sessionID, Title: target.title, Reason: target.reason,
			})
			continue
		}
		recipients = append(recipients, target)
	}
	if len(recipients) == 0 {
		writeError(w, r, apicode.BroadcastEmpty,
			"no selected session can receive this message: "+excludedSummary(excluded))
		return
	}

	created, events, err := s.writeBroadcast(r.Context(), actor, body, delivery, recipients, excluded)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	s.publish(r.Context(), events...)
	// The send answers as soon as the messages are committed, each copy with its delivery intent,
	// and the outbox relays every copy behind the answer (dispatch://INFRA-7343): a fan-out to many
	// sessions, each bounded by the listener client's receipt timeout, is too long to hold an
	// answer for. A broadcast is not ordered against a later single send to one of its recipients.
	// Every recipient's attempt, receipt and reply reaches an open broadcast view over the live
	// event feed, so nothing is lost by answering first.
	//
	// The send's own answer carries the body whose tree it stores, so it is read where it stands
	// rather than from the table.
	shapeBuilt(wantsDisplayTrees(r), created.attachTrees)
	WriteJSON(w, http.StatusCreated, broadcastCreated{broadcastRead: created, Excluded: excluded})
}

// validateBroadcastInput checks one send's shape and returns its recipients, in the order the
// caller listed them and with the duplicates a multi-select can produce removed: a session
// named twice is one recipient, not two messages. A session id outside a session route's grammar
// (model.ParseRoute: letters, digits, '-' and '_') is refused by name: each recipient's message
// targets `session:<id>`, which Dispatch takes for no other id, though the listener registers a
// session under one such as priv=held.
func validateBroadcastInput(body, delivery string, sessionIDs []string) ([]string, error) {
	if strings.TrimSpace(body) == "" {
		return nil, errorf(apicode.InvalidMessage, "message body is required")
	}
	if err := blockBoundError(itemblocks.Check("body", body)); err != nil {
		return nil, err
	}
	if !validDelivery(delivery) {
		return nil, errorf(apicode.BroadcastInput, "delivery must be one of btw, aside, steer")
	}
	seen := make(map[string]struct{}, len(sessionIDs))
	requested := make([]string, 0, len(sessionIDs))
	for _, sessionID := range sessionIDs {
		trimmed := strings.TrimSpace(sessionID)
		if trimmed == "" {
			continue
		}
		if _, duplicate := seen[trimmed]; duplicate {
			continue
		}
		if _, err := model.ParseRoute("session:" + trimmed); err != nil {
			return nil, errorf(apicode.BroadcastInput,
				"session_ids holds %q, which is no session id Dispatch sends to: letters, digits, '-' and '_' only", trimmed)
		}
		seen[trimmed] = struct{}{}
		requested = append(requested, trimmed)
	}
	if len(requested) == 0 {
		return nil, errorf(apicode.BroadcastInput, "session_ids must name at least one session")
	}
	// contracts.MaxBroadcastRecipients bounds one send, and the dashboard refuses the same number
	// before it asks. A runaway guard rather than a product limit.
	if len(requested) > contracts.MaxBroadcastRecipients {
		return nil, errorf(apicode.BroadcastInput,
			"a broadcast reaches at most %d sessions (%d selected)", contracts.MaxBroadcastRecipients, len(requested))
	}
	return requested, nil
}

// broadcastRecovery is the recovery point a keyed broadcast commits with its broadcast
// (bindRequestKeyRecovery): the broadcast, and the sessions the send left out and why, which a
// repeat answers as the send did.
type broadcastRecovery struct {
	BroadcastID string               `json:"broadcast_id"`
	Excluded    []broadcastExclusion `json:"excluded"`
}

// replayBroadcast answers a repeat of a keyed broadcast whose broadcast committed: the broadcast as
// GET /api/v1/broadcasts/{id} and GET /api/v2/broadcasts/{id} read it, every recipient's attempts
// as they stand, with the send's own exclusions, under the send's own 201 - answered at once, as
// the send was. It sends nothing: each copy's delivery intent committed with the broadcast, and
// the outbox relays it. A broadcast whose copies a later build wrote as comments with no message
// side is refused 503 RECOVERY_UNREADABLE (laterBuildBroadcast, writeReplayError): answered with
// no recipient, it would let the caller send it again under a new key.
func (s *server) replayBroadcast(w http.ResponseWriter, r *http.Request, point broadcastRecovery, _ []byte) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if later, err := s.laterBuildBroadcast(ctx, point.BroadcastID); err != nil || later {
		if err == nil {
			err = laterBuildRecovery()
		}
		s.writeReplayError(w, r, err)
		return
	}
	read, err := s.readBroadcast(ctx, who, point.BroadcastID, wantsDisplayTrees(r))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	excluded := point.Excluded
	if excluded == nil {
		excluded = []broadcastExclusion{}
	}
	WriteJSON(w, http.StatusCreated, broadcastCreated{broadcastRead: read, Excluded: excluded})
}

// laterBuildBroadcast reports whether broadcast id has a copy only a later build wrote: no message
// carries it, and a comment does. That build links a copy to its broadcast by comments.broadcast_id,
// a column this build's schema lacks until that build's migration adds it, so the catalog is read
// first and the column named only where it exists; that build's index of it serves the probe.
func (s *server) laterBuildBroadcast(ctx context.Context, id string) (bool, error) {
	pool := s.deps.Store.Pool
	var messaged, linked bool
	if err := pool.QueryRow(ctx, `
		select exists (select 1 from messages where broadcast_id = $1),
		       exists (select 1 from pg_attribute
		               where attrelid = 'public.comments'::regclass and attname = 'broadcast_id' and not attisdropped)
	`, id).Scan(&messaged, &linked); err != nil {
		return false, fmt.Errorf("read the copies of broadcast %s: %w", id, err)
	}
	if messaged || !linked {
		return false, nil
	}
	var copied bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from comments where broadcast_id = $1)`, id).Scan(&copied); err != nil {
		return false, fmt.Errorf("read the comment copies of broadcast %s: %w", id, err)
	}
	return copied, nil
}

// resolveBroadcastSessions reads each selected session's own record from the session store,
// through the listener's per-session route, and returns the ones it holds a record for; an id
// the store has no record of is simply missing from the map, which is the one absence a send
// is allowed to turn into an exclusion. It answers only once it has decided every requested
// id - found its record, or had the store say it holds none - and any other outcome ends the
// whole resolution with an error, because a read that did not answer, or was never made, says
// nothing about whether the session is working.
//
// It reads the stopped sessions too (SessionIncludingStopped), so a session the listener knows
// and that is not running is a recipient whose copy the listener stores for it, not an exclusion:
// a broadcast to a team of suspended Legion sessions reaches each of them when it runs again. A
// session the listener knows nothing about is still missing from the map, and still excluded.
//
// The reads run broadcastResolveConcurrency at a time under one budget taken from the
// request's context (broadcastResolveAllowance) on the server's clock, and those two together
// are what keep a send's resolution short: one request may name contracts.MaxBroadcastRecipients
// sessions, so a hundred reads that each wait out a five-second listener timeout, run one after
// another, would hold the request for the better part of ten minutes. Bounded at eight in flight
// and cut off at five seconds altogether, the resolution costs a send five seconds at worst,
// whatever the listener does. The budget ends the reads by its context's end, and nothing here
// reads it back through ctx.Deadline(): on a clocktest fake that context reports its parent's
// deadline, never the fake's own, so a test's budget reaches no wall-clock deadline of net/http's.
func (s *server) resolveBroadcastSessions(
	ctx context.Context, requested []string,
) (map[string]dispatchenvoy.Session, error) {
	budget := s.broadcastResolveAllowance()
	ctx, cancel := s.clock().WithTimeout(ctx, budget)
	defer cancel()
	var mu sync.Mutex
	live := make(map[string]dispatchenvoy.Session, len(requested))
	decided := 0
	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(broadcastResolveConcurrency)
	for _, sessionID := range requested {
		if groupCtx.Err() != nil {
			break
		}
		group.Go(func() error {
			session, err := s.deps.Envoy.SessionIncludingStopped(groupCtx, sessionID)
			if err != nil && !errors.Is(err, dispatchenvoy.ErrNotFound) {
				return err
			}
			mu.Lock()
			defer mu.Unlock()
			decided++
			if err == nil {
				live[sessionID] = session
			}
			return nil
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	// Wait reports only the errors the reads returned, never the budget's: a budget that ends
	// after every launched read has answered, and before the loop launches the next, leaves
	// the rest of the selection unread with no error to show for it. Answering then would let
	// resolveBroadcastTargets exclude each unread session as "no live session", and a send
	// with one recipient left would commit that exclusion under its idempotency key, whose
	// recovery point answers every retry of that key with it - a session dropped because time
	// ran out, recorded as left out on purpose. The count
	// is the invariant the caller depends on, that every selected session was judged against
	// its own record, so it is checked rather than the budget's context: it also refuses an id
	// a future change drops for some other reason, which a context test would let through.
	// The reason names the budget's own context, not groupCtx, which Wait cancels even when
	// every read succeeded.
	if decided != len(requested) {
		return nil, fmt.Errorf(
			"%w: decided %d of %d selected sessions within the %s resolution budget (%v)",
			dispatchenvoy.ErrUnavailable, decided, len(requested), budget, ctx.Err(),
		)
	}
	return live, nil
}

// resolveBroadcastTargets judges each selected session against the record the session store
// holds for it: it is a recipient when the store holds its session, that session has not gone,
// and it advertises the chosen mode, and otherwise carries the reason it was left out.
//
// An unresponsive session is a recipient like any other: the listener stores what is sent to
// it and hands it over when it answers again, which is exactly what a broadcast to a session
// that missed its heartbeats should do. So is a session the store holds as stopped, by its
// record alone (advertisesDelivery judges its mode): the listener stores its copy for it and
// hands it over when it runs again. Only a record the registry itself calls gone is no session
// to send to, as a missing record is.
func resolveBroadcastTargets(
	requested []string, delivery string, live map[string]dispatchenvoy.Session,
) []broadcastTarget {
	targets := make([]broadcastTarget, 0, len(requested))
	for _, sessionID := range requested {
		session, ok := live[sessionID]
		switch {
		case !ok, session.State == dispatchenvoy.StateGone:
			targets = append(targets, broadcastTarget{sessionID: sessionID, reason: contracts.NoLiveSession})
		case !advertisesDelivery(session, delivery):
			targets = append(targets, broadcastTarget{
				sessionID: sessionID, title: session.Title, reason: "does not advertise " + delivery,
			})
		default:
			targets = append(targets, broadcastTarget{sessionID: sessionID, title: session.Title})
		}
	}
	return targets
}

// excludedSummary names every excluded session and its reason, for the error a send with no
// reachable recipient answers with.
func excludedSummary(excluded []broadcastExclusion) string {
	reasons := make([]string, 0, len(excluded))
	for _, item := range excluded {
		name := item.Title
		if name == "" {
			name = item.SessionID
		}
		reasons = append(reasons, name+" "+item.Reason)
	}
	return strings.Join(reasons, "; ")
}

// writeBroadcast commits the broadcast, its keyed request's recovery point, and one targeted
// message per recipient in a single transaction, so a send is never half-written, and returns the
// events its messages owe the stream. Nothing is delivered here: a listener call never runs with a
// transaction open (envoy_resolve.go). excluded is what the send left out, which the recovery point
// keeps for a repeat's answer.
func (s *server) writeBroadcast(
	ctx context.Context,
	actor model.Actor,
	body, delivery string,
	recipients []broadcastTarget,
	excluded []broadcastExclusion,
) (broadcastRead, []model.Event, error) {
	author, err := json.Marshal(actor)
	if err != nil {
		return broadcastRead{}, nil, err
	}
	tx, err := s.begin(ctx)
	if err != nil {
		return broadcastRead{}, nil, err
	}
	defer tx.Rollback(ctx)
	sent := broadcastRead{broadcast: broadcast{Author: actor, Body: body, Delivery: delivery}}
	if err := tx.QueryRow(ctx, `
		insert into broadcasts (author, body, delivery)
		values ($1, $2, $3)
		returning id::text, created_at
	`, author, body, delivery).Scan(&sent.ID, &sent.CreatedAt); err != nil {
		return broadcastRead{}, nil, err
	}
	// The recovery point right after its broadcast: a repeat that took the key over meanwhile
	// refuses it here, and this transaction rolls back before it writes a message.
	if err := bindRequestKeyRecovery(ctx, tx, broadcastRecovery{BroadcastID: sent.ID, Excluded: excluded}); err != nil {
		return broadcastRead{}, nil, err
	}
	events := make([]model.Event, 0, len(recipients))
	sent.Recipients = make([]broadcastRecipient, 0, len(recipients))
	var intentIDs []string
	for position, recipient := range recipients {
		target := "session:" + recipient.sessionID
		// Each copy's node goes in before its row, between the sender and the recipient, the
		// parties of the thread the copy opens, dated with the broadcast's own time, which is the
		// transaction's now() the copy's created_at defaults to; what that write states waits
		// for its event.
		messageID := uuid.NewString()
		messageNode, err := planMessageNode(ctx, tx, messageID, nil, nil, actor, &target, sent.CreatedAt)
		if err != nil {
			return broadcastRead{}, nil, err
		}
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, messageNode)
			return nil
		}); err != nil {
			return broadcastRead{}, nil, err
		}
		message, err := scanMessage(tx.QueryRow(ctx, `
			insert into messages (id, issue_key, author, body, target, broadcast_id, broadcast_position)
			values ($1, null, $2, $3, $4, $5, $6)
			returning `+messageColumns+`
		`, messageID, author, body, target, sent.ID, position))
		if err != nil {
			return broadcastRead{}, nil, err
		}
		// Each copy is a direct message: its blocks are indexed, and it writes no mention, so
		// its blocks hold none either and the write moves nothing. The copy is inserted above,
		// so its body is read here rather than planned before the insert, as every other
		// message write plans it (api.planItemWrite).
		if _, err := refs.IndexItem(ctx, tx, refs.ItemMessage, message.ID, message.Body, s.deps.Origins, message.CreatedAt, nil, nil); err != nil {
			return broadcastRead{}, nil, err
		}
		// A broadcast message is a thread root that answers nothing, so its event says what
		// every other root's does; the broadcast it belongs to is read from the message row.
		// thread_logins is the copy's author - the sender, the one person whose Inbox an Agent
		// row of this conversation can sit in once the session replies (api/thread_logins.go,
		// directThreadLogins) - as every other direct message's names its root author: a reader
		// that refetches an Inbox only for the logins an event names would otherwise refetch
		// every viewer's on every broadcast.
		payload := messageReplyThread{}.payload(message, model.ReferenceChanges{})
		payload.ThreadLogins, err = messageThreadLogins(ctx, tx, message)
		if err != nil {
			return broadcastRead{}, nil, err
		}
		// The event, what the copy's node write stated under it, its claimed attempt 1 and its
		// delivery intent, in one batch: the outbox relays each copy after the commit, keeping the
		// claim so older builds' senders do not send it again.
		var event model.Event
		var attempt model.MessageDelivery
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			if err := s.deps.Events.QueueAppend(b, messageEvent(message, "message.created", actor, payload), func(written model.Event) {
				event = written
			}); err != nil {
				return err
			}
			graphstore.QueueCaused(b, messageNode, graphstore.LatestEvent)
			b.Queue("", `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, requested_by)
				values ($1, 1, $2, $3, 'pending', now(), $4)
				returning `+messageDeliveryColumns,
				message.ID, delivery, recipient.sessionID, author,
			).QueryRow(func(row pgx.Row) error {
				var err error
				attempt, err = scanMessageDelivery(row)
				return err
			})
			queueLatestEventDeliveryIntent(b, deliveryIntentInsert{
				postKind:      model.IntentPostBroadcast,
				postID:        message.ID,
				target:        target,
				attempt:       1,
				eventOwner:    messageEventOwnerKey(message, target),
				addressee:     recipient.sessionID,
				reason:        model.IntentReasonBroadcast,
				delivery:      delivery,
				connectedOnly: false,
				dedupeID:      model.MessageIdempotencyKey(message.ID, delivery),
			}, &intentIDs)
			return nil
		}); err != nil {
			return broadcastRead{}, nil, err
		}
		events = append(events, event)
		message.Deliveries = []model.MessageDelivery{attempt}
		sent.Recipients = append(sent.Recipients, broadcastRecipient{
			SessionID: recipient.sessionID, Message: newShapedMessage(message, false), Replies: []shapedMessage{},
		})
	}
	if s.beforeDeliveryCommit != nil {
		if err := s.beforeDeliveryCommit(ctx, tx, deliveryWrite{
			PostKind:  model.IntentPostBroadcast,
			PostID:    sent.ID,
			IntentIDs: intentIDs,
		}); err != nil {
			return broadcastRead{}, nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return broadcastRead{}, nil, err
	}
	// One text, however many recipients: every copy holds the body the broadcast was sent with,
	// and all of them share the one row keying on the text alone gives them, in the body mode
	// every copy and the broadcast itself are read in.
	s.storeBodyDisplayTrees(ctx, sent.ID, body)
	return sent, events, nil
}

// GET /api/v1/broadcasts
func (s *server) listBroadcasts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.actingPerson(w, r); !ok {
		return
	}
	summaries, err := s.broadcastSummaries(r.Context(), wantsDisplayTrees(r), 50, 0)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, summaries)
}

// broadcastSummaries is one page of the broadcasts, newest first, limit of them from offset, each
// with how many sessions it reached and how many of those answered: GET /api/v1/broadcasts reads
// the newest 50, and GET /api/v2/broadcasts the page its query names.
func (s *server) broadcastSummaries(ctx context.Context, trees bool, limit, offset int) ([]broadcastSummary, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select b.id::text, b.author, b.body, b.delivery, b.created_at,
		       count(distinct m.id),
		       -- Recipients who answered, not answered attempts: one recipient that answered a
		       -- retry as well as the original attempt is one answer, never two.
		       count(distinct m.id) filter (where d.reply_id is not null)
		from broadcasts b
		left join messages m on m.broadcast_id = b.id
		left join message_deliveries d on d.message_id = m.id and d.reply_id is not null
		group by b.id
		order by b.created_at desc, b.id desc
		limit $1 offset $2
	`, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	summaries := []broadcastSummary{}
	for rows.Next() {
		var summary broadcastSummary
		var author []byte
		if err := rows.Scan(
			&summary.ID, &author, &summary.Body, &summary.Delivery, &summary.CreatedAt,
			&summary.Recipients, &summary.Replies,
		); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(author, &summary.Author); err != nil {
			return nil, err
		}
		summaries = append(summaries, summary)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	// The bodies are registered once the list is whole: a row of a slice still being appended to
	// is a row the reader must not hold the address of.
	reader := s.readDisplayTrees(ctx, trees)
	for index := range summaries {
		summaries[index].attachTrees(reader)
	}
	reader.resolve()
	return summaries, nil
}

// GET /api/v1/broadcasts/{id} and GET /api/v2/broadcasts/{id}
//
// A broadcast's route resolves no id prefix, but the prefix layer canonicalizes its {id} all the
// same (canonicalizeUUIDPath), so this handler parses the one spelling of it: Postgres refuses
// `urn:uuid:<uuid>` on the uuid column, and the raw value would answer 500 where the canonical
// one answers this route's own 404.
func (s *server) getBroadcast(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingPerson(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		writeError(w, r, apicode.BroadcastNotFound, "broadcast not found")
		return
	}
	read, err := s.readBroadcast(r.Context(), who, id, wantsDisplayTrees(r))
	if errors.Is(err, pgx.ErrNoRows) {
		writeError(w, r, apicode.BroadcastNotFound, "broadcast not found")
		return
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, read)
}

// readBroadcast reads one broadcast with every recipient's state, as GET /api/v1/broadcasts/{id}
// and GET /api/v2/broadcasts/{id} answer it to who (getBroadcast); an unknown id is pgx.ErrNoRows.
func (s *server) readBroadcast(ctx context.Context, who model.Actor, id string, trees bool) (broadcastRead, error) {
	var read broadcastRead
	var author []byte
	if err := s.deps.Store.Pool.QueryRow(ctx, `
		select id::text, author, body, delivery, created_at from broadcasts where id = $1
	`, id).Scan(&read.ID, &author, &read.Body, &read.Delivery, &read.CreatedAt); err != nil {
		return broadcastRead{}, err
	}
	if err := json.Unmarshal(author, &read.Author); err != nil {
		return broadcastRead{}, err
	}
	// The body, every recipient's message and every reply under them are one read of the stored
	// trees, and what the table did not hold is stored on a goroutine of its own, beside the
	// rest of the request.
	reader := s.readDisplayTrees(ctx, trees)
	read.attachTrees(reader)
	recipients, err := s.loadBroadcastRecipients(ctx, who, read.ID, reader)
	if err != nil {
		return broadcastRead{}, err
	}
	read.Recipients = recipients
	reader.resolve()
	return read, nil
}

// loadBroadcastRecipients reads every message the broadcast sent in the sender's requested
// order, each reply's block read for who. Messages created before positions existed, or by an
// old server during a rolling deploy, have no position; their request order was never stored, so
// they retain the created_at and id fallback order. created_at cannot order one current broadcast
// because all of its rows share the one transaction's now().
func (s *server) loadBroadcastRecipients(ctx context.Context, who model.Actor, broadcastID string, reader *displayTreeReader) ([]broadcastRecipient, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select `+messageColumns+`
		from messages
		where broadcast_id = $1
		order by broadcast_position nulls last, created_at, id
	`, broadcastID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := []model.Message{}
	for rows.Next() {
		message, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		messages = append(messages, message)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	ids := make([]string, len(messages))
	for index, message := range messages {
		ids[index] = message.ID
	}
	deliveries, err := s.loadMessageDeliveries(ctx, s.deps.Store.Pool, ids)
	if err != nil {
		return nil, err
	}
	replies, err := s.loadMessageReplyChains(ctx, s.deps.Store.Pool, ids)
	if err != nil {
		return nil, err
	}
	if err := hydrateThreadReplyBlocks(ctx, s.deps.Store.Pool, who, messages, replies); err != nil {
		return nil, err
	}
	recipients := make([]broadcastRecipient, len(messages))
	for index, message := range messages {
		message.Deliveries = deliveries[message.ID]
		recipients[index].SessionID = strings.TrimPrefix(messageTarget(message.Target), "session:")
		recipients[index].Message.Message = message
		recipients[index].Message.shape(reader)
		recipients[index].Replies = shapedMessages(replies[message.ID], reader)
	}
	return recipients, nil
}
