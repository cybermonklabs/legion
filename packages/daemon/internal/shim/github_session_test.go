package shim

import (
	"bytes"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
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
	writeHelperProgram(t, helper, helperScript)
	s := &shim{
		commands: t.Context(), log: log.New(io.Discard, "", 0), children: subreaper.NewGuard(),
		github: gitHubSession{dir: t.TempDir(), keyDir: keyDir, binary: helper},
	}
	t.Cleanup(s.github.close)
	return s
}

// writeHelperProgram writes an executable script under the fork lock, as paneuser does for a
// program: a child that another test forks while the file is still open for writing would hold
// it open, and running the script would then fail with "text file busy".
func writeHelperProgram(t *testing.T, path, script string) {
	t.Helper()
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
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
	if err := daemon.SetReadDeadline(time.Now().Add(time.Second)); err != nil && !errors.Is(err, io.ErrClosedPipe) {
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
	s.fromDaemon([]byte(`{"type":"github-session-step","id":"wrong-start","enrollmentId":"other-enrollment","stepId":"current-step","session":"current-session","active":true}`))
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

func TestGitHubRoleKeepsTheLegacyRouteUntilItsFirstReadyHelper(t *testing.T) {
	t.Parallel()
	type step struct {
		when, helper, step               string
		legacy, held, misaddressed, drop bool
	}
	for _, tc := range []struct {
		name  string
		steps []step
	}{
		{"a ready helper", []step{
			{when: "a first role Cipher does not serve", helper: "legacy", step: "a", legacy: true},
			{when: "a dial failure before the first ready helper", helper: "unreachable", step: "b", legacy: true},
			{when: "the first ready helper", helper: "ready", step: "b"},
			{when: "a dial failure after a ready helper", helper: "unreachable", step: "c"},
			{when: "a later role Cipher does not serve", helper: "legacy", step: "d", legacy: true},
			{when: "that role's step sent again", helper: "unreachable", step: "d", legacy: true, held: true},
			{when: "a dial failure after that role, once a helper was ready", helper: "unreachable", step: "e"},
			{when: "a last role Cipher does not serve", helper: "legacy", step: "f", legacy: true},
		}},
		{"failures before the first ready helper", []step{
			{when: "a dial failure before any answer", helper: "unreachable", step: "a", legacy: true},
			{when: "a helper that exits with nothing on its ready descriptor", helper: "refused", step: "a", legacy: true},
			{when: "a step the shim refuses as addressed to another enrollment", helper: "ready", step: "b", legacy: true, misaddressed: true},
			{when: "the first ready helper", helper: "ready", step: "a"},
			{when: "a helper that exits with nothing on its ready descriptor after a ready helper", helper: "refused", step: "c"},
		}},
		{"a dropped daemon stream", []step{
			{when: "the first ready helper", helper: "ready", step: "a"},
			{when: "a later role Cipher does not serve", helper: "legacy", step: "b", legacy: true},
			{when: "a dropped daemon stream", drop: true, legacy: true},
			{when: "that role's step sent again after the reconnect", helper: "unreachable", step: "b", legacy: true, held: true},
			{when: "a dial failure for the next role", helper: "unreachable", step: "c"},
			{when: "a dropped daemon stream after that dial failure", drop: true},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			runs := filepath.Join(t.TempDir(), "runs")
			scripts := map[string]string{"refused": "#!/bin/sh\necho refused >>'" + runs + "'\nexit 1\n"}
			for _, answer := range []string{"unreachable", "ready", "legacy"} {
				scripts[answer] = "#!/bin/sh\necho " + answer + " >>'" + runs + "'\nprintf '" + answer + "\\n' >&3\nexec 3>&-\nread -r line || :\n"
			}
			helpers := map[string]string{}
			for name, script := range scripts {
				helpers[name] = filepath.Join(t.TempDir(), name)
				writeHelperProgram(t, helpers[name], script)
			}
			s := newGitHubRoleTestShim(t, "#!/bin/sh\nexit 1\n")
			if err := s.github.prepare(Config{
				Env:          []string{shimwire.GitHubCipherEnabled + "=1", "AGENT_SECRETS_URL=http://example.invalid"},
				AgentSecrets: &AgentSecrets{KeyDir: s.github.keyDir, Binary: s.github.binary},
			}); err != nil {
				t.Fatal(err)
			}
			worker, daemon := net.Pipe()
			defer worker.Close()
			defer daemon.Close()
			s.out.attach(worker, shimwire.NewWriter(worker), true)
			legacy := s.github.dir + ".legacy"
			route := func(when string, want bool) {
				t.Helper()
				info, err := os.Lstat(legacy)
				if got := err == nil && info.Mode().IsRegular(); got != want {
					t.Fatalf("%s: legacy route %t (%v), want %t", when, got, err, want)
				}
			}
			route("first launch", true)
			ran := ""
			for _, st := range tc.steps {
				if st.drop {
					s.github.disconnected()
					route(st.when, st.legacy)
					if !st.legacy && s.github.step != "" {
						t.Fatalf("%s: the shim kept the unfinished step %q", st.when, s.github.step)
					}
					continue
				}
				s.github.binary = helpers[st.helper]
				enrollment := "current-enrollment"
				if st.misaddressed {
					enrollment = "other-enrollment"
				}
				err := s.githubSessionStep(shimwire.GitHubSessionStep{
					ID: "start", EnrollmentID: enrollment, StepID: st.step, Session: "current-session", Active: true,
				})
				unreachable := errors.Is(err, runtime.ErrGitHubCipherUnreachable)
				switch {
				case st.misaddressed:
					if err == nil || unreachable {
						t.Fatalf("%s: step returned %v, want the shim's refusal", st.when, err)
					}
				case st.held || st.helper == "ready" || st.helper == "legacy":
					if err != nil {
						t.Fatalf("%s: step returned %v, want success", st.when, err)
					}
				case st.helper == "unreachable" && !unreachable, st.helper == "refused" && (err == nil || unreachable):
					t.Fatalf("%s: step returned %v, want the %s helper's failure", st.when, err, st.helper)
				}
				if !st.held && !st.misaddressed {
					ran += st.helper + "\n"
				}
				route(st.when, st.legacy)
			}
			if got, err := os.ReadFile(runs); err != nil || string(got) != ran {
				t.Fatalf("helper runs %q (%v), want %q: a step the worker holds on the legacy route ran its helper again, or a step ran none", got, err, ran)
			}
			err := daemon.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
			if err == nil {
				_, err = daemon.Read(make([]byte, 1))
			}
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrClosedPipe) {
				t.Fatalf("a helper that kept the worker on the legacy route made the shim reconnect: %v", err)
			}
			s.github.close()
			route("close", false)
		})
	}
}
