//go:build testhooks

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An ask block written within the settle delay, whose settlement is in flight - holding the
// issue's owner lock - when the issue is closed: the close waits for that lock, so the settlement
// indexes the block as an ask credited to its writer, and the close then withdraws that ask,
// naming the closer. The close's own settlement, behind it, finds the document settled. The
// withdrawal is held on the ask's node and its row, and a version keeps the state of an ask that
// is not open for the release before's readers, so the withdrawal settles into one version: the
// edit's own version holds none of the block's state, the next differs from it only in the
// block's opener showing it resolved, and the text an agent reads shows the block resolved.
func TestClosingAnIssueWaitsForTheSettlementOfItsDocumentInFlight(t *testing.T) {
	t.Parallel()
	var documents *docs.Service
	// hold names the document whose next settlement is held once it holds its owner lock (its
	// issue's), until release.
	var hold atomic.Pointer[string]
	held := make(chan struct{})
	release := make(chan struct{})
	var releaseOnce sync.Once
	releaseSettlement := func() { releaseOnce.Do(func() { close(release) }) }
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		documents = docs.New(docs.Deps{Store: database, Settle: 20 * time.Millisecond})
		documents.AfterSettleLockForTest(func(room string) {
			if target := hold.Load(); target != nil && *target == room && hold.CompareAndSwap(target, nil) {
				close(held)
				<-release
			}
		})
		testcleanup.Add(t, func() { _ = documents.Shutdown(context.Background()) })
		// Registered after the shutdown, so it runs before it: a test that fails while the
		// settlement is held still lets it finish.
		testcleanup.Add(t, releaseSettlement)
		return documents
	})
	issue := createInteractionIssue(t, handler, "TEST", "A decision settling as it closes", "Context\n")
	spec := issue.PrimaryArtifactID
	awaitSettled(t, database, spec)
	versions := len(versionHashes(t, database, spec))

	hold.Store(&spec)
	edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/edits", map[string]any{
		"actor": sessionActor(),
		"ops": []map[string]string{{
			"op": "insert", "after": "end",
			"markdown": ":::ask{#late-decision urgency=\"high\" multiple=\"false\"}\nShip late?\n:::\n",
		}},
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("write the ask block: status=%d body=%s", edited.Code, edited.Body.String())
	}
	testwait.Receive(t, "the ask block's settlement to start", held)
	if id := findBlockAsk(t, handler, issue.Key, spec, "late-decision"); id != "" {
		t.Fatalf("the ask block is ask %s while its settlement is held", id)
	}

	var closed *httptest.ResponseRecorder
	closing := make(chan struct{})
	go func() {
		defer close(closing)
		closed = dispatchRequest(t, handler, http.MethodPatch, "/api/v1/issues/"+issue.Key, map[string]string{"status": "done"}, "alice")
	}()
	// The close waits for the issue's owner lock, which the held settlement holds. lockWaiters
	// counts any backend of this database that waits on a lock, not the close's alone, and that is
	// enough here: in 15 runs that logged the waiter, the one waiter ran owner_lock('exclusive', …),
	// and with the close never sent no backend waited in 20 of 20 runs. A close that does not wait
	// fails the test anyway, at the select below or at the end-state checks after it.
	awaitLockWaiters(t, database, 1)
	select {
	case <-closing:
		t.Fatalf("the close answered %d while the settlement held the issue's owner lock: body=%s", closed.Code, closed.Body.String())
	default:
	}
	releaseSettlement()
	testwait.Receive(t, "the close's answer once the settlement was released", closing)
	if closed.Code != http.StatusOK {
		t.Fatalf("close: status=%d body=%s", closed.Code, closed.Body.String())
	}

	asks := documentBlockAsks(t, handler, issue.Key, spec)
	if len(asks) != 1 || asks[0].BlockID == nil || *asks[0].BlockID != "late-decision" {
		t.Fatalf("the document's block asks = %#v, want the ask block's one", asks)
	}
	ask := asks[0]
	if ask.Author.Kind != "session" || ask.Author.ID != sessionActor()["id"] {
		t.Fatalf("the decision's author = %#v, want the session that wrote it", ask.Author)
	}
	requireWithdrawn(t, handler, issue.Key, ask.ID, model.Actor{Kind: "user", ID: "alice", Proven: true})
	if count := askEventCount(t, database, ask.ID, "ask.resolved"); count != 1 {
		t.Fatalf("ask %s has %d ask.resolved events, want 1", ask.ID, count)
	}
	const resolved = `#late-decision state="resolved"`
	requireLiveText(t, handler, spec, resolved)
	awaitSettled(t, database, spec)
	written := versionMarkdowns(t, database, spec)[versions:]
	if len(written) != 2 || !strings.Contains(written[0], "#late-decision") || strings.Contains(written[0], `state="`) {
		t.Fatalf("the document's versions since the ask block was written are %q, want the edit's own, holding no state of the open ask, and one more", written)
	}
	if want := strings.Replace(written[0], `multiple="false"}`, `multiple="false" state="resolved"}`, 1); written[1] != want {
		t.Fatalf("the version the withdrawal settled into = %q, want the edit's own with the block's opener showing it resolved: %q", written[1], want)
	}
	requireNoAnswerAttributes(t, "the edit's version", written[0])
}

// versionMarkdowns is the markdown of every stored version of document, oldest first.
func versionMarkdowns(t *testing.T, database *store.Store, document string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select coalesce(markdown, '') from artifact_versions where artifact_id = $1 order by number
	`, document)
	if err != nil {
		t.Fatalf("read the versions of %s: %v", document, err)
	}
	markdowns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the versions of %s: %v", document, err)
	}
	return markdowns
}

// A client that hangs up on its close while the close's own settlement of a document runs does not
// cut that settlement short: it runs on without the client's cancellation, so the ask block
// written a moment before is indexed as an ask credited to its writer, and the document owes no
// settlement afterwards, whatever becomes of the close.
func TestAClientHangingUpOnItsCloseStillLetsTheDocumentsSettle(t *testing.T) {
	t.Parallel()
	// cancelOn names the document whose next settlement cancels the close's request once it holds
	// the issue's row.
	var cancelOn atomic.Pointer[string]
	var cancelClose atomic.Pointer[context.CancelFunc]
	handler, database := newInteractionHandler(t, func(database *store.Store) docs.API {
		// An hour, so the only settlement is the close's own.
		documents := docs.New(docs.Deps{Store: database, Settle: time.Hour})
		documents.AfterSettleLockForTest(func(room string) {
			if target := cancelOn.Load(); target != nil && *target == room && cancelOn.CompareAndSwap(target, nil) {
				(*cancelClose.Load())()
			}
		})
		testcleanup.Add(t, func() { _ = documents.Shutdown(context.Background()) })
		return documents
	})
	issue := createInteractionIssue(t, handler, "TEST", "A close its client hangs up on", "Context\n")
	spec := issue.PrimaryArtifactID
	edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+spec+"/edits", map[string]any{
		"actor": sessionActor(),
		"ops": []map[string]string{{
			"op": "insert", "after": "end",
			"markdown": ":::ask{#late-decision urgency=\"high\" multiple=\"false\"}\nShip late?\n:::\n",
		}},
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("write the ask block: status=%d body=%s", edited.Code, edited.Body.String())
	}
	if id := findBlockAsk(t, handler, issue.Key, spec, "late-decision"); id != "" {
		t.Fatalf("the ask block is ask %s before any settlement", id)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cancelClose.Store(&cancel)
	cancelOn.Store(&spec)
	request := httptest.NewRequest(http.MethodPatch, "/api/v1/issues/"+issue.Key, strings.NewReader(`{"status":"done"}`)).WithContext(ctx)
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Dispatch-User", "alice")
	handler.ServeHTTP(httptest.NewRecorder(), request)
	if cancelOn.Load() != nil {
		t.Fatal("the close ran no settlement of the document")
	}

	id := findBlockAsk(t, handler, issue.Key, spec, "late-decision")
	if id == "" {
		t.Fatal("the settlement the client hung up on never indexed the ask block")
	}
	if ask := readBlockAsk(t, handler, id); ask.Author.Kind != "session" || ask.Author.ID != sessionActor()["id"] {
		t.Fatalf("the decision's author = %#v, want the session that wrote it", ask.Author)
	}
	awaitSettled(t, database, spec)
}
