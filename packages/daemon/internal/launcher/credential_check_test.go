package launcher

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

// A launcher answers a check of its slot's gh files at once, from one read of the hosts.yml the
// check names, with the check's own id: a check of the digest of the token the file holds is OK, a
// check of another digest is not, and so is a check of a file that holds no token yet, and none
// waits for the file to change. A check that does not validate, one that names a file outside the
// slot's gh directory, and a check of the controller's launcher, which reads its gh directory only
// from a start, are each refused with their cause.
func TestALauncherAnswersACredentialCheck(t *testing.T) {
	t.Parallel()
	rolesDir := t.TempDir()
	gh := filepath.Join(rolesDir, "architect", RoleGHDir)
	hosts := filepath.Join(gh, "sjawhar", ghconfig.HostsFile)
	if err := os.MkdirAll(filepath.Dir(hosts), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(hosts, []byte(ghconfig.Render("ghs_implement", "implement", time.Date(2026, 10, 8, 13, 0, 0, 0, time.UTC)).Hosts), 0o600); err != nil {
		t.Fatal(err)
	}
	digest := func(token string) string {
		sum := sha256.Sum256([]byte(token))
		return hex.EncodeToString(sum[:])
	}
	m := &manager{role: "architect", namespaced: true, cfg: Config{RolesDir: rolesDir}, requests: map[string]request{}}

	for _, tc := range []struct {
		name      string
		hostsFile string
		token     string
		ok        bool
	}{
		{"the token the slot's hosts.yml holds", "sjawhar/" + ghconfig.HostsFile, "ghs_implement", true},
		{"another App's token", "sjawhar/" + ghconfig.HostsFile, "ghs_review", false},
		{"a hosts.yml the slot does not hold yet", "acme/" + ghconfig.HostsFile, "ghs_implement", false},
	} {
		asked := time.Now()
		got := m.checkGitHubCredential(shimwire.LauncherCredentialCheck{ID: "check-1", HostsFile: tc.hostsFile, TokenDigest: digest(tc.token)})
		if want := (shimwire.LauncherCredentialCheckResult{ID: "check-1", OK: tc.ok}); got != want {
			t.Errorf("a check of %s = %+v, want %+v", tc.name, got, want)
		}
		if took := time.Since(asked); took > time.Second {
			t.Errorf("a check of %s took %s, want an answer at once", tc.name, took)
		}
	}

	for _, tc := range []struct {
		name  string
		m     *manager
		check shimwire.LauncherCredentialCheck
	}{
		{"a check that names no token digest", m,
			shimwire.LauncherCredentialCheck{ID: "check-2", HostsFile: "sjawhar/" + ghconfig.HostsFile}},
		{"a check of a file outside the slot's gh directory", m,
			shimwire.LauncherCredentialCheck{ID: "check-3", HostsFile: "../../tester/gh/sjawhar/" + ghconfig.HostsFile, TokenDigest: digest("ghs_implement")}},
		{"a check of the controller's launcher", &manager{role: "controller", requests: map[string]request{}},
			shimwire.LauncherCredentialCheck{ID: "check-4", HostsFile: "sjawhar/" + ghconfig.HostsFile, TokenDigest: digest("ghs_implement")}},
	} {
		got := tc.m.checkGitHubCredential(tc.check)
		if got.ID != tc.check.ID || got.OK || got.Error == "" {
			t.Errorf("%s = %+v, want a refusal of check %s with its cause", tc.name, got, tc.check.ID)
		}
	}
}

// Every hello a launcher of this release writes says it waits for the credential its start names
// and answers a check of its slot's gh files (shimwire.LauncherHello.CredentialWait,
// CredentialCheck): the daemon sends a check only to a launcher that said so, and a launcher of an
// image before the check, which says nothing of it, would end its connection on the frame. The
// single role of a controller pod says it, and so does each role of an issue pod's one container,
// on its own connection.
//
// The control: a hello without CredentialCheck fails here.
func TestALaunchersHelloSaysItAnswersACredentialCheck(t *testing.T) {
	// Not parallel: it writes the package variable roleHome (newFleet), which parallel tests read.
	if hello := newRig(t).hello; !hello.CredentialWait || !hello.CredentialCheck {
		t.Errorf("the single role's hello = %#v, want it to say it waits for its start's credential and answers a credential check", hello)
	}
	f := newFleet(t, 2*time.Second, "tester", "reviewer")
	for _, role := range []string{"tester", "reviewer"} {
		if hello := f.role(role).hello; !hello.CredentialWait || !hello.CredentialCheck {
			t.Errorf("role %s's hello = %#v, want it to say it waits for its start's credential and answers a credential check", role, hello)
		}
	}
}
