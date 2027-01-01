package credentialtest

import (
	"os"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestMain(m *testing.M) { os.Exit(testwait.Run(m)) }

// This target probes only the CI runner, not the executor or Stop's evidence.
// It must run on a disposable runner's isolated test Docker: WithCgroups grants
// full privilege in the container, not a security boundary against that runner.
func TestCgroupProbe(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"cgroups", "systemd"} {
		t.Run(name, func(t *testing.T) {
			opts := []Option{WithCgroups()}
			if name == "systemd" {
				image := os.Getenv("LEGION_TEST_SYSTEMD_IMAGE")
				if image == "" {
					if os.Getenv("GO_TEST_RUN_FROM_BAZEL") == "1" {
						t.Fatal("systemd probe image was not declared")
					}
					t.Skip("run the Bazel cgroup_probe_test target")
				}
				opts = append(opts, WithImage(image))
				opts = append(opts, WithSystemdInit())
			}
			var env []string
			for _, ns := range []string{"cgroup", "pid"} {
				id, err := os.Readlink("/proc/self/ns/" + ns)
				if err != nil {
					t.Fatal(err)
				}
				env = append(env, "LEGION_PROBE_PARENT_"+ns+"="+id)
			}
			// The guest runs the real reaper binary, so the stop case exercises a separate
			// process as a session's does, not a supervisor inside the test binary.
			files := []File{{
				Source:    os.Getenv("LEGION_TEST_TOOLREAP"),
				GuestPath: GuestDir + "/legion-toolreap",
				Env:       "LEGION_TEST_TOOLREAP",
				Mode:      0o755,
			}}
			Run(t, os.Getenv("LEGION_TEST_CREDENTIAL_GUEST"), []string{"kernel", "leaf", "swap", "stop", "survivor", "own"}, files, env, opts...)
		})
	}
}
