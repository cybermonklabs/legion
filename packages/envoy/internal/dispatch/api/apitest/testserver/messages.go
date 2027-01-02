//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func NewTargetedMessageHandler(t *testing.T, stand *envoytest.Envoy) (http.Handler, *store.Store) {
	t.Helper()
	return NewTargetedMessageHandlerOn(t, stand, clocktest.Held())
}

func NewTargetedMessageHandlerOn(t *testing.T, stand *envoytest.Envoy, clock *clocktest.Fake) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := NewTestServer(t, TestServerOptions{Envoy: stand, Relay: true, Clock: clock})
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

func IssueMessageRows(t *testing.T, handler http.Handler, issueKey string) []conversations.MessageReadForTest {
	t.Helper()
	rows := apitest.ReadWholeList[json.RawMessage](t, handler, "/api/v2/issues/"+issueKey+"/messages", "alice")
	threads := make([]conversations.MessageReadForTest, len(rows))
	for index, row := range rows {
		threads[index] = DecodeMessageThread(t, row)
	}
	return threads
}

func DecodeMessageThread(t testing.TB, body []byte) conversations.MessageReadForTest {
	t.Helper()
	return apitest.DecodeThread(t, body, func(read *conversations.MessageReadForTest) any { return &read.Message })
}

func ReadMessageThread(t *testing.T, handler http.Handler, id string) conversations.MessageReadForTest {
	t.Helper()
	return DecodeMessageThread(t, apitest.GetRaw(t, handler, "/api/v2/messages/"+id))
}
