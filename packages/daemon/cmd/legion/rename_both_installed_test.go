package main

import (
	"context"
	"log/slog"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/app/legiontest"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	legionclaim "github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// installedOnBoth is namedTokens with the App installed on both accounts of the configured pair:
// cybermonklabs, which holds the repository sjawhar/legion moved to, and sjawhar, which holds
// every other repository of that account. That is this deployment's own case: the implement App's
// sjawhar installation holds 151 repositories and not cybermonklabs/legion.
type installedOnBoth struct{ namedTokens }

func (installedOnBoth) InstalledOwners(context.Context, appauth.AppRole) ([]string, error) {
	return []string{"cybermonklabs", "sjawhar"}, nil
}

// bothInstalledBundle writes the implementer's bundle for an issue recorded on sjawhar/legion.
// The project serves cybermonklabs/legion, the configured pair moves the repository there, and
// the App is installed on both owners. No claim-repository list limits either owner's lease.
func bothInstalledBundle(t *testing.T) (root, defaultDir string) {
	t.Helper()
	pair := ghrepo.MustRenames(ghrepo.MustRename("sjawhar/legion", "cybermonklabs/legion"))
	served := legiontest.ServesOneOf([]ghrepo.Repository{ghrepo.MustParse("cybermonklabs/legion")})
	credential := appauth.GitHubCredential(installedOnBoth{}, served, pair, nil, nil, appauth.RoleApps{}, slog.Default())
	bundle, err := credential(context.Background(), "", legionclaim.RoleImplementer, ghrepo.MustParse("sjawhar/legion"))
	if err != nil {
		t.Fatalf("build the bundle: %v", err)
	}
	root = filepath.Join(t.TempDir(), "gh")
	if _, err := ghconfig.WriteBundle(root, bundle, paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	return root, ghconfig.Dir(root, bundle.Default)
}

// A repository a configured pair moved stays writable under the name it moved away from while the
// App is installed on both accounts: for a configured pair the routing key is the repository, not
// the owner. A tree recorded on sjawhar/legion pushes to the origin its clone names,
// https://github.com/sjawhar/legion, which GitHub serves as cybermonklabs/legion, so `legion
// git-credential` and `legion gh` must hand that request the lease of cybermonklabs, whose
// installation holds the repository; the sjawhar installation does not hold it, and its token
// cannot push there. The sjawhar installation's own token reaches its other repositories,
// including sjawhar/ygo and sjawhar/unmapped, whether or not the claim names them.
func TestARenamedRepositoryKeepsItsNewOwnersLeaseWhileTheAppIsInstalledOnBothOwners(t *testing.T) {
	// Not parallel: it sets environment variables of the whole process; it sets the package variable gitCredentialStdin (runGitCredentialHere).
	for _, tc := range []struct{ path, token string }{
		{"/sjawhar/legion.git", "ghs_implement_write_cybermonklabs"},
		{"/cybermonklabs/legion.git", "ghs_implement_write_cybermonklabs"},
		{"/sjawhar/ygo.git", "ghs_implement_write_sjawhar"},
		{"/sjawhar/unmapped.git", "ghs_implement_write_sjawhar"},
	} {
		t.Run("git-credential "+tc.path, func(t *testing.T) {
			root, defaultDir := bothInstalledBundle(t)
			t.Setenv("GH_CONFIG_DIR", defaultDir)
			t.Setenv("LEGION_GH_OWNERS_DIR", root)
			code, stdout, stderr := runGitCredentialHere(t, "protocol=https\nhost=github.com\npath="+tc.path+"\n\n", "get")
			want := "username=x-access-token\npassword=" + tc.token + "\n"
			if code != 0 || stdout != want || stderr != "" {
				t.Fatalf("legion git-credential get for %s = exit %d, stdout %q, stderr %q; want exit 0 and %q", tc.path, code, stdout, stderr, want)
			}
		})
	}

	run := bothInstalledGh(t)
	for _, tc := range []struct{ repo, token string }{
		{"sjawhar/legion", "ghs_implement_write_cybermonklabs"},
		{"sjawhar/ygo", "ghs_implement_write_sjawhar"},
		{"sjawhar/unmapped", "ghs_implement_write_sjawhar"},
	} {
		t.Run("gh api repos/"+tc.repo, func(t *testing.T) {
			code, out := run(t, "api", "repos/"+tc.repo)
			if code != 0 || lastLine(out) != tc.token {
				t.Fatalf("legion gh api repos/%s = exit %d, %q; want gh run with the directory holding %s", tc.repo, code, out, tc.token)
			}
		})
	}
}

// `legion gh` decides by the directory each repository a command names is routed to, and never
// by the owner alone. `gh search prs --repo sjawhar/legion --repo sjawhar/ygo` names one owner and
// two directories: the pair moved sjawhar/legion to cybermonklabs, whose installation alone holds
// it, so run under sjawhar's token the search would read that half as nothing and answer fewer
// results with no error at all. It is refused, exit 2, naming both repositories and the directory
// each routes to, and gh never runs. Naming the moved repository by both of its names is one
// repository and one directory, and runs with cybermonklabs's. A command naming one repository,
// moved or not, and one naming the owner alone run as they did before.
func TestLegionGhRefusesACommandWhoseRepositoriesRouteToTwoDirectories(t *testing.T) {
	t.Parallel()
	run := bothInstalledGh(t)
	for _, tc := range []struct {
		name  string
		args  []string
		token string   // the token of the directory gh ran with; "" where the command is refused
		named []string // what the refusal names
	}{
		{"the moved repository beside a sibling", []string{"search", "prs", "--repo", "sjawhar/legion", "--repo", "sjawhar/ygo"}, "",
			[]string{"more than one owner", "cybermonklabs (a -R value naming sjawhar/legion)", "sjawhar (a -R value naming sjawhar/ygo)", "sends no token"}},
		{"the moved repository by both of its names", []string{"search", "prs", "--repo", "cybermonklabs/legion", "--repo", "sjawhar/legion"}, "ghs_implement_write_cybermonklabs", nil},
		{"the moved repository alone", []string{"search", "prs", "--repo", "sjawhar/legion"}, "ghs_implement_write_cybermonklabs", nil},
		{"a sibling alone", []string{"search", "prs", "--repo", "sjawhar/ygo"}, "ghs_implement_write_sjawhar", nil},
		{"the owner alone", []string{"search", "prs", "--owner", "sjawhar"}, "ghs_implement_write_sjawhar", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out := run(t, tc.args...)
			if tc.token != "" {
				if code != 0 || lastLine(out) != tc.token {
					t.Fatalf("legion gh %s = exit %d, %q; want gh run with the directory holding %s", strings.Join(tc.args, " "), code, out, tc.token)
				}
				return
			}
			// The stand-in gh prints the token it was run with, so a refusal that printed none
			// is one where gh never ran.
			if code != 2 || strings.Contains(out, "ghs_") {
				t.Fatalf("legion gh %s = exit %d, %q; want exit 2 and gh never run", strings.Join(tc.args, " "), code, out)
			}
			for _, want := range tc.named {
				if !strings.Contains(out, want) {
					t.Errorf("legion gh %s refused with %q, want it to name %q", strings.Join(tc.args, " "), out, want)
				}
			}
		})
	}
}

// realGHForHelp is the real gh bothInstalledGh runs, which reads only gh's help and so has no
// control of its own: LEGION_GH_PATH when the test runs in a Legion pane or pod, whose `gh` on
// PATH is the wrapper, else the first gh on PATH that is no script (realGHCandidates) and answers
// as gh does with a home of its own (answersAsGH); a machine with none skips, as the other
// gh-backed tests do. The first gh on PATH need not be that one: a machine's own wrapper or a
// version manager's shim can head PATH with the real gh further down.
// TestRealGhAndGitSendTheTargetOwnersToken has a control of its own, which tells a real gh from a
// wrapper by the token it sends, so it tries the candidates itself.
//
// bothInstalledGh starts every command by an absolute path (this binary as `legion`, the wrapper
// it writes, the gh this answers) with an environment of the command's own: Go resolves a bare name
// against the PATH of the process making the call and never against the one a child's Env holds
// (os/exec LookPath, read when exec.Command is built), so a bare `gh` would reach whatever gh this
// machine has. Nothing here changes this process's PATH, so the test runs beside the package's
// other tests.
func realGHForHelp(t *testing.T) string {
	t.Helper()
	candidates, named := realGHCandidates()
	path := ""
	for _, candidate := range candidates {
		if named || answersAsGH(t, candidate) {
			path = candidate
			break
		}
	}
	if path == "" {
		t.Skipf("no gh on PATH but a script answers `gh --version` as gh does with a home of its own (%q were tried): the test drives the real gh; set LEGION_GH_PATH to it", candidates)
	}
	return path
}

// answersAsGH is whether gh, run with a home of its own and a PATH of the system's directories
// alone, prints gh's own version line. The real gh does; a version manager's shim, which picks a
// version from the caller's own home, answers an error there instead.
func answersAsGH(t *testing.T, gh string) bool {
	t.Helper()
	home := t.TempDir()
	cmd := exec.Command(gh, "--version")
	cmd.Env = []string{"PATH=/usr/bin:/bin", "HOME=" + home, "GH_CONFIG_DIR=" + home, "GH_NO_UPDATE_NOTIFIER=1"}
	out, err := cmd.Output()
	return err == nil && strings.HasPrefix(string(out), "gh version ")
}

// bothInstalledGh runs the real `legion gh` over bothInstalledBundle through a `gh` script it
// writes, started by that script's absolute path (the call below says why), with the child's
// PATH holding that script first, as a pane's does; it answers its exit status and everything
// it printed. The gh `legion gh` runs answers its help as the real gh, which the wrapper reads
// every command with; the leak guard's visibility read as private; and every other call by
// printing the token of the directory GH_CONFIG_DIR names, which is the pick these tests read.
func bothInstalledGh(t *testing.T) func(t *testing.T, args ...string) (int, string) {
	t.Helper()
	gh := realGHForHelp(t)
	root, defaultDir := bothInstalledBundle(t)
	bin := t.TempDir()
	write := func(name, script string) {
		t.Helper()
		if err := execfile.Write(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("legion", "#!/bin/sh\n"+testMainEnv+"=1 exec "+shellprefix.Literal(legionCopy(t))+" \"$@\"\n")
	write("gh", "#!/bin/sh\nexec "+shellprefix.Literal(filepath.Join(bin, "legion"))+" gh \"$@\"\n")
	write("real-gh", "#!/bin/sh\nfor a in \"$@\"; do case \"$a\" in --help|-h|help|--version) exec "+shellprefix.Literal(gh)+" \"$@\";; esac; done\n"+
		"case \"$*\" in *'--jq .visibility'*) echo private; exit 0;; esac\n"+
		"sed -n 's/^    oauth_token: //p' \"$GH_CONFIG_DIR/hosts.yml\"\n")
	home := t.TempDir()
	check := leakguardtest.Write(t, t.TempDir(), ghCheckPasses)
	return func(t *testing.T, args ...string) (int, string) {
		t.Helper()
		// By the absolute path of the `gh` this helper wrote, never the bare name: Go resolves a
		// bare name against the PATH of the process making the call and never against the one the
		// child's Env holds (docs/testing/a-test-that-starts-jj-or-git-inherits-no-pods-environment.md), so a bare name would run whatever gh this machine
		// has first on its PATH. The child's PATH holds bin first, so every gh the wrapper resolves
		// for itself is this helper's.
		cmd := exec.CommandContext(testwait.Context(t), filepath.Join(bin, "gh"), args...)
		cmd.WaitDelay = commandWaitDelay
		cmd.Dir = home
		cmd.Env = []string{
			"PATH=" + bin + ":/usr/bin:/bin", "HOME=" + home,
			"XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "XDG_STATE_HOME=" + filepath.Join(home, ".state"),
			"GH_TOKEN=", "GITHUB_TOKEN=", "GH_HOST=", "GH_NO_UPDATE_NOTIFIER=1", "GH_PROMPT_DISABLED=1",
			"GH_CONFIG_DIR=" + defaultDir, "LEGION_GH_OWNERS_DIR=" + root, "LEGION_GH_PATH=" + filepath.Join(bin, "real-gh"),
			"PUBLIC_LEAK_CHECK=" + check,
		}
		// What a copy takes from this binary (legionCopyEnviron): its deadline and span, which bound
		// what the `legion gh` the wrapper runs waits for (boundByTheDeadline), and GORACE.
		cmd.Env = append(cmd.Env, legionCopyEnviron()...)
		out, err := cmd.CombinedOutput()
		if exit, ok := err.(*exec.ExitError); ok {
			return exit.ExitCode(), string(out)
		}
		if err != nil {
			t.Fatalf("gh %q: %v", args, err)
		}
		return 0, string(out)
	}
}

// lastLine is the last line out prints.
func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return lines[len(lines)-1]
}
