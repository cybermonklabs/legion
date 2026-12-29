//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func IntentOfPost(t *testing.T, database *store.Store, post string) model.DeliveryIntent {
	t.Helper()
	intents := IntentsOf(t, database, post)
	if len(intents) == 0 {
		t.Fatalf("the post %s has no delivery intent", post)
	}
	return intents[len(intents)-1]
}

func RequireRelayed(t *testing.T, s *api.ServerForTest, post string) {
	t.Helper()
	if err := RelayOnce(t, s, api.ServerDepsForTest(s).Store, post); err != nil {
		t.Fatalf("relay the intent of %s: %v", post, err)
	}
}
