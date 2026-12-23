package intake

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const forceRequestID = "b812db76-195c-432d-a076-389a9ce25b14"

func TestForceStartRequestedEventDecodesOnlyPersistedIdentity(t *testing.T) {
	t.Parallel()
	raw := []byte(`{"id":21,"issue_key":"CAPTURE-3","seq":7,"notify":true,"type":"issue.force_start_requested","actor":{"kind":"user","id":"forged"},"payload":{"request_id":"` + forceRequestID + `","scopes":["force-start"],"actor":{"kind":"user","id":"forged"}}}`)
	fact, _, err := DecodeDispatchEvent("CAPTURE", "CAPTURE-3", raw)
	if err != nil {
		t.Fatal(err)
	}
	want := ForceStart{Issue: "CAPTURE-3", RequestID: forceRequestID, RequestSeq: 7}
	if !reflect.DeepEqual(fact, want) {
		t.Fatalf("decoded request = %+v; want identity only %+v", fact, want)
	}
}

func TestForceStartPreparationReadsTheAuthoritativeRequestOutsideTheFactLock(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	now := time.Now().UTC()
	request := dispatch.ForceStartRequest{RequestID: forceRequestID, Project: "CAPTURE", Issue: "CAPTURE-3", LastSeq: 7, Labels: []string{"legion"},
		Actor:          dispatch.ForceStartActor{Kind: "user", ID: "canonical@example.test", Act: &dispatch.ForceStartAct{TokenID: "personal-id", Session: "asserted", SessionProven: false}},
		CredentialKind: "personal_token", Scopes: []string{"force-start"}, CreatedAt: now, Deadline: now.Add(time.Minute)}
	var reads atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		free, err := tryFactLock(r.Context(), pool)
		if err != nil || !free {
			t.Errorf("authority read held the fact lock: %t %v", free, err)
		}
		if r.Method != "GET" {
			t.Errorf("unexpected authority method %s", r.Method)
		}
		reads.Add(1)
		switch r.URL.Path {
		case "/api/v2/issues/CAPTURE-3/force-start-requests/" + forceRequestID:
			_ = json.NewEncoder(w).Encode(dispatch.ForceStartRequestState{Request: request})
		case "/api/v1/issues/CAPTURE-3/events":
			_ = json.NewEncoder(w).Encode([]json.RawMessage{})
		default:
			t.Errorf("unexpected authority read %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	fact, err := PrepareForceStart(t.Context(), pool, record.NewStore(), dispatch.New(server.URL, dispatchtest.Contract, server.Client().Transport), "CAPTURE", ForceStart{Issue: "CAPTURE-3", RequestID: forceRequestID, RequestSeq: 7})
	if err != nil || fact.Request == nil || fact.Request.Actor.ID != request.Actor.ID || fact.Request.Actor.Act.SessionProven || reads.Load() != 2 {
		t.Fatalf("authoritative preparation = %+v, %v; reads=%d", fact, err, reads.Load())
	}
}

func TestForceStartPreparationKeepsTransportFailureUnknown(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, `{"code":"UNAVAILABLE"}`, http.StatusServiceUnavailable)
	}))
	defer server.Close()
	fact, err := PrepareForceStart(t.Context(), pool, record.NewStore(), dispatch.New(server.URL, dispatchtest.Contract, server.Client().Transport), "CAPTURE", ForceStart{Issue: "CAPTURE-3", RequestID: forceRequestID})
	if err == nil || fact.Refusal != nil || fact.Request != nil {
		t.Fatalf("transport failure fabricated authority or refusal: %+v %v", fact, err)
	}
}

func TestForceStartLifecycleFenceTracksRemoveRestoreAndBothSequenceWindows(t *testing.T) {
	t.Parallel()
	events := []json.RawMessage{
		json.RawMessage(`{"seq":3,"type":"issue.updated","actor":{"kind":"user","id":"person"},"payload":{"changed":["labels"],"labels":[]}}`),
		json.RawMessage(`{"seq":4,"type":"issue.updated","actor":{"kind":"session","id":"legion-daemon:CAPTURE"},"payload":{"changed":["labels"],"labels":["LEGION"]}}`),
	}
	for _, window := range []struct{ after, through int64 }{{2, 0}, {2, 3}, {3, 0}} {
		baseline := window.after == 2
		got, err := ForceStartLifecycleChanged(events, window.after, window.through, baseline)
		if err != nil || !got {
			t.Fatalf("remove/restore in window %+v = %t %v", window, got, err)
		}
	}
	unrelated := []json.RawMessage{json.RawMessage(`{"seq":3,"type":"comment.created","payload":{"body":"comment"}}`), json.RawMessage(`{"seq":4,"type":"issue.updated","payload":{"changed":["labels"],"labels":["other","LEGION"]}}`)}
	if got, err := ForceStartLifecycleChanged(unrelated, 2, 0, true); got || err != nil {
		t.Fatalf("unrelated edits superseded: %t %v", got, err)
	}
}

func TestForceStartDurableIntakeRetriesPreparationBeforeApplying(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	// Every Dispatch fact applies as Dispatch stores it (ReadDispatchEvent), so the feed stores the
	// request's event under the id its envelope names.
	feed := capturedFeed(t)
	spec.ReadDispatchEvent = feed.read
	var calls atomic.Int32
	spec.PrepareForceStart = func(_ context.Context, fact ForceStart) (ForceStart, error) {
		if calls.Add(1) == 1 {
			return fact, errors.New("authority transport did not answer")
		}
		fact.Prepared = true
		fact.Request = &dispatch.ForceStartRequest{RequestID: fact.RequestID, Actor: dispatch.ForceStartActor{Kind: "user", ID: "canonical"}}
		return fact, nil
	}
	var mu sync.Mutex
	var applied []ForceStart
	handler := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		if force, ok := fact.(ForceStart); ok {
			mu.Lock()
			applied = append(applied, force)
			mu.Unlock()
		}
		return Result{}, nil
	})
	stop := startConsume(t, js, spec, pool, writeHandler("prepared-force", nil), handler)
	defer stop()
	event := fmt.Sprintf(`{"id":21,"issue_key":"CAPTURE-3","seq":7,"notify":true,"type":"issue.force_start_requested","actor":{"kind":"user","id":"forged"},"payload":{"request_id":%q}}`, forceRequestID)
	var envelope map[string]any
	if err := json.Unmarshal(capturedIssueUpdatedEnvelope(t), &envelope); err != nil {
		t.Fatal(err)
	}
	envelope["payload"] = event
	encoded, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	encoded = feed.renumbered(t, encoded, 21)
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.force_start_requested", encoded)
	testwait.Eventually(t, "the authorized Force start prepared and applied", func() bool { return writeCount(t, pool) == 1 })
	assertNoAckPending(t, stream, dispatchConsumerName(spec.Project))
	mu.Lock()
	defer mu.Unlock()
	if len(applied) != 1 || !applied[0].Prepared || applied[0].Request == nil || applied[0].Request.Actor.ID != "canonical" {
		t.Fatalf("durable intake applied unprepared authority: %+v", applied)
	}
}
