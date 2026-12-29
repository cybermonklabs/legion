package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTaskIssueQueueRereadsTheIssueForItsFinalizedPullRequest(t *testing.T) {
	t.Parallel()
	r := newBusRig(t)
	issue, project := r.key(1), r.cfg.Project
	cutoverBoard(r, func(w http.ResponseWriter, req *http.Request) bool {
		if !cutoverSnapshot(req, issue) {
			return false
		}
		writeCutoverSnapshot(t, w, project, issue, 4)
		return true
	})
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	client := dispatch.New(r.cfg.DispatchURL, api.DaemonAPIVersion(), nil)
	w := &workflowRuntime{pool: r.st.Pool(), records: record.NewStore(), dispatch: client, dispatchProject: project, log: quietLogger(), now: time.Now}
	applied := make(chan intake.IssueHint, 1)
	queue, err := newTaskIssueQueue(w, client, func(_ context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
		if snapshot.Issue != issue || snapshot.Revision != 4 {
			return fmt.Errorf("workflow read was for %s at %d", snapshot.Issue, snapshot.Revision)
		}
		applied <- hint
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	consumers := startTaskQueueReceiver(t, ctx, r, client, queue.offer)
	defer consumers.Close()

	const kind = "pull_request.finalized"
	id := r.freshID()
	payload, err := json.Marshal(map[string]any{
		"id": id, "seq": 4, "issue_key": issue, "type": kind,
		"actor": map[string]string{"kind": "system", "id": "pull-request-finalized"},
		"payload": map[string]any{
			"repository": "acme/widgets", "number": 12, "head": "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa",
			"merge": "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "state": "merged", "base": "main", "protected": true,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	subject := fmt.Sprintf("notifications.dispatch.issue.%s.%s.%s", project, issue, kind)
	through := r.publishEnvelope(subject, dispatchEnvelope(subject, id, payload))
	hint := testwait.ReceiveWithin(t, taskCutoverObservation, "the finalized pull request's workflow read", "the existing issue queue should reread the affected issue", applied)
	if hint.Issue != issue || hint.Event != id || hint.Revision != 4 || !hint.Reload {
		t.Fatalf("finalized pull request handoff = %+v, want a current read of %s for event %d at revision 4", hint, issue, id)
	}
	r.handled(through)
}
