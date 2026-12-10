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
	// Not parallel: the single-role controller launcher reads its container's environment.
	root := credentialFiles(t, "implement-fixture-token", "implement")
	t.Setenv("LEGION_GH_OWNERS_DIR", root)
	g := runControllerLauncher(t)
	g.acceptController(shimwire.LauncherHelloAck{})
	if !g.hello.CredentialCheck {
		t.Fatal("the controller launcher did not advertise the credential check")
	}
	for _, tc := range []struct {
		name, path, token string
		pass              bool
	}{
		{"matching token", "sjawhar/hosts.yml", "implement-fixture-token", true},
		{"another App's token", "sjawhar/hosts.yml", "review-fixture-token", false},
		{"projection not present yet", "acme/hosts.yml", "implement-fixture-token", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := g.answer(shimwire.LauncherCredentialCheck{ID: "proof", HostsFile: tc.path, TokenDigest: shimwire.GitHubTokenDigest(tc.token)})
			if want := (shimwire.LauncherCredentialCheckResult{ID: "proof", OK: tc.pass}); got != want {
				t.Fatalf("proof = %+v, want %+v", got, want)
			}
		})
	}
	for _, path := range []string{"../tester/gh/sjawhar/hosts.yml", "/etc/hosts.yml", "sjawhar/config.yml", "sjawhar/../sjawhar/hosts.yml"} {
		got, ok := g.answer(shimwire.LauncherCredentialCheck{ID: "invalid", HostsFile: path, TokenDigest: shimwire.GitHubTokenDigest("implement-fixture-token")}).(shimwire.LauncherCredentialCheckResult)
		if !ok || got.ID != "invalid" || got.OK || got.Error == "" {
			t.Fatalf("invalid path %q = %+v", path, got)
		}
	}
	if got, ok := g.answer(shimwire.LauncherCredentialCheck{ID: "missing-digest", HostsFile: "sjawhar/hosts.yml"}).(shimwire.LauncherCredentialCheckResult); !ok || got.ID != "missing-digest" || got.OK || got.Error == "" {
		t.Fatalf("missing digest = %+v, want refusal with its id and reason", got)
	}
}

func TestACredentialCheckAnswersWhileAStartWaitsForItsGhFiles(t *testing.T) {
	// Not parallel: the single-role controller launcher reads its container's environment.
	root := credentialFiles(t, "ghs_review", "review")
	t.Setenv("LEGION_GH_OWNERS_DIR", root)
	g := runControllerLauncher(t)
	g.acceptController(shimwire.LauncherHelloAck{})
	marker := filepath.Join(t.TempDir(), "child-started")
	start := g.childStart(1, marker, map[string]string{"LEGION_BOOT_TOKEN": "start-entered"})
	start.GitHubCredential = credentialFor("ghs_not_projected", 10*time.Minute)
	g.send(start)
	// writeFiles precedes the credential wait. Seeing its file proves the serial loop entered
	// this start; the missing token prevents it from reaching the child.
	if !testwait.Holds(beforeDeadline(t), testwait.Poll, func() bool {
		_, err := os.Stat(filepath.Join(g.generationDir(1), "LEGION_BOOT_TOKEN"))
		return err == nil
	}) {
		t.Fatal("the start did not enter its generation")
	}
	check := shimwire.LauncherCredentialCheck{ID: "while-start-waits", HostsFile: "sjawhar/hosts.yml", TokenDigest: shimwire.GitHubTokenDigest("ghs_review")}
	if got := g.answer(check); got != (shimwire.LauncherCredentialCheckResult{ID: check.ID, OK: true}) {
		t.Fatalf("answer while the start waits = %+v", got)
	}
	requireNeverRan(t, marker)
	g.send(shimwire.LauncherStop{ID: "stop-1", Generation: 1, GraceMs: 1000})
	requireStoppedStart(t, g.reply(), start.ID, 1)
	if got, ok := g.reply().(shimwire.LauncherStopResult); !ok || !got.OK || got.ID != "stop-1" {
		t.Fatalf("stop = %+v", got)
	}
}

func TestACredentialCheckReadsOnlyItsLaunchersSlot(t *testing.T) {
	// Not parallel: newFleet writes the package variable roleHome.
	fleet := newFleet(t, 2*time.Second, "tester", "reviewer")
	for _, role := range []string{"tester", "reviewer"} {
		writeHosts(t, filepath.Join(fleet.rolesDir, role, RoleGHDir), "ghs_"+role, "review")
	}
	for _, role := range []string{"tester", "reviewer"} {
		for _, tokenRole := range []string{"tester", "reviewer"} {
			check := shimwire.LauncherCredentialCheck{ID: "slot-proof", HostsFile: "sjawhar/hosts.yml", TokenDigest: shimwire.GitHubTokenDigest("ghs_" + tokenRole)}
			if got := fleet.role(role).answer(check); got != (shimwire.LauncherCredentialCheckResult{ID: check.ID, OK: role == tokenRole}) {
				t.Fatalf("%s's proof of %s = %+v", role, tokenRole, got)
			}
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
