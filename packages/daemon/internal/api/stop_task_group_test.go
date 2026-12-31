package api

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

type stopTaskDispatch struct {
	*statusRecorder
	mu     sync.Mutex
	closed []string
}

func (d *stopTaskDispatch) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	return dispatch.WorkflowSnapshot{Issue: issue, Project: testDispatchProject, Plan: &dispatch.WorkflowPlan{ID: "plan-" + issue},
		Tasks: []dispatch.WorkflowTaskSlot{{ID: "default", Key: issue + "/default", ReleaseRequired: true}}}, nil
}

func (d *stopTaskDispatch) CloseTaskRelease(_ context.Context, _, task string, _ dispatch.TaskReleaseClose) (dispatch.TaskRelease, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.closed = append(d.closed, task)
	at := time.Now().UTC()
	return dispatch.TaskRelease{Task: task, ReleaseID: "release-" + task, ClosedAt: &at}, nil
}

func (d *stopTaskDispatch) closedTasks() []string {
	d.mu.Lock()
	defer d.mu.Unlock()
	return slices.Clone(d.closed)
}

func (d *stopTaskDispatch) TakeTask(context.Context, string, string, dispatch.TaskTake) (dispatch.TaskGrant, error) {
	return dispatch.TaskGrant{}, errors.New("a stop takes no task")
}

func (d *stopTaskDispatch) ConfirmTaskLaunch(context.Context, string, string, uint64, report.Binding) (report.Confirmation, error) {
	return report.Confirmation{}, errors.New("a stop confirms no launch")
}

func (d *stopTaskDispatch) TaskLaunchEligible(context.Context, claim.TaskLaunch, string, claim.TaskLaunchProof) (bool, error) {
	return false, errors.New("a stop checks no launch")
}

func (d *stopTaskDispatch) OpenTaskRelease(context.Context, string, string, dispatch.TaskReleaseOpen) (dispatch.TaskRelease, error) {
	return dispatch.TaskRelease{}, errors.New("a stop opens no release")
}

func TestStopTaskOfAnIssueThatRunsTheDefaultStepsClosesNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		group   config.PlanGroup
		refused bool
	}{
		{name: "default", group: config.PlanGroupDefault, refused: true},
		{name: "owner", group: config.PlanGroupOwner},
		{name: "owner-alone", group: config.PlanGroupOwnerAlone},
		{name: "no experiment"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &stopTaskDispatch{}
			h, facts, _ := planHarness(t, func(o *Options) {
				fake.statusRecorder = o.Dispatch.(*statusRecorder)
				o.Dispatch = fake
			})
			const issue = "LEGION-208"
			drawn := time.Now().UTC()
			group := record.Assignment{Experiment: "planning", Unit: "issue", Variant: "b", Mode: "on", DrawnAt: &drawn, Plan: string(tc.group)}
			if tc.group != "" {
				if err := store.Transact(t.Context(), h.store.Pool(), func(ctx context.Context, tx pgx.Tx) error {
					written, err := record.NewStore().PutAssignments(ctx, tx, issue, []record.Assignment{group})
					if err == nil && written != 1 {
						err = errors.New("the assignment was not written")
					}
					return err
				}); err != nil {
					t.Fatalf("draw %s into the %s group: %v", issue, tc.group, err)
				}
			}
			architect := newLiveClaim(t, h, issue, claim.RoleArchitect)
			stopped := stopTask(h, architect.grant(t), issue, "default")
			if tc.refused {
				refusal := intake.TaskNotStopped(issue, group)
				if !strings.Contains(refusal.Message, "variant b of the experiment planning") {
					t.Fatalf("the expected refusal %q does not name the drawn variant", refusal.Message)
				}
				refusedSaying(t, stopped, http.StatusConflict, "PLAN_NOT_TAKEN", refusal.Message)
				if closed := fake.closedTasks(); len(closed) != 0 {
					t.Fatalf("the refused stop closed the releases of %v in Dispatch, want none", closed)
				}
			} else {
				if stopped.Code != http.StatusOK || strings.TrimSpace(stopped.Body.String()) != `{}` {
					t.Fatalf("stop of task default = %d %s, want 200 {}", stopped.Code, stopped.Body)
				}
				if closed := fake.closedTasks(); !slices.Equal(closed, []string{issue + "/default"}) {
					t.Fatalf("Dispatch closed the releases of %v, want only %s/default", closed, issue)
				}
			}
			if got := facts.recorded(); len(got) != 0 {
				t.Fatalf("the stop of a Dispatch task recorded the facts %#v, want none", got)
			}
		})
	}
}
