package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Preview the release from recorded role activity. The preview must not reserve the release:
// the daemon can continue to start and run roles after it answers.
func (r *projectReleaser) dryRun(ctx context.Context, bound time.Duration) (api.ProjectReleaseResponse, error) {
	startedAt := r.now().UTC()
	sandboxes, err := r.pods.ProjectSandboxes(ctx)
	if err != nil {
		return api.ProjectReleaseResponse{}, fmt.Errorf("list the project's Sandboxes: %w", err)
	}
	stop, err := r.store.ProjectReleaseStopSet(ctx, r.project)
	if err != nil {
		return api.ProjectReleaseResponse{}, err
	}
	var bootLeaves map[claim.Token]bool
	if r.bootLeaves != nil {
		if bootLeaves, err = r.bootLeaves(ctx, stop); err != nil {
			return api.ProjectReleaseResponse{}, err
		}
	}
	run := &releaseRun{bound: startedAt.Add(bound), stop: stop}
	pods, others := r.inventory(run, sandboxes)
	left := map[string]bool{}
	for _, pod := range pods {
		line := &run.result.Sandboxes[pod.line]
		if pod.why != "" {
			line.Outcome, line.Reason = api.ReleaseLeft, pod.why
			left[pod.sandbox.Issue] = true
			continue
		}
		views := r.issueViews(pod.sandbox.Issue)
		if asked, _ := r.asks(ctx, views); asked {
			for _, c := range runningClaims(views) {
				line.Asked = append(line.Asked, api.ReleasedAsk{Token: c.Token, Role: c.Role})
			}
		}
		line.Outcome = api.ReleaseDeleted
	}
	for _, i := range others {
		line := &run.result.Sandboxes[i]
		line.Outcome = api.ReleaseDeleted
		if line.Kind == runtime.ProjectSandboxUnknown {
			line.Outcome, line.Reason = api.ReleaseLeft, releaseUnknownKind
		}
	}
	for i := range run.result.Claims {
		line := &run.result.Claims[i]
		line.Ended, line.BootStarts = api.ReleasedClaimEnd(supervise.SuspendedByProjectRelease), !bootLeaves[line.Token]
		if left[line.Issue] {
			line.Ended, line.BootStarts = api.ReleasedClaimEnd(supervise.SuspendedByOperator), false
		}
	}
	finished := r.now().UTC()
	return api.ProjectReleaseResponse{DryRun: true, StartedAt: startedAt, BoundAt: run.bound, Bound: bound.String(),
		FinishedAt: &finished, Result: run.result.Listed()}, nil
}
