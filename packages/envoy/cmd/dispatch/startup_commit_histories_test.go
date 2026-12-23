package main

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Delivery's readers start no load of a history at GitHub's cap: they credit a pull request from
// what a results read's load left in the process's memo of whole histories, or meet its held
// failure, so Delivery's Attributor and the API's hold one memo. The process's Attributor
// (processAttributor) and the API's, as buildAppContext builds the app context, hold the same
// one. Its control is a second delivery.NewCommitHistories() for either Attributor.
func TestDeliveryAndTheAPIHoldOneMemoOfWholeHistories(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := testwait.Context(t)
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	boot := bootConfig{IdentityHeader: "X-Test-Identity"}
	identity := requestIdentityFor(boot, testSigningKey, people, nil, nil, nil)
	broker := events.NewBroker()
	documents := docs.New(docs.Deps{Store: database, Events: broker, Identity: identity})
	t.Cleanup(func() {
		if err := documents.Shutdown(ctx); err != nil {
			t.Errorf("shut down documents: %v", err)
		}
	})
	startup := startupState{
		ctx: ctx, boot: boot, database: database, broker: broker, documentService: documents,
		attributor: processAttributor(nil, mergewindow.ApprovalCheck{}, time.Time{}, nil),
		built: routes.AppContextOptions{
			Store: database, People: people, SigningKey: testSigningKey, Identity: identity,
			Events: broker, Docs: documents, ServerURL: "https://dispatch.example",
		},
	}
	closeWatch, ok := startup.buildAppContext()
	if !ok {
		t.Fatal("application setup stopped before it built the app context")
	}
	t.Cleanup(closeWatch)
	held, api := startup.attributor.CommitHistories(), startup.appCtx.APIDeps().Attributor.CommitHistories()
	if held == nil || api != held {
		t.Fatalf("Delivery's Attributor holds the memo %p and the API's %p; want one memo, held by both", held, api)
	}
}
