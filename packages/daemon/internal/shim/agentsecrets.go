package shim

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

type AgentSecrets struct {
	KeyDir, TokenFile, Binary string
}

const enrollmentFile = "enrollment"

const keygenTimeout = 30 * time.Second

const renewRestartDelay = 5 * time.Second

const permanentRenewExitCode = 76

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

func (s *shim) identity() (*shimwire.AgentSecretsHello, error) {
	a := s.cfg.AgentSecrets
	if a == nil {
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

func readPodToken(a *AgentSecrets) (string, error) {
	token, err := os.ReadFile(a.TokenFile)
	if err != nil {
		return "", fmt.Errorf("agent-secrets: read the projected token %s: %w", a.TokenFile, err)
	}
	return strings.TrimSpace(string(token)), nil
}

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
	if s.cfg.AgentSecrets == nil {
		answer("", errors.New("this shim was started without --agent-secrets-key-dir; it has no projected token"))
		return
	}
	answer(readPodToken(s.cfg.AgentSecrets))
}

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
	env := s.cfg.Env
	if s.github.tmux {
		a = &AgentSecrets{KeyDir: s.github.keyDir, Binary: s.github.binary}
		env = s.github.enrollmentEnv(env)
	}
	if a == nil {
		answer(errors.New("this shim was started without --agent-secrets-key-dir; it enrolls nothing"))
		return
	}
	if err := writeEnrollment(a.KeyDir, f.EnrollmentID); err != nil {
		answer(err)
		return
	}
	s.log.Printf("[worker-shim] agent-secrets: enrolled as %s", f.EnrollmentID)
	s.startRenewerWith(f.EnrollmentID, a, env)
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

func (s *shim) startRenewerWith(enrollmentID string, a *AgentSecrets, env []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.enrollment == enrollmentID {
		return
	}
	if s.endRenewal != nil {
		s.endRenewal()
	}
	renewal, end := context.WithCancel(s.loop)
	s.enrollment, s.endRenewal = enrollmentID, end
	s.renewers.Add(1)
	go s.renew(renewal, a, enrollmentID, env)
}

func (s *shim) renew(ctx context.Context, a *AgentSecrets, enrollmentID string, env []string) {
	defer s.renewers.Done()
	args := []string{shimwire.AgentSecretsRenew}
	if a.TokenFile != "" {
		args = append(args, "--pod-token-file", a.TokenFile)
	}
	for ctx.Err() == nil {
		cmd := exec.CommandContext(ctx, a.Binary, args...)
		tail := &lastLineWriter{}
		cmd.Env = env
		cmd.Stdout = os.Stderr
		cmd.Stderr = io.MultiWriter(os.Stderr, tail)
		pid, err := s.children.Start(cmd)
		if err != nil {
			s.log.Printf("[worker-shim] agent-secrets: renewer could not start: %v; retrying in %s", err, renewRestartDelay)
		} else {
			s.log.Printf("[worker-shim] agent-secrets: renewer started (pid %d) for enrollment %s", pid, enrollmentID)
			err := cmd.Wait()
			s.children.Done(pid)
			if ctx.Err() != nil {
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
		case <-ctx.Done():
			return
		}
	}
}
