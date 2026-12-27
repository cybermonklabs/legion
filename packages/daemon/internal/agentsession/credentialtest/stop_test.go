package credentialtest

import (
	"os"
	"testing"
)

// The host side of the Stop leg: a container with a delegated cgroup v2 subtree of its own and a
// real PostgreSQL 18, running ImplA9's sim guest and this package's own positive EndProcesses
// case. It exists because those cases need the log and the cgroup in one place, and no machine
// the fleet works on has both: a dev pod has a read-only cgroup2 mount, and the Postgres rigs
// have no delegation.
//
// Like the cgroup probe beside it, this grants the container full privilege, so it must run on a
// disposable runner's isolated test Docker and never against a production daemon. It is not a
// security boundary against that runner.
// Each name in leaves must start and pass. A guest that runs none of them, or skips one for want
// of its cgroup or its database, fails this test rather than reporting green: that is the whole
// reason the leg is hosted, so a silent skip would waste the run it was built for.
//
// The name is fixed by the harness, not chosen: Run selects the guest's cases with
// `-test.run=^<this function's name>$`, and Go matches that pattern one path element at a time,
// so the leaves must sit directly under a function of the same name on both sides. An
// intermediate subtest level here, like the probe's cgroups/systemd, would make the guest run
// nothing and exit 0, and the failure would name a missing case rather than the wiring.
func TestSimulationStop(t *testing.T) {
	guest := os.Getenv("LEGION_TEST_STOP_GUEST")
	if guest == "" {
		if os.Getenv("GO_TEST_RUN_FROM_BAZEL") == "1" {
			t.Fatal("the stop guest was not declared")
		}
		t.Skip("run the Bazel stop_test target")
	}
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Fatal("the stop leg needs a PostgreSQL 18 DSN; its cases cannot run against a fake log")
	}
	// The guest runs the real reaper binary, because the cases turn on the reaper being a
	// separate process that outlives its executor, which a supervisor inside the test binary
	// cannot model.
	files := []File{{
		Source:    os.Getenv("LEGION_TEST_TOOLREAP"),
		GuestPath: GuestDir + "/legion-toolreap",
		Env:       "LEGION_TEST_TOOLREAP",
		Mode:      0o755,
	}, {
		Source:    os.Getenv("LEGION_TEST_TOOLWRAP"),
		GuestPath: GuestDir + "/legion-toolwrap",
		Env:       "LEGION_TEST_TOOLWRAP",
		Mode:      0o755,
	}}
	env := []string{
		"LEGION_TEST_PG_DSN=" + dsn,
		// The subtree the guest may make cgroups under. It is the container's own, inside its
		// private cgroup namespace, so every cgroup the run touches goes with the container.
		"LEGION_TEST_CGROUP_ROOT=/sys/fs/cgroup",
		// A missing delegation must fail the guest rather than skip it.
		"LEGION_REQUIRE_CGROUP2=1",
	}
	// The roster is the outer side of the contract: each name must start and pass, and the guest
	// refuses if it would run any other set. A duplicate here would let one schedule stand in for
	// another — the verifier counts names, so the same name twice is satisfied by one run — so
	// the roster is checked against itself before anything is started.
	leaves := []string{
		"stop-reaper-no-tool",
		"stop-replayed-report",
		"stop-after-lost-generation",
		"stop-second-generation-no-start",
	}
	seen := map[string]bool{}
	for _, leaf := range leaves {
		if seen[leaf] {
			t.Fatalf("the leaf roster names %q twice; one run would satisfy both", leaf)
		}
		seen[leaf] = true
	}
	Run(t, guest, leaves, files, env, WithCgroups())
}
