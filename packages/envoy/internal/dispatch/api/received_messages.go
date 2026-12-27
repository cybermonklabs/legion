package api

import (
	"context"
	"fmt"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const receivedMessageStatement = `select exists (select from messages where id = $1 and target = 'session:' || $2::text
	and (issue_key is null or not $3))`

type receivedMessageKey struct{}

// admitReceiver admits, on a route that declares OwnerAnswersReceivedMessage, a caller who may not read
// the message that the path names, where the caller's credential proves the session that the message was
// sent to. Each recipient of a broadcast has a message of its own, so a session is admitted to its own
// alone. A session that only the body names is not admitted. Neither is a delegated credential to a
// message on an issue: its write would be refused as outside its project, which tells that the message
// exists.
func (s *server) admitReceiver(r *http.Request, route apiRoute) (*http.Request, bool, error) {
	if !slices.Contains(route.OwnerRules, store.OwnerAnswersReceivedMessage) {
		return r, false, nil
	}
	caller, _, err := s.optionalActor(r)
	if err != nil || !credentialProvesSession(caller) {
		return r, false, err
	}
	var received bool
	ctx := asof.WithoutCut(r.Context())
	err = store.AsOwnerIn(ctx, s.deps.Store.Pool, store.OwnerAnswersReceivedMessage, func(q store.Queryer) error {
		return q.QueryRow(ctx, receivedMessageStatement, r.PathValue("id"), caller.ID, delegatedRequest(r)).Scan(&received)
	})
	if unaddressed(err) {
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

// receivedOnly is whether admitReceiver admitted the request: its caller may accept and answer the message
// of the path, and may not read it.
func receivedOnly(ctx context.Context) bool {
	received, _ := ctx.Value(receivedMessageKey{}).(bool)
	return received
}

// readReceived runs fn on q, as the tables' owner where the request is receivedOnly.
func readReceived(ctx context.Context, q store.Queryer, fn func(q store.Queryer) error) error {
	if !receivedOnly(ctx) {
		return fn(q)
	}
	return store.AsOwnerIn(ctx, q, store.OwnerAnswersReceivedMessage, fn)
}

// writeReceived runs fn on tx, as the tables' owner where the request is receivedOnly. The owner's role
// must be given back before a commit, so fn never commits tx.
func writeReceived(ctx context.Context, tx pgx.Tx, fn func(tx pgx.Tx) error) error {
	if !receivedOnly(ctx) {
		return fn(tx)
	}
	return store.AsOwner(ctx, tx, store.OwnerAnswersReceivedMessage, fn)
}

func loadReceivedMessage(ctx context.Context, q store.Queryer, id string) (model.Message, error) {
	var message model.Message
	err := readReceived(ctx, q, func(q store.Queryer) (err error) {
		message, err = scanMessage(q.QueryRow(ctx, messageByIDSQL, id))
		return err
	})
	return message, err
}
