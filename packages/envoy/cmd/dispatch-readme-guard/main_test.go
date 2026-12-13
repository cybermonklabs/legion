package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/openapifiles"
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
	t                        *testing.T
	root, baseTree, worktree string
	base, head               map[string][]byte
	diffCode                 int
	builds                   int
	buildCommands            []buildCommand
	worktreeRemovals         int
	baseTooOld               bool
}

type buildCommand struct {
	dir  string
	args []string
}

func newGuardFixture(t *testing.T) *guardFixture {
	t.Helper()
	f := &guardFixture{
		t: t, root: t.TempDir(), baseTree: t.TempDir(),
		base: map[string][]byte{}, head: map[string][]byte{}, diffCode: 1,
	}
	for _, name := range []string{"settings", "openapi-v1", "openapi-v2", "mounted-paths"} {
		data, err := os.ReadFile(filepath.Join("testdata", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		f.base[name], f.head[name] = data, data
	}
	for _, tree := range []string{f.root, f.baseTree} {
		writeGuardFile(t, tree, "packages/envoy/cmd/dispatch/main.go", "package main\n")
	}
	return f
}

func writeGuardFile(t *testing.T, tree, path, data string) {
	t.Helper()
	path = filepath.Join(tree, path)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *guardFixture) build(_, _, tmp string, _ commandRunner) (func() error, error) {
	f.builds++
	return nil, os.CopyFS(filepath.Join(tmp, "worktree"), os.DirFS(f.baseTree))
}

func (f *guardFixture) runCommand(dir, name string, args ...string) ([]byte, string, int) {
	if name == "git" {
		switch {
		case slices.Equal(args, []string{"rev-parse", "--show-toplevel"}):
			return []byte(f.root + "\n"), "", 0
		case slices.Equal(args, []string{"-C", f.root, "rev-parse", "--verify", "--quiet", "--end-of-options", "base-ref^{commit}"}):
			return []byte("base-sha\n"), "", 0
		case slices.Equal(args, []string{"-C", f.root, "diff", "--quiet", "base-sha", "--", readme}):
			return nil, "", f.diffCode
		case len(args) == 7 && args[0] == "-C" && args[1] == f.root &&
			slices.Equal(args[2:5], []string{"worktree", "add", "--detach"}) && args[6] == "base-sha":
			f.worktree = args[5]
			if err := os.CopyFS(f.worktree, os.DirFS(f.baseTree)); err != nil {
				f.t.Fatal(err)
			}
			return nil, "", 0
		case slices.Equal(args, []string{"-C", f.root, "worktree", "remove", "--force", f.worktree}):
			f.worktreeRemovals++
			if err := os.RemoveAll(f.worktree); err != nil {
				f.t.Fatal(err)
			}
			return nil, "", 0
		}
	} else if name == "go" {
		f.buildCommands = append(f.buildCommands, buildCommand{dir: dir, args: slices.Clone(args)})
		return nil, "", 0
	} else {
		binary := filepath.Base(name)
		if binary == "base" || binary == "head" {
			tables := f.head
			if binary == "base" {
				tables = f.base
			}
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

func (f *guardFixture) writeHooks(tree string, paths map[string]any) {
	f.t.Helper()
	data, err := json.Marshal(map[string]any{
		"openapi": "3.1.0", "info": map[string]any{},
		"paths": paths, "components": map[string]any{},
	})
	if err != nil {
		f.t.Fatal(err)
	}
	if err := openapifiles.Write(filepath.Join(tree, testHooksDocument), data); err != nil {
		f.t.Fatal(err)
	}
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

func TestNewTestSettingWithREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.addSetting("DISPATCH_TEST_NEW_SETTING")
	f.check(1, readme, "DISPATCH_TEST_NEW_SETTING")
}

func TestNewMountedPathWithREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.addMountedPath("process", "GET", "/new-mounted-path")
	f.check(1, readme, "process GET /new-mounted-path")
}

func TestNewTestHookWithREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.writeHooks(f.root, map[string]any{
		"/api/v1/live/_test/new-hook": map[string]any{"post": map[string]any{"x-test-hook": true}},
		"/api/v2/_test/live/new-hook": map[string]any{"post": map[string]any{"x-test-hook": true}},
	})
	f.check(1, readme, "v1 POST /api/v1/live/_test/new-hook", "v2 POST /api/v2/_test/live/new-hook")
}

func TestMovedTestHookWithREADMEEdit(t *testing.T) {
	f := newGuardFixture(t)
	f.editHead("openapi-v1", func(doc map[string]any) {
		delete(doc["paths"].(map[string]any), "/api/v1/live/_test/disconnect")
	})
	f.editHead("openapi-v2", func(doc map[string]any) {
		delete(doc["paths"].(map[string]any), "/api/v2/_test/live/disconnect")
	})
	f.writeHooks(f.root, map[string]any{
		"/api/v1/live/_test/disconnect": map[string]any{"post": map[string]any{"x-test-hook": true}},
		"/api/v2/_test/live/disconnect": map[string]any{"post": map[string]any{"x-test-hook": true}},
	})
	f.check(0, "ok")
}

func TestTestHookMethodsAndPathMetadata(t *testing.T) {
	f := newGuardFixture(t)
	f.writeHooks(f.root, map[string]any{
		"/api/v1/live/_test/disconnect": map[string]any{
			"POST":       map[string]any{"description": "New description."},
			"parameters": []any{}, "summary": "New summary.", "connect": map[string]any{},
		},
		"/api/v2/_test/live/disconnect": map[string]any{"POST": map[string]any{}},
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
	if f.builds != 1 {
		t.Errorf("invoked the builder %d times, want 1", f.builds)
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
	cmd.Dir = testcheckout.In(t, dir)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func scratchRepository(t *testing.T) string {
	t.Helper()
	base := gitForTest(t, "", "rev-parse", "HEAD")
	objects := gitForTest(t, "", "rev-parse", "--path-format=absolute", "--git-path", "objects")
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
	assertRun(t, []string{"--base", base}, gitWithFixtures(f), f.build, 1, readme, "v1 GET /api/v1/new-route")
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

func TestBuildDispatchBinariesUsesTreeTagRule(t *testing.T) {
	const tagged = "//go:build testhooks\n\npackage main\n"
	for _, test := range []struct {
		name                   string
		baseFiles, headFiles   map[string]string
		baseTagged, headTagged bool
	}{
		{name: "untagged"},
		{name: "head", headFiles: map[string]string{"hooks.go": tagged}, headTagged: true},
		{name: "base", baseFiles: map[string]string{"hooks.go": tagged}, baseTagged: true},
		{
			name: "both", baseFiles: map[string]string{"hooks.go": tagged}, headFiles: map[string]string{"hooks.go": tagged},
			baseTagged: true, headTagged: true,
		},
		{
			name: "compound", headFiles: map[string]string{"hooks.go": "//go:build linux && (testhooks || race)\n\npackage main\n"},
			headTagged: true,
		},
		{
			name: "negated", headFiles: map[string]string{"hooks.go": "//go:build !testhooks\n\npackage main\n"},
			headTagged: true,
		},
		{name: "prefix", headFiles: map[string]string{"hooks.go": "//go:build othertesthooks\n\npackage main\n"}},
		{name: "suffix", headFiles: map[string]string{"hooks.go": "//go:build testhooks2\n\npackage main\n"}},
		{name: "underscore", headFiles: map[string]string{"hooks.go": "//go:build testhooks_extra\n\npackage main\n"}},
		{name: "dot", headFiles: map[string]string{"hooks.go": "//go:build testhooks.extra\n\npackage main\n"}},
		{name: "after-package", headFiles: map[string]string{"hooks.go": "package main\n//go:build testhooks\n"}},
		{name: "test-file", headFiles: map[string]string{"hooks_test.go": tagged}, headTagged: true},
		{name: "nested-file", headFiles: map[string]string{"nested/hooks.go": tagged}},
		{name: "not-go-file", headFiles: map[string]string{"hooks.txt": tagged}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newGuardFixture(t)
			for name, data := range test.baseFiles {
				writeGuardFile(t, f.baseTree, filepath.Join("packages/envoy/cmd/dispatch", name), data)
			}
			for name, data := range test.headFiles {
				writeGuardFile(t, f.root, filepath.Join("packages/envoy/cmd/dispatch", name), data)
			}
			tmp := filepath.Join(t.TempDir(), "build[trees]")
			cleanup, err := buildDispatchBinaries(f.root, "base-sha", tmp, f.runCommand)
			if cleanup != nil {
				t.Cleanup(func() {
					if err := cleanup(); err != nil {
						t.Error(err)
					}
				})
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(f.buildCommands) != 2 {
				t.Fatalf("build commands = %v, want one per side", f.buildCommands)
			}
			for i, side := range []struct {
				name, tree string
				tagged     bool
			}{{"base", f.worktree, test.baseTagged}, {"head", f.root, test.headTagged}} {
				want := []string{"build"}
				if side.tagged {
					want = append(want, "-tags", "testhooks")
				}
				want = append(want, "-o", filepath.Join(tmp, side.name), "./cmd/dispatch")
				got := f.buildCommands[i]
				if got.dir != filepath.Join(side.tree, "packages/envoy") || !slices.Equal(got.args, want) {
					t.Errorf("%s build = %q in %q, want %q in %q", side.name, got.args, got.dir, want, filepath.Join(side.tree, "packages/envoy"))
				}
			}
		})
	}
}

func TestBaseWorktreeLifecycle(t *testing.T) {
	for _, test := range []struct {
		name                    string
		setup                   func(*guardFixture)
		failBuild, failCheckout bool
		wantCode                int
		wantText                string
	}{
		{name: "unchanged", wantCode: 0, wantText: "ok"},
		{
			name: "added-setting", wantCode: 1, wantText: "DISPATCH_TEST_NEW_SETTING",
			setup: func(f *guardFixture) { f.addSetting("DISPATCH_TEST_NEW_SETTING") },
		},
		{name: "build-error", failBuild: true, wantCode: 2, wantText: "build base envoy-dispatch"},
		{
			name: "read-error", wantCode: 2, wantText: "base settings JSON",
			setup: func(f *guardFixture) { f.base["settings"] = nil },
		},
		{name: "checkout-error", failCheckout: true, wantCode: 2, wantText: "check out base commit"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newGuardFixture(t)
			for _, tree := range []string{f.baseTree, f.root} {
				f.writeHooks(tree, map[string]any{
					"/api/v1/live/_test/existing-hook": map[string]any{"post": map[string]any{}},
					"/api/v2/_test/live/existing-hook": map[string]any{"post": map[string]any{}},
				})
			}
			if test.setup != nil {
				test.setup(f)
			}
			command := func(dir, name string, args ...string) ([]byte, string, int) {
				if test.failBuild && name == "go" {
					return nil, "build failed", 1
				}
				out, detail, code := f.runCommand(dir, name, args...)
				if test.failCheckout && name == "git" && len(args) == 7 && args[3] == "add" {
					return nil, "checkout failed", 1
				}
				return out, detail, code
			}
			assertRun(t, []string{"--base", "base-ref"}, command, buildDispatchBinaries, test.wantCode, test.wantText)
			if f.worktreeRemovals != 1 {
				t.Errorf("base worktree removals = %d, want 1", f.worktreeRemovals)
			}
			if _, err := os.Stat(f.worktree); !os.IsNotExist(err) {
				t.Errorf("base worktree still exists or cannot be checked: %v", err)
			}
		})
	}
}

func TestIncompleteTestHookDocumentFailsClosed(t *testing.T) {
	for _, test := range []struct{ name, path, data, want string }{
		{"missing-metadata", "paths/%2Fapi%2Fv1%2F_test%2Fhook.json", `{"post":{}}`, "metadata.json"},
		{"invalid-metadata", "metadata.json", `{`, "unexpected end"},
	} {
		for _, side := range []string{"base", "head"} {
			t.Run(side+"/"+test.name, func(t *testing.T) {
				f := newGuardFixture(t)
				tree := f.baseTree
				if side == "head" {
					tree = f.root
				}
				writeGuardFile(t, tree, filepath.Join(openapifiles.Directory(testHooksDocument), test.path), test.data)
				f.check(2, side+" test-hook OpenAPI", test.want)
			})
		}
	}
}
