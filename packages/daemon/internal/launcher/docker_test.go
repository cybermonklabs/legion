//go:build linux

package launcher

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// fakeDockerdEnv names the file a fake dockerd-rootless.sh records each of its starts in. The fake
// is this test binary: like dockerd, it refuses a pid file that names a live process and a socket
// path that is taken, and it answers GET /_ping with OK on its socket.
const fakeDockerdEnv = "LEGION_LAUNCHER_TEST_FAKE_DOCKERD"

func init() { mainHelpers[fakeDockerdEnv] = fakeDockerd }

type fakeDockerdStart struct {
	Args       []string `json:"args"`
	Home       string   `json:"home"`
	RuntimeDir string   `json:"runtimeDir"`
	Path       string   `json:"path"`
	PID        int      `json:"pid"`
}

func fakeDockerd() {
	dir := os.Getenv("XDG_RUNTIME_DIR")
	line, err := json.Marshal(fakeDockerdStart{Args: os.Args[1:], Home: os.Getenv("HOME"), RuntimeDir: dir, Path: os.Getenv("PATH"), PID: os.Getpid()})
	if err != nil {
		os.Exit(2)
	}
	record, err := os.OpenFile(os.Getenv(fakeDockerdEnv), os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		os.Exit(2)
	}
	_, _ = record.Write(append(line, '\n'))
	_ = record.Close()
	pidFile := filepath.Join(dir, "docker.pid")
	if body, err := os.ReadFile(pidFile); err == nil {
		if pid, err := strconv.Atoi(strings.TrimSpace(string(body))); err == nil && syscall.Kill(pid, 0) == nil {
			fmt.Fprintf(os.Stderr, "fake dockerd: pid file found, ensure docker is not running or delete %s: process with PID %d is still running\n", pidFile, pid)
			os.Exit(3)
		}
	}
	if err := os.WriteFile(pidFile, []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		os.Exit(4)
	}
	if err := os.MkdirAll(filepath.Join(dir, "dockerd-rootless"), 0o700); err != nil {
		os.Exit(4)
	}
	if err := os.WriteFile(filepath.Join(dir, dockerChildPID), []byte(strconv.Itoa(os.Getpid())), 0o644); err != nil {
		os.Exit(4)
	}
	listener, err := net.Listen("unix", filepath.Join(dir, dockerSocketName))
	if err != nil {
		fmt.Fprintln(os.Stderr, "fake dockerd:", err)
		os.Exit(5)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /_ping", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("OK")) })
	_ = http.Serve(listener, mux)
	os.Exit(6)
}

type dockerRig struct {
	root, dir, record string
	mounted           atomic.Bool
	log               *lockedBuffer
	cfg               Config
}

// newDockerRig is a fixed root whose docker directory the image made, and a fake
// dockerd-rootless.sh that records its starts.
func newDockerRig(t *testing.T) *dockerRig {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := &dockerRig{root: testtmp.Dir(t, filepath.Join(dockerDirName, dockerChildPID)), log: &lockedBuffer{}}
	r.dir = filepath.Join(r.root, dockerDirName)
	if err := os.Mkdir(r.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	scripts := t.TempDir()
	r.record = filepath.Join(scripts, "starts")
	program := filepath.Join(scripts, dockerProgram)
	script := "#!/bin/sh\n" + fakeDockerdEnv + "=" + shellprefix.Literal(r.record) + " exec " + shellprefix.Literal(self) + " \"$@\"\n"
	if err := testexec.WriteFile(program, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	r.mounted.Store(true)
	r.cfg = Config{roleFixedRoot: r.root, dockerProgram: program, dockerRestartDelay: 10 * time.Millisecond,
		volumeMounted: func() (bool, error) { return r.mounted.Load(), nil }}
	return r
}

func (r *dockerRig) serve(t *testing.T) (cancel func()) {
	t.Helper()
	ctx, stop := context.WithCancel(context.Background())
	done := serveDocker(ctx, r.cfg, &roleLog{stdout: r.log, stderr: r.log}, &pidGuard{})
	var stopped bool
	cancel = func() {
		if stopped {
			return
		}
		stopped = true
		stop()
		testwait.Receive(t, "serveDocker's loop to return", done)
	}
	t.Cleanup(cancel)
	return cancel
}

func (r *dockerRig) starts(t *testing.T) []fakeDockerdStart {
	t.Helper()
	body, err := os.ReadFile(r.record)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var starts []fakeDockerdStart
	for _, line := range strings.Split(strings.TrimSpace(string(body)), "\n") {
		var start fakeDockerdStart
		if err := json.Unmarshal([]byte(line), &start); err != nil {
			t.Fatalf("a start record %q: %v", line, err)
		}
		starts = append(starts, start)
	}
	return starts
}

// served waits until the log says dockerd serves its socket count times, and checks that the
// socket answers.
func (r *dockerRig) served(t *testing.T, count int) {
	t.Helper()
	want := "launcher: docker: serving at " + filepath.Join(r.dir, dockerSocketName)
	if !testwait.Holds(waitBound(t), 10*time.Millisecond, func() bool { return strings.Count(r.log.String(), want) >= count }) {
		t.Fatalf("the launcher's log does not say %q %d times; the log:\n%s", want, count, r.log.String())
	}
	client := &http.Client{Timeout: 5 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", filepath.Join(r.dir, dockerSocketName))
		},
	}}
	defer client.CloseIdleConnections()
	if answer, err := dockerPing(context.Background(), client); err != nil || answer != "OK" {
		t.Fatalf("GET /_ping on the socket the launcher serves = %q, %v; want OK", answer, err)
	}
}

// dockerd starts only once the issue volume is mounted, and then with its data root on that volume,
// the image's daemon.json, HOME the image's home and XDG_RUNTIME_DIR the docker directory, where its
// socket lies. The control is the wait itself: while the volume is not mounted no dockerd starts.
func TestTheActorsDockerdStartsWithItsDataRootOnTheIssueVolumeOnceItIsMounted(t *testing.T) {
	t.Parallel()
	r := newDockerRig(t)
	r.mounted.Store(false)
	r.serve(t)
	waiting := "launcher: docker: dockerd waits until the issue volume is mounted at " + VolumeRoot
	if !testwait.Holds(waitBound(t), 10*time.Millisecond, func() bool { return strings.Contains(r.log.String(), waiting) }) {
		t.Fatalf("the launcher's log does not say %q; the log:\n%s", waiting, r.log.String())
	}
	time.Sleep(2 * dockerVolumePoll)
	if starts := r.starts(t); len(starts) != 0 {
		t.Fatalf("dockerd started %d times before the issue volume was mounted: %+v", len(starts), starts)
	}
	r.mounted.Store(true)
	r.served(t, 1)
	starts := r.starts(t)
	if len(starts) != 1 {
		t.Fatalf("dockerd started %d times, want once: %+v", len(starts), starts)
	}
	start := starts[0]
	if want := []string{"--config-file", "/home/legion/.config/docker/daemon.json", "--data-root", "/legion/.docker"}; !slices.Equal(start.Args, want) {
		t.Errorf("dockerd-rootless.sh ran with %q, want %q", start.Args, want)
	}
	if !strings.HasPrefix(DockerDataRoot, VolumeRoot+"/") {
		t.Errorf("the data root %s is not on the issue volume %s", DockerDataRoot, VolumeRoot)
	}
	if start.Home != Home || start.RuntimeDir != r.dir || !strings.HasSuffix(start.Path, ":/usr/sbin:/sbin") {
		t.Errorf("dockerd-rootless.sh ran with HOME=%q XDG_RUNTIME_DIR=%q PATH=%q, want HOME=%s, XDG_RUNTIME_DIR=%s and a PATH that ends in /usr/sbin:/sbin",
			start.Home, start.RuntimeDir, start.Path, Home, r.dir)
	}
	if want := "rootlesskit's child " + strconv.Itoa(start.PID) + " is in no user namespace of its own"; !strings.Contains(r.log.String(), want) {
		t.Errorf("the launcher's log does not say %q: it would end its own user namespace with dockerd; the log:\n%s", want, r.log.String())
	}
}

// After a cold start the docker directory still holds what the last activation's dockerd left: a
// pid file that names a process live in this one, a socket path and rootlesskit's state. The
// launcher clears them, so dockerd starts and serves; and when dockerd ends, the launcher starts it
// again. The fake refuses, as dockerd does, a pid file of a live process and a socket path that is
// taken, so a launcher that clears nothing gets no dockerd.
func TestTheActorsDockerdStartsAgainAfterAColdStartAndWhenItEnds(t *testing.T) {
	t.Parallel()
	r := newDockerRig(t)
	for name, body := range map[string]string{"docker.pid": strconv.Itoa(os.Getpid()), dockerSocketName: "", dockerChildPID: "1"} {
		path := filepath.Join(r.dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r.serve(t)
	r.served(t, 1)
	if want := "launcher: docker: cleared docker.pid, docker.sock, dockerd-rootless, which an earlier dockerd left in " + r.dir; !strings.Contains(r.log.String(), want) {
		t.Errorf("the launcher's log does not say %q; the log:\n%s", want, r.log.String())
	}
	first := r.starts(t)
	if len(first) != 1 {
		t.Fatalf("dockerd started %d times after the cold start, want once: %+v", len(first), first)
	}
	if err := syscall.Kill(first[0].PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	r.served(t, 2)
	again := r.starts(t)
	if len(again) != 2 || again[1].PID == first[0].PID {
		t.Fatalf("after dockerd ended it started %d times in all: %+v; want a second start", len(again), again)
	}
	if want := "launcher: docker: dockerd ended (signal: killed) after "; !strings.Contains(r.log.String(), want) {
		t.Errorf("the launcher's log does not say %q; the log:\n%s", want, r.log.String())
	}
}

// A worker image with no Docker layers has no dockerd-rootless.sh: the launcher says so and serves
// no dockerd, and its loop ends at once. An image with no docker directory is refused the same way.
func TestALauncherServesNoDockerdWhereTheImageHasNone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, says string
		change     func(r *dockerRig)
	}{
		{"no dockerd-rootless.sh", "launcher: docker: off reason=the image has no " + dockerProgram, func(r *dockerRig) {
			r.cfg.dockerProgram = filepath.Join(t.TempDir(), dockerProgram)
		}},
		{"no docker directory", "launcher: docker: off reason=the image has no directory", func(r *dockerRig) {
			if err := os.Remove(r.dir); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newDockerRig(t)
			tc.change(r)
			done := serveDocker(context.Background(), r.cfg, &roleLog{stdout: r.log, stderr: r.log}, &pidGuard{})
			select {
			case <-done:
			default:
				t.Fatalf("a launcher that serves no dockerd left its loop running")
			}
			if !strings.Contains(r.log.String(), tc.says) || len(r.starts(t)) != 0 {
				t.Errorf("the log is %q and dockerd started %d times; want a line holding %q and no start", r.log.String(), len(r.starts(t)), tc.says)
			}
		})
	}
}

// Every role of a launcher run with --docker is told the one socket, under the fixed root that no
// role's cover replaces or hides, and in the actor's network namespace, which no role leaves: each
// role reaches the same dockerd and the ports of the others' containers. A role of a launcher run
// without it is told no Docker host, whatever its start command carried.
func TestEveryRoleIsToldTheActorsDockerSocket(t *testing.T) {
	t.Parallel()
	carried := []string{"PATH=/usr/bin", DockerHostVariable + "=tcp://elsewhere:2375"}
	served := dockerEnv(slices.Clone(carried), true, FixedRoot)
	if got, want := shimwire.EnvValue(served, DockerHostVariable), "unix:///var/run/legion/docker/docker.sock"; got != want {
		t.Errorf("a role of a launcher serving dockerd is told %s=%q, want %q", DockerHostVariable, got, want)
	}
	if got := shimwire.EnvValue(served, "PATH"); got != "/usr/bin" {
		t.Errorf("the environment lost PATH (%q)", got)
	}
	if none := dockerEnv(slices.Clone(carried), false, FixedRoot); slices.ContainsFunc(none, func(entry string) bool { return strings.HasPrefix(entry, DockerHostVariable+"=") }) {
		t.Errorf("a role of a launcher serving no dockerd is told %v, want no %s", none, DockerHostVariable)
	}
	if DockerDir != "/var/run/legion/docker" {
		t.Errorf("DockerDir = %s, want the image's /var/run/legion/docker", DockerDir)
	}
	for _, replacement := range (Config{RolesDir: FixedRoot + "/roles"}).cover().replaced() {
		if rel, err := filepath.Rel(replacement.path, DockerDir); err == nil && filepath.IsLocal(rel) || replacement.path == DockerDir {
			t.Errorf("a role's cover replaces %s (kind %d), which holds the docker socket %s", replacement.path, replacement.kind, DockerDir)
		}
	}
	for _, microVM := range []bool{false, true} {
		attr := &syscall.SysProcAttr{}
		if err := applyRoleNamespace(attr, microVM); err != nil {
			t.Fatal(err)
		}
		if attr.Cloneflags&syscall.CLONE_NEWNET != 0 {
			t.Errorf("a role's namespaces (microVM %t) include a network namespace of its own, where no other role reaches its containers' ports", microVM)
		}
	}
	on := newSessionRig(t, Config{Docker: true})
	if got := on.told(1, "${"+DockerHostVariable+"-unset}", carried, ""); got != "unix:///var/run/legion/docker/docker.sock" {
		t.Errorf("a generation of a launcher run with --docker ran with %s=%q, want the actor's socket", DockerHostVariable, got)
	}
	off := newSessionRig(t, Config{})
	if got := off.told(1, "${"+DockerHostVariable+"-unset}", carried, ""); got != "unset" {
		t.Errorf("a generation of a launcher run without --docker ran with %s=%q, want no such variable", DockerHostVariable, got)
	}
}
