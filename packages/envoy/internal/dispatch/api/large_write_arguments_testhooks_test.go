//go:build testhooks

package api

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A pooled connection gives back a statement's arguments on release only when the arguments it
// counts pass store.LargeArgumentBytesForTest, and it counts only the kinds whose size it reads
// cheaply (store.CountedArgumentBytesForTest): a value pgx encodes by marshalling it is not
// counted. So every statement a large write runs, alone or in a batch, must pass its bytes in a
// kind the release counts, or a connection keeps that write for the half hour it idles.
func TestNoLargeStoreWritePassesAnArgumentTheReleaseCannotCount(t *testing.T) {
	t.Parallel()
	reader := storetest.NewLargeArguments()
	// Registered before the server, so it runs after the server's own cleanups have shut its
	// document services down, and reads a statement a write left running too.
	testcleanup.Add(t, func() { reader.RequireCounted(t) })
	listener, _ := newBroadcastListener(t, broadcastSessions)
	options := architectureAppOptions(t, largeNoteRepository())
	options.tracer = reader
	options.envoyURL = listener.URL
	handler, database, _, srv := newRegisteredTestServer(t, options)
	editor := docs.New(docs.Deps{Store: database, Identity: headerIdentity(database), Settle: time.Hour})
	testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), editor) })
	issue := createInteractionIssue(t, handler, "LARGE", "Large writes", "A spec.")
	rig := largeWriteRig{
		handler: handler, database: database, issueKey: issue.Key, specID: issue.PrimaryArtifactID, editor: editor,
	}
	names := make([]string, 0, len(largeWrites))
	for _, large := range largeWrites {
		reader.Begin(large.name)
		large.write(t, rig)
		awaitBackgroundWrites(t, srv)
		names = append(names, large.name)
	}
	reader.Begin("a write left running")
	reader.RequireLarge(t, names...)
}
