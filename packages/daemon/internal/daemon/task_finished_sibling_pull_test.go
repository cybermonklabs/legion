package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestAContainingMergeLeavesItsObsoleteSiblingPullRequestToTheArchitect reads, through the
// daemon's issue worker, a merge of the issue's task into its protected base that contains the
// work of a legacy sibling pull request of the same issue, which is still open. The daemon has a
// GitHub stand-in and a token for the repository. It tells the architect that the task is done and
// writes nothing to GitHub: the architect closes the obsolete sibling, and the daemon makes no
// close write before the architect acts.
func TestAContainingMergeLeavesItsObsoleteSiblingPullRequestToTheArchitect(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	const revision, sibling = 9, 41

	root := podIssueRecord()
	root.HandedOver = true
	root.DispatchStatus = "in_progress"
	root.LastDispatchSeq = revision
	putOutboxIssue(t, pool, records, root)
	recordOutboxWrites(t, pool)
	trees := outboxTreeStore(t, pool, root.Key)

	task := dispatch.WorkflowTask{ID: "work", Role: "implementer", Type: "implementation", Merges: new(true)}
	snapshot := dispatch.WorkflowSnapshot{
		Issue: root.Key, Project: root.Project, Revision: revision, Open: true, Status: "in_progress", Labeled: true,
		Plan: &dispatch.WorkflowPlan{ID: "3a9d6c1e-5b2f-4e7a-9c8d-0f1e2d3c4b5a", Generation: 1, Source: "owner", Version: new(1),
			Tasks: []dispatch.WorkflowTask{task}},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: task.ID, Key: "work-block", Role: task.Role, State: "done", Attempt: "run-work"}},
		Attempts: []dispatch.WorkflowAttempt{{ID: "run-work", Task: task.ID, TaskKey: "work-block", Definition: task,
			Current: true, Decision: "pass", PassStands: true, Delivered: true}},
		PullRequests: []dispatch.WorkflowPull{
			{Repository: root.GitHubRepo, Number: sibling, Head: "c3d4e5f60718293a4b5c6d7e8f90011223344556",
				State: "open", Base: root.DefaultBranch, Protected: true},
			{Repository: root.GitHubRepo, Number: 42, Head: "a1b2c3d4e5f60718293a4b5c6d7e8f9001122334",
				Merge: "b2c3d4e5f60718293a4b5c6d7e8f900112233445", State: "merged", Base: root.DefaultBranch, Protected: true},
		},
	}
	board := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/"+root.Key+"/workflow" {
			t.Errorf("unexpected Dispatch request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(snapshot)
	}))
	t.Cleanup(board.Close)
	client := dispatch.New(board.URL, api.DaemonAPIVersion(), nil)

	var mu sync.Mutex
	var writes []string
	github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			mu.Lock()
			writes = append(writes, r.Method+" "+r.URL.Path)
			mu.Unlock()
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	t.Cleanup(github.Close)

	engine := workflow.New(records, workflow.Config{Project: root.Project, Repositories: testRepositories, Linger: time.Hour},
		quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, root.Project, quietLogger())
	work := &workflowRuntime{pool: pool, bootStore: trees, records: records, engine: engine, dispatch: client,
		dispatchProject: root.Project, projectID: "legion", log: quietLogger(), now: time.Now,
		tokens: outboxTokens{}, githubAPI: github.URL, issueReconcileWake: make(chan struct{}, 1)}
	queue, err := newTaskIssueQueue(work, client, func(ctx context.Context, _ dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	queue.lifecycleHandlers = admit.Handlers(records, root.Project, engine, admission)
	if err := queue.reconcile(ctx, intake.IssueHint{Issue: root.Key, Revision: revision, Reload: true}); err != nil {
		t.Fatalf("read the containing merge of %s: %v", root.Key, err)
	}

	told := writtenNotices(t, pool, root.Key, taskFinishedKind)
	if len(told) != 1 || told[0].TaskFinished == nil || told[0].TaskFinished.Task != task.ID || told[0].TaskFinished.Ended != "done" {
		t.Fatalf("the containing merge told the architect %+v, want the one notice that task %s is done", told, task.ID)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(writes) != 0 {
		t.Fatalf("the daemon wrote %q to GitHub when it read the containing merge, before the architect acted on its notice; "+
			"want no write: the architect closes the obsolete sibling pull request #%d", writes, sibling)
	}
}
