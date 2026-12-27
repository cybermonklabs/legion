package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const releasedWriteProse = "# Read point\n\n" +
	"Alpha paragraph holds enough words to edit without touching its neighbours.\n\n" +
	"Bravo paragraph holds enough words to edit without touching its neighbours.\n\n" +
	"Charlie paragraph holds enough words to edit without touching its neighbours.\n\n" +
	"Delta paragraph holds enough words to edit without touching its neighbours.\n"

const releasedWriteBoundary = "controlled two-call service-to-API proof; not an unmodified production two-text route"

func TestAReleasedWriteAnswersServiceUnavailable(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, cause, peerParagraph, peerText string
		second                               model.EditOp
	}{
		{
			name:          "block-second-target",
			cause:         "a commit of the target block",
			peerParagraph: "Bravo paragraph holds",
			peerText:      " The browser changed Bravo's tail.",
			second:        model.EditOp{Op: "replace", Find: "Bravo paragraph holds", With: "Bravo paragraph now holds"},
		},
		{
			name:          "block-earlier-target",
			cause:         "a commit of the target block",
			peerParagraph: "Alpha paragraph holds",
			peerText:      " The browser changed Alpha's tail.",
			second:        model.EditOp{Op: "replace", Find: "Bravo paragraph holds", With: "Bravo paragraph now holds"},
		},
		{
			name:     "fragment",
			cause:    "a structural commit",
			peerText: "Echo paragraph the browser typed between the operations.",
			second:   model.EditOp{Op: "insert", After: "end", Markdown: "Foxtrot paragraph the agent inserted.\n"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			fixture := newReleasedWriteFixture(t)
			artifactID := fixture.artifactID
			peer := connectBrowserPeer(t, fixture.service, artifactID)
			testcleanup.Add(t, peer.close)
			fixture.idle(t)
			before := fixture.state(t)
			versions := storedVersionCount(t, fixture.database, artifactID)
			if text := liveDocumentText(t, fixture.service, artifactID); text != releasedWriteProse {
				t.Fatalf("fixture renders %q, want %q", text, releasedWriteProse)
			}

			wantPeer := releasedWriteProse
			if row.peerParagraph == "" {
				wantPeer += "\n" + row.peerText + "\n"
			} else {
				paragraph := row.peerParagraph + " enough words to edit without touching its neighbours."
				wantPeer = strings.Replace(wantPeer, paragraph, paragraph+row.peerText, 1)
			}
			var peerOnly releasedWriteState
			fixture.decorator.first = []model.EditOp{{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"}}
			fixture.decorator.between = func(ctx context.Context) {
				if during := fixture.state(t); !bytes.Equal(during.Live, before.Live) {
					t.Fatal("the first uncommitted operation changed the live room")
				}
				joined, err := fixture.service.Text(ctx, artifactID)
				wantJoined := strings.Replace(releasedWriteProse, "Alpha paragraph holds", "Alpha paragraph now holds", 1)
				if err != nil || joined != wantJoined {
					t.Fatalf("the handler's joined context reads %q, %v; want the first operation's state %q", joined, err, wantJoined)
				}
				if row.peerParagraph == "" {
					peer.appendParagraph(t, row.peerText)
				} else {
					releasedWritePeerTail(t, peer, row.peerParagraph, row.peerText)
				}
				waitForLiveText(t, fixture.service, artifactID, row.peerText)
				peerOnly = fixture.state(t)
				if peerOnly.LiveText != wantPeer || !maps.Equal(peerOnly.LiveVector, peer.doc.StateVector()) {
					t.Fatalf("room after browser commit renders %q (vector_match=%t), want only the browser's edit %q",
						peerOnly.LiveText, maps.Equal(peerOnly.LiveVector, peer.doc.StateVector()), wantPeer)
				}
				if text := liveDocumentText(t, fixture.service, artifactID); text != wantPeer {
					t.Fatalf("live text after browser commit renders %q, want only the browser's edit %q", text, wantPeer)
				}
			}

			body := map[string]any{"ops": []model.EditOp{row.second}, "actor": sessionActor()}
			response := sessionRequest(t, fixture.handler, http.MethodPost,
				"/api/v1/artifacts/"+artifactID+"/edits", body)
			fixture.idle(t)
			after := fixture.state(t)
			afterVersions := storedVersionCount(t, fixture.database, artifactID)
			secondErr := fixture.decorator.lastError
			guardCount := fixture.guardCount(row.cause)
			releaseCounts, hasReleaseCounts := fixture.releaseCounts(t)
			observer, hasObserver := any(fixture.service).(forkReleaseObserver)
			forkReleased := hasObserver && observer.ForkReleasedForTest(secondErr)
			t.Logf("%s: row=%s actual status=%d body=%s second_error=%v service_unavailable=%t fork_released=%t guard_cause=%q guard_count=%d release_counts=%v boundary_calls=%d underlying_calls=%d first_changed=%t versions=%d->%d live=%q stored=%q peer_only_live=%t peer_only_live_vector=%t peer_only_stored_vector=%t",
				releasedWriteBoundary, row.name, response.Code, response.Body.String(), secondErr,
				errors.Is(secondErr, docs.ErrServiceUnavailable), forkReleased,
				row.cause, guardCount, releaseCounts, fixture.decorator.calls, fixture.decorator.underlying,
				fixture.decorator.firstChanged, versions, afterVersions, after.LiveText, after.StoredText,
				bytes.Equal(after.Live, peerOnly.Live), maps.Equal(after.LiveVector, peerOnly.LiveVector),
				maps.Equal(after.StoredVector, peerOnly.LiveVector))
			if secondErr == nil {
				t.Fatalf("EDITCOST-EXPECTED the real conflict HTTP release TestAReleasedWriteAnswersServiceUnavailable/%s: the real second operation succeeded; actual status=%d body=%s versions=%d->%d live=%q stored=%q; want errForkReleased and HTTP 503; %s",
					row.name, response.Code, response.Body.String(), versions, afterVersions, after.LiveText, after.StoredText, releasedWriteBoundary)
			}
			if !hasObserver || !forkReleased || !errors.Is(secondErr, docs.ErrServiceUnavailable) {
				t.Fatalf("real second operation returned %v (identity_observer=%t), want errors.Is errForkReleased and ErrServiceUnavailable", secondErr, hasObserver)
			}
			if !fixture.decorator.firstChanged || fixture.decorator.calls != 1 || fixture.decorator.underlying != 2 || fixture.decorator.peerCommits != 1 {
				t.Fatalf("request made %d boundary calls, %d underlying calls (first_changed=%t) and %d peer commits; want 1, 2 (true) and 1",
					fixture.decorator.calls, fixture.decorator.underlying, fixture.decorator.firstChanged, fixture.decorator.peerCommits)
			}
			if guardCount != 1 || fixture.guardCount("") != 1 {
				t.Errorf("real guard logged %d releases for %q and %d total, want exactly the one relevant guard", guardCount, row.cause, fixture.guardCount(""))
			}
			if hasReleaseCounts {
				var total uint64
				for _, count := range releaseCounts {
					total += count
				}
				if releaseCounts[row.cause] != 1 || total != 1 {
					t.Errorf("service release counters = %v, want %q=1 and total=1", releaseCounts, row.cause)
				}
			}
			if response.Code != http.StatusServiceUnavailable {
				t.Errorf("real conflict response = %d, want 503: %s", response.Code, response.Body.String())
			}
			refusal := decodeBody[struct {
				Code string `json:"code"`
			}](t, response)
			if refusal.Code != "DOC_SERVICE_UNAVAILABLE" {
				t.Errorf("real conflict API code = %q, want DOC_SERVICE_UNAVAILABLE", refusal.Code)
			}
			if afterVersions != versions {
				t.Errorf("released request left %d versions, want %d", afterVersions, versions)
			}
			actorID := sessionActor()["id"].(string)
			var credited int
			if err := fixture.database.Pool.QueryRow(testwait.Context(t), `
				select count(*) from doc_pending_authors
				where artifact_id = $1 and actor_kind = 'session' and actor_id = $2
			`, artifactID, actorID).Scan(&credited); err != nil {
				t.Fatalf("read pending credit for the released agent: %v", err)
			}
			if credited != 0 {
				t.Errorf("released agent %s has %d pending credit rows, want none", actorID, credited)
			}
			if after.LiveText != wantPeer || after.StoredText != wantPeer ||
				!bytes.Equal(after.Live, peerOnly.Live) ||
				!maps.Equal(after.LiveVector, peerOnly.LiveVector) ||
				!maps.Equal(after.StoredVector, peerOnly.LiveVector) {
				t.Errorf("released request left live=%q stored=%q (live_bytes_match=%t live_vector_match=%t stored_vector_match=%t); want peer-only state %q with no agent update",
					after.LiveText, after.StoredText, bytes.Equal(after.Live, peerOnly.Live),
					maps.Equal(after.LiveVector, peerOnly.LiveVector), maps.Equal(after.StoredVector, peerOnly.LiveVector), wantPeer)
			}
			peer.barrier(t)
			if text := renderDocument(t, peer.doc); text != wantPeer {
				t.Errorf("browser after rollback renders %q, want %q", text, wantPeer)
			}
			if t.Failed() {
				return
			}

			requestCtx := fixture.decorator.lastContext
			retry := sessionRequest(t, fixture.handler, http.MethodPost,
				"/api/v1/artifacts/"+artifactID+"/edits", body)
			fixture.idle(t)
			retried := fixture.state(t)
			retryVersions := storedVersionCount(t, fixture.database, artifactID)
			wantRetry := strings.Replace(wantPeer, "Alpha paragraph holds", "Alpha paragraph now holds", 1)
			if row.second.Op == "insert" {
				wantRetry += "\nFoxtrot paragraph the agent inserted.\n"
			} else {
				wantRetry = strings.Replace(wantRetry, "Bravo paragraph holds", "Bravo paragraph now holds", 1)
			}
			t.Logf("%s: explicit fresh-request retry row=%s status=%d body=%s error=%v boundary_calls=%d underlying_calls=%d peer_commits=%d versions=%d->%d live=%q stored=%q live_stored_vector_match=%t",
				releasedWriteBoundary, row.name, retry.Code, retry.Body.String(), fixture.decorator.lastError,
				fixture.decorator.calls, fixture.decorator.underlying, fixture.decorator.peerCommits,
				afterVersions, retryVersions, retried.LiveText, retried.StoredText,
				maps.Equal(retried.LiveVector, retried.StoredVector))
			if retry.Code != http.StatusOK || fixture.decorator.lastError != nil {
				t.Fatalf("explicit retry = %d, error=%v: %s", retry.Code, fixture.decorator.lastError, retry.Body.String())
			}
			if fixture.decorator.lastContext == requestCtx || fixture.decorator.calls != 2 || fixture.decorator.underlying != 4 || fixture.decorator.peerCommits != 1 {
				t.Errorf("retry did not use one fresh request with two real operations and no second peer race: calls=%d underlying=%d peer_commits=%d same_context=%t",
					fixture.decorator.calls, fixture.decorator.underlying, fixture.decorator.peerCommits, fixture.decorator.lastContext == requestCtx)
			}
			if retryVersions != versions+1 {
				t.Errorf("one explicit retry left %d versions, want exactly %d", retryVersions, versions+1)
			}
			if retried.LiveText != wantRetry || retried.StoredText != wantRetry || !maps.Equal(retried.LiveVector, retried.StoredVector) {
				t.Errorf("retry left live=%q stored=%q (vector_match=%t), want both writers' text once, %q, and matching live/stored state vectors",
					retried.LiveText, retried.StoredText, maps.Equal(retried.LiveVector, retried.StoredVector), wantRetry)
			}
			if version := versionMarkdown(t, fixture.handler, artifactID, versions+1); version != wantRetry {
				t.Errorf("retry version = %q, want %q", version, wantRetry)
			}
			peer.barrier(t)
			if text := renderDocument(t, peer.doc); text != wantRetry {
				t.Errorf("browser after retry renders %q, want %q", text, wantRetry)
			}
			if fixture.guardCount("") != 1 {
				t.Errorf("retry caused another guard release; total=%d, want 1", fixture.guardCount(""))
			}
		})
	}

	t.Run("normal-one-call-route", func(t *testing.T) {
		t.Parallel()
		fixture := newReleasedWriteFixture(t)
		peer := connectBrowserPeer(t, fixture.service, fixture.artifactID)
		testcleanup.Add(t, peer.close)
		fixture.idle(t)
		versions := storedVersionCount(t, fixture.database, fixture.artifactID)
		response := sessionRequest(t, fixture.handler, http.MethodPost,
			"/api/v1/artifacts/"+fixture.artifactID+"/edits", map[string]any{
				"actor": sessionActor(),
				"ops": []model.EditOp{
					{Op: "replace", Find: "Alpha paragraph holds", With: "Alpha paragraph now holds"},
					{Op: "replace", Find: "Bravo paragraph holds", With: "Bravo paragraph now holds"},
				},
			})
		fixture.idle(t)
		after := fixture.state(t)
		want := strings.Replace(releasedWriteProse, "Alpha paragraph holds", "Alpha paragraph now holds", 1)
		want = strings.Replace(want, "Bravo paragraph holds", "Bravo paragraph now holds", 1)
		t.Logf("normal unmodified route composition, not a two-service-operation conflict schedule: status=%d body=%s boundary_calls=%d underlying_calls=%d live=%q stored=%q",
			response.Code, response.Body.String(), fixture.decorator.calls, fixture.decorator.underlying, after.LiveText, after.StoredText)
		if response.Code != http.StatusOK || fixture.decorator.calls != 1 || fixture.decorator.underlying != 1 {
			t.Fatalf("normal batch response=%d boundary_calls=%d underlying_calls=%d; want 200, 1 and 1: %s",
				response.Code, fixture.decorator.calls, fixture.decorator.underlying, response.Body.String())
		}
		if after.LiveText != want || after.StoredText != want || storedVersionCount(t, fixture.database, fixture.artifactID) != versions+1 {
			t.Errorf("normal batch left live=%q stored=%q; want %q and exactly one committed version", after.LiveText, after.StoredText, want)
		}
	})
}

type releasedWriteDocs struct {
	docs.API
	first        []model.EditOp
	between      func(context.Context)
	calls        int
	underlying   int
	peerCommits  int
	firstChanged bool
	lastError    error
	lastContext  context.Context
}

func (d *releasedWriteDocs) ApplyOps(ctx context.Context, artifactID string, ops []model.EditOp, actor model.Actor, precondition *model.EditPrecondition) (docs.EditOutcome, error) {
	d.calls++
	d.lastContext = ctx
	if len(d.first) > 0 {
		d.underlying++
		outcome, err := d.API.ApplyOps(ctx, artifactID, d.first, actor, precondition)
		d.firstChanged = outcome.Changed
		if err != nil {
			d.lastError = err
			return outcome, err
		}
		if between := d.between; between != nil {
			d.between = nil
			between(ctx)
			d.peerCommits++
		}
	}
	d.underlying++
	outcome, err := d.API.ApplyOps(ctx, artifactID, ops, actor, precondition)
	d.lastError = err
	return outcome, err
}

type forkReleaseObserver interface {
	ForkReleasedForTest(error) bool
}

type releasedWriteFixture struct {
	handler    http.Handler
	database   *store.Store
	service    *docs.Service
	decorator  *releasedWriteDocs
	artifactID string
	logged     *logtest.Recorder
}

func newReleasedWriteFixture(t *testing.T) *releasedWriteFixture {
	t.Helper()
	fixture := &releasedWriteFixture{logged: &logtest.Recorder{}}
	fixture.handler, fixture.database = newInteractionHandler(t, func(database *store.Store) docs.API {
		fixture.service = docs.New(docs.Deps{
			Store:           database,
			Identity:        headerIdentity(database),
			Settle:          pastTheRun,
			RoomIdleTimeout: pastTheRun,
			TestHooks:       true,
			Logger:          slog.New(fixture.logged),
		})
		shutDownAtEnd(t, fixture.service)
		fixture.decorator = &releasedWriteDocs{API: fixture.service}
		return fixture.decorator
	})
	issue := createInteractionIssue(t, fixture.handler, "TEST", "Real released write", releasedWriteProse)
	fixture.artifactID = issue.PrimaryArtifactID
	return fixture
}

func (f *releasedWriteFixture) idle(t *testing.T) {
	t.Helper()
	if err := f.service.IdleForTest(testwait.Context(t)); err != nil {
		t.Fatalf("wait for the request's document work: %v", err)
	}
}

type releasedWriteState struct {
	Live, Stored             []byte
	LiveText, StoredText     string
	LiveVector, StoredVector crdt.StateVector
}

func (f *releasedWriteFixture) state(t *testing.T) releasedWriteState {
	t.Helper()
	state, err := f.service.YjsState(testwait.Context(t), f.artifactID)
	if err != nil {
		t.Fatalf("read live and stored state: %v", err)
	}
	if state.Live == nil || state.Stored == nil {
		t.Fatalf("document lacks live or stored state: live=%t stored=%t", state.Live != nil, state.Stored != nil)
	}
	liveText, liveVector := releasedWriteStateView(t, *state.Live)
	storedText, storedVector := releasedWriteStateView(t, *state.Stored)
	return releasedWriteState{
		Live:         *state.Live,
		Stored:       *state.Stored,
		LiveText:     liveText,
		StoredText:   storedText,
		LiveVector:   liveVector,
		StoredVector: storedVector,
	}
}

func releasedWriteStateView(t *testing.T, state []byte) (string, crdt.StateVector) {
	t.Helper()
	document := crdt.New(crdt.WithFormatCleanup(false))
	if err := crdt.ApplyUpdateV1(document, state, nil); err != nil {
		t.Fatalf("decode document state: %v", err)
	}
	return renderDocument(t, document), document.StateVector()
}

func (f *releasedWriteFixture) guardCount(cause string) int {
	count := 0
	for _, record := range f.logged.Records() {
		if record.Message != "dispatch: release a live write's operation" {
			continue
		}
		var room, reason string
		record.Attrs(func(attr slog.Attr) bool {
			switch attr.Key {
			case "room":
				room = attr.Value.String()
			case "cause":
				reason = attr.Value.String()
			}
			return true
		})
		if room == f.artifactID && (cause == "" || reason == cause) {
			count++
		}
	}
	return count
}

func (f *releasedWriteFixture) releaseCounts(t *testing.T) (map[string]uint64, bool) {
	t.Helper()
	method := reflect.ValueOf(f.service).MethodByName("LiveWriteReleasesForTest")
	if !method.IsValid() {
		return nil, false
	}
	encoded, _ := method.Call(nil)[0].Interface().([]byte)
	counts := map[string]uint64{}
	if err := json.Unmarshal(encoded, &counts); err != nil {
		t.Fatalf("decode release counters %s: %v", encoded, err)
	}
	return counts, true
}

func releasedWritePeerTail(t *testing.T, peer *syncedPeer, paragraph, tail string) {
	t.Helper()
	peer.transact(t, func(txn *crdt.Transaction, fragment *crdt.YXmlFragment) error {
		for _, child := range fragment.Children() {
			element, ok := child.(*crdt.YXmlElement)
			if !ok || element.NodeName != "paragraph" {
				continue
			}
			for _, child := range element.Children() {
				run, ok := child.(*crdt.YXmlText)
				if !ok {
					continue
				}
				text := pmdoc.TextInTransaction(run)
				if strings.HasPrefix(text, paragraph) {
					run.Insert(txn, len(text), tail, nil)
					return nil
				}
			}
		}
		return fmt.Errorf("browser document has no paragraph opening with %q", paragraph)
	})
}

func liveDocumentText(t *testing.T, documentService *docs.Service, artifactID string) string {
	t.Helper()
	text, err := documentService.Text(context.Background(), artifactID)
	if err != nil {
		t.Fatalf("read the live document: %v", err)
	}
	return text
}

func storedVersionCount(t *testing.T, database *store.Store, artifactID string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from artifact_versions where artifact_id = $1
	`, artifactID).Scan(&count); err != nil {
		t.Fatalf("count the document's versions: %v", err)
	}
	return count
}
