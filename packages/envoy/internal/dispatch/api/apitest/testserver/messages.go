//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func NewTargetedMessageHandler(t *testing.T, envoyURL string) (http.Handler, *store.Store) {
	t.Helper()
	return NewTargetedMessageHandlerOn(t, envoyURL, clocktest.Held())
}

func NewTargetedMessageHandlerOn(t *testing.T, envoyURL string, clock *clocktest.Fake) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := NewTestServer(t, TestServerOptions{EnvoyURL: envoyURL, Relay: true, Clock: clock})
	return handler, database
}

func ReadMessageDelivery(t *testing.T, database *store.Store, messageID string, attempt int) model.MessageDelivery {
	t.Helper()
	row, err := conversationkit.ScanCommentDeliveryForTest(database.Pool.QueryRow(context.Background(),
		`select `+inboxsql.CommentDeliveryColumns+` from comment_deliveries where comment_id = $1 and attempt = $2`,
		messageID, attempt,
	))
	if err != nil {
		t.Fatalf("read attempt %d: %v", attempt, err)
	}
	return core.MessageDeliveryOfForTest(row)
}

func SettledMessageDelivery(t *testing.T, database *store.Store, messageID string, attempt int) model.MessageDelivery {
	t.Helper()
	AwaitAttemptSettled(t, database, messageID, "", attempt)
	return ReadMessageDelivery(t, database, messageID, attempt)
}

func SettledMessageDeliveryOn(
	t *testing.T, database *store.Store, messageID string, attempt int, fake *clocktest.Fake, calls *apitest.ListenerCalls,
) model.MessageDelivery {
	t.Helper()
	awaitAttemptSettledOn(t, database, messageID, "", attempt, fake, calls)
	return ReadMessageDelivery(t, database, messageID, attempt)
}
