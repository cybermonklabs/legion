//go:build testhooks

package apitest

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/envoy/envoytest"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func RequireNoSessionNode(t *testing.T, database *store.Store, session, why string) {
	t.Helper()
	if _, held, err := graphstore.ReadNode[graphstore.NoAttributes](context.Background(), database.Pool, graphstore.KindSession, session); err != nil || held {
		t.Fatalf("the store holds a node of %s before the answer: %t (err %v), want none for %s", session, held, err, why)
	}
}

// FailingSendListener is the URL of an Envoy that knows sessions and refuses each send.
func FailingSendListener(t *testing.T, sessions ...string) *envoytest.Envoy {
	t.Helper()
	stand := envoytest.New(t)
	for _, id := range sessions {
		stand.Set(envoytest.Live(id, id, QueuedModes...))
	}
	stand.Before(func(_ context.Context, call envoytest.Call) error {
		if call.Ask == envoytest.AskResolve || call.Ask == envoytest.AskRoleSend {
			return envoytest.Refused("Envoy refuses the message")
		}
		return nil
	})
	return stand.URL
}
