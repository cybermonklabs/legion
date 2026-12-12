package main

import (
	"reflect"
	"testing"
)

var productionCounterNames = map[string]string{
	"InterestReaperStopped":       "envoy_interest_reaper_stopped_total",
	"InterestReaperDeleted":       "envoy_interest_reaper_deleted_total",
	"InterestChunksCollected":     "envoy_interest_chunks_collected_total",
	"KnownSessionRefreshes":       "envoy_known_session_refreshes_total",
	"KnownSessionChunksCollected": "envoy_known_session_chunks_collected_total",
}

func TestProductionCheckCounterInventory(t *testing.T) {
	t.Parallel()
	counterType := reflect.TypeFor[productionCheckCounters]()
	for field := range counterType.NumField() {
		if _, ok := productionCounterNames[counterType.Field(field).Name]; !ok {
			t.Errorf("production counter field %s has no inventory row", counterType.Field(field).Name)
		}
	}
}
