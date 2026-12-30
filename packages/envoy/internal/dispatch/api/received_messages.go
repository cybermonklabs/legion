package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const receivedMessageStatement = `select
	exists (select from message_deliveries d where d.message_id = m.id and d.session_id = $2
		and (d.state = '` + model.DeliveryStateSent + `' or d.accepted_at is not null or d.error_author is not null) offset 0),
	exists (select from message_deliveries d where d.message_id = m.id and d.session_id = $2 offset 0)
		or exists (select from delivery_intents i where i.post_kind in ('` + model.IntentPostMessage + `', '` + model.IntentPostBroadcast + `')
			and i.post_id = m.id and i.target = m.target and i.addressee = $2 offset 0)
	from messages m where m.id = $1 and m.target = 'session:' || $2::text and (m.issue_key is null or not $3)`

const receivedSideQuestionStatement = `select
	d.agent_answer is not null or not d.question_owed and d.side_question_claimed_at is null,
	d.side_question_claimed_at is not null and not d.question_owed
	from definitions d where d.id = $1 and d.writer = $2::text and d.agent_question is not null and not $3`

const receivedMentionStatement = `select
	exists (select from comment_deliveries d where d.comment_id = c.id and d.target = 'session:' || $2::text and d.session_id = $2
		and (d.state = '` + model.DeliveryStateSent + `' or d.error_author is not null) offset 0),
	exists (select from comment_deliveries d where d.comment_id = c.id and d.target = 'session:' || $2::text and d.session_id = $2 offset 0)
		or exists (select from delivery_intents i where i.post_kind = '` + model.IntentPostComment + `'
			and i.post_id = c.id and i.target = 'session:' || $2::text and i.addressee = $2 offset 0)
	from comments c join artifacts a on a.id = c.artifact_id
	where c.id = $1 and c.issue_key is null and a.session_id is not null and not $3`

const (
	messageOnNoIssueStatement      = `select issue_key is null from messages where id = $1`
	commentOfConversationStatement = `select c.issue_key is null and exists (select from artifacts a where a.id = c.artifact_id and a.session_id is not null)
	from comments c where c.id = $1`
)

type receivedKind struct {
	path      projectPath
	rule      store.OwnerRule
	table     string
	targeted  bool
	statement string
	seen      string
}

var receivedKinds = []receivedKind{
	{path: projectPathMessage, rule: store.OwnerAnswersReceivedMessage, table: "messages", targeted: true, statement: receivedMessageStatement, seen: messageOnNoIssueStatement},
	{path: projectPathMessage, rule: store.OwnerAnswersReceivedQuestion, table: "definitions", statement: receivedSideQuestionStatement},
	{path: projectPathComment, rule: store.OwnerAnswersReceivedQuestion, table: "comments", targeted: true, statement: receivedMentionStatement, seen: commentOfConversationStatement},
}

type receivedItem struct {
	session string
	rule    store.OwnerRule
	seen    bool
}

type receivedItemKey struct{}

func (k receivedKind) servedBy(route apiRoute) bool {
	return k.path == route.ProjectOf && slices.Contains(route.OwnerRules, k.rule)
}

func (s *server) admitAnswer(r *http.Request, route apiRoute) (*http.Request, bool, error) {
	at := slices.IndexFunc(receivedKinds, func(kind receivedKind) bool { return kind.seen != "" && kind.servedBy(route) })
	if at < 0 {
		return r, false, nil
	}
	kind, ctx := receivedKinds[at], asof.WithoutCut(r.Context())
	var offProject bool
	err := s.deps.Store.Pool.QueryRow(ctx, kind.seen, r.PathValue("id")).Scan(&offProject)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return r, false, fmt.Errorf("read where a row of %s stands: %w", kind.table, err)
	}
	if !offProject {
		return r, false, nil
	}
	return r.WithContext(context.WithValue(r.Context(), receivedItemKey{}, receivedItem{rule: kind.rule, seen: true})), true, nil
}

func (s *server) admitReceiver(r *http.Request, route apiRoute) (*http.Request, bool, error) {
	if !slices.ContainsFunc(receivedKinds, func(kind receivedKind) bool { return kind.servedBy(route) }) {
		return r, false, nil
	}
	caller, _, admitted := admittedCallerOf(r)
	if !admitted {
		return r, false, errNoAdmittedCaller
	}
	if !credentialProvesSession(caller) {
		return r, false, nil
	}
	for _, kind := range receivedKinds {
		if !kind.servedBy(route) {
			continue
		}
		received, err := s.sessionReceived(r, caller, kind)
		if err != nil {
			return r, false, err
		}
		if received {
			item := receivedItem{session: caller.ID, rule: kind.rule}
			return r.WithContext(context.WithValue(r.Context(), receivedItemKey{}, item)), true, nil
		}
	}
	return r, false, nil
}

func (s *server) sessionReceived(r *http.Request, caller model.Actor, kind receivedKind) (bool, error) {
	ctx, id := asof.WithoutCut(r.Context()), r.PathValue("id")
	var handed, tried bool
	err := store.AsOwnerIn(ctx, s.deps.Store.Pool, kind.rule, func(q store.Queryer) error {
		return q.QueryRow(ctx, kind.statement, id, caller.ID, caller.Credential != nil && caller.Credential.Delegated).Scan(&handed, &tried)
	})
	if unaddressed(err) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read whether the caller's session received a row of %s: %w", kind.table, err)
	}
	if handed || !tried {
		return handed, nil
	}
	target := ""
	if kind.targeted {
		target = "session:" + caller.ID
	}
	reads, err := s.receivingSessionReads(ctx, caller.ID, kind.table, id, target)
	if errors.Is(err, envoybus.ErrItemUndecided) {
		return false, nil
	}
	if err != nil {
		return false, s.refuseUnreadRecipient("session:"+caller.ID, caller.ID, err)
	}
	return reads, nil
}

func receivedBy(ctx context.Context) (receivedItem, bool) {
	item, received := ctx.Value(receivedItemKey{}).(receivedItem)
	return item, received
}

func receivedOnly(ctx context.Context) bool {
	item, received := receivedBy(ctx)
	return received && !item.seen
}

func receivedSession(ctx context.Context) *string {
	if !receivedOnly(ctx) {
		return nil
	}
	item, _ := receivedBy(ctx)
	return &item.session
}

func readReceived(ctx context.Context, q store.Queryer, fn func(q store.Queryer) error) error {
	if !receivedOnly(ctx) {
		return fn(q)
	}
	item, _ := receivedBy(ctx)
	return store.AsOwnerIn(ctx, q, item.rule, fn)
}

func writeReceived(ctx context.Context, tx pgx.Tx, fn func(tx pgx.Tx) error) error {
	item, received := receivedBy(ctx)
	if !received {
		return fn(tx)
	}
	return store.AsOwner(ctx, tx, item.rule, fn)
}

func loadReceivedMessage(ctx context.Context, q store.Queryer, id string) (model.Message, error) {
	var message model.Message
	err := readReceived(ctx, q, func(q store.Queryer) (err error) {
		message, err = scanMessage(q.QueryRow(ctx, messageByIDSQL, id))
		return err
	})
	return message, err
}
