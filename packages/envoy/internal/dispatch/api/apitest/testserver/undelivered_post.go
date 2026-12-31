//go:build testhooks

package testserver

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func IntentOfPost(t *testing.T, database *store.Store, post string) model.DeliveryIntent {
	t.Helper()
	intents := IntentsOf(t, database, post)
	if len(intents) == 0 {
		t.Fatalf("the post %s has no delivery intent", post)
	}
	return intents[len(intents)-1]
}
