package shim

import (
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/subreaper"
)

func TestAReadyGitHubHelperExitCausesShimReconnect(t *testing.T) {
	t.Parallel()
	keyDir := t.TempDir()
	if err := writeEnrollment(keyDir, "current-enrollment"); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(t.TempDir(), "github-helper")
	if err := os.WriteFile(helper, []byte("#!/bin/sh\nprintf 'ready\\n' >&3\nexec 3>&-\nexit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	s := &shim{
		commands: t.Context(), log: log.New(io.Discard, "", 0), children: subreaper.NewGuard(),
		github: gitHubSession{dir: t.TempDir(), keyDir: keyDir, binary: helper},
	}
	defer s.github.close()
	worker, daemon := net.Pipe()
	defer worker.Close()
	defer daemon.Close()
	s.out.attach(worker, shimwire.NewWriter(worker), true)
	if err := s.githubSessionStep(shimwire.GitHubSessionStep{
		EnrollmentID: "current-enrollment", StepID: "current-step", Session: "current-session", Active: true,
	}); err != nil {
		t.Fatalf("start the role helper: %v", err)
	}
	if err := daemon.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := daemon.Read(make([]byte, 1)); !errors.Is(err, io.EOF) {
		t.Fatalf("daemon stream after the ready helper exited: %v, want EOF to initiate reconnect", err)
	}
	select {
	case <-s.github.done:
	default:
		t.Fatal("the stream closed before the shim stopped reporting the dead helper as ready")
	}
}
