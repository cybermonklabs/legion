package launcher

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestALauncherAnswersACredentialCheck(t *testing.T) {
	t.Parallel()
	roles := t.TempDir()
	root := filepath.Join(roles, "architect", RoleGHDir)
	writeHosts(t, root, "implement-fixture-token", "implement")
	m := &manager{role: "architect", namespaced: true, cfg: Config{RolesDir: roles}}
	for _, tc := range []struct {
		name, path, token string
		pass              bool
	}{
		{"matching token", "sjawhar/hosts.yml", "implement-fixture-token", true},
		{"another App's token", "sjawhar/hosts.yml", "review-fixture-token", false},
		{"projection not present yet", "acme/hosts.yml", "implement-fixture-token", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := m.checkGitHubCredential(shimwire.LauncherCredentialCheck{ID: "proof", HostsFile: tc.path, TokenDigest: shimwire.GitHubTokenDigest(tc.token)})
			if want := (shimwire.LauncherCredentialCheckResult{ID: "proof", OK: tc.pass}); got != want {
				t.Fatalf("proof = %+v, want %+v", got, want)
			}
		})
	}
	for _, path := range []string{"../tester/gh/sjawhar/hosts.yml", "/etc/hosts.yml", "sjawhar/config.yml", "sjawhar/../sjawhar/hosts.yml"} {
		got := m.checkGitHubCredential(shimwire.LauncherCredentialCheck{ID: "invalid", HostsFile: path, TokenDigest: shimwire.GitHubTokenDigest("implement-fixture-token")})
		if got.ID != "invalid" || got.OK || got.Error == "" {
			t.Fatalf("invalid path %q = %+v", path, got)
		}
	}
	for _, tc := range []struct {
		name    string
		manager *manager
		command shimwire.LauncherCredentialCheck
	}{
		{"missing digest", m, shimwire.LauncherCredentialCheck{ID: "invalid", HostsFile: "sjawhar/hosts.yml"}},
		{"controller without a start", &manager{role: "controller"}, shimwire.LauncherCredentialCheck{ID: "controller", HostsFile: "sjawhar/hosts.yml", TokenDigest: shimwire.GitHubTokenDigest("implement-fixture-token")}},
	} {
		got := tc.manager.checkGitHubCredential(tc.command)
		if got.ID != tc.command.ID || got.OK || got.Error == "" {
			t.Fatalf("%s = %+v, want refusal with its id and reason", tc.name, got)
		}
	}
}

func TestACredentialCheckReadsOnlyABoundedRegularFile(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"symlink", "fifo", "oversized", "directory"} {
		t.Run(kind, func(t *testing.T) {
			roles := t.TempDir()
			root := filepath.Join(roles, "architect", RoleGHDir)
			dir := filepath.Join(root, "sjawhar")
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, ghconfig.HostsFile)
			var err error
			switch kind {
			case "symlink":
				target := filepath.Join(t.TempDir(), "hosts.yml")
				err = os.WriteFile(target, []byte(ghconfig.Render("implement-fixture-token", "implement", credentialExpiry).Hosts), 0o600)
				if err == nil {
					err = os.Symlink(target, file)
				}
			case "fifo":
				err = syscall.Mkfifo(file, 0o600)
			case "oversized":
				err = os.WriteFile(file, []byte(strings.Repeat("x", ghconfig.MaxFileBytes+1)), 0o600)
			case "directory":
				err = os.Mkdir(file, 0o700)
			}
			if err != nil {
				t.Fatal(err)
			}
			m := &manager{role: "architect", namespaced: true, cfg: Config{RolesDir: roles}}
			finished := make(chan shimwire.LauncherCredentialCheckResult, 1)
			go func() {
				finished <- m.checkGitHubCredential(shimwire.LauncherCredentialCheck{ID: "bounded", HostsFile: "sjawhar/hosts.yml", TokenDigest: shimwire.GitHubTokenDigest("implement-fixture-token")})
			}()
			got := testwait.ReceiveWithin(t, time.Second, "the credential check's answer", "the check must read the "+kind+" once and never wait on it", finished)
			if got.OK || got.Error == "" {
				t.Fatalf("%s proof = %+v, want a bounded read error", kind, got)
			}
		})
	}
}

func TestALaunchersHelloSaysItAnswersACredentialCheck(t *testing.T) {
	// Not parallel: it writes the package variable roleHome (newFleet), which parallel tests read.
	if hello := newRig(t).hello; !hello.CredentialWait || !hello.CredentialCheck {
		t.Fatalf("controller hello = %+v", hello)
	}
	fleet := newFleet(t, 2*time.Second, "tester", "reviewer")
	for _, role := range []string{"tester", "reviewer"} {
		if hello := fleet.role(role).hello; !hello.CredentialWait || !hello.CredentialCheck {
			t.Fatalf("%s hello = %+v", role, hello)
		}
	}
}
