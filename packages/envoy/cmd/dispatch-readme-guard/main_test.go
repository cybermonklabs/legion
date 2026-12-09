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
	t              *testing.T
	base, head     map[string][]byte
	diffCode       int
	migrationDiff  string
	migrationCode  int
	migrationCalls int
	builds         int
	baseTooOld     bool
}

func newGuardFixture(t *testing.T) *guardFixture {
	t.Helper()
	f := &guardFixture{t: t, base: map[string][]byte{}, head: map[string][]byte{}, diffCode: 1}
	for _, name := range []string{"settings", "openapi-v1", "openapi-v2", "mounted-paths"} {
		data, err := os.ReadFile(filepath.Join("testdata", name+".json"))
		if err != nil {
			t.Fatal(err)
		}
		f.base[name], f.head[name] = data, data
	}
	return f
}

func (f *guardFixture) build(_, _, _ string, _ commandRunner) error {
	f.builds++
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
		case slices.Equal(args, []string{"-C", "/repo", "diff", "--name-only", "-z", "--no-renames", "--diff-filter=A", "base-sha", "--", migrationsDir}):
			f.migrationCalls++
			return []byte(f.migrationDiff), "", f.migrationCode
		}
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
	assertRun(t, []string{"--base", base}, gitWithFixtures(f), f.build, 1, readme, "v1 GET /api/v1/new-route")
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
	assertRun(t, []string{"--base", base}, gitWithFixtures(f), f.build, 1, readme, "migration "+name)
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
			assertRun(t, args, nil, nil, 2)
		})
	}
}
