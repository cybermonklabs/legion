package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Fixture capture commands (run from packages/envoy with base and head set to
// the paths of envoy-dispatch built at the merge base and at the head of the
// mounted-path change, respectively):
//
//	"$base" settings | jq '.settings |= .[0:3]' > cmd/dispatch-readme-guard/testdata/settings.json
//	"$base" openapi --version 1 --out - | jq '{openapi, paths: (.paths | with_entries(select(.key | test("^/api/v1/limits$|^/api/v1/issues/\\{key\\}$|^/api/v1/live/_test/disconnect$"))))}' > cmd/dispatch-readme-guard/testdata/openapi-v1.json
//	"$base" openapi --version 2 --out - | jq '{openapi, paths: (.paths | with_entries(select(.key | test("^/api/v2/limit-set$|^/api/v2/issues/\\{key\\}$|^/api/v2/_test/live/disconnect$"))))}' > cmd/dispatch-readme-guard/testdata/openapi-v2.json
//	"$head" mounted-paths > cmd/dispatch-readme-guard/testdata/mounted-paths.json

const migrationsDir = "packages/envoy/internal/dispatch/store/migrations/"

type guardFixture struct {
	t          *testing.T
	base, head map[string][]byte
	// revisions holds the tables of a build named for its commit: an entry of a
	// merged range below its last one.
	revisions map[string]map[string][]byte
	// steps is what the fake opener hands the command: by default one change,
	// the base's build against the head's, adding migrations.
	steps      []step
	migrations []string
	baseTooOld bool
	// built lists the builds whose tables the command read, each named base,
	// head or its commit.
	built []string
	// script is revisions.sh, by its absolute path, which a test that moves
	// into a scratch repository runs as the repository of builds does.
	script string
}

// newGuardFixture starts a fixture for a run of no merged range: REGISTRY_MODE,
// which marks one, is cleared, whatever the test process inherited.
func newGuardFixture(t *testing.T) *guardFixture {
	t.Helper()
	t.Setenv("REGISTRY_MODE", "")
	script, err := filepath.Abs("revisions.sh")
	if err != nil {
		t.Fatal(err)
	}
	f := &guardFixture{
		t: t, base: map[string][]byte{}, head: map[string][]byte{},
		revisions: map[string]map[string][]byte{}, script: script,
	}
	for _, name := range []string{"settings", "openapi-v1", "openapi-v2", "mounted-paths"} {
		data, err := os.ReadFile(filepath.Join("testdata", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		f.base[name], f.head[name] = data, data
	}
	return f
}

// mergedRangeRun marks the run as one of a merged range (a merge group's), as
// the test leg does (.github/scripts/ci-leg.sh).
func mergedRangeRun(t *testing.T) {
	t.Helper()
	t.Setenv("REGISTRY_MODE", "merged-range")
}

// revisionLikeHead gives the build of revision the head's tables as they stand.
func (f *guardFixture) revisionLikeHead(revision string) {
	f.revisions[revision] = maps.Clone(f.head)
}

// open is the fixture's opener: it hands the command f.steps, or one change of
// the base's build against the head's that adds f.migrations.
func (f *guardFixture) open(_, _ string) ([]step, error) {
	if f.steps != nil {
		return f.steps, nil
	}
	return []step{{
		before: "/builds/base", after: "/builds/head", beforeLabel: "base", afterLabel: "head",
		migrations: f.migrations,
	}}, nil
}

// guardArgs is the command line CI gives the command (BUILD.bazel). The fixture's opener ignores
// the two paths.
var guardArgs = []string{"--head", "/builds/head", "--builds", "/builds/steps"}

// runCommand answers for the builds the fixture's opener names, by their file
// names: base, head, or a commit of f.revisions.
func (f *guardFixture) runCommand(dir, name string, args ...string) ([]byte, string, int) {
	binary := filepath.Base(name)
	tables, ok := f.revisions[binary]
	switch binary {
	case "base":
		tables, ok = f.base, true
	case "head":
		tables, ok = f.head, true
	}
	if ok {
		switch strings.Join(args, " ") {
		case "settings":
			f.built = append(f.built, binary)
			return tables["settings"], "", 0
		case "openapi --version 1 --out -":
			return tables["openapi-v1"], "", 0
		case "openapi --version 2 --out -":
			return tables["openapi-v2"], "", 0
		case "mounted-paths":
			if binary == "base" && f.baseTooOld {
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
	assertRun(f.t, guardArgs, f.runCommand, f.open, wantCode, wantText...)
}

func assertRun(t *testing.T, args []string, command commandRunner, open stepsOpener, wantCode int, wantText ...string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr, command, open)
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

func TestRemovedRouteDoesNotHideNewRoute(t *testing.T) {
	f := newGuardFixture(t)
	f.editHead("openapi-v1", func(doc map[string]any) {
		delete(doc["paths"].(map[string]any), "/api/v1/limits")
	})
	f.addRoute("v1", "get", "/api/v1/new-route", map[string]any{})
	f.check(1, readme, "v1 GET /api/v1/new-route")
}

// A run whose repository of builds judges no change (no README edit since the
// base) passes and runs no build, whatever the head adds.
func TestNoChangeToJudgeRunsNoBuild(t *testing.T) {
	f := newGuardFixture(t)
	f.steps = []step{}
	f.addRoute("v1", "get", "/api/v1/new-route", map[string]any{})
	f.addSetting("DISPATCH_NEW_SETTING")
	f.addMountedPath("process", "GET", "/new-mounted-path")
	f.check(0, "ok")
	if len(f.built) != 0 {
		t.Errorf("read the builds %v, want none", f.built)
	}
}

func TestREADMEEditAlone(t *testing.T) {
	f := newGuardFixture(t)
	f.check(0, "ok")
	if !slices.Equal(f.built, []string{"base", "head"}) {
		t.Errorf("built %v, want [base head]", f.built)
	}
}

func TestChangedRouteDescriptionWithREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.editHead("openapi-v1", func(doc map[string]any) {
		path := doc["paths"].(map[string]any)["/api/v1/limits"].(map[string]any)
		path["get"].(map[string]any)["description"] = "A new description."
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
		operation := path["get"]
		delete(path, "get")
		path["GET"] = operation
		path["parameters"] = []any{}
		path["summary"] = "Limits"
	})
	f.check(0, "ok")
}

// A step of a merged range names its entry, and the builds below and at it by
// their commits: the refusal names the entry by its commit and subject.
func TestEntryRefusalNamesTheEntry(t *testing.T) {
	f := newGuardFixture(t)
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	f.revisionLikeHead("entry-1")
	f.steps = []step{{
		name: "entry-1 (subject of entry-1)", before: "/builds/base", after: "/builds/entry-1",
		beforeLabel: "base", afterLabel: "entry-1",
	}}
	f.check(1, "entry entry-1 (subject of entry-1): leave "+readme+" unchanged when adding these identities:", "v2 GET /api/v2/new-route")
	if !slices.Equal(f.built, []string{"base", "entry-1"}) {
		t.Errorf("built %v, want [base entry-1]", f.built)
	}
}

func TestBasePredatesMountedPaths(t *testing.T) {
	f := newGuardFixture(t)
	f.baseTooOld = true
	f.addMountedPath("process", "GET", "/new-mounted-path")
	f.check(0, "mounted paths were not compared because the base binary predates mounted-paths", "ok")
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	f.check(1, "mounted paths were not compared", readme, "v2 GET /api/v2/new-route")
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
	for _, args := range [][]string{
		nil, {"--head"}, {"--unknown"},
		// The two builds are required: the command builds nothing itself.
		{"--head", "/builds/head"},
		{"--builds", "/builds/steps"},
		// No base: the repository of builds picked the changes against it.
		{"--base", "base-ref", "--head", "/builds/head", "--builds", "/builds/steps"},
		append(slices.Clone(guardArgs), "extra"),
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			assertRun(t, args, nil, nil, 2)
		})
	}
}

// A migration the change adds beside a README edit is refused as a route, a
// setting or a mounted path is, listed with them.
func TestNewMigrationsWithREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.migrations = []string{"0002_second.up.sql", "0001_first.up.sql"}
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	f.addSetting("DISPATCH_NEW_SETTING")
	f.addMountedPath("process", "GET", "/new-mounted-path")
	f.check(1, readme, "  migration 0001_first.up.sql\n"+
		"  migration 0002_second.up.sql\n"+
		"  mounted path process GET /new-mounted-path\n"+
		"  route v2 GET /api/v2/new-route\n"+
		"  setting DISPATCH_NEW_SETTING\n")
}

// fakeBuild writes a program at dir/name that prints tables as envoy-dispatch prints its own, and
// returns its path. The package's tests run one at a time and start each command from the test's
// own goroutine, so os.WriteFile is safe here (docs/testing/a-file-a-test-runs.md).
func fakeBuild(t *testing.T, dir, name string, tables map[string][]byte) string {
	t.Helper()
	data := filepath.Join(dir, name+".tables")
	if err := os.MkdirAll(data, 0o755); err != nil {
		t.Fatal(err)
	}
	for table, body := range tables {
		if err := os.WriteFile(filepath.Join(data, table+".json"), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	script := "#!/bin/sh\ncase \"$*\" in\n" +
		"settings) exec cat '" + data + "/settings.json' ;;\n" +
		"'openapi --version 1 --out -') exec cat '" + data + "/openapi-v1.json' ;;\n" +
		"'openapi --version 2 --out -') exec cat '" + data + "/openapi-v2.json' ;;\n" +
		"mounted-paths) exec cat '" + data + "/mounted-paths.json' ;;\n" +
		"esac\necho \"envoy-dispatch: unknown subcommand $*\" >&2\nexit 2\n"
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// writeRepository writes what revisions.sh leaves for the command, a state file and a steps file,
// into dir, and returns the steps file's path.
func writeRepository(t *testing.T, dir, state, steps string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "state"), []byte(state+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "steps")
	if err := os.WriteFile(path, []byte(steps), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The command as CI runs it, on the repository of builds as revisions.sh leaves it: the working
// tree's build and the base's declared build, named by its key in the steps file beside it, judged
// with real programs. A repository fetched with no base, a steps file that is no list of steps and
// a missing state fail the run as one the command could not judge, naming why.
func TestDeclaredStepsJudgeTheRun(t *testing.T) {
	f := newGuardFixture(t)
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	builds := t.TempDir()
	head := fakeBuild(t, builds, "head", f.head)
	key := strings.Repeat("ab", 32)
	fakeBuild(t, builds, key, f.base)
	path := writeRepository(t, builds, "base", key+"\t\tbase\thead\t\t\n")
	args := []string{"--head", head, "--builds", path}
	assertRun(t, args, execute, declaredSteps, 1, "leave "+readme+" unchanged when adding these identities:\n  route v2 GET /api/v2/new-route\n")
	writeRepository(t, builds, "base", key+"\t\tbase\thead\t0003_third.up.sql\t\n")
	assertRun(t, args, execute, declaredSteps, 1, "  migration 0003_third.up.sql\n  route v2 GET /api/v2/new-route\n")
	f.head = maps.Clone(f.base)
	fakeBuild(t, builds, "head", f.head)
	writeRepository(t, builds, "base", key+"\t\tbase\thead\t\t\n")
	assertRun(t, args, execute, declaredSteps, 0, "dispatch-readme-guard: ok")
	writeRepository(t, builds, "base", "")
	assertRun(t, args, execute, declaredSteps, 0, "dispatch-readme-guard: ok")

	writeRepository(t, builds, "unset", "")
	assertRun(t, args, execute, declaredSteps, 2, "no change base: LEGION_BASE_SHA is unset", "LEGION_BASE_SHA=<commit> bazel test")
	writeRepository(t, builds, "none", "")
	assertRun(t, args, execute, declaredSteps, 2, "this run has no base (CI_COMPARISON_KIND=none)")
	writeRepository(t, builds, "base", "a-commit\t\tbase\thead\t\t\n")
	assertRun(t, args, execute, declaredSteps, 2, `"a-commit\t\tbase\thead\t\t\n" is no step`)
	writeRepository(t, builds, "base", key+"\tbase\n")
	assertRun(t, args, execute, declaredSteps, 2, "is no step")
	if err := os.Remove(filepath.Join(builds, "state")); err != nil {
		t.Fatal(err)
	}
	assertRun(t, args, execute, declaredSteps, 2, "read the declared builds' state")
	writeRepository(t, builds, "base", "")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	assertRun(t, args, execute, declaredSteps, 2, "read the declared builds")
}

func gitForTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(withoutRepositoryVariables(cmd.Environ()), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// scratchHistory makes a repository whose one commit, the base, holds the
// README and the module files of packages/envoy, and moves the test into its
// packages/envoy. It returns the root and the base.
func scratchHistory(t *testing.T) (root, base string) {
	t.Helper()
	contents, err := os.ReadFile(filepath.Join("..", "dispatch", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	root = t.TempDir()
	gitForTest(t, root, "init", "--quiet")
	base = commitScratch(t, root, "base", map[string]string{
		readme: string(contents), "packages/envoy/go.mod": "module example.invalid/envoy\n", "packages/envoy/go.sum": "",
	})
	t.Chdir(filepath.Join(root, "packages/envoy"))
	return root, base
}

// commitScratch writes files under root and commits them, returning the commit.
func commitScratch(t *testing.T, root, message string, files map[string]string) string {
	t.Helper()
	for name, contents := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
		gitForTest(t, root, "add", "--", name)
	}
	gitForTest(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--quiet", "-m", message)
	return gitForTest(t, root, "rev-parse", "HEAD")
}

// declaredRun runs revisions.sh over root with base as the change base, under the test's
// REGISTRY_MODE, as the repository of builds does; writes a build for each revision it declares,
// which prints the fixture's tables for that revision (the base's for base, f.revisions' for
// another commit), and the working tree's, which prints f.head; and runs the command on them as CI
// does. It returns the command's exit and output, and the builds it read, each named base, head or
// its commit; and it fails the test where the script declared a build the command never read.
func (f *guardFixture) declaredRun(root, base string) (int, string, []string) {
	t := f.t
	t.Helper()
	out := t.TempDir()
	cmd := exec.Command("bash", f.script, root, out)
	for _, entry := range os.Environ() {
		name, _, _ := strings.Cut(entry, "=")
		if !slices.Contains([]string{"LEGION_BASE_SHA", "CI_COMPARISON_KIND", "REGISTRY_HEAD_SHA", "REGISTRY_BASE_SHA"}, name) {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "LEGION_BASE_SHA="+base, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("revisions.sh: %v\n%s", err, output)
	}
	listed, err := os.ReadFile(filepath.Join(out, "revisions"))
	if err != nil {
		t.Fatal(err)
	}
	label := map[string]string{}
	for line := range strings.Lines(string(listed)) {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			t.Fatalf("revisions.sh wrote %q, want a commit, a key and a module key", line)
		}
		commit, path := fields[0], filepath.Join(out, fields[1])
		tables, ok := f.revisions[commit]
		if commit == base {
			tables, ok = f.base, true
		}
		if !ok {
			t.Fatalf("revisions.sh declared a build of %s, which the fixture holds no tables for", commit)
		}
		if _, seen := label[path]; !seen {
			label[path] = map[bool]string{true: "base", false: commit}[commit == base]
			fakeBuild(t, out, fields[1], tables)
		}
	}
	head := fakeBuild(t, out, "head", f.head)
	label[head] = "head"
	var built []string
	read := map[string]bool{}
	recording := func(dir, name string, args ...string) ([]byte, string, int) {
		if slices.Equal(args, []string{"settings"}) {
			built = append(built, label[name])
			read[name] = true
		}
		return execute(dir, name, args...)
	}
	var stdout, stderr bytes.Buffer
	code := run([]string{"--head", head, "--builds", filepath.Join(out, "steps")}, &stdout, &stderr, recording, declaredSteps)
	for path, name := range label {
		if path != head && !read[path] {
			t.Errorf("revisions.sh declared the build of %s, which the command never read", name)
		}
	}
	return code, stdout.String() + stderr.String(), built
}

// assertDeclaredRun is declaredRun held to the exit, output and builds wanted.
func (f *guardFixture) assertDeclaredRun(root, base string, wantCode int, wantBuilt []string, wantText ...string) {
	t := f.t
	t.Helper()
	code, out, built := f.declaredRun(root, base)
	if code != wantCode {
		t.Errorf("exit = %d, want %d\noutput: %s", code, wantCode, out)
	}
	for _, text := range wantText {
		if !strings.Contains(out, text) {
			t.Errorf("output %q does not contain %q", out, text)
		}
	}
	if !slices.Equal(built, wantBuilt) {
		t.Errorf("read the builds %v, want %v", built, wantBuilt)
	}
}

// One change edits the README in the working tree beside a route: refused. Put the README back and
// the repository of builds judges no change: the run passes without a build.
func TestFindsREADMEEditInTheWorkingTree(t *testing.T) {
	f := newGuardFixture(t)
	f.addRoute("v1", "get", "/api/v1/new-route", map[string]any{})
	root, base := scratchHistory(t)
	if err := os.WriteFile(filepath.Join(root, readme), []byte("Edited README.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.assertDeclaredRun(root, base, 1, []string{"base", "head"}, readme, "v1 GET /api/v1/new-route")
	gitForTest(t, root, "checkout", "--", readme)
	f.assertDeclaredRun(root, base, 0, nil, "ok")
	t.Log("control: an added route and a README edit fail; reverting the edit passes")
}

// A Git hook's repository variables must not redirect either the index watch or the comparison.
func TestReadsItsOwnCheckoutUnderEachRepositoryVariable(t *testing.T) {
	const migration = "999997_readme_guard_staged.up.sql"
	for _, c := range []struct {
		variable, foreignPath string
		edit, stageMigration  bool
	}{
		{variable: "GIT_DIR", foreignPath: ".git"},
		{variable: "GIT_WORK_TREE", edit: true},
		{variable: "GIT_INDEX_FILE", foreignPath: ".git/index", edit: true, stageMigration: true},
	} {
		t.Run(c.variable, func(t *testing.T) {
			f := newGuardFixture(t)
			root, base := scratchHistory(t)
			other := t.TempDir()
			gitForTest(t, other, "init", "--quiet")
			original, err := os.ReadFile(filepath.Join(root, readme))
			if err != nil {
				t.Fatal(err)
			}
			commitScratch(t, other, "different repository", map[string]string{readme: string(original)})
			if c.edit {
				if err := os.WriteFile(filepath.Join(root, readme), []byte("Edited README.\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if c.stageMigration {
				name := migrationsDir + migration
				p := filepath.Join(root, name)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("SELECT 1;\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				gitForTest(t, root, "add", "--", name)
			} else {
				f.addRoute("v1", "get", "/api/v1/new-route", map[string]any{})
			}
			t.Setenv(c.variable, filepath.Join(other, c.foreignPath))
			index, err := exec.Command("bash", f.script, "--index-path", root).CombinedOutput()
			wantIndex := filepath.Join(root, ".git", "index")
			if err != nil || strings.TrimSpace(string(index)) != wantIndex {
				t.Fatalf("index lookup under %s: %q (%v), want %q", c.variable, index, err, wantIndex)
			}
			switch {
			case c.stageMigration:
				f.assertDeclaredRun(root, base, 1, []string{"base", "head"}, readme, "migration "+migration)
			case c.edit:
				f.assertDeclaredRun(root, base, 1, []string{"base", "head"}, readme, "v1 GET /api/v1/new-route")
			default:
				f.assertDeclaredRun(root, base, 0, nil, "ok")
			}
		})
	}
}

// A merge group lands one entry for each pull request, each on the entries ahead
// of it. The first entry here edits the README beside a route of its own, and
// the refusal names it by its commit and subject.
func TestMergeGroupFirstEntryEditsREADMEBesideItsRoute(t *testing.T) {
	f := newGuardFixture(t)
	mergedRangeRun(t)
	root, base := scratchHistory(t)
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	entry := commitScratch(t, root, "entry 1: README and a route", map[string]string{
		readme: "Edited README.\n", "packages/envoy/cmd/dispatch/routes.go": "package main\n",
	})
	f.revisionLikeHead(entry)
	commitScratch(t, root, "entry 2: outside packages/envoy", map[string]string{"other/x.txt": "two\n"})
	f.assertDeclaredRun(root, base, 1, []string{"base", entry},
		"entry "+entry+" (entry 1: README and a route): leave "+readme+" unchanged when adding these identities:",
		"v2 GET /api/v2/new-route")
}

// A merge group's head as the queue builds it: the base, then one commit for
// each entry. The first entry adds a route and leaves the README; the second
// edits the README alone. Comparing the whole group with its base charged the
// first entry's route to the second entry's edit. An entry that changes only
// the README can add no identity, so no server is built for it.
func TestMergeGroupREADMEEditBehindAnEntryThatAddsARoute(t *testing.T) {
	f := newGuardFixture(t)
	mergedRangeRun(t)
	root, base := scratchHistory(t)
	f.addRoute("v2", "get", "/api/v2/added-ahead", map[string]any{})
	routeEntry := commitScratch(t, root, "entry 1: add a route", map[string]string{"packages/envoy/route.txt": "a route\n"})
	f.revisionLikeHead(routeEntry)
	commitScratch(t, root, "entry 2: edit the README", map[string]string{readme: "Edited README.\n"})
	f.assertDeclaredRun(root, base, 0, nil, "ok")
}

// The entry that edits the README is still held to the identities it adds
// itself, and only to those, and the refusal names its commit and subject.
func TestMergeGroupREADMEEntryIsHeldToItsOwnIdentities(t *testing.T) {
	f := newGuardFixture(t)
	mergedRangeRun(t)
	root, base := scratchHistory(t)
	f.addRoute("v2", "get", "/api/v2/added-ahead", map[string]any{})
	routeEntry := commitScratch(t, root, "entry 1: add a route", map[string]string{"packages/envoy/route.txt": "a route\n"})
	f.revisionLikeHead(routeEntry)
	f.addSetting("DISPATCH_ADDED_BESIDE_THE_EDIT")
	readmeEntry := commitScratch(t, root, "entry 2: edit the README beside a setting", map[string]string{
		readme: "Edited README.\n", "packages/envoy/setting.txt": "a setting\n",
	})
	code, out, built := f.declaredRun(root, base)
	if code != 1 {
		t.Fatalf("exit = %d, want 1\noutput: %s", code, out)
	}
	want := "dispatch-readme-guard: entry " + readmeEntry + " (entry 2: edit the README beside a setting): leave " +
		readme + " unchanged when adding these identities:\n" +
		"  setting DISPATCH_ADDED_BESIDE_THE_EDIT\n"
	if out != want {
		t.Errorf("output = %q, want %q", out, want)
	}
	if !slices.Equal(built, []string{routeEntry, "head"}) {
		t.Errorf("built %v, want [%s head]: the README entry and the entry below it", built, routeEntry)
	}
}

// Each entry of a merged range is held to the migrations it adds itself, as to
// its routes: a migration the entry ahead adds is not charged to the entry
// behind it that edits the README beside a file of its own, and the same
// migration added beside the README edit is refused, naming that entry.
func TestMergeGroupREADMEEntryIsHeldToItsOwnMigrations(t *testing.T) {
	const migration = "999997_readme_guard_entry.up.sql"
	added := map[string]string{migrationsDir + migration: "SELECT 1;\n"}
	plain := map[string]string{"packages/envoy/plain.txt": "a plain file\n"}
	for _, c := range []struct {
		name               string
		entryOne, entryTwo map[string]string
		refused            bool
	}{
		{"the entry ahead adds the migration", added, plain, false},
		{"the README entry adds the migration", plain, added, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newGuardFixture(t)
			mergedRangeRun(t)
			root, base := scratchHistory(t)
			entryOne := commitScratch(t, root, "entry 1", c.entryOne)
			f.revisionLikeHead(entryOne)
			entryTwo := maps.Clone(c.entryTwo)
			entryTwo[readme] = "Edited README.\n"
			readmeEntry := commitScratch(t, root, "entry 2: edit the README", entryTwo)
			if !c.refused {
				f.assertDeclaredRun(root, base, 0, []string{entryOne, "head"}, "ok")
			} else {
				f.assertDeclaredRun(root, base, 1, []string{entryOne, "head"},
					"entry "+readmeEntry+" (entry 2: edit the README): leave "+readme+" unchanged", "  migration "+migration+"\n")
			}
		})
	}
}

// A README entry ahead of the entry that adds a migration is held to the
// migrations up to its own commit, not to the migration a later entry adds.
func TestMergeGroupREADMEEntryIsNotHeldToALaterEntrysMigration(t *testing.T) {
	f := newGuardFixture(t)
	mergedRangeRun(t)
	root, base := scratchHistory(t)
	readmeEntry := commitScratch(t, root, "entry 1: edit the README", map[string]string{
		readme: "Edited README.\n", "packages/envoy/plain.txt": "a plain file\n",
	})
	f.revisionLikeHead(readmeEntry)
	commitScratch(t, root, "entry 2: add a migration", map[string]string{
		migrationsDir + "999996_readme_guard_later_entry.up.sql": "SELECT 1;\n",
	})
	f.assertDeclaredRun(root, base, 0, []string{"base", readmeEntry}, "ok")
}

// A merged range of one member is judged as an entry too: one that changes
// only the README is judged without a build.
func TestOneMemberGroupREADMEOnlyEntryBuildsNothing(t *testing.T) {
	f := newGuardFixture(t)
	mergedRangeRun(t)
	root, base := scratchHistory(t)
	commitScratch(t, root, "the one entry: edit the README", map[string]string{readme: "Edited README.\n"})
	f.assertDeclaredRun(root, base, 0, nil, "ok")
}

// A merged range of one member that edits the README beside an identity of its
// own is refused, naming the entry's commit and subject.
func TestOneMemberGroupRefusalNamesTheEntry(t *testing.T) {
	f := newGuardFixture(t)
	mergedRangeRun(t)
	root, base := scratchHistory(t)
	f.addSetting("DISPATCH_ADDED_BESIDE_THE_EDIT")
	entry := commitScratch(t, root, "the one entry: edit the README beside a setting", map[string]string{
		readme: "Edited README.\n", "packages/envoy/setting.txt": "a setting\n",
	})
	code, out, built := f.declaredRun(root, base)
	if code != 1 {
		t.Fatalf("exit = %d, want 1\noutput: %s", code, out)
	}
	want := "dispatch-readme-guard: entry " + entry + " (the one entry: edit the README beside a setting): leave " +
		readme + " unchanged when adding these identities:\n" +
		"  setting DISPATCH_ADDED_BESIDE_THE_EDIT\n"
	if out != want {
		t.Errorf("output = %q, want %q", out, want)
	}
	if !slices.Equal(built, []string{"base", "head"}) {
		t.Errorf("built %v, want [base head]", built)
	}
}

// Only a run of a merged range splits entries, which the test leg marks with
// REGISTRY_MODE=merged-range. On a branch tip (REGISTRY_MODE=head: a pull
// request, a named dispatch, a train's dispatch; or none, a local run) the same
// two commits, a route and then a README edit, are one change, refused as
// before: a branch can add its route in one commit and edit the README in the
// next, and its pull request's run refuses that.
func TestOnlyAMergedRangeSplitsEntries(t *testing.T) {
	for _, c := range []struct {
		mode   string
		splits bool
	}{
		{"merged-range", true},
		{"head", false},
		{"", false},
	} {
		t.Run("REGISTRY_MODE="+c.mode, func(t *testing.T) {
			f := newGuardFixture(t)
			t.Setenv("REGISTRY_MODE", c.mode)
			root, base := scratchHistory(t)
			f.addRoute("v2", "get", "/api/v2/added-first", map[string]any{})
			routeCommit := commitScratch(t, root, "add a route", map[string]string{"packages/envoy/route.txt": "a route\n"})
			f.revisionLikeHead(routeCommit)
			commitScratch(t, root, "edit the README", map[string]string{readme: "Edited README.\n"})
			if c.splits {
				f.assertDeclaredRun(root, base, 0, nil, "ok")
				return
			}
			f.assertDeclaredRun(root, base, 1, []string{"base", "head"},
				"dispatch-readme-guard: leave "+readme+" unchanged when adding these identities:\n  route v2 GET /api/v2/added-first\n")
		})
	}
}

// A branch that edits the README and then merges a main whose span edited the
// README and added a route, checked at its tip against its merge base with main,
// as a named test-arm64 dispatch checks a branch (REGISTRY_MODE=head). As one
// change it adds nothing main does not already hold; its first-parent commits,
// judged one by one, would charge main's route to the merge of main.
func TestBranchThatMergedMainIsOneChange(t *testing.T) {
	f := newGuardFixture(t)
	t.Setenv("REGISTRY_MODE", "head")
	root, base := scratchHistory(t)
	contents, err := os.ReadFile(filepath.Join(root, readme))
	if err != nil {
		t.Fatal(err)
	}
	gitForTest(t, root, "checkout", "--quiet", "-b", "mainline")
	mainCommit := commitScratch(t, root, "main: add a route and its README line", map[string]string{
		readme: "Main's line.\n" + string(contents), "packages/envoy/route.txt": "main's route\n",
	})
	gitForTest(t, root, "checkout", "--quiet", "-b", "change", base)
	commitScratch(t, root, "branch: edit the README", map[string]string{readme: string(contents) + "The branch's line.\n"})
	gitForTest(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "merge", "--quiet", "--no-edit", "mainline")
	if got := gitForTest(t, root, "merge-base", "HEAD", "mainline"); got != mainCommit {
		t.Fatalf("merge base with main = %s, want main's commit %s", got, mainCommit)
	}
	f.addRoute("v2", "get", "/api/v2/main-route", map[string]any{})
	f.base = maps.Clone(f.head)
	f.assertDeclaredRun(root, mainCommit, 0, []string{"base", "head"}, "ok")
}

// A pull request's run checks out one merge commit over the base: one entry,
// judged as the whole change, with the same builds and words as before.
func TestSingleMergeCommitKeepsTheWholeChangeJudgment(t *testing.T) {
	f := newGuardFixture(t)
	root, base := scratchHistory(t)
	gitForTest(t, root, "checkout", "--quiet", "-b", "change")
	commitScratch(t, root, "edit the README", map[string]string{readme: "Edited README.\n"})
	commitScratch(t, root, "add a route", map[string]string{"packages/envoy/route.txt": "a route\n"})
	gitForTest(t, root, "checkout", "--quiet", "--detach", base)
	gitForTest(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "merge", "--quiet", "--no-ff", "--no-edit", "change")
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	code, out, built := f.declaredRun(root, base)
	if code != 1 {
		t.Fatalf("exit = %d, want 1\noutput: %s", code, out)
	}
	want := "dispatch-readme-guard: leave " + readme + " unchanged when adding these identities:\n" +
		"  route v2 GET /api/v2/new-route\n"
	if out != want {
		t.Errorf("output = %q, want %q", out, want)
	}
	if !slices.Equal(built, []string{"base", "head"}) {
		t.Errorf("built %v, want [base head]", built)
	}
}

// One change is held only to the migrations it adds: a README edit beside an
// edit of a migration the base holds passes, and the same README edit beside a
// migration staged in the checkout's tree is refused, naming it.
func TestFindsOnlyAddedMigrations(t *testing.T) {
	f := newGuardFixture(t)
	root, _ := scratchHistory(t)
	const held, added = "999998_readme_guard_held.up.sql", "999999_readme_guard_added.up.sql"
	base := commitScratch(t, root, "the base holds a migration", map[string]string{migrationsDir + held: "SELECT 1;\n"})
	write := func(name, contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(contents), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(readme, "Edited README.\n")
	write(migrationsDir+held, "-- A header the change adds.\nSELECT 1;\n")
	f.assertDeclaredRun(root, base, 0, []string{"base", "head"}, "ok")
	write(migrationsDir+added, "SELECT 2;\n")
	gitForTest(t, root, "add", "--", migrationsDir+added)
	f.assertDeclaredRun(root, base, 1, []string{"base", "head"}, readme, "migration "+added)
}

// A merged range whose first entry edits the README beside a setting of its own
// and whose second entry puts the README back reads the README unchanged from
// base to HEAD; the first entry is still refused, since each entry is a merged
// change of its own, and the second, which changes only the README, builds
// nothing. As one change, the same commits judge nothing.
func TestMergeGroupREADMEEditALaterEntryPutsBackIsStillRefused(t *testing.T) {
	f := newGuardFixture(t)
	mergedRangeRun(t)
	root, base := scratchHistory(t)
	original, err := os.ReadFile(filepath.Join(root, readme))
	if err != nil {
		t.Fatal(err)
	}
	f.addSetting("DISPATCH_ADDED_BESIDE_THE_EDIT")
	edit := commitScratch(t, root, "entry 1: edit the README beside a setting", map[string]string{
		readme: "Edited README.\n", "packages/envoy/setting.txt": "a setting\n",
	})
	f.revisionLikeHead(edit)
	commitScratch(t, root, "entry 2: put the README back", map[string]string{readme: string(original)})
	if got := gitForTest(t, root, "diff", "--name-only", base, "--", readme); got != "" {
		t.Fatalf("the README differs from base at HEAD (%s), want it put back", got)
	}
	code, out, built := f.declaredRun(root, base)
	if code != 1 {
		t.Fatalf("exit = %d, want 1\noutput: %s", code, out)
	}
	want := "dispatch-readme-guard: entry " + edit + " (entry 1: edit the README beside a setting): leave " +
		readme + " unchanged when adding these identities:\n" +
		"  setting DISPATCH_ADDED_BESIDE_THE_EDIT\n"
	if out != want {
		t.Errorf("output = %q, want %q", out, want)
	}
	if !slices.Equal(built, []string{"base", edit}) {
		t.Errorf("built %v, want [base %s]: the entry that edits the README and the base below it", built, edit)
	}
	t.Setenv("REGISTRY_MODE", "head")
	f.assertDeclaredRun(root, base, 0, nil, "ok")
}
