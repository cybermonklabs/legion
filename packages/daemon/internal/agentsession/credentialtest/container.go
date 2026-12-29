// Package credentialtest runs Unix credential scenarios in a test-owned container.
// The outer Go test links Testcontainers; its guest test binary does not. Declare
// the guest binary and its inputs in Bazel data and pass their runfile paths in env.
// The target must use the image and Docker route in defs.bzl. If it declares a
// PostgreSQL service, pass its LEGION_TEST_PG_DSN in the guest's environment: the
// container shares loopback with the service, under the CI test Docker's network
// restrictions. It does not bind-mount the runner or inherit its environment.
package credentialtest

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"testing"
	"time"

	"github.com/docker/docker/api/types/container"
	"github.com/testcontainers/testcontainers-go"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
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

// Run copies the guest test executable and its files into the declared image,
// creates a non-root tool account, then runs the matching top-level test as root. The guest
// gets the account name in LEGION_TEST_TOOL_USER and switches only its tool to
// that account. A skipped, missing, or failing guest test fails the outer test.
func Run(t *testing.T, guest string, files []File, env ...string) {
	t.Helper()
	image := os.Getenv("LEGION_TEST_CREDENTIAL_IMAGE")
	if image == "" {
		if os.Getenv("GO_TEST_RUN_FROM_BAZEL") == "1" {
			t.Fatal("credential container image was not declared")
		}
		t.Skip("run with the Bazel credential container target")
	}
	const executable = GuestDir + "/credential-scenario"
	began := time.Now()
	mark := func(what string) { t.Logf("PROFILE %s at +%dms", what, time.Since(began).Milliseconds()) }
	dst := []testcontainers.ContainerFile{containerFile(t, guest, executable, 0o755)}
	for _, file := range files {
		dst = append(dst, containerFile(t, file.Source, file.GuestPath, file.Mode))
		if file.Env != "" {
			env = append(env, file.Env+"="+file.GuestPath)
		}
	}
	for _, file := range dst {
		if info, err := os.Stat(file.HostFilePath); err == nil {
			t.Logf("PROFILE file %s %d bytes", file.ContainerFilePath, info.Size())
		}
	}
	start, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	mark("generic-container-begin")
	ctr, err := testcontainers.GenericContainer(start, testcontainers.GenericContainerRequest{
		Started: true,
		ContainerRequest: testcontainers.ContainerRequest{
			Image: image,
			Cmd:   []string{"sleep", "infinity"},
			Files: dst,
			LifecycleHooks: []testcontainers.ContainerLifecycleHooks{{
				PreCreates:  []testcontainers.ContainerRequestHook{func(context.Context, testcontainers.ContainerRequest) error { mark("pre-create"); return nil }},
				PostCreates: []testcontainers.ContainerHook{func(context.Context, testcontainers.Container) error { mark("post-create(before-copy)"); return nil }},
				PreStarts:   []testcontainers.ContainerHook{func(context.Context, testcontainers.Container) error { mark("pre-start(after-copy)"); return nil }},
				PostStarts:  []testcontainers.ContainerHook{func(context.Context, testcontainers.Container) error { mark("post-start"); return nil }},
			}},
			HostConfigModifier: func(cfg *container.HostConfig) {
				cfg.NetworkMode = "host"
				cfg.Resources.NanoCPUs = 2_000_000_000
				cfg.Resources.Memory = 2 << 30
			},
		},
	})
	t.Cleanup(func() { mark("cleanup-end(container removed)") })
	if ctr != nil {
		testcontainers.CleanupContainer(t, ctr, testcontainers.StopTimeout(0))
	}
	mark("generic-container-end")
	if err != nil {
		t.Fatalf("start credential container %s: %v", image, err)
	}
	const toolUser = "legion-test-tool"
	code, out := run(t, start, ctr, []string{"sh", "-ec", `
		groupadd --gid 21003 "$1"
		useradd --uid 21003 --gid 21003 --no-create-home --shell /bin/sh "$1"
	`, "sh", toolUser})
	mark("useradd-end")
	if code != 0 {
		t.Fatalf("create tool user: exit %d\n%s", code, out)
	}
	ctx, stop := context.WithTimeout(t.Context(), 6*time.Minute)
	defer stop()
	args := append([]string{"env", "-i", "PATH=/usr/bin:/bin", "LC_ALL=C", "HOME=/root", "LEGION_TEST_TOOL_USER=" + toolUser}, env...)
	args = append(args, executable, "-test.run=^"+regexp.QuoteMeta(t.Name())+"$", "-test.v", "-test.count=1", "-test.timeout=5m", "-test.paniconexit0")
	code, out = run(t, ctx, ctr, args, tcexec.WithWorkingDir(GuestDir))
	mark("guest-end")
	if _, err := os.Stdout.Write(out); err != nil {
		t.Fatalf("print the credential scenario output: %v", err)
	}
	if code != 0 || !bytes.Contains(out, []byte("\n--- PASS: "+t.Name()+" (")) || bytes.Contains(out, []byte("--- SKIP: ")) {
		t.Fatalf("credential scenario %s failed or skipped in the container (exit %d)", t.Name(), code)
	}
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
