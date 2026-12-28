package daemon

import (
	"context"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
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
	run := &releaseRun{bound: startedAt.Add(bound), stop: stop, asked: map[claim.Token]releaseAsk{}}
	pods, others := r.inventory(run, sandboxes)
	reads := r.readAll(ctx, run, pods)
	for i, pod := range pods {
		line := &run.result.Sandboxes[pod.line]
		if pod.class == releaseReads {
			held := reads[i]
			if held.launcher {
				held = releaseRead{}
			}
			views := r.issueViews(pod.sandbox.Issue)
			if asked, _ := r.asks(ctx, held, views); asked {
				for _, c := range runningClaims(views) {
					line.Asked = append(line.Asked, api.ReleasedAsk{Token: c.Token, Role: c.Role})
				}
			}
		}
		line.Outcome = deletedOutcome(reads[i])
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
