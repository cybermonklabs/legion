package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghroute/ghroutetest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const noSHA = "0000000000000000000000000000000000000000"

func noSharedCheck(t *testing.T, checker string) {
	t.Helper()
	fixtureenv.Unset(t, "PUBLIC_LEAK_CHECK")
	if checker == "" {
		fixtureenv.Unset(t, leakguard.CheckerVar)
	} else {
		t.Setenv(leakguard.CheckerVar, checker)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
}

var theChecker = strings.Repeat("5e", 32)

func aPushFixture(t *testing.T, message string) (dir, url, line string) {
	t.Helper()
	dir = t.TempDir()
	fixture := fixturegit.Isolated(t, t.TempDir())
	fixture.Run(dir, fixturegit.InitWorkTree("", "main")...)
	fixture.Run(dir, "git", "commit", "--allow-empty", "--quiet", "-m", message)
	sha := fixture.Run(dir, "git", "rev-parse", "HEAD")
	url = filepath.Join(t.TempDir(), "remote.git")
	fixture.Run(dir, fixturegit.InitBare(url, "main")...)
	return dir, url, "refs/heads/main " + sha + " refs/heads/main " + noSHA + "\n"
}

const hostURL = "https://example.invalid/o/n.git"

func aGuardedPushFixture(t *testing.T, message string) (dir, url, line string) {
	t.Helper()
	dir, url, line = aPushFixture(t, message)
	fixturegit.Isolated(t, t.TempDir()).Run(dir, "git", "remote", "add", "upstream", hostURL)
	return dir, url, line
}

func leakCheck(t *testing.T, stdin string, args ...string) (int, string) {
	t.Helper()
	limit := testwait.Remaining(t)
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	t.Cleanup(cancel)
	previous := leakCheckStdin
	t.Cleanup(func() { leakCheckStdin = previous })
	leakCheckStdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	code := run(ctx, append([]string{"legion", "leak-check"}, args...), &stdout, &stderr)
	if ctx.Err() != nil {
		t.Fatalf("legion leak-check %q still ran when its limit of %s passed (exit %d): %s", args, limit.Round(time.Millisecond), code, stderr.String())
	}
	if stdout.Len() > 0 {
		t.Errorf("printed %q on standard output, want nothing", stdout.String())
	}
	return code, stderr.String()
}

func says(t *testing.T, printed string, wants []string) {
	t.Helper()
	if len(wants) == 0 {
		if printed != "" {
			t.Errorf("printed %q, want nothing", printed)
		}
		return
	}
	for _, want := range wants {
		if !strings.Contains(printed, want) {
			t.Errorf("printed %q, want it to hold %q", printed, want)
		}
	}
}

type leakCheckMiss struct {
	Time        string `json:"time"`
	Mode        string `json:"mode"`
	Destination string `json:"destination"`
	Why         string `json:"why"`
}

func missesUnder(t *testing.T, state string) []leakCheckMiss {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(state, "public-leak-check", "misses.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var misses []leakCheckMiss
	for line := range strings.Lines(string(data)) {
		var miss leakCheckMiss
		decoder := json.NewDecoder(strings.NewReader(line))
		decoder.DisallowUnknownFields()
		if err := decoder.Decode(&miss); err != nil {
			t.Fatalf("the misses file holds %q, which is no record of exactly time, mode, destination and why: %v", line, err)
		}
		if _, err := time.Parse(time.RFC3339, miss.Time); err != nil || !strings.HasSuffix(miss.Time, "Z") {
			t.Errorf("the record's time %q is no RFC 3339 UTC time", miss.Time)
		}
		miss.Time = ""
		misses = append(misses, miss)
	}
	return misses
}

func missedOnce(t *testing.T, state string, want leakCheckMiss) {
	t.Helper()
	if got := missesUnder(t, state); len(got) != 1 || got[0] != want {
		t.Errorf("the misses file records %+v, want exactly %+v", got, want)
	}
}

const sharedCheckSaysItDidNotFinish = "cat >/dev/null 2>&1\n" +
	"echo 'LEAK CHECK DID NOT FINISH: the held fuzz-target list could not be read. This push to origin went out unchecked.' >&2\n" +
	"exit 0\n"

func TestLeakCheckPrePushRunsTheGuardOverGitsUpdateLines(t *testing.T) {
	for _, tc := range []struct {
		name             string
		message          string
		standIn, checker string
		code             int
		says             []string
		missed           []leakCheckMiss
	}{
		{
			name:    "the shared check refuses the push",
			message: "a commit of nothing in particular",
			standIn: leakguardtest.Refuses,
			code:    3,
			says:    []string{"LEAK CHECK: refusing the push to origin: the shared public leak check refused it", "one of ours"},
		},
		{
			name:    "the deployment's rules refuse the push",
			message: "a commit that names " + leakguardtest.RulesHost,
			standIn: leakguardtest.Passes,
			code:    3,
			says:    []string{"LEAK CHECK: refusing the push to origin: the deployment's private-name rules match it", leakguardtest.RulesHostClass},
		},
		{
			name:    "a clean push",
			message: "a commit of nothing in particular",
			standIn: leakguardtest.Passes,
			code:    0,
		},
		{
			name:    "no shared check resolves under a deployment that names one",
			message: "a commit of nothing in particular",
			checker: theChecker,
			code:    0,
			says:    []string{"LEAK CHECK DID NOT FINISH: the shared public leak check could not be found. This push to origin went out unchecked.\n"},
			missed:  []leakCheckMiss{{Mode: "pre-push", Why: "the shared public leak check could not be found"}},
		},
		{
			name:    "the shared check cannot finish",
			message: "a commit of nothing in particular",
			standIn: leakguardtest.CannotFinish,
			code:    0,
			says:    []string{"LEAK CHECK DID NOT FINISH: the shared public leak check could not finish (exit 2). This push to origin went out unchecked.\n"},
			missed:  []leakCheckMiss{{Mode: "pre-push", Why: "the shared public leak check could not finish (exit 2)"}},
		},
		{
			name:    "the shared check says it did not finish and records the miss itself",
			message: "a commit of nothing in particular",
			standIn: sharedCheckSaysItDidNotFinish,
			code:    0,
			says:    []string{"LEAK CHECK DID NOT FINISH: the held fuzz-target list could not be read. This push to origin went out unchecked.\n"},
		},
		{
			name:    "no shared check under a deployment that names none",
			message: "a commit of nothing in particular",
			code:    0,
		},
		{
			name:    "the deployment's rules refuse the push under a deployment that names no check",
			message: "a commit that names " + leakguardtest.RulesHost,
			code:    3,
			says:    []string{"LEAK CHECK: refusing the push to origin: the deployment's private-name rules match it", leakguardtest.RulesHostClass},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, url, line := aGuardedPushFixture(t, tc.message)
			t.Chdir(dir)
			if tc.standIn == "" {
				noSharedCheck(t, tc.checker)
			} else {
				t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), tc.standIn))
			}
			state := t.TempDir()
			t.Setenv("XDG_STATE_HOME", state)
			t.Setenv(leakguard.RulesFileVar, leakguardtest.WriteRules(t, t.TempDir()))
			code, printed := leakCheck(t, line, "pre-push", "origin", url)
			if code != tc.code {
				t.Errorf("exited %d, want %d: %s", code, tc.code, printed)
			}
			says(t, printed, tc.says)
			if got := missesUnder(t, state); !slices.Equal(got, tc.missed) {
				t.Errorf("the misses file records %+v, want %+v", got, tc.missed)
			}
		})
	}
}

func TestLeakCheckPrePushThatRunsOutOfItsBoundGoesOutUnchecked(t *testing.T) {
	dir, url, line := aGuardedPushFixture(t, "a commit of nothing in particular")
	t.Chdir(dir)
	t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), "cat >/dev/null 2>&1\nsleep 20\nexit 0\n"))
	t.Setenv("LEGION_LEAK_CHECK_DEADLINE", "1")
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	started := time.Now()
	code, printed := leakCheck(t, line, "pre-push", "origin", url)
	took := time.Since(started)
	const want = "LEAK CHECK DID NOT FINISH: the leak check ran out of its bound of 1 s (LEGION_LEAK_CHECK_DEADLINE). This push to origin went out unchecked.\n"
	if code != 0 || printed != want {
		t.Errorf("legion leak-check pre-push under a check that outlives its bound = exit %d, stderr %q; want exit 0 and %q", code, printed, want)
	}
	if took > 15*time.Second {
		t.Errorf("the push waited %s for a check whose bound is 1 s", took.Round(time.Second))
	}
	missedOnce(t, state, leakCheckMiss{Mode: "pre-push", Why: "the leak check ran out of its bound of 1 s (LEGION_LEAK_CHECK_DEADLINE)"})
}

func legionLeakCheckPrePush(t *testing.T, dir string, env map[string]string, line, url string) (int, string) {
	t.Helper()
	cmd := legionCommand(t, dir, env, "leak-check", "pre-push", "origin", url)
	var stdout, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(line), &stdout, &stderr
	code := 0
	if err := cmd.Run(); err != nil {
		exit, ok := err.(*exec.ExitError)
		if !ok {
			t.Fatalf("legion leak-check pre-push origin %s: %v", url, err)
		}
		code = exit.ExitCode()
	}
	if stdout.Len() > 0 {
		t.Errorf("printed %q on standard output, want nothing", stdout.String())
	}
	return code, stderr.String()
}

func TestLeakCheckPrePushUnderTheRealGhsVariableReadsTheVisibility(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	if err := execfile.Write(stub, []byte(ghStandInPrefix(help)+"exit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(t.TempDir(), "gh")
	dir, _, line := aPushFixture(t, "a commit of nothing in particular")
	answer := derivedForkRead(t, "not-a-fork.http", `"full_name": "Outside-Org/sample-library"`, `"full_name": "acme/widgets"`)
	curl := newFakeGitHub(t, "ghs_acme_write", printsAnswer(answer, 0))
	bin := gitWithNoAdvertisedTips(t)
	code, printed := legionLeakCheckPrePush(t, dir, map[string]string{
		"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
		"PATH":              strings.Join([]string{bin, ghWrapperDir(t), os.Getenv("PATH")}, string(os.PathListSeparator)),
		"PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes),
		"GH_STANDIN_RECORD": record, leakguard.RunByRealGhVar: stub,
		leakguard.RulesFileVar: leakguardtest.WriteRules(t, t.TempDir()),
		testCurlEnv:            curl.program,
	}, line, "https://github.com/acme/widgets.git")
	if code != leakguard.StatusClean || printed != "" {
		t.Errorf("legion leak-check pre-push under %s = exit %d, stderr %q; want exit 0 and nothing printed", leakguard.RunByRealGhVar, code, printed)
	}
	if want := "visibility " + strings.Join(leakguard.VisibilityReadWithHeadersArgs("acme/widgets"), " ") + "\n"; readRecord(t, record) != want {
		t.Errorf("gh recorded %q, want the guard's REST read, %q", readRecord(t, record), want)
	}
	if got := len(curl.runs(t)); got != 1 {
		t.Errorf("curl ran %d times, want one fork lookup", got)
	}
}

func gitWithNoAdvertisedTips(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	if err := execfile.Write(filepath.Join(bin, "git"), []byte(`#!/bin/sh
case " $* " in
*" ls-remote "*) exit 0 ;;
esac
exec `+shellprefix.Literal(fixturegit.CompiledGit(t))+` "$@"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func TestLeakCheckPrePushPrintsOneLineForAParentItCouldNotRead(t *testing.T) {
	dir, _, line := aPushFixture(t, "a commit of nothing in particular")
	bin := gitWithNoAdvertisedTips(t)
	visibilityArgs := strings.Join(leakguard.VisibilityReadWithHeadersArgs("acme/widgets"), " ")
	if err := execfile.Write(filepath.Join(bin, "gh"), []byte("#!/bin/sh\n[ \"$*\" = "+shellWord(visibilityArgs)+" ] || exit 1\nprintf 'public\\n'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	const token = "ghs_acme_write"
	curl := newFakeGitHub(t, token, curlNotFound(t))
	useForkRead(t, curl.program, forkReadBound)

	t.Chdir(dir)
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GH_TOKEN", token)
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes))
	t.Setenv(leakguard.RulesFileVar, leakguardtest.WriteRules(t, t.TempDir()))

	code, printed := leakCheck(t, line, "pre-push", "origin", "https://github.com/acme/widgets.git")
	const want = "legion leak-check: the push to origin: the fork parent of acme/widgets was not read, " +
		"so only the destination's tips count as held: the fork lookup: " +
		"GitHub answered the read of acme/widgets with the status 404 (Not Found)\n"
	if code != leakguard.StatusClean || printed != want {
		t.Errorf("legion leak-check pre-push = exit %d, stderr %q; want exit 0, stderr %q", code, printed, want)
	}
}

func TestLeakCheckPrePushWithAnotherGhFirstOnPathReadsTheVisibilityWithThatGh(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	const token = "ghs_acme_write"
	bin := gitWithNoAdvertisedTips(t)
	if err := execfile.Write(filepath.Join(bin, "gh"), []byte(ghStandInPrefix(help)+
		"if [ \"$*\" = 'auth git-credential get' ]; then\n  cat >/dev/null\n  printf 'username=x-access-token\\npassword="+token+"\\n'\n  exit 0\nfi\n"+
		"exit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(t.TempDir(), "gh")
	real := filepath.Join(t.TempDir(), "gh")
	if err := execfile.Write(real, []byte("#!/bin/sh\necho \"LEGION_GH_PATH ran $*\" >>\"$GH_STANDIN_RECORD\"\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	dir, _, line := aPushFixture(t, "a commit of nothing in particular")
	answer := derivedForkRead(t, "not-a-fork.http", `"full_name": "Outside-Org/sample-library"`, `"full_name": "acme/widgets"`)
	curl := newFakeGitHub(t, token, printsAnswer(answer, 0))
	code, printed := legionLeakCheckPrePush(t, dir, map[string]string{
		"PATH": bin + ":" + os.Getenv("PATH"), "LEGION_GH_PATH": real, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
		"PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes),
		"GH_STANDIN_RECORD": record, leakguard.RulesFileVar: leakguardtest.WriteRules(t, t.TempDir()),
		testCurlEnv: curl.program,
	}, line, "https://github.com/acme/widgets.git")
	if code != leakguard.StatusClean || printed != "" {
		t.Errorf("legion leak-check pre-push with another gh first on PATH = exit %d, stderr %q; want exit 0 and nothing printed", code, printed)
	}
	if want := "visibility " + strings.Join(leakguard.VisibilityReadWithHeadersArgs("acme/widgets"), " ") + "\n"; readRecord(t, record) != want {
		t.Errorf("the gh stand-ins recorded %q, want the guard's REST read by the gh first on PATH alone, %q", readRecord(t, record), want)
	}
	if got := len(curl.runs(t)); got != 1 {
		t.Errorf("curl ran %d times, want one fork lookup", got)
	}
}

func TestASignalToLeakChecksGroupStopsTheSharedCheck(t *testing.T) {
	t.Parallel()
	if _, err := os.ReadFile("/proc/self/cmdline"); err != nil {
		t.Fatalf("/proc does not answer (%v): this row reads from it whether the stand-in is still running", err)
	}
	dir, url, line := aGuardedPushFixture(t, "a commit of nothing in particular")
	for _, shape := range []struct {
		name    string
		stdin   string
		args    []string
		seconds map[syscall.Signal]string
	}{
		{
			name: "leak-check pre-push", stdin: line, args: []string{"leak-check", "pre-push", "origin", url},
			seconds: map[syscall.Signal]string{syscall.SIGINT: "86393", syscall.SIGHUP: "86394"},
		},
		{
			name: "leak-check text", stdin: "a title\na body of nothing in particular\n", args: []string{"leak-check", "text", "the pull request body"},
			seconds: map[syscall.Signal]string{syscall.SIGINT: "86391", syscall.SIGHUP: "86392"},
		},
	} {
		for _, tc := range []struct {
			name   string
			signal syscall.Signal
		}{
			{"SIGINT", syscall.SIGINT},
			{"SIGHUP", syscall.SIGHUP},
		} {
			t.Run(shape.name+" "+tc.name, func(t *testing.T) {
				seconds := shape.seconds[tc.signal]
				pidFile := filepath.Join(t.TempDir(), "stand-in")
				command := legionCommand(t, dir, map[string]string{
					"PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), ghroutetest.HoldsStandIn(pidFile, seconds)),
				}, shape.args...)
				command.Stdin = strings.NewReader(shape.stdin)
				signalWhileHeld(t, command, "legion "+shape.name, pidFile, seconds, "the shared check", tc.signal)
			})
		}
	}
}

func TestLeakCheckTextRunsTheGuardOverWhatItIsPiped(t *testing.T) {
	const kind = "the pull request body"
	for _, tc := range []struct {
		name, text       string
		standIn, checker string
		code             int
		says             []string
		missed           []leakCheckMiss
	}{
		{
			name:    "the shared check refuses the text",
			text:    "a title\na body of nothing in particular\n",
			standIn: leakguardtest.Refuses,
			code:    3,
			says:    []string{"LEAK CHECK: refusing " + kind + ": the shared public leak check refused it", "one of ours"},
		},
		{
			name:    "the deployment's rules refuse the text",
			text:    "a title\na body that names " + leakguardtest.RulesHost + "\n",
			standIn: leakguardtest.Passes,
			code:    3,
			says:    []string{"LEAK CHECK: refusing " + kind + ": the deployment's private-name rules match it", leakguardtest.RulesHostClass},
		},
		{
			name:    "a clean text",
			text:    "a title\na body of nothing in particular\n",
			standIn: leakguardtest.Passes,
			code:    0,
		},
		{
			name:    "no shared check resolves under a deployment that names one",
			text:    "a title\na body of nothing in particular\n",
			checker: theChecker,
			code:    0,
			says:    []string{"LEAK CHECK DID NOT FINISH: the shared public leak check could not be found. This text went out unchecked.\n"},
			missed:  []leakCheckMiss{{Mode: "text", Why: "the shared public leak check could not be found"}},
		},
		{
			name:    "the shared check cannot finish",
			text:    "a title\na body of nothing in particular\n",
			standIn: leakguardtest.CannotFinish,
			code:    0,
			says:    []string{"LEAK CHECK DID NOT FINISH: the shared public leak check could not finish (exit 2). This text went out unchecked.\n"},
			missed:  []leakCheckMiss{{Mode: "text", Why: "the shared public leak check could not finish (exit 2)"}},
		},
		{
			name: "no shared check under a deployment that names none",
			text: "a title\na body of nothing in particular\n",
			code: 0,
		},
		{
			name: "the deployment's rules refuse the text under a deployment that names no check",
			text: "a title\na body that names " + leakguardtest.RulesHost + "\n",
			code: 3,
			says: []string{"LEAK CHECK: refusing " + kind + ": the deployment's private-name rules match it", leakguardtest.RulesHostClass},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.standIn == "" {
				noSharedCheck(t, tc.checker)
			} else {
				t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), tc.standIn))
			}
			state := t.TempDir()
			t.Setenv("XDG_STATE_HOME", state)
			t.Setenv(leakguard.RulesFileVar, leakguardtest.WriteRules(t, t.TempDir()))
			code, printed := leakCheck(t, tc.text, "text", kind)
			if code != tc.code {
				t.Errorf("exited %d, want %d: %s", code, tc.code, printed)
			}
			says(t, printed, tc.says)
			if got := missesUnder(t, state); !slices.Equal(got, tc.missed) {
				t.Errorf("the misses file records %+v, want %+v", got, tc.missed)
			}
		})
	}
}

func TestLeakCheckTextThatRunsOutOfItsBoundGoesOutUnchecked(t *testing.T) {
	t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), "cat >/dev/null 2>&1\nsleep 20\nexit 0\n"))
	t.Setenv("LEGION_LEAK_CHECK_DEADLINE", "1")
	state := t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	started := time.Now()
	code, printed := leakCheck(t, "a title\na body of nothing in particular\n", "text", "the pull request body")
	took := time.Since(started)
	const want = "LEAK CHECK DID NOT FINISH: the leak check ran out of its bound of 1 s (LEGION_LEAK_CHECK_DEADLINE). This text went out unchecked.\n"
	if code != 0 || printed != want {
		t.Errorf("legion leak-check text under a check that outlives its bound = exit %d, stderr %q; want exit 0 and %q", code, printed, want)
	}
	if took > 15*time.Second {
		t.Errorf("the text waited %s for a check whose bound is 1 s", took.Round(time.Second))
	}
	missedOnce(t, state, leakCheckMiss{Mode: "text", Why: "the leak check ran out of its bound of 1 s (LEGION_LEAK_CHECK_DEADLINE)"})
}

func TestLeakCheckPrePushRefusalShowsMatch(t *testing.T) {
	const line = "moved the run to " + leakguardtest.RulesHost + " this morning"
	dir, url, update := aGuardedPushFixture(t, "a subject of no interest\n\n"+line)
	t.Chdir(dir)
	t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes))
	t.Setenv(leakguard.RulesFileVar, leakguardtest.WriteRules(t, t.TempDir()))
	code, printed := leakCheck(t, update, "pre-push", "origin", url)
	commit := strings.Fields(update)[1][:7]
	want := "LEAK CHECK: refusing the push to origin: the deployment's private-name rules match it\n" +
		"  " + leakguardtest.ReportLine("commit "+commit+" message", leakguardtest.RulesHostClass, leakguardtest.RulesHost+" ", 3, line) + "\n"
	if code != 3 || printed != want {
		t.Errorf("legion leak-check pre-push = exit %d, stderr %q; want exit 3 and %q", code, printed, want)
	}
}

func TestLeakCheckTextRefusalShowsMatch(t *testing.T) {
	const (
		kind = "the pull request body"
		line = "the runner answers at " + leakguardtest.RulesHost + " today"
	)
	t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes))
	t.Setenv(leakguard.RulesFileVar, leakguardtest.WriteRules(t, t.TempDir()))
	code, printed := leakCheck(t, "a title of no interest\na first line of no interest\n"+line+"\n", "text", kind)
	want := "LEAK CHECK: refusing " + kind + ": the deployment's private-name rules match it\n" +
		"  " + leakguardtest.ReportLine("the body", leakguardtest.RulesHostClass, leakguardtest.RulesHost+" ", 2, line) + "\n"
	if code != 3 || printed != want {
		t.Errorf("legion leak-check text = exit %d, stderr %q; want exit 3 and %q", code, printed, want)
	}
}

func TestLeakCheckCredentialsRunsGitleaksDefaultRulesAlone(t *testing.T) {
	sum := sha256.Sum256([]byte("a token the credentials form's test plants"))
	token := "ghp_" + hex.EncodeToString(sum[:18])
	const kind = "rebuilt case"
	t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), leakguardtest.Refuses))
	t.Setenv(leakguard.RulesFileVar, leakguardtest.WriteRules(t, t.TempDir()))
	code, printed := leakCheck(t, "a first line of no interest\nthe token is "+token+" for now\n", "credentials", kind)
	if want := "LEAK CHECK: refusing " + kind + ": the credential rules match it\n  line 2: github-pat\n  rules: github-pat\n"; code != 3 || printed != want {
		t.Errorf("legion leak-check credentials over a token = exit %d, stderr %q; want exit 3 and %q", code, printed, want)
	}
	password := "True" + base64.RawURLEncoding.EncodeToString(sum[18:30])
	code, printed = leakCheck(t, "PGPASS"+"WORD="+password+" psql -h db.example\n", "credentials", kind)
	if want := "LEAK CHECK: refusing " + kind + ": the credential rules match it\n  line 1: generic-api-key\n  rules: generic-api-key\n"; code != 3 || printed != want {
		t.Errorf("legion leak-check credentials over a password that starts with true = exit %d, stderr %q; want exit 3 and %q", code, printed, want)
	}
	for _, text := range []string{
		"a reader could make Anthropic refuse every INFRA session\n",
		"the runner answers at " + leakguardtest.RulesHost + " today\n",
		"enabled=true\n",
	} {
		if code, printed := leakCheck(t, text, "credentials", kind); code != 0 || printed != "" {
			t.Errorf("legion leak-check credentials over %q = exit %d, stderr %q; want exit 0 and nothing printed", text, code, printed)
		}
	}
}

func TestLeakCheckWithNoRuleFileRunsNoRuleSilently(t *testing.T) {
	t.Run("pre-push", func(t *testing.T) {
		dir, url, update := aGuardedPushFixture(t, "moved the run to "+leakguardtest.RulesHost+" this morning")
		t.Chdir(dir)
		t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes))
		fixtureenv.Unset(t, leakguard.RulesFileVar)
		if code, printed := leakCheck(t, update, "pre-push", "origin", url); code != 0 || printed != "" {
			t.Errorf("legion leak-check pre-push with no rule file = exit %d, stderr %q; want exit 0 and nothing printed", code, printed)
		}
	})
	t.Run("text", func(t *testing.T) {
		t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes))
		fixtureenv.Unset(t, leakguard.RulesFileVar)
		if code, printed := leakCheck(t, "a title\nthe runner answers at "+leakguardtest.RulesHost+" today\n", "text", "the pull request body"); code != 0 || printed != "" {
			t.Errorf("legion leak-check text with no rule file = exit %d, stderr %q; want exit 0 and nothing printed", code, printed)
		}
	})
}

//nolint:paralleltest // it sets the package variable leakCheckStdin (leakCheck).
func TestLeakCheckRefusesACallItCannotRead(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		code int
		says string
	}{
		{name: "no shape at all", code: 2, says: "Usage:\n  legion leak-check [flags]\n"},
		{name: "a shape it does not know", args: []string{"pre-receive"}, code: 2, says: `legion leak-check: unknown command "pre-receive" for "legion leak-check"`},
		{name: "a pre-push with no url", args: []string{"pre-push", "origin"}, code: 2, says: leakCheckPrePushUsage},
		{name: "a pre-push with a third argument", args: []string{"pre-push", "origin", "url", "extra"}, code: 2, says: leakCheckPrePushUsage},
		{name: "a text with no kind", args: []string{"text"}, code: 2, says: leakCheckTextUsage},
		{name: "a credentials scan with no kind", args: []string{"credentials"}, code: 2, says: leakCheckCredentialsUsage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, printed := leakCheck(t, "", tc.args...)
			if code != tc.code {
				t.Errorf("exited %d, want %d: %s", code, tc.code, printed)
			}
			says(t, printed, []string{tc.says})
		})
	}
	var out, errb bytes.Buffer
	if code := run(context.Background(), []string{"legion", "leak-check", "--help"}, &out, &errb); code != 0 || !strings.Contains(out.String(), "Usage:\n  legion leak-check [flags]\n") {
		t.Errorf("legion leak-check --help = %d, stdout %q, stderr %q; want exit 0 and its usage", code, out.String(), errb.String())
	}
}

//nolint:paralleltest // it sets environment variables of the whole process; it changes the whole process's working directory; it sets the package variables forkReadBound (pushVisibilityReadEnv), leakCheckStdin (leakCheck) and leakguardCurl (pushVisibilityReadEnv).
func TestLeakCheckPrePushPrintsNoCredentialItsRemoteCarries(t *testing.T) {
	const token = "FAKEtok3nZQ9x"
	remote := "https://" + token + "@github.com/" + noSuchRepo + ".git"
	shown := redact.URLCredentials(leakguard.PushName(remote))
	unchecked := "This push to " + redact.URLCredentials(remote)
	root, defaultDir := gitCredentialBundle(t)
	refusedPush := func(t *testing.T, check, message string) (int, string) {
		dir, url, line := aGuardedPushFixture(t, message)
		t.Chdir(dir)
		t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), check))
		t.Setenv(leakguard.RulesFileVar, leakguardtest.WriteRules(t, t.TempDir()))
		return leakCheck(t, line, "pre-push", remote, url)
	}
	var ghNotFound visibilityReadCase
	for _, read := range visibilityReadCases() {
		if read.name == "gh's 404" {
			ghNotFound = read
		}
	}
	if ghNotFound.gh == nil {
		t.Fatal(`visibilityReadCases holds no "gh's 404" row`)
	}
	for _, tc := range []struct {
		name   string
		code   int
		says   string
		missed []leakCheckMiss
		run    func(t *testing.T) (int, string)
	}{
		{
			name: "a call it cannot read", code: leakguard.StatusSetupFailure, says: leakCheckPrePushUsage,
			run: func(t *testing.T) (int, string) { return leakCheck(t, "", "pre-push", remote) },
		},
		{
			name: "update lines it cannot read", code: leakguard.StatusClean,
			says:   uncheckedLine("git's update lines could not be read", unchecked),
			missed: []leakCheckMiss{{Mode: "pre-push", Destination: noSuchRepo, Why: "git's update lines could not be read"}},
			run:    func(t *testing.T) (int, string) { return leakCheck(t, "a b c\n", "pre-push", remote, remote) },
		},
		{
			name: "the shared check refuses", code: leakguard.StatusRefused,
			says: "LEAK CHECK: refusing " + shown + ": the shared public leak check refused it",
			run: func(t *testing.T) (int, string) {
				return refusedPush(t, leakguardtest.Refuses, "a commit of nothing in particular")
			},
		},
		{
			name: "the deployment's rules refuse", code: leakguard.StatusRefused,
			says: "LEAK CHECK: refusing " + shown + ": the deployment's private-name rules match it",
			run: func(t *testing.T) (int, string) {
				return refusedPush(t, leakguardtest.Passes, "a commit that names "+leakguardtest.RulesHost)
			},
		},
		{
			name: "GitHub answers 404", code: leakguard.StatusClean, says: uncheckedLine(notFoundWhy, unchecked),
			missed: []leakCheckMiss{{Mode: "pre-push", Destination: noSuchRepo, Why: notFoundWhy}},
			run: func(t *testing.T) (int, string) {
				pushVisibilityReadEnv(t, root, defaultDir, ghNotFound)
				return leakCheck(t, refusedRefDeletion, "pre-push", remote, remote)
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("XDG_STATE_HOME", t.TempDir())
			code, printed := tc.run(t)
			if code != tc.code {
				t.Errorf("exited %d, want %d: %s", code, tc.code, strings.ReplaceAll(printed, token, "<the token>"))
			}
			if strings.Contains(printed, token) {
				t.Errorf("printed the token the remote carries: %s", strings.ReplaceAll(printed, token, "<the token>"))
			}
			if !strings.Contains(printed, tc.says) {
				t.Errorf("printed %q, want it to hold %q", strings.ReplaceAll(printed, token, "<the token>"), tc.says)
			}
			state := os.Getenv("XDG_STATE_HOME")
			if recorded := readRecord(t, filepath.Join(state, "public-leak-check", "misses.jsonl")); strings.Contains(recorded, token) {
				t.Errorf("recorded the token the remote carries: %s", strings.ReplaceAll(recorded, token, "<the token>"))
			}
			if got := missesUnder(t, state); !slices.Equal(got, tc.missed) {
				t.Errorf("the misses file records %+v, want %+v", got, tc.missed)
			}
		})
	}
}

func TestLeakCheckPrePushReadsAnUnservedOwnersVisibilityWithNoCredential(t *testing.T) {
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	lists := "printf '%s\\tHEAD\\n' " + strings.Repeat("1", 40) + "\nexit 0\n"
	refused := "echo 'fatal: could not read Username for '\\''https://github.com'\\'': terminal prompts disabled' >&2\nexit 128\n"
	const unread = "the visibility of other-owner/invented-repo could not be read"
	for _, tc := range []struct {
		name, repo, git string
		code            int
		says            []string
		missed          []leakCheckMiss
		reads           string
	}{
		{
			name: "an unserved owner's repository ls-remote lists", repo: "other-owner/invented-repo", git: lists,
			code: 3, says: []string{"LEAK CHECK: refusing the push to origin: the deployment's private-name rules match it", leakguardtest.RulesHostClass},
			reads: "git\n",
		},
		{
			name: "an unserved owner's repository GitHub asks ls-remote a credential for", repo: "other-owner/invented-repo", git: refused,
			code:   0,
			says:   []string{uncheckedLine(unread, "This push to origin")},
			missed: []leakCheckMiss{{Mode: "pre-push", Destination: "other-owner/invented-repo", Why: unread}},
			reads:  "git\n",
		},
		{name: "a served owner's private repository", repo: "acme/widgets", git: lists, code: 0, reads: "rest\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := ghRoleStateBase
			t.Cleanup(func() { ghRoleStateBase = previous })
			ghRoleStateBase = t.TempDir()
			bin, record := t.TempDir(), filepath.Join(t.TempDir(), "reads")
			stub := filepath.Join(bin, "real-gh")
			script := ghStandInHelp(help) +
				"echo rest >> " + shellWord(record) + "\n" +
				"printf '%s\\r\\n' 'HTTP/2.0 200 OK' 'X-Ratelimit-Remaining: 4999' ''\nprintf '%s\\n' private\nexit 0\n"
			if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := execfile.Write(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho git >> \"$GH_STANDIN_RECORD\"\n"+tc.git), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Chdir(t.TempDir())
			state := t.TempDir()
			for name, value := range map[string]string{
				testMainEnv: "1", "PATH": ghWrapperDir(t) + ":" + bin + ":" + os.Getenv("PATH"),
				"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
				"GH_TOKEN": "", "GITHUB_TOKEN": "", "GH_STANDIN_RECORD": record, "XDG_STATE_HOME": state,
				"PUBLIC_LEAK_CHECK":    leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes),
				leakguard.RulesFileVar: leakguardtest.WriteRules(t, t.TempDir()),
			} {
				t.Setenv(name, value)
			}
			line := "refs/heads/work " + noSHA + " refs/heads/legion/" + leakguardtest.RulesHost + " " + noSHA + "\n"
			code, printed := leakCheck(t, line, "pre-push", "origin", "https://github.com/"+tc.repo+".git")
			if code != tc.code {
				t.Errorf("exited %d, want %d: %s", code, tc.code, printed)
			}
			says(t, printed, tc.says)
			if got := readRecord(t, record); got != tc.reads {
				t.Errorf("the stand-ins recorded the reads %q, want %q", got, tc.reads)
			}
			if got := missesUnder(t, state); !slices.Equal(got, tc.missed) {
				t.Errorf("the misses file records %+v, want %+v", got, tc.missed)
			}
		})
	}
}

const (
	refusedFile = "notes.txt"
	refusedLine = "the runner answers at " + leakguardtest.RulesHost
)

func aPushOfARefusedLine(t *testing.T, root string) (fixture fixturegit.Runner, dir, line string) {
	t.Helper()
	dir = filepath.Join(root, "repo")
	fixture = fixturegit.Isolated(t, t.TempDir())
	fixture.Run(root, fixturegit.InitWorkTree(dir, "main")...)
	if err := os.WriteFile(filepath.Join(dir, refusedFile), []byte(refusedLine+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	fixture.Run(dir, "git", "add", "--", refusedFile)
	fixture.Run(dir, "git", "commit", "--quiet", "-m", "a commit of nothing in particular")
	sha := fixture.Run(dir, "git", "rev-parse", "HEAD")
	return fixture, dir, "refs/heads/main " + sha + " refs/heads/main " + noSHA + "\n"
}

func writeLegacyRemote(t *testing.T, dir, kind, name, content string) {
	t.Helper()
	legacy := filepath.Join(dir, ".git", kind)
	if err := os.MkdirAll(legacy, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, name), []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestLeakCheckPrePushClearsAPushThatCanOnlyWriteToALocalPath(t *testing.T) {
	type row struct {
		name string
		push func(t *testing.T, root string) (line, url string)
	}
	var rows []row
	for _, local := range []struct {
		name string
		url  func(root string) string
	}{
		{"an absolute path", func(root string) string { return filepath.Join(root, "remote.git") }},
		{"a path from ./", func(string) string { return "./remote.git" }},
		{"a path from ../", func(string) string { return "../remote.git" }},
		{"a file URL with no host", func(root string) string { return "file://" + filepath.Join(root, "remote.git") }},
	} {
		rows = append(rows,
			row{local.name + " from a repository with no remote", func(t *testing.T, root string) (string, string) {
				_, dir, line := aPushOfARefusedLine(t, root)
				t.Chdir(dir)
				return line, local.url(root)
			}},
			row{local.name + " from a repository whose remotes origin and upstream are local paths", func(t *testing.T, root string) (string, string) {
				fixture, dir, line := aPushOfARefusedLine(t, root)
				fixture.Run(dir, "git", "remote", "add", "origin", filepath.Join(root, "origin.git"))
				fixture.Run(dir, "git", "remote", "add", "upstream", "../upstream.git")
				t.Chdir(dir)
				return line, local.url(root)
			}},
		)
	}
	rows = append(rows,
		row{"an absolute path from a bare repository, where the hook runs in the git directory", func(t *testing.T, root string) (string, string) {
			fixture, dir, line := aPushOfARefusedLine(t, root)
			bare := filepath.Join(root, "bare.git")
			fixture.Run(root, fixturegit.InitBare(bare, "main")...)
			fixture.Run(dir, "git", "push", "--quiet", bare, "main")
			t.Chdir(bare)
			return line, filepath.Join(root, "remote.git")
		}},
		row{"an absolute path with GIT_DIR naming the repository from another directory", func(t *testing.T, root string) (string, string) {
			_, dir, line := aPushOfARefusedLine(t, root)
			t.Setenv("GIT_DIR", filepath.Join(dir, ".git"))
			t.Chdir(t.TempDir())
			return line, filepath.Join(root, "remote.git")
		}},
		row{"an absolute path under GIT_SSH_COMMAND, as .github/scripts/release-push.sh exports it", func(t *testing.T, root string) (string, string) {
			_, dir, line := aPushOfARefusedLine(t, root)
			t.Setenv("GIT_SSH_COMMAND", "ssh -F /dev/null -o BatchMode=yes")
			t.Chdir(dir)
			return line, filepath.Join(root, "remote.git")
		}},
		row{"an absolute path from a repository whose .git/remotes and .git/branches files name local paths", func(t *testing.T, root string) (string, string) {
			_, dir, line := aPushOfARefusedLine(t, root)
			writeLegacyRemote(t, dir, "remotes", "legacy", "URL: "+filepath.Join(root, "legacy-remote.git")+"\n")
			writeLegacyRemote(t, dir, "branches", "old", filepath.Join(root, "legacy-branch.git")+"#main\n")
			t.Chdir(dir)
			return line, filepath.Join(root, "remote.git")
		}},
	)
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			for _, check := range []struct {
				name string
				set  func(t *testing.T) string
			}{
				{"with no shared check under a deployment that names one", func(t *testing.T) string {
					noSharedCheck(t, theChecker)
					return ""
				}},
				{"with a stand-in check that records each run", func(t *testing.T) string {
					record := filepath.Join(t.TempDir(), "runs")
					t.Setenv("LEAK_CHECK_RECORD", record)
					t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), leakguardtest.Recording(leakguardtest.Passes)))
					return record
				}},
			} {
				t.Run(check.name, func(t *testing.T) {
					line, url := tc.push(t, t.TempDir())
					record := check.set(t)
					t.Setenv(leakguard.RulesFileVar, leakguardtest.WriteRules(t, t.TempDir()))
					if code, printed := leakCheck(t, line, "pre-push", "origin", url); code != 0 || printed != "" {
						t.Errorf("legion leak-check pre-push origin %s = exit %d, stderr %q; want exit 0 and nothing printed", url, code, printed)
					}
					if record == "" {
						return
					}
					if ran := readRecord(t, record); ran != "" {
						t.Errorf("the stand-in check ran: %q", ran)
					}
				})
			}
		})
	}
}

type localPush struct {
	root, dir, local string
	fixture          fixturegit.Runner
}

func (r localPush) pushElsewhere(t *testing.T, runner fixturegit.Runner, remote string) string {
	t.Helper()
	other := filepath.Join(r.root, "other.git")
	runner.Run(r.dir, "git", "-c", "core.hooksPath=/dev/null", "push", "--quiet", remote, "main")
	if refs := r.fixture.Run(other, "git", "for-each-ref"); refs != "" {
		return other + " took " + refs
	}
	return ""
}

func TestLeakCheckPrePushGuardsEveryOtherPushAsItsBaseDid(t *testing.T) {
	for _, tc := range []struct {
		name         string
		push         func(t *testing.T, r localPush) string
		remote       string
		github       bool
		holdsThePush bool
		unread       string
		cleared      func(t *testing.T, r localPush) string
	}{
		{name: "a local URL in a repository that also has a remote at the host URL", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "remote", "add", "upstream", hostURL)
			return r.local
		}},
		{name: "origin's url local and its pushurl the host URL", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "remote", "set-url", "--push", "origin", hostURL)
			return r.local
		}},
		{name: "origin local, rewritten to the host URL by url.<host>.insteadOf", push: func(t *testing.T, r localPush) string {
			origin := filepath.Join(r.root, "origin.git")
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", origin)
			r.fixture.Run(r.dir, "git", "config", "url."+hostURL+".insteadOf", origin)
			return r.local
		}},
		{name: "another remote's url local, rewritten for its push to the host URL by url.<host>.pushInsteadOf", push: func(t *testing.T, r localPush) string {
			upstream := filepath.Join(r.root, "upstream.git")
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "remote", "add", "upstream", upstream)
			r.fixture.Run(r.dir, "git", "config", "url."+hostURL+".pushInsteadOf", upstream)
			return r.local
		}},
		{name: "origin sets remote.origin.vcs", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "config", "remote.origin.vcs", "invented")
			return r.local
		}},
		{name: "origin sets remote.origin.receivepack", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "config", "remote.origin.receivepack", "git-receive-pack")
			return r.local
		}},
		{name: "remote.origin.receivepack set through GIT_CONFIG_PARAMETERS", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			url := r.local
			t.Setenv("GIT_CONFIG_PARAMETERS", "'remote.origin.receivepack'='git-receive-pack'")
			return url
		}},
		{name: "remote.origin.vcs set through a GIT_CONFIG_COUNT block", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			url := r.local
			t.Setenv("GIT_CONFIG_COUNT", "1")
			t.Setenv("GIT_CONFIG_KEY_0", "remote.origin.vcs")
			t.Setenv("GIT_CONFIG_VALUE_0", "invented")
			return url
		}},
		{name: "GIT_CONFIG=/dev/null over a remote.origin.receivepack that writes to another bare repository", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.root, fixturegit.InitBare(filepath.Join(r.root, "other.git"), "main")...)
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "config", "remote.origin.receivepack", "git-receive-pack '"+filepath.Join(r.root, "other.git")+"' #")
			url := r.local
			t.Setenv("GIT_CONFIG", os.DevNull)
			return url
		}, cleared: func(t *testing.T, r localPush) string {
			return r.pushElsewhere(t, r.fixture.With("GIT_CONFIG="+os.DevNull), "origin")
		}},
		{name: "GIT_INVENTED_NAME, a GIT_ name the guard does not know", push: func(t *testing.T, r localPush) string {
			url := r.local
			t.Setenv("GIT_INVENTED_NAME", "1")
			return url
		}},
		{name: "origin sets remote.origin.inventedkey, a key the guard does not know", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "config", "remote.origin.inventedkey", "invented")
			return r.local
		}},
		{name: "remote..receivepack, which git applies to the remote named .receivepack, writes to another bare repository", remote: ".receivepack", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.root, fixturegit.InitBare(filepath.Join(r.root, "other.git"), "main")...)
			url := r.local
			r.fixture.Run(r.dir, "git", "config", "remote..receivepack.url", url)
			r.fixture.Run(r.dir, "git", "config", "remote..receivepack", "git-receive-pack '"+filepath.Join(r.root, "other.git")+"' #")
			return url
		}, cleared: func(t *testing.T, r localPush) string {
			return r.pushElsewhere(t, r.fixture, ".receivepack")
		}},
		{name: "remote.inventedtop, a key of the section remote with no remote's name", push: func(t *testing.T, r localPush) string {
			r.fixture.Run(r.dir, "git", "remote", "add", "origin", r.local)
			r.fixture.Run(r.dir, "git", "config", "remote.inventedtop", "invented")
			return r.local
		}},
		{name: "the mark is set", push: func(t *testing.T, r localPush) string {
			url := r.local
			t.Setenv(leakguard.PushNamesReceivePackVar, "1")
			return url
		}},
		{name: "GIT_EXEC_PATH names another directory", push: func(t *testing.T, r localPush) string {
			url := r.local
			t.Setenv("GIT_EXEC_PATH", t.TempDir())
			return url
		}},
		{name: "that directory also holds a git, which logs each run and whose log must stay empty", push: func(t *testing.T, r localPush) string {
			url := r.local
			execPath, log := t.TempDir(), filepath.Join(t.TempDir(), "runs")
			if err := execfile.Write(filepath.Join(execPath, "git"), []byte("#!/bin/sh\necho ran >> '"+log+"'\nexit 0\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GIT_EXEC_PATH", execPath)
			t.Cleanup(func() {
				if ran := readRecord(t, log); ran != "" {
					t.Errorf("the git in GIT_EXEC_PATH ran: %q", ran)
				}
			})
			return url
		}},
		{name: "a .git/remotes file whose URL is the host URL", push: func(t *testing.T, r localPush) string {
			writeLegacyRemote(t, r.dir, "remotes", "legacy", "URL: "+hostURL+"\n")
			return r.local
		}},
		{name: "a .git/branches file whose URL is the host URL", push: func(t *testing.T, r localPush) string {
			writeLegacyRemote(t, r.dir, "branches", "old", hostURL+"#main\n")
			return r.local
		}},
		{name: "remote.git", push: func(_ *testing.T, r localPush) string {
			r.fixture.Run(r.dir, fixturegit.InitBare(filepath.Join(r.dir, "remote.git"), "main")...)
			return "remote.git"
		}},
		{name: "file://localhost/abs/remote.git", push: func(_ *testing.T, r localPush) string { return "file://localhost" + r.local }},
		{name: "file://otherhost/abs/remote.git", push: func(_ *testing.T, r localPush) string { return "file://otherhost" + r.local }},
		{name: "host:remote.git", unread: "fatal: transport 'ssh' not allowed", push: func(*testing.T, localPush) string { return "host:remote.git" }},
		{name: "git@github.com:invented-org/invented-repo.git", github: true, push: func(*testing.T, localPush) string {
			return "git@github.com:invented-org/invented-repo.git"
		}},
		{name: "ext::sh", unread: "fatal: transport 'ext' not allowed", push: func(*testing.T, localPush) string { return "ext::sh" }},
		{name: "foo::/abs/remote.git", unread: "fatal: transport 'foo' not allowed", push: func(_ *testing.T, r localPush) string { return "foo::" + r.local }},
		{name: hostURL, unread: "fatal: transport 'https' not allowed", push: func(*testing.T, localPush) string { return hostURL }},
		{name: "git://127.0.0.1:9418/remote.git", unread: "fatal: transport 'git' not allowed", push: func(*testing.T, localPush) string {
			return "git://127.0.0.1:9418/remote.git"
		}},
		{name: "https://github.com/invented-org/invented-repo.git", github: true, push: func(*testing.T, localPush) string {
			return "https://github.com/invented-org/invented-repo.git"
		}},
		{name: ".", holdsThePush: true, push: func(*testing.T, localPush) string { return "." }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := cmp.Or(tc.remote, "origin")
			for _, check := range []struct {
				name string
				set  func(t *testing.T, url string) (code int, printed, unchecked string)
				skip bool
			}{
				{name: "with no shared check under a deployment that names one", set: func(t *testing.T, _ string) (int, string, string) {
					noSharedCheck(t, theChecker)
					const why = "the shared public leak check could not be found"
					return 0, uncheckedLine(why, "This push to "+remote), why
				}},
				{name: "with a stand-in check that refuses", set: func(t *testing.T, _ string) (int, string, string) {
					t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), leakguardtest.Refuses))
					return 3, "LEAK CHECK: refusing the push to " + remote + ": the shared public leak check refused it\n  LEAK CHECK: refusing: one of ours\n", ""
				}},
				{name: "with a stand-in check that passes", skip: tc.github, set: func(t *testing.T, _ string) (int, string, string) {
					t.Setenv("PUBLIC_LEAK_CHECK", leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes))
					if tc.holdsThePush {
						return 0, "", ""
					}
					if tc.unread != "" {
						const why = "the destination's refs could not be read"
						return 0, uncheckedLine(why, "This push to "+remote), why
					}
					return 3, "LEAK CHECK: refusing the push to " + remote + ": the deployment's private-name rules match it\n" +
						"  " + leakguardtest.ReportLine(refusedFile, leakguardtest.RulesHostClass, leakguardtest.RulesHost, 1, refusedLine) + "\n", ""
				}},
			} {
				if check.skip {
					continue
				}
				t.Run(check.name, func(t *testing.T) {
					root := t.TempDir()
					fixture, dir, line := aPushOfARefusedLine(t, root)
					r := localPush{root: root, dir: dir, local: filepath.Join(root, "remote.git"), fixture: fixture}
					fixture.Run(root, fixturegit.InitBare(r.local, "main")...)
					url := tc.push(t, r)
					t.Chdir(dir)
					state := t.TempDir()
					t.Setenv("XDG_STATE_HOME", state)
					code, want, unchecked := check.set(t, url)
					t.Setenv(leakguard.RulesFileVar, leakguardtest.WriteRules(t, t.TempDir()))
					gotCode, printed := leakCheck(t, line, "pre-push", remote, url)
					if gotCode != code || printed != want {
						t.Errorf("legion leak-check pre-push %s %s = exit %d, stderr\n%s\nwant exit %d and\n%s", remote, url, gotCode, printed, code, want)
					}
					var missed []leakCheckMiss
					if unchecked != "" {
						destination := ""
						if tc.github {
							destination = "invented-org/invented-repo"
						}
						missed = []leakCheckMiss{{Mode: "pre-push", Destination: destination, Why: unchecked}}
					}
					if got := missesUnder(t, state); !slices.Equal(got, missed) {
						t.Errorf("the misses file records %+v, want %+v", got, missed)
					}
					// A push that went out unchecked goes wherever git sends it; only a push the guard checked and cleared must reach no repository but the one its URL names.
					if gotCode != 0 || tc.cleared == nil || unchecked != "" {
						return
					}
					if wrote := tc.cleared(t, r); wrote != "" {
						t.Errorf("the hook cleared the push, and git's push then wrote to a repository its URL does not name: %s", wrote)
					}
				})
			}
		})
	}
}
