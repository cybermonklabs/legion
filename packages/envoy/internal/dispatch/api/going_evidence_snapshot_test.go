package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type goingEvidenceSnapshotKey struct{}

type goingEvidenceSnapshotTrace struct {
	mu    sync.Mutex
	at    func()
	fired bool
}

func (h *goingEvidenceSnapshotTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "select source.kind, source.id, source.post") {
		return context.WithValue(ctx, goingEvidenceSnapshotKey{}, true)
	}
	return ctx
}

func (h *goingEvidenceSnapshotTrace) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(goingEvidenceSnapshotKey{}) == nil {
		return
	}
	h.mu.Lock()
	at := h.at
	h.at = nil
	if at != nil {
		h.fired = true
	}
	h.mu.Unlock()
	if at != nil {
		at()
	}
}

func (h *goingEvidenceSnapshotTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, q := range data.Batch.QueuedQueries {
		ctx = h.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: q.SQL})
	}
	return ctx
}

func (*goingEvidenceSnapshotTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {
}

func (h *goingEvidenceSnapshotTrace) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	h.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{})
}

func TestGoingReplayDirectAndGraphSelectFramesInTheirEvidenceSnapshot(t *testing.T) {
	t.Parallel()
	hook := &goingEvidenceSnapshotTrace{}
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{tracer: hook})
	seedMember(t, database, deps, "bob", "full", "")
	issue := createInteractionIssue(t, handler, "CUT", "original source", "source body")
	// While nothing is private, nothing is hidden from bob, and the graph reads no evidence.
	createTestProject(t, handler, "VAULT")
	seedExec(t, database, "another project is private", `update projects set owner = 'alice', visibility = 'private' where key = 'VAULT'`)
	const old = "words selected before the source revoke"
	const late = "words committed after the authorization snapshot"
	for _, surface := range []string{"stream", "graph-v1", "graph-v2"} {
		t.Run(surface, func(t *testing.T) {
			seedExec(t, database, "restore source", `update projects set visibility='public' where key='CUT'`)
			question, err := served.recordGoingRequest(store.WithSystemWork(t.Context()), model.BrowserActor("bob").Recorded(), "", "same snapshot")
			if err != nil {
				t.Fatal(err)
			}
			if err := served.recordGoingSources(store.WithSystemWork(t.Context()), question.ID, []going.Hit{{Kind: "issue", ID: issue.Key}}, nil); err != nil {
				t.Fatal(err)
			}
			if _, err := appendGoingEvent(t.Context(), database.Pool, question.ID, going.Text(old)); err != nil {
				t.Fatal(err)
			}
			hook.mu.Lock()
			hook.fired = false
			hook.at = func() {
				seedExec(t, database, "revoke in another committed transaction", `update projects set visibility='private', owner='alice' where key='CUT'`)
				if _, err := appendGoingEvent(t.Context(), database.Pool, question.ID, going.Text(late)); err != nil {
					t.Fatal(err)
				}
				if _, err := endGoingRun(t.Context(), database.Pool, question.ID, going.End(4, 0)); err != nil {
					t.Fatal(err)
				}
			}
			hook.mu.Unlock()
			path := "/api/v1/references?from=" + url.QueryEscape("dispatch://interaction/"+question.ID)
			if surface == "graph-v2" {
				path = "/api/v2/references?from=" + url.QueryEscape("dispatch://interaction/"+question.ID)
			}
			var body string
			if surface == "stream" {
				ctx := served.requestContext(withRequestViewer(t.Context(), model.BrowserActor("bob")))
				frames, state, err := served.readAdmittedShortCardStream(ctx, question, 0, model.BrowserActor("bob"))
				if err != nil || state.Withdrawn {
					t.Fatalf("same-snapshot stream state=%+v error=%v", state, err)
				}
				encoded, err := json.Marshal(frames)
				if err != nil {
					t.Fatal(err)
				}
				body = string(encoded)
			} else {
				body = wantStatus(t, "same-snapshot graph", dispatchRequest(t, handler, http.MethodGet, path, nil, "bob"), http.StatusOK).Body.String()
			}
			hook.mu.Lock()
			fired := hook.fired
			hook.mu.Unlock()
			if !fired || !strings.Contains(body, old) || strings.Contains(body, late) || strings.Contains(body, "ANSWER_WITHDRAWN") {
				t.Fatalf("evidence snapshot hook=%t surface=%s body=%s", fired, surface, body)
			}
			if surface == "stream" {
				ctx := served.requestContext(withRequestViewer(t.Context(), model.BrowserActor("bob")))
				frames, state, err := served.readAdmittedShortCardStream(ctx, question, 0, model.BrowserActor("bob"))
				if err != nil || !state.Withdrawn || len(frames) != 0 {
					t.Fatalf("next stream snapshot leaked frames=%+v state=%+v error=%v", frames, state, err)
				}
			} else {
				response := dispatchRequest(t, handler, http.MethodGet, path, nil, "bob")
				if strings.Contains(response.Body.String(), old) || strings.Contains(response.Body.String(), late) {
					t.Fatalf("next graph snapshot returned denied words: %s", response.Body)
				}
			}
		})
	}
}

func TestGoingReplayKeepsProjectlessPersonPartiesAndItemRestrictions(t *testing.T) {
	t.Parallel()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{})
	for _, person := range []string{"alice", "bob", "carol"} {
		seedMember(t, database, deps, person, "restricted", "")
	}
	var source string
	if err := database.Pool.QueryRow(t.Context(), `insert into messages (author, target, body)
		values ('{"kind":"user","id":"alice"}', 'person:bob', 'person party input') returning id::text`).Scan(&source); err != nil {
		t.Fatal(err)
	}
	for _, person := range []string{"bob", "carol"} {
		question, err := served.recordGoingRequest(store.WithSystemWork(t.Context()), model.BrowserActor(person).Recorded(), "", "party source")
		if err != nil {
			t.Fatal(err)
		}
		if err := served.recordGoingSources(store.WithSystemWork(t.Context()), question.ID, []going.Hit{{Kind: "message", ID: source}}, nil); err != nil {
			t.Fatal(err)
		}
		for _, event := range []going.Event{going.Text("person-party answer"), going.End(1, 0)} {
			if _, err := appendGoingEvent(t.Context(), database.Pool, question.ID, event); err != nil {
				t.Fatal(err)
			}
		}
		response := dispatchRequest(t, handler, http.MethodGet, "/api/v2/going-requests/"+question.ID+"/stream", nil, person)
		if response.Code != http.StatusOK || strings.Contains(response.Body.String(), "person-party answer") != (person == "bob") {
			t.Fatalf("party %s got %d %s", person, response.Code, response.Body)
		}
	}
	question, err := served.recordGoingRequest(store.WithSystemWork(t.Context()), model.BrowserActor("bob").Recorded(), "", "cancelled")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(served.requestContext(withRequestViewer(t.Context(), model.BrowserActor("bob"))))
	cancel()
	if frames, _, err := served.readAdmittedShortCardStream(ctx, question, 0, model.BrowserActor("bob")); len(frames) != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled direct frames=%+v error=%v", frames, err)
	}
}

func TestGoingReplayAdmittedStreamWithdrawsWhenItsCopiedRunBecomesHidden(t *testing.T) {
	t.Parallel()
	polls := clocktest.New(time.Now())
	start := polls.Now()
	handler, database, deps, served := newRegisteredTestServer(t, testServerOptions{goingStreamPollClock: polls})
	seedMember(t, database, deps, "alice", "full", "")
	seedMember(t, database, deps, "bob", "full", "")
	issue := createInteractionIssue(t, handler, "ADMIT", "protected model input", "protected model input body")
	ctx := store.WithSystemWork(t.Context())
	question, err := served.recordGoingRequest(ctx, model.BrowserActor("bob").Recorded(), "", "read the copied input")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := served.goingBodies(question.ID, model.BrowserActor("bob"))(ctx,
		[]going.Hit{{Kind: "issue", ID: issue.Key, Title: "protected model input"}}); err != nil {
		t.Fatal(err)
	}
	const opening = "words sent before the source was revoked"
	const denied = "stored words that must never reach the admitted stream"
	if _, err := appendGoingEvent(ctx, database.Pool, question.ID, going.Text(opening)); err != nil {
		t.Fatal(err)
	}
	sink := &goingStreamSink{header: http.Header{}, flushed: make(chan struct{}, 4)}
	reading, cancel := context.WithCancel(t.Context())
	request := httptest.NewRequestWithContext(reading, http.MethodGet, "/api/v2/going-requests/"+question.ID+"/stream", nil)
	request.Header.Set("X-Dispatch-User", "bob")
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		handler.ServeHTTP(sink, request)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Until(t, "the admitted stream to stop", func() (bool, bool) {
			select {
			case <-finished:
				return true, true
			default:
				return false, false
			}
		})
	})
	polls.AwaitArmedAt(t, "the admitted stream after its opening frame", start.Add(goingStreamPoll))
	if body := sink.text(); !strings.Contains(body, opening) || strings.Contains(body, contracts.GoingErrorAnswerWithdrawn) {
		t.Fatalf("authorized opening: %s", body)
	}
	seedExec(t, database, "revoke the copied input", `update projects set visibility='private', owner='alice' where key='ADMIT'`)
	requests := storetest.Request(t, database)
	readCtx, _ := goingReplayReaderForTest(t, database.Pool, model.BrowserActor("bob"))
	var visible int
	if err := requests.Pool.QueryRow(readCtx, `select count(*) from going_requests where id=$1`, question.ID).Scan(&visible); err != nil || visible != 0 {
		t.Fatalf("revoked copied run rows=%d (%v), want none", visible, err)
	}
	if _, err := appendGoingEvent(ctx, database.Pool, question.ID, going.Text(denied)); err != nil {
		t.Fatal(err)
	}
	polls.Advance(goingStreamPoll)
	testwait.Until(t, "the admitted stream's withdrawal", func() (bool, bool) {
		select {
		case <-finished:
			return true, true
		default:
			return false, false
		}
	})
	body := sink.text()
	if strings.Count(body, opening) != 1 || strings.Contains(body, denied) || !strings.Contains(body, contracts.GoingErrorAnswerWithdrawn) {
		t.Fatalf("revoked admitted stream: %s", body)
	}
	wantStatus(t, "fresh admission of the hidden run", dispatchRequest(t, handler, http.MethodGet, request.URL.RequestURI(), nil, "bob"), http.StatusNotFound)
}
