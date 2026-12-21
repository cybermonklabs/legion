package api

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/going"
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

func assertGoingCancel(t *testing.T, reason, code string, tryOther bool) {
	t.Helper()
	held := heldCardAnswerer{started: make(chan struct{}), release: make(chan struct{}), stopped: make(chan error, 1)}
	rig := newGoingRoutesRig(t, held)
	t.Cleanup(func() { close(held.release) })
	asked := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/going-requests", map[string]string{"words": "When do pelicans arrive?"}, "alice")
	run := decodeBody[askedRun](t, wantStatus(t, "create the answer", asked, http.StatusCreated))
	select {
	case <-held.started:
	case <-time.After(5 * time.Second):
		t.Fatal("Dispatch did not start the answerer")
	}
	cancelPath := "/api/v2/going-requests/" + run.ID + "/cancellation"
	var body any
	if reason != "" {
		body = map[string]string{"reason": reason}
	}
	if tryOther {
		refused := wantStatus(t, "Bob cancels Alice's answer", dispatchRequest(t, rig.handler, http.MethodPut, cancelPath, body, "bob"), http.StatusNotFound)
		missing := wantStatus(t, "Bob cancels a missing answer", dispatchRequest(t, rig.handler, http.MethodPut,
			"/api/v2/going-requests/00000000-0000-4000-8000-000000000000/cancellation", body, "bob"), http.StatusNotFound)
		if refused.Body.String() != missing.Body.String() {
			t.Fatalf("another person's answer was distinguishable from a missing answer: %s vs %s", refused.Body, missing.Body)
		}
		select {
		case err := <-held.stopped:
			t.Fatalf("another person's cancel stopped the model: %v", err)
		default:
		}
	}
	response := wantStatus(t, "Alice cancels her answer", dispatchRequest(t, rig.handler, http.MethodPut, cancelPath, body, "alice"), http.StatusOK)
	cancelled := decodeBody[goingCancellation](t, response)
	if cancelled.ID != run.ID || cancelled.CancelledAt.IsZero() {
		t.Fatalf("cancel answered %+v, want the run %s and its cancellation time", cancelled, run.ID)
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
	if reason == "superseded" {
		otherReason = "stopped"
	}
	repeated := wantStatus(t, "Alice cancels again", dispatchRequest(t, rig.handler, http.MethodPut, cancelPath,
		map[string]string{"reason": otherReason}, "alice"), http.StatusOK)
	again := decodeBody[goingCancellation](t, repeated)
	if again.ID != cancelled.ID || !again.CancelledAt.Equal(cancelled.CancelledAt) {
		t.Fatalf("repeat cancel answered %+v, want the original answer %+v", again, cancelled)
	}
	stream := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/going-requests/"+run.ID+"/stream", nil, "alice")
	wantStatus(t, "read Alice's cancelled answer", stream, http.StatusOK)
	frames := streamedFrames(t, stream.Body.String())
	if len(frames) != 1 || frames[0].Sequence != 1 || frames[0].Name != "error" || frames[0].Data["code"] != code {
		t.Fatalf("stream frames = %+v, want one terminal error frame with code %s", frames, code)
	}
}

func TestANewQuestionCancelsTheCardBefore(t *testing.T) {
	t.Parallel()
	assertGoingCancel(t, "superseded", "ANSWER_SUPERSEDED", false)
}

func TestACancelledCardStopsItsModelCallWithinOneSecond(t *testing.T) {
	t.Parallel()
	assertGoingCancel(t, "", "ANSWER_STOPPED", false)
}

func TestOnlyTheAskerCancelsACard(t *testing.T) {
	t.Parallel()
	assertGoingCancel(t, "stopped", "ANSWER_STOPPED", true)
}

func TestGoingRequestsAreOnlyMountedInV2(t *testing.T) {
	t.Parallel()
	routes := map[string]bool{}
	for _, route := range (&server{}).routes() {
		routes[route.Method+" "+route.Pattern] = true
	}
	for _, route := range []string{
		"POST /api/v2/going-requests",
		"GET /api/v2/going-requests/{id}/stream",
		"PUT /api/v2/going-requests/{id}/cancellation",
	} {
		if !routes[route] {
			t.Errorf("%s is not mounted", route)
		}
	}
	for _, route := range []string{
		"POST /api/v1/going/requests",
		"GET /api/v1/going/requests/{id}/stream",
	} {
		if routes[route] {
			t.Errorf("%s is still mounted", route)
		}
	}
}
