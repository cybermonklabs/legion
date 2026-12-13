//go:build !testhooks

package api

import "testing"

// holdsRoom skips the test: whether the document service holds a room of document reads
// docs.Service.ResidentRooms, which only the testhooks build declares.
func (rig *expertPressRig) holdsRoom(t *testing.T, document string) bool {
	t.Helper()
	t.Skipf("reading whether the room of %s is resident needs the testhooks build (docs.Service.ResidentRooms)", document)
	return false
}
