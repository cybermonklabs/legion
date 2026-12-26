package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestInvocationDigestRemainsBoundAfterAReleasedStep(t *testing.T) {
	t.Parallel()
	rig := newKeyedRig(t, answerRun)
	mounted := mountRow(routeRow{Method: http.MethodPost, Pattern: "/test/{thing}/writes", Versions: onlyV2})[0]
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/v2/test/{thing}/writes", routeContext(withAPIVersion(apiV2, rig.server.keyedWrites(mounted, func(w http.ResponseWriter, r *http.Request) {
		if rig.runs.Add(1) == 1 {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))))
	send := func(digest string) *httptest.ResponseRecorder {
		return invocationRequest(t, mux, http.MethodPost, "/api/v2/test/a/writes", nil, "alice", "released-call", digest, "step")
	}
	if first := send(strings.Repeat("a", 64)); first.Code != http.StatusInternalServerError {
		t.Fatalf("first step: %d %s, want 500", first.Code, first.Body)
	}
	if countRows(t, rig.database, `select count(*) from request_keys`) != 0 || countRows(t, rig.database, `select count(*) from request_invocation_steps`) != 0 {
		t.Fatal("an uncommitted failed step retained its request key or membership")
	}
	if other := send(strings.Repeat("b", 64)); other.Code != http.StatusUnprocessableEntity {
		t.Fatalf("released step lost the invocation digest binding: %d %s", other.Code, other.Body)
	}
	if again := send(strings.Repeat("a", 64)); again.Code != http.StatusCreated || replayed(again) || rig.runs.Load() != 2 {
		t.Fatalf("same-digest retry after release: %d %s runs=%d", again.Code, again.Body, rig.runs.Load())
	}
}
