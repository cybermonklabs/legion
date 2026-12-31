//go:build testhooks

package apitest

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func PlanEventsOf(t *testing.T, database *store.Store, issue string) []RecordedEvent[model.PlanRecordedEventPayload] {
	t.Helper()
	return recordedEventsOf[model.PlanRecordedEventPayload](t, database, issue, model.PlanRecordedEventType)
}
