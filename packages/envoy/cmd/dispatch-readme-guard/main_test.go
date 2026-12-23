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
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/fixtureenv"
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
	// revisions holds the tables of a build named for its commit: an entry of a
	// merge group below its last one.
	revisions map[string]map[string][]byte
	diffCode  int
	// entries is what the fake git lists for base-sha..HEAD on a run of a
	// merged range: one merge commit unless a test names a group's.
	entries []string
	// entryDiffs answers git diff --quiet for each step of a group, keyed by
	// its revisions: "<below> <entry>", or "<below>" for the working tree.
	entryDiffs map[string]int
	// entryFiles answers git diff --name-only for a step of a group that edits
	// the README, keyed as entryDiffs is.
	entryFiles map[string]string
	// migrations answers the list of migrations each change adds, keyed by
	// its revisions as entryDiffs is ("base-sha" for the whole change);
	// migrationCode is that list's exit and migrationCalls counts the lists.
	migrations     map[string]string
	migrationCode  int
	migrationCalls int
	builds         int
	built          []string
	baseTooOld     bool
	// baseCommit is the base the command resolved through real git (gitWithFixtures), whose build
	// the fixture answers with the base's tables; the fake git's base is base-sha.
	baseCommit string
}

// newGuardFixture starts a fixture for a run of no merged range: REGISTRY_MODE,
// which marks one, is cleared, whatever the test process inherited. Every GIT_
// variable is taken out of the test process and no configuration file of the
// machine is named, so that neither the fixtures' git nor the command's reads
// the repository or the settings of the machine the test runs on.
func newGuardFixture(t *testing.T) *guardFixture {
	t.Helper()
	t.Setenv("REGISTRY_MODE", "")
	for _, entry := range os.Environ() {
		if name, _, _ := strings.Cut(entry, "="); strings.HasPrefix(name, "GIT_") {
			fixtureenv.Unset(t, name)
		}
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	f := &guardFixture{
		t: t, base: map[string][]byte{}, head: map[string][]byte{},
		revisions: map[string]map[string][]byte{}, diffCode: 1,
		entries: []string{"merge-sha"}, entryDiffs: map[string]int{}, entryFiles: map[string]string{},
		migrations: map[string]string{},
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

// build opens the fixture's builds, whatever the command was handed: each revision resolves to a
// path named as check names the build, "base", "head" or its commit, which runCommand answers for.
func (f *guardFixture) build(_, _ string) (binaryResolver, error) {
	return func(revision string) (string, error) {
		label := revision
		switch revision {
		case "":
			label = "head"
		case "base-sha", f.baseCommit:
			label = "base"
		}
		f.builds++
		f.built = append(f.built, label)
		return "/builds/" + label, nil
	}, nil
}

// guardArgs is the command line CI gives the command (BUILD.bazel), with base as its base. The
// fixture's opener ignores the two build paths.
func guardArgs(base string) []string {
	return []string{"--base", base, "--head", "/builds/head", "--builds", "/builds/manifest.json"}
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
		case slices.Equal(args, []string{"-C", "/repo", "rev-list", "--first-parent", "--reverse", "base-sha..HEAD"}):
			return []byte(strings.Join(f.entries, "\n") + "\n"), "", 0
		case len(args) > 6 && slices.Equal(args[:4], []string{"-C", "/repo", "diff", "--quiet"}) &&
			slices.Equal(args[len(args)-2:], []string{"--", readme}):
			if code, ok := f.entryDiffs[strings.Join(args[4:len(args)-2], " ")]; ok {
				return nil, "", code
			}
		case len(args) > 5 && slices.Equal(args[:4], []string{"-C", "/repo", "diff", "--name-only"}) && args[len(args)-1] == "--":
			if files, ok := f.entryFiles[strings.Join(args[4:len(args)-1], " ")]; ok {
				return []byte(files), "", 0
			}
		case len(args) == 6 && slices.Equal(args[:5], []string{"-C", "/repo", "log", "-1", "--format=%s"}):
			return []byte("subject of " + args[5] + "\n"), "", 0
		case len(args) > 9 && slices.Equal(args[:7], []string{"-C", "/repo", "diff", "--name-only", "-z", "--no-renames", "--diff-filter=A"}) &&
			slices.Equal(args[len(args)-2:], []string{"--", migrationsDir}):
			f.migrationCalls++
			return []byte(f.migrations[strings.Join(args[7:len(args)-2], " ")]), "", f.migrationCode
		}
	} else {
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
	assertRun(f.t, guardArgs("base-ref"), f.runCommand, f.build, wantCode, wantText...)
}

func (f *guardFixture) checkWithoutBuild(wantCode int, wantText ...string) {
	f.t.Helper()
	f.check(wantCode, wantText...)
	if f.builds != 0 {
		f.t.Errorf("invoked the builder %d times, want 0", f.builds)
	}
}

func assertRun(t *testing.T, args []string, command commandRunner, open resolverOpener, wantCode int, wantText ...string) {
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

// A merge group lands one entry for each pull request, each on the entries ahead
// of it. The first entry here edits the README beside a route of its own, and
// the refusal names it by its commit and subject.
func TestMergeGroupFirstEntryEditsREADMEBesideItsRoute(t *testing.T) {
	f := newGuardFixture(t)
	mergedRangeRun(t)
	f.entries = []string{"entry-1", "entry-2"}
	f.entryDiffs["base-sha entry-1"] = 1
	f.entryDiffs["entry-1"] = 0
	f.entryFiles["base-sha entry-1"] = readme + "\npackages/envoy/cmd/dispatch/routes.go\n"
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	f.revisionLikeHead("entry-1")
	f.check(1, "entry entry-1 (subject of entry-1): leave "+readme+" unchanged when adding these identities:", "v2 GET /api/v2/new-route")
	if !slices.Equal(f.built, []string{"base", "entry-1"}) {
		t.Errorf("built %v, want [base entry-1]: only the entry that edits the README", f.built)
	}
}

// gitForTest runs git in dir, a directory the test made, with no GIT_ variable
// of the test process and no configuration file of the machine, and answers its
// output.
func gitForTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(slices.DeleteFunc(cmd.Environ(), func(entry string) bool { return strings.HasPrefix(entry, "GIT_") }),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// scratchRepository is scratchHistory with the README edited in the working
// tree. It returns the root and the base.
func scratchRepository(t *testing.T) (root, base string) {
	t.Helper()
	root, base = scratchHistory(t)
	if err := os.WriteFile(filepath.Join(root, readme), []byte("Edited README.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return root, base
}

// scratchHistory makes a repository whose one commit, the base, holds the
// README, and moves the test into its packages/envoy. It returns the root and
// the base.
func scratchHistory(t *testing.T) (root, base string) {
	t.Helper()
	contents, err := os.ReadFile(filepath.Join("..", "dispatch", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	root = t.TempDir()
	gitForTest(t, root, "init", "--quiet")
	base = commitScratch(t, root, "base", map[string]string{readme: string(contents)})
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

func gitWithFixtures(f *guardFixture) commandRunner {
	return func(dir, name string, args ...string) ([]byte, string, int) {
		if name == "git" {
			out, detail, code := execute(dir, name, args...)
			if code == 0 && slices.Contains(args, "--verify") {
				f.baseCommit = strings.TrimSpace(string(out))
			}
			return out, detail, code
		}
		return f.runCommand(dir, name, args...)
	}
}

func TestFindsREADMEEditFromEnvoyDirectory(t *testing.T) {
	f := newGuardFixture(t)
	f.addRoute("v1", "get", "/api/v1/new-route", map[string]any{})
	root, base := scratchRepository(t)
	assertRun(t, guardArgs(base), gitWithFixtures(f), f.build, 1, readme, "v1 GET /api/v1/new-route")
	gitForTest(t, root, "checkout", "--", readme)
	assertRun(t, guardArgs(base), gitWithFixtures(f), f.build, 0, "ok")
	t.Log("control: an added route and a README edit fail; reverting the edit passes")
}

// A git hook can name another repository through each of these variables, and the guard must read
// the checkout it runs in whichever one the hook sets. The variable is set before the fixture's
// first git call, so the fixture's own git (gitForTest) leaves it out too. The other repository is
// a clone of the checkout's base and holds none of the checkout's changes: under its directory git
// takes the current directory, packages/envoy, as the work tree and reads the README as missing;
// under its work tree the README edit is hidden; and under its index the staged migration is
// hidden.
func TestReadsItsOwnCheckoutUnderEachRepositoryVariable(t *testing.T) {
	const migration = "999997_readme_guard_staged.up.sql"
	for _, c := range []struct {
		variable, value string
		route, edit     bool
		staged          string
		wantCode        int
		wantText        []string
	}{
		{variable: "GIT_DIR", value: ".git", route: true, wantCode: 0, wantText: []string{"ok"}},
		{variable: "GIT_WORK_TREE", value: "", route: true, edit: true, wantCode: 1, wantText: []string{readme, "v1 GET /api/v1/new-route"}},
		{variable: "GIT_INDEX_FILE", value: ".git/index", edit: true, staged: migrationsDir + migration, wantCode: 1, wantText: []string{readme, "migration " + migration}},
	} {
		t.Run(c.variable, func(t *testing.T) {
			f := newGuardFixture(t)
			if c.route {
				f.addRoute("v1", "get", "/api/v1/new-route", map[string]any{})
			}
			other := filepath.Join(t.TempDir(), "other")
			t.Setenv(c.variable, filepath.Join(other, c.value))
			root, base := scratchHistory(t)
			gitForTest(t, filepath.Dir(other), "clone", "--quiet", root, other)
			if c.edit {
				if err := os.WriteFile(filepath.Join(root, readme), []byte("Edited README.\n"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if c.staged != "" {
				path := filepath.Join(root, c.staged)
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, []byte("SELECT 1;\n"), 0o644); err != nil {
					t.Fatal(err)
				}
				gitForTest(t, root, "add", "--", c.staged)
			}
			assertRun(t, guardArgs(base), gitWithFixtures(f), f.build, c.wantCode, c.wantText...)
		})
	}
}

// The guard takes out of each command's environment every variable git names as local to a
// repository, and keeps GIT_CONFIG_PARAMETERS and GIT_CONFIG_COUNT with the settings they count,
// which git itself passes on to a command it runs in another repository.
func TestLeavesOutEveryVariableGitNamesAsLocalToARepository(t *testing.T) {
	kept := []string{
		"GIT_CONFIG_PARAMETERS='core.quotepath'='false'", "GIT_CONFIG_COUNT=1",
		"GIT_CONFIG_KEY_0=core.quotepath", "GIT_CONFIG_VALUE_0=false",
	}
	var environ []string
	for _, name := range strings.Fields(gitForTest(t, t.TempDir(), "rev-parse", "--local-env-vars")) {
		if name != "GIT_CONFIG_PARAMETERS" && name != "GIT_CONFIG_COUNT" {
			environ = append(environ, name+"=/another/repository")
		}
	}
	got, err := withoutRepositoryVariables(append(environ, kept...))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, kept) {
		t.Errorf("withoutRepositoryVariables kept %q, want %q", got, kept)
	}
}

// Where git does not list the variables local to a repository, the command cannot judge the run:
// it exits 2, naming the read, and reads no build.
func TestCannotJudgeWithoutGitsListOfRepositoryVariables(t *testing.T) {
	f := newGuardFixture(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte("#!/bin/sh\necho 'fatal: no list' >&2\nexit 128\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	read := repositoryVariables
	repositoryVariables = sync.OnceValues(readRepositoryVariables)
	t.Cleanup(func() { repositoryVariables = read })
	f.checkWithoutBuild(2, "git rev-parse --local-env-vars", "exit 128: fatal: no list")
}

// A merged range with no entry, where HEAD is the base, is the working tree's
// change alone: it builds nothing where the README is unchanged, and compares
// the base with the head where the working tree edits the README.
func TestMergedRangeWithNoEntryJudgesTheWorkingTree(t *testing.T) {
	f := newGuardFixture(t)
	mergedRangeRun(t)
	f.entries = nil
	f.diffCode = 0
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	f.checkWithoutBuild(0, "ok")
	f.diffCode = 1
	f.check(1, "dispatch-readme-guard: leave "+readme+" unchanged when adding these identities:\n  route v2 GET /api/v2/new-route\n")
	if !slices.Equal(f.built, []string{"base", "head"}) {
		t.Errorf("built %v, want [base head]", f.built)
	}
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
	assertRun(t, guardArgs(base), gitWithFixtures(f), f.build, 0, "ok")
	if len(f.built) != 0 {
		t.Errorf("built %v, want none: the entry that edits the README changes nothing else", f.built)
	}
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
	var stdout, stderr bytes.Buffer
	if code := run(guardArgs(base), &stdout, &stderr, gitWithFixtures(f), f.build); code != 1 {
		t.Fatalf("exit = %d, want 1\nstdout: %s\nstderr: %s", code, &stdout, &stderr)
	}
	want := "dispatch-readme-guard: entry " + readmeEntry + " (entry 2: edit the README beside a setting): leave " +
		readme + " unchanged when adding these identities:\n" +
		"  setting DISPATCH_ADDED_BESIDE_THE_EDIT\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q", &stdout, want)
	}
	if !slices.Equal(f.built, []string{routeEntry, "head"}) {
		t.Errorf("built %v, want [%s head]: the README entry and the entry below it", f.built, routeEntry)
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
				assertRun(t, guardArgs(base), gitWithFixtures(f), f.build, 0, "ok")
			} else {
				assertRun(t, guardArgs(base), gitWithFixtures(f), f.build, 1,
					"entry "+readmeEntry+" (entry 2: edit the README): leave "+readme+" unchanged", "  migration "+migration+"\n")
			}
			if !slices.Equal(f.built, []string{entryOne, "head"}) {
				t.Errorf("built %v, want [%s head]: the README entry and the entry below it", f.built, entryOne)
			}
		})
	}
}

// Only the last entry of a merged range is judged against the working tree
// (changeSteps), and TestMergeGroupREADMEEntryIsHeldToItsOwnMigrations edits
// the README in the last entry. Here the README entry is the first, so the
// migrations it adds are read from base to its own commit.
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
	assertRun(t, guardArgs(base), gitWithFixtures(f), f.build, 0, "ok")
	if !slices.Equal(f.built, []string{"base", readmeEntry}) {
		t.Errorf("built %v, want [base %s]: the base and the README entry", f.built, readmeEntry)
	}
}

// A merged range of one member is judged as an entry too: one that changes
// only the README is judged without a build.
func TestOneMemberGroupREADMEOnlyEntryBuildsNothing(t *testing.T) {
	f := newGuardFixture(t)
	mergedRangeRun(t)
	root, base := scratchHistory(t)
	commitScratch(t, root, "the one entry: edit the README", map[string]string{readme: "Edited README.\n"})
	assertRun(t, guardArgs(base), gitWithFixtures(f), f.build, 0, "ok")
	if len(f.built) != 0 {
		t.Errorf("built %v, want none: the one entry changes nothing but the README", f.built)
	}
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
	var stdout, stderr bytes.Buffer
	if code := run(guardArgs(base), &stdout, &stderr, gitWithFixtures(f), f.build); code != 1 {
		t.Fatalf("exit = %d, want 1\nstdout: %s\nstderr: %s", code, &stdout, &stderr)
	}
	want := "dispatch-readme-guard: entry " + entry + " (the one entry: edit the README beside a setting): leave " +
		readme + " unchanged when adding these identities:\n" +
		"  setting DISPATCH_ADDED_BESIDE_THE_EDIT\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q", &stdout, want)
	}
	if !slices.Equal(f.built, []string{"base", "head"}) {
		t.Errorf("built %v, want [base head]", f.built)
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
				assertRun(t, guardArgs(base), gitWithFixtures(f), f.build, 0, "ok")
				return
			}
			assertRun(t, guardArgs(base), gitWithFixtures(f), f.build, 1,
				"dispatch-readme-guard: leave "+readme+" unchanged when adding these identities:\n  route v2 GET /api/v2/added-first\n")
			if !slices.Equal(f.built, []string{"base", "head"}) {
				t.Errorf("built %v, want [base head]: the whole range", f.built)
			}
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
	branchTables := maps.Clone(f.head)
	gitForTest(t, root, "checkout", "--quiet", "-b", "mainline")
	mainCommit := commitScratch(t, root, "main: add a route and its README line", map[string]string{
		readme: "Main's line.\n" + string(contents), "packages/envoy/route.txt": "main's route\n",
	})
	gitForTest(t, root, "checkout", "--quiet", "-b", "change", base)
	branchCommit := commitScratch(t, root, "branch: edit the README", map[string]string{readme: string(contents) + "The branch's line.\n"})
	gitForTest(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "merge", "--quiet", "--no-edit", "mainline")
	if got := gitForTest(t, root, "merge-base", "HEAD", "mainline"); got != mainCommit {
		t.Fatalf("merge base with main = %s, want main's commit %s", got, mainCommit)
	}
	f.addRoute("v2", "get", "/api/v2/main-route", map[string]any{})
	f.base = maps.Clone(f.head)
	f.revisions[branchCommit] = branchTables
	assertRun(t, guardArgs(mainCommit), gitWithFixtures(f), f.build, 0, "ok")
	if !slices.Equal(f.built, []string{"base", "head"}) {
		t.Errorf("built %v, want [base head]: the whole range", f.built)
	}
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
	var stdout, stderr bytes.Buffer
	if code := run(guardArgs(base), &stdout, &stderr, gitWithFixtures(f), f.build); code != 1 {
		t.Fatalf("exit = %d, want 1\nstdout: %s\nstderr: %s", code, &stdout, &stderr)
	}
	want := "dispatch-readme-guard: leave " + readme + " unchanged when adding these identities:\n" +
		"  route v2 GET /api/v2/new-route\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q", &stdout, want)
	}
	if !slices.Equal(f.built, []string{"base", "head"}) {
		t.Errorf("built %v, want [base head]", f.built)
	}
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
	assertRun(t, guardArgs("no-such-commit"), gitWithFixtures(f), f.build, 2, "no-such-commit")
	if f.builds != 0 {
		t.Errorf("invoked the builder %d times, want 0", f.builds)
	}
}

func TestGitDiffError(t *testing.T) {
	f := newGuardFixture(t)
	f.diffCode = 128
	f.checkWithoutBuild(2, "git diff")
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
		nil, {"--base"}, {"--base", "base-ref", "extra"}, {"--unknown"},
		// The two builds are required: the command builds nothing itself.
		{"--base", "base-ref"},
		{"--base", "base-ref", "--head", "/builds/head"},
		{"--base", "base-ref", "--builds", "/builds/manifest.json"},
		append(guardArgs("base-ref"), "extra"),
	} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			assertRun(t, args, nil, nil, 2)
		})
	}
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

// writeManifest writes the declared builds' manifest into dir, as revisions.bzl does, and returns
// its path.
func writeManifest(t *testing.T, dir string, declared manifest) string {
	t.Helper()
	data, err := json.Marshal(declared)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "manifest.json")
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

// The command as CI runs it: the working tree's build and the base's declared build, named by the
// manifest beside it, judged with real git and real programs. A manifest that holds no build of
// the base fails the run as one the command could not judge, naming the revision and what the
// repository was fetched for: the command builds nothing itself.
func TestDeclaredBuildsJudgeTheRun(t *testing.T) {
	f := newGuardFixture(t)
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	builds := t.TempDir()
	head := fakeBuild(t, builds, "head", f.head)
	_, base := scratchRepository(t)
	fakeBuild(t, builds, base, f.base)
	path := writeManifest(t, builds, manifest{State: "base", Base: base, Builds: map[string]string{base: base}})
	args := []string{"--base", base, "--head", head, "--builds", path}
	assertRun(t, args, execute, declaredBuilds, 1, "leave "+readme+" unchanged when adding these identities:\n  route v2 GET /api/v2/new-route\n")
	f.head = maps.Clone(f.base)
	fakeBuild(t, builds, "head", f.head)
	assertRun(t, args, execute, declaredBuilds, 0, "dispatch-readme-guard: ok")

	writeManifest(t, builds, manifest{State: "unset", Builds: map[string]string{}})
	assertRun(t, args, execute, declaredBuilds, 2, "no declared build of "+base, `state "unset"`, "LEGION_BASE_SHA=<commit> bazel test")
}

func TestDeclaredBuildsUnreadableManifest(t *testing.T) {
	dir := t.TempDir()
	missing := filepath.Join(dir, "manifest.json")
	assertRun(t, guardArgsWith("base-ref", missing), nil, declaredBuilds, 2, "read the declared builds")
	if err := os.WriteFile(missing, []byte("not json"), 0o644); err != nil {
		t.Fatal(err)
	}
	assertRun(t, guardArgsWith("base-ref", missing), nil, declaredBuilds, 2, "read the declared builds "+missing)
}

// guardArgsWith is guardArgs with the manifest at path.
func guardArgsWith(base, path string) []string {
	return []string{"--base", base, "--head", "/builds/head", "--builds", path}
}

// The repository of declared builds picks its revisions with revisions.sh, and the command picks
// the builds it reads with changeSteps. A revision the command asks for that the script did not
// declare fails the run (exit 2), and one the script declares that the command never asks for is
// a build no one reads. On one history, as one change and as a merged range, the script's commits
// are exactly the ones the command asks for, in the command's order.
func TestRevisionsScriptDeclaresTheBuildsTheGuardReads(t *testing.T) {
	script, err := filepath.Abs("revisions.sh")
	if err != nil {
		t.Fatal(err)
	}
	f := newGuardFixture(t)
	root, _ := scratchHistory(t)
	base := commitScratch(t, root, "module files", map[string]string{
		"packages/envoy/go.mod": "module example.invalid/envoy\n", "packages/envoy/go.sum": "",
	})
	one := commitScratch(t, root, "entry 1: README and code", map[string]string{
		readme: "One.\n", "packages/envoy/cmd/dispatch/one.go": "package main\n",
	})
	commitScratch(t, root, "entry 2: outside packages/envoy", map[string]string{"other/x.txt": "two\n"})
	three := commitScratch(t, root, "entry 3: the README alone", map[string]string{readme: "Three.\n"})
	four := commitScratch(t, root, "entry 4: README and code", map[string]string{
		readme: "Four.\n", "packages/envoy/cmd/dispatch/four.go": "package main\n",
	})
	commitScratch(t, root, "entry 5: outside packages/envoy", map[string]string{"other/x.txt": "five\n"})
	for _, c := range []struct {
		mode string
		want []string
	}{
		{"head", []string{base}},
		{"merged-range", []string{base, one, three, four}},
	} {
		t.Run(c.mode, func(t *testing.T) {
			assertScriptDeclaresWhatTheGuardReads(t, f, script, root, base, c.mode, c.want)
		})
	}
}

// A merged range whose first entry edits the README beside code and whose second puts the README
// back holds the base's README at HEAD. The command still judges the first entry on a merged range,
// so the script declares the builds below and at it; as one change, the run builds nothing.
func TestRevisionsScriptDeclaresTheBuildsOfAnEditALaterEntryPutsBack(t *testing.T) {
	script, err := filepath.Abs("revisions.sh")
	if err != nil {
		t.Fatal(err)
	}
	f := newGuardFixture(t)
	root, _ := scratchHistory(t)
	original, err := os.ReadFile(filepath.Join(root, readme))
	if err != nil {
		t.Fatal(err)
	}
	base := commitScratch(t, root, "module files", map[string]string{
		"packages/envoy/go.mod": "module example.invalid/envoy\n", "packages/envoy/go.sum": "",
	})
	edit := commitScratch(t, root, "entry 1: README and code", map[string]string{
		readme: "Edited.\n", "packages/envoy/cmd/dispatch/one.go": "package main\n",
	})
	commitScratch(t, root, "entry 2: the README put back", map[string]string{readme: string(original)})
	for _, c := range []struct {
		mode string
		want []string
	}{
		{"head", nil},
		{"merged-range", []string{base, edit}},
	} {
		t.Run(c.mode, func(t *testing.T) {
			assertScriptDeclaresWhatTheGuardReads(t, f, script, root, base, c.mode, c.want)
		})
	}
}

// assertScriptDeclaresWhatTheGuardReads runs revisions.sh over root with base as the change base in
// mode, hands the command a manifest of the builds the script declared, and holds both to want:
// the script's commits, and the builds the command reads, in the command's order.
func assertScriptDeclaresWhatTheGuardReads(t *testing.T, f *guardFixture, script, root, base, mode string, want []string) {
	t.Helper()
	t.Setenv("REGISTRY_MODE", mode)
	out := t.TempDir()
	cmd := exec.Command("bash", script, root, out)
	cmd.Dir = out
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "LEGION_BASE_SHA=") && !strings.HasPrefix(entry, "CI_COMPARISON_KIND=") {
			cmd.Env = append(cmd.Env, entry)
		}
	}
	cmd.Env = append(cmd.Env, "LEGION_BASE_SHA="+base)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("revisions.sh: %v\n%s", err, output)
	}
	listed, err := os.ReadFile(filepath.Join(out, "revisions"))
	if err != nil {
		t.Fatal(err)
	}
	declared := manifest{State: "base", Base: base, Builds: map[string]string{}}
	var listedCommits []string
	for line := range strings.Lines(string(listed)) {
		fields := strings.Fields(line)
		if len(fields) != 3 {
			t.Fatalf("revisions.sh wrote %q, want a commit, a key and a module key", line)
		}
		listedCommits = append(listedCommits, fields[0])
		declared.Builds[fields[0]] = fields[1]
		fakeBuild(t, out, fields[1], f.base)
	}
	head := fakeBuild(t, out, "head", f.head)
	path := writeManifest(t, out, declared)
	var asked []string
	open := func(head, path string) (binaryResolver, error) {
		resolve, err := declaredBuilds(head, path)
		return func(revision string) (string, error) {
			if revision != "" && !slices.Contains(asked, revision) {
				asked = append(asked, revision)
			}
			return resolve(revision)
		}, err
	}
	assertRun(t, []string{"--base", base, "--head", head, "--builds", path}, execute, open, 0, "dispatch-readme-guard: ok")
	if !slices.Equal(listedCommits, want) {
		t.Errorf("revisions.sh declared %v, want %v", listedCommits, want)
	}
	if !slices.Equal(asked, listedCommits) {
		t.Errorf("the command read the builds of %v; revisions.sh declared %v", asked, listedCommits)
	}
}

// A migration the change adds beside a README edit is refused as a route, a
// setting or a mounted path is, listed with them; the list is read once.
func TestNewMigrationsWithREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.migrations["base-sha"] = migrationsDir + "0002_second.up.sql\x00" + migrationsDir + "0001_first.up.sql\x00"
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

func TestMigrationGitDiffError(t *testing.T) {
	f := newGuardFixture(t)
	f.migrationCode = 128
	f.checkWithoutBuild(2, "git diff for "+migrationsDir+": exit 128")
}

// Run from packages/envoy, as the step runs it, the guard names only the
// migrations a change adds: a README edit beside an edit of a migration the base
// holds passes, and the same README edit beside a migration staged in the
// checkout's tree is refused, naming it.
func TestFindsOnlyAddedMigrationsFromEnvoyDirectory(t *testing.T) {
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
	assertRun(t, guardArgs(base), gitWithFixtures(f), f.build, 0, "ok")
	write(migrationsDir+added, "SELECT 2;\n")
	gitForTest(t, root, "add", "--", migrationsDir+added)
	assertRun(t, guardArgs(base), gitWithFixtures(f), f.build, 1, readme, "migration "+added)
}

// A merged range whose first entry edits the README beside a setting of its own
// and whose second entry puts the README back reads the README unchanged from
// base to HEAD; the first entry is still refused, since each entry is a merged
// change of its own, and the second, which changes only the README, builds
// nothing.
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
	var stdout, stderr bytes.Buffer
	if code := run(guardArgs(base), &stdout, &stderr, gitWithFixtures(f), f.build); code != 1 {
		t.Fatalf("exit = %d, want 1\nstdout: %s\nstderr: %s", code, &stdout, &stderr)
	}
	want := "dispatch-readme-guard: entry " + edit + " (entry 1: edit the README beside a setting): leave " +
		readme + " unchanged when adding these identities:\n" +
		"  setting DISPATCH_ADDED_BESIDE_THE_EDIT\n"
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q", &stdout, want)
	}
	if !slices.Equal(f.built, []string{"base", edit}) {
		t.Errorf("built %v, want [base %s]: the entry that edits the README and the base below it", f.built, edit)
	}
}
