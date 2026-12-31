package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	dispatchenvoy "github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

type broadcast struct {
	ID        string                   `json:"id"`
	Author    model.Actor              `json:"author"`
	Body      string                   `json:"body"`
	BodyTree  displaymodel.DisplayTree `json:"body_tree,omitempty"`
	Delivery  string                   `json:"delivery"`
	CreatedAt time.Time                `json:"created_at"`
}

func (b *broadcast) attachTrees(reader *texttrees.Reader) {
	reader.Body(&b.BodyTree, b.Body)
}

type broadcastSummary struct {
	broadcast
	Recipients int `json:"recipients"`
	Replies    int `json:"replies"`
}

type broadcastRecipient struct {
	SessionID string               `json:"session_id"`
	Message   core.ShapedMessage   `json:"message"`
	Replies   []core.ShapedMessage `json:"replies"`
}

type broadcastRead struct {
	broadcast
	Recipients []broadcastRecipient `json:"recipients"`
}

type broadcastCreated struct {
	broadcastRead
	Excluded []core.BroadcastExclusion `json:"excluded"`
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
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input createBroadcastInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.IdempotencyKey != nil {
		core.WriteError(w, r, apicode.InvalidJSON,
			"idempotency_key is the Idempotency-Key header, not a body member")
		return
	}
	s.sendBroadcast(w, r, actor, input.Body, input.Delivery, input.SessionIDs)
}

func (s *server) sendBroadcast(w http.ResponseWriter, r *http.Request, actor model.Actor, body, delivery string, sessionIDs []string) {
	body = lineending.ToLF(body)
	apiform.WarnLoneCR(r.Context(), "session_ids", sessionIDs...)
	requested, err := validateBroadcastInput(body, delivery, sessionIDs)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if s.Deps.Envoy == nil {
		core.WriteError(w, r, apicode.EnvoyUnavailable, "ENVOY_URL is not configured")
		return
	}
	sessions, err := s.ResolveBroadcastSessions(r.Context(), requested)
	if err != nil {
		if errors.Is(err, dispatchenvoy.ErrUnavailable) {
			s.Log().Warn("dispatch: the Envoy listener did not answer for every session a broadcast names",
				append([]any{"code", apicode.EnvoyUnavailable.Name(), "operation", core.RouteName(r.Context())}, apirefusal.LogFields(err)...)...)
			core.WriteError(w, r, apicode.EnvoyUnavailable, "the Envoy listener did not answer for every session the broadcast names, so nothing was sent; send it again")
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	visibility, err := s.agentRosterVisibility(r.Context(), requested, false)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	targets := resolveBroadcastTargets(requested, delivery, sessions, visibility.seen)
	recipients := make([]broadcastTarget, 0, len(targets))
	excluded := make([]core.BroadcastExclusion, 0)
	for _, target := range targets {
		if target.reason != "" {
			excluded = append(excluded, core.BroadcastExclusion{
				SessionID: target.sessionID, Title: target.title, Reason: target.reason,
			})
			continue
		}
		recipients = append(recipients, target)
	}
	if len(recipients) == 0 {
		core.WriteError(w, r, apicode.BroadcastEmpty,
			"no selected session can receive this message: "+excludedSummary(excluded))
		return
	}

	created, events, err := s.writeBroadcast(r.Context(), actor, body, delivery, recipients, excluded)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(r.Context(), events...)
	texttrees.ShapeBuilt(texttrees.Wanted(r), created.attachTrees)
	core.WriteJSON(w, http.StatusCreated, broadcastCreated{broadcastRead: created, Excluded: excluded})
}

func validateBroadcastInput(body, delivery string, sessionIDs []string) ([]string, error) {
	if strings.TrimSpace(body) == "" {
		return nil, core.Errorf(apicode.InvalidMessage, "message body is required")
	}
	if err := core.BlockBoundError(itemblocks.Check("body", body)); err != nil {
		return nil, err
	}
	if !core.ValidDelivery(delivery) {
		return nil, core.Errorf(apicode.BroadcastInput, "delivery must be one of btw, aside, steer")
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
			return nil, core.Errorf(apicode.BroadcastInput,
				"session_ids holds %q, which is no session id Dispatch sends to: letters, digits, '-' and '_' only", trimmed)
		}
		seen[trimmed] = struct{}{}
		requested = append(requested, trimmed)
	}
	if len(requested) == 0 {
		return nil, core.Errorf(apicode.BroadcastInput, "session_ids must name at least one session")
	}
	if len(requested) > contracts.MaxBroadcastRecipients {
		return nil, core.Errorf(apicode.BroadcastInput,
			"a broadcast reaches at most %d sessions (%d selected)", contracts.MaxBroadcastRecipients, len(requested))
	}
	return requested, nil
}

func (s *server) replayBroadcast(w http.ResponseWriter, r *http.Request, point core.BroadcastRecovery, _ []byte) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	if err := s.laterBuildBroadcast(ctx, point.BroadcastID); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	read, err := s.readBroadcast(ctx, who, point.BroadcastID, texttrees.Wanted(r), nil)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	excluded := s.withoutHiddenTitles(r, point.Excluded)
	if excluded == nil {
		excluded = []core.BroadcastExclusion{}
	}
	core.WriteJSON(w, http.StatusCreated, broadcastCreated{broadcastRead: read, Excluded: excluded})
}

func (s *server) withoutHiddenTitles(r *http.Request, excluded []core.BroadcastExclusion) []core.BroadcastExclusion {
	var titled []string
	for _, item := range excluded {
		if item.Title != "" {
			titled = append(titled, item.SessionID)
		}
	}
	if len(titled) == 0 {
		return excluded
	}
	r, viewer, resolved, err := s.RequestViewerOf(r)
	if err == nil && !resolved {
		return excluded
	}
	var seen map[string]bool
	if err == nil {
		seen, err = s.ProjectVisibleSessions(r.Context(), s.Database(), titled, viewer)
	}
	if err != nil {
		s.Log().WarnContext(r.Context(), "dispatch: a repeated broadcast leaves without the titles of its excluded sessions, since it could not be read which agents its caller sees",
			append([]any{"operation", core.RouteName(r.Context())}, apirefusal.LogFields(err)...)...)
	}
	shown := slices.Clone(excluded)
	for index := range shown {
		if !seen[shown[index].SessionID] {
			shown[index].Title = ""
		}
	}
	return shown
}

func (s *server) laterBuildBroadcast(ctx context.Context, id string) error {
	pool := s.Deps.Store.Pool
	var messaged, linked bool
	if err := pool.QueryRow(ctx, `
		select exists (select 1 from messages where broadcast_id = $1),
		       exists (select 1 from pg_attribute
		               where attrelid = 'public.comments'::regclass and attname = 'broadcast_id' and not attisdropped)
	`, id).Scan(&messaged, &linked); err != nil {
		return fmt.Errorf("read the copies of broadcast %s: %w", id, err)
	}
	if messaged || !linked {
		return nil
	}
	var copied bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from comments where broadcast_id = $1)`, id).Scan(&copied); err != nil {
		return fmt.Errorf("read the comment copies of broadcast %s: %w", id, err)
	}
	if copied {
		return core.LaterBuildRecovery()
	}
	return nil
}

func resolveBroadcastTargets(
	requested []string, delivery string, live map[string]dispatchenvoy.Session, seen map[string]bool,
) []broadcastTarget {
	targets := make([]broadcastTarget, 0, len(requested))
	for _, sessionID := range requested {
		session, ok := live[sessionID]
		switch {
		case !ok, !seen[sessionID], session.State == dispatchenvoy.StateGone:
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

func excludedSummary(excluded []core.BroadcastExclusion) string {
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
	excluded []core.BroadcastExclusion,
) (broadcastRead, []model.Event, error) {
	author, err := json.Marshal(actor)
	if err != nil {
		return broadcastRead{}, nil, err
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return broadcastRead{}, nil, err
	}
	defer tx.Rollback(ctx)
	if err := core.HoldRequestKeyUntilBound(ctx, tx); err != nil {
		return broadcastRead{}, nil, err
	}
	sent := broadcastRead{broadcast: broadcast{Author: actor, Body: body, Delivery: delivery}}
	if err := tx.QueryRow(ctx, `
		insert into broadcasts (author, body, delivery)
		values ($1, $2, $3)
		returning id::text, created_at
	`, author, body, delivery).Scan(&sent.ID, &sent.CreatedAt); err != nil {
		return broadcastRead{}, nil, err
	}
	events := make([]model.Event, 0, len(recipients))
	sent.Recipients = make([]broadcastRecipient, 0, len(recipients))
	var intentIDs []string
	for position, recipient := range recipients {
		target := "session:" + recipient.sessionID
		messageID := uuid.NewString()
		messageNode, err := core.PlanMessageNode(ctx, tx, messageID, nil, nil, actor, &target, sent.CreatedAt)
		if err != nil {
			return broadcastRead{}, nil, err
		}
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, messageNode)
			return nil
		}); err != nil {
			return broadcastRead{}, nil, err
		}
		message, err := core.ScanMessage(tx.QueryRow(ctx, `
			insert into messages (id, issue_key, author, body, target, broadcast_id, broadcast_position)
			values ($1, null, $2, $3, $4, $5, $6)
			returning `+core.MessageColumns+`
		`, messageID, author, body, target, sent.ID, position))
		if err != nil {
			return broadcastRead{}, nil, err
		}
		if _, err := refs.IndexItem(ctx, tx, refs.ItemMessage, message.ID, message.Body, s.Deps.Origins, message.CreatedAt, nil, nil); err != nil {
			return broadcastRead{}, nil, err
		}
		payload := core.MessageReplyThread{}.Payload(message, model.ReferenceChanges{})
		payload.ThreadLogins, err = core.MessageThreadLogins(ctx, tx, message)
		if err != nil {
			return broadcastRead{}, nil, err
		}
		var event model.Event
		var attempt model.MessageDelivery
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			if err := s.Deps.Events.QueueAppend(b, core.MessageEvent(message, model.MessageCreated, actor, payload), func(written model.Event) {
				event = written
			}); err != nil {
				return err
			}
			graphstore.QueueCaused(b, messageNode, graphstore.LatestEvent)
			b.Queue("", `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, requested_by)
				values ($1, 1, $2, $3, 'pending', now(), $4)
				returning `+core.MessageDeliveryColumns,
				message.ID, delivery, recipient.sessionID, author,
			).QueryRow(func(row pgx.Row) error {
				var err error
				attempt, err = core.ScanMessageDelivery(row)
				return err
			})
			core.QueueLatestEventDeliveryIntent(b, core.DeliveryIntentInsert{
				PostKind:      model.IntentPostBroadcast,
				PostID:        message.ID,
				Target:        target,
				Attempt:       1,
				EventOwner:    core.MessageEventOwnerKey(message, target),
				Addressee:     recipient.sessionID,
				Reason:        model.IntentReasonBroadcast,
				Delivery:      delivery,
				ConnectedOnly: false,
				DedupeID:      model.MessageIdempotencyKey(message.ID, delivery),
			}, &intentIDs)
			return nil
		}); err != nil {
			return broadcastRead{}, nil, err
		}
		events = append(events, event)
		message.Deliveries = []model.MessageDelivery{attempt}
		sent.Recipients = append(sent.Recipients, broadcastRecipient{
			SessionID: recipient.sessionID, Message: core.NewShapedMessage(message, false), Replies: []core.ShapedMessage{},
		})
	}
	if err := core.BindRequestKeyRecovery(ctx, tx, core.BroadcastRecovery{BroadcastID: sent.ID, Excluded: excluded}); err != nil {
		return broadcastRead{}, nil, err
	}
	if s.BeforeDeliveryCommit != nil {
		if err := s.BeforeDeliveryCommit(ctx, tx, core.DeliveryWrite{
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
	s.StoreBodyDisplayTrees(ctx, sent.ID, body)
	return sent, events, nil
}

func (s *server) listBroadcasts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ActingPerson(w, r); !ok {
		return
	}
	summaries, err := s.broadcastSummaries(r.Context(), texttrees.Wanted(r), 50, 0)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, summaries)
}

func broadcastSummariesStatement(copies string) string {
	return `
		select b.id::text, b.author, b.body, b.delivery, b.created_at,
		       count(distinct m.id),
		       -- Recipients who answered, not answered attempts: one recipient that answered a
		       -- retry as well as the original attempt is one answer, never two.
		       count(distinct m.id) filter (where d.reply_id is not null)
		from broadcasts b
		` + copies + `
		left join message_deliveries d on d.message_id = m.id and d.reply_id is not null
		group by b.id
		order by b.created_at desc, b.id desc
		limit $1 offset $2
	`
}

var (
	broadcastSummariesQuery     = broadcastSummariesStatement(`left join messages m on m.broadcast_id = b.id`)
	seenBroadcastSummariesQuery = broadcastSummariesStatement(`join messages m on m.broadcast_id = b.id and ` + access.MessageClause("m", "$3"))
	seenBroadcastCountQuery     = `select count(distinct m.broadcast_id) from messages m where m.broadcast_id is not null and ` + access.MessageClause("m", "$1")
)

func (s *server) countBroadcasts(ctx context.Context) (total int, err error) {
	statement, args := core.HeldStatement(ctx, `select count(*) from broadcasts`, seenBroadcastCountQuery)
	err = s.Deps.Store.Pool.QueryRow(ctx, statement, args...).Scan(&total)
	return total, err
}

func (s *server) broadcastSummaries(ctx context.Context, trees bool, limit, offset int) ([]broadcastSummary, error) {
	statement, args := core.HeldStatement(ctx, broadcastSummariesQuery, seenBroadcastSummariesQuery, limit, offset)
	rows, err := s.Deps.Store.Pool.Query(ctx, statement, args...)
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
	reader := s.ReadDisplayTrees(ctx, trees)
	for index := range summaries {
		summaries[index].attachTrees(reader)
	}
	reader.Resolve()
	return summaries, nil
}

func (s *server) getBroadcast(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if _, err := uuid.Parse(id); err != nil {
		core.WriteError(w, r, apicode.BroadcastNotFound, "broadcast not found")
		return
	}
	read, err := s.readBroadcast(r.Context(), who, id, texttrees.Wanted(r), &who)
	unseen := err == nil && len(read.Recipients) == 0 && core.ViewerHidesRows(r.Context())
	if unseen || errors.Is(err, pgx.ErrNoRows) {
		core.WriteError(w, r, apicode.BroadcastNotFound, "broadcast not found")
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, read)
}

func (s *server) readBroadcast(ctx context.Context, who model.Actor, id string, trees bool, scopeFor *model.Actor) (broadcastRead, error) {
	var read broadcastRead
	var author []byte
	if err := s.Deps.Store.Pool.QueryRow(ctx, `
		select id::text, author, body, delivery, created_at from broadcasts where id = $1
	`, id).Scan(&read.ID, &author, &read.Body, &read.Delivery, &read.CreatedAt); err != nil {
		return broadcastRead{}, err
	}
	if err := json.Unmarshal(author, &read.Author); err != nil {
		return broadcastRead{}, err
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	read.attachTrees(reader)
	recipients, err := s.loadBroadcastRecipients(ctx, who, read.ID, reader, scopeFor)
	if err != nil {
		return broadcastRead{}, err
	}
	read.Recipients = recipients
	reader.Resolve()
	return read, nil
}

func broadcastCopiesStatement(seen string) string {
	return `
		select ` + core.MessageColumns + `
		from messages
		where broadcast_id = $1` + seen + `
		order by broadcast_position nulls last, created_at, id
	`
}

var (
	broadcastCopiesQuery     = broadcastCopiesStatement("")
	seenBroadcastCopiesQuery = broadcastCopiesStatement(` and ` + access.MessageClause("messages", "$2"))
)

func (s *server) loadBroadcastRecipients(ctx context.Context, who model.Actor, broadcastID string, reader *texttrees.Reader, scopeFor *model.Actor) ([]broadcastRecipient, error) {
	statement, args := core.HeldStatement(ctx, broadcastCopiesQuery, seenBroadcastCopiesQuery, broadcastID)
	rows, err := s.Deps.Store.Pool.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := []model.Message{}
	for rows.Next() {
		message, err := core.ScanMessage(rows)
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
	deliveries, err := s.LoadMessageDeliveries(ctx, s.Deps.Store.Pool, ids)
	if err != nil {
		return nil, err
	}
	replies, scopes, err := s.LoadMessageReplyChains(ctx, s.Deps.Store.Pool, ids, scopeFor)
	if err != nil {
		return nil, err
	}
	if err := core.HydrateThreadReplyBlocks(ctx, s.Deps.Store.Pool, who, messages, replies); err != nil {
		return nil, err
	}
	if scopeFor != nil {
		core.NameMessageScopes(messages, replies, scopes)
	}
	recipients := make([]broadcastRecipient, len(messages))
	for index, message := range messages {
		message.Deliveries = deliveries[message.ID]
		recipients[index].SessionID = strings.TrimPrefix(core.MessageTarget(message.Target), "session:")
		recipients[index].Message.Message = message
		recipients[index].Message.Shape(reader)
		recipients[index].Replies = core.ShapedMessages(replies[message.ID], reader)
	}
	return recipients, nil
}
