//go:build testhooks

package api

import (
	"slices"
	"testing"
)

// holdsRoom reports whether rig's document service holds a room of document.
func (rig *expertPressRig) holdsRoom(t *testing.T, document string) bool {
	t.Helper()
	return slices.Contains(rig.documents.ResidentRooms(), document)
}
