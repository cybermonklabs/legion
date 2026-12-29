package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func deliveredSnapshot(issue string, edit func(*dispatch.WorkflowSnapshot)) dispatch.WorkflowSnapshot {
	snapshot := dispatch.WorkflowSnapshot{
		Issue: issue, Project: "LEGION", Revision: 9, Open: true, Status: "in_progress", Labeled: true,
		Plan: &dispatch.WorkflowPlan{ID: "plan-1", Generation: 1, Source: "default", Tasks: []dispatch.WorkflowTask{
			{ID: "implement", Role: "implementer", Type: "implementation"}, {ID: "review", Role: "reviewer", Type: "review", Attests: []string{"implement"}},
		}},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: "implement", Key: "implement", Attempt: "a1"}, {ID: "review", Key: "review", Attempt: "a2"}},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: "a1", Task: "implement", TaskKey: "implement", Current: true, Delivered: true},
			{ID: "a2", Task: "review", TaskKey: "review", Current: true, PassStands: true},
		},
		PullRequests: []dispatch.WorkflowPull{{Repository: "acme/widgets", Number: 42, Head: strings.Repeat("a", 40),
			Merge: strings.Repeat("b", 40), State: "merged", Base: "main", Protected: true}},
		Checks: []dispatch.WorkflowCheckSet{{Repository: "acme/widgets", Head: strings.Repeat("b", 40), Serial: 3, Current: true,
			Checks: []dispatch.WorkflowCheck{{ID: "unit", State: "yes", Cursor: 7}}}},
	}
	if edit != nil {
		edit(&snapshot)
	}
	return snapshot
}

func TestASnapshotOfADeliveredIssueAsksOneClose(t *testing.T) {
	t.Parallel()
	pending := func(s *dispatch.WorkflowSnapshot) {
		s.Checks[0].Checks[0].State, s.Checks[0].Checks[0].Cursor = "unknown", 0
	}
	unprotected := func(s *dispatch.WorkflowSnapshot) { s.PullRequests[0].Protected = false }
	failed := func(s *dispatch.WorkflowSnapshot) { s.Checks[0].Checks[0].State = "no" }
	joined := func(ready bool) func(*dispatch.WorkflowSnapshot) {
		return func(s *dispatch.WorkflowSnapshot) {
			s.Status = "backlog"
			s.PullRequests[0].Protected = false
			s.Plan.Tasks[0].Merges = new(true)
			s.Tasks[0].DeliveryReady = &ready
			s.Attempts[0].Report = &report.Receipt{Facts: report.Facts{
				PullRequest: &report.ResultPullRequest{Repository: s.PullRequests[0].Repository, Number: s.PullRequests[0].Number},
			}}
		}
	}
	released := func(s *dispatch.WorkflowSnapshot) {
		joined(true)(s)
		s.Tasks[0].Attempt = ""
		s.Attempts[0].Current, s.Attempts[0].PassStands = false, true
	}
	withRetros := func(authoredPassed bool) func(*dispatch.WorkflowSnapshot) {
		return func(s *dispatch.WorkflowSnapshot) {
			joined(true)(s)
			s.Plan.Tasks = append(s.Plan.Tasks, dispatch.WorkflowTask{ID: "retrospective", Role: "retro"})
			const generated = "generated/retro/1/implement"
			authored := dispatch.WorkflowTaskSlot{ID: "retrospective", Key: "default/retrospective", Role: "retro", Ready: true}
			if authoredPassed {
				authored.Attempt, authored.Ready = "a3", false
				s.Attempts = append(s.Attempts, dispatch.WorkflowAttempt{
					ID: authored.Attempt, Task: authored.ID, TaskKey: authored.Key, Current: true, PassStands: true,
				})
			}
			s.Tasks = append(s.Tasks, authored, dispatch.WorkflowTaskSlot{
				ID: generated, Key: generated, Role: "retro", Serves: new("implement"),
				MergeOccurrence: new("f96be9a2-de19-50eb-aa36-7c5cfdc75e95"), Ready: true,
			})
		}
	}
	for _, tc := range []struct {
		name      string
		snapshots []func(*dispatch.WorkflowSnapshot)
		refused   int
		rows      []int
		status    string
		hidden    bool
	}{
		{name: "a protected delivery whose checks passed, read twice", snapshots: []func(*dispatch.WorkflowSnapshot){nil, nil}, refused: -1, rows: []int{1, 1}},
		{name: "an ordinary pull stays open until merged", snapshots: []func(*dispatch.WorkflowSnapshot){
			func(s *dispatch.WorkflowSnapshot) { s.PullRequests[0].State = "open" }, nil, nil,
		}, refused: -1, rows: []int{0, 1, 1}},
		{name: "a pull hidden from the project stays open until merged", hidden: true, snapshots: []func(*dispatch.WorkflowSnapshot){
			func(s *dispatch.WorkflowSnapshot) { s.PullRequests[0].State = "open" }, nil, nil,
		}, refused: -1, rows: []int{0, 1, 1}},
		{name: "a hidden pull closed without merging does not close the issue", hidden: true, snapshots: []func(*dispatch.WorkflowSnapshot){
			func(s *dispatch.WorkflowSnapshot) { s.PullRequests[0].State = "closed" },
		}, refused: -1, rows: []int{0}},
		{name: "an unprotected delivery", snapshots: []func(*dispatch.WorkflowSnapshot){unprotected}, refused: -1, rows: []int{0}},
		{name: "Backlog waits for the joined terminal's delivery", snapshots: []func(*dispatch.WorkflowSnapshot){joined(false), joined(true), joined(true)},
			refused: -1, rows: []int{0, 1, 1}, status: "backlog"},
		{name: "Backlog waits for the authored retro while the generated retro stays ready on replay",
			snapshots: []func(*dispatch.WorkflowSnapshot){withRetros(false), withRetros(true), withRetros(true)},
			refused:   -1, rows: []int{0, 1, 1}, status: "backlog"},
		{name: "Backlog uses the selected result after custody ends", snapshots: []func(*dispatch.WorkflowSnapshot){released}, refused: -1, rows: []int{1}, status: "backlog"},
		{name: "Backlog refuses ambiguous released results", snapshots: []func(*dispatch.WorkflowSnapshot){
			func(s *dispatch.WorkflowSnapshot) {
				released(s)
				other := s.Attempts[0]
				other.ID = "earlier-result"
				s.Attempts = append(s.Attempts, other)
			},
		}, refused: -1, rows: []int{0}, status: "backlog"},
		{name: "Backlog does not use another pull's selected delivery", snapshots: []func(*dispatch.WorkflowSnapshot){
			func(s *dispatch.WorkflowSnapshot) {
				joined(true)(s)
				s.Attempts[0].Report.PullRequest.Number++
			},
		}, refused: -1, rows: []int{0}, status: "backlog"},
		{name: "a failed check", snapshots: []func(*dispatch.WorkflowSnapshot){failed}, refused: -1, rows: []int{0}},
		{name: "a pending check, then its pass", snapshots: []func(*dispatch.WorkflowSnapshot){pending, nil}, refused: -1, rows: []int{0, 1}},
		{name: "a refused close, then the next passing read", snapshots: []func(*dispatch.WorkflowSnapshot){nil, nil}, refused: 0, rows: []int{1, 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := openOutboxStore(t, isolatedOutboxPool(t))
			pool := st.Pool()
			issue := "LEGION-7"
			var mu sync.Mutex
			current := deliveredSnapshot(issue, nil)
			s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/issues/"+issue+"/workflow" {
					http.NotFound(w, r)
					return
				}
				mu.Lock()
				defer mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(current)
			}))
			t.Cleanup(s.Close)
			client := dispatch.New(s.URL, 1, s.Client().Transport)
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			w := &workflowRuntime{bootStore: st, pool: pool, records: records, engine: engine, dispatch: client, dispatchProject: "LEGION",
				projectID: "legion", log: quietLogger(), now: time.Now, issueReconcileWake: make(chan struct{}, 1)}
			queue, err := newTaskIssueQueue(w, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot, _ intake.IssueHint) error {
				if len(snapshot.PullRequests) != 1 || snapshot.PullRequests[0].HiddenFromProject != tc.hidden {
					return fmt.Errorf("workflow pull after HTTP decode = %+v, want one pull with hidden_from_project=%t", snapshot.PullRequests, tc.hidden)
				}
				return w.applyTaskSnapshot(ctx, snapshot, client, nil)
			})
			if err != nil {
				t.Fatal(err)
			}
			queue.prepare = w.prepareTaskWorkflow
			for at, edit := range tc.snapshots {
				mu.Lock()
				current = deliveredSnapshot(issue, edit)
				current.PullRequests[0].HiddenFromProject = tc.hidden
				mu.Unlock()
				done := make(chan error, 1)
				if !queue.offer(t.Context(), intake.IssueHint{Issue: issue, Revision: 9, Reload: true}, func(err error) { done <- err }) {
					t.Fatalf("the queue refused read %d", at)
				}
				if err := testwait.ReceiveWithin(t, taskCutoverObservation, "the reconcile of the snapshot", "the queue must apply each offered read", done); err != nil {
					t.Fatalf("read %d: %v", at, err)
				}
				if rows := statusRowsOf(t, pool, issue); rows != tc.rows[at] {
					t.Fatalf("status rows after read %d = %d, want %d", at, rows, tc.rows[at])
				}
				if tc.rows[at] == 1 {
					status := tc.status
					if status == "" {
						status = "in_progress"
					}
					wantsOneCloseRow(t, pool, issue, status)
				}
				if at == tc.refused {
					finishRowsOf(t, pool, issue)
				}
			}
		})
	}
}
