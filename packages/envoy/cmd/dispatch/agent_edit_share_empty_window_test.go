package main

import (
	"net/http"
	"testing"
)

func TestAgentEditShareJudgesNoWindowWithoutAnAgentEdit(t *testing.T) {
	t.Parallel()
	failed := editOf("00000000-0000-4000-8000-000000000000")
	failed.status = http.StatusInternalServerError
	for _, row := range []struct {
		name     string
		requests []shareRequest
	}{
		{name: "an empty log"},
		{name: "a window whose only edit answered 500", requests: []shareRequest{failed}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			code, out := shareOf(t, "postgres://unused.invalid/dispatch", row.requests...)
			if code != 3 {
				t.Errorf("the command exited %d over a window with no agent edit, want 3:\n%s", code, out)
			}
			requireShareLines(t, out, "agent edits=0 flagged=0 not_flagged=0 uncertain=0", "verdict inconclusive")
		})
	}
}
