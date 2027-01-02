package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestTheRosterStartsTheOriginalTaskLaunchWhenIssueHistoryReturns(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const task, issue = "build", custodyTestIssue
	const localSeq, revision = 3, 8
	const unavailable = "stored events unavailable"
	definition := dispatch.WorkflowTask{ID: task, Role: "implementer", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
	r := newPacedLaunchRig(t, definition, func(snapshot *dispatch.WorkflowSnapshot) {
		snapshot.Revision = revision
		snapshot.Admission.Eligible = true
		snapshot.Plan = &dispatch.WorkflowPlan{ID: pacedLaunchPlan, Generation: 1, Source: "owner", Tasks: []dispatch.WorkflowTask{definition}}
		snapshot.Attempts[0].PlanID = pacedLaunchPlan
		snapshot.PullRequests = openPullAt(pacedLaunchHead)
	})
	if _, err := r.st.Pool().Exec(ctx, `update issues set last_dispatch_seq = $2, handed_over = true,
		repo = $3, github_repo = $3, default_branch = 'main' where key = $1`, issue, localSeq, pacedLaunchRepo); err != nil {
		t.Fatal(err)
	}
	if err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return record.NewStore().PutSlot(ctx, tx, record.Slot{Issue: issue, Index: 0, AdmittedAt: time.Now().UTC()})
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
	placement := report.Placement{Workspace: "issue", PlaceKey: issue, Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull, Revision: pacedLaunchHead}
	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: key.Launch, BindingID: binding.BindingID, Placement: &placement, ReportWriteRoute: report.DurableWriteRoute}}

	events := make([]json.RawMessage, revision)
	for i := range events {
		events[i] = issueEvent(issue, int64(i+1), "workflow.task.changed", dispatch.Actor{Kind: "user", ID: "operator"}, nil)
	}
	history := &nativeRecoveryBoard{nativeStopBoard: &nativeStopBoard{}, snapshot: snapshot, log: map[string][]json.RawMessage{issue: events},
		pageErr: &dispatch.Error{Status: http.StatusServiceUnavailable, Message: unavailable}}
	r.dispatch.Client = history
	q := r.w.taskIssues
	q.apply = func(ctx context.Context, read dispatch.WorkflowSnapshot) error {
		err := r.w.applyTaskSnapshot(ctx, read, r.dispatch, nil)
		r.applied <- struct{}{}
		return err
	}

	q.offerRosterIssue(ctx, issue, revision)
	testwait.Eventually(t, "the failed roster read to owe a timed retry", q.owesRetry)
	if got := len(r.rt.CallsOf("Spawn")); got != 0 {
		t.Fatalf("started %d workers while issue history was unavailable", got)
	}
	if got := readIssue(t, r.st.Pool(), issue); got.LastDispatchSeq != localSeq || got.StoppedBy != "" {
		t.Fatalf("the failed read consumed a lifecycle fact: cursor %d, Stop %q", got.LastDispatchSeq, got.StoppedBy)
	}
	if warnings := loggedLines(t, r.logs.String(), unavailable); len(warnings) != 1 || warnings[0]["level"] != "WARN" || warnings[0]["issue"] != issue {
		t.Fatalf("the roster retry did not follow this issue's unavailable history: %+v", warnings)
	}

	history.pageErr = nil
	r.nextPacedRead(0)
	started, found, err := r.st.LatestTaskLaunch(ctx, issue, task, attempt.ID)
	if err != nil || !found || started.TaskLaunch != key || started.BindingID != binding.BindingID || started.ProcessGeneration == 0 {
		t.Fatalf("paced retry lost its original launch: %+v, found %t, error %v", started, found, err)
	}
	if got := len(r.rt.CallsOf("Spawn")); got != 1 || r.dispatch.asked() != 2 || q.owesRetry() {
		t.Fatalf("after issue history returned: %d starts, %d confirmations, owes retry %t", got, r.dispatch.asked(), q.owesRetry())
	}
}
