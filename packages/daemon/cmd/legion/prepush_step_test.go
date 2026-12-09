package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
)

// prepushRecordEnv names, to the stand-in push step (prepushStandIn), the directory it records
// its run in. The command execs the step with its own environment, which the test gives it.
const prepushRecordEnv = "PREPUSH_TEST_RECORD"

// prepushStandInStatus is what the stand-in push step exits with, which the hook's exit status is
// once the command has exec'd it.
const prepushStandInStatus = 41

// prepushStandIn is the push step a test links in place of /opt/legion/githooks/prepush-check: it
// writes its argv, $0 first, each word ended by a zero byte, so an empty one is still one; its
// process id; and its standard input, byte for byte. It then says it ran on standard error and
// exits prepushStandInStatus.
var prepushStandIn = `#!/bin/sh
printf '%s\0' "$0" "$@" >"$` + prepushRecordEnv + `/args"
echo "$$" >"$` + prepushRecordEnv + `/pid"
cat >"$` + prepushRecordEnv + `/stdin" || exit 1
echo "the stand-in ran" >&2
exit ` + strconv.Itoa(prepushStandInStatus) + `
`

// prepushLegion is a `legion` built with legionLinkFlags and the push step's two paths moved, as
// only a build moves them (-ldflags -X): the script it execs to script, and the trusted list it
// reads to list. The exec replaces the process, so the command runs as a process of its own. The
// build runs in the checkout's directory of this package, as legionBuild's does (testcheckout).
func prepushLegion(t *testing.T, script, list string) string {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "legion")
	ldflags := legionLinkFlags() + " -X main.prepushCheckPath=" + script + " -X main.prepushRepositoriesFile=" + list
	build := exec.Command("go", "build", "-ldflags", ldflags, "-o", binary, ".")
	build.Dir = testcheckout.Dir(t)
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}
	return binary
}

// After the leak check clears a push that is not local, `legion leak-check pre-push` execs the
// push step, /opt/legion/githooks/prepush-check, for a destination the trusted list holds: the
// step replaces the command's process, gets git's update lines on its standard input byte for
// byte, and the remote's name, the URL and the remote-tracking ref of the destination's default
// branch as its three arguments, and the hook's exit status is the step's. The ref is
// refs/remotes/<remote>/HEAD for a push git names a remote for; for a push to a URL it is that ref
// of the first remote, in `git remote` order (sorted, not the order the remotes were added), whose
// URL names the same listed repository; and with no such remote it is empty. The command passes
// the name, and the step reads the ref itself (`git rev-parse -q --verify`), so no case makes one.
// A ref read that fails below its bound, a `git remote` that exits 1, prints one line that says
// so with git's own words, and the step runs with no ref.
// No step runs and nothing more is printed for a destination the list does not hold, a push the
// leak check refuses and a push the leak check clears as local. A list that cannot be read trusts
// no repository, with one line that says so. A step that cannot start, since its standard input
// cannot be kept for it or its file is missing, lets the push go on, with one line that says so.
// Each case's commit adds a line the fixture rule file refuses, which only the refusing case
// names: the others run under a deployment that names no shared check and no rule file, where the
// leak check clears the push.
func TestTheLeakCheckHandsTheScriptItsLinesAndRef(t *testing.T) {
	t.Parallel()
	if builtPrepushCheckPath != "/opt/legion/githooks/prepush-check" {
		t.Fatalf("the push step's path is %s, want the worker image's /opt/legion/githooks/prepush-check", builtPrepushCheckPath)
	}
	dir := t.TempDir()
	script, list := filepath.Join(dir, "prepush-check"), filepath.Join(dir, "prepush-repositories.txt")
	writeStandIn := func(t *testing.T) {
		t.Helper()
		if err := execfile.Write(script, []byte(prepushStandIn), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeStandIn(t)
	legion := prepushLegion(t, script, list)
	// bin is the command's whole PATH: git, which the leak check reads the push with, and cat,
	// which the stand-in copies its standard input with.
	bin := t.TempDir()
	cat, err := exec.LookPath("cat")
	if err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{"git": fixturegit.CompiledGit(t), "cat": cat} {
		if err := os.Symlink(path, filepath.Join(bin, name)); err != nil {
			t.Fatal(err)
		}
	}
	// failingBin is bin with a git in front that exits 1 on `git remote` alone, the listing of the
	// remotes, and runs the real git for every other call. Its command is git's first argument
	// that is no option of git's own, past each -c and its setting, since the guard puts its pins
	// in front of every command (leakguard's gitArgv); `git remote get-url` passes through.
	failingBin := t.TempDir()
	if err := execfile.Write(filepath.Join(failingBin, "git"), []byte(`#!/bin/sh
n=0 skip=
for a do
	n=$((n + 1))
	if [ -n "$skip" ]; then
		skip=
		continue
	fi
	case $a in
	-c) skip=1 ;;
	-*) ;;
	*)
		if [ "$a" = remote ] && [ "$n" -eq "$#" ]; then
			echo "fatal: the stand-in git refuses git remote" >&2
			exit 1
		fi
		break
		;;
	esac
done
exec `+shellprefix.Literal(fixturegit.CompiledGit(t))+` "$@"
`), 0o700); err != nil {
		t.Fatal(err)
	}

	// repo is one case's repository, dir: the commit aPushOfARefusedLine makes and a tag v1 at it.
	// dest is an empty bare repository, the push's destination, and other a path no case pushes
	// to. lines are git's update lines for the push of main and v1.
	type repo struct {
		dir, dest, other, lines string
		fixture                 fixturegit.Runner
	}
	remotes := func(r repo, pairs ...string) {
		for i := 0; i < len(pairs); i += 2 {
			r.fixture.Run(r.dir, "git", "remote", "add", pairs[i], pairs[i+1])
		}
	}
	// byName is a push by origin, at dest, from a repository that also has a remote at a host,
	// so that the leak check does not clear it as local, with dest the list's one line.
	byName := func(_ *testing.T, r repo) (string, string, []string) {
		remotes(r, "origin", r.dest, "upstream", hostURL)
		return "origin", r.dest, []string{r.dest}
	}
	for _, tc := range []struct {
		name string
		// push adds to r what the case's repository holds, and answers the remote's name and the
		// URL git hands the hook, and the trusted list's lines.
		push func(t *testing.T, r repo) (remote, url string, listed []string)
		// unreadable makes the list's path a directory, a list that cannot be read.
		unreadable bool
		// refuses names the fixture rule file, which refuses the push's commit.
		refuses bool
		// noScript takes the step's file away for the case.
		noScript bool
		// noTemp gives the command a TMPDIR that names no directory.
		noTemp bool
		// failingRemote puts failingBin first on the command's PATH.
		failingRemote bool
		// ran is whether the step runs, and ref the third argument it gets.
		ran bool
		ref string
		// code is the hook's status, and printed a pattern of its whole standard error, where the
		// step does not run; where it runs, printed is a pattern of what comes before the step's
		// own line.
		code    int
		printed string
	}{
		{name: "a push by a remote's name", push: byName, ran: true, ref: "refs/remotes/origin/HEAD"},
		{
			name: "a push to the URL of configured remotes, the first of them in git remote order",
			push: func(_ *testing.T, r repo) (string, string, []string) {
				remotes(r, "origin", r.dest, "mirror", r.dest, "backup", r.other, "upstream", hostURL)
				return r.dest, r.dest, []string{r.other + ".unlisted", r.dest}
			},
			ran: true, ref: "refs/remotes/mirror/HEAD",
		},
		{
			name: "a push to a URL no remote has",
			push: func(_ *testing.T, r repo) (string, string, []string) {
				remotes(r, "backup", r.other, "upstream", hostURL)
				return r.dest, r.dest, []string{r.dest}
			},
			ran: true, ref: "",
		},
		{
			name: "a push whose git remote fails below the bound", push: byName, failingRemote: true,
			ran: true, ref: "",
			printed: regexp.QuoteMeta("prepush: the default branch's remote-tracking ref could not be read: ") +
				`[^\n]*` + regexp.QuoteMeta("fatal: the stand-in git refuses git remote") + `\n`,
		},
		{
			name: "a destination the list does not hold",
			push: func(_ *testing.T, r repo) (string, string, []string) {
				remotes(r, "origin", r.dest, "upstream", hostURL)
				return "origin", r.dest, []string{r.other}
			},
		},
		{
			name: "a push the leak check refuses", push: byName, refuses: true, code: leakguard.StatusRefused,
			printed: regexp.QuoteMeta("LEAK CHECK: refusing the push to origin: the deployment's private-name rules match it\n" +
				"  " + leakguardtest.ReportLine(refusedFile, leakguardtest.RulesHostClass, leakguardtest.RulesHost, 1, refusedLine) + "\n"),
		},
		{
			name: "a push the leak check clears as local",
			push: func(_ *testing.T, r repo) (string, string, []string) {
				remotes(r, "origin", r.dest)
				return "origin", r.dest, []string{r.dest}
			},
		},
		{
			name: "a list that cannot be read", push: byName, unreadable: true,
			printed: regexp.QuoteMeta("prepush: the trusted list could not be read, so no repository is trusted: "+list) + ` .+\n`,
		},
		{
			name: "a TMPDIR that names no directory, where the update lines cannot be kept for the step", push: byName, noTemp: true,
			printed: regexp.QuoteMeta("prepush: the push step could not start (keep git's update lines for it: open /nonexistent/legion-test-no-tmpdir/") +
				`[^ ]+: no such file or directory\), not checked\n`,
		},
		{
			name: "a step that names no file", push: byName, noScript: true,
			printed: regexp.QuoteMeta("prepush: the push step could not start (run " + script + ": no such file or directory), not checked\n"),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			fixture, repoDir, line := aPushOfARefusedLine(t, root)
			fixture.Run(repoDir, "git", "tag", "v1")
			r := repo{dir: repoDir, dest: filepath.Join(root, "dest.git"), other: filepath.Join(root, "other.git"), fixture: fixture,
				lines: line + "refs/tags/v1 " + strings.Fields(line)[1] + " refs/tags/v1 " + noSHA + "\n"}
			fixture.Run(root, fixturegit.InitBare(r.dest, "main")...)
			remote, url, listed := tc.push(t, r)
			if err := os.RemoveAll(list); err != nil {
				t.Fatal(err)
			}
			if tc.unreadable {
				if err := os.Mkdir(list, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(list, []byte(strings.Join(listed, "\n")+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			if tc.noScript {
				if err := os.Remove(script); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { writeStandIn(t) })
			}
			record, tmp := t.TempDir(), t.TempDir()
			if tc.noTemp {
				tmp = "/nonexistent/legion-test-no-tmpdir"
			}
			path := bin
			if tc.failingRemote {
				path = failingBin + string(os.PathListSeparator) + bin
			}
			cmd := exec.Command(legion, "leak-check", "pre-push", remote, url)
			cmd.Dir = r.dir
			cmd.Env = append(fixtureenv.Home(t.TempDir()),
				"PATH="+path, "TMPDIR="+tmp, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_ALLOW_PROTOCOL=file",
				prepushRecordEnv+"="+record)
			if tc.refuses {
				cmd.Env = append(cmd.Env, leakguard.RulesFileVar+"="+leakguardtest.WriteRules(t, t.TempDir()))
			}
			var stdout, stderr bytes.Buffer
			cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(r.lines), &stdout, &stderr
			code := 0
			if err := cmd.Run(); err != nil {
				exit, ok := err.(*exec.ExitError)
				if !ok {
					t.Fatalf("legion leak-check pre-push %s %s: %v", remote, url, err)
				}
				code = exit.ExitCode()
			}
			if stdout.Len() > 0 {
				t.Errorf("printed %q on standard output, want nothing", stdout.String())
			}
			args, pid, stdin := readRecord(t, filepath.Join(record, "args")), readRecord(t, filepath.Join(record, "pid")), readRecord(t, filepath.Join(record, "stdin"))
			if !tc.ran {
				if args != "" || pid != "" || stdin != "" {
					t.Errorf("the push step ran: argv %q, standard input %q", args, stdin)
				}
				if code != tc.code || !regexp.MustCompile(`^(?s:`+tc.printed+`)$`).MatchString(stderr.String()) {
					t.Errorf("legion leak-check pre-push %s %s = exit %d, stderr %q; want exit %d and stderr matching %q", remote, url, code, stderr.String(), tc.code, tc.printed)
				}
				return
			}
			if code != prepushStandInStatus || !regexp.MustCompile(`^(?s:`+tc.printed+regexp.QuoteMeta("the stand-in ran\n")+`)$`).MatchString(stderr.String()) {
				t.Errorf("legion leak-check pre-push %s %s = exit %d, stderr %q; want the step's exit %d and its line after stderr matching %q", remote, url, code, stderr.String(), prepushStandInStatus, tc.printed)
			}
			if want := strings.Join([]string{script, remote, url, tc.ref}, "\x00") + "\x00"; args != want {
				t.Errorf("the push step got argv %q, want %q", args, want)
			}
			if stdin != r.lines {
				t.Errorf("the push step read %q on its standard input, want git's update lines %q", stdin, r.lines)
			}
			if want := strconv.Itoa(cmd.Process.Pid) + "\n"; pid != want {
				t.Errorf("the push step ran as process %q, want the command's own %q: the command execs it", pid, want)
			}
		})
	}
}
