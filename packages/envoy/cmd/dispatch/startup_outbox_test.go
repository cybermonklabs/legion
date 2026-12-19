package main

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The outbox and the write answers judge an event's copies through a stored route by the API
// server's own rule: the deps roleHolderDeps builds for both carry a judgment (a nil one judges
// nothing, and every copy would go), and it calls whatever prepareServer stored from the
// registered server (api.Background.WriterReaches), refusing with an error until then.
func TestTheOutboxDepsJudgeCopiesThroughTheRegisteredServersRule(t *testing.T) {
	t.Parallel()
	var startup startupState
	deps := startup.roleHolderDeps(&store.Store{})
	if deps.WriterReaches == nil {
		t.Fatal("roleHolderDeps carries no WriterReaches: every copy through a stored route would go unjudged")
	}
	writer := model.Actor{Kind: "user", ID: "carol@example.com"}
	route := model.Route{Kind: "role", ID: "legion-priv-priv-1-reviewer"}
	if _, err := deps.WriterReaches(context.Background(), writer, nil, nil, route); err == nil {
		t.Fatal("a judgment before the API server is registered answered no error, want one, so the event backs off")
	}
	var asked []model.Route
	reaches := func(_ context.Context, _ model.Actor, _, _ *string, route model.Route) (bool, error) {
		asked = append(asked, route)
		return false, nil
	}
	startup.writerReaches.Store(&reaches)
	if reached, err := deps.WriterReaches(context.Background(), writer, nil, nil, route); err != nil || reached || len(asked) != 1 || asked[0] != route {
		t.Fatalf("the judgment answered %t, %v and asked the stored rule %v, want false, nil from one ask of %v", reached, err, asked, route)
	}
}
