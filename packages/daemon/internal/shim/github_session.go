package shim

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/envoy/cipherwire"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

var errGitHubSessionLegacy = errors.New("the worker's role keeps its owner credential route")

type gitHubSession struct {
	dir        string
	keyDir     string
	brokerURL  string
	binary     string
	tmux       bool
	enrollment string
	step       string
	ready      bool
	legacy     bool
	served     bool
	cancel     context.CancelFunc
	done       chan struct{}
}

func (g *gitHubSession) legacyRoute() string { return shimwire.GitHubCipherLegacyRoute(g.dir) }

func (g *gitHubSession) prepare(cfg Config) error {
	launchFile := shimwire.EnvValue(cfg.Env, shimwire.GitHubCipherLaunchFile)
	switch {
	case launchFile != "":
		file, err := os.Open(launchFile)
		if err != nil {
			return err
		}
		defer file.Close()
		info, err := file.Stat()
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&^0o640 != 0 || info.Size() > 8192 {
			return errors.New("unsafe tmux GitHub enrollment file")
		}
		var launch shimwire.TmuxGitHubLaunch
		if err := json.NewDecoder(io.LimitReader(file, 8192)).Decode(&launch); err != nil ||
			len(launch.Key) == 0 || launch.BrokerURL == "" || !filepath.IsAbs(launch.Binary) {
			return errors.New("invalid tmux GitHub enrollment file")
		}
		g.tmux = true
		g.brokerURL, g.binary = launch.BrokerURL, launch.Binary
		g.keyDir, err = os.MkdirTemp("", "legion-gh-key-")
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(g.keyDir, "key.pem"), launch.Key, 0o600); err != nil {
			return err
		}
		if launch.EnrollmentID != "" {
			if err := writeEnrollment(g.keyDir, launch.EnrollmentID); err != nil {
				return err
			}
		}
	case shimwire.EnvValue(cfg.Env, shimwire.GitHubCipherEnabled) != "1":
		return nil
	case cfg.AgentSecrets == nil:
		return errors.New("Cipher GitHub routing requires an agent enrollment")
	default:
		g.keyDir, g.binary = cfg.AgentSecrets.KeyDir, cfg.AgentSecrets.Binary
		g.brokerURL = shimwire.EnvValue(cfg.Env, "AGENT_SECRETS_URL")
	}
	base, err := filepath.EvalSymlinks("/tmp")
	if err != nil {
		return err
	}
	if g.dir, err = os.MkdirTemp(base, "legion-gh-"); err != nil {
		return err
	}
	return os.WriteFile(g.legacyRoute(), nil, 0o600)
}

func (g *gitHubSession) stop() error {
	if g.cancel != nil {
		g.cancel()
		<-g.done
		g.cancel, g.done = nil, nil
	}
	g.enrollment, g.step = "", ""
	g.ready, g.legacy = false, false
	for _, name := range []string{"github.sock", "hosts.yml", "config.yml"} {
		if err := os.Remove(filepath.Join(g.dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	if g.served {
		if err := os.Remove(g.legacyRoute()); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}

func (g *gitHubSession) close() {
	if g.dir != "" {
		_ = g.stop()
		_ = os.RemoveAll(g.dir)
		_ = os.Remove(g.legacyRoute())
	}
	if g.tmux && g.keyDir != "" {
		_ = os.RemoveAll(g.keyDir)
	}
}

// disconnected ends a step whose start the dropped stream left unfinished. A ready step keeps its
// socket and a legacy step keeps its owner credential route, so the worker's gh works until the
// daemon sends the step again.
func (g *gitHubSession) disconnected() {
	if g.step != "" && !g.ready && !g.legacy {
		_ = g.stop()
	}
}

func (s *shim) githubSessionStep(frame shimwire.GitHubSessionStep) error {
	if err := frame.Validate(); err != nil {
		return err
	}
	g := &s.github
	if g.dir == "" {
		return errors.New("the worker has no Cipher GitHub session")
	}
	if !frame.Active {
		if g.enrollment == frame.EnrollmentID && g.step == frame.StepID {
			return g.stop()
		}
		return nil
	}
	enrollment, err := os.ReadFile(filepath.Join(g.keyDir, enrollmentFile))
	if err != nil || strings.TrimSpace(string(enrollment)) != frame.EnrollmentID {
		return errors.New("the GitHub step does not identify this enrolled worker session")
	}
	if g.enrollment == frame.EnrollmentID && g.step == frame.StepID && g.legacy {
		return nil
	}
	if g.enrollment == frame.EnrollmentID && g.step == frame.StepID && g.ready {
		select {
		case <-g.done:
		default:
			return nil
		}
	}
	if err := g.stop(); err != nil {
		return err
	}
	g.enrollment, g.step = frame.EnrollmentID, frame.StepID
	ctx, cancel := context.WithCancel(s.commands)
	g.cancel, g.done = cancel, make(chan struct{})
	ready, done := make(chan error, 1), g.done
	go func() {
		exited := s.runGitHubSession(ctx, frame.Session, ready)
		close(done)
		if exited && ctx.Err() == nil {
			s.out.reconnect()
		}
	}()
	switch err := <-ready; {
	case errors.Is(err, runtime.ErrGitHubCipherUnreachable):
		return err
	case errors.Is(err, errGitHubSessionLegacy):
		if err := os.WriteFile(g.legacyRoute(), nil, 0o600); err != nil {
			return err
		}
		g.legacy = true
		return nil
	case err != nil:
		return errors.Join(err, g.stop())
	}
	g.ready, g.served = true, true
	if err := os.Remove(g.legacyRoute()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return errors.Join(err, g.stop())
	}
	return nil
}

func (g *gitHubSession) enrollmentEnv(env []string) []string {
	return append(shimwire.WithoutEnv(env, "AGENT_SECRETS_KEY_DIR", "AGENT_SECRETS_HELPER_SOCK", "AGENT_SECRETS_URL",
		"OMP_SESSION_ID", "ENVOY_SESSION_ID", "CLAUDE_CODE_SESSION_ID", "CODEX_THREAD_ID"),
		"AGENT_SECRETS_KEY_DIR="+g.keyDir, "AGENT_SECRETS_URL="+g.brokerURL)
}

func (s *shim) runGitHubSession(ctx context.Context, session string, started chan<- error) bool {
	g := &s.github
	ready, writer, err := os.Pipe()
	if err != nil {
		started <- err
		return false
	}
	defer ready.Close()
	defer writer.Close()
	cmd := exec.Command(g.binary, "github-session", "--runtime-dir", g.dir, "--profile", cipherwire.GitHubSessionCapability, "--ready-fd", "3")
	cmd.Env = append(g.enrollmentEnv(s.cfg.Env), "ENVOY_SESSION_ID="+session)
	cmd.ExtraFiles = []*os.File{writer}
	cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
	liveness, err := cmd.StdinPipe()
	if err != nil {
		started <- err
		return false
	}
	defer liveness.Close()
	pid, err := s.children.Start(cmd)
	if err != nil {
		started <- err
		return false
	}
	_ = writer.Close()
	wait := make(chan error, 1)
	go func() {
		wait <- cmd.Wait()
		s.children.Done(pid)
	}()
	if err := ready.SetReadDeadline(time.Now().Add(22 * time.Second)); err != nil {
		started <- err
	} else {
		stopRead := context.AfterFunc(ctx, func() { _ = ready.Close() })
		data, err := io.ReadAll(io.LimitReader(ready, 16))
		stopRead()
		switch {
		case err == nil && string(data) == "unreachable\n" && ctx.Err() == nil:
			started <- runtime.ErrGitHubCipherUnreachable
		case err == nil && string(data) == "legacy\n" && ctx.Err() == nil:
			started <- errGitHubSessionLegacy
		case err == nil && string(data) == "ready\n" && ctx.Err() == nil:
			started <- nil
			select {
			case err := <-wait:
				s.log.Printf("[worker-shim] Cipher GitHub socket stopped: %v", err)
				return true
			case <-ctx.Done():
			}
		default:
			started <- fmt.Errorf("Cipher GitHub socket did not become ready (read error %v)", err)
		}
	}
	_ = liveness.Close()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()
	select {
	case <-wait:
	case <-timer.C:
		_ = cmd.Process.Kill()
		<-wait
	}
	return false
}
