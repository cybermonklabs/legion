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

const broadcastResolveConcurrency = 8

const broadcastResolveTimeout = 5 * time.Second

func (s *server) broadcastResolveAllowance() time.Duration {
	return cmp.Or(s.broadcastResolveBudget, broadcastResolveTimeout)
}

type broadcast struct {
	ID        string                   `json:"id"`
	Author    model.Actor              `json:"author"`
	Body      string                   `json:"body"`
	BodyTree  displaymodel.DisplayTree `json:"body_tree,omitempty"`
	Delivery  string                   `json:"delivery"`
	CreatedAt time.Time                `json:"created_at"`
}

func (b *broadcast) attachTrees(reader *displayTreeReader) {
	reader.body(&b.BodyTree, b.Body)
}

type broadcastSummary struct {
	broadcast
	Recipients int `json:"recipients"`
	Replies    int `json:"replies"`
}

type broadcastRecipient struct {
	SessionID string          `json:"session_id"`
	Message   shapedMessage   `json:"message"`
	Replies   []shapedMessage `json:"replies"`
}

type broadcastRead struct {
	broadcast
	Recipients []broadcastRecipient `json:"recipients"`
}

type broadcastExclusion struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
	Reason    string `json:"reason"`
}

type broadcastCreated struct {
	broadcastRead
	Excluded []broadcastExclusion `json:"excluded"`
}

type broadcastTarget struct {
	sessionID string
	title     string
	reason    string
}

type createBroadcastInput struct {
	Body           string          `json:"body" required:"true"`
	Delivery       string          `json:"delivery" required:"true"`
	SessionIDs     []string        `json:"session_ids" required:"true"`
	IdempotencyKey json.RawMessage `json:"idempotency_key"`
}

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
	sessions, err := s.resolveBroadcastSessions(r.Context(), requested)
	if err != nil {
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
	shapeBuilt(wantsDisplayTrees(r), created.attachTrees)
	WriteJSON(w, http.StatusCreated, broadcastCreated{broadcastRead: created, Excluded: excluded})
}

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
	if len(requested) > contracts.MaxBroadcastRecipients {
		return nil, errorf(apicode.BroadcastInput,
			"a broadcast reaches at most %d sessions (%d selected)", contracts.MaxBroadcastRecipients, len(requested))
	}
	return requested, nil
}

type broadcastRecovery struct {
	BroadcastID string               `json:"broadcast_id"`
	Excluded    []broadcastExclusion `json:"excluded"`
}

func (s *server) replayBroadcast(w http.ResponseWriter, r *http.Request, point broadcastRecovery, _ []byte) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	read, err := s.readBroadcast(ctx, who, point.BroadcastID, wantsDisplayTrees(r), nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	excluded := make([]broadcastExclusion, 0, len(point.Excluded))
	if len(point.Excluded) != 0 {
		viewer, err := s.requestViewer(ctx)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		ids := make([]string, len(point.Excluded))
		for i, item := range point.Excluded {
			ids[i] = item.SessionID
		}
		seen, err := s.projectVisibleSessions(ctx, ids, viewer)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		titles, err := s.visibleSessionTitles(ctx, ids)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		for _, item := range point.Excluded {
			// An id that names nothing stays listed for a full member, so an omission would mark a hidden session.
			if !seen[item.SessionID] {
				item.Title, item.Reason = "", contracts.NoLiveSession
			} else if titles != nil {
				item.Title = titles[item.SessionID]
			}
			excluded = append(excluded, item)
		}
	}
	WriteJSON(w, http.StatusCreated, broadcastCreated{broadcastRead: read, Excluded: excluded})
}

func (s *server) resolveBroadcastSessions(
	ctx context.Context, requested []string,
) (map[string]dispatchenvoy.Session, error) {
	budget := s.broadcastResolveAllowance()
	ctx, cancel := s.clock().WithTimeout(ctx, budget)
	defer cancel()
	// The reads of what the caller sees spend the listener's budget, so one that outlasts it is the listener's refusal.
	readFailure := func(err error) error {
		if ctx.Err() == nil {
			return err
		}
		return fmt.Errorf("%w: selected sessions were not resolved within %s: %w", dispatchenvoy.ErrUnavailable, budget, err)
	}
	viewer, err := s.requestViewer(ctx)
	if err != nil {
		return nil, readFailure(err)
	}
	visible, err := s.projectVisibleSessions(ctx, requested, viewer)
	if err != nil {
		return nil, readFailure(err)
	}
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
			if !visible[sessionID] {
				mu.Lock()
				decided++
				mu.Unlock()
				return nil
			}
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
	if decided != len(requested) {
		return nil, fmt.Errorf(
			"%w: decided %d of %d selected sessions within the %s resolution budget (%v)",
			dispatchenvoy.ErrUnavailable, decided, len(requested), budget, ctx.Err(),
		)
	}
<<<<<<< 05a4f6ee
	titles, err := s.visibleSessionTitles(ctx, requested)
	if err != nil {
		return nil, err
	}
	for _, sessionID := range requested {
		if session, resolved := live[sessionID]; resolved {
			if title, replaced := titles[sessionID]; replaced {
				session.Title = title
				live[sessionID] = session
			}
			noteRefusalItem(ctx, refusalItem{Table: "session_titles", ID: sessionID})
		}
	}
||||||| d853902591c6066fe414bd7f2036c97f2a665487
=======
	titles, err := s.visibleSessionTitles(ctx, requested)
	if err != nil {
		return nil, readFailure(err)
	}
	for id, title := range titles {
		if session, held := live[id]; held {
			session.Title = title
			live[id] = session
		}
	}
	for _, sessionID := range requested {
		if session, titled := live[sessionID]; titled && session.Title != "" {
			noteRefusalItem(ctx, refusalItem{Table: "session_titles", ID: sessionID})
		}
	}
>>>>>>> origin/legion/i19-e812
	return live, nil
}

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
	targets := make([]string, len(recipients))
	for index, recipient := range recipients {
		targets[index] = "session:" + recipient.sessionID
	}
	ctx, err = s.prepareRecipientCheck(ctx, targets)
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
	if err := bindRequestKeyRecovery(ctx, tx, broadcastRecovery{BroadcastID: sent.ID, Excluded: excluded}); err != nil {
		return broadcastRead{}, nil, err
	}
	events := make([]model.Event, 0, len(recipients))
	sent.Recipients = make([]broadcastRecipient, 0, len(recipients))
	var intentIDs []string
	for position, recipient := range recipients {
		target := "session:" + recipient.sessionID
		messageID := uuid.NewString()
		message, err := scanMessage(tx.QueryRow(ctx, `
			insert into messages (id, issue_key, author, body, target, broadcast_id, broadcast_position)
			values ($1, null, $2, $3, $4, $5, $6)
			returning `+messageColumns+`
		`, messageID, author, body, target, sent.ID, position))
		if err != nil {
			return broadcastRead{}, nil, err
		}
		if err := s.refuseStoredRecipients(ctx, tx, "messages", message.ID, []string{target}, "receive this broadcast"); err != nil {
			return broadcastRead{}, nil, err
		}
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
		if _, err := refs.IndexItem(ctx, tx, refs.ItemMessage, message.ID, message.Body, s.deps.Origins, message.CreatedAt, nil, nil); err != nil {
			return broadcastRead{}, nil, err
		}
		payload := messageReplyThread{}.payload(message, model.ReferenceChanges{})
		payload.ThreadLogins, err = messageThreadLogins(ctx, tx, message)
		if err != nil {
			return broadcastRead{}, nil, err
		}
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
	s.storeBodyDisplayTrees(ctx, sent.ID, body)
	return sent, events, nil
}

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
			and exists (select from messages answer where answer.id = d.reply_id offset 0)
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
	reader := s.readDisplayTrees(ctx, trees)
	for index := range summaries {
		summaries[index].attachTrees(reader)
	}
	reader.resolve()
	return summaries, nil
}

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
	read, err := s.readBroadcast(r.Context(), who, id, wantsDisplayTrees(r), &who)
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

func (s *server) readBroadcast(ctx context.Context, who model.Actor, id string, trees bool, scopeFor *model.Actor) (broadcastRead, error) {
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
	reader := s.readDisplayTrees(ctx, trees)
	read.attachTrees(reader)
	recipients, err := s.loadBroadcastRecipients(ctx, who, read.ID, reader, scopeFor)
	if err != nil {
		return broadcastRead{}, err
	}
	read.Recipients = recipients
	reader.resolve()
	return read, nil
}

func (s *server) loadBroadcastRecipients(ctx context.Context, who model.Actor, broadcastID string, reader *displayTreeReader, scopeFor *model.Actor) ([]broadcastRecipient, error) {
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
	replies, scopes, err := s.loadMessageReplyChains(ctx, s.deps.Store.Pool, ids, scopeFor)
	if err != nil {
		return nil, err
	}
	if err := hydrateThreadReplyBlocks(ctx, s.deps.Store.Pool, who, messages, replies); err != nil {
		return nil, err
	}
	if scopeFor != nil {
		nameMessageScopes(messages, replies, scopes)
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
