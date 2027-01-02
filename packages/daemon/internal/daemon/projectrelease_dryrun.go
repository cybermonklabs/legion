package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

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
	for _, pod := range pods {
<<<<<<< d7f5da718df4ebf940b9d8186597fc4b43019760
		run.result.Sandboxes[pod.line].Outcome = api.ReleaseDeleted
=======
		line := &run.result.Sandboxes[pod.line]
		line.Outcome = api.ReleaseDeleted
>>>>>>> 25a2c6a345b4e935f07110a5775d7ee60210e3bb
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
		line.Ended, line.BootStarts = api.ReleasedClaimStopped, !bootLeaves[line.Token]
	}
	finished := r.now().UTC()
	return api.ProjectReleaseResponse{DryRun: true, StartedAt: startedAt, BoundAt: run.bound, Bound: bound.String(),
		FinishedAt: &finished, Result: run.result.Listed()}, nil
}
