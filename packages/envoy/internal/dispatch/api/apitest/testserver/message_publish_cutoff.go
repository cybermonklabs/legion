//go:build testhooks

package testserver

import (
	"context"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/conversations"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func NewTakeOverWindowServer(t testing.TB, options TestServerOptions) (http.Handler, *store.Store, core.Deps) {
	t.Helper()
	options.TakeoverWindow = conversations.ListenerTakeoverWindowForTest
	return NewTestServer(t, options)
}

func QueuedAttempt(t *testing.T, database *store.Store, messageID string) model.MessageDelivery {
	t.Helper()
	RelayOutOfItsRetries(t, database, messageID)
	return SettledMessageDelivery(t, database, messageID, 1)
}

func RelayOnce(t *testing.T, served *api.ServerForTest, database *store.Store, messageID string) error {
	t.Helper()
	intents, err := ReadDeliveryIntents(context.Background(), database.Pool, `post_id = $1::uuid and state = 'pending'`, messageID)
	if err != nil || len(intents) != 1 {
		t.Fatalf("message %s's pending delivery intents = %+v (%v), want one", messageID, intents, err)
	}
	_, err = api.ServerBackgroundForTest(served).RelayIntent(context.Background(), intents[0], nil, model.Fence{})
	return err
}
