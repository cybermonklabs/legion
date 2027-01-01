// Package credentialtest runs Unix credential scenarios in a test-owned container.
// The outer Go test links Testcontainers; its guest test binary does not. Declare
// the guest binary and its inputs in Bazel data and pass their runfile paths in env.
// The target must use the image and Docker route in defs.bzl. If it declares a
// PostgreSQL service, pass its LEGION_TEST_PG_DSN in the guest's environment: the
// container shares loopback with the service, under the CI test Docker's network
// restrictions. It does not bind-mount the runner or inherit its environment.
// WithCgroups and WithSystemdInit are opt-in runner probes; ordinary credential
// tests keep their unprivileged sleep container. Privileged probes require a
// disposable runner and its isolated test Docker, never a production daemon.
package credentialtest

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/moby/moby/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
	"github.com/testcontainers/testcontainers-go/wait"
)

// GuestDir is the working directory of the guest test. Copy package-relative
// fixtures beneath it to give the guest the same layout as go test.
const GuestDir = "/guest"

// File copies a declared runfile (or an absolute path from a control) to an
// absolute path in the guest. Env optionally gives the guest that path.
type File struct {
	Source, GuestPath, Env string
	Mode                   int64
}

// Option changes only the test-owned credential container. Privilege is opt-in.
type Option func(*testcontainers.ContainerRequest)

// WithCgroups enables cgroup operations in the container's private cgroup
// namespace. Use only with the isolated CI test Docker, never a production daemon.
func WithCgroups() Option {
	return func(req *testcontainers.ContainerRequest) {
		modify := req.HostConfigModifier
		req.HostConfigModifier = func(cfg *container.HostConfig) {
			modify(cfg)
			cfg.CgroupnsMode = "private"
			cfg.Privileged = true
		}
	}
}

// WithSystemdInit boots an image containing systemd and systemd-sysv, then
// requires a running system manager. It does not grant privileges by itself.
func WithSystemdInit() Option {
	return func(req *testcontainers.ContainerRequest) {
		req.Cmd = []string{"/sbin/init"}
		req.Env = map[string]string{"container": "docker"}
		req.Tmpfs = map[string]string{"/run": "rw,nosuid,nodev,mode=755"}
		req.WaitingFor = wait.ForExec([]string{"systemctl", "is-system-running", "--wait"}).
			WithResponseMatcher(func(body io.Reader) bool {
				out, err := io.ReadAll(body)
				return err == nil && strings.TrimSpace(string(out)) == "running"
			})
	}
}

// WithImage runs the guest in image instead of the target's declared credential image, as the
// systemd probe does. It names the image for this container alone, so tests that use different
// images can run side by side.
func WithImage(image string) Option {
	return func(req *testcontainers.ContainerRequest) {
		req.Image = image
	}
}

func containerRequest(image string, files []testcontainers.ContainerFile, opts []Option) testcontainers.ContainerRequest {
	req := testcontainers.ContainerRequest{
		Image: image,
		Cmd:   []string{"sleep", "infinity"},
		Files: files,
		HostConfigModifier: func(cfg *container.HostConfig) {
			cfg.NetworkMode = "host"
			cfg.Resources.NanoCPUs = 2_000_000_000
			cfg.Resources.Memory = 2 << 30
		},
	}
	for _, option := range opts {
		option(&req)
	}
	return req
}

// Run copies the guest test executable and its files into the declared image,
// creates a non-root tool account with one supplementary group, as a deployed tool
// account may have, then runs the matching top-level test as root. The guest
// gets the account name in LEGION_TEST_TOOL_USER and switches only its tool to
// that account. Each name in leaves is relative to the top-level test and must
// start and pass; a skipped, missing, or failing guest case fails the outer test.
func Run(t *testing.T, guest string, leaves []string, files []File, env []string, opts ...Option) {
	t.Helper()
	report := openGuestReport(t)
	image := os.Getenv("LEGION_TEST_CREDENTIAL_IMAGE")
	if image == "" {
		if os.Getenv("TEST_SRCDIR") != "" {
			t.Fatal("credential container image was not declared")
		}
		t.Skip("run with the Bazel credential container target")
	}
	const executable = GuestDir + "/credential-scenario"
	dst := []testcontainers.ContainerFile{containerFile(t, guest, executable, 0o755)}
	for _, file := range files {
		dst = append(dst, containerFile(t, file.Source, file.GuestPath, file.Mode))
		if file.Env != "" {
			env = append(env, file.Env+"="+file.GuestPath)
		}
	}
	start, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	ctr, err := testcontainers.GenericContainer(start, testcontainers.GenericContainerRequest{
		Started:          true,
		ContainerRequest: containerRequest(image, dst, opts),
	})
	if ctr != nil {
		testcontainers.CleanupContainer(t, ctr, testcontainers.StopTimeout(0))
	}
	if err != nil {
		t.Fatalf("start credential container %s: %v", image, err)
	}
	const toolUser = "legion-test-tool"
	code, out := run(t, start, ctr, []string{"sh", "-ec", `
		groupadd --gid 21003 "$1"
		groupadd --gid 21004 "$1-extra"
		useradd --uid 21003 --gid 21003 --groups "$1-extra" --no-create-home --shell /bin/sh "$1"
	`, "sh", toolUser})
	if code != 0 {
		t.Fatalf("create tool user: exit %d\n%s", code, out)
	}
	ctx, stop := context.WithTimeout(t.Context(), 6*time.Minute)
	defer stop()
	args := append([]string{"env", "-i", "PATH=/usr/bin:/bin", "LC_ALL=C", "HOME=/root", "LEGION_TEST_TOOL_USER=" + toolUser}, env...)
	args = append(args, executable, "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.v=test2json", "-test.count=1", "-test.timeout=5m", "-test.paniconexit0")
	code, out = run(t, ctx, ctr, args, tcexec.WithWorkingDir(GuestDir))
	reportGuest(t, report, code, out, leaves)
}

func containerFile(t *testing.T, source, guestPath string, mode int64) testcontainers.ContainerFile {
	t.Helper()
	if source == "" {
		t.Fatalf("no input declared for %s", guestPath)
	}
	if !filepath.IsAbs(source) {
		source = filepath.Join(os.Getenv("TEST_SRCDIR"), source)
	}
	path, err := filepath.EvalSymlinks(source)
	if err != nil {
		t.Fatalf("resolve input for %s: %v", guestPath, err)
	}
	return testcontainers.ContainerFile{HostFilePath: path, ContainerFilePath: guestPath, FileMode: mode}
}

func run(t *testing.T, ctx context.Context, ctr testcontainers.Container, cmd []string, opts ...tcexec.ProcessOption) (int, []byte) {
	t.Helper()
	code, stdout, err := ctr.Exec(ctx, cmd, append([]tcexec.ProcessOption{tcexec.WithUser("0:0"), tcexec.Multiplexed()}, opts...)...)
	if err != nil {
		t.Fatalf("run %s in credential container: %v", cmd[0], err)
	}
	out, err := io.ReadAll(stdout)
	if err != nil {
		t.Fatalf("read %s output from credential container: %v", cmd[0], err)
	}
	return code, out
}
