package main

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghairlock"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
)

// ghAirlockAgentSecrets is agent-secrets as the keeper runs it: it records its arguments one a
// line in $FAKE_AGENT_SECRETS_RECORD, refuses with $FAKE_AGENT_SECRETS_REFUSAL where that is set,
// and otherwise runs the command after `--` with what agent-secrets gives the child of a GitHub
// airlock name whose command's trust already reaches the proxy: the placeholder in the name's
// variable, the proxy, and the grant's id and end.
const ghAirlockAgentSecrets = `#!/bin/sh
printf '%s\n' "$@" >"$FAKE_AGENT_SECRETS_RECORD"
if [ -n "$FAKE_AGENT_SECRETS_REFUSAL" ]; then
  printf 'agent-secrets: %s\n' "$FAKE_AGENT_SECRETS_REFUSAL" >&2
  exit 1
fi
while [ "$#" -gt 0 ] && [ "$1" != "--" ]; do shift; done
shift
export GITHUB_WRITE=airlock-placeholder-1
export HTTPS_PROXY=http://agent-secrets:airlock-placeholder-1@broker.internal.example:13381
export CIPHER_GRANT_ID=grant-1 CIPHER_GRANT_EXPIRES_AT=2026-12-24T18:00:00Z
exec "$@"
`

// The built legion's `gh-airlock keep --once` releases the owner its gh files mark through
// agent-secrets, which runs the built legion's own `gh-airlock capture`, and writes the grant to
// the mirror; a refusal is recorded as the owner's failed attempt with the line agent-secrets
// printed, and a role whose environment names no mirror is refused before anything runs.
func TestGhAirlockKeepReleasesThroughTheBuiltCapture(t *testing.T) {
	t.Parallel()
	legion := buildLegion(t)
	dir := t.TempDir()
	owners, keyDir, mirror := filepath.Join(dir, "gh"), filepath.Join(dir, "keys"), filepath.Join(dir, "state", "gh-airlock")
	acme := ghconfig.Dir(owners, "acme")
	for _, made := range []string{acme, keyDir, filepath.Dir(mirror)} {
		if err := os.MkdirAll(made, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	rendered := ghconfig.RenderAirlock(ghconfig.Render("ghs_acme_lease", "implement", time.Now().Add(time.Hour)),
		ghconfig.Airlock{Profile: "GITHUB_WRITE", Targets: []string{"acme/widget"}})
	for path, content := range map[string]string{
		filepath.Join(acme, ghconfig.HostsFile): rendered.Hosts, filepath.Join(acme, ghconfig.ConfigFile): rendered.Config,
		filepath.Join(keyDir, "enrollment"): "enr-1\n", filepath.Join(keyDir, "key.pem"): "fake key\n",
	} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fake, record := filepath.Join(dir, "agent-secrets"), filepath.Join(dir, "argv")
	if err := execfile.Write(fake, []byte(ghAirlockAgentSecrets), 0o700); err != nil {
		t.Fatal(err)
	}
	keep := func(env ...string) (int, string) {
		t.Helper()
		cmd := exec.Command(legion, "gh-airlock", "keep", "--once", "--agent-secrets-bin", fake)
		cmd.Dir = t.TempDir()
		cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "FAKE_AGENT_SECRETS_RECORD=" + record}, env...)
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		err := cmd.Run()
		var exit *exec.ExitError
		switch {
		case err == nil:
			return 0, stderr.String()
		case errors.As(err, &exit):
			return exit.ExitCode(), stderr.String()
		}
		t.Fatal(err)
		return 0, ""
	}
	role := []string{"LEGION_GH_OWNERS_DIR=" + owners, "AGENT_SECRETS_KEY_DIR=" + keyDir, ghairlock.DirVar + "=" + mirror}

	if code, stderr := keep(role[:2]...); code != 1 || !strings.Contains(stderr, ghairlock.DirVar+" is not set") {
		t.Fatalf("keep with no mirror named exited %d: %s; want 1 naming %s", code, stderr, ghairlock.DirVar)
	}
	if _, err := os.Stat(record); err == nil {
		t.Fatal("keep with no mirror named ran agent-secrets")
	}

	refusal := "this session may not hold GITHUB_WRITE (PROFILE_NOT_ALLOWED)"
	if code, stderr := keep(append(role, "FAKE_AGENT_SECRETS_REFUSAL="+refusal)...); code != 1 || !strings.Contains(stderr, refusal) {
		t.Fatalf("keep under a refusal exited %d: %s; want 1 naming the refusal", code, stderr)
	}
	if attempt, ok, err := ghairlock.LastAttempt(mirror, "acme"); !ok || err != nil || attempt.Outcome != ghairlock.OutcomeFailed ||
		attempt.Reason != "agent-secrets: exit status 1: agent-secrets: "+refusal {
		t.Fatalf("the refused attempt = %+v, %v, %v; want failed with agent-secrets' line", attempt, ok, err)
	}

	if code, stderr := keep(role...); code != 0 {
		t.Fatalf("keep exited %d: %s", code, stderr)
	}
	raw, err := os.ReadFile(record)
	if err != nil {
		t.Fatal(err)
	}
	self, err := filepath.EvalSymlinks(legion)
	if err != nil {
		t.Fatal(err)
	}
	argv := strings.Split(strings.TrimSuffix(string(raw), "\n"), "\n")
	want := []string{"GITHUB_WRITE", "--target", "acme/widget", "--ttl", "168h", "--wait", "60s", "--", self, "gh-airlock", "capture", "--profile", "GITHUB_WRITE", "--out"}
	if len(argv) != len(want)+1 || !slices.Equal(argv[:len(want)], want) || filepath.Dir(filepath.Dir(argv[len(want)])) != mirror {
		t.Fatalf("agent-secrets ran with\n%q\nwant\n%q and a capture file under %s", argv, want, mirror)
	}
	release, ok, err := ghairlock.Current(mirror, "acme")
	ends := time.Date(2026, 12, 24, 18, 0, 0, 0, time.UTC)
	if !ok || err != nil || release.GrantID != "grant-1" || release.Placeholder != "airlock-placeholder-1" || release.Enrollment != "enr-1" ||
		release.ProxyURL != "http://agent-secrets:airlock-placeholder-1@broker.internal.example:13381" ||
		release.ExpiresAt == nil || !release.ExpiresAt.Equal(ends) || len(release.CA) != 0 {
		t.Fatalf("the mirror holds %+v, %v, %v; want grant-1 to %s with no CA", release, ok, err, ends)
	}
	if attempt, ok, err := ghairlock.LastAttempt(mirror, "acme"); !ok || err != nil || attempt.Outcome != ghairlock.OutcomeOK {
		t.Fatalf("the attempt = %+v, %v, %v; want ok", attempt, ok, err)
	}
}
