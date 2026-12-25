//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type composedLaunchFailure struct {
	failures atomic.Int64
}

type composedFailureRuntime struct {
	*fake.Runtime
	failure *composedLaunchFailure
}

func (r composedFailureRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if spec.Role == claim.RoleReviewer {
		r.failure.failures.Add(1)
		return runtime.Locator{}, errors.New("composed handover fixture refused the reviewer process launch")
	}
	return r.Runtime.Spawn(ctx, spec)
}

func (r composedFailureRuntime) Resume(ctx context.Context, previous *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if spec.Role == claim.RoleReviewer {
		r.failure.failures.Add(1)
		return runtime.Locator{}, errors.New("composed handover fixture refused the reviewer process launch")
	}
	return r.Runtime.Resume(ctx, previous, spec)
}

type composedFailedLaunch struct {
	Attempt string `json:"attempt"`
	Number  uint64 `json:"number"`
}

func (f *composedOutside) failedLaunchBeforeHandover(source string) composedFailedLaunch {
	f.t.Helper()
	return testwait.Until(f.t, "an original reviewer launch to fail and Dispatch to retain it", func() (composedFailedLaunch, bool) {
		if f.launchFailure.failures.Load() == 0 {
			return composedFailedLaunch{}, false
		}
		launch := f.failedLaunch(f.workflow("failed-launch-before-handover", source), "failed-launch")
		return launch, launch.Attempt != "" && launch.Number > 0
	})
}

func (f *composedOutside) failedLaunch(view composedOutsideWorkflow, task string) composedFailedLaunch {
	f.t.Helper()
	for _, candidate := range view.Attempts {
		var run struct {
			ID       string `json:"id"`
			Task     string `json:"task"`
			Launches []struct {
				Number  uint64 `json:"number"`
				Retired bool   `json:"retired"`
			} `json:"launches"`
		}
		if err := json.Unmarshal(candidate, &run); err != nil {
			f.t.Fatal(err)
		}
		if run.Task != task {
			continue
		}
		for _, launch := range run.Launches {
			if launch.Retired && launch.Number > 0 {
				return composedFailedLaunch{Attempt: run.ID, Number: launch.Number}
			}
		}
	}
	return composedFailedLaunch{}
}
