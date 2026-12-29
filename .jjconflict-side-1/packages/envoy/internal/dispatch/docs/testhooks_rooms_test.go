//go:build testhooks

package docs

import (
	"testing"
)

func requireRoomCounters(t *testing.T, service *Service, artifactID string) RoomCounters {
	t.Helper()
	counters, err := service.RoomCounters(artifactID)
	if err != nil {
		t.Fatalf("read the room counters: %v", err)
	}
	return counters
}
