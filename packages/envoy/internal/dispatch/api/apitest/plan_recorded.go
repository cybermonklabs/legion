//go:build testhooks

package apitest

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func PlanEventsOf(t *testing.T, database *store.Store, issue string) []RecordedEvent[model.PlanRecordedEventPayload] {
	t.Helper()
	return recordedEventsOf[model.PlanRecordedEventPayload](t, database, issue, model.PlanRecordedEventType)
}
