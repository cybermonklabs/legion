package api

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
)

type heldCardAnswerer struct {
	started chan struct{}
	release chan struct{}
	stopped chan error
}

func (h heldCardAnswerer) Run(ctx context.Context, _ going.Request, _ func(going.Event) error) error {
	close(h.started)
	select {
	case <-ctx.Done():
		h.stopped <- context.Cause(ctx)
	case <-h.release:
	}
	return nil
}

func assertGoingCancel(t *testing.T, reason, code string, tryOther, missingNode bool) {
	t.Helper()
	held := heldCardAnswerer{started: make(chan struct{}), release: make(chan struct{}), stopped: make(chan error, 1)}
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{answerer: held, clock: clocktest.Held()})
	rig := goingRoutesRig{handler: handler, server: served, database: database}
	if !served.deps.Store.Pool.IsRequest() {
		t.Fatal("cancellation fixture must serve requests through the request-role pool")
	}
	t.Cleanup(func() { close(held.release) })
	asked := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/going-requests", map[string]string{"words": "When do pelicans arrive?"}, "alice")
	run := decodeBody[askedRun](t, wantStatus(t, "start card", asked, http.StatusCreated))
	select {
	case <-held.started:
	case <-time.After(5 * time.Second):
		t.Fatal("Dispatch did not start the answerer")
	}
	cancelPath := "/api/v2/going-requests/" + run.ID + "/cancellation"
	body := map[string]string{"reason": reason}
	if tryOther {
		refused := wantStatus(t, "another person's cancellation", dispatchRequest(t, rig.handler, http.MethodPut, cancelPath, body, "bob"), http.StatusNotFound)
		missing := wantStatus(t, "missing card cancellation", dispatchRequest(t, rig.handler, http.MethodPut,
			"/api/v2/going-requests/00000000-0000-4000-8000-000000000000/cancellation", body, "bob"), http.StatusNotFound)
		if refused.Body.String() != missing.Body.String() {
			t.Fatalf("foreign and missing cards returned different cancellation bodies: %s and %s", refused.Body, missing.Body)
		}
		select {
		case err := <-held.stopped:
			t.Fatalf("another person's cancel stopped the model: %v", err)
		default:
		}
	}
	wantStatus(t, "invalid cancellation reason", dispatchRequest(t, rig.handler, http.MethodPut, cancelPath,
		map[string]string{"reason": "pause"}, "alice"), http.StatusBadRequest)
	if missingNode {
		tag, err := rig.database.Pool.Exec(t.Context(), `delete from graph_nodes where kind = $1 and id = $2`, graphstore.KindInteraction, run.ID)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("remove only the card's interaction node: rows=%d err=%v, want one row", tag.RowsAffected(), err)
		}
	}
	response := wantStatus(t, "owner PUT cancellation", dispatchRequest(t, rig.handler, http.MethodPut, cancelPath, body, "alice"), http.StatusOK)
	cancelled := decodeBody[goingCancellation](t, response)
	if cancelled.ID != run.ID || cancelled.CancelledAt.IsZero() {
		t.Fatalf("cancellation = %+v, want run %s and a cancellation time", cancelled, run.ID)
	}
	if missingNode {
		node, found, err := graphstore.ReadNode[graphstore.InteractionAttributes](t.Context(), rig.database.Pool, graphstore.KindInteraction, run.ID)
		if err != nil || !found {
			t.Fatalf("read the interaction node reconstructed by cancellation: found=%t err=%v", found, err)
		}
		attributes, ok := node.Attributes.(graphstore.InteractionAttributes)
		if !ok || attributes.Source != graphstore.SourceGoingRequests || attributes.Words != "When do pelicans arrive?" ||
			node.MadeBy.Kind != "user" || node.MadeBy.ID != "alice" {
			t.Fatalf("cancellation reconstructed a different interaction: %+v", node)
		}
	}
	select {
	case err := <-held.stopped:
		if err == nil || err.Error() != code {
			t.Fatalf("model context ended with %v, want %s", err, code)
		}
	case <-time.After(time.Second):
		t.Fatal("cancel did not reach the running model within one second")
	}
	otherReason := "superseded"
	if reason == otherReason {
		otherReason = "stopped"
	}
	repeated := wantStatus(t, "repeat owner cancellation", dispatchRequest(t, rig.handler, http.MethodPut, cancelPath,
		map[string]string{"reason": otherReason}, "alice"), http.StatusOK)
	again := decodeBody[goingCancellation](t, repeated)
	if again.ID != cancelled.ID || !again.CancelledAt.Equal(cancelled.CancelledAt) {
		t.Fatalf("repeat cancellation = %+v, want original receipt %+v", again, cancelled)
	}
	oldPath := "/api/v2/going-requests/" + run.ID + "/cancel"
	wantStatus(t, "retired POST cancel", dispatchRequest(t, rig.handler, http.MethodPost, oldPath, body, "alice"), http.StatusNotFound)
	stream := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/going-requests/"+run.ID+"/stream", nil, "alice")
	wantStatus(t, "owner stream", stream, http.StatusOK)
	if !strings.Contains(stream.Body.String(), `"code":"`+code+`"`) {
		t.Fatalf("stream did not end with %s: %s", code, stream.Body.String())
	}
}

func TestANewQuestionCancelsTheCardBefore(t *testing.T) {
	assertGoingCancel(t, "superseded", "ANSWER_SUPERSEDED", false, false)
}

func TestACancelledCardStopsItsModelCallWithinOneSecond(t *testing.T) {
	assertGoingCancel(t, "stopped", "ANSWER_STOPPED", false, false)
}

func TestOnlyTheAskerCancelsACard(t *testing.T) {
	assertGoingCancel(t, "stopped", "ANSWER_STOPPED", true, false)
}

func TestACancelledCardRebuildsItsMissingInteractionNode(t *testing.T) {
	assertGoingCancel(t, "stopped", "ANSWER_STOPPED", true, true)
}
