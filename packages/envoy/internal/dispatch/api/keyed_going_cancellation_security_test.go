package api

import (
	"bytes"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestAKeyedGoingCancellationHidesARequestAfterAccessIsRevoked(t *testing.T) {
	t.Parallel()
	for _, repeatCancellation := range []bool{false, true} {
		name := "first cancellation"
		if repeatCancellation {
			name = "repeat cancellation"
		}
		t.Run(name, func(t *testing.T) {
			rig := newPrivateProjectRig(t, testServerOptions{})
			seedMember(t, rig.database, rig.deps, "bob", "full", "")
			question, err := directServer(rig.deps).recordGoingRequest(store.WithSystemWork(t.Context()),
				model.Actor{Kind: "user", ID: "bob"}, privateTestProject, "A private cancellation receipt.")
			if err != nil {
				t.Fatal(err)
			}
			path := "/api/v2/going-requests/" + question.ID + "/cancellation"
			body := map[string]string{"reason": "stopped"}
			if repeatCancellation {
				first := dispatchRequest(t, rig.handler, http.MethodPut, path, body, "bob")
				requireTaken(t, "cancel before the keyed repeat", first, http.StatusOK)
			}
			const key = "private-going-cancellation"
			first := keyedRequest(t, rig.handler, http.MethodPut, path, body, "bob", key)
			requireTaken(t, "keep the visible cancellation receipt", first, http.StatusOK)
			receipt := decodeBody[goingCancellation](t, first)
			if receipt.ID != question.ID || receipt.CancelledAt.IsZero() {
				t.Fatalf("cancellation = %+v, want %s and its cancellation time", receipt, question.ID)
			}
			visible := keyedRequest(t, rig.handler, http.MethodPut, path, body, "bob", key)
			if visible.Code != http.StatusOK || !replayed(visible) || !bytes.Equal(visible.Body.Bytes(), first.Body.Bytes()) {
				t.Fatalf("visible replay = %d %s, headers=%v; original=%s", visible.Code, visible.Body, visible.Header(), first.Body)
			}
			rig.makePrivate(t)
			missingPath := "/api/v2/going-requests/" + missingResult + "/cancellation"
			missing := keyedRequest(t, rig.handler, http.MethodPut, missingPath, body, "bob", key+"-missing")
			requireTaken(t, "cancel a missing request", missing, http.StatusNotFound)
			if code := responseCode(t, missing); code != "GOING_REQUEST_NOT_FOUND" {
				t.Fatalf("missing cancellation code = %s, want GOING_REQUEST_NOT_FOUND", code)
			}
			for _, retryKey := range []string{key, key + "-hidden"} {
				hidden := keyedRequest(t, rig.handler, http.MethodPut, path, body, "bob", retryKey)
				if hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() || replayed(hidden) {
					t.Errorf("hidden cancellation = %d %s, headers=%v; missing=%d %s",
						hidden.Code, hidden.Body, hidden.Header(), missing.Code, missing.Body)
				}
				for _, private := range []string{question.ID, receipt.CancelledAt.Format("2006-01-02T15:04:05.999999999Z07:00")} {
					if strings.Contains(hidden.Body.String(), private) {
						t.Errorf("hidden cancellation discloses %q: %s", private, hidden.Body)
					}
				}
			}
			if keys := countRows(t, rig.database, `select count(*) from request_keys where idempotency_key = $1`, key+"-hidden"); keys != 0 {
				t.Errorf("hidden cancellation claimed %d fresh keys", keys)
			}
			var cancelled goingCancellation
			if err := rig.database.Pool.QueryRow(t.Context(), `select id::text, cancelled_at from going_requests where id = $1`, question.ID).
				Scan(&cancelled.ID, &cancelled.CancelledAt); err != nil {
				t.Fatal(err)
			}
			if cancelled.ID != receipt.ID || !cancelled.CancelledAt.Equal(receipt.CancelledAt) {
				t.Errorf("refused retries changed the cancellation: got %+v, want %+v", cancelled, receipt)
			}
		})
	}
}
