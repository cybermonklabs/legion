package api

import (
	"net/http"
	"testing"
)

// Three stored texts a writer types in a box that carries the reference picker, and that a
// route answers as an attribute of something else: an issue's reason for touching no component,
// on the issue read and on the architecture tree's Not architectural row, and a priority's
// description, on the priorities listing. Each carries its display tree beside it when, and only
// when, the request holds `Dispatch-Trees: 1`, the tree is the one pmdoc.ReadForDisplay makes of
// exactly that text, and the emitted document declares it where the answer carries it - so the
// dashboard draws each of them from the server's reading and parses none of them in the page.
func TestAReasonAndADescriptionCarryTheirTreesOnlyUnderTheHeader(t *testing.T) {
	t.Parallel()
	handler, _ := newComponentTreeServer(t)
	const (
		reason      = "Hiring, **not** code: see dispatch://CORE-1."
		description = "Ship the *daemon* first.\n\nThen the rest."
	)
	issue := createComponentIssue(t, handler, "Process work", nil, map[string]any{"mode": "none", "reason": reason})
	created := dispatchRequest(t, handler, http.MethodPost, "/api/v1/priorities", map[string]any{
		"id": "ship-the-daemon", "title": "Ship the daemon", "description": description,
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create the priority: status=%d body=%s", created.Code, created.Body.String())
	}

	node, _ := readOpenAPITree(t)
	document, _ := node.(map[string]any)
	for _, test := range []struct{ name, pattern, target, textPath, treePath string }{
		{"an issue's reason for touching no component", "/api/v1/issues/{key}",
			"/api/v1/issues/" + issue.Key, "components.reason", "components_reason_tree"},
		{"a Not architectural row's reason", "/api/v1/projects/{key}/architecture",
			"/api/v1/projects/CORE/architecture", "not_architectural.0.reason", "not_architectural.0.reason_tree"},
		{"a priority's description", "/api/v1/priorities",
			"/api/v1/priorities", "priorities.0.description", "priorities.0.description_tree"},
	} {
		t.Run(test.name, func(t *testing.T) {
			requireDisplayTree(t, handler, test.target, test.textPath, test.treePath)
			requireTreeInAnswerSchema(t, document, test.pattern, test.treePath)
		})
	}
}
