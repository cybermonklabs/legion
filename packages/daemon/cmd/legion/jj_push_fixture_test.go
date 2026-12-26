package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/lookpath"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
	"github.com/sjawhar/legion/daemon/internal/runtime/workerbin"
)

const rolePushVariable = "LEGION_ROLE_IDENTITIES"

const rolePushBoundVariable = "LEGION_TEST_JJ_WORD_BOUND"

const rolePushRevisionBound = 100_000

const rolePushArgMaxVariable = "LEGION_TEST_JJ_ARG_MAX"

type rolePushIdentity struct{ name, email string }

var (
	rolePushImplementer = rolePushIdentity{"legion-implementer[bot]", "100000001+legion-implementer[bot]@users.noreply.github.com"}
	rolePushReviewer    = rolePushIdentity{"legion-reviewer[bot]", "100000002+legion-reviewer[bot]@users.noreply.github.com"}
	rolePushNobody      = rolePushIdentity{}
)

const rolePushTable = `{"implementer":{"name":"legion-implementer[bot]","email":"100000001+legion-implementer[bot]@users.noreply.github.com"},"reviewer":{"name":"legion-reviewer[bot]","email":"100000002+legion-reviewer[bot]@users.noreply.github.com"}}`

var rolePushBookmark = []string{"git", "push", "--bookmark", "legion/K-1"}

func rolePushMessage(title, role string) string {
	return title + "\n\nLegion-Role: " + role + "\n"
}

type rolePushForm string

const (
	rolePushPod  rolePushForm = "pod"
	rolePushTmux rolePushForm = "tmux"
)

var rolePushForms = []rolePushForm{rolePushPod, rolePushTmux}

func rolePushEachForm(t *testing.T, test func(t *testing.T, form rolePushForm)) {
	for _, form := range rolePushForms {
		t.Run(string(form), func(t *testing.T) {
			t.Parallel()
			test(t, form)
		})
	}
}

const rolePushStepForm = rolePushPod

func rolePushStepLogic(t *testing.T, test func(t *testing.T, form rolePushForm)) {
	t.Run(string(rolePushStepForm), func(t *testing.T) {
		t.Parallel()
		test(t, rolePushStepForm)
	})
}

func rolePushForEach(t *testing.T, both bool, test func(t *testing.T, form rolePushForm)) {
	if both {
		rolePushEachForm(t, test)
		return
	}
	rolePushStepLogic(t, test)
}

func rolePushRealJJ(t testing.TB) string {
	t.Helper()
	found, _ := lookpath.Others(os.Getenv("PATH"), "jj", "")
	for _, jj := range found {
		if _, compiled, err := lookpath.Kind(jj.Path); err == nil && compiled {
			return jj.Path
		}
	}
	t.Fatal("no jj on PATH that is a compiled program: these tests run a real jj")
	return ""
}

const (
	rolePushRecords              = ":"
	rolePushFailsMetaedit        = `if [ -n "$is_metaedit" ]; then echo 'Error: legion test: this metaedit fails' >&2; status=1; ran=1; fi`
	rolePushFailsSetRead         = `if [ -n "$is_log" ] && [ -n "$is_set" ]; then echo 'Error: legion test: this read of the set fails' >&2; status=1; ran=1; fi`
	rolePushFailsSnapshot        = `if [ -z "$is_push" ] && [ -z "$is_ignoring" ]; then echo 'Error: legion test: this snapshot fails' >&2; status=1; ran=1; fi`
	rolePushSnapshotPrints       = `if [ -z "$is_ignoring" ] && [ -z "$is_quiet" ]; then echo '` + rolePushSnapshotLine + `' >&2; fi`
	rolePushMetaeditFillsNothing = `if [ -n "$is_metaedit" ]; then ran=1; fi`
	rolePushUnreadableDryRun     = `if [ -n "$is_push" ] && [ -n "$is_dry" ]; then
  out=$(mktemp)
  "$real" "$@" 2>"$out"
  status=$?
  while IFS= read -r line; do
    printf '%s\n' "$line"
    case $line in "Changes to push to "*) printf '%s\n' '  legion test: a line of neither shape' ;; esac
  done <"$out" >&2
  rm -f "$out"
  ran=1
fi`
	rolePushDryRunWithNoBlock = `if [ -n "$is_push" ] && [ -n "$is_dry" ]; then "$real" "$@" 2>/dev/null; status=$?; ran=1; fi`
	rolePushShortensDryRun    = `if [ -n "$is_push" ] && [ -n "$is_dry" ]; then
  out=$(mktemp)
  "$real" "$@" 2>"$out"
  status=$?
  sed -E 's/(^|[^0-9A-Za-z])([0-9a-f])[0-9a-f]{11}($|[^0-9A-Za-z])/\1\2\3/g' "$out" >&2
  rm -f "$out"
  ran=1
fi`
	rolePushMeasuresMetaedit = `if [ -n "$is_metaedit" ]; then { cat /proc/$$/environ; printf '\036'; } >>"$0.environ"; fi`
)

const rolePushUnreadableLine = "legion test: a line of neither shape"

const rolePushSnapshotLine = "legion test: this snapshot prints on standard error"

func rolePushRecorder(real, log, behaviour string) string {
	return "#!/bin/sh\n" +
		"real='" + real + "'\n" +
		"start=$(date +%s%N)\n" +
		"ran= status=0 is_metaedit= is_push= is_dry= is_log= is_set= is_ignoring= is_quiet=\n" +
		"for arg; do\n" +
		"  case $arg in\n" +
		"    metaedit) is_metaedit=1 ;;\n" +
		"    push) is_push=1 ;;\n" +
		"    --dry-run) is_dry=1 ;;\n" +
		"    log) is_log=1 ;;\n" +
		"    *remote_bookmarks*) is_set=1 ;;\n" +
		"    --ignore-working-copy) is_ignoring=1 ;;\n" +
		"    --quiet) is_quiet=1 ;;\n" +
		"  esac\n" +
		"done\n" +
		behaviour + "\n" +
		"if [ -z \"$ran\" ]; then\n" +
		"  \"$real\" \"$@\"\n" +
		"  status=$?\n" +
		"fi\n" +
		"end=$(date +%s%N)\n" +
		"{ printf '%s\\037' \"$start\" \"$end\" \"$status\" \"$@\"; printf '\\036'; } >>'" + log + "'\n" +
		"exit \"$status\"\n"
}

type rolePushCall struct {
	start, end int64
	status     int
	args       []string
}

func (c rolePushCall) has(word string) bool { return slices.Contains(c.args, word) }

var rolePushGlobalValues = []string{"-R", "--repository", "--at-operation", "--at-op", "--color", "--config", "--config-file", "--config-toml"}

func (c rolePushCall) pair() [2]string {
	var pair [2]string
	n := 0
	for i := 0; i < len(c.args) && n < len(pair); i++ {
		switch arg := c.args[i]; {
		case slices.Contains(rolePushGlobalValues, arg):
			i++
		case !strings.HasPrefix(arg, "-"):
			pair[n] = arg
			n++
		}
	}
	return pair
}

func (c rolePushCall) realPush() bool {
	return c.pair() == [2]string{"git", "push"} && !c.has("--dry-run")
}

type rolePushChange struct{ change, commit string }

type rolePushFixture struct {
	t             *testing.T
	form          rolePushForm
	real          string
	git           string
	root          string
	home          string
	tmp           string
	legion        string
	next          string
	formDir       string
	podForces     []string
	after         string
	path          string
	setupPath     string
	timestamp     string
	table         *string
	bound, argMax int
	log           string
	bare          string
	repo          string
	seed          string
	files         int
}

func newRolePushWrapper(t *testing.T, form rolePushForm, behaviour string) *rolePushFixture {
	t.Helper()
	root := t.TempDir()
	table := rolePushTable
	f := &rolePushFixture{
		t: t, form: form, real: rolePushRealJJ(t), git: fixturegit.CompiledGit(t), root: root,
		home: filepath.Join(root, "home"), tmp: filepath.Join(root, "tmp"), table: &table,
		bare: filepath.Join(root, "origin.git"), repo: filepath.Join(root, "repo"),
	}
	for _, dir := range []string{f.home, f.tmp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	f.setupPath = filepath.Dir(f.git) + ":/usr/bin:/bin"
	f.next = f.real
	nextDirs := filepath.Dir(f.real)
	if behaviour != "" {
		f.log = filepath.Join(root, "jj-calls")
		recording := filepath.Join(root, "recording")
		f.next = f.script(recording, "jj", rolePushRecorder(f.real, f.log, behaviour))
		nextDirs = recording + ":" + nextDirs
	}
	f.legion = trailerLegion(t)
	switch form {
	case rolePushPod:
		f.formDir = f.podDir(filepath.Join(root, "pod-bin"))
		f.after = "/usr/bin:/bin"
	case rolePushTmux:
		f.after = nextDirs + ":" + filepath.Dir(f.git) + ":/usr/bin:/bin"
		f.formDir = f.install(f.after)
	}
	f.path = f.formDir + ":" + f.after
	return f
}

var rolePushSeed struct {
	once         sync.Once
	bare, commit string
	err          error
}

func rolePushSeedRepository(git string) (string, string, error) {
	rolePushSeed.once.Do(func() {
		rolePushSeed.bare, rolePushSeed.commit, rolePushSeed.err = makeRolePushSeed(git)
	})
	return rolePushSeed.bare, rolePushSeed.commit, rolePushSeed.err
}

func makeRolePushSeed(git string) (string, string, error) {
	root, err := os.MkdirTemp(legionFixtureDir, "role-push-seed-")
	if err != nil {
		return "", "", err
	}
	complete := false
	defer func() {
		if !complete {
			_ = os.RemoveAll(root)
		}
	}()
	seeder := &rolePushFixture{home: filepath.Join(root, "home"), tmp: filepath.Join(root, "tmp")}
	for _, dir := range []string{seeder.home, seeder.tmp} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return "", "", err
		}
	}
	ctx, cancel, err := standInContext()
	if err != nil {
		return "", "", err
	}
	defer cancel()
	env := seeder.env(filepath.Dir(git)+":/usr/bin:/bin", rolePushImplementer)
	run := func(dir string, args ...string) (string, error) {
		command := exec.CommandContext(ctx, git, args...)
		command.Dir, command.Env = dir, env
		command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
		command.WaitDelay = time.Second
		output, err := command.CombinedOutput()
		if err != nil {
			return "", fmt.Errorf("role-push seed: %s %s in %s: %w\n%s", git, strings.Join(args, " "), dir, err, output)
		}
		return strings.TrimSpace(string(output)), nil
	}
	bare, seed := filepath.Join(root, "origin.git"), filepath.Join(root, "seed")
	for _, args := range [][]string{fixturegit.InitBare(bare, "main"), fixturegit.InitWorkTree(seed, "main")} {
		if _, err := run(root, args[1:]...); err != nil {
			return "", "", err
		}
	}
	if err := os.WriteFile(filepath.Join(seed, "README"), []byte("seed\n"), 0o600); err != nil {
		return "", "", err
	}
	for _, args := range [][]string{{"add", "README"}, {"commit", "--quiet", "-m", "seed"}, {"push", "--quiet", bare, "main"}} {
		if _, err := run(seed, args...); err != nil {
			return "", "", err
		}
	}
	commit, err := run(seed, "rev-parse", "HEAD")
	if err != nil {
		return "", "", err
	}
	complete = true
	return bare, commit, nil
}

func newRolePushFixture(t *testing.T, form rolePushForm, behaviour string) *rolePushFixture {
	t.Helper()
	f := newRolePushWrapper(t, form, behaviour)
	run := f.runner(f.setupPath, rolePushImplementer)
	bare, commit, err := rolePushSeedRepository(f.git)
	if err != nil {
		t.Fatal(err)
	}
	fixturegit.CopyTree(t, bare, f.bare)
	f.seed = commit
	run.Run(f.root, f.git, "clone", "--quiet", f.bare, f.repo)
	run.Run(f.repo, append([]string{f.real}, fixturegit.JJInit(f.repo, true)[1:]...)...)
	f.jj(rolePushImplementer, "bookmark", "track", "main", "--remote=origin")
	return f
}

func (f *rolePushFixture) script(dir, name, body string) string {
	f.t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		f.t.Fatal(err)
	}
	path := filepath.Join(dir, name)
	if err := execfile.Write(path, []byte(body), 0o700); err != nil {
		f.t.Fatal(err)
	}
	return path
}

func (f *rolePushFixture) podDir(dir string) string {
	f.t.Helper()
	git := f.script(dir, "git", "#!/bin/sh\nexec '"+f.git+"' \"$@\"\n")
	read, err := os.ReadFile(filepath.Join("..", "..", "docker", "jj"))
	if err != nil {
		f.t.Fatal(err)
	}
	lines := strings.Split(string(read), "\n")
	repointed := map[string]bool{}
	for i, line := range lines {
		switch line {
		case "real=/usr/local/bin/jj":
			lines[i] = "real='" + f.next + "'"
		case "wrapper=/opt/legion/bin/git":
			lines[i] = "wrapper='" + git + "'"
		case "legion=/opt/legion/bin/legion":
			lines[i] = "legion='" + f.legion + "'"
		default:
			continue
		}
		repointed[strings.SplitN(line, "=", 2)[0]] = true
	}
	if !repointed["real"] || !repointed["wrapper"] {
		f.t.Fatalf("packages/daemon/docker/jj holds no real= or wrapper= line to repoint: %v", repointed)
	}
	f.podForces = append(f.podForces, `--config=git.executable-path="`+git+`"`)
	f.script(dir, "jj", strings.Join(lines, "\n"))
	return dir
}

func (f *rolePushFixture) install(path string) string {
	f.t.Helper()
	state, err := os.MkdirTemp(f.root, "state-")
	if err != nil {
		f.t.Fatal(err)
	}
	if err := workerbin.Install(state, f.legion, path, paneuser.Modes{}); err != nil {
		f.t.Fatalf("workerbin.Install: %v", err)
	}
	return workerbin.LauncherDir(state)
}

func (f *rolePushFixture) env(path string, as rolePushIdentity) []string {
	env := []string{
		"PATH=" + path, "TMPDIR=" + f.tmp,
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull, "GIT_TERMINAL_PROMPT=0", "GIT_ALLOW_PROTOCOL=file",
		"GIT_AUTHOR_NAME=Legion test", "GIT_AUTHOR_EMAIL=legion-test@example.invalid",
		"GIT_COMMITTER_NAME=Legion test", "GIT_COMMITTER_EMAIL=legion-test@example.invalid",
		"JJ_USER=" + as.name, "JJ_EMAIL=" + as.email,
	}
	env = append(env, fixtureenv.Home(f.home)...)
	if f.table != nil {
		env = append(env, rolePushVariable+"="+*f.table)
	}
	if f.bound != 0 {
		env = append(env, rolePushBoundVariable+"="+strconv.Itoa(f.bound))
	}
	if f.argMax != 0 {
		env = append(env, rolePushArgMaxVariable+"="+strconv.Itoa(f.argMax))
	}
	if f.timestamp != "" {
		env = append(env, "JJ_TIMESTAMP="+f.timestamp)
	}
	return env
}

func (f *rolePushFixture) runner(path string, as rolePushIdentity) fixturegit.Runner {
	return fixturegit.Runner{TB: f.t, Env: f.env(path, as)}
}

func (f *rolePushFixture) jj(as rolePushIdentity, args ...string) string {
	f.t.Helper()
	return f.jjIn(f.repo, as, args...)
}

func (f *rolePushFixture) jjIn(dir string, as rolePushIdentity, args ...string) string {
	f.t.Helper()
	return f.runner(f.setupPath, as).Out(dir, append([]string{f.real}, args...)...)
}

func (f *rolePushFixture) push(as rolePushIdentity, args ...string) (code int, stdout, stderr string) {
	f.t.Helper()
	return f.pushOn(f.path, as, args...)
}

func (f *rolePushFixture) pushOn(path string, as rolePushIdentity, args ...string) (code int, stdout, stderr string) {
	f.t.Helper()
	return f.runIn(path, f.repo, as, nil, args...)
}

func (f *rolePushFixture) runIn(path, dir string, as rolePushIdentity, extra []string, args ...string) (code int, stdout, stderr string) {
	f.t.Helper()
	sh, err := exec.LookPath("sh")
	if err != nil {
		f.t.Fatal(err)
	}
	return trailerRun(f.t, dir, append(f.env(path, as), extra...), "", sh, append([]string{"-c", `exec jj "$@"`, "jj"}, args...)...)
}

func (f *rolePushFixture) alone(as rolePushIdentity, args ...string) (code int, stdout, stderr string) {
	f.t.Helper()
	return f.aloneIn(f.repo, as, nil, args...)
}

func (f *rolePushFixture) aloneIn(dir string, as rolePushIdentity, extra []string, args ...string) (code int, stdout, stderr string) {
	f.t.Helper()
	return trailerRun(f.t, dir, append(f.env(f.setupPath, as), extra...), "", f.real, args...)
}

func (f *rolePushFixture) aloneSends(args []string) (code int, remotes []string) {
	f.t.Helper()
	code, _, stderr := f.alone(rolePushImplementer, append(slices.Clone(args), "--dry-run", "--ignore-working-copy")...)
	for line := range strings.SplitSeq(stderr, "\n") {
		if remote, ok := strings.CutPrefix(line, "Changes to push to "); ok {
			remotes = append(remotes, strings.TrimSuffix(remote, ":"))
		}
	}
	return code, remotes
}

func (f *rolePushFixture) write() {
	f.files++
	f.writeFile(filepath.Join(f.repo, "change-"+strconv.Itoa(f.files)+".txt"), "change "+strconv.Itoa(f.files)+"\n")
}

func (f *rolePushFixture) writeFile(path, content string) {
	f.t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f *rolePushFixture) read(rev string) rolePushChange {
	f.t.Helper()
	fields := strings.Fields(f.jj(rolePushImplementer, "--ignore-working-copy", "log", "-r", rev, "--no-graph", "-T", `change_id ++ " " ++ commit_id ++ "\n"`))
	if len(fields) != 2 {
		f.t.Fatalf("jj log -r %s read %q, want one commit", rev, fields)
	}
	return rolePushChange{change: fields[0], commit: fields[1]}
}

func (f *rolePushFixture) changeOf(commit string) string {
	f.t.Helper()
	out, err := f.runner(f.setupPath, rolePushImplementer).Try(f.repo, f.real, "--ignore-working-copy", "log", "-r", commit, "--no-graph", "-T", "change_id")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

func (f *rolePushFixture) commitOn(maker, describer rolePushIdentity, parent, message string) rolePushChange {
	f.t.Helper()
	f.jj(maker, "new", parent)
	f.write()
	f.jj(describer, "commit", "-m", message)
	return f.read("@-")
}

func (f *rolePushFixture) bookmark(name, rev string) {
	f.t.Helper()
	f.jj(rolePushImplementer, "bookmark", "set", name, "-r", rev)
}

func (f *rolePushFixture) track(name string) {
	f.t.Helper()
	f.bookmark(name, "main")
	f.jj(rolePushImplementer, "git", "push", "--bookmark", name)
}

func (f *rolePushFixture) op() string {
	f.t.Helper()
	return strings.TrimSpace(f.jj(rolePushImplementer, "--ignore-working-copy", "op", "log", "-n", "1", "--no-graph", "-T", "id"))
}

func (f *rolePushFixture) ops() int {
	f.t.Helper()
	return strings.Count(f.jj(rolePushImplementer, "--ignore-working-copy", "op", "log", "--no-graph", "-T", `"o\n"`), "\n")
}

func (f *rolePushFixture) metaedits() int {
	f.t.Helper()
	count := 0
	for line := range strings.SplitSeq(f.jj(rolePushImplementer, "--ignore-working-copy", "op", "log", "--no-graph", "-T", `description ++ "\n"`), "\n") {
		if strings.HasPrefix(line, "edit commit metadata") {
			count++
		}
	}
	return count
}

func (f *rolePushFixture) divergence() map[string]int {
	f.t.Helper()
	counts := map[string]int{}
	for _, change := range strings.Fields(f.jj(rolePushImplementer, "--ignore-working-copy", "log", "-r", "all()", "--no-graph", "-T", `if(divergent, change_id ++ "\n")`)) {
		counts[change]++
	}
	return counts
}

func (f *rolePushFixture) diverge(c rolePushChange, first, second string) (rolePushChange, rolePushChange) {
	f.t.Helper()
	op := f.op()
	f.jj(rolePushReviewer, "--at-op", op, "describe", "-r", c.commit, "-m", first)
	f.jj(rolePushReviewer, "--at-op", op, "describe", "-r", c.commit, "-m", second)
	f.jj(rolePushReviewer, "log", "-r", "@", "--no-graph", "-T", "commit_id")
	return f.titled(c.change, first), f.titled(c.change, second)
}

func (f *rolePushFixture) titled(change, message string) rolePushChange {
	f.t.Helper()
	title, _, _ := strings.Cut(message, "\n")
	for line := range strings.SplitSeq(f.jj(rolePushImplementer, "--ignore-working-copy", "log", "-r", "change_id("+change+")", "--no-graph", "-T", `commit_id ++ " " ++ description.first_line() ++ "\n"`), "\n") {
		if commit, first, ok := strings.Cut(line, " "); ok && first == title {
			return rolePushChange{change: change, commit: commit}
		}
	}
	f.t.Fatalf("change %s has no visible commit titled %q", change, title)
	return rolePushChange{}
}

var rolePushPlaceholder = regexp.MustCompile(`\{(commit|change|op):([^}]*)\}`)

func (f *rolePushFixture) resolve(args []string) []string {
	f.t.Helper()
	resolved := make([]string, len(args))
	for i, arg := range args {
		resolved[i] = rolePushPlaceholder.ReplaceAllStringFunc(arg, func(word string) string {
			parts := rolePushPlaceholder.FindStringSubmatch(word)
			switch parts[1] {
			case "commit":
				return f.read(parts[2]).commit
			case "change":
				return f.read(parts[2]).change
			}
			return f.op()
		})
	}
	return resolved
}

func (f *rolePushFixture) calls() []rolePushCall {
	f.t.Helper()
	data, err := os.ReadFile(f.log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		f.t.Fatal(err)
	}
	var calls []rolePushCall
	for record := range strings.SplitSeq(strings.TrimSuffix(string(data), "\036"), "\036") {
		fields := strings.Split(strings.TrimSuffix(record, "\037"), "\037")
		if len(fields) < 3 {
			f.t.Fatalf("the recording jj wrote %q", record)
		}
		start, errStart := strconv.ParseInt(fields[0], 10, 64)
		end, errEnd := strconv.ParseInt(fields[1], 10, 64)
		status, errStatus := strconv.Atoi(fields[2])
		if err := errors.Join(errStart, errEnd, errStatus); err != nil {
			f.t.Fatalf("the recording jj wrote %q: %v", record, err)
		}
		calls = append(calls, rolePushCall{start: start, end: end, status: status, args: fields[3:]})
	}
	return calls
}

func (f *rolePushFixture) forgetCalls() {
	f.t.Helper()
	if err := os.Remove(f.log); err != nil && !errors.Is(err, os.ErrNotExist) {
		f.t.Fatal(err)
	}
}

func (f *rolePushFixture) remote(name string) string {
	if name == "" || name == "origin" {
		return f.bare
	}
	return filepath.Join(f.root, name+".git")
}

func (f *rolePushFixture) addRemote(name string) {
	f.t.Helper()
	bare := f.remote(name)
	f.runner(f.setupPath, rolePushImplementer).Run(f.root, append([]string{f.git}, fixturegit.InitBare(bare, "main")[1:]...)...)
	f.jj(rolePushImplementer, "git", "remote", "add", name, bare)
}

type rolePushRemoteCommit struct{ id, name, email string }

func (f *rolePushFixture) remoteCommits(bare, ref string) (commits []rolePushRemoteCommit, ok bool) {
	f.t.Helper()
	run := f.runner(f.setupPath, rolePushImplementer)
	if _, err := run.Try(f.root, f.git, "--git-dir", bare, "rev-parse", "--verify", "--quiet", ref+"^{commit}"); err != nil {
		return nil, false
	}
	for line := range strings.SplitSeq(strings.TrimSpace(run.Out(f.root, f.git, "--git-dir", bare, "log", "--format=%H%x1f%an%x1f%ae", ref, "--not", f.seed)), "\n") {
		if line == "" {
			continue
		}
		fields := strings.Split(line, "\x1f")
		commits = append(commits, rolePushRemoteCommit{id: fields[0], name: fields[1], email: fields[2]})
	}
	return commits, true
}

type rolePushWant struct {
	by              rolePushIdentity
	exit            int
	refs            []rolePushRef
	rewrites        []rolePushRewrite
	others          bool
	same            map[string]rolePushIdentity
	diverges        bool
	metaedits       int
	table           bool
	cannotRead      rolePushCannotRead
	cannotReadNames string
	cannotSet       int
	cannotSetNames  string
	noMetaedit      bool
	ids             []rolePushIDs
	snapshots       rolePushSnapshots
	pushed          func(words []string)
}

type rolePushSnapshots int

const (
	rolePushSnapshotsUnread rolePushSnapshots = iota
	rolePushTakesNoSnapshot
	rolePushTakesOneSnapshot
)

type rolePushCannotRead int

const (
	rolePushReadsAll rolePushCannotRead = iota
	rolePushMayNotRead
	rolePushCannotReadIt
)

type rolePushRef struct {
	remote  string
	ref     string
	absent  bool
	commits []rolePushCommit
}

type rolePushCommit struct {
	change        string
	author        rolePushIdentity
	commit        string
	file, content string
	lacks         string
}

type rolePushRewrite struct {
	role        string
	author      rolePushIdentity
	change      string
	old         string
	rebased     bool
	snapshotted bool
}

type rolePushPrinted struct{ role, old, new string }

var rolePushRewriteLine = regexp.MustCompile(`^legion jj: ([a-z]+): ([0-9a-f]{40}) -> ([0-9a-f]{40})$`)

var rolePushFullID = regexp.MustCompile(`[0-9a-f]{40}`)

type rolePushIDs struct {
	argument              string
	commits, words, bound int
}

func rolePushOneIDLine(argument string) rolePushIDs {
	return rolePushIDs{argument: argument, commits: 1, words: 1, bound: rolePushRevisionBound}
}

var (
	rolePushIDsLine  = regexp.MustCompile(`^legion jj: revision ` + "`(.*)`" + ` names other commits after the step; the push gets the ([0-9]+) commit\(s\) it named before the step, as the step left them, by their ids, in ([0-9]+) word\(s\) of its option, each under ([0-9]+) bytes$`)
	rolePushNoneLine = regexp.MustCompile(`^legion jj: revision ` + "`(.*)`" + ` names other commits after the step; it named no commit before the step, so the push gets none\(\)$`)
)

func rolePushNumbers(parts ...string) []int {
	numbers := make([]int, len(parts))
	for i, part := range parts {
		numbers[i], _ = strconv.Atoi(part)
	}
	return numbers
}

const (
	rolePushCannotReadPrefix        = "legion jj: could not read what the push sends: "
	rolePushCannotSetPrefix         = "legion jj: could not set the author: "
	rolePushAsWrittenSuffix         = "; the push runs as written"
	rolePushAsWrittenIgnoringSuffix = rolePushAsWrittenSuffix + ", with --ignore-working-copy"
	rolePushTablePrefix             = "legion jj: " + rolePushVariable + " is "
	rolePushTableSuffix             = "; the push runs with no author step"
)

type rolePushLines struct {
	rewrites   []rolePushPrinted
	ids        []rolePushIDs
	cannotRead []string
	cannotSet  []string
	table      []string
	unknown    []string
}

func rolePushStepLines(stderr string) rolePushLines {
	var lines rolePushLines
	for line := range strings.SplitSeq(stderr, "\n") {
		if !strings.HasPrefix(line, "legion jj:") {
			continue
		}
		if parts := rolePushRewriteLine.FindStringSubmatch(line); parts != nil {
			lines.rewrites = append(lines.rewrites, rolePushPrinted{role: parts[1], old: parts[2], new: parts[3]})
			continue
		}
		if parts := rolePushIDsLine.FindStringSubmatch(line); parts != nil {
			n := rolePushNumbers(parts[2:]...)
			lines.ids = append(lines.ids, rolePushIDs{argument: parts[1], commits: n[0], words: n[1], bound: n[2]})
			continue
		}
		if parts := rolePushNoneLine.FindStringSubmatch(line); parts != nil {
			lines.ids = append(lines.ids, rolePushIDs{argument: parts[1]})
			continue
		}
		asWritten := strings.HasSuffix(line, rolePushAsWrittenSuffix) || strings.HasSuffix(line, rolePushAsWrittenIgnoringSuffix)
		switch {
		case strings.HasPrefix(line, rolePushCannotReadPrefix) && asWritten:
			lines.cannotRead = append(lines.cannotRead, line)
		case strings.HasPrefix(line, rolePushCannotSetPrefix) && asWritten:
			lines.cannotSet = append(lines.cannotSet, line)
		case strings.HasPrefix(line, rolePushTablePrefix) && strings.HasSuffix(line, rolePushTableSuffix):
			lines.table = append(lines.table, line)
		default:
			lines.unknown = append(lines.unknown, line)
		}
	}
	return lines
}

type rolePushRow struct {
	name      string
	args      []string
	setup     func(f *rolePushFixture) rolePushWant
	bothForms bool
}

func rolePushRun(t *testing.T, rows []rolePushRow) {
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rolePushForEach(t, row.bothForms, func(t *testing.T, form rolePushForm) {
				f := newRolePushFixture(t, form, rolePushRecords)
				want := row.setup(f)
				f.pushAndCheck(row.args, want)
			})
		})
	}
}

type rolePushArgsRow struct {
	name      string
	setup     func(f *rolePushFixture) ([]string, rolePushWant)
	bothForms bool
}

func rolePushRunArgs(t *testing.T, behaviour string, rows []rolePushArgsRow) {
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rolePushForEach(t, row.bothForms, func(t *testing.T, form rolePushForm) {
				f := newRolePushFixture(t, form, behaviour)
				args, want := row.setup(f)
				f.pushAndCheck(args, want)
			})
		})
	}
}

func (f *rolePushFixture) onlyRefs(want rolePushWant) {
	f.t.Helper()
	named := map[string]bool{"refs/heads/main": true}
	for _, ref := range want.refs {
		if ref.remote == "" && !ref.absent {
			named[ref.ref] = true
		}
	}
	for _, ref := range strings.Fields(f.runner(f.setupPath, rolePushImplementer).Out(f.root, f.git, "--git-dir", f.bare, "for-each-ref", "--format=%(refname)")) {
		if !named[ref] {
			f.t.Errorf("origin holds %s afterwards, a ref the push must not make", ref)
		}
	}
}

type rolePushNamedRow struct {
	name      string
	alone     bool
	setup     func(f *rolePushFixture) (args []string, want, alone rolePushWant)
	bothForms bool
}

func rolePushRunNamed(t *testing.T, rows []rolePushNamedRow) {
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rolePushForEach(t, row.bothForms, func(t *testing.T, form rolePushForm) {
				if row.alone {
					twin := newRolePushFixture(t, form, "")
					args, _, alone := row.setup(twin)
					divergent := twin.divergence()
					code, _, stderr := twin.alone(rolePushImplementer, args...)
					twin.check(alone, args, code, stderr, divergent, 0)
					twin.onlyRefs(alone)
				}
				f := newRolePushFixture(t, form, rolePushRecords)
				args, want, _ := row.setup(f)
				f.pushAndCheck(args, want)
				f.onlyRefs(want)
			})
		})
	}
}

func (f *rolePushFixture) pushAndCheck(args []string, want rolePushWant) {
	f.t.Helper()
	by := want.by
	if by == rolePushNobody {
		by = rolePushImplementer
	}
	resolved := f.resolve(args)
	divergent, edits := f.divergence(), 0
	if want.metaedits != 0 {
		edits = f.metaedits()
	}
	code, _, stderr := f.push(by, resolved...)
	f.check(want, resolved, code, stderr, divergent, edits)
}

func (f *rolePushFixture) check(want rolePushWant, args []string, code int, stderr string, divergent map[string]int, edits int) {
	t := f.t
	t.Helper()
	if code != want.exit {
		t.Fatalf("the push exited %d, want %d; it printed:\n%s", code, want.exit, stderr)
	}
	landed := map[string][]rolePushRemoteCommit{}
	for _, ref := range want.refs {
		f.checkRef(ref, landed, stderr)
	}
	lines := rolePushStepLines(stderr)
	for _, line := range lines.unknown {
		t.Errorf("the push printed %q, a line of legion jj's of no known kind", line)
	}
	if want.table && len(lines.table) != 1 || !want.table && len(lines.table) != 0 {
		t.Errorf("the push printed %q about the table, want %v for one line; it printed:\n%s", lines.table, want.table, stderr)
	}
	switch {
	case want.cannotRead == rolePushReadsAll && len(lines.cannotRead) != 0,
		want.cannotRead == rolePushMayNotRead && len(lines.cannotRead) > 1,
		want.cannotRead == rolePushCannotReadIt && len(lines.cannotRead) != 1:
		t.Errorf("the push printed %q of a dry run the step could not read, want %s; it printed:\n%s", lines.cannotRead, [...]string{"none", "none or one", "one"}[want.cannotRead], stderr)
	}
	for _, line := range lines.cannotRead {
		if !strings.Contains(line, want.cannotReadNames) {
			t.Errorf("the push printed %q, want the line to name %q", line, want.cannotReadNames)
		}
	}
	if len(lines.cannotSet) != want.cannotSet {
		t.Errorf("the push printed %q of an author the step could not set, want %d such lines; it printed:\n%s", lines.cannotSet, want.cannotSet, stderr)
	}
	for _, line := range lines.cannotSet {
		if !strings.Contains(line, want.cannotSetNames) {
			t.Errorf("the push printed %q, want the line to name %q", line, want.cannotSetNames)
		}
	}
	if !slices.Equal(lines.ids, want.ids) {
		t.Errorf("the push printed %v of a revision it gives as ids, want exactly %v; it printed:\n%s", lines.ids, want.ids, stderr)
	}
	f.checkRewrites(want, lines.rewrites, landed, stderr)
	for commit, author := range want.same {
		f.checkSame(commit, author)
	}
	if !want.diverges {
		if after := f.divergence(); !maps.Equal(divergent, after) {
			t.Errorf("the visible commits of each divergent change were %v before the push and %v after it, want no change made divergent", divergent, after)
		}
	}
	if want.metaedits != 0 {
		if got := f.metaedits() - edits; got != want.metaedits {
			t.Errorf("the push added %d metaedit operations, want %d", got, want.metaedits)
		}
	}
	calls := f.calls()
	if want.noMetaedit {
		for _, call := range calls {
			if call.has("metaedit") {
				t.Errorf("the recording jj ran %q, want no metaedit", call.args)
			}
		}
	}
	if want.snapshots != rolePushSnapshotsUnread || want.pushed != nil || slices.ContainsFunc(calls, rolePushCall.realPush) {
		push := f.oneRealPush(calls)
		var taken [][]string
		for _, call := range calls[:push] {
			if !call.has("--ignore-working-copy") {
				taken = append(taken, call.args)
			}
		}
		if want.snapshots != rolePushSnapshotsUnread {
			if n := int(want.snapshots - rolePushTakesNoSnapshot); len(taken) != n {
				t.Errorf("the step ran %q with no --ignore-working-copy, want %d such command(s), each a snapshot of the working copy", taken, n)
			}
		}
		suffix := rolePushAsWrittenSuffix
		if len(taken) > 0 {
			suffix = rolePushAsWrittenIgnoringSuffix
		}
		for _, line := range slices.Concat(lines.cannotRead, lines.cannotSet) {
			if !strings.HasSuffix(line, suffix) {
				t.Errorf("the push printed %q, want it to end %q", line, suffix)
			}
		}
		f.checkIgnoring(args, calls[push].args, len(taken))
		if f.form == rolePushPod {
			f.checkPodLayer(calls[push].args)
		}
		if want.pushed != nil {
			want.pushed(calls[push].args)
		}
	}
}

func (f *rolePushFixture) checkIgnoring(args, pushed []string, snapshots int) {
	f.t.Helper()
	count := func(words []string) int {
		n := 0
		for _, word := range words {
			if word == "--ignore-working-copy" {
				n++
			}
		}
		return n
	}
	switch got, written := count(pushed), count(args); {
	case snapshots > 0 && (len(pushed) == 0 || pushed[0] != "--ignore-working-copy" || got != 1):
		f.t.Errorf("the real push ran with %q after the step's snapshot, want --ignore-working-copy as its first word and nowhere else", pushed)
	case snapshots == 0 && got != written:
		f.t.Errorf("the real push ran with %q, which holds --ignore-working-copy %d times, after no snapshot of the step's; want it %d times, as the role wrote it in %q", pushed, got, written, args)
	}
}

func (f *rolePushFixture) pushedAfterSnapshot(args []string) func(words []string) {
	return func(words []string) {
		if written := slices.Concat([]string{"--ignore-working-copy"}, args); !slices.Equal(f.written(words), written) {
			f.t.Errorf("the real push ran with %q, want the step's --ignore-working-copy, then the role's own words: %q", words, written)
		}
	}
}

func (f *rolePushFixture) written(words []string) []string {
	kept := make([]string, 0, len(words))
	first := true
	for i := 0; i < len(words); i++ {
		word := words[i]
		if !slices.Contains(f.podForces, word) {
			kept = append(kept, word)
			continue
		}
		was := first
		first = false
		switch n := len(kept); {
		case was && i+1 < len(words) && words[i+1] == "--config-file=/dev/null":
			i++
		case !was && n > 0 && kept[n-1] == "--config-file=/dev/null":
			kept = kept[:n-1]
		default:
			kept = append(kept, word)
		}
	}
	return kept
}

func (f *rolePushFixture) checkPodLayer(pushed []string) {
	f.t.Helper()
	words := pushed
	if len(words) > 0 && words[0] == "--ignore-working-copy" {
		words = words[1:]
	}
	if len(words) < 2 || !slices.Contains(f.podForces, words[0]) || words[1] != "--config-file=/dev/null" {
		f.t.Errorf("the real push ran with %q, want the pod's jj's first layer, one of %q then --config-file=/dev/null, in front of the role's words", pushed, f.podForces)
	}
}

func (f *rolePushFixture) oneRealPush(calls []rolePushCall) int {
	f.t.Helper()
	push := slices.IndexFunc(calls, rolePushCall.realPush)
	if push < 0 || slices.ContainsFunc(calls[push+1:], rolePushCall.realPush) {
		f.t.Fatalf("the recording jj ran %v, want one real push", calls)
	}
	return push
}

func (f *rolePushFixture) checkRef(ref rolePushRef, landed map[string][]rolePushRemoteCommit, stderr string) {
	t := f.t
	t.Helper()
	bare := f.remote(ref.remote)
	got, ok := f.remoteCommits(bare, ref.ref)
	if ref.absent {
		if ok {
			t.Errorf("%s holds %s afterwards, %v, want none; the push printed:\n%s", filepath.Base(bare), ref.ref, got, stderr)
		}
		return
	}
	if !ok {
		t.Errorf("%s holds no %s afterwards; the push printed:\n%s", filepath.Base(bare), ref.ref, stderr)
		return
	}
	if len(got) != len(ref.commits) {
		t.Errorf("%s %s holds %d commits above the seed, %v, want %d; the push printed:\n%s", filepath.Base(bare), ref.ref, len(got), got, len(ref.commits), stderr)
		return
	}
	run := f.runner(f.setupPath, rolePushImplementer)
	for i, w := range ref.commits {
		g := got[i]
		change := f.changeOf(g.id)
		if change != w.change {
			t.Errorf("%s %s's commit %d is %s of change %q, want a commit of %s", filepath.Base(bare), ref.ref, i, g.id, change, w.change)
		}
		if w.author != rolePushNobody && (g.name != w.author.name || g.email != w.author.email) {
			t.Errorf("%s %s's commit %d, %s, has author %s <%s>, want %s <%s>; the push printed:\n%s", filepath.Base(bare), ref.ref, i, g.id, g.name, g.email, w.author.name, w.author.email, stderr)
		}
		if w.commit != "" && g.id != w.commit {
			t.Errorf("%s %s's commit %d is %s, want %s, unchanged", filepath.Base(bare), ref.ref, i, g.id, w.commit)
		}
		if w.file != "" {
			if out, err := run.Try(f.root, f.git, "--git-dir", bare, "show", g.id+":"+w.file); err != nil || out != w.content {
				t.Errorf("%s %s's commit %d holds %s = %q (%v), want %q", filepath.Base(bare), ref.ref, i, w.file, out, err, w.content)
			}
		}
		if w.lacks != "" {
			if out, err := run.Try(f.root, f.git, "--git-dir", bare, "show", g.id+":"+w.lacks); err == nil {
				t.Errorf("%s %s's commit %d holds %s = %q, want no such file", filepath.Base(bare), ref.ref, i, w.lacks, out)
			}
		}
		landed[change] = append(landed[change], g)
	}
}

func (f *rolePushFixture) checkRewrites(want rolePushWant, printed []rolePushPrinted, landed map[string][]rolePushRemoteCommit, stderr string) {
	t := f.t
	t.Helper()
	if !want.others && len(printed) != len(want.rewrites) {
		t.Errorf("the push printed %d rewrites, %v, want %d, one for each of %v; it printed:\n%s", len(printed), printed, len(want.rewrites), want.rewrites, stderr)
	}
	used := make([]bool, len(printed))
	for _, w := range want.rewrites {
		found := false
		for i, p := range printed {
			if used[i] || p.role != w.role || (p.old != w.old && !w.rebased && !w.snapshotted) {
				continue
			}
			if f.changeOf(p.old) != w.change || f.changeOf(p.new) != w.change {
				continue
			}
			if !slices.Contains(landed[w.change], rolePushRemoteCommit{id: p.new, name: w.author.name, email: w.author.email}) {
				continue
			}
			used[i], found = true, true
			break
		}
		if !found {
			t.Errorf("the push printed no line `legion jj: %s: %s -> <the commit of change %s the remote got>`; it printed:\n%s", w.role, w.old, w.change, stderr)
		}
	}
	for _, p := range printed {
		if _, kept := want.same[p.old]; kept {
			t.Errorf("the push rewrote %s, a commit it must leave as it is", p.old)
		}
	}
}

func (f *rolePushFixture) checkSame(commit string, author rolePushIdentity) {
	f.t.Helper()
	got := f.jj(rolePushImplementer, "--ignore-working-copy", "log", "-r", commit, "--no-graph", "-T", `hidden ++ "\n" ++ author.name() ++ "\n" ++ author.email() ++ "\n"`)
	if want := "false\n" + author.name + "\n" + author.email + "\n"; got != want {
		f.t.Errorf("commit %s afterwards: hidden, author name and email %q, want it visible with author %s <%s>", commit, got, author.name, author.email)
	}
}

func rolePushSends(ref string, c rolePushChange, role string, author rolePushIdentity) rolePushWant {
	return rolePushWant{
		refs:     []rolePushRef{{ref: "refs/heads/" + ref, commits: []rolePushCommit{{change: c.change, author: author}}}},
		rewrites: []rolePushRewrite{{role: role, author: author, change: c.change, old: c.commit}},
	}
}

type rolePushWaitingForm struct {
	name              string
	args              []string
	ref               string
	bookmark, tracked bool
}

var rolePushWaitingChange = rolePushWaitingForm{name: "-c @", args: []string{"git", "push", "-c", "@"}}

var rolePushWaitingForms = []rolePushWaitingForm{
	{name: "--bookmark on @", args: rolePushBookmark, ref: "legion/K-1", bookmark: true},
	rolePushWaitingChange,
	{name: "--named x=@", args: []string{"git", "push", "--named", "x=@"}, ref: "x"},
	{name: "-r @ with a bookmark on @", args: []string{"git", "push", "-r", "@"}, ref: "legion/K-1", bookmark: true, tracked: true},
	{name: "no argument with the tracked bookmark on @", args: []string{"git", "push"}, ref: "legion/K-1", bookmark: true, tracked: true},
}

const rolePushWaitingContent = "a write no command has snapshotted\n"

func rolePushWaitingRow(form rolePushWaitingForm, rewrite bool) rolePushRow {
	row := "@ by the other role with a waiting write, " + form.name
	if !rewrite {
		row = "@ by its trailer's role with a waiting write, " + form.name
	}
	return rolePushRow{name: row, args: form.args, setup: func(f *rolePushFixture) rolePushWant {
		_, want := f.waiting(form, rewrite)
		return want
	}}
}

func (f *rolePushFixture) waiting(form rolePushWaitingForm, rewrite bool) (rolePushChange, rolePushWant) {
	f.t.Helper()
	maker := rolePushReviewer
	if !rewrite {
		maker = rolePushImplementer
	}
	if form.tracked {
		f.track("legion/K-1")
	}
	f.jj(maker, "new", "main")
	f.jj(rolePushImplementer, "describe", "-m", rolePushMessage("work in @", "implementer"))
	if form.bookmark {
		f.bookmark("legion/K-1", "@")
	}
	c := f.read("@")
	f.writeFile(filepath.Join(f.repo, "waiting.txt"), rolePushWaitingContent)
	ref := form.ref
	if ref == "" {
		ref = "push-" + c.change[:12]
	}
	sent := rolePushCommit{change: c.change, author: rolePushImplementer, file: "waiting.txt", content: rolePushWaitingContent}
	ignores := slices.Contains(form.args, "--ignore-working-copy")
	if ignores {
		sent = rolePushCommit{change: c.change, author: rolePushImplementer, lacks: "waiting.txt"}
	}
	want := rolePushWant{refs: []rolePushRef{{ref: "refs/heads/" + ref, commits: []rolePushCommit{sent}}}}
	if rewrite {
		want.rewrites = []rolePushRewrite{{role: "implementer", author: rolePushImplementer, change: c.change, old: c.commit, snapshotted: !ignores}}
	}
	return c, want
}

const rolePushHostJJ = `#!/bin/sh
depth=${HOST_JJ_DEPTH:-0}
if [ "$depth" -ge 3 ]; then
  echo "legion test: the host's jj ran $depth times in one chain" >&2
  exit 97
fi
HOST_JJ_DEPTH=$((depth + 1))
export HOST_JJ_DEPTH
exec jj "$@"
`

func rolePushHostPath(f *rolePushFixture) string {
	host := filepath.Join(f.root, "host")
	f.script(host, "jj", rolePushHostJJ)
	if f.form == rolePushTmux {
		return f.install(host+":"+f.after) + ":" + host + ":" + f.after
	}
	return f.formDir + ":" + host + ":" + f.after
}
