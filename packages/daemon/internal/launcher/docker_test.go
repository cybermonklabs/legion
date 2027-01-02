//go:build linux

package launcher

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"golang.org/x/sys/unix"
)

const (
	fakeDockerdEnv        = "LEGION_LAUNCHER_TEST_FAKE_DOCKERD"
	dockerdCoverEnv       = "LEGION_LAUNCHER_TEST_DOCKERD_COVER"
	dockerdCoverProbeEnv  = "LEGION_LAUNCHER_TEST_DOCKERD_COVER_PROBE"
	dockerdRootlesskitEnv = "LEGION_LAUNCHER_TEST_DOCKERD_ROOTLESSKIT"
)

func init() {
	mainHelpers[fakeDockerdEnv] = fakeDockerd
	mainHelpers[dockerdCoverEnv] = dockerdCover
	mainHelpers[dockerdCoverProbeEnv] = dockerdCoverProbe
	mainHelpers[dockerdRootlesskitEnv] = dockerdRootlesskitChild
}

type fakeDockerdStart struct {
	Args       []string `json:"args"`
	Home       string   `json:"home"`
	RuntimeDir string   `json:"runtimeDir"`
	StateDir   string   `json:"stateDir"`
	Dockerd    string   `json:"dockerd"`
	Child      string   `json:"child"`
	Path       string   `json:"path"`
	PID        int      `json:"pid"`
}

func fakeDockerd() {
	record := os.Getenv(fakeDockerdEnv)
	dir := os.Getenv("XDG_RUNTIME_DIR")
	state := cmp.Or(os.Getenv(dockerStateVariable), filepath.Join(dir, dockerStateDirName))
	line, err := json.Marshal(fakeDockerdStart{
		Args: os.Args[1:], Home: os.Getenv("HOME"), RuntimeDir: dir, StateDir: state,
		Dockerd: os.Getenv(dockerdVariable), Child: os.Getenv(dockerChildVariable), Path: os.Getenv("PATH"), PID: os.Getpid(),
	})
	if err != nil {
		os.Exit(2)
	}
	log, err := os.OpenFile(record, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0o600)
	if err != nil {
		os.Exit(2)
	}
	_, _ = log.Write(append(line, '\n'))
	_ = log.Close()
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
	if err := os.MkdirAll(state, 0o700); err != nil {
		os.Exit(4)
	}
	child := os.Getpid()
	if _, err := os.Stat(record + ".foreign"); err == nil {
		child = os.Getppid()
	}
	if err := os.WriteFile(filepath.Join(state, "child_pid"), []byte(strconv.Itoa(child)), 0o644); err != nil {
		os.Exit(4)
	}
	if os.Remove(record+".mute") == nil {
		time.Sleep(time.Hour)
		os.Exit(7)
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
	r.cfg = Config{RolesDir: filepath.Join(r.root, "roles"), PodUID: "actor-1", roleFixedRoot: r.root, dockerProgram: program, dockerRestartDelay: 10 * time.Millisecond,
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

func (r *dockerRig) startCount() int {
	body, err := os.ReadFile(r.record)
	if err != nil {
		return 0
	}
	return strings.Count(string(body), "\n")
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

func (r *dockerRig) said(t *testing.T, want string) {
	t.Helper()
	if !testwait.Holds(waitBound(t), 10*time.Millisecond, func() bool { return strings.Contains(r.log.String(), want) }) {
		t.Fatalf("the launcher's log does not say %q; the log:\n%s", want, r.log.String())
	}
}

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

func touch(t *testing.T, path string) {
	t.Helper()
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
}

// dockerd starts only once the issue volume is mounted, and then through dockerd-rootless.sh, whose
// child runs this binary's dockerd subcommand (DOCKERD) over the cover every role's namespace is
// built over, then dockerd with its data root on that volume and the image's daemon.json; HOME is
// the image's home, XDG_RUNTIME_DIR the docker directory, and rootlesskit's state is there too.
// The control is the wait itself: while the volume is not mounted no dockerd starts.
func TestTheActorsDockerdStartsWithItsDataRootOnTheIssueVolumeOnceItIsMounted(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := newDockerRig(t)
	r.mounted.Store(false)
	r.serve(t)
	r.said(t, "launcher: docker: dockerd waits until the issue volume is mounted at "+VolumeRoot)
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
	dockerd := []string{"--", "--config-file", "/usr/share/legion/docker/daemon.json", "--data-root", "/legion/.docker"}
	if len(start.Args) < 2+len(dockerd) || !slices.Equal(start.Args[:2], []string{"launcher", "dockerd"}) || !slices.Equal(start.Args[len(start.Args)-len(dockerd):], dockerd) {
		t.Fatalf("dockerd-rootless.sh ran with %q, want launcher dockerd, the cover's flags and then %q", start.Args, dockerd)
	}
	flags := flag.NewFlagSet("launcher "+DockerdSubcommand, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	read := RoleCoverFlags(flags)
	if err := flags.Parse(start.Args[2 : len(start.Args)-len(dockerd)]); err != nil || flags.NArg() != 0 {
		t.Fatalf("the cover's flags %q are refused or leave %q: %v", start.Args[2:len(start.Args)-len(dockerd)], flags.Args(), err)
	}
	if got, roles := read(), r.cfg.cover(); got != roles {
		t.Errorf("dockerd's start covers %+v, want the cover every role's namespace is built over, %+v", got, roles)
	}
	if start.Dockerd != self || start.Child != "" {
		t.Errorf("dockerd-rootless.sh ran with DOCKERD=%q and %s=%q, want DOCKERD this binary %s and no child marker", start.Dockerd, dockerChildVariable, start.Child, self)
	}
	if start.Home != Home || start.RuntimeDir != r.dir || start.StateDir != filepath.Join(r.dir, "dockerd-rootless") || !strings.HasSuffix(start.Path, ":/usr/sbin:/sbin") {
		t.Errorf("dockerd-rootless.sh ran with HOME=%q XDG_RUNTIME_DIR=%q rootlesskit's state %q PATH=%q, want HOME=%s, XDG_RUNTIME_DIR=%s, the state under it and a PATH that ends in /usr/sbin:/sbin",
			start.Home, start.RuntimeDir, start.StateDir, start.Path, Home, r.dir)
	}
	r.said(t, "rootlesskit's child "+strconv.Itoa(start.PID)+" is in no user namespace of its own")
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

// A dockerd that lives and never answers would keep Docker from every role until the actor stops:
// at the readiness bound the launcher ends it, and starts another, which serves. The fake's first
// start writes its pid file and rootlesskit's child and opens no socket.
func TestTheLauncherEndsADockerdThatNeverAnswersAndStartsAnother(t *testing.T) {
	t.Parallel()
	r := newDockerRig(t)
	r.cfg.dockerReadyBound = 300 * time.Millisecond
	touch(t, r.record+".mute")
	r.serve(t)
	r.served(t, 1)
	sock := filepath.Join(r.dir, dockerSocketName)
	for _, want := range []string{"launcher: docker: dockerd does not answer at " + sock + ": no answer within 300ms", "; the launcher ends it", "launcher: docker: dockerd ended (signal: terminated) after "} {
		if !strings.Contains(r.log.String(), want) {
			t.Errorf("the launcher's log does not say %q; the log:\n%s", want, r.log.String())
		}
	}
	if starts := r.starts(t); len(starts) != 2 {
		t.Errorf("dockerd started %d times, want the mute one and then one that serves: %+v", len(starts), starts)
	}
}

// What an earlier dockerd left in the docker directory and the launcher cannot remove would turn
// the next dockerd away, or name the last one's child for this one's: no dockerd starts while it is
// there. Once it can be removed, dockerd starts and serves.
func TestTheLauncherStartsNoDockerdWhileWhatAnEarlierOneLeftCannotBeCleared(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root removes a file from a directory whose mode forbids it")
	}
	r := newDockerRig(t)
	stuck := filepath.Join(r.dir, "stuck")
	if err := os.Mkdir(stuck, 0o700); err != nil {
		t.Fatal(err)
	}
	touch(t, filepath.Join(stuck, "left"))
	if err := os.Chmod(stuck, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stuck, 0o700) })
	r.serve(t)
	r.said(t, "launcher: docker: dockerd did not start: ")
	if n := r.startCount(); n != 0 {
		t.Fatalf("dockerd started %d times while what an earlier one left could not be cleared; the log:\n%s", n, r.log.String())
	}
	if err := os.Chmod(stuck, 0o700); err != nil {
		t.Fatal(err)
	}
	r.served(t, 1)
}

// rootlesskit's child_pid lies in the docker directory, which every role can write: the launcher
// holds the user namespace of the process it names only when that process is rootlesskit's own
// child. The fake names its parent, the launcher, which is no child of rootlesskit.
func TestTheLauncherHoldsNoNamespaceOfAProcessThatIsNoChildOfRootlesskit(t *testing.T) {
	t.Parallel()
	r := newDockerRig(t)
	touch(t, r.record+".foreign")
	r.serve(t)
	r.served(t, 1)
	starts := r.starts(t)
	r.said(t, fmt.Sprintf("rootlesskit's child %d is no child of rootlesskit %d", os.Getpid(), starts[0].PID))
}

// The launcher holds rootlesskit's user namespace while dockerd still lives, even one that never
// answers, and starts no dockerd until what the last one left there is ended: it tries the end
// again until it succeeds. The hold refuses a process that no longer lives, as the namespace file
// of one does, so only a hold taken before the mute dockerd was ended has anything to end.
func TestNoDockerdStartsUntilWhatTheLastOneLeftIsEnded(t *testing.T) {
	t.Parallel()
	r := newDockerRig(t)
	r.cfg.dockerReadyBound = 300 * time.Millisecond
	touch(t, r.record+".mute")
	held := filepath.Join(t.TempDir(), "user")
	touch(t, held)
	r.cfg.dockerHoldNamespace = func(pid int) (*os.File, error) {
		if err := syscall.Kill(pid, 0); err != nil {
			return nil, fmt.Errorf("process %d: %w", pid, err)
		}
		return os.Open(held)
	}
	var mu sync.Mutex
	var startsAtEnd []int
	r.cfg.dockerEndNamespace = func(*os.File) error {
		mu.Lock()
		defer mu.Unlock()
		startsAtEnd = append(startsAtEnd, r.startCount())
		if len(startsAtEnd) == 1 {
			return errors.New("a planted survivor")
		}
		return nil
	}
	r.serve(t)
	r.served(t, 1)
	r.said(t, `launcher: docker: what dockerd left still runs ("a planted survivor"); no dockerd starts until it is ended`)
	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(startsAtEnd, []int{1, 1}) {
		t.Errorf("the launcher ended what dockerd left with %v dockerd starts at each try, want two tries, both before the second start; the log:\n%s", startsAtEnd, r.log.String())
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
// role reaches the same dockerd and the ports of the others' containers. A Docker CLI context its
// start command carried, which the CLI takes over DOCKER_HOST, is dropped. A role of a launcher run
// without it keeps the Docker host and context its start command carried.
func TestEveryRoleIsToldTheActorsDockerSocket(t *testing.T) {
	t.Parallel()
	carried := []string{"PATH=/usr/bin", DockerHostVariable + "=tcp://elsewhere:2375", "DOCKER_CONTEXT=elsewhere"}
	served := dockerEnv(slices.Clone(carried), true, FixedRoot)
	if got, want := shimwire.EnvValue(served, DockerHostVariable), "unix:///var/run/legion/docker/docker.sock"; got != want {
		t.Errorf("a role of a launcher serving dockerd is told %s=%q, want %q", DockerHostVariable, got, want)
	}
	if slices.ContainsFunc(served, func(entry string) bool { return strings.HasPrefix(entry, "DOCKER_CONTEXT=") }) {
		t.Errorf("a role of a launcher serving dockerd keeps DOCKER_CONTEXT, which the Docker CLI takes over %s: %v", DockerHostVariable, served)
	}
	if got := shimwire.EnvValue(served, "PATH"); got != "/usr/bin" {
		t.Errorf("the environment lost PATH (%q)", got)
	}
	if none := dockerEnv(slices.Clone(carried), false, FixedRoot); !slices.Equal(none, carried) {
		t.Errorf("a role of a launcher serving no dockerd is told %v, want what its start command carried, %v", none, carried)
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
	if got := off.told(1, "${"+DockerHostVariable+"-unset}", carried, ""); got != "tcp://elsewhere:2375" {
		t.Errorf("a generation of a launcher run without --docker ran with %s=%q, want the one its start command carried", DockerHostVariable, got)
	}
}

type dockerdCoverPlan struct {
	Cover     RoleCover
	System    string
	Argv      []string
	Report    string
	Baits     []string
	Workspace string
	Scratch   string
	Bind      string
	Covered   []string
	Control   bool
}

type dockerdCoverReport struct {
	Args      []string `json:"args"`
	Read      []string `json:"read"`
	Workspace string   `json:"workspace"`
	Revealed  []string `json:"revealed"`
	Uncovered []string `json:"uncovered"`
	BindErr   string   `json:"bindErr"`
	Processes int      `json:"processes"`
	Reached   []string `json:"reached"`
}

func readDockerdCoverPlan(variable string) dockerdCoverPlan {
	var plan dockerdCoverPlan
	if err := json.Unmarshal([]byte(os.Getenv(variable)), &plan); err != nil {
		fmt.Println(variable+":", err)
		os.Exit(1)
	}
	plan.Cover.systemRoot = plan.System
	return plan
}

func writeDockerdCoverReport(plan dockerdCoverPlan, report dockerdCoverReport) {
	encoded, err := json.Marshal(report)
	if err == nil {
		err = os.WriteFile(plan.Report, encoded, 0o600)
	}
	if err != nil {
		fmt.Println("dockerd cover probe:", err)
		os.Exit(1)
	}
}

func dockerdRootlesskitChild() {
	plan := readDockerdCoverPlan(dockerdRootlesskitEnv)
	if plan.Control {
		writeDockerdCoverReport(plan, probeDockerdView(plan))
		return
	}
	self, err := os.Executable()
	if err != nil {
		fmt.Println("rootlesskit's child:", err)
		os.Exit(1)
	}
	child := exec.Command(self)
	child.Env = append(shimwire.WithoutEnv(os.Environ(), dockerdRootlesskitEnv), dockerdCoverEnv+"="+os.Getenv(dockerdRootlesskitEnv))
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	if err := child.Run(); err != nil {
		fmt.Println("rootlesskit's child:", err)
		os.Exit(1)
	}
}

func dockerdCover() {
	plan := readDockerdCoverPlan(dockerdCoverEnv)
	code, err := Dockerd(plan.Cover, plan.Argv)
	if err != nil {
		fmt.Println(err)
		os.Exit(1)
	}
	os.Exit(code)
}

func dockerdCoverProbe() {
	plan := readDockerdCoverPlan(dockerdCoverProbeEnv)
	writeDockerdCoverReport(plan, probeDockerdView(plan))
}

func probeDockerdView(plan dockerdCoverPlan) dockerdCoverReport {
	report := dockerdCoverReport{Args: os.Args[1:]}
	for _, bait := range plan.Baits {
		if _, err := os.ReadFile(bait); err == nil {
			report.Read = append(report.Read, bait)
		}
	}
	if body, err := os.ReadFile(plan.Workspace); err == nil {
		report.Workspace = string(body)
	}
	if err := unix.Mount(plan.Scratch, plan.Bind, "", unix.MS_BIND, ""); err != nil {
		report.BindErr = err.Error()
	} else {
		for _, bait := range plan.Baits {
			if rel, err := filepath.Rel(plan.Scratch, bait); err == nil && filepath.IsLocal(rel) {
				if _, err := os.ReadFile(filepath.Join(plan.Bind, rel)); err == nil {
					report.Revealed = append(report.Revealed, bait)
				}
			}
		}
	}
	for _, path := range plan.Covered {
		if unix.Unmount(path, 0) == nil {
			report.Uncovered = append(report.Uncovered, path)
		}
	}
	proc := filepath.Join(plan.System, "proc")
	var fs unix.Statfs_t
	if unix.Statfs(proc, &fs) != nil || fs.Type != unix.PROC_SUPER_MAGIC {
		proc = "/proc"
	}
	entries, _ := os.ReadDir(proc)
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		report.Processes++
		for _, bait := range plan.Baits {
			if _, err := os.ReadFile(filepath.Join(proc, entry.Name(), "root", bait)); err == nil {
				report.Reached = append(report.Reached, fmt.Sprintf("%d root %s", pid, bait))
			}
		}
		reached := make(chan []string)
		go func() {
			runtime.LockOSThread()
			reached <- reachThroughMounts(plan, filepath.Join(proc, entry.Name(), "ns", "mnt"), pid)
		}()
		report.Reached = append(report.Reached, <-reached...)
	}
	return report
}

func reachThroughMounts(plan dockerdCoverPlan, namespace string, pid int) []string {
	mounts, err := unix.Open(namespace, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil
	}
	defer func() { _ = unix.Close(mounts) }()
	if unix.Unshare(unix.CLONE_FS) != nil || unix.Setns(mounts, unix.CLONE_NEWNS) != nil {
		return nil
	}
	var reached []string
	look := func(how string) {
		for _, bait := range plan.Baits {
			if _, err := os.ReadFile(bait); err == nil {
				reached = append(reached, fmt.Sprintf("%d %s %s", pid, how, bait))
			}
		}
	}
	look("setns")
	for _, path := range plan.Covered {
		_ = unix.Unmount(path, unix.MNT_DETACH)
	}
	look("setns+unmount")
	return reached
}

type dockerdViewRig struct {
	self, proc string
	plan       dockerdCoverPlan
	seen       int
}

func newDockerdViewRig(t *testing.T) *dockerdViewRig {
	t.Helper()
	requireRoleNamespaces(t)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := namespaceScratch(t, "")
	cover := coverUnder(t, dir)
	system := filepath.Join(dir, "system")
	useRoleSystemRoot(t, &cover, system)
	r := &dockerdViewRig{self: self, proc: filepath.Join(system, "proc"), plan: dockerdCoverPlan{
		Cover:     cover,
		System:    system,
		Argv:      []string{"--config-file", DockerConfigFile, "--data-root", DockerDataRoot},
		Workspace: filepath.Join(dir, "workspaces", "acme", "widgets", "marker"),
		Scratch:   dir,
		Bind:      t.TempDir(),
	}}
	for _, replaced := range cover.replaced() {
		if replaced.kind != roleProc {
			r.plan.Covered = append(r.plan.Covered, replaced.path)
		}
	}
	for what, baits := range plantReplacedBait(t, cover, system, time.Now()) {
		for _, bait := range baits {
			if body, err := os.ReadFile(bait.path); err != nil || string(body) != bait.content {
				t.Fatalf("control: the launcher reads %s (%s) as %q, %v; want %q", bait.path, what, body, err, bait.content)
			}
			r.plan.Baits = append(r.plan.Baits, bait.path)
			if !strings.HasPrefix(bait.path, r.proc+"/") {
				r.seen++
			}
		}
	}
	mkdirFixture(t, filepath.Dir(r.plan.Workspace))
	if err := os.WriteFile(r.plan.Workspace, []byte("workspace"), 0o600); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *dockerdViewRig) run(t *testing.T, control bool) dockerdCoverReport {
	t.Helper()
	plan := r.plan
	plan.Control = control
	plan.Report = filepath.Join(t.TempDir(), "report.json")
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nunset " + dockerdCoverEnv + "\n" + dockerdCoverProbeEnv + "=" + shellprefix.Literal(string(encoded)) + " exec " + shellprefix.Literal(r.self) + " \"$@\"\n"
	if err := testexec.WriteFile(filepath.Join(bin, "dockerd"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	helper := exec.CommandContext(testwait.Context(t), r.self)
	helper.Env = append(os.Environ(), dockerdRootlesskitEnv+"="+string(encoded), dockerChildVariable+"=1", "PATH="+bin+":"+os.Getenv("PATH"))
	helper.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	if out, err := helper.CombinedOutput(); err != nil {
		t.Fatalf("rootlesskit's stand-in child (control %t): %v: %s", control, err, out)
	}
	body, err := os.ReadFile(plan.Report)
	if err != nil {
		t.Fatalf("the probe (control %t) wrote no report: %v", control, err)
	}
	var report dockerdCoverReport
	if err := json.Unmarshal(body, &report); err != nil {
		t.Fatal(err)
	}
	return report
}

func (r *dockerdViewRig) withoutProc(found []string) []string {
	return slices.DeleteFunc(slices.Clone(found), func(entry string) bool { return strings.Contains(entry, r.proc+"/") })
}

// dockerd-rootless.sh's child runs this binary's dockerd subcommand, which covers what every role's
// cover replaces and execs dockerd in a copy of those mounts that a user namespace of its own locks,
// the view dockerd, containerd and every container's bind mounts take. A stand-in dockerd, started as
// rootlesskit's child is, reads no bait save under the container's /proc, which a microVM's role sees
// too; a bind that takes no mount under it is refused, and no cover can be unmounted.
func TestDockerdSeesNothingThatEveryRolesCoverHides(t *testing.T) {
	t.Parallel()
	r := newDockerdViewRig(t)
	report := r.run(t, false)
	if !slices.Equal(report.Args, r.plan.Argv) {
		t.Errorf("dockerd ran with %q, want %q", report.Args, r.plan.Argv)
	}
	if report.Workspace != "workspace" {
		t.Errorf("dockerd reads the workspace's marker as %q, want it readable: a bind mount of the workspace would show a container nothing", report.Workspace)
	}
	if read := r.withoutProc(report.Read); len(read) != 0 {
		t.Errorf("dockerd reads %d of the %d baits that every role's cover hides: %q", len(read), r.seen, read)
	}
	if revealed := r.withoutProc(report.Revealed); len(revealed) != 0 || report.BindErr != unix.EINVAL.Error() {
		t.Errorf("a bind of %s that takes no mount under it shows dockerd %d of the %d baits under the covers (%q), refused with %q; want it refused with %q",
			r.plan.Scratch, len(revealed), r.seen, revealed, report.BindErr, unix.EINVAL.Error())
	}
	if len(report.Uncovered) != 0 {
		t.Errorf("dockerd unmounts the covers over %q", report.Uncovered)
	}
}

// A container of the actor's dockerd run with --privileged and dockerd's /proc bound in reaches no
// bait under every role's cover: for each process that /proc shows, it reads below the process's root,
// enters its mount namespace, and unmounts each cover there. The control runs the same probe as
// rootlesskit's child, in its user namespace and with its view, where it reaches them.
func TestAPrivilegedContainerOfTheActorsDockerdReachesNoRolesFiles(t *testing.T) {
	t.Parallel()
	r := newDockerdViewRig(t)
	control := r.run(t, true)
	if reached := r.withoutProc(control.Reached); len(reached) == 0 {
		t.Fatalf("control: the probe run as rootlesskit's child reaches no bait through the %d processes it sees, so a clean sweep proves nothing", control.Processes)
	}
	report := r.run(t, false)
	if report.Processes == 0 {
		t.Fatal("the probe saw no process in dockerd's /proc, so it tried nothing")
	}
	if reached := r.withoutProc(report.Reached); len(reached) != 0 {
		t.Errorf("a privileged container reaches %d baits under every role's cover (%d planted) through the %d processes dockerd's /proc shows: %q", len(reached), r.seen, report.Processes, reached)
	}
}
