//go:build !testhooks

package api

import "testing"

// awaitIssueRoomsClosed skips the test: waiting for the rooms of an issue's documents to leave
// residency reads docs.Service.ResidentRooms, which only the testhooks build declares.
func awaitIssueRoomsClosed(t *testing.T, _ repairFixture, issue string) {
	t.Helper()
	t.Skipf("waiting for the rooms of %s to close needs the testhooks build (docs.Service.ResidentRooms)", issue)
}
