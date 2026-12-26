package api

import (
	"fmt"
	"net/http"
	"testing"
)

func TestAnAttemptNumberAboveTheColumnsRangeIsNotFoundNotAFault(t *testing.T) {
	t.Parallel()
	handler, _, root, _, _ := directConversationFrom(t, "alice")

	for _, attempt := range []int{2147483648, 3000000000, 2147483647} {
		response := acceptDelivery(t, handler, root.ID, attempt, "s1")
		if response.Code != http.StatusNotFound || responseCode(t, response) != "MESSAGE_NOT_FOUND" {
			t.Errorf("accept of attempt %d: status=%d body=%s, want 404 MESSAGE_NOT_FOUND", attempt, response.Code, response.Body.String())
		}
	}
}

func TestAnAttemptNumberAboveTheColumnsRangeIsNotFoundNotAFaultUnderV2(t *testing.T) {
	t.Parallel()
	handler, _, root, _, _ := directConversationFrom(t, "alice")

	for _, attempt := range []int{2147483648, 3000000000, 2147483647} {
		path := fmt.Sprintf("/api/v2/messages/%s/deliveries/%d/state", root.ID, attempt)
		response := bearerRequest(t, handler, http.MethodPut, path, map[string]any{
			"state": "accepted", "actor": map[string]any{"kind": "session", "id": "s1"},
		})
		if response.Code != http.StatusNotFound || responseCode(t, response) != "DELIVERY_NOT_FOUND" {
			t.Errorf("PUT %s: status=%d body=%s, want 404 DELIVERY_NOT_FOUND", path, response.Code, response.Body.String())
		}
	}
}
