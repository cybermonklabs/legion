package daemon

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type settledCloseWorkflow struct{ *dispatch.HTTPClient }

func (c settledCloseWorkflow) WorkflowSnapshot(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
	issue, err := c.IssueRow(ctx, key)
	if err != nil {
		return dispatch.WorkflowSnapshot{}, err
	}
	snapshot := settledTaskSnapshot("LEGION", issue.Key)
	snapshot.Open, snapshot.Status, snapshot.Revision = issue.Status != "done", issue.Status, issue.LastSeq
	return snapshot, nil
}

func TestAControllerTickRetriesASettledCloseWithoutAnIssueEvent(t *testing.T) {
	t.Parallel()
	const project, pending = "LEGION", "CLOSE_CHECK_PENDING"
	ctx := t.Context()
	board := startScratchDispatchOn(t, scratchDispatchOptions{})
	setGates := func(steps ...string) {
		t.Helper()
		dispatchCall(t, board.base, http.MethodPatch, "/api/v2/projects/"+project,
			map[string]any{"gated_steps": append([]string{}, steps...)}, nil)
	}
	issue := createScratchDispatchIssue(t, board.base, "legion")
	setGates()

	client := settledCloseWorkflow{dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, project, nil))}
	closes := scratchCloses(t, board.base)
	var requests []dispatch.CloseRequest
	st := openOutboxStore(t, isolatedOutboxPool(t))
	records := record.NewStore()
	work := &workflowRuntime{pool: st.Pool(), bootStore: st, records: records, dispatch: client, dispatchProject: project,
		admission: admit.New(records, workflow.New(records, workflow.Config{Project: project, Repositories: testRepositories}, quietLogger(), workflowtest.Core), 1, project, quietLogger()),
		log:       quietLogger(), requestClose: func(ctx context.Context, key string, request dispatch.CloseRequest) (dispatch.CloseRecord, error) {
			requests = append(requests, request)
			return closes.request(ctx, key, request)
		}}
	queue, err := newTaskIssueQueue(work, client, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
		return work.applyTaskSnapshot(ctx, snapshot, client, nil)
	})
	if err != nil {
		t.Fatal(err)
	}
	work.taskIssues = queue
	refuse := func(t *testing.T, issue, repository string, repositoryID int) int64 {
		t.Helper()
		setDispatchStatus(t, board.base, issue, "in_progress")
		recordScratchProtectedMergesIn(t, board.database, repository, repositoryID, scratchProtectedMerge{issue: issue})
		(&personHandoverRig{t: t, baseURL: board.base}).uploadDocument(issue, "verification.md",
			":::check{#merge-smoke when=\"after_merge\"}\nThe protected merge serves the new response.\n:::\n")
		before, err := client.IssueRow(ctx, issue)
		if err != nil {
			t.Fatal(err)
		}
		count := len(closes.answers)
		if err := queue.reconcile(ctx, intake.IssueHint{Issue: issue, Revision: before.LastSeq, Reload: true}); err != nil {
			t.Fatalf("reconcile the already finished issue: %v", err)
		}
		if !slices.Equal(closes.answers[count:], []string{pending}) {
			t.Fatalf("the first close answered %q, want one %s", closes.answers[count:], pending)
		}
		return before.LastSeq
	}
	before := refuse(t, issue, "acme/widgets", 1)

	now := time.Now()
	tick := func(t *testing.T, issue string, n int) {
		t.Helper()
		work.applyControllerTick(ctx, now.Add(time.Duration(n)*time.Hour))
		select {
		case <-queue.roster:
			if err := queue.readRoster(ctx); err != nil {
				t.Fatalf("run the roster requested by tick %d: %v", n, err)
			}
		default:
		}
		ended := make(chan error, 1)
		accepted, err := queue.engine.Offer(ctx, engine.Task{Name: "wait for the tick's issue work",
			Keys: []engine.Key{engine.Issue(issue)}, Root: engine.NoTree(), Open: func(context.Context) error { return nil },
		}, func(_ engine.Done, err error) { ended <- err })
		if err != nil || !accepted {
			t.Fatalf("flush the issue queue after tick %d: accepted %t, %v", n, accepted, err)
		}
		if err := testwait.Receive(t, "the issue's tick work to end", ended); err != nil {
			t.Fatal(err)
		}
		if queue.owesRetry() || len(queue.roster) != 0 {
			t.Fatalf("tick %d left an immediate reconcile wake after the issue's work ended", n)
		}
	}
	for n := 1; n <= 2; n++ {
		tick(t, issue, n)
		if len(closes.answers) != n+1 || closes.answers[len(closes.answers)-1] != pending {
			t.Errorf("tick %d while the check is pending left close answers %q, want one more %s", n, closes.answers, pending)
		}
		if work.owesIssueReconcile() {
			t.Fatalf("tick %d asked for another admission pass after the close refusal", n)
		}
	}

	setGates("criteria")
	if events, err := client.EventsAfter(ctx, issue, before); err != nil || len(events) != 0 {
		t.Fatalf("the person changed the project's gated steps and the issue recorded events %s, %v; want none", events, err)
	}
	tick(t, issue, 3)
	after, err := client.IssueRow(ctx, issue)
	if err != nil || after.Status != "done" {
		replay, replayErr := closes.ask(ctx, issue, requests[0])
		t.Fatalf("after the project's change and the next tick, status is %q and close answers are %q (%v), want done; a manual repeat answered %q (%v)",
			after.Status, closes.answers, err, replay.Outcome, replayErr)
	}
	tick(t, issue, 4)
	if !slices.Equal(closes.answers, []string{pending, pending, pending, "closed"}) {
		t.Fatalf("close answers after four ticks = %q, want three refusals and one close", closes.answers)
	}
	for _, request := range requests[1:] {
		if request != requests[0] {
			t.Fatalf("the tick sent a different request: %+v, first was %+v", request, requests[0])
		}
	}

	for n, tc := range []struct {
		name, status string
	}{
		{name: "closed meanwhile", status: "done"},
		{name: "stopped", status: "backlog"},
		{name: "reopened", status: "todo"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			setGates()
			changed := createBlockersIssue(t, board.base, project, tc.name, "", nil)
			before := refuse(t, changed, fmt.Sprintf("acme/widgets-%d", n+2), n+2)
			if tc.status == "backlog" {
				setDispatchStatus(t, board.base, changed, tc.status)
			} else {
				setGates("criteria")
				closed, err := closes.ask(ctx, changed, requests[len(requests)-1])
				if err != nil || closed.Outcome != "closed" {
					t.Fatalf("close the issue before the tick: outcome %q, %v", closed.Outcome, err)
				}
				if tc.status == "todo" {
					setDispatchStatus(t, board.base, changed, tc.status)
				}
			}
			row, err := client.IssueRow(ctx, changed)
			if err != nil || row.Status != tc.status || row.LastSeq <= before {
				t.Fatalf("the issue moved to %q, read status %q at revision %d after %d (%v)",
					tc.status, row.Status, row.LastSeq, before, err)
			}
			count := len(closes.answers)
			tick(t, changed, n+5)
			if len(closes.answers) != count {
				t.Fatalf("the tick sent %d new closes for an issue in %q, want none", len(closes.answers)-count, tc.status)
			}
		})
	}
}
