//go:build testhooks

package apitest

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func PlanEventsOf(t *testing.T, database *store.Store, issue string) []RecordedEvent[model.PlanRecordedEventPayload] {
	t.Helper()
	return recordedEventsOf[model.PlanRecordedEventPayload](t, database, issue, model.PlanRecordedEventType)
}

// AuthorizedPlanSelector reads event eventID from GET /api/v2/events after the event id after, as
// alice, who sees every project, once the read horizon has passed it. It answers the event's
// selector_session and whether the event carries one.
func AuthorizedPlanSelector(t *testing.T, handler http.Handler, database *store.Store, after, eventID int64) (string, bool) {
	t.Helper()
	type logged struct {
		ID      int64                      `json:"id"`
		Payload map[string]json.RawMessage `json:"payload"`
	}
	path := fmt.Sprintf("/api/v2/events?after=%d", after)
	events := AwaitHorizonRead(t, database, path, func() []logged {
		response := DispatchRequest(t, handler, http.MethodGet, path, nil, "alice")
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s: status=%d body=%s", path, response.Code, response.Body.String())
		}
		return DecodeBody[core.LogPage[logged]](t, response).Items
	}, func(events []logged) bool {
		return slices.ContainsFunc(events, func(event logged) bool { return event.ID == eventID })
	}, func(events []logged) string { return fmt.Sprintf("%d rows", len(events)) })
	for _, event := range events {
		if event.ID != eventID {
			continue
		}
		raw, found := event.Payload["selector_session"]
		if !found {
			return "", false
		}
		var selector string
		if err := json.Unmarshal(raw, &selector); err != nil {
			t.Fatalf("event %d names selector_session %s: %v", eventID, raw, err)
		}
		return selector, true
	}
	t.Fatalf("GET %s lost event %d", path, eventID)
	return "", false
}
