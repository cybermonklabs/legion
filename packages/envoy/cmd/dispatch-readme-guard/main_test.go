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

type guardFixture struct {
	t          *testing.T
	base, head map[string][]byte
	// readmePatch is what `git diff <base> -- README` prints: empty for a tree that does not edit
	// the README. Its default adds a line that names each identity the row adds, since a row that
	// edits the README while adding an identity is a row about documenting that identity.
	readmePatch string
	// readmeDiffFails is that `git diff -- README` itself failed, which the guard answers 2.
	readmeDiffFails bool
	// revisions holds the tables of a build named for its commit: an entry of a
	// merge group below its last one.
	revisions map[string]map[string][]byte
	// entries is what the fake git lists for base-sha..HEAD on a run of a
	// merged range: one merge commit unless a test names a group's.
	entries []string
	// entryDiffs answers git diff --quiet for each step of a group, keyed by
	// its revisions: "<below> <entry>", or "<below>" for the working tree.
	entryDiffs map[string]int
	// entryFiles answers git diff --name-only for a step of a group that edits
	// the README, keyed as entryDiffs is.
	entryFiles map[string]string
	// entryPatches answers git diff -- README, the patch, for a step of a group
	// that edits the README beside other files, keyed as entryDiffs is.
	entryPatches map[string]string
	builds       int
	built        []string
	baseTooOld   bool
}

// readmePatchNaming is a patch that deletes one README line naming an identity that is gone and
// adds one line for each of tokens.
func readmePatchNaming(tokens ...string) string {
	patch := "diff --git a/" + readme + " b/" + readme + "\n--- a/" + readme + "\n+++ b/" + readme + "\n@@ -1,2 +1,2 @@\n" +
		"-The setting DISPATCH_GONE_SETTING is read no more.\n"
	for _, token := range tokens {
		patch += "+Dispatch reads " + token + " at each start.\n"
	}
	return patch
}

// newGuardFixture starts a fixture for a run of no merged range: REGISTRY_MODE,
// which marks one, is cleared, whatever the test process inherited.
func newGuardFixture(t *testing.T) *guardFixture {
	t.Helper()
	t.Setenv("REGISTRY_MODE", "")
	f := &guardFixture{
		t: t, base: map[string][]byte{}, head: map[string][]byte{}, readmePatch: readmePatchNaming(),
		revisions: map[string]map[string][]byte{},
		entries:   []string{"merge-sha"}, entryDiffs: map[string]int{}, entryFiles: map[string]string{},
		entryPatches: map[string]string{},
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

func (f *guardFixture) build(_, _, out string, _ commandRunner) error {
	f.builds++
	f.built = append(f.built, filepath.Base(out))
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
			// The guard before this release asked only whether the README changed. The fixture
			// answers that too, so a control can run a row against that guard and see it refuse.
			if f.readmePatch == "" {
				return nil, "", 0
			}
			return nil, "", 1
		case slices.Equal(args, []string{"-C", "/repo", "diff", "base-sha", "--", readme}):
			if f.readmeDiffFails {
				return nil, "fatal: bad revision", 128
			}
			return []byte(f.readmePatch), "", 0
		case slices.Equal(args, []string{"-C", "/repo", "rev-list", "--first-parent", "--reverse", "base-sha..HEAD"}):
			return []byte(strings.Join(f.entries, "\n") + "\n"), "", 0
		case len(args) > 6 && slices.Equal(args[:4], []string{"-C", "/repo", "diff", "--quiet"}) &&
			slices.Equal(args[len(args)-2:], []string{"--", readme}):
			if code, ok := f.entryDiffs[strings.Join(args[4:len(args)-2], " ")]; ok {
				return nil, "", code
			}
		case len(args) > 6 && slices.Equal(args[:3], []string{"-C", "/repo", "diff"}) && !strings.HasPrefix(args[3], "--") &&
			slices.Equal(args[len(args)-2:], []string{"--", readme}):
			if patch, ok := f.entryPatches[strings.Join(args[3:len(args)-2], " ")]; ok {
				return []byte(patch), "", 0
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
	f.readmePatch = readmePatchNaming(path)
}

func (f *guardFixture) addSetting(name string) {
	f.editHead("settings", func(doc map[string]any) {
		doc["settings"] = append(doc["settings"].([]any), map[string]any{"name": name})
	})
	f.readmePatch = readmePatchNaming(name)
}

func (f *guardFixture) addMountedPath(mux, method, pattern string) {
	f.editHead("mounted-paths", func(doc map[string]any) {
		doc["paths"] = append(doc["paths"].([]any), map[string]any{
			"package": "cmd/dispatch", "mux": mux, "method": method, "pattern": pattern,
		})
	})
	f.readmePatch = readmePatchNaming(pattern)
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
	f.addRoute("v1", "get", "/api/v1/new-route", map[string]any{})
	f.readmePatch = ""
	f.checkWithoutBuild(0, "ok")
}

func TestNewSettingWithoutREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.addSetting("DISPATCH_NEW_SETTING")
	f.readmePatch = ""
	f.checkWithoutBuild(0, "ok")
}

func TestNewMountedPathWithoutREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.addMountedPath("process", "GET", "/new-mounted-path")
	f.readmePatch = ""
	f.checkWithoutBuild(0, "ok")
}

// A tree that adds a setting may still delete the README's text about a setting it removes: that
// text documents a thing that is gone, and the generated settings table cannot hold it. The edit
// names the removed setting and never the added one.
func TestREADMEDeletionOfARemovedSettingWithNewSetting(t *testing.T) {
	f := newGuardFixture(t)
	f.addSetting("DISPATCH_NEW_SETTING")
	f.readmePatch = readmePatchNaming()
	f.check(0, "ok")
}

// An edit that adds a line naming the new setting is still refused, whatever else it deletes.
func TestREADMEEditNamingTheNewSettingBesideADeletion(t *testing.T) {
	f := newGuardFixture(t)
	f.addSetting("DISPATCH_NEW_SETTING")
	f.readmePatch = readmePatchNaming("DISPATCH_NEW_SETTING") + "-One more line about DISPATCH_GONE_SETTING.\n"
	f.check(1, readme, "DISPATCH_NEW_SETTING")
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
	f.entryPatches["base-sha entry-1"] = readmePatchNaming("/api/v2/new-route")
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

// scratchRepository is scratchHistory with the README edited in the working tree to edited, which
// the row that calls it writes to name its added identity. It returns the base.
func scratchRepository(t *testing.T, edited string) string {
	t.Helper()
	root, base := scratchHistory(t)
	if err := os.WriteFile(filepath.Join(root, readme), []byte(edited), 0o644); err != nil {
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
	base := scratchRepository(t, "This release adds GET /api/v1/new-route.\n")
	assertRun(t, []string{"--base", base}, gitWithFixtures(f), f.build, 1, readme, "v1 GET /api/v1/new-route")
	gitForTest(t, "", "checkout", "--", "cmd/dispatch/README.md")
	assertRun(t, []string{"--base", base}, gitWithFixtures(f), f.build, 0, "ok")
	t.Log("control: an added route and a README edit fail; reverting the edit passes")
}

// A merge group's head as the queue builds it: the base, then one commit for
// each entry. The first entry adds a route and leaves the README; the second
// edits the README alone, naming that route. Comparing the whole group with its
// base charged the first entry's route to the second entry's edit. An entry that
// changes only the README can add no identity, so no server is built for it.
func TestMergeGroupREADMEEditBehindAnEntryThatAddsARoute(t *testing.T) {
	f := newGuardFixture(t)
	mergedRangeRun(t)
	root, base := scratchHistory(t)
	f.addRoute("v2", "get", "/api/v2/added-ahead", map[string]any{})
	routeEntry := commitScratch(t, root, "entry 1: add a route", map[string]string{"packages/envoy/route.txt": "a route\n"})
	f.revisionLikeHead(routeEntry)
	commitScratch(t, root, "entry 2: edit the README", map[string]string{readme: "Edited README for /api/v2/added-ahead.\n"})
	assertRun(t, []string{"--base", base}, gitWithFixtures(f), f.build, 0, "ok")
	if len(f.built) != 0 {
		t.Errorf("built %v, want none: the entry that edits the README changes nothing else", f.built)
	}
}

// The entry that edits the README is still held to the identities it adds
// itself, and only to those, and the refusal names its commit and subject. Its
// README line names the route an entry ahead of it added too, which it is not
// charged with.
func TestMergeGroupREADMEEntryIsHeldToItsOwnIdentities(t *testing.T) {
	f := newGuardFixture(t)
	mergedRangeRun(t)
	root, base := scratchHistory(t)
	f.addRoute("v2", "get", "/api/v2/added-ahead", map[string]any{})
	routeEntry := commitScratch(t, root, "entry 1: add a route", map[string]string{"packages/envoy/route.txt": "a route\n"})
	f.revisionLikeHead(routeEntry)
	f.addSetting("DISPATCH_ADDED_BESIDE_THE_EDIT")
	readmeEntry := commitScratch(t, root, "entry 2: edit the README beside a setting", map[string]string{
		readme: "Dispatch reads DISPATCH_ADDED_BESIDE_THE_EDIT and serves /api/v2/added-ahead.\n", "packages/envoy/setting.txt": "a setting\n",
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
		readme: "Dispatch reads DISPATCH_ADDED_BESIDE_THE_EDIT.\n", "packages/envoy/setting.txt": "a setting\n",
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

// An entry of a merged range is judged by the lines its own step adds to the
// README. Here the first of two entries edits the README beside a setting it
// adds, so its step runs from the base to its own commit: an edit whose added
// line names the setting is refused, and one whose added line does not passes.
func TestMergeGroupEntryIsJudgedByTheLinesItAdds(t *testing.T) {
	for _, c := range []struct {
		name, line string
		want       int
		wantText   []string
	}{
		{"names its setting", "Dispatch reads DISPATCH_ADDED_BY_ENTRY_1.\n", 1, []string{
			"(entry 1: edit the README beside a setting): leave " + readme, "setting DISPATCH_ADDED_BY_ENTRY_1",
		}},
		{"names nothing it adds", "Dispatch's README is reworded.\n", 0, []string{"ok"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newGuardFixture(t)
			mergedRangeRun(t)
			root, base := scratchHistory(t)
			f.addSetting("DISPATCH_ADDED_BY_ENTRY_1")
			entry := commitScratch(t, root, "entry 1: edit the README beside a setting", map[string]string{
				readme: c.line, "packages/envoy/setting.txt": "a setting\n",
			})
			f.revisionLikeHead(entry)
			commitScratch(t, root, "entry 2: change another file", map[string]string{"packages/envoy/other.txt": "other\n"})
			assertRun(t, []string{"--base", base}, gitWithFixtures(f), f.build, c.want, c.wantText...)
			if !slices.Equal(f.built, []string{"base", entry}) {
				t.Errorf("built %v, want [base %s]: the entry that edits the README and the base below it", f.built, entry)
			}
		})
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
			commitScratch(t, root, "edit the README", map[string]string{readme: "Edited README for /api/v2/added-first.\n"})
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
		readme: "Main's line about /api/v2/main-route.\n" + string(contents), "packages/envoy/route.txt": "main's route\n",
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
	commitScratch(t, root, "edit the README", map[string]string{readme: "Edited README for /api/v2/new-route.\n"})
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
	scratchRepository(t, "Edited README.\n")
	assertRun(t, []string{"--base", "no-such-commit"}, gitWithFixtures(f), f.build, 2, "no-such-commit")
	if f.builds != 0 {
		t.Errorf("invoked the builder %d times, want 0", f.builds)
	}
}

func TestGitDiffError(t *testing.T) {
	f := newGuardFixture(t)
	f.readmeDiffFails = true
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
