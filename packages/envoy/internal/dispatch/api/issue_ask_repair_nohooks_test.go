//go:build !testhooks

package api

import "testing"

func awaitIssueRoomsClosed(t *testing.T, _ repairFixture, issue string) {
	t.Helper()
	t.Skipf("waiting for the rooms of %s to close needs the testhooks build (docs.Service.ResidentRooms)", issue)
}
