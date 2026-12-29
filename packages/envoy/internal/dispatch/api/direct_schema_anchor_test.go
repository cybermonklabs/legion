package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

//nolint:paralleltest // it installs a process-wide block schema.
func TestAnAnchoredCommentRetriesWithoutClosingTheRoomOrLosingItsBrowserFlush(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	var service *docs.Service
	handler, database, _, _ := newInteractionServer(t, func(database *store.Store) docs.API {
		service = docs.New(docs.Deps{Store: database, Settle: time.Hour, MarkWait: time.Second, Identity: headerIdentity(database), TestHooks: true})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, context.Background(), service) })
		return service
	})
	issue := createInteractionIssue(t, handler, "SCHEMA", "An anchored retry", "The quick brown fox.")
	peer := connectBrowserPeer(t, service, issue.PrimaryArtifactID)
	testcleanup.Add(t, peer.close)
	if err := service.HoldRoomPersistence(issue.PrimaryArtifactID, time.Hour); err != nil {
		t.Fatal(err)
	}
	testcleanup.Add(t, func() { _ = service.HoldRoomPersistence(issue.PrimaryArtifactID, 0) })
	peer.appendToFirstParagraph(t, " A browser keystroke.")
	waitForLiveText(t, service, issue.PrimaryArtifactID, "The quick brown fox. A browser keystroke.\n")
	installAtDirectCommit(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/comments", map[string]any{
		"body": "An anchored comment stored once.",
		"anchor": map[string]any{"artifact": "spec", "quote": "quick"},
	}, "alice")
	if response.Code != http.StatusCreated {
		t.Fatalf("comment=%d %s", response.Code, response.Body.String())
	}
	if err := service.HoldRoomPersistence(issue.PrimaryArtifactID, 0); err != nil {
		t.Fatal(err)
	}
	peer.barrier(t)
	var comments int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from comments where issue_key = $1`, issue.Key).Scan(&comments); err != nil {
		t.Fatal(err)
	}
	if comments != 1 {
		t.Fatalf("stored %d anchored comments, want one", comments)
	}
	var markdown string
	if err := database.Pool.QueryRow(context.Background(), `select markdown from artifact_versions where artifact_id = $1 order by number desc limit 1`, issue.PrimaryArtifactID).Scan(&markdown); err != nil {
		t.Fatal(err)
	}
	if strings.Count(markdown, "A browser keystroke.") != 1 {
		t.Fatalf("the stored anchored version holds the browser text %q, want it once", markdown)
	}
	counters, err := service.RoomCounters(issue.PrimaryArtifactID)
	if err != nil || counters.RoomFailures != 0 || counters.RoomCloses != 0 {
		t.Fatalf("room counters=%+v error=%v, want no failure or close", counters, err)
	}
}
