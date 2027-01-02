package main

import (
	"context"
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

// TestTheBootHandsTheVerificationWriterDispatchsCanonicalOrigin: the writer the boot builds links
// each stored decision on the canonical origin of the origins the API reads links at
// (DISPATCH_SERVER_URL less one trailing `/`), and on none where the boot has no server URL.
func TestTheBootHandsTheVerificationWriterDispatchsCanonicalOrigin(t *testing.T) {
	t.Parallel()
	_, pem := githubtest.Key(t)
	gitHub, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.verification-writer-origin", ID: 5341305, PEM: pem}, "http://127.0.0.1:1")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, serverURL, origin string
	}{
		{"a server URL", "https://dispatch.example.test", "https://dispatch.example.test"},
		{"a server URL that ends in a slash", "https://dispatch.example.test/", "https://dispatch.example.test"},
		{"no server URL", "", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			database := storetest.Open(t)
			state := verificationWriterState(t, database, true, verification.RepoEntries{{Repo: "acme/widgets", Project: "ACME"}})
			state.natsClient = nil
			state.boot.IdentityHeader = "X-Test-Identity"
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
				Events: state.broker, Docs: state.documentService, ServerURL: row.serverURL}
			if !state.buildAppContext() {
				t.Fatal("the boot stopped before it built the application")
			}
			writer, off := state.verificationWriter(gitHub)
			if writer == nil {
				t.Fatalf("the boot built no writer: %s", off)
			}
			if writer.Origin != row.origin {
				t.Errorf("with the server URL %q the writer links each decision on %q; want %q", row.serverURL, writer.Origin, row.origin)
			}
		})
	}
}
