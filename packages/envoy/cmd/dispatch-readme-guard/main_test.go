package main

import (
	"bytes"
	"encoding/json"
	"maps"
	"os"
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
//
// What the range facts hold for a given history is bazel/git-range.sh's, which
// bazel/git-range.test.sh tests over scratch repositories; these tests give the
// guard the facts that script writes and judge what it does with them.

type guardFixture struct {
	t          *testing.T
	base, head map[string][]byte
	// revisions holds the tables of a build named for its commit: an entry of a
	// merge group below its last one.
	revisions map[string]map[string][]byte
	// state is the range's state; steps, its changes, as git-range.sh writes
	// them: entry, subject, below, own, edits, only.
	state string
	steps [][6]string
	// trees names the revisions the facts hold a tree of.
	trees      []string
	builds     int
	built      []string
	baseTooOld bool
}

// newGuardFixture starts a fixture for a run of one change, the working tree
// against the base, which edits the README: the facts git-range.sh writes for
// a run that does not split a merged range.
func newGuardFixture(t *testing.T) *guardFixture {
	t.Helper()
	f := &guardFixture{
		t: t, base: map[string][]byte{}, head: map[string][]byte{},
		revisions: map[string]map[string][]byte{}, state: "changed",
		steps: [][6]string{{"", "", "base", "head", "1", "0"}},
		trees: []string{"base"},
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

// revisionLikeHead gives the build of revision the head's tables as they stand.
func (f *guardFixture) revisionLikeHead(revision string) {
	f.revisions[revision] = maps.Clone(f.head)
}

// facts writes the range's facts and answers the path --range takes.
func (f *guardFixture) facts() string {
	f.t.Helper()
	dir := filepath.Join(f.t.TempDir(), "range")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		f.t.Fatal(err)
	}
	write := func(name, contents string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(contents), 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	write("state", f.state+"\n")
	if f.state == "changed" {
		var steps strings.Builder
		for _, s := range f.steps {
			for _, field := range s {
				steps.WriteString(field + "\x00")
			}
		}
		write("steps", steps.String())
	}
	if len(f.trees) > 0 {
		if err := os.MkdirAll(filepath.Join(dir, "trees"), 0o755); err != nil {
			f.t.Fatal(err)
		}
	}
	for _, label := range f.trees {
		// The builds are the fixture's, so a tree's bytes are not read.
		write(filepath.Join("trees", label+".tar"), "")
	}
	return filepath.Join(dir, "state")
}

func (f *guardFixture) build(_, out string) error {
	f.builds++
	f.built = append(f.built, filepath.Base(out))
	return nil
}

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

func (f *guardFixture) check(wantCode int, wantText ...string) string {
	f.t.Helper()
	return assertRun(f.t, []string{"--range", f.facts()}, f.runCommand, f.build, wantCode, wantText...)
}

func (f *guardFixture) checkWithoutBuild(wantCode int, wantText ...string) {
	f.t.Helper()
	f.check(wantCode, wantText...)
	if f.builds != 0 {
		f.t.Errorf("invoked the builder %d times, want 0", f.builds)
	}
}

// assertRun runs the guard and checks its exit and words; it answers stdout.
func assertRun(t *testing.T, args []string, command commandRunner, build binaryBuilder, wantCode int, wantText ...string) string {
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
	return stdout.String()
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

// Where the README is the base's, the facts say unchanged and hold no step, and
// the guard passes without a build, whatever the change adds.
func TestNewIdentityWithoutREADMEEdit(t *testing.T) {
	for name, add := range map[string]func(*guardFixture){
		"route":        func(f *guardFixture) { f.addRoute("v1", "get", "/api/v1/new-route", map[string]any{}) },
		"setting":      func(f *guardFixture) { f.addSetting("DISPATCH_NEW_SETTING") },
		"mounted path": func(f *guardFixture) { f.addMountedPath("process", "GET", "/new-mounted-path") },
	} {
		t.Run(name, func(t *testing.T) {
			f := newGuardFixture(t)
			f.state, f.steps, f.trees = "unchanged", nil, nil
			add(f)
			f.checkWithoutBuild(0, "ok")
		})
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
	f.steps = [][6]string{
		{"commit-1", "subject of commit-1", "base", "entry-1", "1", "0"},
		{"commit-2", "subject of commit-2", "entry-1", "head", "0", "0"},
	}
	f.trees = []string{"base", "entry-1"}
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	f.revisionLikeHead("commit-1")
	f.check(1, "entry commit-1 (subject of commit-1): leave "+readme+" unchanged when adding these identities:", "v2 GET /api/v2/new-route")
	if !slices.Equal(f.built, []string{"base", "commit-1"}) {
		t.Errorf("built %v, want [base commit-1]: only the entry that edits the README", f.built)
	}
}

// An entry that changes only the README can add no identity, so no server is
// built for it, even where an entry ahead of it added a route.
func TestMergeGroupREADMEEditBehindAnEntryThatAddsARoute(t *testing.T) {
	f := newGuardFixture(t)
	f.steps = [][6]string{
		{"commit-1", "entry 1: add a route", "base", "entry-1", "0", "0"},
		{"commit-2", "entry 2: edit the README", "entry-1", "head", "1", "1"},
	}
	f.trees = nil
	f.addRoute("v2", "get", "/api/v2/added-ahead", map[string]any{})
	f.checkWithoutBuild(0, "ok")
}

// The entry that edits the README is held to the identities it adds itself, and
// only to those, and the refusal names its commit and subject.
func TestMergeGroupREADMEEntryIsHeldToItsOwnIdentities(t *testing.T) {
	f := newGuardFixture(t)
	f.steps = [][6]string{
		{"commit-1", "entry 1: add a route", "base", "entry-1", "0", "0"},
		{"commit-2", "entry 2: edit the README beside a setting", "entry-1", "head", "1", "0"},
	}
	f.trees = []string{"entry-1"}
	f.addRoute("v2", "get", "/api/v2/added-ahead", map[string]any{})
	f.revisionLikeHead("commit-1")
	f.addSetting("DISPATCH_ADDED_BESIDE_THE_EDIT")
	stdout := f.check(1)
	want := "dispatch-readme-guard: entry commit-2 (entry 2: edit the README beside a setting): leave " +
		readme + " unchanged when adding these identities:\n" +
		"  setting DISPATCH_ADDED_BESIDE_THE_EDIT\n"
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
	if !slices.Equal(f.built, []string{"commit-1", "head"}) {
		t.Errorf("built %v, want [commit-1 head]: the README entry and the entry below it", f.built)
	}
}

// A merged range of one member is judged as an entry too: one that changes only
// the README is judged without a build, and one that edits the README beside an
// identity of its own is refused, naming the entry's commit and subject.
func TestOneMemberGroup(t *testing.T) {
	t.Run("README only", func(t *testing.T) {
		f := newGuardFixture(t)
		f.steps = [][6]string{{"commit-1", "the one entry: edit the README", "base", "head", "1", "1"}}
		f.trees = nil
		f.checkWithoutBuild(0, "ok")
	})
	t.Run("README beside a setting", func(t *testing.T) {
		f := newGuardFixture(t)
		f.steps = [][6]string{{"commit-1", "the one entry: edit the README beside a setting", "base", "head", "1", "0"}}
		f.addSetting("DISPATCH_ADDED_BESIDE_THE_EDIT")
		stdout := f.check(1)
		want := "dispatch-readme-guard: entry commit-1 (the one entry: edit the README beside a setting): leave " +
			readme + " unchanged when adding these identities:\n" +
			"  setting DISPATCH_ADDED_BESIDE_THE_EDIT\n"
		if stdout != want {
			t.Errorf("stdout = %q, want %q", stdout, want)
		}
		if !slices.Equal(f.built, []string{"base", "head"}) {
			t.Errorf("built %v, want [base head]", f.built)
		}
	})
}

// A run that judges one change names no entry, and judges the whole range with
// the same builds and words as before: a branch can add a route in one commit
// and edit the README in the next, and its pull request's run refuses that.
func TestWholeChangeJudgment(t *testing.T) {
	f := newGuardFixture(t)
	f.addRoute("v2", "get", "/api/v2/new-route", map[string]any{})
	stdout := f.check(1)
	want := "dispatch-readme-guard: leave " + readme + " unchanged when adding these identities:\n" +
		"  route v2 GET /api/v2/new-route\n"
	if stdout != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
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

// A run whose facts name no base, facts the guard cannot read, and a step whose
// revision the facts hold no tree of each exit 2 and build nothing: a guard that
// read no range has judged nothing.
func TestFactsThatJudgeNothingFail(t *testing.T) {
	for _, c := range []struct {
		name   string
		edit   func(*guardFixture)
		output string
	}{
		{"no base", func(f *guardFixture) { f.state = "unset" }, "LEGION_BASE_SHA is not set"},
		{"the no-base fact", func(f *guardFixture) { f.state = "none" }, "CI_COMPARISON_KIND=none"},
		{"an unknown state", func(f *guardFixture) { f.state = "maybe" }, `"maybe"`},
		{"no tree of the base", func(f *guardFixture) { f.trees = nil }, "no tree of base"},
		{"a flag that is no flag", func(f *guardFixture) { f.steps[0][4] = "yes" }, `"yes"`},
		{"an unknown label", func(f *guardFixture) { f.steps[0][2] = "main" }, `"main"`},
		{"a step from no step's end", func(f *guardFixture) {
			f.steps = [][6]string{{"commit-2", "s", "entry-1", "head", "1", "1"}}
		}, "starts at entry-1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := newGuardFixture(t)
			c.edit(f)
			f.checkWithoutBuild(2, c.output)
		})
	}
	t.Run("a cut record", func(t *testing.T) {
		f := newGuardFixture(t)
		path := f.facts()
		if err := os.WriteFile(filepath.Join(filepath.Dir(path), "steps"), []byte("\x00\x00base\x00head\x001\x00"), 0o644); err != nil {
			t.Fatal(err)
		}
		assertRun(t, []string{"--range", path}, f.runCommand, f.build, 2, "not records of six")
		if f.builds != 0 {
			t.Errorf("invoked the builder %d times, want 0", f.builds)
		}
	})
	t.Run("no facts at all", func(t *testing.T) {
		f := newGuardFixture(t)
		assertRun(t, []string{"--range", filepath.Join(t.TempDir(), "state")}, f.runCommand, f.build, 2, "read the range's state")
	})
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
	for _, args := range [][]string{nil, {"--range"}, {"--range", "state", "extra"}, {"--unknown"}, {"--base", "base-ref"}} {
		t.Run(strings.Join(args, " "), func(t *testing.T) {
			assertRun(t, args, nil, nil, 2)
		})
	}
}
