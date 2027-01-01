package conversations

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody/lineending"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	apiaccess "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/apirefusal"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/displaymodel"
	dispatchenvoy "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/envoy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/graphstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/itemblocks"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/routing"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/texttrees"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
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

type BroadcastRead struct {
	broadcast
	Recipients []broadcastRecipient `json:"recipients"`
}

type broadcastCreated struct {
	BroadcastRead `dispatch:"private"`
	Excluded      []core.BroadcastExclusion `json:"excluded"`
}

type BroadcastTarget struct {
	sessionID string
	title     string
	reason    string
}

type CreateBroadcastInput struct {
	Body           string          `json:"body" required:"true"`
	Delivery       string          `json:"delivery" required:"true"`
	SessionIDs     []string        `json:"session_ids" required:"true"`
	IdempotencyKey json.RawMessage `json:"idempotency_key"`
}

func (s *Server) CreateBroadcast(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.BroadcastRecovery]) {
	actor, ok := s.ActingPerson(w, r)
	if !ok {
		return
	}
	var input CreateBroadcastInput
	if err := core.DecodeJSON(r, &input); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if input.IdempotencyKey != nil {
		core.WriteError(w, r, apicode.InvalidJSON,
			"idempotency_key is the Idempotency-Key header, not a body member")
		return
	}
	s.sendBroadcast(w, r, actor, input.Body, input.Delivery, input.SessionIDs, recovery)
}

func (s *Server) sendBroadcast(w http.ResponseWriter, r *http.Request, actor model.Actor, body, delivery string, sessionIDs []string, recovery core.RecoveryHandle[core.BroadcastRecovery]) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.sendBroadcast(w, r, actor, body, delivery, sessionIDs, recovery)
	}) {
		return
	}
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
	visibility, err := s.AgentRosterVisibility(r.Context(), w, requested, false)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	visible := slices.DeleteFunc(slices.Clone(requested), func(sessionID string) bool { return !visibility.Seen[sessionID] })
	sessions, err := conversationkit.Of(s.Server).ResolveBroadcastSessions(r.Context(), visible)
	if err != nil {
		if errors.Is(err, dispatchenvoy.ErrUnavailable) {
			if !accesslog.ClosedByClient(w, err) {
				s.Log().Warn("dispatch: the Envoy listener did not answer for every session a broadcast names",
					append([]any{"code", apicode.EnvoyUnavailable.Name(), "operation", core.RouteName(r.Context())}, apirefusal.LogFields(err)...)...)
			}
			core.WriteError(w, r, apicode.EnvoyUnavailable, "the Envoy listener did not answer for every session the broadcast names, so nothing was sent; send it again")
			return
		}
		s.WriteHandlerError(w, r, err)
		return
	}
	seen, err := s.SeesAgentsAfterWait(r.Context(), w, visible...)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	maps.DeleteFunc(sessions, func(sessionID string, _ dispatchenvoy.Session) bool { return !seen[sessionID] })
	targets := resolveBroadcastTargets(requested, delivery, sessions)
	recipients := make([]BroadcastTarget, 0, len(targets))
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

	created, events, committed, err := s.WriteBroadcast(r.Context(), actor, body, delivery, recipients, excluded, recovery)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.PublishAt(r.Context(), committed, events...)
	texttrees.ShapeBuilt(texttrees.Wanted(r), created.attachTrees)
	routing.WriteJSON(w, http.StatusCreated, broadcastCreated{BroadcastRead: created, Excluded: excluded})
}

func validateBroadcastInput(body, delivery string, sessionIDs []string) ([]string, error) {
	if strings.TrimSpace(body) == "" {
		return nil, core.Errorf(apicode.InvalidMessage, "message body is required")
	}
	if err := core.BlockBoundError(itemblocks.Check("body", body)); err != nil {
		return nil, err
	}
	if !listenerwire.IsDeliveryMode(delivery) {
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

func (s *Server) replayBroadcast(w http.ResponseWriter, r *http.Request, point core.BroadcastRecovery, _ []byte) {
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
	excluded, err := s.excludedNow(r, who, point.Excluded)
	if err == nil {
		err = s.withholdHiddenCopies(ctx, point.BroadcastID)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusCreated, broadcastCreated{BroadcastRead: read, Excluded: excluded})
}

func (s *Server) withholdHiddenCopies(ctx context.Context, id string) error {
	rows, err := s.Deps.Store.Pool.Query(ctx, `select id::text from messages where broadcast_id = $1`, id)
	if err != nil {
		return fmt.Errorf("read the copies of broadcast %s: %w", id, err)
	}
	copies, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the copies of broadcast %s: %w", id, err)
	}
	withheld, err := core.AttemptsWithheld(ctx, s.Deps.Store.Pool, copies...)
	if withheld {
		core.WithholdWriteRecipients(ctx)
	}
	return err
}

// excludedNow is what a broadcast left out, with an agent that the caller no longer sees as one that isn't there.
func (s *Server) excludedNow(r *http.Request, caller model.Actor, stored []core.BroadcastExclusion) ([]core.BroadcastExclusion, error) {
	excluded := append([]core.BroadcastExclusion{}, stored...)
	if len(excluded) == 0 {
		return excluded, nil
	}
	viewer, hides, err := s.ViewerHidingRows(r, caller)
	if err != nil || !hides {
		return excluded, err
	}
	ids := make([]string, len(excluded))
	for at, exclusion := range excluded {
		ids[at] = exclusion.SessionID
	}
	rows, err := s.Deps.Store.Pool.Query(r.Context(), `select named.id from unnest($1::text[]) named (id)
		where `+access.SessionClause("named.id", "$2"), ids, access.VisibilityArgument(viewer))
	if err != nil {
		return nil, fmt.Errorf("read which agents the caller sees: %w", err)
	}
	seen, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which agents the caller sees: %w", err)
	}
	for at := range excluded {
		if !slices.Contains(seen, excluded[at].SessionID) {
			excluded[at].Title, excluded[at].Reason = "", contracts.NoLiveSession
		}
	}
	return excluded, nil
}

func (s *Server) laterBuildBroadcast(ctx context.Context, id string) error {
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
		return LaterBuildRecovery()
	}
	return nil
}

func resolveBroadcastTargets(
	requested []string, delivery string, live map[string]dispatchenvoy.Session,
) []BroadcastTarget {
	targets := make([]BroadcastTarget, 0, len(requested))
	for _, sessionID := range requested {
		session, ok := live[sessionID]
		switch {
		case !ok, session.State == dispatchenvoy.StateGone:
			targets = append(targets, BroadcastTarget{sessionID: sessionID, reason: contracts.NoLiveSession})
		case !apiaccess.AdvertisesDelivery(session, delivery):
			targets = append(targets, BroadcastTarget{
				sessionID: sessionID, title: session.Title, reason: "does not advertise " + delivery,
			})
		default:
			targets = append(targets, BroadcastTarget{sessionID: sessionID, title: session.Title})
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

func (s *Server) WriteBroadcast(
	ctx context.Context,
	actor model.Actor,
	body, delivery string,
	recipients []BroadcastTarget,
	excluded []core.BroadcastExclusion,
	recovery core.RecoveryHandle[core.BroadcastRecovery],
) (BroadcastRead, []model.Event, time.Time, error) {
	author, err := json.Marshal(actor)
	if err != nil {
		return BroadcastRead{}, nil, time.Time{}, err
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return BroadcastRead{}, nil, time.Time{}, err
	}
	defer tx.Rollback(ctx)
	if err := recovery.HoldUntilBound(ctx, tx); err != nil {
		return BroadcastRead{}, nil, time.Time{}, err
	}
	sent := BroadcastRead{broadcast: broadcast{Author: actor, Body: body, Delivery: delivery}}
	if err := tx.QueryRow(ctx, `
		insert into broadcasts (author, body, delivery)
		values ($1, $2, $3)
		returning id::text, created_at
	`, author, body, delivery).Scan(&sent.ID, &sent.CreatedAt); err != nil {
		return BroadcastRead{}, nil, time.Time{}, err
	}
	events := make([]model.Event, 0, len(recipients))
	sent.Recipients = make([]broadcastRecipient, 0, len(recipients))
	var intentIDs []string
	for position, recipient := range recipients {
		target := "session:" + recipient.sessionID
		messageID := uuid.NewString()
		messageNode, err := conversationkit.PlanMessageNode(ctx, tx, messageID, nil, nil, actor, &target, sent.CreatedAt)
		if err != nil {
			return BroadcastRead{}, nil, time.Time{}, err
		}
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			graphstore.QueueNodes(b, messageNode)
			return nil
		}); err != nil {
			return BroadcastRead{}, nil, time.Time{}, err
		}
		message, err := conversationkit.ScanMessage(tx.QueryRow(ctx, `
			insert into messages (id, issue_key, author, body, target, broadcast_id, broadcast_position)
			values ($1, null, $2, $3, $4, $5, $6)
			returning `+conversationkit.MessageColumns+`
		`, messageID, author, body, target, sent.ID, position))
		if err != nil {
			return BroadcastRead{}, nil, time.Time{}, err
		}
		if _, err := refs.IndexItem(ctx, tx, refs.ItemMessage, message.ID, message.Body, s.Deps.Origins, message.CreatedAt, nil, nil); err != nil {
			return BroadcastRead{}, nil, time.Time{}, err
		}
		payload := conversationkit.MessageReplyThread{}.Payload(message, model.ReferenceChanges{})
		payload.ThreadLogins, err = MessageThreadLogins(ctx, tx, message)
		if err != nil {
			return BroadcastRead{}, nil, time.Time{}, err
		}
		var event model.Event
		var attempt model.MessageDelivery
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			if err := s.Deps.Events.QueueAppend(b, conversationkit.MessageEvent(message, model.MessageCreated, actor, payload), func(written model.Event) {
				event = written
			}); err != nil {
				return err
			}
			graphstore.QueueCaused(b, messageNode, graphstore.LatestEvent)
			b.Queue("", `
				insert into message_deliveries (message_id, attempt, delivery, session_id, state, claimed_at, requested_by)
				values ($1, 1, $2, $3, 'pending', now(), $4)
				returning `+conversationkit.MessageDeliveryColumns,
				message.ID, delivery, recipient.sessionID, author,
			).QueryRow(func(row pgx.Row) error {
				var err error
				attempt, err = conversationkit.ScanMessageDelivery(row)
				return err
			})
			conversationkit.QueueLatestEventDeliveryIntent(b, conversationkit.DeliveryIntentInsert{
				PostKind:      model.IntentPostBroadcast,
				PostID:        message.ID,
				Target:        target,
				Attempt:       1,
				EventOwner:    conversationkit.MessageEventOwnerKey(message, target),
				Addressee:     recipient.sessionID,
				Reason:        model.IntentReasonBroadcast,
				Delivery:      delivery,
				ConnectedOnly: false,
				DedupeID:      model.MessageIdempotencyKey(message.ID, delivery),
			}, &intentIDs)
			return nil
		}); err != nil {
			return BroadcastRead{}, nil, time.Time{}, err
		}
		events = append(events, event)
		message.Deliveries = []model.MessageDelivery{attempt}
		sent.Recipients = append(sent.Recipients, broadcastRecipient{
			SessionID: recipient.sessionID, Message: NewShapedMessage(message, false), Replies: []core.ShapedMessage{},
		})
	}
	if err := recovery.Bind(ctx, tx, core.BroadcastRecovery{BroadcastID: sent.ID, Excluded: excluded}); err != nil {
		return BroadcastRead{}, nil, time.Time{}, err
	}
	err = s.Hooks.RunBeforeDeliveryCommit(ctx, tx, core.DeliveryWrite{
		PostKind:  model.IntentPostBroadcast,
		PostID:    sent.ID,
		IntentIDs: intentIDs,
	})
	if err == nil {
		err = tx.Commit(ctx)
	}
	if err != nil {
		return BroadcastRead{}, nil, time.Time{}, err
	}
	committed := s.Deps.Events.CommitReturned()
	conversationkit.Of(s.Server).StoreBodyDisplayTrees(ctx, sent.ID, body)
	return sent, events, committed, nil
}

func (s *Server) listBroadcasts(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.ActingPerson(w, r); !ok {
		return
	}
	summaries, err := s.broadcastSummaries(r.Context(), texttrees.Wanted(r), 50, 0)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	routing.WriteJSON(w, http.StatusOK, summaries)
}

const (
	broadcastSummaryColumns = `
		select b.id::text, b.author, b.body, b.delivery, b.created_at,`
	broadcastSummariesQuery = broadcastSummaryColumns + `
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
	`
)

func broadcastSeen(viewer string) string {
	return `exists (select from messages m where m.broadcast_id = b.id and ` + access.MessageClause("m", viewer) + ` offset 0)`
}

var (
	seenBroadcastSummariesQuery = `
		with page as materialized (
			select b.* from (select * from broadcasts order by created_at desc, id desc) b
			where ` + broadcastSeen("$3") + `
			limit $1 offset $2
		), copies as materialized (
			select m.id, m.broadcast_id, ` + access.MessagePartiesSQL("m.id::text") + ` as parties, ` + access.ConversationPartiesSQL("m.id::text") + ` as conversation
			from page join messages m on m.broadcast_id = page.id
		), answers as materialized (
			select d.message_id, ` + access.MessagePartiesSQL("d.reply_id::text") + ` as parties
			from copies join message_deliveries d on d.message_id = copies.id and d.reply_id is not null
		), seen as materialized (
			-- No copy belongs to an issue, so the rules for a message and for a conversation are the rule for its parties, which is
			-- asked once for each set of them: it reads several tables for each agent.
			select stated.parties
			from (select parties from copies union select conversation from copies union select parties from answers) stated
			where ` + access.PartyClause("stated.parties", "$3") + `
		)` + broadcastSummaryColumns + `
		       count(*),
		       count(*) filter (where m.conversation in (select parties from seen) and exists (
				select from answers where answers.message_id = m.id and answers.parties in (select parties from seen)))
		from page b
		join copies m on m.broadcast_id = b.id and m.parties in (select parties from seen)
		group by b.id, b.author, b.body, b.delivery, b.created_at
		order by b.created_at desc, b.id desc
	`
	seenBroadcastCountQuery = `select count(*) from broadcasts b where ` + broadcastSeen("$1")
)

func (s *Server) countBroadcasts(ctx context.Context) (total int, err error) {
	statement, args := core.HeldStatement(ctx, `select count(*) from broadcasts`, seenBroadcastCountQuery)
	err = s.Deps.Store.Pool.QueryRow(ctx, statement, args...).Scan(&total)
	return total, err
}

func (s *Server) broadcastSummaries(ctx context.Context, trees bool, limit, offset int) ([]broadcastSummary, error) {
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

func (s *Server) getBroadcast(w http.ResponseWriter, r *http.Request) {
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
	routing.WriteJSON(w, http.StatusOK, read)
}

func (s *Server) readBroadcast(ctx context.Context, who model.Actor, id string, trees bool, scopeFor *model.Actor) (BroadcastRead, error) {
	var read BroadcastRead
	var author []byte
	if err := s.Deps.Store.Pool.QueryRow(ctx, `
		select id::text, author, body, delivery, created_at from broadcasts where id = $1
	`, id).Scan(&read.ID, &author, &read.Body, &read.Delivery, &read.CreatedAt); err != nil {
		return BroadcastRead{}, err
	}
	if err := json.Unmarshal(author, &read.Author); err != nil {
		return BroadcastRead{}, err
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	read.attachTrees(reader)
	recipients, err := s.loadBroadcastRecipients(ctx, who, read.ID, reader, scopeFor)
	if err != nil {
		return BroadcastRead{}, err
	}
	read.Recipients = recipients
	reader.Resolve()
	return read, nil
}

func broadcastCopiesStatement(seen string) string {
	return `
		select ` + conversationkit.MessageColumns + `
		from messages
		where broadcast_id = $1` + seen + `
		order by broadcast_position nulls last, created_at, id
	`
}

var (
	broadcastCopiesQuery     = broadcastCopiesStatement("")
	seenBroadcastCopiesQuery = broadcastCopiesStatement(` and ` + access.MessageClause("messages", "$2"))
)

func (s *Server) loadBroadcastRecipients(ctx context.Context, who model.Actor, broadcastID string, reader *texttrees.Reader, scopeFor *model.Actor) ([]broadcastRecipient, error) {
	statement, args := core.HeldStatement(ctx, broadcastCopiesQuery, seenBroadcastCopiesQuery, broadcastID)
	rows, err := s.Deps.Store.Pool.Query(ctx, statement, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	messages := []model.Message{}
	for rows.Next() {
		message, err := conversationkit.ScanMessage(rows)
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
	replies, scopes, err := s.LoadMessageReplyChains(ctx, s.Deps.Store.Pool, ids, who)
	if err != nil {
		return nil, err
	}
	if err := HydrateThreadReplyBlocks(ctx, s.Deps.Store.Pool, who, messages, replies); err != nil {
		return nil, err
	}
	if scopeFor != nil {
		NameMessageScopes(messages, replies, scopes)
	}
	recipients := make([]broadcastRecipient, len(messages))
	for index, message := range messages {
		message.Deliveries = deliveries[message.ID]
		recipients[index].SessionID = strings.TrimPrefix(conversationkit.MessageTarget(message.Target), "session:")
		recipients[index].Message.Message = message
		recipients[index].Message.Shape(reader)
		recipients[index].Replies = ShapedMessages(replies[message.ID], reader)
	}
	return recipients, nil
}
