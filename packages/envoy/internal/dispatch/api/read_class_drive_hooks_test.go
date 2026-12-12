//go:build testhooks

package api

import (
	"maps"
	"net/http"
)

// testHookRead is why a test hook's read reads nothing: it reads this process's memory.
const testHookRead = "a test hook, it reads this process's memory and no row"

// documentHookRead is why a document test hook's read reads nothing and answers 404: the rig's
// document service is built without its test hooks (newRegisteredTestServer), so the hook
// answers TEST_HOOKS_OFF from memory, to the read-only credential and its writer alike.
const documentHookRead = "a document test hook on a document service built without its hooks, it answers TEST_HOOKS_OFF from memory"

// The drives of the test hooks' GET rows, which only the testhooks build mounts: each at its
// /api/v1 path, and at its /api/v2/_test path with the same drive (read_class_drive_v2_test.go
// copies the other rows of readRowDrives so).
func init() {
	hooks := map[string]rowDrive{
		"GET /api/v1/artifacts/_test/rooms": {target: "/api/v1/artifacts/_test/rooms", fromMemory: testHookRead},
		"GET /api/v1/artifacts/{id}/_test/ask-attributes": {target: "/api/v1/artifacts/$spec/_test/ask-attributes",
			fromMemory: documentHookRead, status: http.StatusNotFound},
		"GET /api/v1/artifacts/{id}/_test/room-counters": {target: "/api/v1/artifacts/$spec/_test/room-counters",
			fromMemory: documentHookRead, status: http.StatusNotFound},
		"GET /api/v1/artifacts/{id}/_test/live-write-pauses/{point}": {target: "/api/v1/artifacts/$spec/_test/live-write-pauses/after-commit?wait=100ms",
			fromMemory: documentHookRead, status: http.StatusNotFound},
		"GET /api/v1/messages/_test/queued": {target: "/api/v1/messages/_test/queued", fromMemory: testHookRead},
		"GET /api/v1/writes/_test/attempts": {target: "/api/v1/writes/_test/attempts?method=POST&path=/api/v1/issues", fromMemory: testHookRead},
	}
	maps.Copy(readRowDrives, hooks)
	copyRead("/_test/artifacts/rooms", "/artifacts/_test/rooms", "/_test/artifacts/rooms")
	copyRead("/_test/artifacts/{id}/ask-attributes", "/artifacts/{id}/_test/ask-attributes", "/_test/artifacts/$spec/ask-attributes")
	copyRead("/_test/artifacts/{id}/room-counters", "/artifacts/{id}/_test/room-counters", "/_test/artifacts/$spec/room-counters")
	copyRead("/_test/artifacts/{id}/live-write-pauses/{point}", "/artifacts/{id}/_test/live-write-pauses/{point}", "/_test/artifacts/$spec/live-write-pauses/after-commit?wait=100ms")
	copyRead("/_test/messages/queued", "/messages/_test/queued", "/_test/messages/queued")
	copyRead("/_test/writes/attempts", "/writes/_test/attempts", "/_test/writes/attempts?method=POST&path=/api/v1/issues")
}
