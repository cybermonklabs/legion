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
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// An issue actor's launcher run with --docker serves every role of the issue one rootless dockerd:
// the worker image's dockerd-rootless.sh, as the launcher's own user, with its data root on the
// issue volume, so that the images and containers the roles make outlive a cold start.
const (
	DockerFlag      = "docker"
	DockerFlagUsage = "with --" + ActorFlag + ": serve the actor's roles one rootless dockerd, the worker image's " + dockerProgram +
		", with its data root " + DockerDataRoot + " on the issue volume once that volume is mounted, again at each cold start and whenever it ends; each role reaches it at " +
		DockerHostVariable + "=unix://" + DockerDir + "/" + dockerSocketName

	// DockerDir is dockerd's XDG_RUNTIME_DIR, which holds the socket every role reaches. The
	// worker image makes it, the launcher's user's alone.
	DockerDir = FixedRoot + "/" + dockerDirName
	// DockerDataRoot is dockerd's data root, on the issue volume.
	DockerDataRoot = VolumeRoot + "/.docker"
	// DockerConfigFile is the worker image's daemon.json, which names no data root.
	DockerConfigFile   = Home + "/.config/docker/daemon.json"
	DockerHostVariable = "DOCKER_HOST"
)

const (
	dockerDirName    = "docker"
	dockerSocketName = "docker.sock"
	dockerProgram    = "dockerd-rootless.sh"
	// dockerChildPID is where rootlesskit writes the PID of its child, dockerd, in rootlesskit's
	// user namespace (the state directory dockerd-rootless.sh gives it).
	dockerChildPID = "dockerd-rootless/child_pid"

	dockerVolumePoll   = time.Second
	dockerReadyBound   = 2 * time.Minute
	dockerReadyPoll    = 250 * time.Millisecond
	dockerRestartDelay = 5 * time.Second
	dockerRestartMax   = 5 * time.Minute
	dockerSteadyRun    = 15 * time.Minute
)

func (c Config) dockerDir() string { return filepath.Join(c.fixedRoot(), dockerDirName) }

func dockerSocket(dir string) string { return filepath.Join(dir, dockerSocketName) }

// dockerEnv tells a role where the launcher's dockerd listens, and tells a role of a launcher that
// serves none no Docker host at all.
func dockerEnv(env []string, serves bool, fixedRoot string) []string {
	if !serves {
		return shimwire.WithoutEnv(env, DockerHostVariable)
	}
	return mergeEnv(env, []string{DockerHostVariable + "=unix://" + dockerSocket(filepath.Join(fixedRoot, dockerDirName))})
}

// serveDocker runs dockerd for the launcher's life: it waits until the issue volume is mounted, then
// starts dockerd-rootless.sh, and starts it again with a growing delay whenever it ends. Each start
// first clears what an earlier dockerd left in its runtime directory: after a cold start the pid
// file of the last activation can name a live process of this one, which dockerd takes for itself
// still running.
func serveDocker(ctx context.Context, cfg Config, log *roleLog, guard *pidGuard) <-chan struct{} {
	done := make(chan struct{})
	dir := cfg.dockerDir()
	program, err := exec.LookPath(cmp.Or(cfg.dockerProgram, dockerProgram))
	if err != nil {
		log.linef("launcher: docker: off reason=the image has no %s (%q)", dockerProgram, err.Error())
		close(done)
		return done
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		log.linef("launcher: docker: off reason=the image has no directory %s for dockerd's socket (%v)", dir, err)
		close(done)
		return done
	}
	delay := cfg.dockerRestartDelay
	if delay == 0 {
		delay = dockerRestartDelay
	}
	go func() {
		defer close(done)
		if !awaitIssueVolume(ctx, cfg, log) {
			return
		}
		wait := delay
		for {
			began := time.Now()
			ended := runDockerd(ctx, cfg, program, dir, log, guard)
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

// awaitIssueVolume waits until the issue volume is mounted at VolumeRoot, so that dockerd never
// writes its data root into the image's own directory there. It is false when the launcher stops
// first.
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

// clearDockerDir removes what is in dir and keeps dir, which the image made. It names what it
// removed.
func clearDockerDir(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read what an earlier dockerd left in %s: %w", dir, err)
	}
	var cleared []string
	var failed error
	for _, entry := range entries {
		if err := os.RemoveAll(filepath.Join(dir, entry.Name())); err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		cleared = append(cleared, entry.Name())
	}
	return cleared, failed
}

func runDockerd(ctx context.Context, cfg Config, program, dir string, log *roleLog, guard *pidGuard) string {
	if cleared, err := clearDockerDir(dir); err != nil {
		log.linef("launcher: docker: %v", err)
	} else if len(cleared) != 0 {
		log.linef("launcher: docker: cleared %s, which an earlier dockerd left in %s", strings.Join(cleared, ", "), dir)
	}
	cmd := exec.CommandContext(ctx, program, "--config-file", DockerConfigFile, "--data-root", DockerDataRoot)
	// iptables and sysctl, which rootlesskit and dockerd run, are in /usr/sbin and /sbin.
	cmd.Env = mergeEnv(os.Environ(), []string{"HOME=" + Home, "XDG_RUNTIME_DIR=" + dir, "PATH=" + os.Getenv("PATH") + ":/usr/sbin:/sbin"})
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
	sock := dockerSocket(dir)
	var user *os.File
	switch err := awaitDockerPing(ctx, exited, sock); {
	case err == nil:
		log.linef("launcher: docker: serving at %s", sock)
		user = holdDockerNamespace(dir, log)
	case ctx.Err() == nil:
		log.linef("launcher: docker: dockerd does not answer at %s: %v", sock, err)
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
		if err := guard.endNamespace(user); err != nil {
			ended += fmt.Sprintf(", and left processes the launcher could not end (%q)", err.Error())
		}
	}
	return ended
}

// awaitDockerPing waits until dockerd answers GET /_ping on sock, for at most dockerReadyBound.
func awaitDockerPing(ctx context.Context, exited <-chan struct{}, sock string) error {
	client := &http.Client{Timeout: time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", sock)
		},
	}}
	defer client.CloseIdleConnections()
	bound := time.After(dockerReadyBound)
	last := errors.New("no answer yet")
	for {
		if answer, err := dockerPing(ctx, client); err == nil && answer == "OK" {
			return nil
		} else if err != nil {
			last = err
		} else {
			last = fmt.Errorf("GET /_ping answered %q", answer)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-exited:
			return fmt.Errorf("dockerd ended before it answered (last: %w)", last)
		case <-bound:
			return fmt.Errorf("no answer within %s (last: %w)", dockerReadyBound, last)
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

// holdDockerNamespace holds the user namespace of rootlesskit's child, in which dockerd, containerd
// and every container run, so that once dockerd ends the launcher ends what it left there before the
// next dockerd starts on the same data root. It holds nothing when that child is in the launcher's
// own user namespace, whose end would be the launcher's.
func holdDockerNamespace(dir string, log *roleLog) *os.File {
	body, err := os.ReadFile(filepath.Join(dir, dockerChildPID))
	if err != nil {
		log.linef("launcher: docker: what dockerd leaves when it ends is not ended: rootlesskit's child is unknown (%q)", err.Error())
		return nil
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(body)))
	if err != nil || pid <= 1 {
		log.linef("launcher: docker: what dockerd leaves when it ends is not ended: rootlesskit names its child %q", body)
		return nil
	}
	user, err := holdRoleNamespace(pid)
	if err != nil {
		log.linef("launcher: docker: what dockerd leaves when it ends is not ended: %v", err)
		return nil
	}
	own, err := os.Stat("/proc/self/ns/user")
	held, heldErr := user.Stat()
	if err != nil || heldErr != nil || os.SameFile(own, held) {
		_ = user.Close()
		log.linef("launcher: docker: what dockerd leaves when it ends is not ended: rootlesskit's child %d is in no user namespace of its own", pid)
		return nil
	}
	return user
}
