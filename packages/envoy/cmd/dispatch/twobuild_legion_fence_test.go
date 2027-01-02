//go:build twobuild

package main

import (
	"net/http"
	"testing"
)

func fenceOf(t *testing.T, p *dispatchProcess, project string) int64 {
	t.Helper()
	var fence struct {
		Epoch int64 `json:"epoch"`
	}
	getJSON(t, p, "/api/v2/projects/"+project+"/legion/fence", &fence)
	return fence.Epoch
}

// The previous build beside this one: FENCEA's daemon raises its fence to 1 at this build while the
// previous build's process is registered, both serve on, and the previous build reads the fence
// at 1. The previous build stops and starts again beside the standing fence, and it registers and
// serves: the function that refused a registration beside a fence lets each one pass.
func TestThePreviousBuildServesBesideAFence(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	declareClickHouseDurable(t, builds.nats)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	registeredOwnerLockProtocol(t, builds.database, previous, builds.previousName())

	fence := newServedFence(t, builds.database)
	fence.process = builds.startCurrent(t, fence.settings(t))
	current := fence.process
	current.createProject(t, servedFenceA, "The fence beside the previous build")
	fence.raise(t, servedFenceA, 1)
	serves := func(what string, processes ...*dispatchProcess) {
		t.Helper()
		for _, process := range processes {
			if health := process.send(t, http.MethodGet, "/healthz", "", nil); health.status != http.StatusOK {
				t.Errorf("%s, the %s answered /healthz %s, want 200", what, builds.buildName(process), health)
			}
			if epoch := fenceOf(t, process, servedFenceA); epoch != 1 {
				t.Errorf("%s, the %s reads FENCEA's fence at %d, want 1", what, builds.buildName(process), epoch)
			}
		}
	}
	serves("after the raise", previous, current)

	stop(t, previous)
	again := builds.startPrevious(t, nil)
	serves("once the previous build started again beside the fence", again, current)
}
