package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

type taskHistoryRecoveryDispatch struct {
	*pacedLaunchDispatch
	history *nativeRecoveryBoard
}

func (d taskHistoryRecoveryDispatch) EventsPage(ctx context.Context, issue string, after int64) (dispatch.EventPage, error) {
	return d.history.EventsPage(ctx, issue, after)
}

func (d taskHistoryRecoveryDispatch) IssueRow(ctx context.Context, issue string) (dispatch.Issue, error) {
	return d.history.IssueRow(ctx, issue)
}

func (d taskHistoryRecoveryDispatch) EventsAfter(ctx context.Context, issue string, after int64) ([]json.RawMessage, error) {
	page, err := d.history.EventsPage(ctx, issue, after)
	return page.Events, err
}

func (d taskHistoryRecoveryDispatch) IssueEvent(ctx context.Context, issue string, id int64) (json.RawMessage, bool, error) {
	return storedEvent(d.history.log[issue], issue, id)
}

func (d taskHistoryRecoveryDispatch) ListChildren(ctx context.Context, issue string) ([]dispatch.IssueSummary, error) {
	return d.history.ListChildren(ctx, issue)
}

func TestTheRosterRecoversAConfirmedTaskLaunchWhileIssueHistoryIsUnavailable(t *testing.T) {
	for _, tc := range []struct {
		name     string
		outage   bool
		stopped  bool
		replaced bool
		wantRuns int
	}{
		{name: "history available", wantRuns: 1},
		{name: "history unavailable", outage: true, wantRuns: 1},
		{name: "an intervening stop with history unavailable", outage: true, stopped: true},
		{name: "a replaced binding with history unavailable", outage: true, replaced: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			const task, issue = "build", custodyTestIssue
			const recorded, shown = 3, 8
			definition := dispatch.WorkflowTask{ID: task, Role: "implementer", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
			r := newPacedLaunchRig(t, definition, func(snapshot *dispatch.WorkflowSnapshot) {
				snapshot.Revision = shown
				snapshot.Admission.Eligible = true
				snapshot.Plan = &dispatch.WorkflowPlan{ID: pacedLaunchPlan, Generation: 1, Source: "owner", Tasks: []dispatch.WorkflowTask{definition}}
				snapshot.Attempts[0].PlanID = pacedLaunchPlan
				snapshot.PullRequests = openPullAt(pacedLaunchHead)
			})
			if _, err := r.st.Pool().Exec(ctx, `update issues set last_dispatch_seq = $2, handed_over = true,
				repo = $3, github_repo = $3, default_branch = 'main' where key = $1`, issue, recorded, pacedLaunchRepo); err != nil {
				t.Fatal(err)
			}
			records := record.NewStore()
			if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
				return records.PutSlot(ctx, tx, record.Slot{Issue: issue, Index: 0, AdmittedAt: time.Now().UTC()})
			}); err != nil {
				t.Fatal(err)
			}
			snapshot := r.dispatch.snapshot
			attempt := snapshot.Attempts[0]
			worker, err := claim.AgentToken(r.project, issue, claim.Agent(taskSlotName(taskAgentKey(*snapshot, attempt))))
			if err != nil {
				t.Fatal(err)
			}
			key := claim.TaskLaunch{Issue: issue, Task: task, Attempt: attempt.ID, Launch: 1}
			binding, err := r.st.ReserveTaskLaunch(ctx, key, attempt.TeamRun, worker)
			if err != nil {
				t.Fatal(err)
			}
			confirmed := report.Placement{Workspace: "issue", PlaceKey: issue, Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull, Revision: pacedLaunchHead}
			snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: key.Launch, BindingID: binding.BindingID, Placement: &confirmed, ReportWriteRoute: report.DurableWriteRoute}}
			if tc.replaced {
				snapshot.Attempts[0].Launches[0].BindingID = pacedLaunchPlan
			}
			person := dispatch.Actor{Kind: "user", ID: "operator"}
			events := make([]json.RawMessage, shown)
			for i := range events {
				events[i] = issueEvent(issue, int64(i+1), "workflow.task.changed", person, nil)
			}
			if tc.stopped {
				events[4] = nativeStatusMove(issue, 5, person, "backlog", nil)
				events[5] = nativeStatusMove(issue, 6, person, "in_progress", nil)
			}
			history := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{}, snapshot: snapshot, log: map[string][]json.RawMessage{issue: events}}
			unavailable := &dispatch.Error{Status: http.StatusServiceUnavailable, Message: "stored events unavailable"}
			if tc.outage {
				history.pageErr = unavailable
			}
			r.dispatch.refuse = func(sent report.Binding) error {
				if sent.BindingID != binding.BindingID || sent.TeamRun != binding.TeamRun || sent.ReadinessRevision != pacedLaunchRevision {
					t.Errorf("authorization received a different binding: %+v", sent)
					return staleLaunch
				}
				if tc.stopped {
					return staleLaunch
				}
				return nil
			}
			client := taskHistoryRecoveryDispatch{pacedLaunchDispatch: r.dispatch, history: history}
			q := r.w.taskIssues
			r.w.dispatch = client
			q.apply = func(ctx context.Context, read dispatch.WorkflowSnapshot) error {
				return r.w.applyTaskSnapshot(ctx, read, client, nil)
			}
			q.lifecycleHandlers = []intake.Handler{workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories}, quietLogger(), workflowtest.Core)}
			read := intake.IssueHint{Issue: issue, Reload: true}
			err = q.reconcile(ctx, read)
			if !tc.outage && err != nil || tc.outage && !errors.Is(err, unavailable) {
				t.Fatalf("roster read at %d answered %v, history unavailable %t", shown, err, tc.outage)
			}
			if got := len(r.rt.CallsOf("Spawn")); got != tc.wantRuns {
				t.Errorf("worker starts with snapshot %d, durable binding %s, and issue cursor %d = %d, want %d", shown, binding.BindingID, recorded, got, tc.wantRuns)
			}
			wantConfirmations := 2
			switch {
			case tc.replaced:
				wantConfirmations = 0
			case tc.stopped:
				wantConfirmations = 1
			}
			if asked := r.dispatch.asked(); asked != wantConfirmations {
				t.Errorf("checked launch confirmation %d times, want %d", asked, wantConfirmations)
			}
			if tc.wantRuns == 1 {
				launched, found, err := r.st.LatestTaskLaunch(ctx, issue, task, attempt.ID)
				if err != nil || !found || launched.TaskLaunch != key || launched.BindingID != binding.BindingID || launched.ProcessGeneration == 0 {
					t.Errorf("started worker lost its original binding: %+v, found %t, error %v", launched, found, err)
				}
			}
			if got := readIssue(t, r.st.Pool(), issue); got.LastDispatchSeq != recorded || got.StoppedBy != "" {
				t.Fatalf("roster read consumed lifecycle facts: cursor %d, holder %q", got.LastDispatchSeq, got.StoppedBy)
			}
			if tc.stopped {
				history.pageErr = nil
				q.apply = func(ctx context.Context, _ dispatch.WorkflowSnapshot) error {
					allowed, err := r.w.taskLaunchAllowed(ctx, issue)
					if allowed {
						t.Error("the recorded Stop still allowed task launches")
					}
					return err
				}
				if err := q.reconcile(ctx, read); err != nil {
					t.Fatal(err)
				}
				if got := readIssue(t, r.st.Pool(), issue); got.StopSeq != 5 || got.StoppedBy != issue {
					t.Fatalf("history retry left cursor %d, Stop %d and holder %q, want Stop 5 by %s", got.LastDispatchSeq, got.StopSeq, got.StoppedBy, issue)
				}
				if got := len(r.rt.CallsOf("Spawn")); got != 0 {
					t.Errorf("history retry started %d workers for the stopped attempt", got)
				}
			}
		})
	}
}
