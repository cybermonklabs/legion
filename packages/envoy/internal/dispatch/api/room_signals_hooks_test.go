//go:build testhooks

package api

import (
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
)

func TestTheDeleteMarkHookSendsOneSignalForItsMark(t *testing.T) {
	t.Parallel()
	rooms := docstest.NewSignalRecorder()
	var marked string
	if !t.Run("the marks", func(t *testing.T) {
		handler, _, _ := newTestServer(t, testServerOptions{testHooks: true, rooms: rooms})
		issue := createArtifactIssue(t, handler)
		marked = createIssueDocument(t, handler, issue.Key, "notes.md", "# Notes\n\nA line.\n").ID
		for _, action := range []string{"clear", "mark", "mark", "clear"} {
			if response := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+marked+"/_test/delete-mark",
				map[string]string{"action": action}, "alice"); response.Code != http.StatusNoContent {
				t.Fatalf("%s answered %d %s, want 204", action, response.Code, response.Body.String())
			}
		}
	}) {
		return
	}

	var got []string
	for _, signal := range rooms.Signals() {
		if signal.Change == roombus.ChangeRemoved {
			got = append(got, signal.Room)
		}
	}
	if want := []string{marked}; !slices.Equal(got, want) {
		t.Errorf("the bus named the removed documents %v, want %v", got, want)
	}
}
