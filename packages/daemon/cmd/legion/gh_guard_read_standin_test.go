package main

import (
	"maps"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
)

// numberedPullRequestRig makes what the numbered pull request rows run in: a checkout whose origin
// is acme/widgets, a checkout with no remote, and run. run starts legion gh in dir with check as
// PUBLIC_LEAK_CHECK and a gh stand-in that records its arguments, and returns them as ghRan.
func numberedPullRequestRig(t *testing.T) (checkout, noRemote string, run func(t *testing.T, dir, check string, extra map[string]string, args ...string) (code int, stdout, stderr, ghRan string)) {
	t.Helper()
	root, defaultDir := gitCredentialBundle(t)
	home := t.TempDir()
	fixture := fixturegit.Isolated(t, home)
	checkout = t.TempDir()
	fixture.Run(checkout, fixturegit.InitWorkTree("", "")...)
	fixture.Run(checkout, "git", "remote", "add", "origin", "https://github.com/acme/widgets.git")
	noRemote = t.TempDir()
	fixture.Run(noRemote, fixturegit.InitWorkTree("", "")...)

	stub := filepath.Join(t.TempDir(), "gh")
	script := "#!/bin/sh\n" +
		"for last; do :; done\n" +
		"if [ \"$last\" = --help ]; then exec " + shellWord(ghHelpStandIn(t)) + " \"$@\"; fi\n" +
		"if [ \"$1\" = api ]; then exit 1; fi\n" +
		"printf '%s\\000' \"$@\" >>\"$GH_STANDIN_RECORD\"\n"
	if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	run = func(t *testing.T, dir, check string, extra map[string]string, args ...string) (int, string, string, string) {
		t.Helper()
		record := filepath.Join(t.TempDir(), "gh-ran")
		env := map[string]string{
			"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
			"HOME": home, "XDG_CACHE_HOME": t.TempDir(), "XDG_STATE_HOME": t.TempDir(),
			"PATH":              ghWrapperDir(t) + ":" + filepath.Dir(fixturegit.CompiledGit(t)) + ":/usr/bin:/bin",
			"PUBLIC_LEAK_CHECK": check, "GH_STANDIN_RECORD": record,
		}
		maps.Copy(env, extra)
		code, stdout, stderr := legionGhIn(t, dir, env, "", args...)
		return code, stdout, stderr, readRecord(t, record)
	}
	return checkout, noRemote, run
}

const numberedPullRequestUnknownDestination = "LEAK CHECK: refusing the gh call: the destination is not known"

var numberedPullRequestStandIn = leakguardtest.Recording(`printf 'dir %s\n' "$(pwd -P)" >>"${LEAK_CHECK_RECORD:-/dev/null}"
destination=
prev=
for a; do
	case $prev in -R | --repo) destination="$a from --repo" ;; esac
	case $a in --repo=*) destination="${a#--repo=} from --repo" ;; esac
	prev=$a
done
if [ -z "$destination" ]; then
	origin=$(git config --get remote.origin.url)
	case $origin in https://github.com/*)
		destination=${origin#https://github.com/}
		destination="${destination%.git} from origin"
		;;
	esac
fi
printf 'destination %s\n' "${destination:-none}" >>"${LEAK_CHECK_RECORD:-/dev/null}"
if [ -z "$destination" ]; then
` + leakguardtest.Refusing(numberedPullRequestUnknownDestination) + `fi
` + leakguardtest.Passes)

// TestNumberedPullRequestsWithAStandInLeakChecker runs the rows of
// TestNumberedPullRequestsWithTheInstalledLeakChecker with a stand-in for the shared checker.
// The stand-in finds the destination as the real checker does: in --repo, else in the origin
// remote of the directory it runs in. When it finds neither, it refuses the call.
// So each row shows that legion runs the checker in the directory legion gh runs in.
// The refused rows show that legion exits 2 and runs no gh.
func TestNumberedPullRequestsWithAStandInLeakChecker(t *testing.T) {
	t.Parallel()
	checkout, noRemote, run := numberedPullRequestRig(t)
	check := leakguardtest.Write(t, t.TempDir(), numberedPullRequestStandIn)
	const comment = "Closed unmerged. Evidence: https://example.invalid/check/17"
	const fromOrigin, fromRepo = "acme/widgets from origin", "acme/widgets from --repo"
	resolved := func(t *testing.T, path string) string {
		t.Helper()
		dir, err := filepath.EvalSymlinks(path)
		if err != nil {
			t.Fatalf("resolve the directory %s: %v", path, err)
		}
		return dir
	}
	for _, tc := range []struct {
		name        string
		args        []string
		noRemote    bool
		destination string
		refusal     string
	}{
		{name: "close", args: []string{"close", "17", "--delete-branch", "--comment", comment}, destination: fromOrigin},
		{name: "explicit close", args: []string{"close", "17", "--repo", "acme/widgets", "--delete-branch", "--comment", comment}, noRemote: true, destination: fromRepo},
		{name: "view", args: []string{"view", "17"}, destination: fromOrigin},
		{name: "comment", args: []string{"comment", "17", "--body", comment}, destination: fromOrigin},
		{name: "merge", args: []string{"merge", "17", "--squash", "--body", comment}, destination: fromOrigin},
		{name: "unserved owner", args: []string{"close", "17", "--repo", "unserved-owner/widgets"}, refusal: `not installed on "unserved-owner"`},
		{name: "unknown destination", args: []string{"close", "17"}, noRemote: true, destination: "none", refusal: numberedPullRequestUnknownDestination},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := append([]string{"pr"}, tc.args...)
			dir := checkout
			if tc.noRemote {
				dir = noRemote
			}
			checked := filepath.Join(t.TempDir(), "checked")
			code, stdout, stderr, ghRan := run(t, dir, check, map[string]string{"LEAK_CHECK_RECORD": checked}, args...)
			if tc.refusal != "" {
				if code != 2 || stdout != "" || !strings.Contains(stderr, tc.refusal) || ghRan != "" {
					t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q, gh ran with %q; want exit 2, %q on stderr and no gh run", args, code, stdout, stderr, ghRan, tc.refusal)
				}
			} else if want := strings.Join(args, "\x00") + "\x00"; code != 0 || ghRan != want {
				t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q, gh ran with %q; want exit 0 and gh run with %q", args, code, stdout, stderr, ghRan, want)
			}
			ran := readRecord(t, checked)
			if tc.destination == "" {
				if ran != "" {
					t.Errorf("the stand-in checker ran for legion gh %q and recorded\n%s\nwant no run: legion refuses the owner before it runs the checker", args, ran)
				}
				return
			}
			call := strings.TrimSuffix(ghGuardRun(args), "\n")
			lines := strings.Split(strings.TrimSuffix(ran, "\n"), "\n")
			if len(lines) != 3 || lines[0] != call || !strings.HasPrefix(lines[1], "dir ") || lines[2] != "destination "+tc.destination {
				t.Fatalf("the stand-in checker recorded\n%s\nwant one run, %q, that finds the destination %s", ran, call, tc.destination)
			}
			if got, want := resolved(t, strings.TrimPrefix(lines[1], "dir ")), resolved(t, dir); got != want {
				t.Errorf("the stand-in checker ran in %s, want %s, the directory legion gh ran in", got, want)
			}
		})
	}
}
