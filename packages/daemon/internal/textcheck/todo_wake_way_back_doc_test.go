package textcheck

import "testing"

func TestTheTodoWakeWayBackExtractIsTheGuidesWayBackBlock(t *testing.T) {
	t.Parallel()
	assertTheExtractIsTheGuidesBlock(t, "../store/todo_wake_way_back_extract.txt",
		"Rolling back the release that holds a todo wake until admission judges it",
		`update outbox set next_at = created_at + interval '30 seconds'`)
}
