package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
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
	applied := make(chan dispatch.WorkflowSnapshot, 1)
	queue, err := newTaskIssueQueue(w, client, func(_ context.Context, snapshot dispatch.WorkflowSnapshot) error {
		applied <- snapshot
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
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
	consumers := startTaskQueueReceiver(t, ctx, r, client, queue.offer, expectTaskQueueHint(t, intake.IssueHint{
		Issue: issue, Event: id, Revision: 4, Kind: kind, Reload: true,
	}))
	defer consumers.Close()

	subject := fmt.Sprintf("notifications.dispatch.issue.%s.%s.%s", project, issue, kind)
	through := r.publishEnvelope(subject, dispatchEnvelope(subject, id, payload))
	snapshot := testwait.ReceiveWithin(t, taskCutoverObservation, "the finalized pull request's workflow read", "the existing issue queue should reread the affected issue", applied)
	if snapshot.Issue != issue || snapshot.Revision != 4 {
		t.Fatalf("finalized pull request applied %s at revision %d, want %s at revision 4", snapshot.Issue, snapshot.Revision, issue)
	}
	r.handled(through)
}
