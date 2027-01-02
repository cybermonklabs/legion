//go:build testhooks

package issuestate_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest/testserver"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
)

func TestTheParentStatusRulesEventsNameThePersonWhoseWriteCausedThem(t *testing.T) {
	t.Parallel()
	rig := testserver.NewRuleRig(t, true)
	parent := rig.File(t, "A: the parent", "in_progress", "")
	child := rig.File(t, "B: the child", "todo", parent)
	said := func(what string, write apitest.RuleWrite, want string) {
		t.Helper()
		before := apitest.CountRows(t, rig.Database, `select coalesce(max(id), 0) from events`)
		apitest.RequireTaken(t, what, rig.Send(t, write), http.StatusOK)
		var got string
		if err := rig.Database.Pool.QueryRow(t.Context(), `
			select coalesce(string_agg(distinct said, ', ' order by said), '') from (
				select type || ' ' || coalesce(caused_by::text, 'nobody') as said from events
				where id > $1 and actor->>'id' = $2 and type in ('comment.created', 'issue.updated')
			) ruled`, before, core.ParentStatusRuleActorForTest.ID).Scan(&got); err != nil {
			t.Fatalf("%s: read the rule's events: %v", what, err)
		}
		if got != want {
			t.Errorf("%s: the rule's events and their causes are %q, want %q", what, got, want)
		}
	}
	said("close the parent with its child", apitest.RuleWrite{Method: http.MethodPost, Path: "/api/v1/issues/" + parent + "/status-change",
		Body: map[string]any{"status": "done", "include_children": true}}, "comment.created {alice}")
	said("reopen the child", apitest.RuleWrite{Method: http.MethodPatch, Path: "/api/v1/issues/" + child,
		Body: map[string]any{"status": "todo"}}, "comment.created {alice}, issue.updated {alice}")
}
