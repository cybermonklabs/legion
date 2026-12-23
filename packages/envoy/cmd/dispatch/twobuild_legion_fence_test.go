//go:build twobuild

package main

// The Legion fence beside an earlier build (cmd/dispatch/README.md, "Two builds at once"). Each
// process of this tree registers its fence protocol, 1 (processes.FenceProtocol), in its row of
// server_process_fence_protocols, and a process of a build before the fence writes no row there,
// which reads as 0. A raise of a fence to a higher epoch answers 503 FENCE_NOT_CHECKED while any
// server_processes row has no fence row at 1, and the trigger
// server_processes_legion_fence_activation refuses the insert of such a row once a fence stands,
// so a build that does not check the fence never serves beside one.
//
// The row reads which kind the previous build is from the protocol its process registers, never
// from a job's name, a variable or the build's commit: dispatch-two-builds pairs this tree with
// the newest release, a build before the fence until a release carries it (protocol 0, no fence
// row), and dispatch-two-builds-same pairs it with its own build (protocol 1), beside which the
// raise passes and both builds serve.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/testwait"
)

// fenceOf is project's fence as p answers its read to the test's person.
func fenceOf(t *testing.T, p *dispatchProcess, project string) int64 {
	t.Helper()
	var fence struct {
		Epoch int64 `json:"epoch"`
	}
	getJSON(t, p, "/api/v1/projects/"+project+"/legion/fence", &fence)
	return fence.Epoch
}

// A build before the fence beside this one: with the daemon credential of FENCEA, a raise of
// FENCEA's fence to 1 answers 503 FENCE_NOT_CHECKED while the previous build's process is
// registered, and the fence stays 0. The previous build stops as a deploy stops it, its row goes,
// and the raise to 1 answers 200. The previous build then starts again: its boot fails at the
// registration of its process, which the trigger refuses (SQLSTATE LF002), and it exits without
// serving, while this tree's process serves on with FENCEA's fence at 1. Beside a previous build of
// this tree's fence protocol, both serve and the raise to 1 answers 200.
func TestAnEarlierBuildNeverServesBesideAFence(t *testing.T) {
	t.Parallel()
	builds := newTwoBuilds(t)
	dispatchSlots.reserve(t, 2)
	previous := builds.startPrevious(t, nil)
	registeredOwnerLockProtocol(t, builds.database, previous, builds.previousName())
	var protocol int
	if err := builds.database.Pool.QueryRow(context.Background(), `
		select coalesce((select f.fence_protocol from server_process_fence_protocols f where f.instance = s.instance), 0)
		from server_processes s`).Scan(&protocol); err != nil {
		t.Fatalf("read the fence protocol the %s registered: %v", builds.previousName(), err)
	}
	t.Logf("the previous build is commit %s, and its process registered fence_protocol %d", builds.build.commit, protocol)

	fence := newServedFence(t, builds.database)
	fence.process = builds.startCurrent(t, fence.settings(t))
	current := fence.process
	current.createProject(t, servedFenceA, "The fence beside an earlier build")
	raise := func(t *testing.T) httpAnswer {
		t.Helper()
		return fence.daemonWrite(t, servedFenceA, http.MethodPut, "/api/v1/projects/"+servedFenceA+"/legion/fence", "", nil, `{"epoch":1}`)
	}
	raised := func(t *testing.T, what string, answer httpAnswer) {
		t.Helper()
		var answered struct {
			Epoch int64 `json:"epoch"`
		}
		if err := json.Unmarshal(answer.body, &answered); err != nil || answer.status != http.StatusOK || answered.Epoch != 1 {
			t.Fatalf("%s answered %s (%v), want 200 with the fence at 1", what, answer, err)
		}
		if epoch := fenceOf(t, current, servedFenceA); epoch != 1 {
			t.Fatalf("after %s, FENCEA's fence reads %d, want 1", what, epoch)
		}
	}

	switch protocol {
	case 0:
		if answer := raise(t); answer.status != http.StatusServiceUnavailable || answer.code() != contracts.FenceNotCheckedCode {
			t.Fatalf("the raise to 1 beside the %s answered %s, want 503 %s", builds.previousName(), answer, contracts.FenceNotCheckedCode)
		}
		if epoch := fenceOf(t, current, servedFenceA); epoch != 0 {
			t.Fatalf("after the raise refused beside the %s, FENCEA's fence reads %d, want 0", builds.previousName(), epoch)
		}
		stop(t, previous)
		testwait.Until(t, "the stopped "+builds.previousName()+"'s row to leave the registry", func() (int, bool) {
			var earlier int
			if err := builds.database.Pool.QueryRow(context.Background(), `
				select count(*) from server_processes s
				where not exists (select from server_process_fence_protocols f where f.instance = s.instance and f.fence_protocol = $1)`,
				processes.FenceProtocol).Scan(&earlier); err != nil {
				t.Fatalf("count the registry's rows of a build before the fence: %v", err)
			}
			return earlier, earlier == 0
		})
		raised(t, "the raise to 1 once the "+builds.previousName()+"'s row is gone", raise(t))

		options := builds.options(nil)
		options.Binary, options.WebDist = builds.build.path("envoy-dispatch"), builds.build.path("web")
		again := startDispatchProcessWith(t, builds.databaseURL(t), options)
		ended := testwait.Until(t, "the "+builds.previousName()+"'s second boot to exit or to serve", func() (string, bool) {
			select {
			case <-again.Exited:
				return "exited", true
			default:
			}
			return "serving", strings.Contains(again.Output.String(), again.listeningLine())
		})
		output := again.Output.String()
		if ended == "serving" {
			t.Fatalf("the %s started again beside FENCEA's fence at 1 and serves: the registry took its row, which registered no fence protocol:\n%s", builds.previousName(), output)
		}
		if code := again.Cmd.ProcessState.ExitCode(); code == 0 ||
			!strings.Contains(output, `msg="dispatch: register this server process"`) || !strings.Contains(output, "SQLSTATE LF002") {
			t.Errorf("the %s's second boot exited %d; want it to fail at the registration of its process, which the fence's trigger refuses (SQLSTATE LF002):\n%s",
				builds.previousName(), code, output)
		}
		for line := range strings.Lines(output) {
			if strings.Contains(line, `msg="dispatch: register this server process"`) {
				t.Logf("the %s's second boot exited %d after: %s", builds.previousName(), again.Cmd.ProcessState.ExitCode(), strings.TrimSpace(line))
			}
		}
		if health := current.send(t, http.MethodGet, "/healthz", "", nil); health.status != http.StatusOK {
			t.Errorf("this tree's process answered /healthz %s after the %s's refused boot, want 200", health, builds.previousName())
		}
		if epoch := fenceOf(t, current, servedFenceA); epoch != 1 {
			t.Errorf("after the %s's refused boot, FENCEA's fence reads %d, want 1", builds.previousName(), epoch)
		}
	case processes.FenceProtocol:
		raised(t, "the raise to 1 beside the "+builds.previousName(), raise(t))
		for _, process := range []*dispatchProcess{previous, current} {
			if health := process.send(t, http.MethodGet, "/healthz", "", nil); health.status != http.StatusOK {
				t.Errorf("the %s answered /healthz %s after the raise, want 200", builds.buildName(process), health)
			}
		}
		if epoch := fenceOf(t, previous, servedFenceA); epoch != 1 {
			t.Errorf("the %s reads FENCEA's fence at %d after the raise, want 1", builds.previousName(), epoch)
		}
	default:
		t.Fatalf("the %s registered fence_protocol %d, which no case of this row states: 0, a build before the fence, or %d, this tree's",
			builds.previousName(), protocol, processes.FenceProtocol)
	}
}
