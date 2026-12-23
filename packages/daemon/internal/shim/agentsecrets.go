package shim

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/programfile"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// AgentSecrets holds the enrollment files and agent-secrets client for the shim.
// A pod also has a projected token. A tmux launch has its own broker URL.
type AgentSecrets struct {
	KeyDir, TokenFile, Binary string
	brokerURL                 string
}

// readTmuxLaunch stages only this launch's key in the same file layout as a pod
// enrollment. The input is a daemon-written file, not an environment value.
func readTmuxLaunch(path string) (*AgentSecrets, string, error) {
	if !filepath.IsAbs(path) {
		return nil, "", errors.New("expected an absolute GitHub launch file")
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, "", err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&^0o640 != 0 || info.Size() > 8192 {
		return nil, "", errors.New("unsafe GitHub launch file")
	}
	var launch shimwire.TmuxGitHubLaunch
	if err := json.NewDecoder(io.LimitReader(f, 8192)).Decode(&launch); err != nil {
		return nil, "", errors.New("invalid GitHub launch file")
	}
	if launch.EnrollmentID == "" || len(launch.Key) == 0 || launch.BrokerURL == "" || !filepath.IsAbs(launch.Binary) {
		return nil, "", errors.New("the GitHub launch file does not name a broker, enrollment, key and client")
	}
	dir, err := os.MkdirTemp("", "legion-launch-key-")
	if err != nil {
		return nil, "", err
	}
	if err := os.WriteFile(filepath.Join(dir, "key.pem"), launch.Key, 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return nil, "", err
	}
	if err := writeEnrollment(dir, launch.EnrollmentID); err != nil {
		_ = os.RemoveAll(dir)
		return nil, "", err
	}
	return &AgentSecrets{KeyDir: dir, Binary: launch.Binary, brokerURL: launch.BrokerURL}, launch.EnrollmentID, nil
}

func (a *AgentSecrets) commandEnv(env []string) []string {
	env = append(shimwire.WithoutEnv(env, "AGENT_SECRETS_KEY_DIR", "AGENT_SECRETS_HELPER_SOCK",
		"OMP_SESSION_ID", "ENVOY_SESSION_ID", "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID"), "AGENT_SECRETS_KEY_DIR="+a.KeyDir)
	if a.brokerURL != "" {
		env = append(shimwire.WithoutEnv(env, "AGENT_SECRETS_URL"), "AGENT_SECRETS_URL="+a.brokerURL)
	}
	return env
}

// enrollmentFile is what `agent-secrets` reads beside key.pem (Plan A Task 14: `<key dir>/enrollment`).
const enrollmentFile = "enrollment"

// keygenTimeout bounds `agent-secrets keygen`, a local key generation.
const keygenTimeout = 30 * time.Second

// renewRestartDelay is the wait before a renewer that exited is started again.
const renewRestartDelay = 5 * time.Second

// permanentRenewExitCode is agent-secrets' documented exitRenewRefused. It crosses the process
// boundary because a terminal broker refusal (a pod renewal without its token, or an enrollment
// that has ended) must stop restarting the renewer rather than crash-loop one that cannot succeed.
// The shim and its agent keep running, with no renewer, until the pod is relaunched.
const permanentRenewExitCode = 76

// lastLineWriter forwards a child stream while retaining its final nonblank line for the shim's
// terminal log. exec.Cmd waits for its copy goroutine before Wait returns, so Last is complete
// when startRenewer classifies the child's exit.
type lastLineWriter struct {
	partial string
	last    string
}

func (w *lastLineWriter) Write(p []byte) (int, error) {
	lines := strings.Split(w.partial+string(p), "\n")
	for _, line := range lines[:len(lines)-1] {
		if line = strings.TrimSpace(line); line != "" {
			w.last = line
		}
	}
	w.partial = lines[len(lines)-1]
	return len(p), nil
}

func (w *lastLineWriter) Last() string {
	if line := strings.TrimSpace(w.partial); line != "" {
		return line
	}
	return w.last
}

// identity runs `agent-secrets keygen --out <key dir>` once and reads the projected token: the
// hello2 payload. It runs before the first dial, so a pod that cannot generate its key never
// registers as one that has. The thumbprint is keygen's stdout, trimmed.
func (s *shim) identity() (*shimwire.AgentSecretsHello, error) {
	a := s.cfg.AgentSecrets
	if a == nil || a.brokerURL != "" {
		return nil, nil
	}
	s.mu.Lock()
	thumbprint := s.thumbprint
	s.mu.Unlock()
	if thumbprint == "" {
		ctx, cancel := context.WithTimeout(s.loop, keygenTimeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, a.Binary, shimwire.AgentSecretsKeygen, "--out", a.KeyDir)
		cmd.Env = s.cfg.Env
		var stdout, stderr bytes.Buffer
		cmd.Stdout, cmd.Stderr = &stdout, &stderr
		if err := procgroup.Run(cmd, s.children.Starter()); err != nil {
			return nil, fmt.Errorf("agent-secrets keygen --out %s: %w: %s", a.KeyDir, err, strings.TrimSpace(stderr.String()))
		}
		thumbprint = strings.TrimSpace(stdout.String())
		if thumbprint == "" {
			return nil, fmt.Errorf("agent-secrets keygen --out %s printed no thumbprint", a.KeyDir)
		}
		s.mu.Lock()
		s.thumbprint = thumbprint
		s.mu.Unlock()
		s.log.Printf("[worker-shim] agent-secrets: key %s generated in %s", thumbprint, a.KeyDir)
	}
	token, err := readPodToken(a)
	if err != nil {
		return nil, err
	}
	return &shimwire.AgentSecretsHello{Thumbprint: thumbprint, PodToken: token}, nil
}

// readPodToken reads the projected token from its mount. The kubelet rewrites the file before the
// token expires, so each read is the token as it is now.
func readPodToken(a *AgentSecrets) (string, error) {
	token, err := os.ReadFile(a.TokenFile)
	if err != nil {
		return "", fmt.Errorf("agent-secrets: read the projected token %s: %w", a.TokenFile, err)
	}
	return strings.TrimSpace(string(token)), nil
}

// podToken is the daemon's agent-secrets-token frame: the projected token is read again and
// answered, for an enrollment the daemon makes after the token the hello carried has expired. A
// pane with no key directory answers a refusal naming the flag, as enroll does.
func (s *shim) podToken(f shimwire.AgentSecretsToken) {
	answer := func(token string, err error) {
		result := shimwire.AgentSecretsTokenResult{ID: f.ID, OK: err == nil, PodToken: token}
		if err != nil {
			result.Error = err.Error()
			s.log.Printf("[worker-shim] agent-secrets: token request refused: %v", err)
		}
		s.toDaemon(result)
	}
	if err := f.Validate(); err != nil {
		answer("", err)
		return
	}
	if s.cfg.AgentSecrets == nil || s.cfg.AgentSecrets.brokerURL != "" {
		answer("", errors.New("this shim was started without --agent-secrets-key-dir; it has no projected token"))
		return
	}
	answer(readPodToken(s.cfg.AgentSecrets))
}

// enroll is the daemon's agent-secrets-enrollment frame: the id is written to <key dir>/enrollment
// (0600, written whole and renamed into place), the renewer is started if it is not running, and
// the frame is answered. A pane with no key directory answers a refusal naming the flag: the
// daemon is the only sender, and the pane is not one it should have enrolled.
func (s *shim) enroll(f shimwire.AgentSecretsEnrollment) {
	answer := func(err error) {
		result := shimwire.AgentSecretsEnrollmentResult{ID: f.ID, OK: err == nil}
		if err != nil {
			result.Error = err.Error()
			s.log.Printf("[worker-shim] agent-secrets: enrollment %s refused: %v", f.EnrollmentID, err)
		}
		s.toDaemon(result)
	}
	if err := f.Validate(); err != nil {
		answer(err)
		return
	}
	a := s.cfg.AgentSecrets
	if a == nil {
		answer(errors.New("this shim was started without --agent-secrets-key-dir; it enrolls nothing"))
		return
	}
	if a.brokerURL != "" {
		answer(errors.New("a tmux launch cannot replace its enrollment"))
		return
	}
	if s.github.enrollment != f.EnrollmentID {
		if err := s.github.stopStep(); err != nil {
			answer(err)
			return
		}
		s.github.enrollment = ""
	}
	if err := writeEnrollment(a.KeyDir, f.EnrollmentID); err != nil {
		answer(err)
		return
	}
	s.github.enrollment = f.EnrollmentID
	s.log.Printf("[worker-shim] agent-secrets: enrolled as %s", f.EnrollmentID)
	s.startRenewer(f.EnrollmentID)
	answer(nil)
}

func writeEnrollment(dir, id string) error {
	temporary, err := os.CreateTemp(dir, enrollmentFile+".*.tmp")
	if err != nil {
		return fmt.Errorf("write %s: %w", filepath.Join(dir, enrollmentFile), err)
	}
	name := temporary.Name()
	_, writeErr := temporary.WriteString(id + "\n")
	closeErr := temporary.Close()
	if err := errors.Join(writeErr, closeErr); err != nil {
		_ = os.Remove(name)
		return fmt.Errorf("write %s: %w", filepath.Join(dir, enrollmentFile), err)
	}
	if err := os.Chmod(name, 0o600); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, filepath.Join(dir, enrollmentFile)); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// startRenewer runs `agent-secrets renew --pod-token-file <projected token file>` — the lease
// heartbeat that proves the pod live to the broker — as a child of the shim, restarted after
// renewRestartDelay only when it exits transiently, until the shim ends. Each renewal carries the
// pod's current projected token, which the broker checks names the pod UID and service account the
// enrollment was made for; a terminal broker refusal exits 76 and stops the renewer. The shim and
// agent-secrets ship in one worker image, so the renewer always knows the flag. It reads
// AGENT_SECRETS_URL and AGENT_SECRETS_KEY_DIR from the shim's own environment, where the runtime
// set them. One renewer per shim: a second enrollment frame starts no second one.
func (s *shim) startRenewer(enrollmentID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.renewing {
		return
	}
	s.renewing = true
	a := s.cfg.AgentSecrets
	env := a.commandEnv(s.cfg.Env)
	s.renewers.Add(1)
	go func() {
		defer s.renewers.Done()
		for s.loop.Err() == nil {
			args := []string{shimwire.AgentSecretsRenew, "--pod-token-file", a.TokenFile}
			if a.brokerURL != "" {
				args = []string{shimwire.AgentSecretsRenew, "--launch-key"}
			}
			cmd := exec.CommandContext(s.loop, a.Binary, args...)
			tail := &lastLineWriter{}
			cmd.Env = env
			cmd.Stdout = os.Stderr
			cmd.Stderr = io.MultiWriter(os.Stderr, tail)
			pid, err := s.children.Start(cmd)
			if err != nil {
				s.log.Printf("[worker-shim] agent-secrets: renewer could not start: %v; retrying in %s", err, renewRestartDelay)
			} else {
				s.log.Printf("[worker-shim] agent-secrets: renewer started (pid %d)", pid)
				err := cmd.Wait()
				s.children.Done(pid)
				if s.loop.Err() != nil {
					return
				}
				if procgroup.Ended(err).ExitedWith(permanentRenewExitCode) {
					s.log.Printf("[worker-shim] agent-secrets: renewer permanently refused for enrollment %s (exit %d): %q; not restarting", enrollmentID, permanentRenewExitCode, tail.Last())
					return
				}
				s.log.Printf("[worker-shim] agent-secrets: renewer exited (%v); restarting in %s", err, renewRestartDelay)
			}
			select {
			case <-s.clock.After(renewRestartDelay):
			case <-s.loop.Done():
				return
			}
		}
	}()
}

type gitHubSession struct {
	dir        string
	enrollment string
	step       string
	cancel     context.CancelFunc
	done       chan struct{}
}

const inactiveGitHubHosts = "github.com:\n    user: x-access-token\n    oauth_token: github-session-unavailable\n"

const gitHubCredentialAdapter = "gh-git-credential"

// Stock gh replaces Git's configured helper with GH_PATH auth git-credential.
// Only that protocol goes to Legion; the gh on PATH continues to use the relay.
const gitHubCredentialScript = `#!/bin/sh
if [ "$#" -eq 3 ] && [ "$1" = auth ] && [ "$2" = git-credential ]; then
    case "$3" in
        get|store|erase) exec legion git-credential "$3" ;;
    esac
fi
exit 2
`

// prepare leaves a permanent socket configuration in the agent's private config directory.
// The broker client has its own directory and can remove its files on exit without sending
// the agent back to the network. Until enrollment, the socket does not exist.
func (g *gitHubSession) prepare(env []string) error {
	if shimwire.EnvValue(env, "LEGION_ROLE") == "" {
		// Direct worker-shim users with no Legion role need no transport.
		return nil
	}
	base, err := filepath.EvalSymlinks("/tmp")
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp(base, "legion-gh-")
	if err != nil {
		return err
	}
	g.dir = dir
	relay := filepath.Join(dir, "relay")
	if err := os.Mkdir(relay, 0o700); err != nil {
		return err
	}
	if gh := shimwire.EnvValue(env, "LEGION_GH_PATH"); filepath.IsAbs(gh) {
		if err := os.Mkdir(filepath.Join(dir, "bin"), 0o700); err != nil {
			return err
		}
		if err := os.Symlink(gh, filepath.Join(dir, "bin", "gh")); err != nil {
			return err
		}
		if err := programfile.Write(filepath.Join(dir, gitHubCredentialAdapter), os.O_EXCL, 0o700, strings.NewReader(gitHubCredentialScript)); err != nil {
			return err
		}
	}
	config := fmt.Sprintf("version: '1'\nhttp_unix_socket: %q\ntelemetry: disabled\nprompt: disabled\n", filepath.Join(relay, "github.sock"))
	if err := os.WriteFile(filepath.Join(dir, "config.yml"), []byte(config), 0o600); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "hosts.yml"), []byte(inactiveGitHubHosts), 0o600)
}

func (g *gitHubSession) environment(env, trusted []string) []string {
	env = shimwire.WithoutEnv(env, "GH_CONFIG_DIR", "GH_TOKEN", "GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN",
		"GH_HOST", "GH_PATH", "GH_PROMPT_DISABLED", shimwire.GitCredentialConfigDir)
	if gh := shimwire.EnvValue(trusted, "LEGION_GH_PATH"); filepath.IsAbs(gh) {
		bin := filepath.Join(g.dir, "bin")
		adapter := filepath.Join(g.dir, gitHubCredentialAdapter)
		env = append(shimwire.WithoutEnv(env, "PATH", "PI_SHELL_PREFIX"),
			"PATH="+bin+string(filepath.ListSeparator)+shimwire.EnvValue(trusted, "PATH"),
			"GH_PATH="+adapter,
			"PI_SHELL_PREFIX="+strings.TrimSpace(shimwire.EnvValue(trusted, "PI_SHELL_PREFIX")+" "+shellprefix.For(bin))+
				" export GH_CONFIG_DIR="+shellprefix.Literal(g.dir)+" GH_PATH="+shellprefix.Literal(adapter)+" GH_HOST=github.com GH_PROMPT_DISABLED=1 &&"+
				" unset GH_TOKEN GITHUB_TOKEN GH_ENTERPRISE_TOKEN GITHUB_ENTERPRISE_TOKEN &&")
		env = gitHubCredentialPathEnv(env)
	}
	gitConfig := shimwire.EnvValue(trusted, shimwire.GitCredentialConfigDir)
	if gitConfig == "" {
		gitConfig = shimwire.EnvValue(trusted, "GH_CONFIG_DIR")
	}
	return append(env, "GH_CONFIG_DIR="+g.dir, "GH_HOST=github.com", "GH_PROMPT_DISABLED=1",
		shimwire.GitCredentialConfigDir+"="+gitConfig)
}

// A gh clone starts before any repository config can provide useHttpPath.
// Append just this setting so Git still reads the rest of its own configuration.
func gitHubCredentialPathEnv(env []string) []string {
	count := 0
	if raw := shimwire.EnvValue(env, "GIT_CONFIG_COUNT"); raw != "" {
		var err error
		count, err = strconv.Atoi(raw)
		if err != nil || count < 0 || count > len(env)/2 {
			// Let Git report the invalid configuration rather than hide it.
			return env
		}
	}
	index := strconv.Itoa(count)
	return append(shimwire.WithoutEnv(env, "GIT_CONFIG_COUNT", "GIT_CONFIG_KEY_"+index, "GIT_CONFIG_VALUE_"+index),
		"GIT_CONFIG_COUNT="+strconv.Itoa(count+1),
		"GIT_CONFIG_KEY_"+index+"=credential.https://github.com.useHttpPath", "GIT_CONFIG_VALUE_"+index+"=true")
}

func (g *gitHubSession) close() {
	_ = g.stopStep()
	if g.dir != "" {
		_ = os.RemoveAll(g.dir)
	}
}

func (g *gitHubSession) stopStep() error {
	if g.cancel == nil {
		return nil
	}
	g.cancel()
	<-g.done
	g.cancel, g.done, g.step = nil, nil, ""
	return g.publish([]byte(inactiveGitHubHosts))
}

func (g *gitHubSession) publish(hosts []byte) error {
	staged := filepath.Join(g.dir, "hosts.new")
	if err := os.WriteFile(staged, hosts, 0o600); err != nil {
		return err
	}
	return os.Rename(staged, filepath.Join(g.dir, "hosts.yml"))
}

// githubSessionStep is called in stream order. A start follows the daemon's
// signed step update at Cipher. No role or profile comes from the worker.
func (s *shim) githubSessionStep(f shimwire.GitHubSessionStep) error {
	if err := f.Validate(); err != nil {
		return err
	}
	g := &s.github
	a := s.cfg.AgentSecrets
	if a == nil || g.dir == "" || g.enrollment != f.EnrollmentID {
		return errors.New("GitHub session step does not name this worker's enrollment")
	}
	if !f.Active {
		if g.step == f.StepID {
			return g.stopStep()
		}
		return nil
	}
	if g.step == f.StepID {
		select {
		case <-g.done:
		default:
			return nil
		}
	}
	if err := g.stopStep(); err != nil {
		return err
	}
	ctx, cancel := context.WithCancel(s.commands)
	g.step, g.cancel, g.done = f.StepID, cancel, make(chan struct{})
	started := make(chan error, 1)
	done := g.done
	go func() {
		defer close(done)
		if err := s.runGitHubSession(ctx, a, g, started); err != nil && ctx.Err() == nil {
			s.log.Printf("[worker-shim] agent-secrets github-session: %v", err)
		}
	}()
	if err := <-started; err != nil {
		return errors.Join(err, g.stopStep())
	}
	return nil
}

func (s *shim) runGitHubSession(ctx context.Context, a *AgentSecrets, g *gitHubSession, started chan<- error) (result error) {
	readySent := false
	defer func() {
		if !readySent {
			started <- result
		}
	}()
	ready, writer, err := os.Pipe()
	if err != nil {
		return err
	}
	defer ready.Close()
	defer writer.Close()
	relay := filepath.Join(g.dir, "relay")
	defer func() {
		// A client killed before its defers run can leave files that prevent the
		// next step from binding the same socket path.
		for _, name := range []string{"github.sock", "config.yml", "hosts.yml"} {
			_ = os.Remove(filepath.Join(relay, name))
		}
	}()
	cmd := exec.Command(a.Binary, "github-session", "--runtime-dir", relay, "--profile", shimwire.GitHubSessionProfile, "--ready-fd", "3")
	cmd.Env = a.commandEnv(s.cfg.Env)
	cmd.ExtraFiles = []*os.File{writer}
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	liveness, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	defer liveness.Close()
	pid, err := s.children.Start(cmd)
	if err != nil {
		return err
	}
	_ = writer.Close()
	wait := make(chan error, 1)
	go func() {
		wait <- cmd.Wait()
		s.children.Done(pid)
		close(wait)
	}()
	defer func() {
		_ = liveness.Close()
		timer := time.NewTimer(3 * time.Second)
		defer timer.Stop()
		select {
		case <-wait:
		case <-timer.C:
			_ = cmd.Process.Kill()
		}
		for range wait {
		}
	}()
	// The client's own startup deadline is 20 seconds, before writing ready and closing FD 3.
	if err := ready.SetReadDeadline(time.Now().Add(22 * time.Second)); err != nil {
		return err
	}
	stopRead := context.AfterFunc(ctx, func() { _ = ready.Close() })
	data, err := io.ReadAll(io.LimitReader(ready, int64(len("unconfigured\n")+1)))
	stopRead()
	if err == nil && string(data) == "unconfigured\n" {
		// No socket or real credential was published. This role can
		// receive a prompt but its GitHub CLI stays on the dead socket.
		return ctx.Err()
	}
	if err != nil || string(data) != "ready\n" {
		return fmt.Errorf("socket did not become ready (read error %v)", err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	hosts, err := os.ReadFile(filepath.Join(relay, "hosts.yml"))
	if err != nil {
		return err
	}
	if err := g.publish(hosts); err != nil {
		return err
	}
	started <- nil
	readySent = true
	defer func() { _ = g.publish([]byte(inactiveGitHubHosts)) }()
	select {
	case err := <-wait:
		return fmt.Errorf("socket stopped: %v", err)
	case <-ctx.Done():
		return ctx.Err()
	}
}
