package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// Fixture capture commands (run from packages/envoy with base and head set to
// the paths of envoy-dispatch built at the merge base and at the head of the
// mounted-path change, respectively):
//
//	"$base" settings | jq '.settings |= .[0:3]' > cmd/dispatch-readme-guard/testdata/settings.json
//	"$base" openapi --version 1 --out - | jq '{openapi, paths: (.paths | with_entries(select(.key | test("^/api/v1/limits$|^/api/v1/issues/\\{key\\}$|^/api/v1/live/_test/disconnect$"))))}' > cmd/dispatch-readme-guard/testdata/openapi-v1.json
//	"$base" openapi --version 2 --out - | jq '{openapi, paths: (.paths | with_entries(select(.key | test("^/api/v2/limit-set$|^/api/v2/issues/\\{key\\}$|^/api/v2/_test/live/disconnect$"))))}' > cmd/dispatch-readme-guard/testdata/openapi-v2.json
//	"$head" mounted-paths > cmd/dispatch-readme-guard/testdata/mounted-paths.json

type guardFixture struct {
	t          *testing.T
	base, head map[string][]byte
	// at holds the tables the server built at a commit prints. A commit it
	// does not hold prints base's, and the checkout's tree (an empty commit)
	// prints head's.
	at map[string]map[string][]byte
	// binaries holds the commit each binary the builder made was built at.
	binaries       map[string]string
	compared       [][2]string
	failBuildOn    string
	diffCode       int
	migrationDiff  string
	migrationCode  int
	migrationCalls int
	baseTooOld     bool
}

func newGuardFixture(t *testing.T) *guardFixture {
	t.Helper()
	f := &guardFixture{t: t, base: map[string][]byte{}, head: map[string][]byte{}, at: map[string]map[string][]byte{}, binaries: map[string]string{}, diffCode: 1}
	for _, name := range []string{"settings", "openapi-v1", "openapi-v2", "mounted-paths"} {
		data, err := os.ReadFile(filepath.Join("testdata", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		f.base[name], f.head[name] = data, data
	}
	return f
}

// build records the base and head of each comparison, and fails one whose
// base is failBuildOn.
func (f *guardFixture) build(_, base, head, tmp string, _ commandRunner) error {
	f.compared = append(f.compared, [2]string{base, head})
	if base == f.failBuildOn {
		return errors.New("build base envoy-dispatch: exit 1: the fixture's build fails")
	}
	f.binaries[filepath.Join(tmp, "base")] = base
	f.binaries[filepath.Join(tmp, "head")] = head
	return nil
}

func (f *guardFixture) tablesAt(commit string) map[string][]byte {
	if commit == "" {
		return f.head
	}
	if tables, ok := f.at[commit]; ok {
		return tables
	}
	return f.base
}

func (f *guardFixture) runCommand(dir, name string, args ...string) ([]byte, string, int) {
	if name == "git" {
		switch {
		case slices.Equal(args, []string{"rev-parse", "--show-toplevel"}):
			return []byte("/repo\n"), "", 0
		case slices.Equal(args, []string{"-C", "/repo", "rev-parse", "--verify", "--quiet", "--end-of-options", "base-ref^{commit}"}):
			return []byte("base-sha\n"), "", 0
		case slices.Equal(args, []string{"-C", "/repo", "diff", "--quiet", "base-sha", "--", readme}):
			return nil, "", f.diffCode
		case slices.Equal(args, []string{"-C", "/repo", "diff", "--name-only", "-z", "--no-renames", "--diff-filter=A", "base-sha", "--", migrationsDir}):
			f.migrationCalls++
			return []byte(f.migrationDiff), "", f.migrationCode
		}
	} else if commit, built := f.binaries[name]; built {
		tables := f.tablesAt(commit)
		switch strings.Join(args, " ") {
		case "settings":
			return tables["settings"], "", 0
		case "openapi --version 1 --out -":
			return tables["openapi-v1"], "", 0
		case "openapi --version 2 --out -":
			return tables["openapi-v2"], "", 0
		case "mounted-paths":
			if filepath.Base(name) == "base" && f.baseTooOld {
				return nil, `envoy-dispatch: unknown subcommand "mounted-paths"`, 2
			}
			return tables["mounted-paths"], "", 0
		}
	}
	f.t.Fatalf("unexpected command in %q: %s %v", dir, name, args)
	return nil, "", -1
}

func (f *guardFixture) editHead(table string, edit func(map[string]any)) {
	f.t.Helper()
	var doc map[string]any
	if err := json.Unmarshal(f.head[table], &doc); err != nil {
		f.t.Fatal(err)
	}
	edit(doc)
	data, err := json.Marshal(doc)
	if err != nil {
		f.t.Fatal(err)
	}
	f.head[table] = data
}

func (f *guardFixture) addRoute(version, method, path string, operation map[string]any) {
	f.editHead("openapi-"+version, func(doc map[string]any) {
		doc["paths"].(map[string]any)[path] = map[string]any{method: operation}
	})
}

func (f *guardFixture) addSetting(name string) {
	f.editHead("settings", func(doc map[string]any) {
		doc["settings"] = append(doc["settings"].([]any), map[string]any{"name": name})
	})
}

func (f *guardFixture) addMountedPath(mux, method, pattern string) {
	f.editHead("mounted-paths", func(doc map[string]any) {
		doc["paths"] = append(doc["paths"].([]any), map[string]any{
			"package": "cmd/dispatch", "mux": mux, "method": method, "pattern": pattern,
		})
	})
}

func (f *guardFixture) check(wantCode int, wantText ...string) {
	f.t.Helper()
	assertRun(f.t, []string{"--base", "base-ref"}, noEvent, f.runCommand, f.build, wantCode, wantText...)
}

func (f *guardFixture) checkWithoutBuild(wantCode int, wantText ...string) {
	f.t.Helper()
	f.check(wantCode, wantText...)
	if len(f.compared) != 0 {
		f.t.Errorf("invoked the builder %d times, want 0", len(f.compared))
	}
}

func assertRun(t *testing.T, args []string, getenv environment, command commandRunner, build binaryBuilder, wantCode int, wantText ...string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, getenv, &stdout, &stderr, command, build)
	if code != wantCode {
		t.Errorf("exit = %d, want %d\nstdout: %s\nstderr: %s", code, wantCode, &stdout, &stderr)
	}
	out := stdout.String() + stderr.String()
	for _, text := range wantText {
		if !strings.Contains(out, text) {
			t.Errorf("output %q does not contain %q", out, text)
		}
	}
}

// noEvent is the environment of a run outside GitHub Actions, such as a
// developer's: it names no event and no ref.
func noEvent(string) string { return "" }

// githubRun is the environment GitHub Actions gives each step of a run of
// event on ref.
func githubRun(event, ref string) environment {
	return func(name string) string {
		switch name {
		case "GITHUB_EVENT_NAME":
			return event
		case "GITHUB_REF":
			return ref
		}
		return ""
	}
}

func TestNewRouteWithREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	f.check(1, readme, "v2 GET /api/v2/new-route")
}

func TestNewSettingWithREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.addSetting("DISPATCH_NEW_SETTING")
	f.check(1, readme, "DISPATCH_NEW_SETTING")
}

func TestNewMountedPathWithREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.addMountedPath("process", "GET", "/new-mounted-path")
	f.check(1, readme, "process GET /new-mounted-path")
}

func TestNewTestHookWithREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.addRoute("v1", "post", "/api/v1/live/_test/new-hook", map[string]any{"x-test-hook": true})
	f.check(1, readme, "v1 POST /api/v1/live/_test/new-hook")
}

func TestNewMigrationsWithREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.migrationDiff = migrationsDir + "0002_second.up.sql\x00" + migrationsDir + "0001_first.up.sql\x00"
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	f.addSetting("DISPATCH_NEW_SETTING")
	f.addMountedPath("process", "GET", "/new-mounted-path")
	f.check(1, readme, "  migration 0001_first.up.sql\n"+
		"  migration 0002_second.up.sql\n"+
		"  mounted path process GET /new-mounted-path\n"+
		"  route v2 GET /api/v2/new-route\n"+
		"  setting DISPATCH_NEW_SETTING\n")
	if f.migrationCalls != 1 {
		t.Errorf("listed migrations %d times, want 1", f.migrationCalls)
	}
}

func TestRemovedRouteDoesNotHideNewRoute(t *testing.T) {
	f := newGuardFixture(t)
	f.editHead("openapi-v1", func(doc map[string]any) {
		delete(doc["paths"].(map[string]any), "/api/v1/limits")
	})
	f.addRoute("v1", "get", "/api/v1/new-route", map[string]any{})
	f.check(1, readme, "v1 GET /api/v1/new-route")
}

func TestNewRouteWithoutREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.diffCode = 0
	f.addRoute("v1", "get", "/api/v1/new-route", map[string]any{})
	f.checkWithoutBuild(0, "ok")
}

func TestNewSettingWithoutREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.diffCode = 0
	f.addSetting("DISPATCH_NEW_SETTING")
	f.checkWithoutBuild(0, "ok")
}

func TestNewMountedPathWithoutREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.diffCode = 0
	f.addMountedPath("process", "GET", "/new-mounted-path")
	f.checkWithoutBuild(0, "ok")
}

func TestNewMigrationWithoutREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.diffCode = 0
	f.migrationDiff = migrationsDir + "0001_new.up.sql\x00"
	f.checkWithoutBuild(0, "ok")
	if f.migrationCalls != 0 {
		t.Errorf("listed migrations %d times, want 0", f.migrationCalls)
	}
}

func TestREADMEEditAlone(t *testing.T) {
	f := newGuardFixture(t)
	f.check(0, "ok")
	if len(f.compared) != 1 {
		t.Errorf("invoked the builder %d times, want 1", len(f.compared))
	}
}

func TestChangedRouteDescriptionWithREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.editHead("openapi-v1", func(doc map[string]any) {
		path := doc["paths"].(map[string]any)["/api/v1/limits"].(map[string]any)
		path["get"].(map[string]any)["description"] = "New description."
	})
	f.check(0, "ok")
}

func TestMovedMountedPathWithREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.editHead("mounted-paths", func(doc map[string]any) {
		doc["paths"].([]any)[0].(map[string]any)["package"] = "internal/dispatch/newpackage"
	})
	f.check(0, "ok")
}

func TestMethodCaseAndPathMetadataDoNotAddRoutes(t *testing.T) {
	f := newGuardFixture(t)
	f.editHead("openapi-v1", func(doc map[string]any) {
		path := doc["paths"].(map[string]any)["/api/v1/limits"].(map[string]any)
		path["GET"] = path["get"]
		delete(path, "get")
		path["parameters"] = []any{}
		path["summary"] = "New summary."
	})
	f.check(0, "ok")
}

func gitForTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func scratchRepository(t *testing.T) string {
	t.Helper()
	checkout := testcheckout.Dir(t)
	base := gitForTest(t, checkout, "rev-parse", "HEAD")
	objects := gitForTest(t, checkout, "rev-parse", "--path-format=absolute", "--git-path", "objects")
	root := t.TempDir()
	gitForTest(t, root, "init", "--quiet")
	// Reuse the existing commit without copying its objects or relying on a
	// branch or on history beyond the shallow checkout CI provides.
	alternates := filepath.Join(root, ".git/objects/info/alternates")
	if err := os.WriteFile(alternates, []byte(objects+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitForTest(t, root, "read-tree", base)
	gitForTest(t, root, "checkout-index", "--", readme)
	if err := os.WriteFile(filepath.Join(root, readme), []byte("Edited README.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(filepath.Join(root, "packages/envoy"))
	return base
}

func gitWithFixtures(f *guardFixture) commandRunner {
	return func(dir, name string, args ...string) ([]byte, string, int) {
		if name == "git" {
			return execute(dir, name, args...)
		}
		return f.runCommand(dir, name, args...)
	}
}

func TestFindsREADMEEditFromEnvoyDirectory(t *testing.T) {
	f := newGuardFixture(t)
	f.addRoute("v1", "get", "/api/v1/new-route", map[string]any{})
	base := scratchRepository(t)
	assertRun(t, []string{"--base", base}, noEvent, gitWithFixtures(f), f.build, 1, readme, "v1 GET /api/v1/new-route")
}

func TestFindsNewMigrationFromEnvoyDirectory(t *testing.T) {
	f := newGuardFixture(t)
	base := scratchRepository(t)
	root := gitForTest(t, "", "rev-parse", "--show-toplevel")
	const name = "999999_readme_guard_test.up.sql"
	path := filepath.Join(root, "packages/envoy/internal/dispatch/store/migrations", name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("SELECT 1;\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitForTest(t, root, "add", "--", path)
	assertRun(t, []string{"--base", base}, noEvent, gitWithFixtures(f), f.build, 1, readme, "migration "+name)
}

// commitForTest commits paths onto parent, or as a root commit where parent is
// empty, with git's plumbing and makes the commit HEAD, so no hook or signing
// setting of this machine has a say.
func commitForTest(t *testing.T, root, parent, message string, paths ...string) string {
	t.Helper()
	gitForTest(t, root, append([]string{"add", "--"}, paths...)...)
	args := []string{"-c", "user.name=readme guard test", "-c", "user.email=readme-guard@example.invalid",
		"commit-tree", gitForTest(t, root, "write-tree"), "-m", message}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	commit := gitForTest(t, root, args...)
	gitForTest(t, root, "update-ref", "HEAD", commit)
	return commit
}

// scratchMain answers a scratch repository's root and base, onto which a test
// commits the merged changes main holds after a push.
func scratchMain(t *testing.T) (root, base string) {
	t.Helper()
	base = scratchRepository(t)
	return gitForTest(t, "", "rev-parse", "--show-toplevel"), base
}

// merge commits one merged change onto parent in the scratch repository at
// root and makes it HEAD: a source file of its own, and a README edit where
// editREADME is set. The server built at the commit prints head's tables as
// they stand.
func (f *guardFixture) merge(root, parent, subject string, editREADME bool) string {
	f.t.Helper()
	source := filepath.Join(root, "packages/envoy/cmd/dispatch", fmt.Sprintf("readme_guard_test_%d.go", len(f.at)))
	if err := os.WriteFile(source, []byte("package main\n"), 0o644); err != nil {
		f.t.Fatal(err)
	}
	paths := []string{source}
	if editREADME {
		path := filepath.Join(root, readme)
		if err := os.WriteFile(path, []byte(subject+"\n"), 0o644); err != nil {
			f.t.Fatal(err)
		}
		paths = append(paths, path)
	}
	commit := commitForTest(f.t, root, parent, subject, paths...)
	f.at[commit] = maps.Clone(f.head)
	return commit
}

// twoMergedChanges commits two merged changes onto a scratch repository's
// base, as main holds them after a push of both, and answers the repository's
// root and that base: the first change adds a route, the second edits the
// README. Neither alone is refused; the range holds both.
func twoMergedChanges(t *testing.T, f *guardFixture) (root, base string) {
	t.Helper()
	root, base = scratchMain(t)
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	route := f.merge(root, base, "Add a route", false)
	f.merge(root, route, "Edit the README", true)
	return root, base
}

var mainDispatch = githubRun("workflow_dispatch", "refs/heads/main")

func shortSHA(t *testing.T, commit string) string {
	t.Helper()
	return gitForTest(t, "", "rev-parse", "--short", commit)
}

// refusalOf is what the guard prints when it refuses commit, with subject, for
// adding identities.
func refusalOf(t *testing.T, commit, subject string, identities ...string) string {
	t.Helper()
	text := "dispatch-readme-guard: " + shortSHA(t, commit) + " " + subject +
		": leave " + readme + " unchanged when adding these identities:\n"
	for _, id := range identities {
		text += "  " + id + "\n"
	}
	return text
}

func TestMainDispatchJudgesEachMergedChangeAlone(t *testing.T) {
	f := newGuardFixture(t)
	_, base := twoMergedChanges(t, f)
	assertRun(t, []string{"--base", base}, mainDispatch, gitWithFixtures(f), f.build, 0, "dispatch-readme-guard: ok")
	// Only the README's commit builds: its first parent, and the checkout.
	if want := [][2]string{{gitForTest(t, "", "rev-parse", "HEAD^"), ""}}; !slices.Equal(f.compared, want) {
		t.Errorf("built %q, want %q", f.compared, want)
	}
}

func TestMainDispatchStillRefusesAMergedChangeThatAddsARouteAndEditsTheREADME(t *testing.T) {
	f := newGuardFixture(t)
	root, base := scratchMain(t)
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	both := f.merge(root, base, "Add a route and edit the README", true)
	f.merge(root, both, "Change a source file", false)
	assertRun(t, []string{"--base", base}, mainDispatch, gitWithFixtures(f), f.build, 1, readme, "route v2 GET /api/v2/new-route")
}

// Each refused commit is named by its short sha and subject, with only what it
// added itself.
func TestMainDispatchNamesEachRefusedCommitWithWhatItAdded(t *testing.T) {
	f := newGuardFixture(t)
	root, base := scratchMain(t)
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	route := f.merge(root, base, "Add a route and edit the README", true)
	source := f.merge(root, route, "Change a source file", false)
	f.addSetting("DISPATCH_NEW_SETTING")
	setting := f.merge(root, source, "Add a setting and edit the README", true)
	assertRun(t, []string{"--base", base}, mainDispatch, gitWithFixtures(f), f.build, 1,
		refusalOf(t, route, "Add a route and edit the README", "route v2 GET /api/v2/new-route")+
			refusalOf(t, setting, "Add a setting and edit the README", "setting DISPATCH_NEW_SETTING"))
}

// A commit the guard could not check makes the exit 2, and the others are
// still judged and reported.
func TestMainDispatchThatCannotCheckACommitExits2(t *testing.T) {
	f := newGuardFixture(t)
	root, base := scratchMain(t)
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	route := f.merge(root, base, "Add a route and edit the README", true)
	f.failBuildOn = route
	again := f.merge(root, route, "Edit the README again", true)
	assertRun(t, []string{"--base", base}, mainDispatch, gitWithFixtures(f), f.build, 2,
		refusalOf(t, route, "Add a route and edit the README", "route v2 GET /api/v2/new-route"),
		"dispatch-readme-guard: "+shortSHA(t, again)+" Edit the README again: build base envoy-dispatch: exit 1")
}

// A checkout that holds HEAD alone, as a shallow fetch leaves it, shows HEAD
// with no parent, and the guard judges no range it cannot read whole.
func TestMainDispatchOfAShallowCheckoutExits2(t *testing.T) {
	f := newGuardFixture(t)
	root, base := twoMergedChanges(t, f)
	head := gitForTest(t, "", "rev-parse", "HEAD")
	shallow := filepath.Join(root, ".git/shallow")
	if err := os.WriteFile(shallow, []byte(head+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	assertRun(t, []string{"--base", base}, mainDispatch, gitWithFixtures(f), f.build, 2,
		"dispatch-readme-guard: "+shortSHA(t, head)+" Edit the README: its first parent is not in this checkout")
	if len(f.compared) != 0 {
		t.Errorf("invoked the builder %d times, want 0", len(f.compared))
	}
}

func TestEveryOtherRunOfSeveralMergedChangesIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name   string
		getenv environment
	}{
		{"pull request", githubRun("pull_request", "refs/pull/1/merge")},
		{"merge group", githubRun("merge_group", "refs/heads/gh-readonly-queue/main/pr-1-0123456789abcdef0123456789abcdef01234567")},
		{"dispatch of a branch", githubRun("workflow_dispatch", "refs/heads/readme-guard")},
		{"schedule on main", githubRun("schedule", "refs/heads/main")},
		{"developer", noEvent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newGuardFixture(t)
			_, base := twoMergedChanges(t, f)
			assertRun(t, []string{"--base", base}, tc.getenv, gitWithFixtures(f), f.build, 1, readme, "v2 GET /api/v2/new-route")
		})
	}
}

// Each side is built in a worktree of its own commit, and an empty head where
// the checkout stands; no worktree outlives the build.
func TestBuildsEachSideAtItsOwnCommit(t *testing.T) {
	root := t.TempDir()
	gitForTest(t, root, "init", "--quiet")
	side := filepath.Join(root, "packages/envoy/side")
	write := func(text string) {
		t.Helper()
		if err := os.WriteFile(side, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(side), 0o755); err != nil {
		t.Fatal(err)
	}
	write("parent")
	parent := commitForTest(t, root, "", "Parent", side)
	write("child")
	child := commitForTest(t, root, parent, "Child", side)
	write("tree")
	built := map[string]string{}
	command := func(dir, name string, args ...string) ([]byte, string, int) {
		if name != "go" {
			return execute(dir, name, args...)
		}
		text, err := os.ReadFile(filepath.Join(dir, "side"))
		if err != nil {
			return nil, err.Error(), 1
		}
		built[filepath.Base(args[2])] = string(text)
		return nil, "", 0
	}
	for _, tc := range []struct{ head, want string }{{child, "child"}, {"", "tree"}} {
		clear(built)
		if err := buildDispatchBinaries(root, parent, tc.head, t.TempDir(), command); err != nil {
			t.Fatal(err)
		}
		if want := map[string]string{"base": "parent", "head": tc.want}; !maps.Equal(built, want) {
			t.Errorf("head %q: built from %v, want %v", tc.head, built, want)
		}
	}
	if list := gitForTest(t, root, "worktree", "list", "--porcelain"); strings.Count(list, "worktree ") != 1 {
		t.Errorf("worktrees outlived the builds:\n%s", list)
	}
}

// The test process's own environment is the CI runner's, which on a main run
// names that run. The guard reads only the environment it is handed.
func TestRunReadsOnlyTheEnvironmentItIsHanded(t *testing.T) {
	t.Setenv("GITHUB_EVENT_NAME", "workflow_dispatch")
	t.Setenv("GITHUB_REF", "refs/heads/main")
	f := newGuardFixture(t)
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	f.check(1, readme, "v2 GET /api/v2/new-route")
}

func TestBasePredatesMountedPaths(t *testing.T) {
	f := newGuardFixture(t)
	f.baseTooOld = true
	f.addMountedPath("process", "GET", "/new-mounted-path")
	f.check(0, "mounted paths were not compared", "ok")
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	f.check(1, "mounted paths were not compared", readme, "v2 GET /api/v2/new-route")
}

func TestUnreadableBase(t *testing.T) {
	f := newGuardFixture(t)
	scratchRepository(t)
	assertRun(t, []string{"--base", "no-such-commit"}, noEvent, gitWithFixtures(f), f.build, 2, "no-such-commit")
	if len(f.compared) != 0 {
		t.Errorf("invoked the builder %d times, want 0", len(f.compared))
	}
}

func TestGitDiffError(t *testing.T) {
	f := newGuardFixture(t)
	f.diffCode = 128
	f.checkWithoutBuild(2, "git diff")
}

func TestMigrationGitDiffError(t *testing.T) {
	f := newGuardFixture(t)
	f.migrationCode = 128
	f.checkWithoutBuild(2, "git diff for "+migrationsDir+": exit 128")
}

func TestEmptyTableFailsClosed(t *testing.T) {
	for _, table := range []struct{ fixture, json, command string }{
		{"settings", `{"settings":[]}`, "settings"},
		{"openapi-v1", `{"paths":{"/api/v1/limits":{"parameters":[],"description":"No methods"}}}`, "openapi --version 1"},
		{"openapi-v2", `{"paths":{}}`, "openapi --version 2"},
		{"mounted-paths", `{"paths":[]}`, "mounted-paths"},
	} {
		for _, side := range []string{"base", "head"} {
			t.Run(side+"/"+table.fixture, func(t *testing.T) {
				f := newGuardFixture(t)
				tables := f.base
				if side == "head" {
					tables = f.head
				}
				tables[table.fixture] = []byte(table.json)
				f.check(2, side, table.command, "no rows")
			})
		}
	}
}

func TestBadArguments(t *testing.T) {
	for _, args := range [][]string{nil, {"--base"}, {"--base", "base-ref", "extra"}, {"--unknown"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			assertRun(t, args, noEvent, nil, nil, 2)
		})
	}
}
