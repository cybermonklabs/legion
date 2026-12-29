package daemon

import (
	"context"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func setIssueCINotices(issue *taskgraph.Issue, snapshot dispatch.WorkflowSnapshot) {
	issue.MergeOrRetroHolds = slices.ContainsFunc(snapshot.Attempts, func(attempt dispatch.WorkflowAttempt) bool {
		role := claim.Role(attempt.Definition.Role)
		return attempt.Current && attempt.Report == nil && len(attempt.Launches) != 0 &&
			!attempt.Launches[len(attempt.Launches)-1].Retired && (role == claim.RoleMerger || role == claim.RoleRetro)
	})
	for _, pull := range snapshot.PullRequests {
		if pull.State != "open" {
			continue
		}
		for _, set := range snapshot.Checks {
			if !set.Current || set.Head != pull.Head || !strings.EqualFold(set.Repository, pull.Repository) {
				continue
			}
			for _, check := range set.Checks {
				if check.Cursor == 0 || !workflow.CIFailed(check.State, check.Reason, check.CI) ||
					hasBoundCIObservation(snapshot, pull, check.ID) {
					continue
				}
				issue.CINotices = append(issue.CINotices, taskgraph.CINotice{
					Repository: pull.Repository, Number: pull.Number, Head: pull.Head, Check: check.ID,
				})
			}
		}
	}
}

func hasBoundCIObservation(snapshot dispatch.WorkflowSnapshot, pull dispatch.WorkflowPull, check string) bool {
	if slices.ContainsFunc(snapshot.CIObservations, func(observed report.TaskCIObservation) bool {
		failure := observed.Failure
		if failure.Head != pull.Head || failure.Number != pull.Number || !strings.EqualFold(failure.Repository, pull.Repository) ||
			!slices.Contains(failure.Checks, check) {
			return false
		}
		a, found := taskAttemptOf(snapshot, observed.Attempt)
		return found && a.Report == nil && len(a.Launches) != 0
	}) {
		return true
	}
	return slices.ContainsFunc(snapshot.CIFailures, func(failure dispatch.WorkflowCIFailure) bool {
		return failure.Check == check && failure.Head == pull.Head && strings.EqualFold(failure.Repository, pull.Repository)
	})
}

func (w *workflowRuntime) applyTaskCINotice(ctx context.Context, snapshot dispatch.WorkflowSnapshot, action taskgraph.Action) error {
	if action.Notice == nil {
		return w.notifyTaskCI(ctx, snapshot, action.Attempt)
	}
	role, notice := claim.Role(action.Role), action.Notice
	pull := dispatch.WorkflowPull{Repository: notice.Repository, Number: notice.Number, Head: notice.Head}
	var worker claim.Token
	if w.bootStore != nil {
		for _, attempt := range snapshot.Attempts {
			if !attempt.Current || attempt.Report != nil || attempt.Definition.Role != action.Role ||
				attempt.TeamIssue != "" && attempt.TeamIssue != snapshot.Issue || len(attempt.Launches) == 0 {
				continue
			}
			latest := attempt.Launches[len(attempt.Launches)-1]
			if latest.Retired || latest.EndedAt != nil || latest.ScopeEndedAt != nil ||
				latest.Placement != nil && (latest.Placement.PullRequest != pull.Number ||
					!strings.EqualFold(latest.Placement.Repository, pull.Repository)) {
				continue
			}
			launch, found, err := w.bootStore.LatestTaskLaunch(ctx, snapshot.Issue, attempt.TaskKey, attempt.ID)
			if err != nil {
				return err
			}
			if !found || launch.EndedAt != nil || launch.ExecutionEndedAt != nil || launch.ScopeEnd != nil {
				continue
			}
			if worker != "" && worker != launch.Claim {
				worker = ""
				break
			}
			worker = launch.Claim
		}
	}
	queued := false
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		queued, err = w.queueTaskCheckFailure(ctx, tx, snapshot.Issue, pull, notice.Check, role, worker)
		return err
	})
	if err == nil && queued {
		w.wakeOutbox(snapshot.Issue, record.OutboxKindRoleMessage)
	}
	return err
}
