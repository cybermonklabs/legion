//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync/atomic"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

type composedLaunchFailure struct {
	failures atomic.Int64
}

type composedFailureRuntime struct {
	*composedWorkerRuntime
	failure *composedLaunchFailure
}

func (r composedFailureRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if task, ok := taskLaunchFrom(ctx); ok && spec.Role == claim.RoleReviewer && task.Definition.ID == "failed-launch" {
		r.failure.failures.Add(1)
		return runtime.Locator{}, runtime.NoProcessStarted(errors.New("composed handover fixture refused the reviewer process launch"))
	}
	return r.composedWorkerRuntime.Spawn(ctx, spec)
}

func (r composedFailureRuntime) Resume(ctx context.Context, previous *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if task, ok := taskLaunchFrom(ctx); ok && spec.Role == claim.RoleReviewer && task.Definition.ID == "failed-launch" {
		r.failure.failures.Add(1)
		return runtime.Locator{}, runtime.NoProcessStarted(errors.New("composed handover fixture refused the reviewer process launch"))
	}
	return r.composedWorkerRuntime.Resume(ctx, previous, spec)
}

type composedFailedLaunch struct {
	Attempt string `json:"attempt"`
	Number  uint64 `json:"number"`
}

func (f *composedOutside) failedLaunchBeforeHandover(source string) composedFailedLaunch {
	f.t.Helper()
	local := openOutboxStore(f.t, f.home.pool)
	return testwait.Until(f.t, "the original reviewer launch and its claim without launches left", func() (composedFailedLaunch, bool) {
		if f.launchFailure.failures.Load() == 0 {
			return composedFailedLaunch{}, false
		}
		view := f.workflow("failed-launch-before-handover", source)
		launch := f.failedLaunch(view, "failed-launch")
		if launch.Attempt == "" || launch.Number == 0 {
			return composedFailedLaunch{}, false
		}
		slot := view.slot(f.t, "failed-launch")
		saved, found, err := local.LatestTaskLaunch(f.t.Context(), source, slot.Key, launch.Attempt)
		if err != nil {
			f.t.Fatal(err)
		}
		if !found || saved.Launch != launch.Number {
			return composedFailedLaunch{}, false
		}
		project, ok := saved.Claim.Project()
		if !ok {
			f.t.Fatalf("confirmed reviewer claim %s has no project", saved.Claim)
		}
		failed, recorded, err := local.ClaimOfProject(f.t.Context(), project, saved.Claim)
		if err != nil {
			f.t.Fatal(err)
		}
		if !recorded || failed.Issue != source || failed.Role != claim.RoleReviewer || failed.State != supervise.StateExhausted ||
			failed.FailureCause != supervise.CauseLaunchRefused ||
			!strings.Contains(failed.Failure, "composed handover fixture refused the reviewer process launch") {
			return composedFailedLaunch{}, false
		}
		composedCapture(f.t, f.name+"-reviewer-launch-failure.json", map[string]any{
			"issue": source, "task": slot.Key, "launch": launch, "claim": saved.Claim, "generation": failed.Generation,
			"cause": failed.FailureCause,
		})
		return launch, true
	})
}

func (f *composedOutside) failedLaunch(view composedOutsideWorkflow, task string) composedFailedLaunch {
	f.t.Helper()
	for _, candidate := range view.Attempts {
		var run struct {
			ID       string `json:"id"`
			Task     string `json:"task"`
			Launches []struct {
				Number uint64 `json:"number"`
			} `json:"launches"`
		}
		if err := json.Unmarshal(candidate, &run); err != nil {
			f.t.Fatal(err)
		}
		if run.Task != task {
			continue
		}
		for _, launch := range run.Launches {
			if launch.Number > 0 {
				return composedFailedLaunch{Attempt: run.ID, Number: launch.Number}
			}
		}
	}
	return composedFailedLaunch{}
}
