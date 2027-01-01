package daemon

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// taskReleaseBound is a release's bound that an unfinished task outlives.
const taskReleaseBound = time.Second

// releaseTaskLaunch is the open launch of the implementer's task, bound to its process.
func releaseTaskLaunch(token claim.Token, issue string) store.SavedTaskLaunch {
	row := store.SavedTaskLaunch{Claim: token, Session: "ses_implementer", ProcessGeneration: 1}
	row.Issue, row.Task, row.Attempt, row.Launch, row.TeamRun = issue, "build", "attempt-1", 1, "team-1"
	return row
}

// readTask is the task reconcile's reading of the launch's issue, Dispatch's attempt holding the report given.
func readTask(ends *taskEnds, row store.SavedTaskLaunch, receipt *report.Receipt) {
	ends.read(dispatch.WorkflowSnapshot{Issue: row.Issue,
		Attempts: []dispatch.WorkflowAttempt{{ID: row.Attempt, TaskKey: row.Task, TeamRun: row.TeamRun, Current: true, Report: receipt}}},
		[]store.SavedTaskLaunch{row})
}

func takenReport(row store.SavedTaskLaunch) *report.Receipt {
	return &report.Receipt{ID: "report-1", Issue: row.Issue, Run: row.Attempt, Launch: row.Launch, Session: row.Session, Status: report.Accepted}
}

// idleOnTask makes the implementer of the issue idle between turns, with its begun task's delivery.
func idleOnTask(t *testing.T, sup *supervisor, issue string) (*supervise.Machine, store.SavedTaskLaunch) {
	t.Helper()
	token := mustClaimToken(t, issue, claim.RoleImplementer)
	row := releaseTaskLaunch(token, issue)
	launch := row.TaskLaunch
	begun := time.Now().Add(-time.Hour)
	m, _, err := createPinnedForTest(t, sup, context.Background(), supervise.Claim{Token: token, Project: "legion", Tree: issue, Issue: issue,
		Role: claim.RoleImplementer, Generation: 1, Session: "ses_implementer", State: supervise.StateIdle, Locator: workingPane(token),
		Pending: &supervise.Delivery{ID: "delivery-build", TaskLaunch: &launch, Prompted: true, DeliveredAt: begun, ConfirmedAt: begun}})
	if err != nil {
		t.Fatal(err)
	}
	return m, row
}

func TestProjectReleaseWaitsWithNoBoundWhileAStartedAgentHasAnUnfinishedTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		end  func(t *testing.T, m *supervise.Machine, ends *taskEnds, row store.SavedTaskLaunch)
	}{
		{
			name: "until Dispatch takes the task's report",
			end: func(_ *testing.T, _ *supervise.Machine, ends *taskEnds, row store.SavedTaskLaunch) {
				readTask(ends, row, takenReport(row))
			},
		},
		{
			name: "until the agent exits",
			end: func(t *testing.T, m *supervise.Machine, _ *taskEnds, row store.SavedTaskLaunch) {
				if err := m.Handle(context.Background(), supervise.RequestExit{Claim: row.Claim, Generation: row.ProcessGeneration,
					Session: row.Session, Reason: "the agent ended"}); err != nil {
					t.Fatalf("report the implementer's exit: %v", err)
				}
				m.Wait()
			},
		},
		{
			name: "until a person stops the agent",
			end: func(t *testing.T, m *supervise.Machine, _ *taskEnds, row store.SavedTaskLaunch) {
				if err := m.Handle(context.Background(), supervise.RequestStop{Claim: row.Claim, By: supervise.AskedByOperator, Asked: true}); err != nil {
					t.Fatalf("stop the implementer: %v", err)
				}
				m.Wait()
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			const issue = "LEGION-210"
			sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
			m, row := idleOnTask(t, sup, issue)
			ends := &taskEnds{}
			readTask(ends, row, nil)
			rel := releaseOver(t, sup, issue, taskReleaseBound, func(r *projectReleaser) { r.taskEnds = ends })

			past := time.Until(rel.boundAt) + 2*time.Second
			if testwait.Holds(past, testwait.Poll, func() bool {
				return len(rel.deleted()) != 0 || rel.records.finishWrites() != 0
			}) {
				t.Fatalf("the release deleted the pods of %v and wrote its finish %d times with its bound %s passed, while the implementer's task was unfinished; want the pod held with no bound",
					rel.deleted(), rel.records.finishWrites(), rel.boundAt.Format(time.RFC3339Nano))
			}

			tc.end(t, m, ends, row)
			result, _ := rel.finished(t)
			line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, "legion-legion-"+strings.ToLower(issue))
			if line.Outcome != api.ReleaseDeleted || len(line.Asked) != 0 {
				t.Errorf("the pod's line is %s, want it deleted with nobody asked", lineJSON(line))
			}
			if deleted := rel.deleted(); !slices.Equal(deleted, []string{issue}) {
				t.Errorf("the release deleted the pods of %v, want %s's", deleted, issue)
			}
			rel.readNoWorkspace(t)
		})
	}
}

func TestProjectReleaseTakesThePodOfAnIdleAgentWhoseReportDispatchTook(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-211"
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	_, row := idleOnTask(t, sup, issue)
	ends := &taskEnds{}
	readTask(ends, row, takenReport(row))
	rel := releaseOver(t, sup, issue, time.Minute, func(r *projectReleaser) { r.taskEnds = ends })

	result, at := rel.finished(t)
	if !at.Before(rel.boundAt) {
		t.Errorf("the release finished at %s, at or after its bound %s, want it finished at once: the idle agent's report was taken",
			at.Format(time.RFC3339Nano), rel.boundAt.Format(time.RFC3339Nano))
	}
	line := releaseLine(t, api.ProjectReleaseResponse{Result: result}, "legion-legion-"+strings.ToLower(issue))
	if line.Outcome != api.ReleaseDeleted || len(line.Asked) != 0 {
		t.Errorf("the pod's line is %s, want it deleted with nobody asked", lineJSON(line))
	}
	if deleted := rel.deleted(); !slices.Equal(deleted, []string{issue}) {
		t.Errorf("the release deleted the pods of %v, want %s's", deleted, issue)
	}
}
