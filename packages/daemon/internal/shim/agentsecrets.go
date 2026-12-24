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
		// The key directory is a pod volume, which outlives a generation in a kept pod, so it may
		// hold the enrollment id of the previous generation's key. That id names no enrollment of
		// the key keygen makes now: it goes before the key does, so the forwarder waits for this
		// generation's enrollment (cipher.ErrNotEnrolled) rather than pair the old id with the new
		// key.
		if err := os.Remove(filepath.Join(a.KeyDir, enrollmentFile)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("remove the previous enrollment id from %s: %w", a.KeyDir, err)
		}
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
	s.startForwarder()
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
	if a == nil {
		answer(errors.New("this shim was started without --agent-secrets-key-dir; it enrolls nothing"))
		return
	}
	if err := writeEnrollment(a.KeyDir, f.EnrollmentID); err != nil {
		answer(err)
		return
	}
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

func (s *shim) startRenewer(enrollmentID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.renewing {
		return
	}
	s.renewing = true
	a := s.cfg.AgentSecrets
	s.renewers.Add(1)
	go func() {
		defer s.renewers.Done()
		for s.loop.Err() == nil {
			cmd := exec.CommandContext(s.loop, a.Binary, shimwire.AgentSecretsRenew, "--pod-token-file", a.TokenFile)
			tail := &lastLineWriter{}
			cmd.Env = s.cfg.Env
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
