package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const receivedMessageStatement = `select exists (select from messages m where m.id = $1 and m.target = 'session:' || $2::text
	and (m.issue_key is null or not $3)
	and (exists (select from message_deliveries d where d.message_id = m.id and d.session_id = $2 offset 0)
		or exists (select from delivery_intents i where i.post_kind in ('` + model.IntentPostMessage + `', '` + model.IntentPostBroadcast + `')
			and i.post_id = m.id and i.target = m.target and i.addressee = $2 offset 0)))`

type receivedMessageKey struct{}

func (s *server) admitReceiver(r *http.Request, route core.ApiRoute) (*http.Request, bool, error) {
	if !slices.Contains(route.OwnerRules, store.OwnerAnswersReceivedMessage) {
		return r, false, nil
	}
	caller, _, admitted := core.AdmittedCallerOf(r)
	if !admitted {
		return r, false, core.ErrNoAdmittedCaller
	}
	if !core.CredentialProvesSession(caller) {
		return r, false, nil
	}
	var received bool
	ctx := asof.WithoutCut(r.Context())
	err := store.AsOwnerIn(ctx, s.Deps.Store.Pool, store.OwnerAnswersReceivedMessage, func(q store.Queryer) error {
		return q.QueryRow(ctx, receivedMessageStatement, r.PathValue("id"), caller.ID, caller.Credential != nil && caller.Credential.Delegated).Scan(&received)
	})
	if core.Unaddressed(err) {
		return r, false, nil
	}
	if err != nil {
		return r, false, fmt.Errorf("read whether the caller's session received the message: %w", err)
	}
	if !received {
		return r, false, nil
	}
	return r.WithContext(context.WithValue(r.Context(), receivedMessageKey{}, true)), true, nil
}

func receivedOnly(ctx context.Context) bool {
	received, _ := ctx.Value(receivedMessageKey{}).(bool)
	return received
}

func readReceived(ctx context.Context, q store.Queryer, fn func(q store.Queryer) error) error {
	if !receivedOnly(ctx) {
		return fn(q)
	}
	return store.AsOwnerIn(ctx, q, store.OwnerAnswersReceivedMessage, fn)
}

func writeReceived(ctx context.Context, tx pgx.Tx, fn func(tx pgx.Tx) error) error {
	if !receivedOnly(ctx) {
		return fn(tx)
	}
	return store.AsOwner(ctx, tx, store.OwnerAnswersReceivedMessage, fn)
}

func (s *server) loadReceivedMessage(ctx context.Context, q store.Queryer, id string) (model.Message, error) {
	var message model.Message
	err := readReceived(ctx, q, func(q store.Queryer) (err error) {
		message, err = s.LoadMessage(ctx, q, "", id)
		return err
	})
	return message, err
}
