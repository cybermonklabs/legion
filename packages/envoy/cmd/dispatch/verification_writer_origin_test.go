package main

import (
	"context"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/verification"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// TestTheBootHandsTheVerificationWriterDispatchsCanonicalOrigin checks which origin the writer
// uses for decision links and that it refuses to start without one.
func TestTheBootHandsTheVerificationWriterDispatchsCanonicalOrigin(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	gitHub, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.verification-writer-origin", ID: 5341305, PEM: pem}, "http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, serverURL, origin string
		served                  []string
	}{
		{name: "a server URL", serverURL: "https://dispatch.example.test", origin: "https://dispatch.example.test", served: []string{"https://other.example.test"}},
		{name: "a server URL that ends in a slash", serverURL: "https://dispatch.example.test/", origin: "https://dispatch.example.test"},
		{name: "the first served origin", served: []string{"https://first.example.test", "https://second.example.test"}, origin: "https://first.example.test"},
		{name: "no origin"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			state := verificationWriterState(t, database, true, verification.RepoEntries{{Repo: "acme/widgets", Project: "ACME"}})
			buildVerificationWriterApp(t, state, row.serverURL, row.served)
			writer, off := state.verificationWriter(gitHub)
			if row.origin == "" {
				if writer != nil || !strings.Contains(off, "canonical origin") {
					t.Fatalf("with no origin, the boot built a writer: %t (off %q); want no writer and a reason naming the canonical origin", writer != nil, off)
				}
				return
			}
			if writer == nil {
				t.Fatalf("the boot built no writer: %s", off)
			}
			if writer.Origin != row.origin {
				t.Errorf("with the server URL %q the writer links each decision on %q; want %q", row.serverURL, writer.Origin, row.origin)
			}
		})
	}
}

func buildVerificationWriterApp(t *testing.T, state *startupState, serverURL string, served []string) {
	t.Helper()
	database := state.database
	state.natsClient = nil
	state.boot.IdentityHeader = "X-Test-Identity"
	state.boot.ServedOrigins = served
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	identity := requestIdentityFor(state.boot, testSigningKey, people, nil, nil, nil)
	state.broker = events.NewBroker()
	state.documentService = docs.New(docs.Deps{Store: database, Events: state.broker, Identity: identity})
	t.Cleanup(func() {
		if err := state.documentService.Shutdown(context.Background()); err != nil {
			t.Errorf("shut the document service down: %v", err)
		}
	})
	state.built = routes.AppContextOptions{Store: database, People: people, SigningKey: testSigningKey, Identity: identity,
		Events: state.broker, Docs: state.documentService, ServerURL: serverURL}
	if !state.buildAppContext() {
		t.Fatal("the boot stopped before it built the application")
	}
}
