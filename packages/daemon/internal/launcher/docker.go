package launcher

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// An issue actor's launcher run with --docker serves every role of the issue one rootless dockerd:
// the worker image's dockerd-rootless.sh, as the launcher's own user, with its data root on the
// issue volume, so that the images and containers the roles make outlive a cold start.
const (
	DockerFlag      = "docker"
	DockerFlagUsage = "with --" + ActorFlag + ": serve the actor's roles one rootless dockerd, the worker image's " + dockerProgram +
		", with its data root " + DockerDataRoot + " on the issue volume once that volume is mounted, again at each cold start and whenever it ends; each role reaches it at " +
		DockerHostVariable + "=unix://" + DockerDir + "/" + dockerSocketName

	// DockerdSubcommand is dockerd's start in rootlesskit's child, which dockerd-rootless.sh runs as
	// DOCKERD: it covers what every role's cover hides, so that no bind mount shows a container what
	// no role sees, and then execs dockerd.
	DockerdSubcommand = "dockerd"
	// DockerdReviewsFlag names the volume's reviews directory, which dockerd's start covers as every
	// role's start does.
	DockerdReviewsFlag = "reviews-dir"
	// DockerDir holds dockerd's socket alone, which every role and dockerd see read-only, so that no
	// role or container can put another socket at its path. The worker image makes it, the
	// launcher's user's alone.
	DockerDir = FixedRoot + "/" + dockerDirName
	// DockerRunDir is dockerd's XDG_RUNTIME_DIR, which holds rootlesskit's state. No role sees into
	// it, and dockerd sees none of rootlesskit's state but its API socket and network namespace.
	// The worker image makes it, the launcher's user's alone.
	DockerRunDir = FixedRoot + "/" + dockerRunDirName
	// DockerDataRoot is dockerd's data root, on the issue volume.
	DockerDataRoot = VolumeRoot + "/.docker"
	// DockerConfigFile is the worker image's daemon.json, which names no data root. It lies outside
	// the home, which dockerd's cover hides.
	DockerConfigFile   = "/usr/share/legion/docker/daemon.json"
	DockerHostVariable = "DOCKER_HOST"
)

const (
	dockerDirName         = "docker"
	dockerRunDirName      = "dockerd"
	dockerSocketName      = "docker.sock"
	dockerProgram         = "dockerd-rootless.sh"
	dockerStateDirName    = "dockerd-rootless"
	dockerStateVariable   = "DOCKERD_ROOTLESS_ROOTLESSKIT_STATE_DIR"
	rootlesskitStateVar   = "ROOTLESSKIT_STATE_DIR"
	dockerChildPID        = dockerStateDirName + "/child_pid"
	dockerdLockName       = "dockerd.lock"
	dockerContextVariable = "DOCKER_CONTEXT"
	dockerdVariable       = "DOCKERD"
	dockerChildVariable   = "_DOCKERD_ROOTLESS_CHILD"
	dockerdInitVariable   = "_LEGION_DOCKERD_INIT"
	listenFDsVariable     = "LISTEN_FDS"
	listenPIDVariable     = "LISTEN_PID"

	dockerVolumePoll   = time.Second
	dockerReadyBound   = 2 * time.Minute
	dockerReadyPoll    = 250 * time.Millisecond
	dockerRestartDelay = 5 * time.Second
	dockerRestartMax   = 5 * time.Minute
	dockerSteadyRun    = 15 * time.Minute
)

var errDockerChildUnknown = errors.New("rootlesskit's child is unknown")

func (c Config) dockerDir() string { return filepath.Join(c.fixedRoot(), dockerDirName) }

func (c Config) dockerRunDir() string { return filepath.Join(c.fixedRoot(), dockerRunDirName) }

func dockerSocket(dir string) string { return filepath.Join(dir, dockerSocketName) }

func dockerEnv(env []string, serves bool, fixedRoot string) []string {
	if !serves {
		return env
	}
	env = shimwire.WithoutEnv(env, DockerHostVariable, dockerContextVariable)
	return mergeEnv(env, []string{DockerHostVariable + "=unix://" + dockerSocket(filepath.Join(fixedRoot, dockerDirName))})
}

// DockerdArgv is what the launcher gives dockerd-rootless.sh, which rootlesskit's child passes on to
// this binary (DOCKERD): the launcher's dockerd subcommand over cover and reviews, then dockerd's own
// arguments.
func DockerdArgv(cover RoleCover, reviews string) []string {
	argv := slices.Concat([]string{"launcher", DockerdSubcommand}, cover.flags())
	if reviews != "" {
		argv = append(argv, "--"+DockerdReviewsFlag, reviews)
	}
	return slices.Concat(argv, []string{"--", "--config-file", DockerConfigFile, "--data-root", DockerDataRoot, "--host", "fd://"})
}

// Dockerd runs in rootlesskit's child and execs dockerd with argv as the first process of a PID
// namespace of its own, over locked mounts that cover what every role's cover hides and all of
// rootlesskit's state but its API socket and network namespace: a privileged container then sees
// no process whose mounts lack the covers. dockerd serves the socket this process listens on in
// DockerDir. It returns dockerd's exit code, or an error when it cannot start it.
func Dockerd(cover RoleCover, reviews string, argv []string) (int, error) {
	if err := cover.validate(DockerdSubcommand); err != nil {
		return 1, err
	}
	if reviews != "" && !filepath.IsAbs(reviews) {
		return 1, fmt.Errorf("%s: the reviews directory %q is no absolute path", DockerdSubcommand, reviews)
	}
	if os.Getenv(dockerChildVariable) != "1" {
		return 1, fmt.Errorf("%s: runs only in rootlesskit's child, which dockerd-rootless.sh starts for the launcher with %s=1", DockerdSubcommand, dockerChildVariable)
	}
	program, err := exec.LookPath("dockerd")
	if err != nil {
		return 1, fmt.Errorf("%s: no dockerd on PATH (%s)", DockerdSubcommand, os.Getenv("PATH"))
	}
	runDir := os.Getenv("XDG_RUNTIME_DIR")
	if want := filepath.Join(cover.FixedRoot, dockerRunDirName); runDir != want {
		return 1, fmt.Errorf("%s: dockerd's runtime directory XDG_RUNTIME_DIR=%q is not %s, the one no role sees into", DockerdSubcommand, runDir, want)
	}
	if state, want := os.Getenv(rootlesskitStateVar), filepath.Join(runDir, dockerStateDirName); state != want {
		return 1, fmt.Errorf("%s: rootlesskit's state directory %s=%q is not %s, which dockerd's view covers", DockerdSubcommand, rootlesskitStateVar, state, want)
	}
	if os.Getenv(dockerdInitVariable) != "1" {
		return startDockerdInit(dockerdInitVariable)
	}
	if err := containDockerd(cover, reviews, runDir); err != nil {
		return 1, fmt.Errorf("%s: %w", DockerdSubcommand, err)
	}
	env := append(shimwire.WithoutEnv(os.Environ(), dockerdInitVariable, listenFDsVariable, listenPIDVariable, "LISTEN_FDNAMES"),
		listenFDsVariable+"=1", listenPIDVariable+"="+strconv.Itoa(os.Getpid()))
	return 1, syscall.Exec(program, append([]string{program}, argv...), env)
}

func serveDocker(ctx context.Context, cfg Config, log *roleLog, guard *pidGuard) <-chan struct{} {
	done := make(chan struct{})
	dir := cfg.dockerDir()
	program, err := exec.LookPath(cmp.Or(cfg.dockerProgram, dockerProgram))
	if err != nil {
		log.linef("launcher: docker: off reason=the image has no %s (%q)", dockerProgram, err.Error())
		close(done)
		return done
	}
	for _, need := range []struct{ dir, what string }{{dir, "dockerd's socket"}, {cfg.dockerRunDir(), "dockerd's runtime directory"}} {
		if info, err := os.Stat(need.dir); err != nil || !info.IsDir() {
			log.linef("launcher: docker: off reason=the image has no directory %s for %s (%v)", need.dir, need.what, err)
			close(done)
			return done
		}
	}
	delay := cmp.Or(cfg.dockerRestartDelay, dockerRestartDelay)
	go func() {
		defer close(done)
		if !awaitIssueVolume(ctx, cfg, log) {
			return
		}
		wait := delay
		for {
			began := time.Now()
			ended := runDockerd(ctx, cfg, program, dir, delay, log, guard)
			if ctx.Err() != nil {
				return
			}
			ran := time.Since(began)
			if ran >= dockerSteadyRun {
				wait = delay
			}
			log.linef("launcher: docker: dockerd %s after %s; it starts again in %s", ended, ran.Round(time.Second), wait)
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
			wait = min(2*wait, dockerRestartMax)
		}
	}()
	return done
}

func awaitIssueVolume(ctx context.Context, cfg Config, log *roleLog) bool {
	mounted := cfg.volumeMounted
	if mounted == nil {
		mounted = func() (bool, error) { return volumeMountedAt(VolumeRoot) }
	}
	said := ""
	for {
		ok, err := mounted()
		if ok {
			return true
		}
		line := fmt.Sprintf("launcher: docker: dockerd waits until the issue volume is mounted at %s", VolumeRoot)
		if err != nil {
			line += fmt.Sprintf(" (%q)", err.Error())
		}
		if line != said {
			log.linef("%s", line)
			said = line
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(dockerVolumePoll):
		}
	}
}

// clearDockerDir removes what an earlier dockerd left in dir, all but the runtime directory's lock
// file, so that the next dockerd's start locks the inode that the last one's processes hold.
func clearDockerDir(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read what an earlier dockerd left in %s: %w", dir, err)
	}
	var cleared []string
	var failed error
	for _, entry := range entries {
		if entry.Name() == dockerdLockName {
			continue
		}
		if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		cleared = append(cleared, entry.Name())
	}
	return cleared, failed
}

func runDockerd(ctx context.Context, cfg Config, program, dir string, delay time.Duration, log *roleLog, guard *pidGuard) string {
	runDir := cfg.dockerRunDir()
	if err := dockerRuntimeHeld(runDir); err != nil {
		return fmt.Sprintf("did not start: %v", err)
	}
	for _, left := range []string{dir, runDir} {
		cleared, err := clearDockerDir(left)
		if err != nil {
			return fmt.Sprintf("did not start: %v", err)
		}
		if len(cleared) != 0 {
			log.linef("launcher: docker: cleared %s, which an earlier dockerd left in %s", strings.Join(cleared, ", "), left)
		}
	}
	self, err := os.Executable()
	if err != nil {
		return fmt.Sprintf("did not start: find this binary, which covers dockerd's view: %v", err)
	}
	var reviews string
	if cfg.Workspace != "" {
		reviews, _ = workspace.ReviewRootOf(cfg.Workspace)
	}
	cmd := exec.CommandContext(ctx, program, DockerdArgv(cfg.cover(), reviews)...)
	cmd.Env = dockerdEnv(os.Environ(), runDir, self)
	_, output := log.writers("dockerd")
	cmd.Stdout, cmd.Stderr = output, output
	procgroup.Configure(cmd)
	if _, err := guard.startServer(cmd); err != nil {
		return fmt.Sprintf("did not start (%q)", err.Error())
	}
	exited := make(chan struct{})
	var waited error
	go func() {
		waited = cmd.Wait()
		close(exited)
	}()
	hold := cfg.dockerHoldNamespace
	if hold == nil {
		hold = holdRoleNamespace
	}
	var user *os.File
	unheld := errDockerChildUnknown
	look := func() {
		if user == nil && errors.Is(unheld, errDockerChildUnknown) {
			user, unheld = holdDockerNamespace(runDir, cmd.Process.Pid, hold)
		}
	}
	sock := dockerSocket(dir)
	switch err := awaitDockerPing(ctx, exited, sock, cmp.Or(cfg.dockerReadyBound, dockerReadyBound), look); {
	case err == nil:
		log.linef("launcher: docker: serving at %s", sock)
	case ctx.Err() != nil:
	default:
		select {
		case <-exited:
			log.linef("launcher: docker: dockerd does not answer at %s: %v", sock, err)
		default:
			log.linef("launcher: docker: dockerd does not answer at %s: %v; the launcher ends it", sock, err)
			_ = cmd.Cancel()
		}
	}
	look()
	if user == nil && ctx.Err() == nil {
		log.linef("launcher: docker: what dockerd leaves when it ends is not ended: %v", unheld)
	}
	<-exited
	guard.done(cmd.Process.Pid)
	flushRoleOutput([]io.Writer{output})
	ended := "ended"
	if cmd.ProcessState != nil {
		ended += " (" + cmd.ProcessState.String() + ")"
	} else if waited != nil {
		ended += fmt.Sprintf(" (%q)", waited.Error())
	}
	if user != nil {
		defer func() { _ = user.Close() }()
		end := cfg.dockerEndNamespace
		if end == nil {
			end = guard.endNamespace
		}
		endDockerNamespace(ctx, end, user, delay, log)
	}
	return ended
}

func endDockerNamespace(ctx context.Context, end func(*os.File) error, user *os.File, delay time.Duration, log *roleLog) {
	wait := delay
	for {
		err := end(user)
		if err == nil {
			return
		}
		log.linef("launcher: docker: what dockerd left still runs (%q); no dockerd starts until it is ended, and the launcher tries again in %s", err.Error(), wait)
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(2*wait, dockerRestartMax)
	}
}

func awaitDockerPing(ctx context.Context, exited <-chan struct{}, sock string, bound time.Duration, look func()) error {
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	defer client.CloseIdleConnections()
	deadline := time.After(bound)
	last := errors.New("no answer yet")
	for {
		if answer, err := dockerPing(ctx, client); err == nil && answer == "OK" {
			return nil
		} else if err != nil {
			last = err
		} else {
			last = fmt.Errorf("GET /_ping answered %q", answer)
		}
		look()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-exited:
			return fmt.Errorf("dockerd ended before it answered (last: %w)", last)
		case <-deadline:
			return fmt.Errorf("no answer within %s (last: %w)", bound, last)
		case <-time.After(dockerReadyPoll):
		}
	}
}

func dockerPing(ctx context.Context, client *http.Client) (string, error) {
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/_ping", nil)
	if err != nil {
		return "", err
	}
	response, err := client.Do(request)
	if err != nil {
		return "", err
	}
	defer response.Body.Close()
	body := make([]byte, 64)
	n, _ := response.Body.Read(body)
	if response.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GET /_ping answered %s", response.Status)
	}
	return strings.TrimSpace(string(body[:n])), nil
}

// dockerdEnvKept is all dockerd takes of the launcher's environment besides PATH: a container can
// read dockerd's environment.
var dockerdEnvKept = []string{"LANG", "LC_ALL", "TZ", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy"}

func dockerdEnv(environ []string, dir, self string) []string {
	var env []string
	for _, entry := range environ {
		if name, _, _ := strings.Cut(entry, "="); slices.Contains(dockerdEnvKept, name) {
			env = append(env, entry)
		}
	}
	return append(env, "HOME="+Home, "XDG_RUNTIME_DIR="+dir, dockerStateVariable+"="+filepath.Join(dir, dockerStateDirName),
		dockerdVariable+"="+self, "PATH="+shimwire.EnvValue(environ, "PATH")+":/usr/sbin:/sbin")
}

func readDockerChild(path string) (int, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return 0, errDockerChildUnknown
	}
	if err != nil {
		return 0, fmt.Errorf("open rootlesskit's child file: %w", err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return 0, fmt.Errorf("rootlesskit's child file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return 0, fmt.Errorf("rootlesskit's child file is no regular file (%s)", info.Mode().Type())
	}
	body := make([]byte, 24)
	n, err := file.Read(body)
	if err != nil && !errors.Is(err, io.EOF) {
		return 0, fmt.Errorf("read rootlesskit's child file: %w", err)
	}
	text := strings.TrimSpace(string(body[:n]))
	if text == "" {
		return 0, errDockerChildUnknown
	}
	pid, err := strconv.Atoi(text)
	if err != nil || pid <= 1 {
		return 0, errors.New("rootlesskit's child file names no process")
	}
	return pid, nil
}

func holdDockerNamespace(dir string, parent int, hold func(pid int) (*os.File, error)) (*os.File, error) {
	pid, err := readDockerChild(filepath.Join(dir, dockerChildPID))
	if err != nil {
		return nil, err
	}
	user, err := hold(pid)
	if err != nil {
		return nil, err
	}
	if _, ppid, _, _, ok, _ := readStat("/proc", pid); pid != parent && (!ok || ppid != parent) {
		_ = user.Close()
		return nil, fmt.Errorf("rootlesskit's child %d is no child of rootlesskit %d", pid, parent)
	}
	own, err := os.Stat("/proc/self/ns/user")
	held, heldErr := user.Stat()
	if err != nil || heldErr != nil || os.SameFile(own, held) {
		_ = user.Close()
		return nil, fmt.Errorf("rootlesskit's child %d is in no user namespace of its own", pid)
	}
	return user, nil
}
