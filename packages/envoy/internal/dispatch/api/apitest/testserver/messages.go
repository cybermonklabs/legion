//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func NewTargetedMessageHandler(t *testing.T, envoyURL string) (http.Handler, *store.Store) {
	t.Helper()
	return NewTargetedMessageHandlerOn(t, envoyURL, nil)
}

func NewTargetedMessageHandlerOn(t *testing.T, envoyURL string, clock *clocktest.Fake) (http.Handler, *store.Store) {
	t.Helper()
	options := TestServerOptions{EnvoyURL: envoyURL, Relay: true}
	if clock != nil {
		options.Clock = clock
	}
	handler, database, _ := NewTestServer(t, options)
	return handler, database
}

func ReadMessageDelivery(t *testing.T, database *store.Store, messageID string, attempt int) model.MessageDelivery {
	t.Helper()
	row, err := conversationkit.ScanMessageDeliveryForTest(database.Pool.QueryRow(context.Background(),
		`select `+conversationkit.MessageDeliveryColumnsForTest+` from message_deliveries where message_id = $1 and attempt = $2`,
		messageID, attempt,
	))
	if err != nil {
		t.Fatalf("read attempt %d: %v", attempt, err)
	}
	return row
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
