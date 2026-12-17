package daemon

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// With Dispatch's parent-status rule on, as the deployment runs it, a person's close of a root
// that holds a child in backlog is refused, and the root's tree runs on: the daemon holds no path
// that needs a parent closed over an open child. A person then sets the child todo, since a child a
// person parked takes no todo of its architect's (R35), and the child starts in the root's tree.
func TestAParentCloseWithAnOpenChildIsRefused(t *testing.T) {
	t.Parallel()
	r := newDoneByChecksRigWith(t, doneByChecksOptions{
		dispatchEnv: []string{"DISPATCH_PARENT_STATUS_RULE=on"},
		issues: []doneByChecksIssueSpec{
			{title: doneByChecksTitle, verification: doneByChecksVerification, number: doneByChecksPull, head: stepRecordsHead},
		},
	})
	root := r.key
	child := r.fileChild(r.worker(claim.RoleArchitect), "Bolts tighten under the widgets")
	status, body := r.dispatchRequest(http.MethodPatch, "/api/v1/issues/"+root,
		map[string]any{"status": record.DoneStatus, "reason": "closing the parent over its open child"}, "X-Dispatch-User", "step-records")
	if status != http.StatusConflict || !strings.Contains(string(body), "PARENT_STATUS_CONFLICT") || !strings.Contains(string(body), child) {
		t.Fatalf("a person's close of %s with %s in backlog = %d %s, want 409 PARENT_STATUS_CONFLICT naming %s", root, child, status, body, child)
	}
	t.Logf("a person's close of %s with %s in backlog: %d %s", root, child, status, body)
	if shown, err := r.dispatchStatus(root); err != nil || shown == record.DoneStatus {
		t.Fatalf("Dispatch shows %s as %q (%v) after the refused close, want it open", root, shown, err)
	}
	r.person(http.MethodPatch, "/api/v1/issues/"+child, map[string]any{"status": "todo"}, http.StatusOK, nil)
	t.Logf("a person set %s todo after the refused close", child)
	r.awaitIssue(child, "a person's todo after the refused close", func(issue api.Issue) error {
		if issue.Phase != phase.Planning {
			return fmt.Errorf("%s stands at phase %s, want planning", child, issue.Phase)
		}
		return nil
	})
	r.awaitIssue(root, "the refused close", func(issue api.Issue) error {
		if issue.Phase == phase.Done {
			return fmt.Errorf("%s stands at phase done, want it still in the workflow", root)
		}
		return nil
	})
}
