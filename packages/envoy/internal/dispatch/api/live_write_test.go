package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/jackc/pgx/v5"
	"github.com/reearth/ygo/crdt"
	"github.com/reearth/ygo/persistence"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

// These tests hold an API transaction open between its live document write and a forced
// failure, and check that nothing outside the transaction ever sees the write: not the room,
// not a browser, not a version, not the durable document. While the handler is held the test
// reads only the resident room and a database connection of its own, because the handler's
// pool is full of work queued behind the transaction's locks (store.Open sizes it to the CPU
// count, 4 on CI's runner).

// The caller of a write reads its own write the moment it is answered, through the two reads the
// API serves a document by: its text and its blocks, with nothing waited for between the answer
// and the reads. The handler commits the write before it answers, so a caller that sends its next
// read the instant the 200 lands reads the write. Any move of work from before the answer to
// after it must keep that true: under a burst of concurrent writes a write answered 200 reached
// its caller after the caller's own one-minute deadline, and the work after the
// commit is what such a move would take out of the answer's way. That a browser already in the
// room is told is the room publish's own work and is driven by the peer tests of this package.
func TestAWriteIsReadableTheMomentItIsAnswered(t *testing.T) {
	t.Parallel()
	handler := newTestHandler(t)
	issue := createInteractionIssue(t, handler, "TEST", "Read back a write", "before")
	edited := sessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}}, "actor": sessionActor(),
	})
	if edited.Code != http.StatusOK {
		t.Fatalf("the edit answered %d: %s", edited.Code, edited.Body.String())
	}
	// Read back the instant the answer landed, with nothing waited for.
	text := sessionRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/text", nil)
	if text.Code != http.StatusOK || !strings.Contains(text.Body.String(), "after") || strings.Contains(text.Body.String(), "before") {
		t.Fatalf("the text read back %d %s, want the write the answer reported", text.Code, text.Body.String())
	}
	// The blocks carry each block's range rather than its text, so what shows the write there is
	// the one paragraph's end: 5, the length of "after", where "before" would leave 6.
	blocks := sessionRequest(t, handler, http.MethodGet, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/blocks", nil)
	if blocks.Code != http.StatusOK || !strings.Contains(blocks.Body.String(), `"to":5`) {
		t.Fatalf("the blocks read back %d %s, want the one paragraph ending at the 5 bytes of \"after\"", blocks.Code, blocks.Body.String())
	}
}

func TestEditArtifactRollbackNeverReachesTheRoom(t *testing.T) {
	t.Parallel()
	f := newHeldWriteFixture(t, 50*time.Millisecond)
	f.connectPlainSocket(t)
	responses := f.startFailingEdit(t)
	waitForBeforeApply(t, f.failure)
	// A browser's typing reaches the room while the edit's transaction is held - every server
	// write would wait for that transaction - here a character typed and taken back, which leaves
	// the text as it was.
	peer := f.connectPeer(t)
	for _, text := range []string{"before!", "before"} {
		peer.edit(t, func(tree *pmdoc.Node) error {
			tree.Children[0].Children[0].Text = text
			return nil
		})
	}
	waitForDocumentUpdate(t, f.persistence)
	// The room holds both edits before the row reads what is armed, so the second edit's re-arm
	// of the settlement is done: a move made between that re-arm's stop of the first timer and its
	// arm of the next would fire nothing.
	peer.barrier(t)
	// The document's settlement, armed on the fixture's clock, runs as the row moves the clock to
	// it, and queues behind the held edit's transaction for the issue's owner lock.
	joinSettlement := f.startArmedSettlement(t)
	f.waitForLockWaiter(t)
	f.assertArtifactKeyShareLockAvailable(t)
	// A settlement pending when the transactional write starts must not version it either
	// before or after the rollback.
	f.docs.ScheduleSettlement(f.issue.PrimaryArtifactID)
	closeTestGate(f.failure.releaseBeforeApply)
	waitForPostApply(t, f.failure)
	waitForDocumentUpdate(t, f.persistence)
	f.assertLiveText(t, "before\n")
	f.assertVersionCount(t, 1)
	closeTestGate(f.failure.release)
	f.expectFailedResponse(t, responses)
	joinSettlement(t)
	f.assertLiveText(t, "before\n")
	f.assertVersionCount(t, 1)
	f.assertDurableText(t, "before\n")
}

func TestBrowserTypingDuringAHeldEditKeepsOnlyItsOwnText(t *testing.T) {
	t.Parallel()
	f := newHeldWriteFixture(t, 50*time.Millisecond)
	peer := f.connectPeer(t)
	responses := f.startFailingEdit(t)
	closeTestGate(f.failure.releaseBeforeApply)
	waitForPostApply(t, f.failure)
	peer.barrier(t)
	// The browser's append waits on the transaction's room lock and its settlements wait on
	// that append, so they are still coming when the handler gives up.
	const typed = "Typed while the edit was open."
	peer.appendParagraph(t, typed)
	f.waitForLiveText(t, typed)
	f.assertLiveTextLacks(t, "after")
	closeTestGate(f.failure.release)
	f.expectFailedResponse(t, responses)
	f.assertNoVersionHolds(t, "after")
	f.assertDurableText(t, "before\n\n"+typed+"\n")
	peer.assertTextLacks(t, "after")
	// The browser's append gets past the released room lock and its paragraph settles.
	f.waitForVersionHolding(t, typed)
}

func TestBrowserTypingNextToAHeldEditKeepsItsText(t *testing.T) {
	t.Parallel()
	f := newHeldWriteFixture(t, 50*time.Millisecond)
	peer := f.connectPeer(t)
	responses := f.startFailingEdit(t)
	closeTestGate(f.failure.releaseBeforeApply)
	waitForPostApply(t, f.failure)
	peer.barrier(t)
	// The browser types at the end of the text it holds. Had the room broadcast the held edit,
	// the typed text would hang off the edit's items and vanish with them.
	peer.appendToFirstParagraph(t, " more")
	f.waitForLiveText(t, " more")
	closeTestGate(f.failure.release)
	f.expectFailedResponse(t, responses)
	f.assertNoVersionHolds(t, "after")
	f.assertDurableText(t, "before more\n")
}

func TestReconnectingBrowserCannotBringBackAHeldEdit(t *testing.T) {
	t.Parallel()
	f := newHeldWriteFixture(t, 50*time.Millisecond)
	peer := f.connectPeer(t)
	responses := f.startFailingEdit(t)
	closeTestGate(f.failure.releaseBeforeApply)
	waitForPostApply(t, f.failure)
	peer.barrier(t)
	closeTestGate(f.failure.release)
	f.expectFailedResponse(t, responses)
	// The browser reconnects with the document it kept, as the SPA's provider does, and its
	// sync sends the room whatever the room lacks.
	peer.reconnect(t)
	peer.barrier(t)
	f.assertLiveTextLacks(t, "after")
	f.assertNoVersionHolds(t, "after")
	f.assertDurableText(t, "before\n")
	peer.assertTextLacks(t, "after")
}

func TestCommentQueuedBehindAHeldEditAnchorsOnlyCommittedText(t *testing.T) {
	t.Parallel()
	f := newHeldWriteFixture(t, time.Hour)
	f.connectPlainSocket(t)
	responses := f.startFailingEdit(t)
	closeTestGate(f.failure.releaseBeforeApply)
	waitForPostApply(t, f.failure)
	comments := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		comments <- sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue.Key+"/comments", map[string]any{
			"body": "on the edit", "anchor": map[string]any{"artifact": "spec", "quote": "after"}, "actor": sessionActor(),
		})
	}()
	f.waitForLockWaiter(t)
	closeTestGate(f.failure.release)
	f.expectFailedResponse(t, responses)
	comment := awaitResponse(t, comments)
	if comment.Code == http.StatusCreated {
		t.Fatalf("comment anchored on a rolled-back edit: status=%d body=%s", comment.Code, comment.Body.String())
	}
	f.assertNoVersionHolds(t, "after")
	f.assertDurableText(t, "before\n")
}

func TestSuggestionAcceptRollbackNeverReachesTheRoom(t *testing.T) {
	t.Parallel()
	f := newHeldWriteFixture(t, 50*time.Millisecond)
	f.connectPlainSocket(t)
	earlierResponse := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue.Key+"/comments", map[string]any{
		"body": "earlier", "anchor": map[string]any{"artifact": "spec", "quote": "before"}, "actor": sessionActor(),
	})
	if earlierResponse.Code != http.StatusCreated {
		t.Fatalf("create earlier anchored comment: status=%d body=%s", earlierResponse.Code, earlierResponse.Body.String())
	}
	earlier := decodeBody[model.Comment](t, earlierResponse)
	suggestion := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue.Key+"/comments", map[string]any{
		"body":       "replace it",
		"anchor":     map[string]any{"artifact": "spec", "quote": "before"},
		"suggestion": map[string]string{"replace_with": "after"},
		"actor":      sessionActor(),
	})
	if suggestion.Code != http.StatusCreated {
		t.Fatalf("create suggestion: status=%d body=%s", suggestion.Code, suggestion.Body.String())
	}
	comment := decodeBody[model.Comment](t, suggestion)
	drainDocumentUpdates(f.persistence)
	closeTestGate(f.failure.releaseBeforeApply)
	responses := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		responses <- dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/comments/"+comment.ID+"/accept", map[string]any{}, "alice")
	}()
	waitForPostApply(t, f.failure)
	waitForDocumentUpdate(t, f.persistence)
	f.assertLiveText(t, "before\n")
	closeTestGate(f.failure.release)
	if response := awaitResponse(t, responses); response.Code != http.StatusInternalServerError {
		t.Fatalf("accept with forced post-apply failure: status=%d body=%s", response.Code, response.Body.String())
	}
	reloaded := dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/comments/"+earlier.ID, nil, "alice")
	if reloaded.Code != http.StatusOK {
		t.Fatalf("read earlier comment after rollback: status=%d body=%s", reloaded.Code, reloaded.Body.String())
	}
	if comment := decodeBody[struct {
		Comment model.Comment `json:"comment"`
	}](t, reloaded).Comment; comment.Anchor == nil || comment.Anchor.Orphaned {
		t.Fatalf("earlier comment after rollback = %#v, want its original anchor", comment)
	}
	events := dispatchRequest(t, f.handler, http.MethodGet, "/api/v1/issues/"+f.issue.Key+"/events", nil, "alice")
	if events.Code != http.StatusOK || strings.Contains(events.Body.String(), `"type":"comment.anchor_refreshed"`) {
		t.Fatalf("rollback anchor events = status=%d body=%s, want no committed cascade event", events.Code, events.Body.String())
	}
	f.assertLiveText(t, "before\n")
	f.assertNoVersionHolds(t, "after")
	f.assertDurableText(t, "before\n")
}

func TestCommentProjectionFailureNeverReachesTheRoom(t *testing.T) {
	t.Parallel()
	for _, action := range []string{"reply", "resolve"} {
		t.Run(action, func(t *testing.T) {
			f := newHeldWriteFixture(t, time.Hour, func(failure *postApplyFailureDocs) {
				failure.failProjectMark = true
				failure.projectMarkPasses = 1
			})
			peer := f.connectPeer(t)
			rootResponse := sessionRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue.Key+"/comments", map[string]any{
				"body": "root", "anchor": map[string]any{"artifact": "spec", "quote": "before"}, "actor": sessionActor(),
			})
			if rootResponse.Code != http.StatusCreated {
				t.Fatalf("create anchored root: status=%d body=%s", rootResponse.Code, rootResponse.Body.String())
			}
			root := decodeBody[model.Comment](t, rootResponse)
			projected := loadMarkProjection(t, f.database, f.issue.PrimaryArtifactID, root.ID)
			closeTestGate(f.failure.releaseBeforeApply)
			responses := make(chan *httptest.ResponseRecorder, 1)
			go func() {
				if action == "reply" {
					responses <- dispatchRequest(t, f.handler, http.MethodPost, "/api/v1/issues/"+f.issue.Key+"/comments", map[string]any{
						"body": "reply", "reply_to": root.ID,
					}, "alice")
					return
				}
				responses <- sessionRequest(t, f.handler, http.MethodPost, "/api/v1/comments/"+root.ID+"/resolve", map[string]any{"actor": sessionActor()})
			}()
			waitForPostApply(t, f.failure)
			peer.barrier(t)
			peer.assertProjection(t, root.ID, projected)
			closeTestGate(f.failure.release)
			if response := awaitResponse(t, responses); response.Code != http.StatusInternalServerError {
				t.Fatalf("%s projection failure: status=%d body=%s", action, response.Code, response.Body.String())
			}
			peer.barrier(t)
			peer.assertProjection(t, root.ID, projected)
			if durable, _ := findMarkProjection(t, f.database, f.issue.PrimaryArtifactID, root.ID); !reflect.DeepEqual(durable, projected) {
				t.Fatalf("durable projection of %s = %#v, want %#v", root.ID, durable, projected)
			}
			f.assertLiveText(t, "before\n")
		})
	}
}

func TestDocumentUploadRollbackNeverReachesTheRoom(t *testing.T) {
	t.Parallel()
	f := newHeldWriteFixture(t, time.Hour)
	f.connectPlainSocket(t)
	closeTestGate(f.failure.releaseBeforeApply)
	responses := make(chan *httptest.ResponseRecorder, 1)
	base := uploadBaseField(t, f.handler, f.issue.PrimaryArtifactID)
	go func() {
		responses <- multipartRequest(t, f.handler, "/api/v1/issues/"+f.issue.Key+"/artifacts", map[string]string{
			"name": "spec.md", "precondition": base,
		}, "spec.md", "text/markdown", []byte("after"), "alice")
	}()
	waitForPostApply(t, f.failure)
	f.assertLiveText(t, "before\n")
	closeTestGate(f.failure.release)
	if response := awaitResponse(t, responses); response.Code != http.StatusInternalServerError {
		t.Fatalf("upload with forced post-replace failure: status=%d body=%s", response.Code, response.Body.String())
	}
	f.assertLiveText(t, "before\n")
	f.assertDurableText(t, "before\n")
}

// heldWriteFixture is an issue whose document edits fail after their live write, behind gates
// the test opens.
type heldWriteFixture struct {
	// settles is the document service's clock (docs.Deps.Clock), which moves only as
	// waitOutSettlement, startArmedSettlement and waitForVersionHolding move it: a settlement the
	// room arms runs once one of them moves the clock to it.
	settles     *clocktest.Fake
	handler     http.Handler
	docs        *docs.Service
	failure     *postApplyFailureDocs
	persistence *recordingVersionedStore
	database    *store.Store
	probe       *pgx.Conn
	wsURL       string
	sockets     *servedSockets
	headers     http.Header
	issue       struct {
		Key               string `json:"key"`
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
}

func newHeldWriteFixture(t *testing.T, settle time.Duration, configure ...func(*postApplyFailureDocs)) *heldWriteFixture {
	t.Helper()
	f := &heldWriteFixture{settles: clocktest.New(time.Now()), headers: http.Header{"X-Dispatch-User": []string{"alice"}}}
	f.handler, f.database = newInteractionHandler(t, func(database *store.Store) docs.API {
		f.persistence = &recordingVersionedStore{
			PgVersioned: docs.NewPgVersioned(database),
			updates:     make(chan struct{}, 8),
		}
		f.docs = docs.New(docs.Deps{
			Store:       database,
			Persistence: f.persistence,
			Identity:    headerIdentity(database),
			Settle:      settle,
			Clock:       f.settles,
		})
		// The shutdown's drain budget runs on f.settles too, which nothing moves past it, so the
		// shared wait's context ends a shutdown that waits. The call runs through the shared wait
		// as well (docstest.Shutdown): Shutdown's last steps wait on no context.
		testcleanup.Add(t, func() {
			if err := docstest.Shutdown(t, testwait.Context(t), f.docs); err != nil {
				t.Errorf("shutdown document service: %v", err)
			}
		})
		f.failure = &postApplyFailureDocs{
			API:                f.docs,
			beforeApply:        make(chan struct{}),
			releaseBeforeApply: make(chan struct{}),
			applied:            make(chan struct{}),
			release:            make(chan struct{}),
		}
		for _, change := range configure {
			change(f.failure)
		}
		// Runs before the service shuts down: a failed assertion must not leave a request
		// holding its transaction at a gate.
		testcleanup.Add(t, func() {
			closeTestGate(f.failure.releaseBeforeApply)
			closeTestGate(f.failure.release)
		})
		return f.failure
	})
	f.issue = createInteractionIssue(t, f.handler, "TEST", "Held edit", "before")
	f.sockets = &servedSockets{finished: make(map[string]chan struct{})}
	documentServer := httptest.NewServer(f.sockets.serve(f.docs.ServeHTTP))
	testcleanup.Add(t, documentServer.Close)
	f.wsURL = "ws" + strings.TrimPrefix(documentServer.URL, "http") + "/ws/doc/" + f.issue.PrimaryArtifactID
	probe, err := pgx.ConnectConfig(context.Background(), f.database.Pool.Config().ConnConfig.Copy())
	if err != nil {
		t.Fatalf("connect database probe: %v", err)
	}
	testcleanup.Add(t, func() { _ = probe.Close(context.Background()) })
	f.probe = probe
	return f
}

// connectPlainSocket keeps the room resident, so the test reads it without the database. Its dial
// ends on the server's answer to the upgrade, bounded only by the test binary's deadline
// (dialLive).
func (f *heldWriteFixture) connectPlainSocket(t *testing.T) {
	t.Helper()
	connection, response, err := dialLive(t, gws.DefaultDialer, f.wsURL, f.headers)
	if err != nil {
		t.Fatalf("connect live document: response=%#v err=%v", response, err)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })
	drainDocumentUpdates(f.persistence)
}

func (f *heldWriteFixture) connectPeer(t *testing.T) *syncedPeer {
	t.Helper()
	peer := &syncedPeer{wsURL: f.wsURL, sockets: f.sockets, headers: f.headers, artifactID: f.issue.PrimaryArtifactID, doc: crdt.New()}
	peer.connect(t)
	testcleanup.Add(t, peer.close)
	drainDocumentUpdates(f.persistence)
	return peer
}

// startFailingEdit posts an edit replacing "before" with "after" that fails after its live
// write. Cleanup opens every gate and waits for the request, so a failed assertion cannot leave
// its transaction open; that wait's one bound is the test binary's deadline (testwait.Receive).
func (f *heldWriteFixture) startFailingEdit(t *testing.T) <-chan *httptest.ResponseRecorder {
	t.Helper()
	responses := make(chan *httptest.ResponseRecorder, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		responses <- sessionRequest(t, f.handler, http.MethodPost, "/api/v1/artifacts/"+f.issue.PrimaryArtifactID+"/edits", map[string]any{
			"ops": []map[string]string{{"op": "replace", "find": "before", "with": "after"}}, "actor": sessionActor(),
		})
	}()
	testcleanup.Add(t, func() {
		closeTestGate(f.failure.releaseBeforeApply)
		closeTestGate(f.failure.release)
		testwait.Receive(t, "the transactional edit's exit once the test gates were released", done)
	})
	return responses
}

func (f *heldWriteFixture) expectFailedResponse(t *testing.T, responses <-chan *httptest.ResponseRecorder) {
	t.Helper()
	response := awaitResponse(t, responses)
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("edit with forced post-apply failure: status=%d body=%s", response.Code, response.Body.String())
	}
}

func (f *heldWriteFixture) liveText(t *testing.T) string {
	t.Helper()
	text, err := f.docs.Text(context.Background(), f.issue.PrimaryArtifactID)
	if err != nil {
		t.Fatalf("read live document: %v", err)
	}
	return text
}

func (f *heldWriteFixture) assertLiveText(t *testing.T, want string) {
	t.Helper()
	if got := f.liveText(t); got != want {
		t.Fatalf("live document = %q, want %q", got, want)
	}
}

func (f *heldWriteFixture) assertLiveTextLacks(t *testing.T, text string) {
	t.Helper()
	if got := f.liveText(t); strings.Contains(got, text) {
		t.Fatalf("live document = %q, holds %q", got, text)
	}
}

func (f *heldWriteFixture) waitForLiveText(t *testing.T, want string) {
	t.Helper()
	waitForLiveText(t, f.docs, f.issue.PrimaryArtifactID, want)
}

// waitForLiveText waits until the live document's text holds want. Its one bound is the test
// binary's deadline (testwait.Until), whose failure prints the text last read.
func waitForLiveText(t *testing.T, documentService *docs.Service, artifactID, want string) {
	t.Helper()
	testwait.Until(t, "the live document to show "+strconv.Quote(want)+" (the text last read)", func() (string, bool) {
		text, err := documentService.Text(context.Background(), artifactID)
		if err != nil {
			t.Fatalf("read live document: %v", err)
		}
		return text, strings.Contains(text, want)
	})
}

// heldWriteSettleReach is how far ahead of a held-write fixture's fake clock (docs.Deps.Clock) a
// deadline may stand for awaitHeldSettlements to move the clock to it, as time passing would. The
// service arms a room's settlement 50 ms ahead in settling fixtures, and a settlement that stops
// short or writes the document arms the next one as far again. Its other timers stand further
// ahead: a room query's wait for other processes' answers is 500 ms (roomQueryWait), which the
// reach leaves out, and a mark's wait and the compaction queue's checks are a second at the least.
// A fixture whose settle delay is past the reach (an hour) settles nothing here.
const heldWriteSettleReach = 500 * time.Millisecond

// heldSettleReading is what one reading of awaitHeldSettlements saw: what its read answered, and
// how far ahead of the clock every deadline armed on it stood.
type heldSettleReading[T any] struct {
	Read  T
	Ahead []time.Duration
}

// awaitHeldSettlements waits until holds, what read answers beside its value, is true and no
// deadline stands armed within heldWriteSettleReach on settles, the fake clock of the held-write
// document service, and answers the value read last answered. Time passes for that service only as
// this moves its clock: at each reading, when a deadline stands armed within reach, the clock is
// moved to the first such deadline, which runs the settlement armed for then. A move returns once
// the function of each timer it fired has (clocktest), so the reading after it sees what the
// settlement did. A settlement that never brings holds about, or one that arms the next within
// reach for ever, fails the test at the shared wait's end with the last reading and the deadlines
// armed on the clock.
func awaitHeldSettlements[T any](t *testing.T, what string, read func() (T, bool), settles *clocktest.Fake) T {
	t.Helper()
	last := testwait.Until(t, what+", with no settlement left within reach on the document service's clock",
		func() (heldSettleReading[T], bool) {
			value, holds := read()
			reading := heldSettleReading[T]{Read: value}
			_, moved := settles.SetWhen(func(now time.Time, armed []time.Time) (time.Time, bool) {
				for _, at := range armed {
					reading.Ahead = append(reading.Ahead, at.Sub(now))
				}
				if len(armed) == 0 || armed[0].Sub(now) >= heldWriteSettleReach {
					return time.Time{}, false
				}
				return armed[0], true
			})
			return reading, !moved && holds
		})
	return last.Read
}

// waitOutSettlement runs every settlement the room has armed within reach of the fixture's clock
// (awaitHeldSettlements): a settlement armed by now has run when it returns, and one armed a
// settle interval of an hour ahead, in a fixture that does not settle within its test, has not. It
// answers the document's versions as its last reading read them, once no settlement was left.
func (f *heldWriteFixture) waitOutSettlement(t *testing.T) []string {
	t.Helper()
	return awaitHeldSettlements(t, "every settlement armed on the held edit's document to have run",
		func() ([]string, bool) { return f.versions(t), true }, f.settles)
}

// startArmedSettlement moves the fixture's clock off the test goroutine (clocktest.Fake.StartMove)
// to the first deadline armed on it, which runs the settlement armed for then, and answers the
// move's join, which waits for the move to return, which is once that settlement has (clocktest),
// and fails the test naming the move and the settlement it waits for when that settlement never
// returns. It is for a settlement that waits on what the test holds - the issue's owner lock, under
// a held edit's transaction - for which a move on the test's own goroutine would wait for ever. The
// deadline must stand within a settlement's reach (heldWriteSettleReach).
func (f *heldWriteFixture) startArmedSettlement(t *testing.T) (join func(testing.TB)) {
	t.Helper()
	armed := f.settles.AwaitArmed(t, "the settlement the room armed", 1)
	if ahead := armed[0].Sub(f.settles.Now()); ahead >= heldWriteSettleReach {
		t.Fatalf("the first deadline armed on the document service's clock stands %s ahead, past a settlement's reach of %s (every deadline armed: %v)",
			ahead, heldWriteSettleReach, armed)
	}
	return f.settles.StartMove("the move that ran the settlement armed at "+armed[0].Format(time.RFC3339Nano)+", queued behind the held edit's transaction", armed[0])
}

// versions lists the document's versions as "number: markdown".
func (f *heldWriteFixture) versions(t *testing.T) []string {
	t.Helper()
	rows, err := f.probe.Query(context.Background(), `
		select number, coalesce(markdown, '') from artifact_versions where artifact_id = $1 order by number
	`, f.issue.PrimaryArtifactID)
	if err != nil {
		t.Fatalf("read document versions: %v", err)
	}
	defer rows.Close()
	var versions []string
	for rows.Next() {
		var number int
		var markdown string
		if err := rows.Scan(&number, &markdown); err != nil {
			t.Fatalf("scan document version: %v", err)
		}
		versions = append(versions, strconv.Itoa(number)+": "+strconv.Quote(markdown))
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read document versions: %v", err)
	}
	return versions
}

// waitForVersionHolding waits until a version of the document holds text, moving the fixture's
// clock through the settlements armed on it (awaitHeldSettlements): none runs but as the clock moves.
func (f *heldWriteFixture) waitForVersionHolding(t *testing.T, text string) {
	t.Helper()
	awaitHeldSettlements(t, fmt.Sprintf("a version holding %q", text), func() ([]string, bool) {
		versions := f.versions(t)
		return versions, slices.ContainsFunc(versions, func(version string) bool { return strings.Contains(version, text) })
	}, f.settles)
}

// assertVersionCount waits out settlement, then counts the document's versions.
func (f *heldWriteFixture) assertVersionCount(t *testing.T, want int) {
	t.Helper()
	if versions := f.waitOutSettlement(t); len(versions) != want {
		t.Fatalf("document versions = %q, want %d", versions, want)
	}
}

// assertNoVersionHolds waits out settlement, then checks that no version of the document holds
// text.
func (f *heldWriteFixture) assertNoVersionHolds(t *testing.T, text string) {
	t.Helper()
	for _, version := range f.waitOutSettlement(t) {
		if strings.Contains(version, text) {
			t.Fatalf("version %s holds the rolled-back %q", version, text)
		}
	}
}

// assertDurableText waits until the document the store would load, rendered update by update, is
// want. Its one bound is the test binary's deadline (testwait.Until), whose failure prints
// the durable text last read.
func (f *heldWriteFixture) assertDurableText(t *testing.T, want string) {
	t.Helper()
	testwait.Until(t, "the durable document to be "+strconv.Quote(want)+" (the durable text last read)", func() (string, bool) {
		got := f.durableText(t)
		return got, got == want
	})
}

func (f *heldWriteFixture) durableText(t *testing.T) string {
	t.Helper()
	rows, err := f.probe.Query(context.Background(), `
		select update from doc_updates where artifact_id = $1 order by version
	`, f.issue.PrimaryArtifactID)
	if err != nil {
		t.Fatalf("read durable document updates: %v", err)
	}
	defer rows.Close()
	document := crdt.New()
	for rows.Next() {
		var update []byte
		if err := rows.Scan(&update); err != nil {
			t.Fatalf("scan durable document update: %v", err)
		}
		if err := crdt.ApplyUpdateV1(document, update, nil); err != nil {
			t.Fatalf("apply durable document update: %v", err)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read durable document updates: %v", err)
	}
	return renderDocument(t, document)
}

// waitForLockWaiter returns once a session of this database waits on a lock: a request queued
// behind the held transaction. Its one bound is the test binary's deadline (testwait.Until).
func (f *heldWriteFixture) waitForLockWaiter(t *testing.T) {
	t.Helper()
	testwait.Until(t, "a request queued behind the held transaction (the sessions of this database last read waiting on a lock)", func() (int, bool) {
		var waiting int
		if err := f.probe.QueryRow(context.Background(), `
			select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+`
		`).Scan(&waiting); err != nil {
			t.Fatalf("inspect database locks: %v", err)
		}
		return waiting, waiting > 0
	})
}

func (f *heldWriteFixture) assertArtifactKeyShareLockAvailable(t *testing.T) {
	t.Helper()
	tx, err := f.probe.Begin(context.Background())
	if err != nil {
		t.Fatalf("begin artifact lock probe: %v", err)
	}
	defer tx.Rollback(context.Background())
	var lockedID string
	if err := tx.QueryRow(context.Background(), `
		select id::text from artifacts where id = $1 for key share nowait
	`, f.issue.PrimaryArtifactID).Scan(&lockedID); err != nil {
		t.Fatalf("settlement holds an artifact row lock while waiting for the issue's owner lock: %v", err)
	}
}

func renderDocument(t *testing.T, document *crdt.Doc) string {
	t.Helper()
	tree, err := pmdoc.Read(document.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read document tree: %v", err)
	}
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render document tree: %v", err)
	}
	return markdown
}

// recordingVersionedStore signals every update it appends, classified or not.
type recordingVersionedStore struct {
	*docs.PgVersioned
	updates chan struct{}
}

func (s *recordingVersionedStore) AppendUpdatesWithCredit(ctx context.Context, room string, updates []docs.BrowserUpdate) (persistence.Version, error) {
	version, err := s.PgVersioned.AppendUpdatesWithCredit(ctx, room, updates)
	if err == nil {
		s.signal()
	}
	return version, err
}

func (s *recordingVersionedStore) AppendRoomFlush(ctx context.Context, room string, flush *docs.RoomFlush, through uint64, credit *docs.UpdateCredit) (persistence.Version, error) {
	version, err := s.PgVersioned.AppendRoomFlush(ctx, room, flush, through, credit)
	if err == nil {
		s.signal()
	}
	return version, err
}

func (s *recordingVersionedStore) AppendUpdate(ctx context.Context, room string, update []byte) (persistence.Version, error) {
	version, err := s.PgVersioned.AppendUpdate(ctx, room, update)
	if err == nil {
		s.signal()
	}
	return version, err
}

func (s *recordingVersionedStore) AppendUpdateTx(ctx context.Context, tx pgx.Tx, room string, update []byte, contentChanged bool) (persistence.Version, error) {
	version, err := s.PgVersioned.AppendUpdateTx(ctx, tx, room, update, contentChanged)
	if err == nil {
		s.signal()
	}
	return version, err
}

// signal records that an update reached persistence without ever blocking the writer.
func (s *recordingVersionedStore) signal() {
	select {
	case s.updates <- struct{}{}:
	default:
	}
}

func drainDocumentUpdates(store *recordingVersionedStore) {
	for {
		select {
		case <-store.updates:
		default:
			return
		}
	}
}

// waitForDocumentUpdate waits for the next update to reach persistence. Its one bound is the test
// binary's deadline (testwait.Receive).
func waitForDocumentUpdate(t *testing.T, store *recordingVersionedStore) {
	t.Helper()
	testwait.Receive(t, "a document mutation to reach persistence", store.updates)
}

// postApplyFailureDocs fails a document write after the real write returned, holding it first
// at beforeApply (when set) and then at release.
type postApplyFailureDocs struct {
	docs.API
	beforeApply        chan struct{}
	releaseBeforeApply chan struct{}
	applied            chan struct{}
	release            chan struct{}
	failProjectMark    bool
	projectMarkPasses  int
}

func (d *postApplyFailureDocs) ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (docs.EditOutcome, error) {
	d.waitBeforeApply()
	applied, err := d.API.ApplyOps(ctx, artifactID, ops, actor, precondition)
	if err != nil {
		return docs.EditOutcome{}, err
	}
	close(d.applied)
	<-d.release
	return applied, errors.New("forced post-apply failure")
}

func (d *postApplyFailureDocs) AcceptSuggestion(ctx context.Context, artifactID, markID, replacement string, actor model.Actor) error {
	d.waitBeforeApply()
	if err := d.API.AcceptSuggestion(ctx, artifactID, markID, replacement, actor); err != nil {
		return err
	}
	close(d.applied)
	<-d.release
	return errors.New("forced post-apply failure")
}

func (d *postApplyFailureDocs) ProjectMark(ctx context.Context, artifactID, markID string, record docs.MarkRecord, actor model.Actor) error {
	if !d.failProjectMark {
		return d.API.ProjectMark(ctx, artifactID, markID, record, actor)
	}
	if d.projectMarkPasses > 0 {
		d.projectMarkPasses--
		return d.API.ProjectMark(ctx, artifactID, markID, record, actor)
	}
	d.waitBeforeApply()
	if err := d.API.ProjectMark(ctx, artifactID, markID, record, actor); err != nil {
		return err
	}
	close(d.applied)
	<-d.release
	return errors.New("forced post-projection failure")
}

func (d *postApplyFailureDocs) ReplaceText(ctx context.Context, artifactID, markdown string, actor model.Actor, precondition *model.EditPrecondition) (docs.Stored, error) {
	d.waitBeforeApply()
	_, err := d.API.ReplaceText(ctx, artifactID, markdown, actor, precondition)
	if err != nil {
		return docs.Stored{}, err
	}
	close(d.applied)
	<-d.release
	return docs.Stored{}, errors.New("forced post-apply failure")
}

func (d *postApplyFailureDocs) waitBeforeApply() {
	if d.beforeApply == nil {
		return
	}
	close(d.beforeApply)
	<-d.releaseBeforeApply
}

func closeTestGate(gate chan struct{}) {
	if gate == nil {
		return
	}
	select {
	case <-gate:
		return
	default:
		close(gate)
	}
}

// waitForBeforeApply waits for a document mutation to reach the pre-apply gate. Its one bound is
// the test binary's deadline (testwait.Receive).
func waitForBeforeApply(t *testing.T, docs *postApplyFailureDocs) {
	t.Helper()
	testwait.Receive(t, "a document mutation to reach the pre-apply gate", docs.beforeApply)
}

// waitForPostApply waits for a document mutation's real write to return, before its forced
// failure. Its one bound is the test binary's deadline (testwait.Receive).
func waitForPostApply(t *testing.T, docs *postApplyFailureDocs) {
	t.Helper()
	testwait.Receive(t, "a document mutation's write to complete", docs.applied)
}
