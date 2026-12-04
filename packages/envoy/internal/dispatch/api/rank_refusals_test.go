package api

import (
	"net/http"
	"testing"
)

func TestEveryBadNeighbourAnswersAsToday(t *testing.T) {
	t.Parallel()
	handler, database := newTestHandlerWithStore(t)
	createTestProject(t, handler, "ACME", "OTHER")
	first := createOutcomeIssue(t, handler, "ACME", "First issue")
	second := createOutcomeIssue(t, handler, "ACME", "Second issue")
	issue := createOutcomeIssue(t, handler, "ACME", "Issue to move")
	other := createOutcomeIssue(t, handler, "OTHER", "Other project's issue")
	for _, id := range []string{"first", "second", "moving", "retired", "unkeyed"} {
		createTestPriority(t, handler, map[string]any{"id": id, "title": id}, "alice")
	}
	if response := dispatchRequest(t, handler, http.MethodDelete, "/api/v1/priorities/retired", nil, "alice"); response.Code != http.StatusNoContent {
		t.Fatalf("retire priority: status=%d body=%s", response.Code, response.Body.String())
	}
	// The routes cannot create an unkeyed priority or a node of a different kind.
	if _, err := database.Pool.Exec(t.Context(), `update priority_nodes set attributes = attributes - 'rank' where kind = 'priority' and id = 'unkeyed'`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into priority_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		select 'issue', 'not-priority', supertag, visibility, state, attributes, made_at, made_by, source_event
		from priority_nodes where kind = 'priority' and id = 'first'
	`); err != nil {
		t.Fatal(err)
	}

	for _, version := range []string{"v1", "v2"} {
		for _, row := range []struct {
			name, path string
			place      map[string]string
			message    string
		}{
			{"issue/self", "/issues/" + issue, map[string]string{"before": issue}, "rank neighbor must name another issue"},
			{"issue/missing", "/issues/" + issue, map[string]string{"before": "ACME-999"}, "rank neighbor does not exist"},
			{"issue/other-project", "/issues/" + issue, map[string]string{"after": other}, "rank neighbor must be in the same project"},
			{"issue/not-ordered", "/issues/" + issue, map[string]string{"after": second, "before": first}, "rank neighbors are not ordered"},
			{"priority/self", "/priorities/moving", map[string]string{"before": "moving"}, "rank neighbor: moving must name another priority"},
			{"priority/missing", "/priorities/moving", map[string]string{"before": "missing"}, "rank neighbor: missing is no priority"},
			{"priority/gone", "/priorities/moving", map[string]string{"after": "retired"}, "rank neighbor: retired is no priority"},
			{"priority/other-kind", "/priorities/moving", map[string]string{"after": "not-priority"}, "rank neighbor: not-priority is no priority"},
			{"priority/unkeyed", "/priorities/moving", map[string]string{"after": "unkeyed"}, "rank neighbor: unkeyed holds no order"},
			{"priority/not-ordered", "/priorities/moving", map[string]string{"after": "second", "before": "first"}, "rank neighbor: second and first are not in that order"},
		} {
			t.Run(version+"/"+row.name, func(t *testing.T) {
				response := dispatchRequest(t, handler, http.MethodPatch, "/api/"+version+row.path, map[string]any{"rank": row.place}, "alice")
				code, message := refusalOf(t, response)
				if response.Code != http.StatusBadRequest || code != "RANK_INPUT" || message != row.message {
					t.Errorf("rank refusal = %d %s %q, want 400 RANK_INPUT %q", response.Code, code, message, row.message)
				}
			})
		}
	}
}
