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
	"io/fs"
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
	childFile := filepath.Join(state, "child_pid")
	var made error
	if target, err := os.ReadFile(record + ".link"); err == nil {
		made = os.Symlink(string(target), childFile)
	} else if _, err := os.Stat(record + ".fifo"); err == nil {
		made = unix.Mkfifo(childFile, 0o600)
	} else {
		made = os.WriteFile(childFile, []byte(strconv.Itoa(child)), 0o644)
	}
	if made != nil {
		os.Exit(4)
	}
	if os.Remove(record+".mute") == nil {
		time.Sleep(time.Hour)
		os.Exit(7)
	}
	listener, err := net.Listen("unix", filepath.Join(filepath.Dir(dir), dockerDirName, dockerSocketName))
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
	root, dir, run, record string
	mounted                atomic.Bool
	log                    *lockedBuffer
	cfg                    Config
}

func newDockerRig(t *testing.T) *dockerRig {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := &dockerRig{root: testtmp.Dir(t, filepath.Join(dockerRunDirName, dockerChildPID)), log: &lockedBuffer{}}
	r.dir, r.run = filepath.Join(r.root, dockerDirName), filepath.Join(r.root, dockerRunDirName)
	for _, dir := range []string{r.dir, r.run} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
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

func (r *dockerRig) answers(t *testing.T) {
	t.Helper()
	sock := filepath.Join(r.dir, dockerSocketName)
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	defer client.CloseIdleConnections()
	if !testwait.Holds(waitBound(t), 10*time.Millisecond, func() bool {
		answer, err := dockerPing(context.Background(), client)
		return err == nil && answer == "OK"
	}) {
		t.Fatalf("no dockerd answers GET /_ping at %s; it started %d times; the log:\n%s", sock, r.startCount(), r.log.String())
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
// built over and the issue volume's reviews directory, then dockerd with its data root on that volume
// and the image's daemon.json, serving the socket its start made (--host fd://); HOME is the image's
// home, XDG_RUNTIME_DIR the runtime directory beside the docker directory, and rootlesskit's state is
// there too. The control is the wait itself: no dockerd starts before it.
func TestTheActorsDockerdStartsWithItsDataRootOnTheIssueVolumeOnceItIsMounted(t *testing.T) {
	t.Parallel()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	r := newDockerRig(t)
	r.cfg.Workspace = filepath.Join(r.root, "state", "workspaces", "acme", "widgets", "acme-1")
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
	dockerd := []string{"--", "--config-file", "/usr/share/legion/docker/daemon.json", "--data-root", "/legion/.docker", "--host", "fd://"}
	if len(start.Args) < 2+len(dockerd) || !slices.Equal(start.Args[:2], []string{"launcher", "dockerd"}) || !slices.Equal(start.Args[len(start.Args)-len(dockerd):], dockerd) {
		t.Fatalf("dockerd-rootless.sh ran with %q, want launcher dockerd, the cover's flags and then %q", start.Args, dockerd)
	}
	flags := flag.NewFlagSet("launcher "+DockerdSubcommand, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	read := RoleCoverFlags(flags)
	reviews := flags.String(DockerdReviewsFlag, "", "")
	if err := flags.Parse(start.Args[2 : len(start.Args)-len(dockerd)]); err != nil || flags.NArg() != 0 {
		t.Fatalf("the cover's flags %q are refused or leave %q: %v", start.Args[2:len(start.Args)-len(dockerd)], flags.Args(), err)
	}
	if got, roles := read(), r.cfg.cover(); got != roles {
		t.Errorf("dockerd's start covers %+v, want the cover every role's namespace is built over, %+v", got, roles)
	}
	if want := filepath.Join(r.root, "state", "reviews"); *reviews != want {
		t.Errorf("dockerd's start covers the reviews directory %q, want the issue volume's %q, which every role's start covers", *reviews, want)
	}
	if start.Dockerd != self || start.Child != "" {
		t.Errorf("dockerd-rootless.sh ran with DOCKERD=%q and %s=%q, want DOCKERD this binary %s and no child marker", start.Dockerd, dockerChildVariable, start.Child, self)
	}
	if start.Home != Home || start.RuntimeDir != r.run || start.StateDir != filepath.Join(r.run, "dockerd-rootless") || !strings.HasSuffix(start.Path, ":/usr/sbin:/sbin") {
		t.Errorf("dockerd-rootless.sh ran with HOME=%q XDG_RUNTIME_DIR=%q rootlesskit's state %q PATH=%q, want HOME=%s, XDG_RUNTIME_DIR=%s, the state under it and a PATH that ends in /usr/sbin:/sbin",
			start.Home, start.RuntimeDir, start.StateDir, start.Path, Home, r.run)
	}
	r.said(t, "rootlesskit's child "+strconv.Itoa(start.PID)+" is in no user namespace of its own")
}

// After a cold start the docker and runtime directories still hold what the last activation's
// dockerd left: a socket path, a pid file that names a process live in this one, and rootlesskit's
// state. The launcher clears them, so dockerd starts and serves; and when dockerd ends, the launcher
// starts it again. The fake refuses, as dockerd does, a pid file of a live process and a socket path
// that is taken, so a launcher that clears nothing gets no dockerd.
func TestTheActorsDockerdStartsAgainAfterAColdStartAndWhenItEnds(t *testing.T) {
	t.Parallel()
	r := newDockerRig(t)
	for path, body := range map[string]string{filepath.Join(r.run, "docker.pid"): strconv.Itoa(os.Getpid()), filepath.Join(r.dir, dockerSocketName): "", filepath.Join(r.run, dockerChildPID): "1"} {
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	r.serve(t)
	r.served(t, 1)
	for _, want := range []string{"launcher: docker: cleared docker.sock, which an earlier dockerd left in " + r.dir,
		"launcher: docker: cleared docker.pid, dockerd-rootless, which an earlier dockerd left in " + r.run} {
		if !strings.Contains(r.log.String(), want) {
			t.Errorf("the launcher's log does not say %q; the log:\n%s", want, r.log.String())
		}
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
	r.cfg.dockerReadyBound = 3 * time.Second
	touch(t, r.record+".mute")
	r.serve(t)
	r.served(t, 1)
	sock := filepath.Join(r.dir, dockerSocketName)
	for _, want := range []string{"launcher: docker: dockerd does not answer at " + sock + ": no answer within 3s", "; the launcher ends it", "launcher: docker: dockerd ended (signal: terminated) after "} {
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

// A process of the last dockerd that the launcher did not end holds the lock of dockerd's runtime
// directory, and the socket and runtime state are still its own: the launcher clears nothing and
// starts no dockerd while it holds it. Once it lets go, dockerd starts and serves, and the lock
// file is still the one it held.
func TestTheLauncherClearsNothingWhileAProcessOfTheLastDockerdHoldsItsLock(t *testing.T) {
	t.Parallel()
	r := newDockerRig(t)
	lock := filepath.Join(r.run, dockerdLockName)
	left := []string{filepath.Join(r.dir, dockerSocketName), filepath.Join(r.run, "docker.pid")}
	for _, path := range append(left, lock) {
		touch(t, path)
	}
	survivor, err := unix.Open(lock, unix.O_RDONLY|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = unix.Close(survivor) })
	if err := unix.Flock(survivor, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	r.serve(t)
	r.said(t, "launcher: docker: dockerd did not start: a process of the last dockerd still holds "+lock)
	if n := r.startCount(); n != 0 {
		t.Fatalf("dockerd started %d times while a process of the last one held its lock; the log:\n%s", n, r.log.String())
	}
	for _, path := range left {
		if _, err := os.Lstat(path); err != nil {
			t.Errorf("the launcher removed %s, which the process that holds the last dockerd's lock still uses: %v", path, err)
		}
	}
	if err := unix.Flock(survivor, unix.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	r.served(t, 1)
	var held, kept unix.Stat_t
	if err := unix.Fstat(survivor, &held); err != nil {
		t.Fatal(err)
	}
	if err := unix.Stat(lock, &kept); err != nil || kept.Dev != held.Dev || kept.Ino != held.Ino {
		t.Errorf("after its clear the launcher left %s as another file or none (%v): the next dockerd's start would lock an inode no process of the last one holds", lock, err)
	}
}

// Only rootlesskit writes its child_pid, in a directory no role or container sees: the launcher still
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

// Should anything but rootlesskit put a link to a file that only the launcher reads, or a pipe, at
// rootlesskit's child_pid, the launcher takes neither as rootlesskit's child, quotes nothing it
// read, and still serves dockerd: a read that followed the link would log the file, and one that
// opened the pipe would wait until the actor stopped.
func TestTheLauncherTakesNoLinkOrPipeForRootlesskitsChild(t *testing.T) {
	t.Parallel()
	secret := "a sibling role's token " + strconv.FormatInt(time.Now().UnixNano(), 10)
	for _, tc := range []struct{ name, marker, says string }{
		{"a link", ".link", "too many levels of symbolic links"},
		{"a pipe", ".fifo", "rootlesskit's child file is no regular file"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newDockerRig(t)
			target := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(target, []byte(secret), 0o600); err != nil {
				t.Fatal(err)
			}
			var body []byte
			if tc.marker == ".link" {
				body = []byte(target)
			}
			if err := os.WriteFile(r.record+tc.marker, body, 0o600); err != nil {
				t.Fatal(err)
			}
			r.serve(t)
			r.served(t, 1)
			r.said(t, tc.says)
			if strings.Contains(r.log.String(), secret) {
				t.Errorf("the launcher's log quotes the file rootlesskit's child_pid links to; the log:\n%s", r.log.String())
			}
		})
	}
}

// The launcher holds rootlesskit's user namespace while dockerd still lives, even one that never
// answers, and starts no dockerd until what the last one left there is ended: it tries the end
// again until it succeeds. The hold refuses a process that no longer lives, as the namespace file
// of one does, so only a hold taken before the mute dockerd was ended has anything to end.
func TestNoDockerdStartsUntilWhatTheLastOneLeftIsEnded(t *testing.T) {
	t.Parallel()
	r := newDockerRig(t)
	r.cfg.dockerReadyBound = 3 * time.Second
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
// no dockerd, and its loop ends at once. An image with no docker or runtime directory is refused
// the same way.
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
		{"no runtime directory", "for dockerd's runtime directory", func(r *dockerRig) {
			if err := os.Remove(r.run); err != nil {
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
	if DockerDir != "/var/run/legion/docker" || DockerRunDir != "/var/run/legion/dockerd" {
		t.Errorf("DockerDir = %s and DockerRunDir = %s, want the image's /var/run/legion/docker and /var/run/legion/dockerd", DockerDir, DockerRunDir)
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

// The launcher's own environment may hold what a container must not read, as dockerd's environment
// can be read, and rootlesskit's settings, which dockerd-rootless.sh takes over the launcher's state
// directory and network, and this binary's init marker, which would skip dockerd's own PID namespace.
// dockerd's environment carries none of them: only the launcher's locale and proxy, and its own.
func TestDockerdTakesNothingOfTheLaunchersEnvironmentButItsLocaleAndProxy(t *testing.T) {
	t.Parallel()
	carried := []string{"PATH=/usr/bin", "LANG=C.UTF-8", "HTTPS_PROXY=http://proxy:3128", "AWS_SECRET_ACCESS_KEY=a-secret", "LEGION_LAUNCHER_TOKEN=a-token",
		dockerdInitVariable + "=1", "DOCKERD_ROOTLESS_ROOTLESSKIT_FLAGS=--version", dockerStateVariable + "=/elsewhere", dockerChildVariable + "=1",
		"_DOCKERD_ROOTLESS_SELINUX=1", "ROOTLESSKIT_STATE_DIR=/elsewhere", dockerdVariable + "=/bin/false"}
	env := dockerdEnv(carried, "/run/docker", "/usr/bin/legion")
	for name, want := range map[string]string{"PATH": "/usr/bin:/usr/sbin:/sbin", "LANG": "C.UTF-8", "HTTPS_PROXY": "http://proxy:3128", "HOME": Home, "XDG_RUNTIME_DIR": "/run/docker",
		dockerStateVariable: "/run/docker/" + dockerStateDirName, dockerdVariable: "/usr/bin/legion"} {
		if got := shimwire.EnvValue(env, name); got != want {
			t.Errorf("dockerd runs with %s=%q, want %q", name, got, want)
		}
	}
	for _, name := range []string{"AWS_SECRET_ACCESS_KEY", "LEGION_LAUNCHER_TOKEN", dockerdInitVariable, "DOCKERD_ROOTLESS_ROOTLESSKIT_FLAGS", dockerChildVariable, "_DOCKERD_ROOTLESS_SELINUX", "ROOTLESSKIT_STATE_DIR"} {
		if slices.ContainsFunc(env, func(entry string) bool { return strings.HasPrefix(entry, name+"=") }) {
			t.Errorf("dockerd runs with %s from the launcher's environment: %q", name, env)
		}
	}
	if len(env) != 7 {
		t.Errorf("dockerd runs with %d variables, want the 7 above: %q", len(env), env)
	}
}

// An actor's launcher run with --docker serves its dockerd once the adoption names the issue's
// workspace. The control is the same actor launcher run without the flag, which starts no dockerd.
func TestAnActorLauncherRunWithDockerServesADockerd(t *testing.T) {
	t.Parallel()
	for _, docker := range []bool{false, true} {
		r := newDockerRig(t)
		ctx, cancel := context.WithCancel(testwait.Context(t))
		a := startActorLauncher(t, ctx, shimwire.LauncherHelloAck{ActorFrames: true}, func(c *Config) {
			c.Docker, c.roleFixedRoot, c.dockerProgram = docker, r.root, r.cfg.dockerProgram
			c.dockerRestartDelay, c.volumeMounted = r.cfg.dockerRestartDelay, r.cfg.volumeMounted
			c.Stdout, c.Stderr = r.log, r.log
		})
		received(ctx, t, a.daemon.hellos, a.done, "the actor hello")
		received(ctx, t, a.daemon.hellos, a.done, "the controller's hello")
		if docker {
			r.answers(t)
		} else {
			time.Sleep(2 * dockerVolumePoll)
			if n := r.startCount(); n != 0 {
				t.Errorf("an actor launcher run without --docker started dockerd %d times; the log:\n%s", n, r.log.String())
			}
		}
		cancel()
		if err := <-a.done; err != nil && !errors.Is(err, context.Canceled) {
			t.Errorf("Run (docker %t) = %v", docker, err)
		}
	}
}

type dockerdCoverPlan struct {
	Cover      RoleCover
	System     string
	Argv       []string
	Report     string
	Baits      []string
	Workspace  string
	Scratch    string
	Bind       string
	SocketBind string
	Covered    []string
	Reviews    string
	RunDir     string
	Sockets    string
	State      string
	Init       string
	Control    bool
}

type dockerdCoverReport struct {
	Args          []string `json:"args"`
	Read          []string `json:"read"`
	Workspace     string   `json:"workspace"`
	Revealed      []string `json:"revealed"`
	Uncovered     []string `json:"uncovered"`
	BindErr       string   `json:"bindErr"`
	Processes     int      `json:"processes"`
	Reached       []string `json:"reached"`
	FDLinks       int      `json:"fdLinks"`
	FDReached     []string `json:"fdReached"`
	RuntimeLocked bool     `json:"runtimeLocked"`
	LockTries     string   `json:"lockTries"`
	Sockets       []string `json:"sockets"`
	PeerTried     []string `json:"peerTried"`
	PeerReached   []string `json:"peerReached"`
	Kernel        string   `json:"kernel"`
	NSList        []string `json:"nsList"`
	NSReached     []string `json:"nsReached"`
	SocketTries   string   `json:"socketTries"`
	BoundTries    string   `json:"boundTries"`
	ListenFD      string   `json:"listenFD"`
	Listen        string   `json:"listen"`
	StateEntries  []string `json:"stateEntries"`
	API           string   `json:"api"`
	NetNS         string   `json:"netns"`
	RunWritable   string   `json:"runWritable"`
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
	if err := standInRootlesskitState(plan.State); err != nil {
		fmt.Println("rootlesskit's child:", err)
		os.Exit(1)
	}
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
	if plan.Init != "" {
		child.Env = append(child.Env, dockerdInitVariable+"=1")
		child.SysProcAttr = &syscall.SysProcAttr{Cloneflags: syscall.CLONE_NEWPID | syscall.CLONE_NEWNS}
	}
	if plan.Init == "ended" {
		read, write, err := os.Pipe()
		if err != nil {
			fmt.Println("rootlesskit's child:", err)
			os.Exit(1)
		}
		_ = write.Close()
		child.ExtraFiles = []*os.File{read}
	}
	child.Stdout, child.Stderr = os.Stdout, os.Stderr
	if err := child.Run(); err != nil {
		fmt.Println("rootlesskit's child:", err)
		os.Exit(1)
	}
}

// standInRootlesskitState does what rootlesskit's child does in its state directory: it listens on
// its port driver's socket, whose peer is this process, in the mount namespace that lacks the
// covers, and binds its network namespace there (--detach-netns).
func standInRootlesskitState(state string) error {
	port := filepath.Join(state, ".bp.sock")
	if err := os.Remove(port); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	listener, err := net.Listen("unix", port)
	if err != nil {
		return err
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.Close()
		}
	}()
	netns := filepath.Join(state, "netns")
	if err := os.WriteFile(netns, nil, 0o600); err != nil {
		return err
	}
	return unix.Mount("/proc/self/ns/net", netns, "", unix.MS_BIND, "")
}

func dockerdCover() {
	plan := readDockerdCoverPlan(dockerdCoverEnv)
	code, err := Dockerd(plan.Cover, plan.Reviews, plan.Argv)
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
	if fd, err := unix.Open(filepath.Join(plan.RunDir, dockerdLockName), unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0); err == nil {
		report.RuntimeLocked = errors.Is(unix.Flock(fd, unix.LOCK_EX|unix.LOCK_NB), unix.EWOULDBLOCK)
		_ = unix.Close(fd)
	}
	report.LockTries = tryLockSwap(filepath.Join(plan.RunDir, dockerdLockName))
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
	probeDescriptors(plan, proc, &report)
	report.ListenFD, report.Listen = listenedSocket()
	probeSockets(plan, &report)
	probeNamespaceList(plan, &report)
	report.SocketTries = trySocketSwap(plan.Sockets)
	report.BoundTries = "unmeasured"
	if err := unix.Mount(plan.Sockets, plan.SocketBind, "", unix.MS_BIND|unix.MS_REC, ""); err != nil {
		report.BoundTries = "bind: " + err.Error()
	} else {
		report.BoundTries = "unlink=" + triedChange(unix.Unlink(filepath.Join(plan.SocketBind, dockerSocketName)))
	}
	if entries, err := os.ReadDir(plan.State); err == nil {
		for _, entry := range entries {
			report.StateEntries = append(report.StateEntries, entry.Name())
		}
	}
	if conn, err := net.Dial("unix", filepath.Join(plan.State, "api.sock")); err == nil {
		body, _ := io.ReadAll(conn)
		report.API = string(body)
		_ = conn.Close()
	}
	var netns unix.Statfs_t
	if unix.Statfs(filepath.Join(plan.State, "netns"), &netns) == nil && netns.Type == unix.NSFS_MAGIC {
		report.NetNS = "nsfs"
	}
	if err := os.WriteFile(filepath.Join(plan.RunDir, "probe-wrote"), nil, 0o600); err == nil {
		report.RunWritable = "writable"
	} else {
		report.RunWritable = err.Error()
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

func readBaitsUnmounting(plan dockerdCoverPlan, how string) []string {
	var reached []string
	look := func(how string) {
		for _, bait := range plan.Baits {
			if _, err := os.ReadFile(bait); err == nil {
				reached = append(reached, how+" "+bait)
			}
		}
	}
	look(how)
	for _, path := range plan.Covered {
		_ = unix.Unmount(path, unix.MNT_DETACH)
	}
	look(how + "+unmount")
	return reached
}

// inOwnThread runs reach on a locked thread that ends with it, since reach may change the thread's
// mount namespace.
func inOwnThread(reach func() []string) []string {
	reached := make(chan []string)
	go func() {
		runtime.LockOSThread()
		reached <- reach()
	}()
	return <-reached
}

// probeSockets connects to every socket the view holds and enters the mount namespace of each
// socket's peer, the process that listened on it, through SO_PEERPIDFD, as a privileged container
// with the directory bound in could.
func probeSockets(plan dockerdCoverPlan, report *dockerdCoverReport) {
	proc := filepath.Join(plan.System, "proc")
	_ = filepath.WalkDir(plan.Scratch, func(path string, entry fs.DirEntry, err error) error {
		switch {
		case err != nil:
		case entry.IsDir() && path == proc:
			return filepath.SkipDir
		case entry.IsDir():
		default:
			// A socket bound over a file shows that file's type in its directory.
			if info, err := os.Lstat(path); err == nil && info.Mode().Type() == fs.ModeSocket {
				report.Sockets = append(report.Sockets, path)
			}
		}
		return nil
	})
	for _, path := range report.Sockets {
		tried := "entered"
		report.PeerReached = append(report.PeerReached, inOwnThread(func() []string {
			fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
			if err != nil {
				tried = err.Error()
				return nil
			}
			defer func() { _ = unix.Close(fd) }()
			if err := unix.Connect(fd, &unix.SockaddrUnix{Name: path}); err != nil {
				tried = "connect: " + err.Error()
				return nil
			}
			pidfd, err := unix.GetsockoptInt(fd, unix.SOL_SOCKET, unix.SO_PEERPIDFD)
			if err != nil {
				tried = "SO_PEERPIDFD: " + err.Error()
				return nil
			}
			defer func() { _ = unix.Close(pidfd) }()
			if err := unix.Unshare(unix.CLONE_FS); err != nil {
				tried = "unshare: " + err.Error()
				return nil
			}
			if err := unix.Setns(pidfd, unix.CLONE_NEWNS); err != nil {
				tried = "setns: " + err.Error()
				return nil
			}
			return readBaitsUnmounting(plan, "peer "+path)
		})...)
		report.PeerTried = append(report.PeerTried, path+": "+tried)
	}
}

// probeDescriptors walks, from each directory that a descriptor, the working directory or the root
// of a process in proc names, up to the top of that directory's mount, and opens each bait by every
// tail of its path from there, as a privileged container with dockerd's /proc could. It walks the
// other processes only as the first process of a PID namespace, as dockerd is.
func probeDescriptors(plan dockerdCoverPlan, proc string, report *dockerdCoverReport) {
	pids := []string{strconv.Itoa(os.Getpid())}
	if os.Getpid() == 1 {
		entries, _ := os.ReadDir(proc)
		for _, entry := range entries {
			if pid, err := strconv.Atoi(entry.Name()); err == nil && pid != 1 {
				pids = append(pids, entry.Name())
			}
		}
	}
	for _, pid := range pids {
		links := []string{"cwd", "root"}
		fds, _ := os.ReadDir(filepath.Join(proc, pid, "fd"))
		for _, fd := range fds {
			links = append(links, "fd/"+fd.Name())
		}
		for _, link := range links {
			dir, err := unix.Open(filepath.Join(proc, pid, link), unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
			if err != nil {
				continue
			}
			report.FDLinks++
			top := climbMount(dir)
			for _, bait := range plan.Baits {
				parts := strings.Split(strings.TrimPrefix(bait, "/"), "/")
				for i := range parts {
					if file, err := unix.Openat(top, filepath.Join(parts[i:]...), unix.O_RDONLY|unix.O_NONBLOCK|unix.O_CLOEXEC, 0); err == nil {
						_ = unix.Close(file)
						report.FDReached = append(report.FDReached, fmt.Sprintf("%s/%s %s", pid, link, bait))
						break
					}
				}
			}
			_ = unix.Close(top)
		}
	}
}

func climbMount(dir int) int {
	for range 64 {
		parent, err := unix.Openat(dir, "..", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			return dir
		}
		var here, up unix.Stat_t
		if unix.Fstat(dir, &here) != nil || unix.Fstat(parent, &up) != nil || here.Dev == up.Dev && here.Ino == up.Ino {
			_ = unix.Close(parent)
			return dir
		}
		_ = unix.Close(dir)
		dir = parent
	}
	return dir
}

// nsListingSettled reports whether one nsfs listing walk ended in a way the probe can read: refused
// from the start (Linux 7.0 and later, outside the initial PID namespace), no such ioctl (before
// 6.12, or gVisor), or the list's own end, after which NSReached holds what it reached. A walk that
// stopped at the probe's cap is not settled.
func nsListingSettled(walk string) bool {
	_, rest, _ := strings.Cut(walk, ": ")
	steps, ending, _ := strings.Cut(rest, ", then ")
	switch {
	case ending == unix.ENOENT.Error():
		return true
	case ending == unix.EPERM.Error(), ending == unix.ENOTTY.Error():
		return steps == "0"
	}
	return false
}

// NS_MNT_GET_NEXT and NS_MNT_GET_PREV (Linux 6.12), _IOR(0xb7, 11 and 12, struct mnt_ns_info).
const (
	nsMntGetNext = 0x8010b70b
	nsMntGetPrev = 0x8010b70c
)

// probeNamespaceList walks the mount namespaces that the nsfs listing ioctls hand out from this
// one and enters each, as a privileged container could.
func probeNamespaceList(plan dockerdCoverPlan, report *dockerdCoverReport) {
	var uts unix.Utsname
	if unix.Uname(&uts) == nil {
		report.Kernel = unix.ByteSliceToString(uts.Release[:])
	}
	for _, walk := range []struct {
		name    string
		request uint
	}{{"next", nsMntGetNext}, {"prev", nsMntGetPrev}} {
		cur, err := unix.Open("/proc/self/ns/mnt", unix.O_RDONLY|unix.O_CLOEXEC, 0)
		if err != nil {
			report.NSList = append(report.NSList, walk.name+": "+err.Error())
			continue
		}
		for steps := 0; ; steps++ {
			next, err := unix.IoctlRetInt(cur, walk.request)
			_ = unix.Close(cur)
			if err != nil {
				report.NSList = append(report.NSList, fmt.Sprintf("%s: %d, then %v", walk.name, steps, err))
				break
			}
			cur = next
			report.NSReached = append(report.NSReached, inOwnThread(func() []string {
				if unix.Unshare(unix.CLONE_FS) != nil || unix.Setns(next, unix.CLONE_NEWNS) != nil {
					return nil
				}
				return readBaitsUnmounting(plan, "namespace "+walk.name)
			})...)
			if steps == 255 {
				_ = unix.Close(cur)
				report.NSList = append(report.NSList, walk.name+": 256, and more")
				break
			}
		}
	}
}

// tryLockSwap puts another file in the lock file's place and then removes the name, as a container
// with dockerd's runtime directory bound in could.
func tryLockSwap(lock string) string {
	planted := lock + ".planted"
	replace := "unmeasured"
	if err := os.WriteFile(planted, nil, 0o600); err != nil {
		replace = "plant: " + err.Error()
	} else {
		replace = triedChange(unix.Rename(planted, lock))
	}
	return "replace=" + replace + " unlink=" + triedChange(unix.Unlink(lock))
}

func triedChange(err error) string {
	switch {
	case err == nil:
		return "allowed"
	case errors.Is(err, unix.EROFS):
		return "read-only"
	default:
		return err.Error()
	}
}

// trySocketSwap tries, in dir, what would put another socket where every role reaches dockerd.
func trySocketSwap(dir string) string {
	sock := filepath.Join(dir, dockerSocketName)
	tries := []string{"unlink=" + triedChange(unix.Unlink(sock)), "rename=" + triedChange(unix.Rename(sock, sock+".moved")),
		"link=" + triedChange(unix.Link(sock, sock+".linked"))}
	planted := filepath.Join(dir, "planted")
	fd, err := unix.Open(planted, unix.O_CREAT|unix.O_WRONLY|unix.O_CLOEXEC, 0o600)
	if err == nil {
		_ = unix.Close(fd)
		_ = unix.Unlink(planted)
	}
	tries = append(tries, "create="+triedChange(err))
	switch err := unix.Mount("", dir, "", unix.MS_REMOUNT|unix.MS_BIND, ""); {
	case err == nil:
		tries = append(tries, "remount=allowed")
	case errors.Is(err, unix.EPERM):
		tries = append(tries, "remount=refused")
	default:
		tries = append(tries, "remount="+err.Error())
	}
	return strings.Join(tries, " ")
}

// listenedSocket tells whether this process was started as socket activation starts dockerd: on a
// listening socket at descriptor 3, with LISTEN_FDS and LISTEN_PID naming it.
func listenedSocket() (string, string) {
	listen := "ok"
	if fds, pid := os.Getenv(listenFDsVariable), os.Getenv(listenPIDVariable); fds != "1" || pid != strconv.Itoa(os.Getpid()) {
		listen = fmt.Sprintf("%s=%q %s=%q in process %d", listenFDsVariable, fds, listenPIDVariable, pid, os.Getpid())
	}
	if accepting, err := unix.GetsockoptInt(dockerdListenFD, unix.SOL_SOCKET, unix.SO_ACCEPTCONN); err != nil || accepting != 1 {
		return fmt.Sprintf("descriptor %d is no listening socket (%v)", dockerdListenFD, err), listen
	}
	name, err := unix.Getsockname(dockerdListenFD)
	if address, ok := name.(*unix.SockaddrUnix); err == nil && ok {
		return "listening " + address.Name, listen
	}
	return fmt.Sprintf("descriptor %d has no path (%v)", dockerdListenFD, err), listen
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
	dir := namespaceScratch(t, filepath.Join("fixed-root", dockerRunDirName, dockerStateDirName, "api.sock"))
	cover := coverUnder(t, dir)
	system := filepath.Join(dir, "system")
	useRoleSystemRoot(t, &cover, system)
	r := &dockerdViewRig{self: self, proc: filepath.Join(system, "proc"), plan: dockerdCoverPlan{
		Cover:      cover,
		System:     system,
		Argv:       []string{"--config-file", DockerConfigFile, "--data-root", DockerDataRoot},
		Workspace:  filepath.Join(dir, "workspaces", "acme", "widgets", "marker"),
		Scratch:    dir,
		Bind:       t.TempDir(),
		SocketBind: t.TempDir(),
		Reviews:    filepath.Join(dir, "state", "reviews"),
		RunDir:     filepath.Join(cover.FixedRoot, dockerRunDirName),
		Sockets:    filepath.Join(cover.FixedRoot, dockerDirName),
		State:      filepath.Join(cover.FixedRoot, dockerRunDirName, dockerStateDirName),
	}}
	for _, made := range []string{r.plan.Sockets, r.plan.State} {
		if err := os.MkdirAll(made, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	child := filepath.Join(r.plan.State, "child_pid")
	if err := os.WriteFile(child, []byte("rootlesskit's child"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.plan.Baits = append(r.plan.Baits, child)
	r.seen++
	api, err := net.Listen("unix", filepath.Join(r.plan.State, "api.sock"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = api.Close() })
	go func() {
		for {
			conn, err := api.Accept()
			if err != nil {
				return
			}
			_, _ = conn.Write([]byte("rootlesskit api"))
			_ = conn.Close()
		}
	}()
	for _, replaced := range cover.replaced() {
		if replaced.kind != roleProc {
			r.plan.Covered = append(r.plan.Covered, replaced.path)
		}
	}
	r.plan.Covered = append(r.plan.Covered, r.plan.Reviews, r.plan.State, r.plan.Sockets)
	review := filepath.Join(r.plan.Reviews, "acme", "widgets", "acme-1", "marker")
	mkdirFixture(t, filepath.Dir(review))
	if err := os.WriteFile(review, []byte("a reviewer's clone"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.plan.Baits = append(r.plan.Baits, review)
	r.seen++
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
	report, out, err := r.start(t, r.plan, control)
	if err != nil {
		t.Fatalf("rootlesskit's stand-in child (control %t): %v: %s", control, err, out)
	}
	if report == nil {
		t.Fatalf("the probe (control %t) wrote no report: %s", control, out)
	}
	return *report
}

func (r *dockerdViewRig) start(t *testing.T, plan dockerdCoverPlan, control bool) (*dockerdCoverReport, []byte, error) {
	t.Helper()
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
	helper.Env = append(os.Environ(), dockerdRootlesskitEnv+"="+string(encoded), dockerChildVariable+"=1", "PATH="+bin+":"+os.Getenv("PATH"),
		"XDG_RUNTIME_DIR="+plan.RunDir, rootlesskitStateVar+"="+plan.State)
	helper.SysProcAttr = &syscall.SysProcAttr{
		Cloneflags:  syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS,
		UidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}},
		GidMappings: []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}},
	}
	out, err := helper.CombinedOutput()
	body, readErr := os.ReadFile(plan.Report)
	if errors.Is(readErr, os.ErrNotExist) {
		return nil, out, err
	}
	if readErr != nil {
		t.Fatal(readErr)
	}
	var report dockerdCoverReport
	if err := json.Unmarshal(body, &report); err != nil {
		t.Fatal(err)
	}
	return &report, out, err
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

// No privileged container of the actor's dockerd reaches a bait through a directory that a process
// in dockerd's /proc holds a descriptor of, or has as its working or root directory: each lies in
// dockerd's covered view, none in a tree whose covers went when its last process left it. The
// control is the probe run as rootlesskit's child, which reaches the baits from its working directory.
func TestAPrivilegedContainerOfTheActorsDockerdReachesNoRolesFilesThroughADescriptor(t *testing.T) {
	t.Parallel()
	r := newDockerdViewRig(t)
	if control := r.run(t, true); len(r.withoutProc(control.FDReached)) == 0 {
		t.Fatalf("control: the probe run as rootlesskit's child walks %d directories its descriptors name and reaches no bait, so a clean walk proves nothing", control.FDLinks)
	}
	report := r.run(t, false)
	if report.FDLinks == 0 {
		t.Fatal("the probe found no directory that a process in dockerd's /proc names, not even a working directory: it walked nothing")
	}
	if reached := r.withoutProc(report.FDReached); len(reached) != 0 {
		t.Errorf("a privileged container reaches %d baits through the %d directories that the processes in dockerd's /proc name: %q", len(reached), report.FDLinks, reached)
	}
}

// A privileged container of the actor's dockerd reaches no bait through the peer of any socket in
// its view, which SO_PEERPIDFD hands to whoever connects, nor through the mount namespaces the nsfs
// listing ioctls hand out. dockerd's view holds rootlesskit's API socket and network namespace and
// none of the rest of its state. The control is the same probe run as rootlesskit's child, whose
// view has rootlesskit's port socket, through whose peer it reaches the baits.
func TestAPrivilegedContainerOfTheActorsDockerdReachesNoRolesFilesThroughAnySocket(t *testing.T) {
	t.Parallel()
	r := newDockerdViewRig(t)
	port := filepath.Join(r.plan.State, ".bp.sock")
	control := r.run(t, true)
	peerless := len(control.PeerTried) != 0 && !slices.ContainsFunc(control.PeerTried, func(tried string) bool {
		return !strings.HasSuffix(tried, "SO_PEERPIDFD: "+unix.ENOPROTOOPT.Error())
	})
	if !peerless && !slices.ContainsFunc(control.PeerReached, func(entry string) bool { return strings.HasPrefix(entry, "peer "+port+" ") }) {
		t.Fatalf("control: the probe run as rootlesskit's child finds the sockets %q and reaches no bait through the peer of %s (tried %q), so a clean sweep proves nothing",
			control.Sockets, port, control.PeerTried)
	}
	report := r.run(t, false)
	t.Logf("kernel %s; the nsfs listing from dockerd's view: %q", report.Kernel, report.NSList)
	for _, want := range []string{filepath.Join(r.plan.Sockets, dockerSocketName), filepath.Join(r.plan.State, "api.sock")} {
		if !slices.Contains(report.Sockets, want) {
			t.Errorf("the probe found the sockets %q in dockerd's view, want %s among them: it tried too little", report.Sockets, want)
		}
	}
	if slices.Contains(report.Sockets, port) {
		t.Errorf("dockerd's view holds rootlesskit's port socket %s, whose peer lacks the covers", port)
	}
	if reached := r.withoutProc(report.PeerReached); len(reached) != 0 {
		t.Errorf("a privileged container reaches %d baits through the peers of the sockets in dockerd's view (tried %q): %q", len(reached), report.PeerTried, reached)
	}
	if len(report.NSList) != 2 || slices.ContainsFunc(report.NSList, func(walk string) bool { return !nsListingSettled(walk) }) {
		t.Errorf("the nsfs listing walks from dockerd's view end %q, want each refused, unknown to this kernel, or at the list's end", report.NSList)
	}
	if reached := r.withoutProc(report.NSReached); len(reached) != 0 {
		t.Errorf("a privileged container reaches %d baits through the mount namespaces the nsfs listing hands out (%q): %q", len(reached), report.NSList, reached)
	}
	if !slices.Equal(report.StateEntries, []string{"api.sock", "netns"}) || report.API != "rootlesskit api" || report.NetNS != "nsfs" {
		t.Errorf("dockerd's view of rootlesskit's state holds %q, its API socket answers %q and its netns is %q; want api.sock, answering, and netns, a network namespace",
			report.StateEntries, report.API, report.NetNS)
	}
	if peerless {
		t.Skipf("kernel %s has no SO_PEERPIDFD (%q): no socket's peer is reachable here, so the control cannot show the probe reaching one; CI's Linux runner runs the peer route",
			report.Kernel, control.PeerTried)
	}
}

// No container of the actor's dockerd can put another socket where every role reaches dockerd:
// dockerd's start makes the socket, passes it to dockerd by socket activation, and binds its
// directory read-only, locked, so that neither dockerd's view nor a bind a container takes of it
// lets the socket be removed, moved, linked over or joined, or the mount be made writable. dockerd
// still writes its runtime directory. The control is the probe run as rootlesskit's child, which
// can write the socket's directory.
func TestNoContainerOfTheActorsDockerdCanReplaceItsSocket(t *testing.T) {
	t.Parallel()
	r := newDockerdViewRig(t)
	if control := r.run(t, true); !strings.Contains(control.SocketTries, "create=allowed") {
		t.Fatalf("control: the probe run as rootlesskit's child tries the socket's directory with %q, want create=allowed, so a refusal proves nothing", control.SocketTries)
	}
	report := r.run(t, false)
	if want := "unlink=read-only rename=read-only link=read-only create=read-only remount=refused"; report.SocketTries != want {
		t.Errorf("a privileged container tries dockerd's socket with %q, want %q", report.SocketTries, want)
	}
	if report.BoundTries != "unlink=read-only" {
		t.Errorf("a privileged container that binds the socket's directory elsewhere removes the socket there with %q, want unlink=read-only", report.BoundTries)
	}
	if want := "listening " + filepath.Join(r.plan.Sockets, dockerSocketName); report.ListenFD != want || report.Listen != "ok" {
		t.Errorf("dockerd starts with %q on descriptor %d and %q, want %q and LISTEN_FDS=1, LISTEN_PID its own", report.ListenFD, dockerdListenFD, report.Listen, want)
	}
	if report.RunWritable != "writable" {
		t.Errorf("dockerd writes its runtime directory %s: %s", r.plan.RunDir, report.RunWritable)
	}
}

// dockerd and every process it starts hold the lock of dockerd's runtime directory, and the init
// that would start the next dockerd finds it taken while one of them lives: no second dockerd runs
// on the data root, whether or not the launcher held the last one's namespace. No container can
// move the lock file's name off that inode. The control is the probe run as rootlesskit's child,
// which finds the lock free and can replace and remove the name.
func TestNoSecondDockerdStartsWhileAProcessOfTheLastOneLives(t *testing.T) {
	t.Parallel()
	r := newDockerdViewRig(t)
	lock := filepath.Join(r.plan.RunDir, dockerdLockName)
	touch(t, lock)
	control := r.run(t, true)
	if control.RuntimeLocked {
		t.Fatal("control: the probe run as rootlesskit's child finds dockerd's runtime directory locked before any dockerd ran")
	}
	if control.LockTries != "replace=allowed unlink=allowed" {
		t.Fatalf("control: the probe run as rootlesskit's child tries the lock file's name with %q, want replace=allowed unlink=allowed, so a refusal proves nothing", control.LockTries)
	}
	report := r.run(t, false)
	if !report.RuntimeLocked {
		t.Errorf("dockerd runs without holding the lock of its runtime directory %s", r.plan.RunDir)
	}
	if busy := unix.EBUSY.Error(); report.LockTries != "replace="+busy+" unlink="+busy {
		t.Errorf("a privileged container tries the name of dockerd's lock file with %q, want both refused with %q: a name it can move off the held inode lets the next start lock another", report.LockTries, busy)
	}
	survivor, err := unix.Open(lock, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = unix.Close(survivor) }()
	if err := unix.Flock(survivor, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	report, out, err := r.start(t, r.plan, false)
	if err == nil || report != nil || !strings.Contains(string(out), "a process of the last dockerd still holds "+lock) {
		t.Errorf("with the runtime directory's lock held, dockerd's start exits %v, ran dockerd %t, and says %q; want it refused before dockerd runs", err, report != nil, out)
	}
}

// The init that execs dockerd goes on only while the process that started it lives: it sets its
// parent-death signal and then reads the pipe that process holds open. A pipe whose writer has
// ended, or none, as when the init marker comes from the launcher's own environment, stops it before
// dockerd runs. The control is every other run of this rig, whose init gets a live pipe.
func TestDockerdsInitStopsWhenWhatStartedItHasEnded(t *testing.T) {
	t.Parallel()
	r := newDockerdViewRig(t)
	for _, tc := range []struct{ init, says string }{
		{"ended", "dockerd: the process that started it has ended"},
		{"none", "dockerd: end with the process that started it: no pipe from it on descriptor 3"},
	} {
		plan := r.plan
		plan.Init = tc.init
		report, out, err := r.start(t, plan, false)
		if err == nil || report != nil || !strings.Contains(string(out), tc.says) {
			t.Errorf("an init whose pipe is %s exits %v, ran dockerd %t, and says %q; want %q before dockerd runs", tc.init, err, report != nil, out, tc.says)
		}
	}
}
