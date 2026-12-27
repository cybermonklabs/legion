package credentialtest

import (
	"reflect"
	"strings"
	"testing"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	"github.com/testcontainers/testcontainers-go/wait"
)

// Removing either cgroup flag must fail the privileged case, while enabling
// either flag by default must fail the existing unprivileged case.
func TestCredentialContainerIsolationOptions(t *testing.T) {
	for _, tc := range []struct {
		name             string
		opts             []Option
		cgroups, systemd bool
	}{
		{name: "unchanged default"},
		{name: "private cgroups", opts: []Option{WithCgroups()}, cgroups: true},
		{name: "systemd does not imply privilege", opts: []Option{WithSystemdInit()}, systemd: true},
		{name: "cgroups and systemd", opts: []Option{WithCgroups(), WithSystemdInit()}, cgroups: true, systemd: true},
		{name: "options in reverse order", opts: []Option{WithSystemdInit(), WithCgroups()}, cgroups: true, systemd: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := []testcontainers.ContainerFile{{HostFilePath: "/declared/guest", ContainerFilePath: "/guest/test", FileMode: 0o755}}
			r := containerRequest("declared-image", files, tc.opts)
			if r.Image != "declared-image" || !reflect.DeepEqual(r.Files, files) {
				t.Fatal("options changed the declared image or files")
			}
			var host container.HostConfig
			r.HostConfigModifier(&host)
			if host.NetworkMode != "host" || host.NanoCPUs != 2_000_000_000 || host.Memory != 2<<30 {
				t.Fatalf("options lost the credential container's network or resource limits: %+v", host)
			}
			if host.Privileged != tc.cgroups || (host.CgroupnsMode == "private") != tc.cgroups {
				t.Fatalf("privileged=%v cgroupns=%q; cgroup opt-in=%v", host.Privileged, host.CgroupnsMode, tc.cgroups)
			}
			if len(host.Binds) != 0 || len(host.Mounts) != 0 || host.PidMode == "host" {
				t.Fatal("credential container exposed a host mount or host PID namespace")
			}
			want := []string{"sleep", "infinity"}
			if tc.systemd {
				want = []string{"/sbin/init"}
				w, ok := r.WaitingFor.(*wait.ExecStrategy)
				if !ok || !w.ExitCodeMatcher(0) || w.ExitCodeMatcher(1) {
					t.Fatalf("systemd must wait for a successful is-system-running, got %#v", r.WaitingFor)
				}
				if !w.ResponseMatcher(strings.NewReader("running\n")) ||
					w.ResponseMatcher(strings.NewReader("degraded\n")) {
					t.Fatal("systemd readiness accepted a degraded manager or refused a running one")
				}
			} else if r.WaitingFor != nil {
				t.Fatal("the default container gained a systemd wait")
			}
			if !reflect.DeepEqual(r.Cmd, want) {
				t.Fatalf("container command %q, want %q", r.Cmd, want)
			}
		})
	}
}
