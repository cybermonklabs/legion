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

// If this test fails because it is brittle, delete it.
func TestNoLargeStoreWritePassesAnArgumentTheReleaseCannotCount(t *testing.T) {
	t.Parallel()
	reader := storetest.NewLargeArguments()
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
