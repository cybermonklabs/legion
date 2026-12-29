package shim

import (
	"bytes"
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

func newGitHubRoleTestShim(t *testing.T, helperScript string) *shim {
	t.Helper()
	keyDir := t.TempDir()
	if err := writeEnrollment(keyDir, "current-enrollment"); err != nil {
		t.Fatal(err)
	}
	helper := filepath.Join(t.TempDir(), "github-helper")
	if err := os.WriteFile(helper, []byte(helperScript), 0o700); err != nil {
		t.Fatal(err)
	}
	s := &shim{
		commands: t.Context(), log: log.New(io.Discard, "", 0), children: subreaper.NewGuard(),
		github: gitHubSession{dir: t.TempDir(), keyDir: keyDir, binary: helper},
	}
	t.Cleanup(s.github.close)
	return s
}

func TestAReadyGitHubHelperExitCausesShimReconnect(t *testing.T) {
	t.Parallel()
	s := newGitHubRoleTestShim(t, "#!/bin/sh\nprintf 'ready\\n' >&3\nexec 3>&-\nexit 0\n")
	worker, daemon := net.Pipe()
	defer worker.Close()
	defer daemon.Close()
	s.out.attach(worker, shimwire.NewWriter(worker), true)
	if err := s.githubSessionStep(shimwire.GitHubSessionStep{
		ID: "start", EnrollmentID: "current-enrollment", StepID: "current-step", Session: "current-session", Active: true,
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

func TestGitHubRoleStepStopsOnlyOnAMatchingExplicitRequest(t *testing.T) {
	t.Parallel()
	s := newGitHubRoleTestShim(t, "#!/bin/sh\nprintf 'ready\\n' >&3\nexec 3>&-\nread -r line || :\n")
	if err := s.githubSessionStep(shimwire.GitHubSessionStep{
		ID: "start", EnrollmentID: "current-enrollment", StepID: "current-step", Session: "current-session", Active: true,
	}); err != nil {
		t.Fatalf("start the role helper: %v", err)
	}
	done := s.github.done
	for _, line := range []string{
		`{"type":"github-session-step","id":"missing-active","enrollmentId":"current-enrollment","stepId":"current-step"}`,
		`{"type":"github-session-step","id":"wrong-enrollment","enrollmentId":"other-enrollment","stepId":"current-step","active":false}`,
		`{"type":"github-session-step","id":"wrong-step","enrollmentId":"current-enrollment","stepId":"other-step","active":false}`,
	} {
		s.fromDaemon([]byte(line))
		select {
		case <-done:
			t.Fatalf("the role helper stopped after %s", line)
		default:
		}
	}
	s.fromDaemon([]byte(`{"type":"github-session-step","id":"stop","enrollmentId":"current-enrollment","stepId":"current-step","active":false}`))
	select {
	case <-done:
	default:
		t.Fatal("the role helper kept running after the matching stop")
	}
}

func TestGitHubRoleStepReportsOnlyTheWorkersDialFailure(t *testing.T) {
	t.Parallel()
	s := newGitHubRoleTestShim(t, "#!/bin/sh\nprintf 'unreachable\\n' >&3\n")
	var reply bytes.Buffer
	s.out.w = shimwire.NewWriter(&reply)
	s.fromDaemon([]byte(`{"type":"github-session-step","id":"wrong-start","enrollmentId":"other-enrollment","stepId":"current-step","session":"current-session","active":true,"unreachable":true}`))
	frame, err := shimwire.Decode(reply.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	refused, ok := frame.(shimwire.GitHubSessionStepResult)
	if !ok || refused.ID != "wrong-start" || refused.OK || refused.Unreachable || refused.Error == "" {
		t.Fatalf("wrong enrollment returned %+v, want a refusal", frame)
	}
	reply.Reset()
	s.fromDaemon([]byte(`{"type":"github-session-step","id":"start","enrollmentId":"current-enrollment","stepId":"current-step","session":"current-session","active":true}`))
	frame, err = shimwire.Decode(reply.Bytes())
	if err != nil {
		t.Fatal(err)
	}
	want := shimwire.GitHubSessionStepResult{ID: "start", OK: true, Unreachable: true}
	if frame != want {
		t.Fatalf("worker dial failure returned %+v, want %+v", frame, want)
	}
}
