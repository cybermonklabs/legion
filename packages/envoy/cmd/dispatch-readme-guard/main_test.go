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

	"github.com/sjawhar/envoy/internal/dispatch/openapifiles"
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
	builds     int
	built      []string
	baseTooOld bool
}

// newGuardFixture starts a fixture for a run of no merged range: REGISTRY_MODE,
// which marks one, is cleared, whatever the test process inherited.
func newGuardFixture(t *testing.T) *guardFixture {
	t.Helper()
	t.Setenv("REGISTRY_MODE", "")
	f := &guardFixture{
		t: t, base: map[string][]byte{}, head: map[string][]byte{},
		revisions: map[string]map[string][]byte{}, diffCode: 1,
		entries: []string{"merge-sha"}, entryDiffs: map[string]int{}, entryFiles: map[string]string{},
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

// tablesOf is the tables of the build named binary: base, head, or a revision's.
func (f *guardFixture) tablesOf(binary string) (map[string][]byte, bool) {
	switch binary {
	case "base":
		return f.base, true
	case "head":
		return f.head, true
	}
	tables, ok := f.revisions[binary]
	return tables, ok
}

// build keeps the test hooks' document of the build's tables beside it, as buildDispatchBinaries
// keeps the one its tree's entries assemble (copyTestHookEntries).
func (f *guardFixture) build(_, _, out string, _ commandRunner) error {
	f.builds++
	f.built = append(f.built, filepath.Base(out))
	if tables, ok := f.tablesOf(filepath.Base(out)); ok {
		if hooks, ok := tables["test-hooks"]; ok {
			return os.WriteFile(hooksFile(out), hooks, 0o644)
		}
	}
	return nil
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
		}
	} else {
		binary := filepath.Base(name)
		if tables, ok := f.tablesOf(binary); ok {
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

// setHooks gives tables a test hooks' document holding paths.
func (f *guardFixture) setHooks(tables map[string][]byte, paths map[string]any) {
	f.t.Helper()
	data, err := json.Marshal(map[string]any{"openapi": "3.1.0", "info": map[string]any{}, "paths": paths, "components": map[string]any{}})
	if err != nil {
		f.t.Fatal(err)
	}
	tables["test-hooks"] = data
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
	assertRun(f.t, []string{"--base", "base-ref"}, f.runCommand, f.build, wantCode, wantText...)
}

func (f *guardFixture) checkWithoutBuild(wantCode int, wantText ...string) {
	f.t.Helper()
	f.check(wantCode, wantText...)
	if f.builds != 0 {
		f.t.Errorf("invoked the builder %d times, want 0", f.builds)
	}
}

func assertRun(t *testing.T, args []string, command commandRunner, build binaryBuilder, wantCode int, wantText ...string) {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(args, &stdout, &stderr, command, build)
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

// A hook a tree's test hooks' document adds is an added route, though neither public document
// lists it.
func TestNewTestHookInTheHooksDocumentWithREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.setHooks(f.head, map[string]any{
		"/api/v1/live/_test/new-hook": map[string]any{"post": map[string]any{}},
		"/api/v2/_test/live/new-hook": map[string]any{"post": map[string]any{}},
	})
	f.check(1, readme, "v1 POST /api/v1/live/_test/new-hook", "v2 POST /api/v2/_test/live/new-hook")
}

// A hook the public documents of the change's base list and the hooks' document of its head holds
// is no added route: the identity is the same, wherever the tree's build lists it.
func TestMovedTestHookWithREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.editHead("openapi-v1", func(doc map[string]any) {
		delete(doc["paths"].(map[string]any), "/api/v1/live/_test/disconnect")
	})
	f.editHead("openapi-v2", func(doc map[string]any) {
		delete(doc["paths"].(map[string]any), "/api/v2/_test/live/disconnect")
	})
	f.setHooks(f.head, map[string]any{
		"/api/v1/live/_test/disconnect": map[string]any{"POST": map[string]any{"description": "New."}, "parameters": []any{}},
		"/api/v2/_test/live/disconnect": map[string]any{"post": map[string]any{}},
	})
	f.check(0, "ok")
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

func gitForTest(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// scratchRepository is scratchHistory with the README edited in the working
// tree. It returns the base.
func scratchRepository(t *testing.T) string {
	t.Helper()
	root, base := scratchHistory(t)
	if err := os.WriteFile(filepath.Join(root, readme), []byte("Edited README.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	return base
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
			return execute(dir, name, args...)
		}
		return f.runCommand(dir, name, args...)
	}
}

func TestFindsREADMEEditFromEnvoyDirectory(t *testing.T) {
	f := newGuardFixture(t)
	f.addRoute("v1", "get", "/api/v1/new-route", map[string]any{})
	base := scratchRepository(t)
	assertRun(t, []string{"--base", base}, gitWithFixtures(f), f.build, 1, readme, "v1 GET /api/v1/new-route")
	gitForTest(t, "", "checkout", "--", "cmd/dispatch/README.md")
	assertRun(t, []string{"--base", base}, gitWithFixtures(f), f.build, 0, "ok")
	t.Log("control: an added route and a README edit fail; reverting the edit passes")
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
	assertRun(t, []string{"--base", base}, gitWithFixtures(f), f.build, 0, "ok")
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
	if code := run([]string{"--base", base}, &stdout, &stderr, gitWithFixtures(f), f.build); code != 1 {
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

// A merged range of one member is judged as an entry too: one that changes
// only the README is judged without a build.
func TestOneMemberGroupREADMEOnlyEntryBuildsNothing(t *testing.T) {
	f := newGuardFixture(t)
	mergedRangeRun(t)
	root, base := scratchHistory(t)
	commitScratch(t, root, "the one entry: edit the README", map[string]string{readme: "Edited README.\n"})
	assertRun(t, []string{"--base", base}, gitWithFixtures(f), f.build, 0, "ok")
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
	if code := run([]string{"--base", base}, &stdout, &stderr, gitWithFixtures(f), f.build); code != 1 {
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
				assertRun(t, []string{"--base", base}, gitWithFixtures(f), f.build, 0, "ok")
				return
			}
			assertRun(t, []string{"--base", base}, gitWithFixtures(f), f.build, 1,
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
	assertRun(t, []string{"--base", mainCommit}, gitWithFixtures(f), f.build, 0, "ok")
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
	if code := run([]string{"--base", base}, &stdout, &stderr, gitWithFixtures(f), f.build); code != 1 {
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
	assertRun(t, []string{"--base", "no-such-commit"}, gitWithFixtures(f), f.build, 2, "no-such-commit")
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
	for _, args := range [][]string{nil, {"--base"}, {"--base", "base-ref", "extra"}, {"--unknown"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			assertRun(t, args, nil, nil, 2)
		})
	}
}

// buildDispatchBinaries builds a tree as its build lines say: with -tags testhooks where a Go file
// of its cmd/dispatch names the tag before its package clause, and with none otherwise. It keeps
// the tree's test hooks' document beside the build where the tree holds its entries, and fails on
// entries that do not assemble.
func TestBuildDispatchBinariesBuildsATreeAsItsTagSays(t *testing.T) {
	const tagged = "//go:build testhooks\n\npackage main\n"
	for _, test := range []struct {
		name   string
		files  map[string]string
		tagged bool
	}{
		{name: "untagged", files: map[string]string{"main.go": "package main\n"}},
		{name: "tagged", files: map[string]string{"main.go": "package main\n", "hooks.go": tagged}, tagged: true},
		{name: "compound", files: map[string]string{"hooks.go": "//go:build linux && (testhooks || race)\n\npackage main\n"}, tagged: true},
		{name: "negated", files: map[string]string{"hooks.go": "//go:build !testhooks\n\npackage main\n"}, tagged: true},
		{name: "test file", files: map[string]string{"main.go": "package main\n", "hooks_test.go": tagged}, tagged: true},
		{name: "longer word", files: map[string]string{"hooks.go": "//go:build testhooks2 || mytesthooks || testhooks_x\n\npackage main\n"}},
		{name: "after the package clause", files: map[string]string{"hooks.go": "package main\n//go:build testhooks\n"}},
		{name: "nested", files: map[string]string{"main.go": "package main\n", "nested/hooks.go": tagged}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			for name, data := range test.files {
				writeTreeFile(t, root, filepath.Join("packages/envoy/cmd/dispatch", name), data)
			}
			out := filepath.Join(t.TempDir(), "head")
			var got []string
			build := func(dir, name string, args ...string) ([]byte, string, int) {
				if dir != filepath.Join(root, "packages/envoy") || name != "go" {
					t.Fatalf("unexpected command in %q: %s %v", dir, name, args)
				}
				got = args
				return nil, "", 0
			}
			if err := buildDispatchBinaries(root, "", out, build); err != nil {
				t.Fatal(err)
			}
			want := []string{"build"}
			if test.tagged {
				want = append(want, "-tags", "testhooks")
			}
			want = append(want, "-o", out, "./cmd/dispatch")
			if !slices.Equal(got, want) {
				t.Errorf("build = %q, want %q", got, want)
			}
			if _, err := os.Stat(hooksFile(out)); !os.IsNotExist(err) {
				t.Errorf("a tree with no test hooks' entries kept a hooks document (%v)", err)
			}
		})
	}
	t.Run("the tree's hooks document", func(t *testing.T) {
		root := t.TempDir()
		writeTreeFile(t, root, "packages/envoy/cmd/dispatch/hooks.go", tagged)
		entries := openapifiles.Directory(testHooksDocument)
		writeTreeFile(t, root, filepath.Join(entries, "metadata.json"), `{"openapi":"3.1.0","info":{},"components":{}}`)
		writeTreeFile(t, root, filepath.Join(entries, "paths", "%2Fapi%2Fv1%2Flive%2F_test%2Frotate.json"), `{"post":{}}`)
		out := filepath.Join(t.TempDir(), "head")
		if err := buildDispatchBinaries(root, "", out, func(string, string, ...string) ([]byte, string, int) { return nil, "", 0 }); err != nil {
			t.Fatal(err)
		}
		ids := map[identity]struct{}{}
		if err := readTestHookIdentities("head", hooksFile(out), ids); err != nil {
			t.Fatal(err)
		}
		want := identity{kind: kindRoute, scope: "v1", method: "POST", path: "/api/v1/live/_test/rotate"}
		if _, ok := ids[want]; !ok || len(ids) != 1 {
			t.Errorf("hook identities = %v, want only %v", ids, want)
		}
	})
	t.Run("an incomplete hooks document", func(t *testing.T) {
		root := t.TempDir()
		writeTreeFile(t, root, "packages/envoy/cmd/dispatch/hooks.go", tagged)
		writeTreeFile(t, root, filepath.Join(openapifiles.Directory(testHooksDocument), "paths", "%2Fapi%2Fv1%2F_test%2Fhook.json"), `{"post":{}}`)
		out := filepath.Join(t.TempDir(), "head")
		err := buildDispatchBinaries(root, "", out, func(string, string, ...string) ([]byte, string, int) { return nil, "", 0 })
		if err == nil || !strings.Contains(err.Error(), "test-hook OpenAPI entries") {
			t.Fatalf("an entry tree with no metadata.json answered %v, want its refusal", err)
		}
	})
}

func writeTreeFile(t *testing.T, root, path, data string) {
	t.Helper()
	full := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}
