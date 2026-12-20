package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// A PATCH that closes an issue and moves it between two neighbours of one rank, while a live
// process of an earlier release serves, answers 409 RANK_CONTENDED and changes nothing, also where
// the issue's document owes a settlement: the close's settlement commits in a transaction of its
// own, so the move's refusal is decided before it. alice's browser rewords the spec's first
// paragraph and the room stores the update; the refused PATCH leaves that update unsaved, the
// settlement still owed and the issue open.
func TestAnEqualMoveRefusedBesideAnEarlierReleaseSettlesNothingOfAClose(t *testing.T) {
	t.Parallel()
	handler, database, deps := newTestServer(t, testServerOptions{settle: time.Hour, browserPeers: true})
	documentService := deps.Docs.(*docs.Service)
	r := &crossRankRig{t: t, h: handler, db: database, projects: map[string]bool{}}
	a, b := r.issue("AA", "M", 1), r.issue("BB", "M", 2)
	issue := createInteractionIssue(t, handler, "RCL", "A close refused with its move", runCloseSpec)
	seedExec(t, database, "the closed issue outside the run", `update issues set rank = 'z' where key = $1`, issue.Key)
	spec := readDecisionDocument(t, database, issue.Key, "spec")
	settleIssue(t, documentService, issue.Key)
	awaitSettled(t, database, spec.id)

	const reworded = "Context, reworded in the browser"
	peer := connectBrowserPeer(t, documentService, spec.id)
	testcleanup.Add(t, peer.close)
	stored := storedUpdateCount(t, database, spec.id)
	peer.edit(t, replaceFirstParagraph("Context", reworded))
	peer.barrier(t)
	awaitStoredUpdates(t, database, spec.id, stored+1)
	awaitOwedSettlement(t, database, spec.id)

	if _, err := database.Pool.Exec(context.Background(), `insert into server_processes
		(instance, commit, dashboard_build, signing_keys, owner_lock_protocol, heartbeat_at)
		values (gen_random_uuid(), 'earlier-build', '', '{}', $1, now() + interval '1 hour')`, store.OwnerLockProtocol); err != nil {
		t.Fatal(err)
	}
	refused := dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key,
		map[string]any{"status": "done", "rank": map[string]string{"after": a, "before": b}}, "alice")
	if code, _ := refusalOf(t, refused); refused.Code != http.StatusConflict || code != "RANK_CONTENDED" {
		t.Fatalf("close with an equal move beside an earlier release: %d %s, want 409 RANK_CONTENDED", refused.Code, refused.Body)
	}
	if _, version := documentTexts(t, handler, spec.id); strings.Contains(version, reworded) {
		t.Fatalf("the refused close saved the browser's update:\n%s", version)
	}
	awaitOwedSettlement(t, database, spec.id)
	read := dispatchRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, "alice")
	if status := decodeBody[model.Issue](t, read).Status; status == "done" {
		t.Fatalf("the refused close left %s done", issue.Key)
	}
}
