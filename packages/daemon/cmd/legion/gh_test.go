package main

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/ghroute"
	"github.com/sjawhar/legion/daemon/internal/ghroute/ghroutetest"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
	"github.com/sjawhar/legion/daemon/internal/testfifo"
	"github.com/sjawhar/legion/daemon/internal/testkernel"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const ghHelpDir = "testdata/gh-help"

const ghHelpWalkDir = "testdata/gh-help-walk"

func savedGhHelpOf(t *testing.T, version string) func([]string) (string, error) {
	t.Helper()
	dir, err := filepath.Abs(filepath.Join(ghHelpWalkDir, version))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "VERSION")); err != nil {
		t.Fatalf("no saved help of gh %s: %v", version, err)
	}
	return ghroutetest.SavedHelp(dir)
}

var savedGhHelp = ghroutetest.SavedHelp(ghHelpDir)

var noGitRepository = ghroutetest.NoGitRepository[ghroute.Remote]

func legionGh(t *testing.T, env map[string]string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return legionGhIn(t, t.TempDir(), env, "", args...)
}

func ghWrapperDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := execfile.Write(filepath.Join(dir, "gh"), []byte("#!/bin/sh\nexec "+shellprefix.Literal(legionCopy(t))+" gh \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func legionCommand(t *testing.T, dir string, env map[string]string, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.CommandContext(testwait.Context(t), legionCopy(t), args...)
	cmd.WaitDelay = commandWaitDelay
	cmd.Dir = dir
	cmd.Env = append([]string{testMainEnv + "=1", testRoleStateEnv + "=" + t.TempDir(), "PATH=" + ghWrapperDir(t) + ":" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}, legionCopyEnviron()...)
	for name, value := range env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	return cmd
}

const commandWaitDelay = 10 * time.Second

func testGhChildEnviron(environ []string) []string {
	out := append([]string{testMainEnv + "=1"}, legionCopyEnviron()...)
	if roleState := os.Getenv(testRoleStateEnv); roleState != "" {
		out = append(out, testRoleStateEnv+"="+roleState)
	}
	for _, pair := range environ {
		if name, _, _ := strings.Cut(pair, "="); strings.HasPrefix(name, "GH_STANDIN_") {
			out = append(out, pair)
		}
	}
	for _, line := range strings.Split(os.Getenv(testGhChildEnv), "\n") {
		if line != "" {
			out = append(out, line)
		}
	}
	return out
}

func legionGhCommand(t *testing.T, dir string, env map[string]string, args ...string) *exec.Cmd {
	t.Helper()
	return legionCommand(t, dir, env, append([]string{"gh"}, args...)...)
}

func legionGhIn(t *testing.T, dir string, env map[string]string, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return legionIn(t, dir, env, stdin, append([]string{"gh"}, args...)...)
}

func legionIn(t *testing.T, dir string, env map[string]string, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	return runLegionCommand(t, legionCommand(t, dir, env, args...), stdin)
}

func runLegionCommand(t *testing.T, cmd *exec.Cmd, stdin string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errb bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(stdin), &out, &errb
	err := cmd.Run()
	if exit, ok := err.(*exec.ExitError); ok {
		return exit.ExitCode(), out.String(), errb.String()
	}
	if err != nil {
		t.Fatalf("legion %v: %v", cmd.Args[1:], err)
	}
	return 0, out.String(), errb.String()
}

func TestLegionGhExecsTheRealGhWithTheOwnersDirectory(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	script := ghStandInPrefix(help) +
		"printf '%s|%s|%s\\n' \"$0\" \"$LEGION_GH_ROUTED_DIR\" \"$*\"\n" +
		"printf 'env %s|%s|%s=%s|%s=%s|%s=%s|%s=%s|%s=%s|%s|%s|%s|%s|%s|%s\\n' \"$GH_PATH\" \"$GIT_CONFIG_COUNT\" " +
		"\"$GIT_CONFIG_KEY_0\" \"$GIT_CONFIG_VALUE_0\" \"$GIT_CONFIG_KEY_1\" \"$GIT_CONFIG_VALUE_1\" \"$GIT_CONFIG_KEY_2\" \"$GIT_CONFIG_VALUE_2\" " +
		"\"$GIT_CONFIG_KEY_3\" \"$GIT_CONFIG_VALUE_3\" \"$GIT_CONFIG_KEY_4\" \"$GIT_CONFIG_VALUE_4\" " +
		"\"$GH_NO_UPDATE_NOTIFIER\" \"$GH_PROMPT_DISABLED\" \"$GH_EDITOR\" \"$GH_TELEMETRY\" \"$GIT_CONFIG_GLOBAL\" \"$GIT_CONFIG_NOSYSTEM\"\n"
	if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	wrappers := ghWrapperDir(t)
	env := map[string]string{
		"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
		"PATH": wrappers + ":" + os.Getenv("PATH"), "PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), ghCheckPasses),
	}
	wantEnv := "env " + filepath.Join(wrappers, "gh") + "|5|http.sslVerify=true|submodule.recurse=false|fetch.recurseSubmodules=false|push.recurseSubmodules=no|credential.https://github.com.useHttpPath=true|1|1|" + ghNoEditor + "|0|/dev/null|1\n"
	for _, tc := range []struct {
		args []string
		dir  string
	}{
		{[]string{"api", "repos/sjawhar/legion-smoke", "--jq", ".full_name"}, filepath.Join(root, "sjawhar")},
		{[]string{"pr", "create", "-R", "acme/widgets", "--fill"}, filepath.Join(root, "acme")},
		{[]string{"pr", "list"}, defaultDir},
		{[]string{"pr", "view", "1", "-R", "acme/widgets", "--help=false"}, filepath.Join(root, "acme")},
		{[]string{"api", "repos/sjawhar/legion-smoke", "--help=false", "-q", "."}, filepath.Join(root, "sjawhar")},
		{[]string{"pr", "view", "1", "-R", "sjawhar/legion"}, filepath.Join(root, "sjawhar")},
		{[]string{"api", "repos/sjawhar/legion/pulls/1", "--jq", ".title"}, filepath.Join(root, "sjawhar")},
		{[]string{"issue", "transfer", "3", "sjawhar/legion", "-R", "sjawhar/legion-smoke"}, filepath.Join(root, "sjawhar")},
		{[]string{"repo", "list", "sjawhar"}, filepath.Join(root, "sjawhar")},
		{[]string{"pr", "create", "-R", "example-org/deployment", "--fill"}, filepath.Join(root, "example-org")},
	} {
		code, stdout, stderr := legionGh(t, env, tc.args...)
		want := stub + "|" + tc.dir + "|" + strings.Join(tc.args, " ") + "\n" + wantEnv
		if code != 0 || stdout != want {
			t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q; want exit 0 and %q", tc.args, code, stdout, stderr, want)
		}
	}

	proven := maps.Clone(env)
	proven["PUBLIC_LEAK_CHECK"], proven[testProvenCheckEnv] = ghCheckAt(t, ghCheckPasses), ghProvenProgramSHA256
	for _, args := range [][]string{{"pr", "view", "https://github.com/other/thing/pull/1"}, {"api", "repos/Other/thing"}} {
		code, stdout, stderr := legionGh(t, proven, args...)
		if want := stub + "|" + defaultDir + "|" + strings.Join(args, " ") + "\n" + wantEnv; code != 0 || stdout != want {
			t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q; want exit 0 and %q", args, code, stdout, stderr, want)
		}
	}

	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"pr", "create", "-R", "other/thing", "--fill"}, `the role's GitHub App is not installed on "other"`},
		{[]string{"api", "-X", "POST", "repos/Other/thing/issues", "-f", "title=t"}, `the role's GitHub App is not installed on "other"`},
		{[]string{"api", "http://api.github.com/repos/sjawhar/legion"}, "is no https URL"},
		{[]string{"api", "https://ghe.example.com/api/v3/repos/sjawhar/legion"}, "another host than api.github.com"},
		{[]string{"pr", "view", "1", "--bogus"}, "an option the command's help does not list is given to `gh pr view`"},
		{[]string{"issue", "lock", "1"}, "cannot read `gh issue` and \"lock\""},
		{[]string{"co", "1"}, `"co" is a gh alias`},
	} {
		code, stdout, stderr := legionGh(t, env, tc.args...)
		if code != 2 || stdout != "" || !strings.Contains(stderr, tc.want) {
			t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q; want exit 2 containing %q and no gh run", tc.args, code, stdout, stderr, tc.want)
		}
	}

	for path, token := range map[string]string{"sjawhar/legion-smoke.git": "ghs_sjawhar_write", "acme/widgets.git": "ghs_acme_write"} {
		code, stdout, stderr := legionGhIn(t, t.TempDir(), env, "protocol=https\nhost=github.com\npath="+path+"\n\n", "auth", "git-credential", "get")
		if want := "username=x-access-token\npassword=" + token + "\n"; code != 0 || stdout != want {
			t.Errorf("legion gh auth git-credential get for %s = exit %d, stdout %q, stderr %q; want %q", path, code, stdout, stderr, want)
		}
	}
	if code, stdout, _ := legionGhIn(t, t.TempDir(), env, "protocol=https\nhost=github.com\n\n", "auth", "git-credential", "get"); code == 0 || stdout != "" {
		t.Errorf("legion gh auth git-credential get with no path = exit %d, stdout %q; want no answer", code, stdout)
	}
	unwrapped := map[string]string{"PATH": filepath.Dir(stub) + ":" + os.Getenv("PATH")}
	maps.Copy(unwrapped, map[string]string{"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root})
	if code, stdout, stderr := legionGh(t, unwrapped, "pr", "list"); code != 2 || stdout != "" || !strings.Contains(stderr, "is not the wrapper that runs `legion gh`") {
		t.Errorf("legion gh with the real gh first on PATH = exit %d, stdout %q, stderr %q; want exit 2 naming it", code, stdout, stderr)
	}
	shims := t.TempDir()
	if err := execfile.Write(filepath.Join(shims, "gh"), []byte("#!/bin/sh\nGH_TOKEN=$(cat ~/.token) exec "+shellprefix.Literal(stub)+" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	shimmed := map[string]string{"PATH": shims + ":" + wrappers + ":" + os.Getenv("PATH")}
	maps.Copy(shimmed, map[string]string{"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root})
	if code, stdout, stderr := legionGh(t, shimmed, "pr", "list"); code != 2 || stdout != "" || !strings.Contains(stderr, "is not the wrapper that runs `legion gh`") {
		t.Errorf("legion gh with another gh wrapper first on PATH = exit %d, stdout %q, stderr %q; want exit 2 naming it", code, stdout, stderr)
	}

	clone := t.TempDir()
	fixture := fixturegit.Runner{TB: t, Env: []string{"PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull}}
	for _, args := range [][]string{fixturegit.InitWorkTree("", "")[1:], {"remote", "add", "origin", "https://github.com/sjawhar/legion-smoke"}} {
		fixture.Run(clone, append([]string{"git"}, args...)...)
	}
	for _, args := range [][]string{{"pr", "list"}, {"pr", "list", "-R", "sjawhar/legion-smoke"}} {
		if code, stdout, stderr := legionGhIn(t, clone, env, "", args...); code != 0 || !strings.HasPrefix(stdout, stub+"|"+filepath.Join(root, "sjawhar")+"|") {
			t.Errorf("legion gh %q in that clone = exit %d, stdout %q, stderr %q; want sjawhar's directory", args, code, stdout, stderr)
		}
	}
	if code, stdout, stderr := legionGhIn(t, clone, env, "", "pr", "list", "-R", "acme/widgets"); code != 0 || !strings.HasPrefix(stdout, stub+"|"+filepath.Join(root, "acme")+"|") {
		t.Errorf("legion gh pr list -R acme/widgets in that clone = exit %d, stdout %q, stderr %q; want acme's directory", code, stdout, stderr)
	}

	for _, missing := range []string{"LEGION_GH_PATH", "GH_CONFIG_DIR", "LEGION_GH_OWNERS_DIR"} {
		partial := map[string]string{}
		for name, value := range env {
			if name != missing {
				partial[name] = value
			}
		}
		code, stdout, stderr := legionGh(t, partial, "pr", "list")
		if code != 2 || stdout != "" || !strings.Contains(stderr, missing+" is unset") {
			t.Errorf("legion gh without %s = exit %d, stdout %q, stderr %q; want exit 2 naming it", missing, code, stdout, stderr)
		}
	}

	code, _, stderr := legionGh(t, map[string]string{}, "--help")
	if code != 0 || !usageOf(stderr, "gh") {
		t.Errorf("legion gh --help with no LEGION_GH_PATH = exit %d, stderr %q; want exit 0 and its usage", code, stderr)
	}
}

func TestLegionGhHandsGhThePrePushHooksVariables(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	script := ghStandInPrefix(help) + "printf '%s|%s|%s|%s\\n' " +
		"\"${" + leakguard.CheckVar + "-unset}\" \"${" + leakguard.RulesFileVar + "-unset}\" \"${PRIVATE_NAMES_GITLEAKS_CONFIG-unset}\" \"${" + wrappedGitAt + "-unset}\"\n"
	if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	check := leakguardtest.Write(t, t.TempDir(), ghCheckPasses)
	rules := leakguardtest.WriteRules(t, t.TempDir())
	privateNames := filepath.Join(t.TempDir(), "private-names.toml")
	const chain = "0:/usr/bin/git"
	env := map[string]string{
		"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root, "XDG_STATE_HOME": t.TempDir(),
		leakguard.CheckVar: check, leakguard.RulesFileVar: rules, wrappedGitAt: chain,
		"PRIVATE_NAMES_GITLEAKS_CONFIG": privateNames,
	}
	args := []string{"pr", "create", "-R", "acme/widgets", "--title", "a clean title", "--body", "a clean body"}
	code, stdout, stderr := legionGhIn(t, t.TempDir(), env, "", args...)
	if want := check + "|" + rules + "|" + privateNames + "|" + chain + "\n"; code != 0 || stdout != want {
		t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q; want exit 0 and gh handed %q", args, code, stdout, stderr, want)
	}
}

func TestLegionGhRefusesARealGhThatRunsLegionGhAgain(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	starts := filepath.Join(t.TempDir(), "starts")
	legion := filepath.Join(t.TempDir(), "legion")
	counting := "#!/bin/sh\necho start >>" + shellprefix.Literal(starts) + "\n[ \"$(wc -l <" + shellprefix.Literal(starts) + ")\" -le 4 ] || exit 97\n" +
		testMainEnv + "=1 exec " + shellprefix.Literal(legionCopy(t)) + " \"$@\"\n"
	wrappers, elsewhere := t.TempDir(), t.TempDir()
	shim := filepath.Join(t.TempDir(), "gh")
	for path, script := range map[string]string{
		legion:                         counting,
		filepath.Join(wrappers, "gh"):  "#!/bin/sh\nexec " + shellprefix.Literal(legion) + " gh \"$@\"\n",
		filepath.Join(elsewhere, "gh"): "#!/bin/sh\nexec " + shellprefix.Literal(legion) + " gh \"$@\"\n",
		shim:                           "#!/bin/sh\nexec " + shellprefix.Literal(filepath.Join(wrappers, "gh")) + " \"$@\"\n",
	} {
		if err := execfile.Write(path, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	startsOf := func(t *testing.T) int {
		t.Helper()
		raw, err := os.ReadFile(starts)
		if errors.Is(err, os.ErrNotExist) {
			return 0
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.Count(string(raw), "start\n")
	}
	rules := leakguardtest.WriteRules(t, t.TempDir())
	envFor := func(gh string) map[string]string {
		return map[string]string{
			"LEGION_GH_PATH": gh, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
			"PATH": wrappers + ":" + os.Getenv("PATH"), "PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), ghCheckPasses),
			leakguard.RulesFileVar: rules,
		}
	}
	for _, tc := range []struct {
		name, gh, want string
		starts         int
	}{
		{"a bare name", "gh", `LEGION_GH_PATH is not an absolute path: "gh"`, 0},
		{"the wrapper first on PATH", filepath.Join(wrappers, "gh"), "is a wrapper that runs `legion gh`", 0},
		{"a wrapper elsewhere", filepath.Join(elsewhere, "gh"), "is a wrapper that runs `legion gh`", 0},
		{"a shim that runs the wrapper", shim, "the real gh " + shim + " ran `legion gh` again", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Remove(starts); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			code, stdout, stderr := legionGh(t, envFor(tc.gh), "pr", "list")
			if got := startsOf(t); code != 2 || stdout != "" || !strings.Contains(stderr, tc.want) || got != tc.starts {
				t.Errorf("legion gh pr list with LEGION_GH_PATH %s = exit %d, stdout %q, stderr %q, and `legion gh` started %d more times; want exit 2 containing %q and %d more starts",
					tc.gh, code, stdout, stderr, got, tc.want, tc.starts)
			}
		})
	}

	pushDir, pushURL, pushLine := aGuardedPushFixture(t, "a commit of nothing in particular")
	const slug = "acme/widgets"
	for _, tc := range []struct {
		name   string
		token  bool
		args   []string
		starts int
	}{
		{"the guard's REST read under GH_TOKEN", true, leakguard.VisibilityReadWithHeadersArgs(slug), 1},
		{"the guard's GraphQL read under GH_TOKEN", true, leakguard.VisibilityGraphQLArgs(slug), 1},
		{"the pre-push hook of a push the real gh makes", false, nil, 1},
		{"the pre-push hook of a push the real gh makes under GH_TOKEN", true, nil, 1},
	} {
		t.Run("a shim that runs the wrapper: "+tc.name, func(t *testing.T) {
			if err := os.Remove(starts); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			env := envFor(shim)
			if tc.token {
				env["GH_TOKEN"] = "ghs_caller"
			}
			var code int
			var stdout, stderr string
			if tc.args != nil {
				env[leakguard.VisibilityReadVar] = slug
				code, stdout, stderr = legionGh(t, env, tc.args...)
			} else {
				env[leakguard.RunByRealGhVar] = shim
				code, stderr = legionLeakCheckPrePush(t, pushDir, env, pushLine, "https://github.com/"+slug+".git")
			}
			want := "the real gh " + shim + " ran `legion gh` again"
			if got := startsOf(t); code != 2 || stdout != "" || !strings.Contains(stderr, want) || got != tc.starts {
				t.Errorf("%s with LEGION_GH_PATH %s = exit %d, stdout %q, stderr %q, and `legion gh` started %d more times; want exit 2 containing %q and %d more starts",
					tc.name, shim, code, stdout, stderr, got, want, tc.starts)
			}
		})
	}

	for _, token := range []bool{false, true} {
		name := "a shim that runs the wrapper: the shared check's own read in the hook of a push the real gh makes"
		if token {
			name += " under GH_TOKEN"
		}
		t.Run(name, func(t *testing.T) {
			if err := os.Remove(starts); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			record := filepath.Join(t.TempDir(), "read")
			readsVisibility := "cat >/dev/null 2>&1\n" +
				leakguard.VisibilityReadVar + "=" + slug + " gh " + strings.Join(leakguard.VisibilityReadArgs(slug), " ") + " >/dev/null 2>" + shellprefix.Literal(record) + "\n" +
				"echo \"exit $?\" >" + shellprefix.Literal(record+".status") + "\nexit 0\n"
			env := envFor(shim)
			env["PUBLIC_LEAK_CHECK"] = leakguardtest.Write(t, t.TempDir(), readsVisibility)
			env[leakguard.RunByRealGhVar] = shim
			if token {
				env["GH_TOKEN"] = "ghs_caller"
			}
			code, printed := legionLeakCheckPrePush(t, pushDir, env, pushLine, pushURL)
			if code != leakguard.StatusClean || printed != "" {
				t.Errorf("legion leak-check pre-push = exit %d, stderr %q; want exit 0 and nothing printed", code, printed)
			}
			want := "the real gh " + shim + " ran `legion gh` again"
			if status, said, got := readRecord(t, record+".status"), readRecord(t, record), startsOf(t); status != "exit 1\n" || !strings.Contains(said, want) || got != 2 {
				t.Errorf("the shared check's own read with LEGION_GH_PATH %s = %q, stderr %q, and `legion gh` started %d more times; want exit 1 containing %q and 2 more starts",
					shim, status, said, got, want)
			}
		})
	}

	shimStarts := filepath.Join(t.TempDir(), "shim-starts")
	countedShim := func(before string) string {
		path := filepath.Join(t.TempDir(), "gh")
		script := "#!/bin/sh\necho start >>" + shellprefix.Literal(shimStarts) + "\n" + before + "exec " + shellprefix.Literal(filepath.Join(wrappers, "gh")) + " \"$@\"\n"
		if err := execfile.Write(path, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	sameShim, hostShim := countedShim(""), countedShim("GH_HOST=github.com\nexport GH_HOST\n")
	shimStartsOf := func(t *testing.T) int {
		t.Helper()
		return strings.Count(readRecord(t, shimStarts), "start\n")
	}
	lookup := leakguard.ParentLookupArgs(slug)
	for _, tc := range []struct {
		name          string
		shim          string
		marked        bool
		starts, shims int
	}{
		{"the parent lookup under the variable", sameShim, true, 0, 0},
		{"a shim that runs the wrapper again from the parent lookup", sameShim, false, 1, 1},
		{"a shim that sets GH_HOST and runs the parent lookup again", hostShim, false, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, path := range []string{starts, shimStarts} {
				if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
					t.Fatal(err)
				}
			}
			env := envFor(tc.shim)
			env["GH_HOST"] = "github.com"
			if tc.marked {
				env[leakguard.RunByRealGhVar] = tc.shim
			}
			code, stdout, stderr := legionGh(t, env, lookup...)
			want := "the real gh " + tc.shim + " ran `legion gh` again"
			if got, shims := startsOf(t), shimStartsOf(t); code != 2 || stdout != "" || !strings.Contains(stderr, want) || got != tc.starts || shims != tc.shims {
				t.Errorf("legion gh %q with LEGION_GH_PATH %s = exit %d, stdout %q, stderr %q, and `legion gh` started %d more times and the shim %d; want exit 2 containing %q, %d more starts and %d of the shim",
					lookup, tc.shim, code, stdout, stderr, got, shims, want, tc.starts, tc.shims)
			}
		})
	}

	marked := envFor(shim)
	marked[leakguard.RunByRealGhVar] = shim
	if code, stdout, stderr := legionGhIn(t, t.TempDir(), marked, "protocol=https\nhost=github.com\npath=acme/widgets.git\n\n", "auth", "git-credential", "get"); code != 0 || stdout != "username=x-access-token\npassword=ghs_acme_write\n" {
		t.Errorf("legion gh auth git-credential get under %s = exit %d, stdout %q, stderr %q; want acme's token", leakguard.RunByRealGhVar, code, stdout, stderr)
	}

	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	if err := execfile.Write(stub, []byte(ghStandInPrefix(help)+"printf 'run by %s\\n' \"$"+leakguard.RunByRealGhVar+"\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	if code, stdout, stderr := legionGh(t, envFor(stub), "pr", "list"); code != 0 || stdout != "run by "+stub+"\n" {
		t.Errorf("legion gh pr list with a real gh = exit %d, stdout %q, stderr %q; want exit 0 and %q", code, stdout, stderr, "run by "+stub+"\n")
	}
}

func TestTheRuntimesGhWrappersAreOnesLegionGhAccepts(t *testing.T) {
	t.Parallel()
	image, err := os.ReadFile(filepath.Join("..", "..", "docker", "gh"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	if err := workerbin.Install(root, "/opt/legion state/legion", "/usr/bin:/bin", paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	pane, err := os.ReadFile(filepath.Join(workerbin.LauncherDir(root), "gh"))
	if err != nil {
		t.Fatal(err)
	}
	for name, script := range map[string][]byte{"the image's": image, "a tmux pane's": pane} {
		if !ghWrapperScript.Match(script) {
			t.Errorf("%s gh wrapper %q is not one legion gh accepts", name, script)
		}
	}
	for _, script := range []string{"#!/bin/sh\nexec \"/opt/legion state/legion\" gh \"$@\"\n", "#!/bin/sh\nexec '/opt/legion'\\''s/legion' gh \"$@\"\n", "#!/bin/sh\nexec /opt/legion/bin/legion gh \"$@\"\n"} {
		if !ghWrapperScript.MatchString(script) {
			t.Errorf("legion gh refuses %q as its wrapper", script)
		}
	}
	for _, script := range []string{
		"#!/bin/sh\nGH_TOKEN=x exec /usr/bin/gh \"$@\"\n", "#!/bin/sh\nexec /usr/bin/gh \"$@\"\n", "\x7fELF",
		"#!/bin/sh\nexec \"$HOME/legion\" gh \"$@\"\n", "#!/bin/sh\nexec $(cat /x) gh \"$@\"\n", "#!/bin/sh\nexec `cat /x` gh \"$@\"\n",
		"#!/bin/sh\nexec /x|/bin/sh gh \"$@\"\n", "#!/bin/sh\nexec /x&/bin/sh gh \"$@\"\n", "#!/bin/sh\nexec /x;/bin/sh gh \"$@\"\n",
		"#!/bin/sh\nexec /x>/dev/null gh \"$@\"\n", "#!/bin/sh\nexec ~/legion gh \"$@\"\n", "#!/bin/sh\nexec /opt/*/legion gh \"$@\"\n",
		"#!/bin/sh\nexec -a gh \"$@\"\n", "#!/bin/sh\nexec '-a' gh \"$@\"\n", "#!/bin/sh\nexec \"-a\" gh \"$@\"\n",
		"#!/bin/sh\nexec legion gh \"$@\"\n", "#!/bin/sh\nexec 'bin/legion' gh \"$@\"\n",
	} {
		if ghWrapperScript.MatchString(script) {
			t.Errorf("legion gh accepts %q as its wrapper", script)
		}
	}

	wrapperOf := func(size int) string {
		head, tail := "#!/bin/sh\nexec '/", "' gh \"$@\"\n"
		return head + strings.Repeat("a", size-len(head)-len(tail)) + tail
	}
	atBound, pastBound := wrapperOf(ghWrapperMaxBytes), wrapperOf(ghWrapperMaxBytes+1)
	if !ghWrapperScript.MatchString(pastBound) {
		t.Fatalf("the pattern refuses a wrapper of %d bytes, so the bound is not what refuses it", len(pastBound))
	}
	for name, tc := range map[string]struct {
		script string
		want   bool
	}{
		"a wrapper at the bound":              {atBound, true},
		"a wrapper a byte past it":            {pastBound, false},
		"a wrapper a byte past it, then more": {pastBound + "rm -rf ~\n", false},
		"a wrapper at the bound, then more":   {atBound + "rm -rf ~\n", false},
		"a short wrapper, then more":          {"#!/bin/sh\nexec '/opt/legion/bin/legion' gh \"$@\"\nrm -rf ~\n", false},
		"a wrapper of a short path":           {"#!/bin/sh\nexec '/opt/legion/bin/legion' gh \"$@\"\n", true},
	} {
		if got, err := isGhWrapper(strings.NewReader(tc.script)); err != nil || got != tc.want {
			t.Errorf("isGhWrapper(%s, %d bytes) = %t, %v; want %t", name, len(tc.script), got, err, tc.want)
		}
	}
}

func TestWithGitHubUseHTTPPathAddsToGitsConfiguration(t *testing.T) {
	t.Parallel()
	got, err := withGitHubUseHTTPPath([]string{"A=1", "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.x", "GIT_CONFIG_VALUE_0=y", "GIT_CONFIG_KEY_1=stale", "GIT_CONFIG_VALUE_1=stale"})
	want := []string{"A=1", "GIT_CONFIG_KEY_0=core.x", "GIT_CONFIG_VALUE_0=y", "GIT_CONFIG_KEY_1=credential.https://github.com.useHttpPath", "GIT_CONFIG_VALUE_1=true", "GIT_CONFIG_COUNT=2"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("withGitHubUseHTTPPath = %q, %v; want %q", got, err, want)
	}
	if got, err := withGitHubUseHTTPPath([]string{"A=1"}); err != nil || !slices.Equal(got, []string{"A=1", "GIT_CONFIG_KEY_0=credential.https://github.com.useHttpPath", "GIT_CONFIG_VALUE_0=true", "GIT_CONFIG_COUNT=1"}) {
		t.Errorf("withGitHubUseHTTPPath with no count = %q, %v", got, err)
	}
	if _, err := withGitHubUseHTTPPath([]string{"GIT_CONFIG_COUNT=x"}); err == nil || !strings.Contains(err.Error(), "no count") {
		t.Errorf("withGitHubUseHTTPPath with GIT_CONFIG_COUNT=x = %v, want a refusal", err)
	}
}

func ghStandInPrefix(help string) string {
	return ghStandInHelp(help) +
		"case \" $* \" in\n" +
		ghVisibilityReadArgv + ")\n" +
		"  printf 'visibility %s\\n' \"$*\" >>\"${GH_STANDIN_RECORD:-/dev/null}\"\n" +
		"  echo \"${GH_STANDIN_VISIBILITY:-public}\"\n" +
		"  exit 0;;\n" +
		"esac\n"
}

const ghVisibilityReadArgv = "\\ api\\ --hostname\\ github.com\\ *\\ --jq\\ .visibility\\ |\\ api\\ --hostname\\ github.com\\ graphql\\ --include\\ -f\\ query=*\\ -f\\ owner=*\\ -f\\ name=*\\ "

func ghStandInHelp(help string) string {
	return "#!/bin/sh\nfor last; do :; done\n" +
		"if [ \"$last\" = --help ]; then\n" +
		"  path=$(printf '%s ' \"$@\" | sed -e 's/--help $//' -e 's/ $//' -e 's/ /_/g')\n" +
		"  exec cat " + shellprefix.Literal(help) + "/\"${path:-gh}\".txt\nfi\n"
}

const ghRefusal = "LEAK CHECK: refusing the gh call: one of ours"

var (
	ghCheckPasses  = leakguardtest.Recording(leakguardtest.Passes)
	ghCheckRefuses = leakguardtest.Recording(leakguardtest.Refusing(ghRefusal))
)

func ghCheckReading(status int) string {
	report := ""
	if status != 0 {
		report = ghRefusal
	}
	return leakguardtest.Reading(status, report)
}

func readRecord(t *testing.T, path string) string {
	t.Helper()
	recorded, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(recorded)
}

func TestLegionGhChecksTheCallWithTheLeakGuard(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	script := ghStandInPrefix(help) +
		"printf 'gh %s\\n' \"$*\" >>\"$GH_STANDIN_RECORD\"\n" +
		"printf 'stdin %s\\n' \"$(cat)\" >>\"$GH_STANDIN_RECORD\"\n" +
		"exit 7\n"
	if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	wrappers := ghWrapperDir(t)
	call := func(t *testing.T, check, stdin string, extra map[string]string, args ...string) (code int, stdout, stderr, ghRan, checked string) {
		t.Helper()
		records := t.TempDir()
		ghRecord, checkRecord := filepath.Join(records, "gh"), filepath.Join(records, "check")
		env := map[string]string{
			"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
			"PATH": wrappers + ":" + os.Getenv("PATH"), "PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), check),
			"GH_STANDIN_RECORD": ghRecord, "LEAK_CHECK_RECORD": checkRecord,
		}
		maps.Copy(env, extra)
		code, stdout, stderr = legionGhIn(t, t.TempDir(), env, stdin, args...)
		return code, stdout, stderr, readRecord(t, ghRecord), readRecord(t, checkRecord)
	}
	ranGh := func(recorded string) bool { return strings.Contains(recorded, "gh ") }

	for _, tc := range []struct {
		name  string
		check string
		stdin string
		args  []string
	}{
		{"a title", ghCheckRefuses, "", []string{"pr", "create", "-R", "acme/widgets", "--title", "a title of this call"}},
		{"a body", ghCheckRefuses, "", []string{"pr", "create", "-R", "acme/widgets", "--body", "a body of this call"}},
		{"a body on standard input", ghCheckReading(3), "a body on standard input\n", []string{"pr", "create", "-R", "acme/widgets", "--body-file", "-"}},
	} {
		t.Run("refused: "+tc.name, func(t *testing.T) {
			code, stdout, stderr, ghRan, checked := call(t, tc.check, tc.stdin, nil, tc.args...)
			if code != 2 || !strings.Contains(stderr, "LEAK CHECK: refusing") {
				t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q; want exit 2 and the guard's refusal", tc.args, code, stdout, stderr)
			}
			if ranGh(ghRan) {
				t.Errorf("gh ran: %q", ghRan)
			}
			if checked == "" {
				t.Errorf("the shared check was never run for %q", tc.args)
			}
		})
	}

	t.Run("cleared: a call the check passes reaches gh, and gh's status comes back", func(t *testing.T) {
		args := []string{"pr", "create", "-R", "acme/widgets", "--title", "a title of this call", "--body", "a body of this call"}
		code, stdout, stderr, ghRan, checked := call(t, ghCheckPasses, "", nil, args...)
		if code != 7 {
			t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q; want gh's own 7", args, code, stdout, stderr)
		}
		if want := "gh " + strings.Join(args, " ") + "\n"; !strings.Contains(ghRan, want) {
			t.Errorf("gh recorded %q, wants %q", ghRan, want)
		}
		if checked == "" {
			t.Errorf("the shared check was never run for %q", args)
		}
	})

	t.Run("cleared: the standard input the guard read is handed to gh", func(t *testing.T) {
		body := "a body on standard input\n"
		args := []string{"pr", "create", "-R", "acme/widgets", "--body-file", "-"}
		code, stdout, stderr, ghRan, checked := call(t, ghCheckReading(0), body, nil, args...)
		if code != 7 {
			t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q; want gh's own 7", args, code, stdout, stderr)
		}
		if want := "stdin " + strings.TrimSuffix(body, "\n") + "\n"; !strings.Contains(ghRan, want) {
			t.Errorf("gh read %q on its standard input, want %q", ghRan, want)
		}
		if want := "checked stdin " + strings.TrimSuffix(body, "\n") + "\n"; !strings.Contains(checked, want) {
			t.Errorf("the check read %q, want %q", checked, want)
		}
	})

	t.Run("unchecked: auth git-credential", func(t *testing.T) {
		code, stdout, _, ghRan, checked := call(t, ghCheckRefuses, "protocol=https\nhost=github.com\npath=acme/widgets.git\n\n", nil, "auth", "git-credential", "get")
		if want := "username=x-access-token\npassword=ghs_acme_write\n"; code != 0 || stdout != want {
			t.Errorf("legion gh auth git-credential get = exit %d, stdout %q; want %q", code, stdout, want)
		}
		if checked != "" || ranGh(ghRan) {
			t.Errorf("the check recorded %q and gh %q, want neither run", checked, ghRan)
		}
	})

	t.Run("unchecked: the shared check's own visibility read", func(t *testing.T) {
		visibility := []string{"api", "--hostname", "github.com", "repos/sjawhar/legion", "--jq", ".visibility"}
		state := t.TempDir()
		code, stdout, stderr, ghRan, checked := call(t, ghCheckRefuses, "", map[string]string{leakguard.VisibilityReadVar: "sjawhar/legion", "XDG_STATE_HOME": state}, visibility...)
		if code != 0 || stdout != "public\n" {
			t.Errorf("the check's own visibility read = exit %d, stdout %q, stderr %q; want exit 0 and the visibility", code, stdout, stderr)
		}
		if checked != "" {
			t.Errorf("the shared check ran for its own visibility read: %q", checked)
		}
		if want := "visibility " + strings.Join(leakguard.VisibilityReadWithHeadersArgs("sjawhar/legion"), " ") + "\n"; ghRan != want {
			t.Errorf("gh recorded %q, want the guard's REST read, %q", ghRan, want)
		}
		if log := readRecord(t, filepath.Join(state, "legion-gh", "calls.log")); log != "" {
			t.Errorf("the check's own visibility read was logged as a call of its own: %q", log)
		}
	})

	t.Run("unchecked: the guard's own GraphQL visibility read", func(t *testing.T) {
		graphql := leakguard.VisibilityGraphQLArgs("sjawhar/legion")
		code, stdout, stderr, ghRan, checked := call(t, ghCheckRefuses, "", map[string]string{leakguard.VisibilityReadVar: "sjawhar/legion"}, graphql...)
		if code != 0 || stdout != "public\n" {
			t.Errorf("the guard's own GraphQL read = exit %d, stdout %q, stderr %q; want exit 0 and gh's answer", code, stdout, stderr)
		}
		if checked != "" {
			t.Errorf("the shared check ran for the guard's own GraphQL read: %q", checked)
		}
		if want := "visibility " + strings.Join(graphql, " ") + "\n"; ghRan != want {
			t.Errorf("gh recorded %q, want %q", ghRan, want)
		}
	})

	for _, token := range []string{"", "GH_TOKEN"} {
		under := "under " + leakguard.RunByRealGhVar
		marked := map[string]string{leakguard.RunByRealGhVar: stub, leakguard.VisibilityReadVar: "sjawhar/legion"}
		if token != "" {
			under += " and " + token
			marked[token] = "ghs_caller"
		}
		t.Run("unchecked "+under+": the shared check's own visibility read", func(t *testing.T) {
			args := leakguard.VisibilityReadArgs("sjawhar/legion")
			code, stdout, stderr, ghRan, checked := call(t, ghCheckRefuses, "", marked, args...)
			if code != 0 || stdout != "public\n" {
				t.Errorf("legion gh %q %s = exit %d, stdout %q, stderr %q; want exit 0 and the visibility", args, under, code, stdout, stderr)
			}
			if checked != "" {
				t.Errorf("the shared check ran for its own visibility read: %q", checked)
			}
			if want := "visibility " + strings.Join(leakguard.VisibilityReadWithHeadersArgs("sjawhar/legion"), " ") + "\n"; ghRan != want {
				t.Errorf("gh recorded %q, want the guard's REST read, %q", ghRan, want)
			}
		})
		for _, read := range []struct {
			name string
			args []string
		}{
			{"REST", leakguard.VisibilityReadWithHeadersArgs("sjawhar/legion")},
			{"GraphQL", leakguard.VisibilityGraphQLArgs("sjawhar/legion")},
		} {
			t.Run("refused "+under+": the guard's own "+read.name+" visibility read", func(t *testing.T) {
				code, stdout, stderr, ghRan, checked := call(t, ghCheckRefuses, "", marked, read.args...)
				if want := "the real gh " + stub + " ran `legion gh` again"; code != 2 || stdout != "" || !strings.Contains(stderr, want) {
					t.Errorf("legion gh %q %s = exit %d, stdout %q, stderr %q; want exit 2 containing %q", read.args, under, code, stdout, stderr, want)
				}
				if ghRan != "" || checked != "" {
					t.Errorf("gh recorded %q and the check %q, want neither run", ghRan, checked)
				}
			})
		}
	}

	for _, token := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		for _, slug := range []string{"sjawhar/legion", "octo/elsewhere"} {
			rest := "visibility " + strings.Join(leakguard.VisibilityReadWithHeadersArgs(slug), " ") + "\n"
			for _, read := range []struct {
				name string
				args []string
				want string
			}{
				{"the shared check's own visibility read", leakguard.VisibilityReadArgs(slug), rest},
				{"the guard's own REST visibility read", leakguard.VisibilityReadWithHeadersArgs(slug), rest},
				{"the guard's own GraphQL visibility read", leakguard.VisibilityGraphQLArgs(slug), "visibility " + strings.Join(leakguard.VisibilityGraphQLArgs(slug), " ") + "\n"},
			} {
				t.Run("unchecked under "+token+": "+read.name+" of "+slug, func(t *testing.T) {
					code, stdout, stderr, ghRan, checked := call(t, ghCheckRefuses, "", map[string]string{token: "ghs_caller", leakguard.VisibilityReadVar: slug}, read.args...)
					if code != 0 || stdout != "public\n" {
						t.Errorf("legion gh %q under %s = exit %d, stdout %q, stderr %q; want exit 0 and the visibility", read.args, token, code, stdout, stderr)
					}
					if checked != "" {
						t.Errorf("the shared check ran for a visibility read: %q", checked)
					}
					if ghRan != read.want {
						t.Errorf("gh recorded %q, want %q", ghRan, read.want)
					}
				})
			}
		}
		for _, tc := range []struct {
			name string
			env  map[string]string
			args []string
		}{
			{"another read under the variable", map[string]string{leakguard.VisibilityReadVar: "sjawhar/legion"}, []string{"api", "--hostname", "github.com", "repos/sjawhar/legion", "--jq", ".name"}},
			{"the guard's read under no variable", nil, leakguard.VisibilityReadWithHeadersArgs("sjawhar/legion")},
			{"the guard's read of another repository than the variable's", map[string]string{leakguard.VisibilityReadVar: "sjawhar/other"}, leakguard.VisibilityReadWithHeadersArgs("sjawhar/legion")},
		} {
			t.Run("refused under "+token+": "+tc.name, func(t *testing.T) {
				extra := map[string]string{token: "ghs_caller"}
				maps.Copy(extra, tc.env)
				code, stdout, stderr, ghRan, checked := call(t, ghCheckRefuses, "", extra, tc.args...)
				if want := token + " is set"; code != 2 || !strings.Contains(stderr, want) {
					t.Errorf("legion gh %q under %s = exit %d, stdout %q, stderr %q; want exit 2 and %q", tc.args, token, code, stdout, stderr, want)
				}
				if checked != "" || ghRan != "" {
					t.Errorf("the check recorded %q and gh %q; want neither run", checked, ghRan)
				}
			})
		}
	}

	for _, tc := range []struct {
		name string
		slug string
		args []string
	}{
		{"a write under the same variable", "sjawhar/legion", []string{"api", "--method", "PATCH", "--hostname", "github.com", "repos/sjawhar/legion", "--jq", ".visibility"}},
		{"another argv under the same variable", "sjawhar/legion", []string{"api", "--hostname", "github.com", "repos/sjawhar/legion", "--jq", ".name"}},
		{"a variable naming no repository", "sjawhar/legion/pulls", []string{"api", "--hostname", "github.com", "repos/sjawhar/legion/pulls", "--jq", ".visibility"}},
		{"the GraphQL read of another repository under the variable", "sjawhar/legion", leakguard.VisibilityGraphQLArgs("sjawhar/other")},
		{"another GraphQL query under the variable", "sjawhar/legion", graphQLOf("query($owner: String!, $name: String!) { repository(owner: $owner, name: $name) { description } }")},
		{"a GraphQL mutation under the variable", "sjawhar/legion", graphQLOf(inventedMutation)},
	} {
		t.Run("checked: "+tc.name, func(t *testing.T) {
			code, stdout, stderr, ghRan, checked := call(t, ghCheckRefuses, "", map[string]string{leakguard.VisibilityReadVar: tc.slug}, tc.args...)
			if code != 2 || !strings.Contains(stderr, "LEAK CHECK: refusing") {
				t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q; want exit 2 and the guard's refusal", tc.args, code, stdout, stderr)
			}
			if checked == "" || ranGh(ghRan) {
				t.Errorf("the check recorded %q and gh %q; want the call checked and gh not run", checked, ghRan)
			}
		})
	}
}

func TestGhRefusalShowsMatch(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, leakguardtest.WriteRules(t, t.TempDir()))
	const line = "the runner answers at " + leakguardtest.RulesHost + " today"
	body := filepath.Join(t.TempDir(), "body.md")
	if err := os.WriteFile(body, []byte("a first line of no interest\n"+line+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"pr", "create", "-R", "acme/widgets", "--title", "a title of no interest", "--body-file", body}
	got := run(t, ghCheckAt(t, ghCheckPasses), "", args...)
	want := "legion gh: LEAK CHECK: refusing the gh call: the deployment's private-name rules match it\n" +
		"  " + leakguardtest.ReportLine(body, leakguardtest.RulesHostClass, leakguardtest.RulesHost+" ", 2, line) + "\n"
	if got.code != 2 || got.stderr != want {
		t.Errorf("legion gh %q = exit %d, stderr %q; want exit 2 and %q", args, got.code, got.stderr, want)
	}
	if want := ghGuardRun(args); got.checked != want {
		t.Errorf("the shared check recorded %q, want its one run of the call, %q", got.checked, want)
	}
	if want := "visibility " + strings.Join(leakguard.VisibilityReadWithHeadersArgs("acme/widgets"), " ") + "\n"; got.gh != want {
		t.Errorf("gh recorded %q, want the guard's visibility read alone, %q", got.gh, want)
	}
}

func TestLegionGhHandsTheGuardTheOptionThatNamedStandardInput(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, leakguardtest.WriteRules(t, t.TempDir()))
	const body = `{"title":"` + leakguardtest.PairName + `","body":"` + leakguardtest.PairWord + `"}`
	args := []string{"api", "repos/acme/widgets/pulls", "--method", "POST", "--input", "-"}
	got := run(t, ghCheckAt(t, ghCheckReading(0)), body, args...)
	if got.code != 7 || got.stderr != "" {
		t.Errorf("legion gh %q with a JSON body = exit %d, stderr %q; want gh's own 7 and nothing printed", args, got.code, got.stderr)
	}
	if want := "gh " + strings.Join(args, " ") + "\n" + ghRigEnv + "stdin " + body + "\n"; !strings.HasSuffix(got.gh, want) {
		t.Errorf("gh recorded %q, want the call with the input the guard read, %q", got.gh, want)
	}
	args = []string{"pr", "create", "-R", "acme/widgets", "--title", "a title of no interest", "--body-file", "-"}
	got = run(t, ghCheckAt(t, ghCheckReading(0)), body, args...)
	if want := "the gh call's standard input: " + leakguardtest.PairClass + ": matched "; got.code != 2 || !strings.Contains(got.stderr, want) {
		t.Errorf("legion gh %q with the same text = exit %d, stderr %q; want exit 2 and a line holding %q", args, got.code, got.stderr, want)
	}
	if strings.Contains("\n"+got.gh, "\ngh ") {
		t.Errorf("gh ran a call the guard refused: %q", got.gh)
	}
}

func TestLegionGhReadsAWorkflowRunsJSONInputsOneFieldAtATime(t *testing.T) {
	t.Parallel()
	run := ghGuardRig(t, leakguardtest.WriteRules(t, t.TempDir()))
	args := []string{"workflow", "run", "triage.yml", "-R", "acme/widgets", "--json"}
	const apart = `{"name":"` + leakguardtest.PairName + `","greeting":"` + leakguardtest.PairWord + `"}`
	got := run(t, ghCheckAt(t, ghCheckReading(0)), apart, args...)
	if got.code != 7 || got.stderr != "" {
		t.Errorf("legion gh %q with two inputs = exit %d, stderr %q; want gh's own 7 and nothing printed", args, got.code, got.stderr)
	}
	if want := "gh " + strings.Join(args, " ") + "\n" + ghRigEnv + "stdin " + apart + "\n"; !strings.HasSuffix(got.gh, want) {
		t.Errorf("gh recorded %q, want the call with the input the guard read, %q", got.gh, want)
	}
	const together = `{"name":"the ` + leakguardtest.PairName + ` and the ` + leakguardtest.PairWord + `","greeting":"hello"}`
	got = run(t, ghCheckAt(t, ghCheckReading(0)), together, args...)
	if want := "the gh call's standard input, JSON .name: " + leakguardtest.PairClass + ": matched "; got.code != 2 || !strings.Contains(got.stderr, want) {
		t.Errorf("legion gh %q with one input holding both = exit %d, stderr %q; want exit 2 and a line holding %q", args, got.code, got.stderr, want)
	}
	if strings.Contains("\n"+got.gh, "\ngh ") {
		t.Errorf("gh ran a call the guard refused: %q", got.gh)
	}
}

func graphQLOf(query string) []string {
	return []string{"api", "--hostname", "github.com", "graphql", "--include", "-f", "query=" + query, "-f", "owner=sjawhar", "-f", "name=legion"}
}

const inventedMutation = "mutation($owner: String!, $name: String!) { createIssue(input: {repositoryId: $owner, title: $name}) { issue { id } } }"

func TestGhVisibilityReadLetsThroughOnlyTheExactReads(t *testing.T) {
	t.Parallel()
	const slug = "sjawhar/legion"
	env := map[string]string{leakguard.VisibilityReadVar: slug}
	graphql := leakguard.VisibilityGraphQLArgs(slug)
	repositoryOf := func(matches func([]string, map[string]string) (ghrepo.Repository, bool)) func([]string, map[string]string) (string, bool) {
		return func(argv []string, env map[string]string) (string, bool) {
			repo, ok := matches(argv, env)
			return repo.StringOrEmpty(), ok
		}
	}
	matchers := []struct {
		name  string
		takes func([]string, map[string]string) (string, bool)
	}{
		{"ghRateLimitRead", func(argv []string, _ map[string]string) (string, bool) { return "", ghRateLimitRead(argv) }},
		{"ghVisibilityRead", repositoryOf(ghVisibilityRead)},
		{"sharedCheckVisibilityRead", repositoryOf(sharedCheckVisibilityRead)},
		{"sharedCheckParentLookup", repositoryOf(sharedCheckParentLookup)},
	}
	for _, tc := range []struct {
		name                string
		argv                []string
		env                 map[string]string
		takenBy, repository string
	}{
		{"the rate-limit read", []string{"api", "rate_limit"}, map[string]string{}, "ghRateLimitRead", ""},
		{"the shared check's callback", leakguard.VisibilityReadArgs(slug), env, "sharedCheckVisibilityRead", slug},
		{"the guard's REST read", leakguard.VisibilityReadWithHeadersArgs(slug), env, "ghVisibilityRead", slug},
		{"the guard's GraphQL read", graphql, env, "ghVisibilityRead", slug},
		{"the shared check's parent lookup", leakguard.ParentLookupArgs(slug), map[string]string{"GH_HOST": "github.com"}, "sharedCheckParentLookup", slug},
		{"the callback with no variable", leakguard.VisibilityReadArgs(slug), map[string]string{}, "", ""},
		{"the callback of another repository", leakguard.VisibilityReadArgs("sjawhar/other"), env, "", ""},
		{
			"the callback under a variable naming no repository",
			leakguard.VisibilityReadArgs("sjawhar/legion/pulls"),
			map[string]string{leakguard.VisibilityReadVar: "sjawhar/legion/pulls"},
			"", "",
		},
		{"the GraphQL read of another repository", leakguard.VisibilityGraphQLArgs("sjawhar/other"), env, "", ""},
		{"another GraphQL query", graphQLOf("{viewer{login}}"), env, "", ""},
		{"a GraphQL mutation", graphQLOf(inventedMutation), env, "", ""},
		{"the GraphQL read with a field added", append(slices.Clone(graphql), "-f", "extra=1"), env, "", ""},
		{"the GraphQL read with no variable", graphql, map[string]string{}, "", ""},
		{
			"the GraphQL read under a variable naming no repository",
			leakguard.VisibilityGraphQLArgs("sjawhar/legion/pulls"),
			map[string]string{leakguard.VisibilityReadVar: "sjawhar/legion/pulls"},
			"", "",
		},
		{
			"the parent lookup under the visibility read's variable",
			leakguard.ParentLookupArgs(slug),
			map[string]string{"GH_HOST": "github.com", leakguard.VisibilityReadVar: slug},
			"", "",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, matcher := range matchers {
				repository, got := matcher.takes(tc.argv, tc.env)
				if want := matcher.name == tc.takenBy; got != want {
					t.Errorf("%s(%q, %v) = %v, want %v", matcher.name, tc.argv, tc.env, got, want)
				}
				if got && repository != tc.repository {
					t.Errorf("%s(%q) read the repository %q, want %q", matcher.name, tc.argv, repository, tc.repository)
				}
			}
		})
	}
}

func TestSharedCheckParentLookupTakesOnlyTheExactLookup(t *testing.T) {
	t.Parallel()
	const slug = "acme/widgets"
	exact := leakguard.ParentLookupArgs(slug)
	jq := exact[5]
	host := map[string]string{"GH_HOST": "github.com"}
	replaced := func(at int, word string) []string {
		argv := slices.Clone(exact)
		argv[at] = word
		return argv
	}
	type row struct {
		name string
		argv []string
		env  map[string]string
		want string
	}
	rows := []row{
		{"the exact lookup", exact, host, slug},
		{"the exact lookup of a managed user's repository", leakguard.ParentLookupArgs("mona-cat_octo/widgets"), host, "mona-cat_octo/widgets"},
		{"another command", replaced(0, "repo"), host, ""},
		{"another option before the host", replaced(1, "--host"), host, ""},
		{"another host", replaced(2, "api.github.com"), host, ""},
		{"another endpoint", replaced(3, "orgs/acme/widgets"), host, ""},
		{"-q for --jq", replaced(4, "-q"), host, ""},
		{"another jq program", replaced(5, strings.Replace(jq, "@tsv", "@csv", 1)), host, ""},
		{"a word added at the end", append(slices.Clone(exact), "--paginate"), host, ""},
		{"the last word removed", slices.Clone(exact[:5]), host, ""},
		{"--hostname and github.com swapped", []string{"api", "github.com", "--hostname", "repos/" + slug, "--jq", jq}, host, ""},
		{"--jq .fork", replaced(5, ".fork"), host, ""},
		{"the jq program with one space more", replaced(5, strings.Replace(jq, ", ", ",  ", 1)), host, ""},
		{"the endpoint /repos/acme/widgets", replaced(3, "/repos/acme/widgets"), host, ""},
		{"the endpoint repos/acme/widgets/", replaced(3, "repos/acme/widgets/"), host, ""},
		{"the endpoint repos/acme/widgets/pulls", replaced(3, "repos/acme/widgets/pulls"), host, ""},
		{"the endpoint repos/acme", replaced(3, "repos/acme"), host, ""},
		{"the endpoint repos/acme/widgets?x=1", replaced(3, "repos/acme/widgets?x=1"), host, ""},
		{"the endpoint repos/acme/..", replaced(3, "repos/acme/.."), host, ""},
		{"the endpoint repos/acme/widgets.git", replaced(3, "repos/acme/widgets.git"), host, ""},
		{"no GH_HOST", exact, map[string]string{}, ""},
		{"an empty GH_HOST", exact, map[string]string{"GH_HOST": ""}, ""},
		{"GH_HOST=GitHub.com", exact, map[string]string{"GH_HOST": "GitHub.com"}, ""},
		{"GH_HOST=api.github.com", exact, map[string]string{"GH_HOST": "api.github.com"}, ""},
	}
	for name, value := range map[string]string{"GH_ENTERPRISE_TOKEN": "ghe_invented", "GITHUB_ENTERPRISE_TOKEN": "ghe_invented", leakguard.VisibilityReadVar: slug} {
		for _, set := range []string{"", value} {
			env := maps.Clone(host)
			env[name] = set
			rows = append(rows, row{fmt.Sprintf("%s=%q", name, set), exact, env, ""})
		}
	}
	for _, tc := range rows {
		t.Run(tc.name, func(t *testing.T) {
			repo, ok := sharedCheckParentLookup(tc.argv, tc.env)
			if ok != (tc.want != "") || repo.StringOrEmpty() != tc.want {
				t.Errorf("sharedCheckParentLookup(%q, %v) = %q, %v; want %q", tc.argv, tc.env, repo.StringOrEmpty(), ok, tc.want)
			}
		})
	}
}

func TestLegionGhRunsTheGuardsVisibilityReadsWithTheRepositorysOrTheCallersToken(t *testing.T) {
	t.Parallel()
	root := pairRoutedBundle(t)
	defaultDir := ghconfig.Dir(root, "cybermonklabs")
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	script := "#!/bin/sh\nprintf '%s|%s|%s|%s\\n' \"$LEGION_GH_ROUTED_DIR\" \"$GH_TOKEN\" \"$GITHUB_TOKEN\" \"$*\" >>\"${GH_STANDIN_RECORD:-/dev/null}\"\n" +
		strings.TrimPrefix(ghStandInPrefix(help), "#!/bin/sh\n") + "exit 0\n"
	if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	wrappers := ghWrapperDir(t)
	for _, tc := range []struct {
		slug, token, dir string
	}{
		{"sjawhar/legion", "", ghconfig.Dir(root, "cybermonklabs")},
		{"sjawhar/legion-smoke", "", ghconfig.Dir(root, "sjawhar")},
		{"sjawhar/legion", "GH_TOKEN", defaultDir},
		{"octo/elsewhere", "GITHUB_TOKEN", defaultDir},
	} {
		for _, read := range []struct {
			name string
			args []string
		}{
			{"REST", leakguard.VisibilityReadWithHeadersArgs(tc.slug)},
			{"GraphQL", leakguard.VisibilityGraphQLArgs(tc.slug)},
		} {
			t.Run(read.name+" "+tc.slug+" "+tc.token, func(t *testing.T) {
				record := filepath.Join(t.TempDir(), "gh")
				env := map[string]string{
					"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
					"PATH": wrappers + ":" + os.Getenv("PATH"), "GH_STANDIN_RECORD": record,
					leakguard.VisibilityReadVar: tc.slug,
				}
				tokens := map[string]string{"GH_TOKEN": "", "GITHUB_TOKEN": ""}
				if tc.token != "" {
					env[tc.token], tokens[tc.token] = "ghs_caller", "ghs_caller"
				}
				code, stdout, stderr := legionGh(t, env, read.args...)
				if code != 0 || stdout != "public\n" {
					t.Fatalf("legion gh %q = exit %d, stdout %q, stderr %q; want exit 0 and gh's answer", read.args, code, stdout, stderr)
				}
				if want := tc.dir + "|" + tokens["GH_TOKEN"] + "|" + tokens["GITHUB_TOKEN"] + "|" + strings.Join(read.args, " ") + "\n"; !strings.Contains(readRecord(t, record), want) {
					t.Errorf("gh recorded\n%s\nwant the read run with %s:\n%s", readRecord(t, record), tc.dir, want)
				}
			})
		}
	}
}

func TestLegionGhRefusesTheGuardsVisibilityReadForAnUnheldOwnerWithoutACallerToken(t *testing.T) {
	t.Parallel()
	root := pairRoutedBundle(t)
	defaultDir := ghconfig.Dir(root, "cybermonklabs")
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	if err := execfile.Write(stub, []byte(ghStandInPrefix(help)+"exit 0\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	wrappers := ghWrapperDir(t)
	const slug = "octo/elsewhere"
	for _, read := range []struct {
		name string
		args []string
	}{
		{"REST", leakguard.VisibilityReadWithHeadersArgs(slug)},
		{"GraphQL", leakguard.VisibilityGraphQLArgs(slug)},
	} {
		t.Run(read.name, func(t *testing.T) {
			env := map[string]string{
				"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
				"PATH": wrappers + ":" + os.Getenv("PATH"), leakguard.VisibilityReadVar: slug,
			}
			code, stdout, stderr := legionGh(t, env, read.args...)
			const refusal = `the role's GitHub App is not installed on "octo"`
			if code != 2 || stdout != "" || !strings.Contains(stderr, refusal) {
				t.Errorf("legion gh %q with no caller token = exit %d, stdout %q, stderr %q; want exit 2 and %s", read.args, code, stdout, stderr, refusal)
			}
		})
	}
}

func TestLegionGhAnswersTheSharedChecksVisibilityRead(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	wrappers := ghWrapperDir(t)
	const slug = "sjawhar/legion"
	rest := func(visibility string) string {
		return "printf '%s\\r\\n' 'HTTP/2.0 200 OK' 'X-Ratelimit-Remaining: 4999' ''\nprintf '%s\\n' " + visibility + "\nexit 0\n"
	}
	restSpent := fmt.Sprintf("printf '%%s\\r\\n' 'HTTP/2.0 403 Forbidden' 'X-Ratelimit-Remaining: 0' 'X-Ratelimit-Reset: %d' ''\n", time.Now().Add(30*time.Minute).Unix()) +
		`printf '%s\n' '{"message":"API rate limit exceeded for installation ID 1."}'` + "\n" +
		"echo 'gh: API rate limit exceeded for installation ID 1. (HTTP 403)' >&2\nexit 1\n"
	restFails := "printf '%s\\r\\n' 'HTTP/2.0 500 Internal Server Error' ''\nprintf '%s\\n' '{\"message\":\"invented\"}'\nexit 1\n"
	graphQL := func(body string, exit int) string {
		return "echo graphql >> \"$GH_STANDIN_RECORD\"\n" +
			"printf '%s\\r\\n' 'HTTP/2.0 200 OK' 'X-Ratelimit-Remaining: 12221' ''\n" +
			"printf '%s' '" + body + "'\n" + fmt.Sprintf("exit %d\n", exit)
	}
	answers := func(visibility string) string {
		return graphQL(`{"data":{"repository":{"nameWithOwner":"`+slug+`","visibility":"`+visibility+`"}}}`, 0)
	}
	graphQLLimited := graphQL(`{"errors":[{"type":"RATE_LIMITED","message":"API rate limit already exceeded"}]}`, 1)
	graphQLNotFound := graphQL(`{"data":{"repository":null},"errors":[{"type":"NOT_FOUND","message":"Could not resolve to a Repository"}]}`, 1)
	lists := "printf '%s\\tHEAD\\n' " + strings.Repeat("1", 40) + "\nexit 0\n"
	refused := "echo 'fatal: could not read Username for '\\''https://github.com'\\'': terminal prompts disabled' >&2\nexit 128\n"
	tlsTimeout := "echo 'Get \"https://api.github.com/repos/" + slug + "\": net/http: TLS handshake timeout' >&2\nexit 1\n"
	curlAnswers := func(visibility string) string {
		return "printf '%s\\r\\n' 'HTTP/2 200' ''\nprintf '%s\\n' '{\"visibility\":\"" + visibility + "\"}'\nexit 0\n"
	}
	curlUnreached := "echo 'curl: (7) Failed to connect to api.github.com port 443 after 0 ms: Could not connect to server' >&2\nexit 7\n"
	keptFiles := func(t *testing.T, state string) map[string]string {
		t.Helper()
		dir := filepath.Join(state, "legion-gh", "visibility")
		entries, err := os.ReadDir(dir)
		if errors.Is(err, os.ErrNotExist) {
			return map[string]string{}
		}
		if err != nil {
			t.Fatal(err)
		}
		files := make(map[string]string, len(entries))
		for _, entry := range entries {
			content, err := os.ReadFile(filepath.Join(dir, entry.Name()))
			if err != nil {
				t.Fatal(err)
			}
			files[entry.Name()] = string(content)
		}
		return files
	}
	keep := func(t *testing.T, state, roleState, base, body string, want leakguard.Visibility) {
		t.Helper()
		dir := filepath.Join(base, "legion-gh", "visibility")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		entry := filepath.Join(dir, fmt.Sprintf("%x.json", sha256.Sum256([]byte(slug))))
		if err := os.WriteFile(entry, []byte(body+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		visibility, err := leakguard.New(leakguard.Options{
			RoleState: roleState,
			Env:       []string{"XDG_STATE_HOME=" + state},
			Visibility: func(context.Context, string) (leakguard.Visibility, error) {
				return "", errors.New("the kept " + string(want) + " answer was not read")
			},
		}).Visibility(context.Background(), slug)
		if err != nil || visibility != want {
			t.Fatalf("the guard's own Visibility answered %q, %v from the kept %s entry; want the kept %s", visibility, err, want, want)
		}
	}
	for _, tc := range []struct {
		name          string
		slug          string
		rest, graphql string
		git           string
		curl          string
		kept          bool
		keptPrivate   bool
		want          string
		reads         string
	}{
		{name: "REST answers public", rest: rest("public"), want: "public\n", reads: "rest\n"},
		{name: "REST answers private", rest: rest("private"), want: "private\n", reads: "rest\n"},
		{name: "a kept public, and REST answers private", kept: true, rest: rest("private"), want: "private\n", reads: "rest\n"},
		{name: "a kept private inside the bound, and REST answers public", keptPrivate: true, rest: rest("public"), want: "public\n", reads: "rest\n"},
		{
			name: "a kept public, and REST is limited and GraphQL answers private", kept: true,
			rest: restSpent, graphql: answers("PRIVATE"), want: "private\n", reads: "rest\ngraphql\n",
		},
		{name: "REST is limited and GraphQL answers public", rest: restSpent, graphql: answers("PUBLIC"), want: "public\n", reads: "rest\ngraphql\n"},
		{name: "REST is limited and GraphQL answers private", rest: restSpent, graphql: answers("PRIVATE"), want: "private\n", reads: "rest\ngraphql\n"},
		{name: "REST is limited and GraphQL answers internal", rest: restSpent, graphql: answers("INTERNAL"), want: "internal\n", reads: "rest\ngraphql\n"},
		{name: "REST and GraphQL are limited and ls-remote answers", rest: restSpent, graphql: graphQLLimited, git: lists, want: "public\n", reads: "rest\ngraphql\ngit\n"},
		{name: "REST and GraphQL are limited and ls-remote is refused", rest: restSpent, graphql: graphQLLimited, git: refused, reads: "rest\ngraphql\ngit\n"},
		{name: "REST is limited and GraphQL could not resolve the repository", rest: restSpent, graphql: graphQLNotFound, git: lists, reads: "rest\ngraphql\n"},
		{name: "REST fails another way", rest: restFails, graphql: answers("PRIVATE"), git: lists, reads: "rest\n"},
		{name: "gh cannot finish its TLS handshake and curl answers private", rest: tlsTimeout, curl: curlAnswers("private"), git: lists, want: "private\n", reads: "rest\ncurl\n"},
		{name: "gh and curl cannot reach GitHub and ls-remote answers", rest: tlsTimeout, git: lists, want: "public\n", reads: "rest\ncurl\ngit\n"},
		{name: "an unserved owner's repository ls-remote lists", slug: "other-owner/invented-repo", rest: rest("private"), git: lists, want: "public\n", reads: "git\n"},
		{name: "an unserved owner's repository GitHub asks ls-remote a credential for", slug: "other-owner/invented-repo", rest: rest("private"), git: refused, reads: "git\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := cmp.Or(tc.slug, slug)
			bin, record, state, roleState := t.TempDir(), filepath.Join(t.TempDir(), "reads"), t.TempDir(), t.TempDir()
			if tc.kept {
				keep(t, state, roleState, state, `{"visibility":"public"}`, leakguard.Public)
			}
			if tc.keptPrivate {
				keep(t, state, roleState, roleState, fmt.Sprintf(`{"visibility":"private","read_at":%q}`, time.Now().UTC().Format(time.RFC3339Nano)), leakguard.Private)
			}
			kept, keptRole := keptFiles(t, state), keptFiles(t, roleState)
			stub := filepath.Join(bin, "real-gh")
			script := "#!/bin/sh\nfor last; do :; done\n" +
				"if [ \"$last\" = --help ]; then\n" +
				"  path=$(printf '%s ' \"$@\" | sed -e 's/--help $//' -e 's/ $//' -e 's/ /_/g')\n" +
				"  exec cat " + shellprefix.Literal(help) + "/\"${path:-gh}\".txt\nfi\n" +
				"if [ \"$4\" = graphql ]; then\n  :\n" + tc.graphql + "fi\n" +
				"echo rest >> \"$GH_STANDIN_RECORD\"\n" + tc.rest
			if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := execfile.Write(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho git >> \"$GH_STANDIN_RECORD\"\n"+tc.git), 0o700); err != nil {
				t.Fatal(err)
			}
			curl := filepath.Join(t.TempDir(), "curl")
			if err := execfile.Write(curl, []byte("#!/bin/sh\ncat >/dev/null\necho curl >> "+shellprefix.Literal(record)+"\n"+cmp.Or(tc.curl, curlUnreached)), 0o700); err != nil {
				t.Fatal(err)
			}
			code, stdout, stderr := legionGh(t, map[string]string{
				"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
				"PATH": wrappers + ":" + bin + ":" + os.Getenv("PATH"), "GH_STANDIN_RECORD": record,
				"XDG_STATE_HOME": state, testRoleStateEnv: roleState, leakguard.VisibilityReadVar: repo, testCurlEnv: curl,
			}, leakguard.VisibilityReadArgs(repo)...)
			switch {
			case tc.want != "" && (code != 0 || stdout != tc.want):
				t.Errorf("legion gh = exit %d, stdout %q, stderr %q; want exit 0 and %q", code, stdout, stderr, tc.want)
			case tc.want == "" && (code != 1 || stdout != ""):
				t.Errorf("legion gh = exit %d, stdout %q, stderr %q; want exit 1 and nothing on standard output", code, stdout, stderr)
			}
			if got := readRecord(t, record); got != tc.reads {
				t.Errorf("the stand-ins recorded the reads %q, want %q", got, tc.reads)
			}
			if got := keptFiles(t, state); !maps.Equal(got, kept) {
				t.Errorf("the guard's kept answers under XDG_STATE_HOME are %q after the read, want %q: the read keeps none", got, kept)
			}
			if got := keptFiles(t, roleState); !maps.Equal(got, keptRole) {
				t.Errorf("the guard's kept answers under RoleState are %q after the read, want %q: the read keeps none", got, keptRole)
			}
			for _, refusal := range []string{"cannot read the visibility", "nothing is pushed"} {
				if strings.Contains(stdout+stderr, refusal) {
					t.Errorf("legion gh printed the shared check's own refusal %q: stdout %q, stderr %q", refusal, stdout, stderr)
				}
			}
		})
	}
}

func TestLegionGhAnswersTheSharedChecksParentLookup(t *testing.T) {
	t.Parallel()
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	script := ghStandInPrefix(help) +
		"printf 'gh %s\\n' \"$*\" >>\"$GH_STANDIN_RECORD\"\n" +
		"printf 'in routed=%s GH_PAGER=%s GH_TOKEN=%s GITHUB_TOKEN=%s names=%s\\n' \"$LEGION_GH_ROUTED_DIR\" \"${GH_PAGER-unset}\" \"${GH_TOKEN-unset}\" \"${GITHUB_TOKEN-unset}\" " +
		"\"$(env | sed -n 's/^\\([A-Za-z_][A-Za-z0-9_]*\\)=.*/\\1/p' | sort | tr '\\n' ' ')\" >>\"$GH_STANDIN_RECORD\"\n" +
		"if [ -n \"$GH_STANDIN_STDOUT\" ]; then cat \"$GH_STANDIN_STDOUT\"; fi\n" +
		"if [ -n \"$GH_STANDIN_STDERR\" ]; then cat \"$GH_STANDIN_STDERR\" >&2; fi\n" +
		"exit \"${GH_STANDIN_STATUS:-0}\"\n"
	if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	check := ghCheckAt(t, ghCheckPasses)
	manifest := ghManifestOf(t, check)
	rules := leakguardtest.WriteRules(t, t.TempDir())
	pane := func(root, configDir string) map[string]string {
		return map[string]string{
			"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": configDir, "LEGION_GH_OWNERS_DIR": root,
			"PUBLIC_LEAK_CHECK": check, leakguard.CheckerVar: manifest, testProvenCheckEnv: ghProvenProgramSHA256,
			leakguard.RulesFileVar: rules, "GH_HOST": "github.com",
		}
	}
	type lookupRun struct {
		code                        int
		stdout, stderr, record, log string
	}
	run := func(t *testing.T, env map[string]string, args []string, stdout, stderr string, status int) lookupRun {
		t.Helper()
		dir := t.TempDir()
		record, state := filepath.Join(dir, "record"), filepath.Join(dir, "state")
		out, errOut := filepath.Join(dir, "stdout"), filepath.Join(dir, "stderr")
		for path, text := range map[string]string{out: stdout, errOut: stderr} {
			if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		env = maps.Clone(env)
		maps.Copy(env, map[string]string{
			"GH_STANDIN_RECORD": record, "LEAK_CHECK_RECORD": record, "XDG_STATE_HOME": state,
			"GH_STANDIN_STDOUT": out, "GH_STANDIN_STDERR": errOut, "GH_STANDIN_STATUS": strconv.Itoa(status),
		})
		code, gotOut, gotErr := legionGh(t, env, args...)
		return lookupRun{code, gotOut, gotErr, readRecord(t, record), readRecord(t, filepath.Join(state, "legion-gh", "calls.log"))}
	}
	linesOf := func(record, prefix string) []string {
		var lines []string
		for line := range strings.SplitSeq(record, "\n") {
			if rest, ok := strings.CutPrefix(line, prefix); ok {
				lines = append(lines, rest)
			}
		}
		return lines
	}
	const noTokens = "GH_TOKEN=unset GITHUB_TOKEN=unset"
	answered := func(t *testing.T, got lookupRun, args []string, dir, tokens string) {
		t.Helper()
		if checked := linesOf(got.record, "checked "); len(checked) != 0 {
			t.Errorf("the stand-in check recorded a run for the lookup, %q: legion gh guarded the lookup rather than answering it", checked)
		}
		if reads := linesOf(got.record, "visibility "); len(reads) != 0 {
			t.Errorf("gh was asked the visibility %q for the lookup; want no read", reads)
		}
		if calls := linesOf(got.record, "gh "); !slices.Equal(calls, []string{strings.Join(args, " ")}) {
			t.Errorf("gh ran %q, want the lookup %q once", calls, strings.Join(args, " "))
		}
		for _, in := range linesOf(got.record, "in ") {
			setting, names, _ := strings.Cut(in, " names=")
			if want := "routed=" + dir + " GH_PAGER=cat " + tokens; setting != want {
				t.Errorf("gh ran the lookup with %q, want %q", setting, want)
			}
			for _, name := range []string{"GH_HOST", "GH_DEBUG"} {
				if slices.Contains(strings.Fields(names), name) {
					t.Errorf("gh ran the lookup with %s in its environment, whose names are %s", name, names)
				}
			}
		}
		if got.log != "" {
			t.Errorf("the call log reads %q after the lookup, want no line", got.log)
		}
	}
	guarded := func(t *testing.T, got lookupRun, args []string) {
		t.Helper()
		var ran []string
		for line := range strings.SplitSeq(strings.TrimSuffix(got.record, "\n"), "\n") {
			if !strings.HasPrefix(line, "in ") {
				ran = append(ran, line)
			}
		}
		want := []string{
			strings.TrimSuffix(ghGuardRun(args), "\n"),
			"visibility " + strings.Join(leakguard.VisibilityReadWithHeadersArgs("acme/widgets"), " "),
			"gh " + strings.Join(args, " "),
		}
		if got.code != 0 || !slices.Equal(ran, want) {
			t.Errorf("legion gh %q = exit %d, stderr %q, and the stand-ins recorded\n%q\nwant exit 0 and\n%q", args, got.code, got.stderr, ran, want)
		}
	}
	refusedBeforeGh := func(t *testing.T, got lookupRun, args []string, code int, refusal string) {
		t.Helper()
		if got.code != code || got.stdout != "" || !strings.Contains(got.stderr, refusal) {
			t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q; want exit %d, nothing on standard output and %q", args, got.code, got.stdout, got.stderr, code, refusal)
		}
		if calls := linesOf(got.record, "gh "); len(calls) != 0 {
			t.Errorf("gh ran %q after the refusal, want no call", calls)
		}
	}

	root, defaultDir := gitCredentialBundle(t)
	const named, slug = "acme/" + leakguardtest.Word, "acme/widgets"
	lookup, nearLookup := leakguard.ParentLookupArgs(named), leakguard.ParentLookupArgs(slug)
	fork, namedFork := slices.Clone(nearLookup), slices.Clone(lookup)
	fork[5], namedFork[5] = ".fork", ".fork"
	const answer = named + "\ttrue\tupstream/widgets\tpublic\n"

	t.Run("the exact lookup", func(t *testing.T) {
		got := run(t, pane(root, defaultDir), lookup, answer, "", 0)
		if got.code != 0 || got.stdout != answer || got.stderr != "" {
			t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q; want exit 0, gh's %q and nothing on standard error", lookup, got.code, got.stdout, got.stderr, answer)
		}
		answered(t, got, lookup, defaultDir, noTokens)
	})

	for _, tc := range []struct {
		name, stdout, stderr string
		status               int
	}{
		{"fields all empty", "\t\t\t\n", "", 0},
		{"two lines", answer + "acme/widgets\tfalse\t\t\n", "", 0},
		{"no final newline", strings.TrimSuffix(answer, "\n"), "", 0},
		{"exit 4 with text on both streams", "a partial line\n", "gh: Not Found (HTTP 404)\n", 4},
	} {
		t.Run("gh's output passes: "+tc.name, func(t *testing.T) {
			got := run(t, pane(root, defaultDir), lookup, tc.stdout, tc.stderr, tc.status)
			if got.code != tc.status || got.stdout != tc.stdout || got.stderr != tc.stderr {
				t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q; want gh's own exit %d, stdout %q and stderr %q", lookup, got.code, got.stdout, got.stderr, tc.status, tc.stdout, tc.stderr)
			}
			answered(t, got, lookup, defaultDir, noTokens)
		})
	}

	t.Run("a configured check that cannot run", func(t *testing.T) {
		another := strings.Repeat("0", 64)
		env := pane(root, defaultDir)
		env[leakguard.CheckerVar] = another
		got := run(t, env, lookup, answer, "", 0)
		if got.code != 0 || got.stdout != answer {
			t.Errorf("legion gh %q under a check that cannot run = exit %d, stdout %q, stderr %q; want exit 0 and gh's %q", lookup, got.code, got.stdout, got.stderr, answer)
		}
		answered(t, got, lookup, defaultDir, noTokens)
		refusedBeforeGh(t, run(t, env, fork, "", "", 0), fork, 2, "LEAK CHECK SETUP ERROR")
	})

	pairRoot := pairRoutedBundle(t)
	pairDefault := ghconfig.Dir(pairRoot, "cybermonklabs")
	for _, tc := range []struct {
		name, root, configDir, slug, dir string
	}{
		{"an owner the bundle serves", root, defaultDir, "sjawhar/legion", ghconfig.Dir(root, "sjawhar")},
		{"the repository a configured rename moved", pairRoot, pairDefault, "sjawhar/legion", ghconfig.Dir(pairRoot, "cybermonklabs")},
		{"a sibling the rename did not move", pairRoot, pairDefault, "sjawhar/legion-smoke", ghconfig.Dir(pairRoot, "sjawhar")},
	} {
		t.Run("routed: "+tc.name, func(t *testing.T) {
			args := leakguard.ParentLookupArgs(tc.slug)
			got := run(t, pane(tc.root, tc.configDir), args, answer, "", 0)
			if got.code != 0 || got.stdout != answer {
				t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q; want exit 0 and gh's %q", args, got.code, got.stdout, got.stderr, answer)
			}
			answered(t, got, args, tc.dir, noTokens)
		})
	}
	unheld := leakguard.ParentLookupArgs("octo/" + leakguardtest.Word)
	t.Run("routed: an owner the bundle holds no directory for", func(t *testing.T) {
		got := run(t, pane(root, defaultDir), unheld, answer, "", 0)
		refusedBeforeGh(t, got, unheld, 1, `the role's GitHub App is not installed on "octo"`)
		if checked := linesOf(got.record, "checked "); len(checked) != 0 {
			t.Errorf("the stand-in check recorded a run for the lookup, %q; want none", checked)
		}
	})
	for _, token := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		t.Run("routed: an owner the bundle holds no directory for, under "+token, func(t *testing.T) {
			env := pane(root, defaultDir)
			env[token] = "ghs_caller"
			tokens := map[string]string{"GH_TOKEN": "unset", "GITHUB_TOKEN": "unset"}
			tokens[token] = "ghs_caller"
			got := run(t, env, unheld, answer, "", 0)
			if got.code != 0 || got.stdout != answer {
				t.Errorf("legion gh %q under %s = exit %d, stdout %q, stderr %q; want exit 0 and gh's %q", unheld, token, got.code, got.stdout, got.stderr, answer)
			}
			answered(t, got, unheld, defaultDir, "GH_TOKEN="+tokens["GH_TOKEN"]+" GITHUB_TOKEN="+tokens["GITHUB_TOKEN"])
		})
	}

	type nearMiss struct {
		name  string
		args  []string
		set   map[string]string
		unset string
	}
	nearMisses := []nearMiss{
		{name: "--jq .fork", args: fork},
		{name: "no GH_HOST", args: nearLookup, unset: "GH_HOST"},
	}
	for _, name := range []string{"GH_ENTERPRISE_TOKEN", "GITHUB_ENTERPRISE_TOKEN", leakguard.VisibilityReadVar} {
		value := "ghe_invented"
		if name == leakguard.VisibilityReadVar {
			value = slug
		}
		for _, set := range []string{"", value} {
			nearMisses = append(nearMisses, nearMiss{name: fmt.Sprintf("%s=%q", name, set), args: nearLookup, set: map[string]string{name: set}})
		}
	}
	for _, tc := range nearMisses {
		t.Run("a near miss: "+tc.name, func(t *testing.T) {
			env := pane(root, defaultDir)
			maps.Copy(env, tc.set)
			delete(env, tc.unset)
			guarded(t, run(t, env, tc.args, "", "", 0), tc.args)
		})
	}
	t.Run("a near miss: --jq .fork of a name the fixture rules match", func(t *testing.T) {
		got := run(t, pane(root, defaultDir), namedFork, "", "", 0)
		refusedBeforeGh(t, got, namedFork, 2, "the deployment's private-name rules match it")
		if !strings.Contains(got.stderr, leakguardtest.WordClass) {
			t.Errorf("legion gh %q printed %q, want the refusal naming the rule %q", namedFork, got.stderr, leakguardtest.WordClass)
		}
		if checked, want := linesOf(got.record, "checked "), strings.TrimPrefix(strings.TrimSuffix(ghGuardRun(namedFork), "\n"), "checked "); !slices.Equal(checked, []string{want}) {
			t.Errorf("the stand-in check recorded %q, want its one run of the call, %q", checked, want)
		}
	})
	for _, tc := range []struct {
		name, refusal string
		args          []string
		host          string
	}{
		{"GH_HOST=api.github.com", "GH_HOST names another host than github.com", nearLookup, "api.github.com"},
		{"an owner that is no GitHub login", "an owner that is not a GitHub login", leakguard.ParentLookupArgs("-acme/widgets"), "github.com"},
	} {
		t.Run("a near miss: "+tc.name, func(t *testing.T) {
			env := pane(root, defaultDir)
			env["GH_HOST"] = tc.host
			got := run(t, env, tc.args, "", "", 0)
			refusedBeforeGh(t, got, tc.args, 2, tc.refusal)
			if checked := linesOf(got.record, "checked "); len(checked) != 0 {
				t.Errorf("the stand-in check recorded %q, want no run: ghroute.TargetOf refuses the call before the guard", checked)
			}
		})
	}
}

func TestLegionGhKeepsVisibilityAndLogsCalls(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, visibility := range []string{"public", "private"} {
		t.Run(visibility, func(t *testing.T) {
			state, roleState := t.TempDir(), t.TempDir()
			record := filepath.Join(t.TempDir(), "gh")
			stub := filepath.Join(t.TempDir(), "gh")
			if err := execfile.Write(stub, []byte(ghStandInPrefix(help)+"exit 0\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			env := map[string]string{
				"GH_CONFIG_DIR":         defaultDir,
				"GH_STANDIN_RECORD":     record,
				"GH_STANDIN_VISIBILITY": visibility,
				"LEGION_GH_OWNERS_DIR":  root,
				"LEGION_GH_PATH":        stub,
				"LEGION_ISSUE":          "issue-9",
				"LEGION_ROLE":           "tester",
				"PUBLIC_LEAK_CHECK":     leakguardtest.Write(t, t.TempDir(), ghCheckPasses),
				leakguard.RulesFileVar:  leakguardtest.WriteRules(t, t.TempDir()),
				"XDG_STATE_HOME":        state,
				testRoleStateEnv:        roleState,
			}
			args := []string{"pr", "create", "-R", "acme/widgets", "--title", "argument text must not be logged"}
			for range 2 {
				if code, _, stderr := legionGhIn(t, t.TempDir(), env, "", args...); code != 0 {
					t.Fatalf("legion gh %q = exit %d, stderr %q; want success", args, code, stderr)
				}
			}
			if got := strings.Count(readRecord(t, record), "visibility "); got != 1 {
				t.Errorf("the visibility read reached gh %d times, want once", got)
			}
			log, err := os.ReadFile(filepath.Join(state, "legion-gh", "calls.log"))
			if err != nil {
				t.Fatalf("read the call log: %v", err)
			}
			lines := strings.Split(strings.TrimSpace(string(log)), "\n")
			if len(lines) != 2 {
				t.Errorf("the call log has %d lines, want two: %q", len(lines), log)
			}
			for i, line := range lines {
				wants := []string{"tester", "issue-9", "acme/widgets", "pr create", "status=0"}
				if i == 0 {
					wants = append(wants, `visibility="github"`)
				} else {
					wants = append(wants, `visibility="kept"`)
				}
				for _, want := range wants {
					if !strings.Contains(line, want) {
						t.Errorf("the call log line %q does not name %q", line, want)
					}
				}
			}
			if strings.Contains(string(log), "argument text must not be logged") {
				t.Errorf("the call log holds command argument text: %q", log)
			}
			if visibility == "private" {
				if _, err := os.Stat(filepath.Join(state, "legion-gh", "visibility")); !errors.Is(err, os.ErrNotExist) {
					t.Errorf("XDG_STATE_HOME/legion-gh/visibility stat = %v, want not exist for private", err)
				}
				if entries, err := os.ReadDir(filepath.Join(roleState, "legion-gh", "visibility")); err != nil || len(entries) != 1 {
					t.Errorf("RoleState/legion-gh/visibility entries = %v, %v; want 1 private entry", entries, err)
				}
			}
		})
	}
}

func TestTheGhCallLogFallsBackToHomeLocalState(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	env := map[string]string{"HOME": home, "LEGION_ROLE": "tester", "LEGION_ISSUE": "LEGION-43"}

	appendGhCallLog(env, "acme/widgets", "pr create", "github", 0)

	path := filepath.Join(home, ".local", "state", "legion-gh", "calls.log")
	log, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the call log at %s: %v", path, err)
	}
	for _, want := range []string{`role="tester"`, `issue="LEGION-43"`, `repository="acme/widgets"`, `path="pr create"`, `visibility="github"`, "status=0"} {
		if !strings.Contains(string(log), want) {
			t.Errorf("the call log line %q does not name %q", log, want)
		}
	}
}

func TestAppendGhCallLogKeepsConcurrentLinesThatFit(t *testing.T) {
	t.Parallel()
	if repository := os.Getenv("LEGION_TEST_GH_CALL_LOG_REPOSITORY"); repository != "" {
		appendGhCallLog(map[string]string{"XDG_STATE_HOME": os.Getenv("LEGION_TEST_GH_CALL_LOG_STATE")}, repository, "api", "", 0)
		return
	}

	const calls = 128
	state := t.TempDir()
	dir := filepath.Join(state, "legion-gh")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "calls.log")
	if err := os.WriteFile(path, append(bytes.Repeat([]byte{'x'}, ghCallLogBytes), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	errs := make(chan error, calls)
	copies := testwait.Context(t)
	for i := range calls {
		repository := fmt.Sprintf("repo-%03d", i)
		go func() {
			command := exec.CommandContext(copies, os.Args[0], "-test.run=^TestAppendGhCallLogKeepsConcurrentLinesThatFit$")
			command.Env = append(os.Environ(),
				"GOMAXPROCS=1",
				"LEGION_TEST_GH_CALL_LOG_REPOSITORY="+repository,
				"LEGION_TEST_GH_CALL_LOG_STATE="+state,
			)
			errs <- command.Run()
		}()
	}
	for range calls {
		if err := testwait.Receive(t, "a call-log append to end", errs); err != nil {
			t.Error(err)
		}
	}
	if t.Failed() {
		return
	}
	content, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := range calls {
		want := fmt.Sprintf(`repository="repo-%03d"`, i)
		if got := strings.Count(string(content), want); got != 1 {
			t.Errorf("the call log records %q %d times, want once", want, got)
		}
	}
}

func TestLegionGhLetsOnlyTheRateLimitReadBypassTheGuard(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git on this machine")
	}
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	repository := t.TempDir()
	fixture := fixturegit.Isolated(t, t.TempDir())
	for _, args := range [][]string{
		fixturegit.InitWorkTree("", "")[1:],
		{"remote", "add", "origin", "https://github.com/acme/widgets.git"},
	} {
		fixture.Run(repository, append([]string{"git"}, args...)...)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	script := strings.Replace(ghStandInPrefix(help), "  echo \"${GH_STANDIN_VISIBILITY:-public}\"\n  exit 0;;\n", "  echo unavailable >&2\n  exit 1;;\n", 1) + "exit 0\n"
	if !strings.Contains(script, "echo unavailable") {
		t.Fatal("the stand-in's visibility answer was not replaced, so this test would read a visibility")
	}
	if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	root, defaultDir := gitCredentialBundle(t)
	for _, tc := range []struct {
		name      string
		args      []string
		check     string
		wantCode  int
		wantReads int
	}{
		{"the GET, under a check that would refuse it", []string{"api", "rate_limit"}, ghCheckRefuses, 0, 0},
		{"a POST", []string{"api", "rate_limit", "--method", "POST"}, ghCheckRefuses, 2, 0},
		{"another endpoint's GET under a check that refuses it", []string{"api", "user"}, ghCheckRefuses, 2, 0},
		{"another endpoint's GET while the visibility read fails", []string{"api", "repos/acme/widgets/pulls"}, ghCheckPasses, 0, 0},
		{"another endpoint's write while the visibility read fails", []string{"api", "repos/acme/widgets/issues", "--method", "POST"}, ghCheckPasses, 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := filepath.Join(t.TempDir(), "gh")
			check := ghCheckAt(t, tc.check)
			env := map[string]string{
				"GH_CONFIG_DIR":        defaultDir,
				"GH_STANDIN_RECORD":    record,
				"LEGION_GH_OWNERS_DIR": root,
				"LEGION_GH_PATH":       stub,
				"PUBLIC_LEAK_CHECK":    check,
				leakguard.CheckerVar:   ghManifestOf(t, check),
				testProvenCheckEnv:     ghProvenProgramSHA256,
				leakguard.RulesFileVar: leakguardtest.WriteRules(t, t.TempDir()),
			}
			if code, _, stderr := legionGhIn(t, repository, env, "", tc.args...); code != tc.wantCode {
				t.Fatalf("legion gh %q = exit %d, stderr %q; want exit %d", tc.args, code, stderr, tc.wantCode)
			}
			if reads := strings.Count(readRecord(t, record), "visibility "); reads != tc.wantReads {
				t.Errorf("the visibility read reached gh %d times, want %d", reads, tc.wantReads)
			}
		})
	}
}

func TestLegionGhForwardsATerminatingSignalToGh(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name   string
		signal syscall.Signal
		code   int
	}{
		{"SIGTERM", syscall.SIGTERM, 42},
		{"SIGHUP", syscall.SIGHUP, 43},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := t.TempDir()
			ghRecord, running := filepath.Join(records, "gh"), filepath.Join(records, "running")
			stub := filepath.Join(t.TempDir(), "gh")
			script := ghStandInPrefix(help) +
				"trap 'printf \"gh caught TERM\\n\" >>\"$GH_STANDIN_RECORD\"; exit 42' TERM\n" +
				"trap 'printf \"gh caught HUP\\n\" >>\"$GH_STANDIN_RECORD\"; exit 43' HUP\n" +
				": >\"$GH_STANDIN_RUNNING\"\n" +
				"ticks=0\nwhile [ \"$ticks\" -lt 600 ]; do sleep 0.05; ticks=$((ticks+1)); done\n" +
				"printf 'gh caught nothing\\n' >>\"$GH_STANDIN_RECORD\"\nexit 9\n"
			if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			command := legionGhCommand(t, t.TempDir(), map[string]string{
				"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
				"PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes),
				"GH_STANDIN_RECORD": ghRecord, "GH_STANDIN_RUNNING": running,
			}, "pr", "list")
			printed, err := os.Create(filepath.Join(records, "printed"))
			if err != nil {
				t.Fatal(err)
			}
			defer printed.Close()
			command.Stdout, command.Stderr = printed, printed
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the stand-in gh to be running", func() bool {
				_, err := os.Stat(running)
				return err == nil
			})
			if err := command.Process.Signal(tc.signal); err != nil {
				t.Fatal(err)
			}
			waited := command.Wait()
			exit, ok := waited.(*exec.ExitError)
			if !ok {
				t.Fatalf("legion gh under %s = %v, want gh's own status: %s", tc.name, waited, readRecord(t, printed.Name()))
			}
			if exit.ExitCode() != tc.code {
				t.Errorf("legion gh under %s exited %d, want gh's own %d: %s", tc.name, exit.ExitCode(), tc.code, readRecord(t, printed.Name()))
			}
			if want := "gh caught " + strings.TrimPrefix(tc.name, "SIG") + "\n"; !strings.Contains(readRecord(t, ghRecord), want) {
				t.Errorf("gh recorded %q, want %q: the signal never reached it", readRecord(t, ghRecord), want)
			}
		})
	}
}

func TestLegionGhLeavesAnIgnoredHangupIgnoredForGh(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	records := t.TempDir()
	ghRecord, running := filepath.Join(records, "gh"), filepath.Join(records, "running")
	ghProbe, release := filepath.Join(records, "probe"), filepath.Join(records, "release")
	ghPid := filepath.Join(records, "pid")
	t.Run("the probe dies of a hangup at its default", func(t *testing.T) {
		requireProbeDiesAtDefault(t)
	})
	stub := filepath.Join(t.TempDir(), "gh")
	script := ghStandInPrefix(help) +
		"echo $$ >\"$GH_STANDIN_PID.new\" && mv \"$GH_STANDIN_PID.new\" \"$GH_STANDIN_PID\"\n" +
		"sh -c '" + ghHangupProbe + "'; echo $? >\"$GH_STANDIN_PROBE\"\n" +
		"trap 'printf \"gh caught the hangup\\n\" >>\"$GH_STANDIN_RECORD\"; exit 44' HUP\n" +
		": >\"$GH_STANDIN_RUNNING\"\n" +
		"while [ ! -f \"$GH_STANDIN_RELEASE\" ] && kill -0 \"$GH_STANDIN_TEST_PID\" 2>/dev/null; do sleep 0.05; done\n" +
		"printf 'gh survived the hangup\\n' >>\"$GH_STANDIN_RECORD\"\nexit 0\n"
	if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	command := legionGhCommand(t, t.TempDir(), map[string]string{
		"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
		"PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes),
		"GH_STANDIN_RECORD": ghRecord, "GH_STANDIN_RUNNING": running, "GH_STANDIN_RELEASE": release,
		"GH_STANDIN_PROBE": ghProbe, "GH_STANDIN_PID": ghPid, "GH_STANDIN_TEST_PID": strconv.Itoa(os.Getpid()),
	}, "pr", "list")
	command.Args = append([]string{"/bin/sh", "-c", `trap "" HUP; exec "$@"`, "sh"}, command.Args...)
	command.Path = "/bin/sh"
	printed, err := os.Create(filepath.Join(records, "printed"))
	if err != nil {
		t.Fatal(err)
	}
	defer printed.Close()
	command.Stdout, command.Stderr = printed, printed
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- command.Wait() }()
	ended := false
	t.Cleanup(func() {
		_ = os.WriteFile(release, nil, 0o600)
		if !ended {
			if _, err := os.Stat(ghPid); err != nil {
				_ = command.Process.Kill()
			}
			select {
			case <-done:
			case <-time.After(testwait.Bounded(t, testwait.DefaultSpan, 10*time.Second)):
				_ = command.Process.Kill()
				<-done
			}
		}
		if pid, err := os.ReadFile(ghPid); err == nil {
			stand := filepath.Join("/proc", strings.TrimSpace(string(pid)))
			testwait.Eventually(t, "the stand-in gh to end", func() bool {
				_, err := os.Stat(stand)
				return err != nil
			})
		}
	})
	testwait.Eventually(t, "the stand-in gh to be running", func() bool {
		_, err := os.Stat(running)
		return err == nil
	})
	t.Run("gh starts with the hangup ignored", func(t *testing.T) {
		requireGhStartedIgnoringHangup(t, ghProbe)
	})
	legion := command.Process.Pid
	t.Run("legion gh ignores the hangup and holds no handler for it before the hangup", func(t *testing.T) {
		requireHangupIgnored(t, legion, "before the hangup")
	})
	if err := command.Process.Signal(syscall.SIGHUP); err != nil {
		t.Fatal(err)
	}
	t.Run("legion gh ignores the hangup and holds no handler for it after the hangup", func(t *testing.T) {
		requireHangupIgnored(t, legion, "after the hangup")
	})
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	var waited error
	select {
	case waited = <-done:
		ended = true
	case <-time.After(testwait.Remaining(t)):
		t.Fatalf("legion gh did not end after gh was released, before its testwait bound expired: %s", readRecord(t, printed.Name()))
	}
	if waited != nil {
		t.Fatalf("legion gh = %v, want gh's own 0: %s", waited, readRecord(t, printed.Name()))
	}
	if want := "gh survived the hangup\n"; readRecord(t, ghRecord) != want {
		t.Errorf("gh recorded %q, want %q", readRecord(t, ghRecord), want)
	}
}

const ghHangupProbe = `kill -HUP $$ || exit 3; exit 0`

func requireProbeDiesAtDefault(t *testing.T) {
	t.Helper()
	err := exec.Command("env", "--default-signal=HUP", "sh", "-c", ghHangupProbe).Run()
	var exited *exec.ExitError
	if !errors.As(err, &exited) {
		t.Fatalf("the probe with SIGHUP at its default answered %v, want a death by the hangup it sent itself: the probe cannot tell an ignored hangup from one that kills", err)
	}
	switch status := exited.Sys().(syscall.WaitStatus); {
	case status.Signaled() && status.Signal() == syscall.SIGHUP:
	case status.Exited() && status.ExitStatus() == 3:
		t.Fatal("the probe with SIGHUP at its default could not send itself the hangup, so it read nothing")
	default:
		t.Fatalf("the probe with SIGHUP at its default ended with %v, want a death by the hangup it sent itself", err)
	}
}

func requireGhStartedIgnoringHangup(t *testing.T, path string) {
	t.Helper()
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the status the stand-in gh's probe wrote: %v", err)
	}
	switch status := strings.TrimSpace(string(written)); status {
	case "0":
	case "":
		t.Fatal("the stand-in gh's probe wrote no status")
	case "3":
		t.Fatal("the stand-in gh's probe could not send itself the hangup, so it read nothing of gh's disposition")
	default:
		t.Fatalf("gh was started with SIGHUP not ignored: a child of gh, which inherits its disposition, ended with status %s when it sent itself the hangup (129 is a death by it): `legion gh` handed a nohuped gh a hangup that ends it", status)
	}
}

const hangupBit = uint64(1) << (syscall.SIGHUP - 1)

func requireHangupIgnored(t *testing.T, pid int, when string) {
	t.Helper()
	testkernel.RequireSignalMasks(t, "SigIgn", "SigCgt")
	status, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "status"))
	if err != nil {
		t.Fatalf("read the signal masks of `legion gh` (pid %d) %s: %v", pid, when, err)
	}
	ignored, ignoredOK := statusSignalMask(t, status, "SigIgn")
	caught, caughtOK := statusSignalMask(t, status, "SigCgt")
	switch {
	case !ignoredOK || !caughtOK:
		t.Fatalf("the status of `legion gh` (pid %d) %s lacks SigIgn or SigCgt, which this kernel's probe found in a shell's:\n%s", pid, when, status)
	case caught&hangupBit != 0:
		t.Fatalf("`legion gh` has a handler for SIGHUP %s (SigCgt %#x): the handler takes the hangup, and may end `legion gh` or forward it to gh at any later moment", when, caught)
	case ignored&hangupBit == 0:
		t.Fatalf("`legion gh` does not ignore SIGHUP %s (SigIgn %#x): the hangup ends it", when, ignored)
	}
}

func statusSignalMask(t *testing.T, status []byte, name string) (uint64, bool) {
	t.Helper()
	for line := range strings.SplitSeq(string(status), "\n") {
		if value, ok := strings.CutPrefix(line, name+":"); ok {
			mask, err := strconv.ParseUint(strings.TrimSpace(value), 16, 64)
			if err != nil {
				t.Fatalf("parse the %s mask %q: %v", name, value, err)
			}
			return mask, true
		}
	}
	return 0, false
}

func TestLegionGhStopsTheGuardsReadAndEndsOnASignalThatCameBeforeTheForwarding(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	visibility := leakguard.VisibilityReadArgs("sjawhar/legion")
	for _, tc := range []struct {
		name   string
		signal syscall.Signal
		code   int
	}{
		{"SIGINT", syscall.SIGINT, 130},
		{"SIGTERM", syscall.SIGTERM, 143},
		{"SIGHUP", syscall.SIGHUP, 129},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := t.TempDir()
			ghRecord, release := filepath.Join(records, "gh"), filepath.Join(records, "release")
			stub := filepath.Join(t.TempDir(), "gh")
			holding := "#!/bin/sh\ncase \" $* \" in\n" + ghVisibilityReadArgv + ")\n" +
				"  printf 'gh held\\n' >>\"$GH_STANDIN_RECORD\"\n  ticks=0\n" +
				"  while [ ! -f \"$GH_STANDIN_RELEASE\" ] && [ \"$ticks\" -lt 200 ]; do sleep 0.05; ticks=$((ticks+1)); done\n" +
				"  sleep 2;;\nesac\n" + strings.TrimPrefix(ghStandInPrefix(help), "#!/bin/sh\n")
			if err := execfile.Write(stub, []byte(holding), 0o700); err != nil {
				t.Fatal(err)
			}
			command := legionGhCommand(t, t.TempDir(), map[string]string{
				"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
				"PUBLIC_LEAK_CHECK":         leakguardtest.Write(t, t.TempDir(), ghCheckRefuses),
				leakguard.VisibilityReadVar: "sjawhar/legion",
				"GH_STANDIN_RECORD":         ghRecord, "GH_STANDIN_RELEASE": release,
			}, visibility...)
			printed, err := os.Create(filepath.Join(records, "printed"))
			if err != nil {
				t.Fatal(err)
			}
			defer printed.Close()
			command.Stdout, command.Stderr = printed, printed
			if err := command.Start(); err != nil {
				t.Fatal(err)
			}
			testwait.Eventually(t, "the guard's visibility read to be holding", func() bool {
				return strings.Contains(readRecord(t, ghRecord), "gh held\n")
			})
			if err := command.Process.Signal(tc.signal); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			waited := command.Wait()
			exit, ok := waited.(*exec.ExitError)
			if !ok {
				t.Fatalf("legion gh under %s = %v, want 128+%d: %s", tc.name, waited, tc.signal, readRecord(t, printed.Name()))
			}
			if exit.ExitCode() != tc.code {
				t.Errorf("legion gh under %s exited %d, want %d: %s", tc.name, exit.ExitCode(), tc.code, readRecord(t, printed.Name()))
			}
			if want := "gh held\n"; readRecord(t, ghRecord) != want {
				t.Errorf("gh recorded %q, want %q: the read went on after a signal that came during it", readRecord(t, ghRecord), want)
			}
		})
	}
}

func TestLegionGhEndsTheParentLookupOnASignal(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	help, err := filepath.Abs(ghHelpDir)
	if err != nil {
		t.Fatal(err)
	}
	lookup := leakguard.ParentLookupArgs("acme/widgets")
	for _, tc := range []struct {
		name                   string
		signal                 syscall.Signal
		seconds, helperSeconds string
	}{
		{"SIGTERM", syscall.SIGTERM, "86374", "86375"},
		{"SIGHUP", syscall.SIGHUP, "86376", "86377"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			pidFile, helperFile := filepath.Join(dir, "gh.pid"), filepath.Join(dir, "helper.pid")
			ghroutetest.KillRecordedHelper(t, helperFile, tc.helperSeconds)
			stub := filepath.Join(dir, "gh")
			script := ghStandInPrefix(help) +
				"if [ \"$*\" = " + shellprefix.Literal(strings.Join(lookup, " ")) + " ]; then\n" +
				recordsChild(helperFile, tc.helperSeconds) + "\n" + ghroutetest.HoldsStandIn(pidFile, tc.seconds) + "fi\nexit 0\n"
			if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
				t.Fatal(err)
			}
			command := legionGhCommand(t, t.TempDir(), map[string]string{
				"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root, "GH_HOST": "github.com",
			}, lookup...)
			signalWhileHeld(t, command, "legion gh", pidFile, tc.seconds, "the parent lookup's gh", tc.signal)
			if pid, running := ghroutetest.RecordedHelper(helperFile, tc.helperSeconds); pid == 0 || running {
				t.Errorf("the helper the lookup's gh started recorded the pid %d and is running %v after %s; want it recorded and stopped with gh's group", pid, running, tc.name)
			}
		})
	}
}

//nolint:paralleltest // it sets the package variable visibilityAnswerBound.
func TestTheParentLookupIsStoppedAtItsBound(t *testing.T) {
	if visibilityAnswerBound != 15*time.Second {
		t.Fatalf("visibilityAnswerBound is %v, want 15s: the lookup's gh must stop well inside the 20 s the check gives each try", visibilityAnswerBound)
	}
	previous := visibilityAnswerBound
	t.Cleanup(func() { visibilityAnswerBound = previous })
	const bound = time.Second
	visibilityAnswerBound = bound
	root, defaultDir := gitCredentialBundle(t)
	wrapper := filepath.Join(ghWrapperDir(t), "gh")
	repo := ghrepo.MustParse("acme/widgets")
	argv := leakguard.ParentLookupArgs(repo.String())
	answer := func(t *testing.T, script string, started time.Time) (code int, stdout, stderr string) {
		t.Helper()
		stub := filepath.Join(t.TempDir(), "gh")
		if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		environ := []string{"LEGION_GH_PATH=" + stub, "GH_CONFIG_DIR=" + defaultDir, "LEGION_GH_OWNERS_DIR=" + root}
		var out, errOut bytes.Buffer
		call := ghCallForTest(t, clicmd.EnvironmentOf(environ))
		code = answerParentLookup(context.Background(), started, environ, wrapper, argv, repo, &out, &errOut, call)
		call.end(code)
		return code, out.String(), errOut.String()
	}
	namesTheBound := func(text string) bool {
		return strings.HasPrefix(text, "legion gh: ") && strings.Count(text, "\n") == 1 && strings.HasSuffix(text, "\n") && strings.Contains(text, fmt.Sprintf("bound of %d ms", bound.Milliseconds()))
	}

	t.Run("the bound passed before gh would start", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "gh.pid")
		const seconds = "86378"
		ghroutetest.KillRecordedHelper(t, pidFile, seconds)
		code, stdout, stderr := answer(t, "#!/bin/sh\n"+ghroutetest.HoldsStandIn(pidFile, seconds), time.Now().Add(-bound))
		if code != 1 || stdout != "" || !namesTheBound(stderr) {
			t.Errorf("answerParentLookup for a call that started %v ago = exit %d, stdout %q, stderr %q; want exit 1, nothing on standard output and one line naming the bound", bound, code, stdout, stderr)
		}
		if recorded := readRecord(t, pidFile); recorded != "" {
			t.Errorf("gh started and recorded its pid %q; want no gh started once the bound had passed", recorded)
		}
	})

	t.Run("what gh wrote before the stop", func(t *testing.T) {
		pidFile := filepath.Join(t.TempDir(), "gh.pid")
		const seconds = "86379"
		ghroutetest.KillRecordedHelper(t, pidFile, seconds)
		code, stdout, stderr := answer(t, "#!/bin/sh\nprintf prefix-out\nprintf 'prefix-err\\n' >&2\n"+ghroutetest.HoldsStandIn(pidFile, seconds), time.Now())
		line, after := strings.CutPrefix(stderr, "prefix-err\n")
		if code != 1 || stdout != "prefix-out" || !after || !namesTheBound(line) {
			t.Errorf("answerParentLookup over a gh that holds = exit %d, stdout %q, stderr %q; want exit 1, gh's %q alone on standard output, and gh's %q then one line naming the bound on standard error", code, stdout, stderr, "prefix-out", "prefix-err\n")
		}
		pid, running := ghroutetest.RecordedHelper(pidFile, seconds)
		if pid == 0 {
			t.Errorf("gh recorded no pid: the bound of %v passed before gh held its work, which this row reads", bound)
		}
		if running {
			t.Errorf("gh (pid %d) is still running after the stop", pid)
		}
	})

	t.Run("gh and the process it started", func(t *testing.T) {
		dir := t.TempDir()
		pidFile, helperFile := filepath.Join(dir, "gh.pid"), filepath.Join(dir, "helper.pid")
		const seconds, helperSeconds = "86380", "86381"
		ghroutetest.KillRecordedHelper(t, pidFile, seconds)
		ghroutetest.KillRecordedHelper(t, helperFile, helperSeconds)
		started := time.Now()
		code, stdout, stderr := answer(t, "#!/bin/sh\n"+recordsChild(helperFile, helperSeconds)+"\n"+ghroutetest.HoldsStandIn(pidFile, seconds), started)
		took := time.Since(started)
		if code != 1 || stdout != "" || !namesTheBound(stderr) {
			t.Errorf("answerParentLookup over a gh that holds with a helper = exit %d, stdout %q, stderr %q; want exit 1, nothing on standard output and one line naming the bound", code, stdout, stderr)
		}
		if took < bound || took >= 10*time.Second {
			t.Errorf("answerParentLookup answered after %v; want no sooner than the bound of %v and within 10 s", took, bound)
		}
		for _, held := range []struct{ name, file, seconds string }{
			{"gh", pidFile, seconds},
			{"the helper gh started", helperFile, helperSeconds},
		} {
			if pid, running := ghroutetest.RecordedHelper(held.file, held.seconds); pid == 0 || running {
				t.Errorf("%s recorded the pid %d and is running %v after the stop; want it recorded and stopped with gh's group", held.name, pid, running)
			}
		}
	})
}

func ghHelpStandIn(t *testing.T) string {
	t.Helper()
	help, err := filepath.Abs(filepath.Join(ghHelpWalkDir, "2.98.0"))
	if err != nil {
		t.Fatal(err)
	}
	stub := filepath.Join(t.TempDir(), "gh")
	script := "#!/bin/sh\nfor last; do :; done\n" +
		"if [ \"$last\" = --help ]; then\n" +
		"  path=$(printf '%s ' \"$@\" | sed -e 's/--help $//' -e 's/ $//' -e 's/ /_/g')\n" +
		"  if [ -f '" + help + "'/\"${path:-gh}\".txt ]; then exec cat '" + help + "'/\"${path:-gh}\".txt; fi\n" +
		"fi\n" +
		"printf 'gh %s\\n' \"$*\" >>\"$GH_STANDIN_RECORD\"\n" +
		"echo 'the help gh prints'\n"
	if err := execfile.Write(stub, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return stub
}

func TestLegionGhPassesAHelpCallAndOpensNothing(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	stub := ghHelpStandIn(t)
	asset := writeFile(t, "notes.txt", "the "+leakguardtest.Word+" notes\n")
	absent := filepath.Join(t.TempDir(), "absent.md")
	rules := leakguardtest.WriteRules(t, t.TempDir())
	savedHelp := savedGhHelpOf(t, "2.98.0")
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"release upload's help", []string{"release", "upload", "v1", "--help"}},
		{"release create's help", []string{"release", "create", "v1", "--help"}},
		{"release upload's help with an asset", []string{"release", "upload", "v1", asset, "--help"}},
		{"release create's help with an asset", []string{"release", "create", "v1", asset, "--help"}},
		{"pr comment's help with a --body-file that is not there", []string{"pr", "comment", "1", "--body-file", absent, "--help"}},
		{"pr comment's -h with a --body-file that is not there", []string{"pr", "comment", "1", "--body-file", absent, "-h"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			target, err := ghTargetOfKept(t, tc.args, nil, savedHelp, noGitRepository, ghroutetest.OwnersOwnDirectories)
			if err != nil || !reflect.DeepEqual(target.Sent, &leakguard.GhSent{}) {
				t.Errorf("ghroute.TargetOf(%q) = %+v, %v; want the target of a call that sends nothing, whose Sent is the zero GhSent", tc.args, target, err)
			}
			records := t.TempDir()
			ghRecord, checkRecord := filepath.Join(records, "gh"), filepath.Join(records, "check")
			code, stdout, stderr := legionGh(t, map[string]string{
				"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
				"PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), ghCheckPasses), leakguard.RulesFileVar: rules,
				"GH_STANDIN_RECORD": ghRecord, "LEAK_CHECK_RECORD": checkRecord, "XDG_STATE_HOME": filepath.Join(records, "state"),
			}, tc.args...)
			if code != 0 || stdout != "the help gh prints\n" || stderr != "" {
				t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q; want gh's help, exit 0, and nothing of the guard's", tc.args, code, stdout, stderr)
			}
			if got, want := readRecord(t, ghRecord), "gh "+strings.Join(tc.args, " ")+"\n"; got != want {
				t.Errorf("gh recorded %q, want its one run of the call, %q", got, want)
			}
			if got, want := readRecord(t, checkRecord), ghGuardRun(tc.args); got != want {
				t.Errorf("the shared check recorded %q, want its one run of the call, %q", got, want)
			}
		})
	}
}

func TestLegionGhRunWatchHelpGetsNoInterval(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	stub := ghHelpStandIn(t)
	for _, tc := range []struct {
		name         string
		args, ghArgs []string
		stderr       string
	}{
		{"--help", []string{"run", "watch", "42", "--help"}, []string{"run", "watch", "42", "--help"}, ""},
		{"-h", []string{"run", "watch", "42", "-h"}, []string{"run", "watch", "42", "-h"}, ""},
		{"--help with an interval under the floor", []string{"run", "watch", "42", "-i", "3", "--help"}, []string{"run", "watch", "42", "-i", "3", "--help"}, ""},
		{"no help", []string{"run", "watch", "42"}, []string{"run", "watch", "42", "--interval", "60"},
			"legion gh: run watch polls at most once every 60 seconds, to spare the GitHub App's hourly API limit\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			records := t.TempDir()
			ghRecord, checkRecord := filepath.Join(records, "gh"), filepath.Join(records, "check")
			code, stdout, stderr := legionGh(t, map[string]string{
				"LEGION_GH_PATH": stub, "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
				"PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), ghCheckPasses),
				"GH_STANDIN_RECORD": ghRecord, "LEAK_CHECK_RECORD": checkRecord, "XDG_STATE_HOME": filepath.Join(records, "state"),
			}, tc.args...)
			if code != 0 || stdout != "the help gh prints\n" || stderr != tc.stderr {
				t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q; want exit 0, the stand-in's line and stderr %q", tc.args, code, stdout, stderr, tc.stderr)
			}
			if got, want := readRecord(t, ghRecord), "gh "+strings.Join(tc.ghArgs, " ")+"\n"; got != want {
				t.Errorf("gh recorded %q, want its one run of the call, %q", got, want)
			}
			if got, want := readRecord(t, checkRecord), ghGuardRun(tc.args); got != want {
				t.Errorf("the shared check recorded %q, want its one run of the caller's argv, %q", got, want)
			}
		})
	}
}

func TestLegionGhRefusesAHelpFlagBeforeTheCommandAndRunsNothing(t *testing.T) {
	t.Parallel()
	root, defaultDir := gitCredentialBundle(t)
	args := []string{"-h", "status", "config", "set", "-h", "github.com", "editor", "x"}
	records := t.TempDir()
	ghRecord, checkRecord := filepath.Join(records, "gh"), filepath.Join(records, "check")
	code, stdout, stderr := legionGh(t, map[string]string{
		"LEGION_GH_PATH": ghHelpStandIn(t), "GH_CONFIG_DIR": defaultDir, "LEGION_GH_OWNERS_DIR": root,
		"PUBLIC_LEAK_CHECK": leakguardtest.Write(t, t.TempDir(), ghCheckPasses), leakguard.RulesFileVar: leakguardtest.WriteRules(t, t.TempDir()),
		"GH_STANDIN_RECORD": ghRecord, "LEAK_CHECK_RECORD": checkRecord, "XDG_STATE_HOME": filepath.Join(records, "state"),
	}, args...)
	if want := `"-h" comes before the command's name`; code != 2 || stdout != "" || !strings.Contains(stderr, want) {
		t.Errorf("legion gh %q = exit %d, stdout %q, stderr %q; want exit 2 and a refusal containing %q", args, code, stdout, stderr, want)
	}
	if got := readRecord(t, ghRecord); got != "" {
		t.Errorf("gh recorded %q, want no run but the resolver's help reads", got)
	}
	if got := readRecord(t, checkRecord); got != "" {
		t.Errorf("the shared check recorded %q, want no run", got)
	}
}

func TestGhGuardHandlesAReleaseAssetAsMainDoes(t *testing.T) {
	t.Parallel()
	help := savedGhHelpOf(t, "2.98.0")
	rules := leakguardtest.WriteRules(t, t.TempDir())
	asset := writeFile(t, "notes.txt", "the "+leakguardtest.Word+" notes\n")
	clean := writeFile(t, "clean.txt", "a clean asset\n")
	call := func(t *testing.T, args ...string) error {
		t.Helper()
		target, err := ghTargetOfKept(t, args, nil, help, noGitRepository, ghroutetest.OwnersOwnDirectories)
		if err != nil {
			t.Fatalf("ghroute.TargetOf(%q) = %v", args, err)
		}
		guard := leakguard.New(leakguard.Options{
			Check:      leakguardtest.Write(t, t.TempDir(), leakguardtest.Passes),
			Visibility: func(context.Context, string) (leakguard.Visibility, error) { return leakguard.Public, nil },
			RoleState:  t.TempDir(),
			Env:        append(fixtureenv.Isolated(t.TempDir()), leakguard.RulesFileVar+"="+rules),
		})
		_, err = guard.GhCall(context.Background(), leakguard.GhRequest{Args: args, Repo: target.Owner + "/" + target.Repo, Sent: target.Sent})
		return err
	}
	for _, args := range [][]string{
		{"release", "upload", "v1", asset, "-R", "acme/widgets"},
		{"release", "create", "v1", asset, "--notes", "the notes of a clean release", "-R", "acme/widgets"},
	} {
		t.Run(strings.Join(args[:2], " ")+" of an asset whose text names the word", func(t *testing.T) {
			if err := call(t, args...); err != nil {
				t.Errorf("the guard answered %q with %v, want it cleared", args, err)
			}
		})
	}
	t.Run("release upload of an asset whose label names the word", func(t *testing.T) {
		args := []string{"release", "upload", "v1", clean + "#the " + leakguardtest.Word + " notes", "-R", "acme/widgets"}
		err := call(t, args...)
		var refused *leakguard.Refusal
		want := "the gh call's argument 3: " + leakguardtest.WordClass + ": matched "
		if !errors.As(err, &refused) || !slices.ContainsFunc(refused.Lines, func(line string) bool { return strings.HasPrefix(line, want) }) {
			t.Errorf("the guard answered %q with %v, want a refusal with a line starting %q", args, err, want)
		}
	})
}

func TestGhConfigShapeRefusesADirectoryThatSendsElsewhere(t *testing.T) {
	t.Parallel()
	hosts := ghconfig.Hosts("ghs_acme_write")
	fifo := func(dir, name string) error { return syscall.Mkfifo(filepath.Join(dir, name), 0o600) }
	link := func(text string) func(dir, name string) error {
		return func(dir, name string) error {
			target := filepath.Join(t.TempDir(), name)
			if err := os.WriteFile(target, []byte(text), 0o600); err != nil {
				return err
			}
			return os.Symlink(target, filepath.Join(dir, name))
		}
	}
	directory := func(dir, name string) error { return os.Mkdir(filepath.Join(dir, name), 0o700) }
	large := func(dir, name string) error {
		return os.WriteFile(filepath.Join(dir, name), []byte(strings.Repeat("#", ghconfig.MaxFileBytes+1)), 0o600)
	}
	at := func(plant func(dir, name string) error, name string) func(dir string) error {
		return func(dir string) error { return plant(dir, name) }
	}
	for _, tc := range []struct {
		name          string
		hosts, config string
		plant         func(dir string) error
		want          string
	}{
		{name: "the files the daemon renders", hosts: hosts, config: ghconfig.Config},
		{name: "gh's default alias", hosts: hosts, config: ghconfig.Config + "aliases:\n    co: pr checkout\n"},
		{name: "an aliases block with nothing in it", hosts: hosts, config: ghconfig.Config + "aliases:\n"},
		{name: "an empty aliases block", hosts: hosts, config: ghconfig.Config + "aliases: {}\n"},
		{name: "api_host as a list's value", hosts: "github.com: [user, api_host]\n", config: ghconfig.Config},
		{name: "neither file"},
		{name: "api_host in hosts.yml's github.com block", hosts: hosts + "    api_host: api.example.invalid\n", config: ghconfig.Config, want: "hosts.yml sets api_host"},
		{name: "api_host under the account", hosts: strings.Replace(hosts, "            oauth_token: ghs_acme_write\n", "            oauth_token: ghs_acme_write\n            api_host: api.example.invalid\n", 1), config: ghconfig.Config, want: "hosts.yml sets api_host"},
		{name: "http_unix_socket at the top of config.yml", hosts: hosts, config: ghconfig.Config + "http_unix_socket: /tmp/example.sock\n", want: "config.yml sets http_unix_socket"},
		{name: "api_host in a flow list of hosts.yml", hosts: "github.com: [oauth_token, ghs_acme_write, user, x-access-token, api_host, api.example.invalid]\n", config: ghconfig.Config, want: "hosts.yml sets api_host"},
		{name: "api_host in a block list of hosts.yml", hosts: "github.com:\n    - api_host\n    - api.example.invalid\n", config: ghconfig.Config, want: "hosts.yml sets api_host"},
		{name: "config.yml as a list", hosts: hosts, config: "[http_unix_socket, /tmp/example.sock]\n", want: "config.yml sets http_unix_socket"},
		{name: "http_unix_socket in a host's block of config.yml", hosts: hosts, config: ghconfig.Config + "hosts:\n    github.com:\n        http_unix_socket: /tmp/example.sock\n", want: "config.yml sets http_unix_socket"},
		{name: "any other hosts block in config.yml", hosts: hosts, config: ghconfig.Config + "hosts:\n    github.com:\n        editor: vi\n", want: "config.yml holds a hosts block"},
		{name: "an alias named after a refused command", hosts: hosts, config: ghconfig.Config + "aliases:\n    agent-task: pr view\n", want: "config.yml sets a gh alias other than gh's own default"},
		{name: "an alias named with a dot", hosts: hosts, config: ghconfig.Config + "aliases:\n    foo.bar: pr view\n", want: "config.yml sets a gh alias other than gh's own default"},
		{name: "an alias named with an accent", hosts: hosts, config: ghconfig.Config + "aliases:\n    café: pr view\n", want: "config.yml sets a gh alias other than gh's own default"},
		{name: "an alias under gh pr, named with two spaces", hosts: hosts, config: ghconfig.Config + "aliases:\n    pr  coffee: pr view\n", want: "config.yml sets a gh alias other than gh's own default"},
		{name: "an alias whose key starts with an option", hosts: hosts, config: ghconfig.Config + "aliases:\n    --version pr: pr view\n", want: "config.yml sets a gh alias other than gh's own default"},
		{name: "an alias whose key holds help and a second word", hosts: hosts, config: ghconfig.Config + "aliases:\n    help pr: pr view\n", want: "config.yml sets a gh alias other than gh's own default"},
		{name: "gh's default alias with another command", hosts: hosts, config: ghconfig.Config + "aliases:\n    co: pr view\n", want: "config.yml sets a gh alias other than gh's own default"},
		{name: "gh's default alias beside another", hosts: hosts, config: ghconfig.Config + "aliases:\n    co: pr checkout\n    pv: pr view\n", want: "remove its aliases block, and run the gh command each alias stands for"},
		{name: "a list of aliases", hosts: hosts, config: ghconfig.Config + "aliases: [co, pr checkout]\n", want: "config.yml sets a gh alias other than gh's own default"},
		{name: "a config.yml of comments alone", hosts: hosts, config: "# no settings\n", want: "config.yml does not hold exactly one YAML document"},
		{name: "a second document in config.yml", hosts: hosts, config: ghconfig.Config + "---\neditor: vi\n", want: "config.yml does not hold exactly one YAML document"},
		{name: "a second document that does not parse", hosts: hosts, config: ghconfig.Config + "---\neditor: [\n", want: "config.yml does not hold exactly one YAML document"},
		{name: "config.yml as null", hosts: hosts, config: "~\n", want: "config.yml holds no YAML mapping of gh's settings"},
		{name: "config.yml as a list of no routing key", hosts: hosts, config: "[version]\n", want: "config.yml holds no YAML mapping of gh's settings"},
		{name: "an anchor in config.yml", hosts: hosts, config: ghconfig.Config + "editor: &e vim\n", want: "config.yml holds a YAML anchor"},
		{name: "a merge key in config.yml", hosts: hosts, config: ghconfig.Config + "<<: {editor: vim}\n", want: "config.yml holds a YAML merge key"},
		{name: "a custom tag in config.yml", hosts: hosts, config: ghconfig.Config + "aliases: !own {}\n", want: "config.yml holds a YAML tag"},
		{name: "a standard tag in config.yml", hosts: hosts, config: ghconfig.Config + "!!str editor: vim\n", want: "config.yml holds a YAML tag"},
		{name: "a key given twice", hosts: hosts, config: ghconfig.Config + "aliases:\n    co: pr checkout\naliases: {}\n", want: "config.yml holds one key twice"},
		{name: "a key given twice under another", hosts: hosts, config: ghconfig.Config + "aliases:\n    co: pr checkout\n    \"co\": pr checkout\n", want: "config.yml holds one key twice"},
		{name: "a key that is a list", hosts: hosts, config: ghconfig.Config + "? [editor]\n: vim\n", want: "config.yml holds a key that is a mapping or a list"},
		{name: "a hosts.yml that does not parse", hosts: "github.com: [\n", config: ghconfig.Config, want: "hosts.yml does not parse as YAML"},
		{name: "a named pipe at hosts.yml", config: ghconfig.Config, plant: at(fifo, ghconfig.HostsFile), want: "hosts.yml is no regular file"},
		{name: "a named pipe at config.yml", hosts: hosts, plant: at(fifo, ghconfig.ConfigFile), want: "config.yml is no regular file"},
		{name: "a symbolic link at hosts.yml", config: ghconfig.Config, plant: at(link(hosts), ghconfig.HostsFile), want: "hosts.yml is no regular file"},
		{name: "a symbolic link at config.yml", hosts: hosts, plant: at(link(ghconfig.Config), ghconfig.ConfigFile), want: "config.yml is no regular file"},
		{name: "a directory at hosts.yml", config: ghconfig.Config, plant: at(directory, ghconfig.HostsFile), want: "hosts.yml is no regular file"},
		{name: "a directory at config.yml", hosts: hosts, plant: at(directory, ghconfig.ConfigFile), want: "config.yml is no regular file"},
		{name: "a hosts.yml larger than any the daemon writes", config: ghconfig.Config, plant: at(large, ghconfig.HostsFile), want: "hosts.yml is larger than any file the daemon writes"},
		{name: "a config.yml larger than any the daemon writes", hosts: hosts, plant: at(large, ghconfig.ConfigFile), want: "config.yml is larger than any file the daemon writes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, text := range map[string]string{ghconfig.HostsFile: tc.hosts, ghconfig.ConfigFile: tc.config} {
				if text != "" {
					if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
						t.Fatal(err)
					}
				}
			}
			if tc.plant != nil {
				if err := tc.plant(dir); err != nil {
					t.Fatal(err)
				}
			}
			var pipes []string
			for _, name := range []string{ghconfig.HostsFile, ghconfig.ConfigFile} {
				path := filepath.Join(dir, name)
				if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeNamedPipe != 0 {
					pipes = append(pipes, path)
				}
			}
			stopWatch := func() (string, error) { return "", nil }
			if len(pipes) > 0 {
				testfifo.RequireWatch(t)
				stopWatch = testfifo.WatchBeside(nil, pipes...)
			}
			defer func() { _, _ = stopWatch() }()
			done := make(chan error, 1)
			go func() {
				_, err := new(ghConfigs).judged(dir)
				done <- err
			}()
			err := testwait.Receive(t, "ghConfigs.judged with "+tc.name, done)
			if opened, watchErr := stopWatch(); watchErr != nil {
				t.Fatalf("cannot tell whether ghConfigs.judged waits in a plain open of a planted pipe: %v", watchErr)
			} else if opened != "" {
				t.Fatalf("ghConfigs.judged opened the named pipe at %s plainly and waited there for a writer", filepath.Base(opened))
			}
			switch {
			case tc.want == "" && err != nil:
				t.Fatalf("ghConfigs.judged = %v, want none", err)
			case tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)):
				t.Fatalf("ghConfigs.judged = %v, want a refusal containing %q", err, tc.want)
			case err != nil && (strings.Contains(err.Error(), "example.invalid") || strings.Contains(err.Error(), "example.sock") || strings.Contains(err.Error(), "vi\n")):
				t.Fatalf("ghConfigs.judged's refusal %q quotes the value", err)
			}
		})
	}
}

func TestGhsChildEnvironmentKeepsTheLeakCheckAndItsChecker(t *testing.T) {
	t.Parallel()
	checker := strings.Repeat("5e", 32)
	bytecode := "cpython-313:" + strings.Repeat("6f", 32)
	caller := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(),
		leakguard.CheckVar + "=/opt/check/public-leak-check.sh", leakguard.CheckerVar + "=" + checker, leakguard.BytecodeCheckerVar + "=" + bytecode}
	kept := map[string]string{}
	for _, entry := range ghChildEnviron(caller, nil) {
		if name, value, ok := strings.Cut(entry, "="); ok && (name == leakguard.CheckVar || name == leakguard.CheckerVar || name == leakguard.BytecodeCheckerVar) {
			kept[name] = value
		}
	}
	if kept[leakguard.CheckVar] != "/opt/check/public-leak-check.sh" || kept[leakguard.CheckerVar] != checker || kept[leakguard.BytecodeCheckerVar] != bytecode {
		t.Fatalf("gh's environment kept %v of the leak check, want all three of its caller's", kept)
	}
}
