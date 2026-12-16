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
	builds          int
	baseTooOld      bool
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

func newGuardFixture(t *testing.T) *guardFixture {
	t.Helper()
	f := &guardFixture{t: t, base: map[string][]byte{}, head: map[string][]byte{}, readmePatch: readmePatchNaming()}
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
	cmd.Env = append(os.Environ(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null")
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

// scratchRepository is a real git repository holding the README, committed, and then edited with
// the one line edited gives, which the row that calls it writes to name its added identity.
func scratchRepository(t *testing.T, edited string) string {
	contents, err := os.ReadFile(filepath.Join("..", "dispatch", "README.md"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	gitForTest(t, root, "init", "--quiet")
	if err := os.MkdirAll(filepath.Dir(filepath.Join(root, readme)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, readme), contents, 0o644); err != nil {
		t.Fatal(err)
	}
	gitForTest(t, root, "add", "--", readme)
	gitForTest(t, root, "-c", "user.name=Test", "-c", "user.email=test@example.invalid", "commit", "--quiet", "-m", "base")
	base := gitForTest(t, root, "rev-parse", "HEAD")
	if err := os.WriteFile(filepath.Join(root, readme), []byte(edited), 0o644); err != nil {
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
	base := scratchRepository(t, "This release adds GET /api/v1/new-route.\n")
	assertRun(t, []string{"--base", base}, gitWithFixtures(f), f.build, 1, readme, "v1 GET /api/v1/new-route")
	gitForTest(t, "", "checkout", "--", "cmd/dispatch/README.md")
	assertRun(t, []string{"--base", base}, gitWithFixtures(f), f.build, 0, "ok")
	t.Log("control: an added route and a README edit fail; reverting the edit passes")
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
