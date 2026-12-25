package main

import (
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func stagedGitBase(t *testing.T, root, commit string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"state": "base\n",
		"paths": strings.Join(crossingBasePaths, "\n") + "\n",
		"names": "manifest.json\n",
		"named": "",
	}
	for _, file := range crossingBasePaths {
		if listed := gitIn(t, root, "ls-tree", "--name-only", commit, "--", file); strings.TrimSpace(listed) == file {
			files["files/"+file] = gitIn(t, root, "show", commit+":"+file)
		}
	}
	for _, file := range strings.Split(gitIn(t, root, "ls-tree", "-rz", "--name-only", commit), "\x00") {
		if path.Base(file) == "manifest.json" {
			files["named"] += file + "\x00"
		}
	}
	putFiles(t, dir, files)
	return filepath.Join(dir, "state")
}

func TestCheckBaseRejectsMissingOrMismatchedSnapshots(t *testing.T) {
	t.Parallel()
	root, commit := committedBase(t, crossingRepo(nil, nil), nil)
	for _, tc := range []struct {
		name string
		edit func(*testing.T, string)
		want string
	}{
		{"missing state", func(t *testing.T, dir string) { removeFiles(t, dir, "state") }, "read crossing change_base state"},
		{"unset", func(t *testing.T, dir string) { putFiles(t, dir, map[string]string{"state": "unset\n"}) }, "not base"},
		{"explicit no base", func(t *testing.T, dir string) { putFiles(t, dir, map[string]string{"state": "none\n"}) }, "no shrink comparison was made"},
		{"unknown state", func(t *testing.T, dir string) { putFiles(t, dir, map[string]string{"state": "other\n"}) }, "not base"},
		{"wrong paths", func(t *testing.T, dir string) {
			putFiles(t, dir, map[string]string{"paths": crossingBasePaths[0] + "\n"})
		}, "paths mismatch"},
		{"wrong names", func(t *testing.T, dir string) { putFiles(t, dir, map[string]string{"names": "*.json\n"}) }, "names mismatch"},
		{"missing membership", func(t *testing.T, dir string) { removeFiles(t, dir, "named") }, "read crossing change_base named"},
		{"truncated membership", func(t *testing.T, dir string) {
			putFiles(t, dir, map[string]string{"named": "tools/moves/registry/x/manifest.json"})
		}, "NUL-terminated"},
		{"unsafe membership", func(t *testing.T, dir string) { putFiles(t, dir, map[string]string{"named": "../manifest.json\x00"}) }, "invalid, duplicate or unsorted"},
		{"malformed base list", func(t *testing.T, dir string) {
			putFiles(t, dir, map[string]string{"files/" + crossingBasePaths[0]: "bad\n"})
		}, "at staged dispatch_crossing_base:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := stagedGitBase(t, root, commit)
			tc.edit(t, filepath.Dir(state))
			args := []string{"check", "--crossing", "--exact", "--base-state", state}
			status, stdout, stderr := runCommandOutput(t, root, args...)
			requireFailure(t, checkResult{args, status, stdout, stderr}, tc.want)
		})
	}
}

func TestCheckRefusesOwnedAndOneProductKits(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, kit, want string }{
		{"Dispatch owned", "internal/dispatch/asks", "is product-owned"},
		{"Cipher owned", "internal/cipher/oauthwire", "is product-owned"},
		{"product alias", "poolguard", "no package path under packages/envoy's internal/"},
		{"one product", "internal/bus", "fewer than two products"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := crossingRepo(map[string]string{dispatchDir + "/asks/asks_test.go": tc.kit}, map[string]string{fixtureKits: tc.kit + "\ninternal/clock\n"})
			root := writeRepo(t, repo)
			status, stdout, stderr := runCommandOutput(t, root, "check", "--crossing")
			requireFailure(t, checkResult{nil, status, stdout, stderr}, tc.kit, tc.want)
		})
	}
}
func TestCheckBaseBootstrapsOnlyTheMissingList(t *testing.T) {
	t.Parallel()
	line := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n"
	for _, missing := range []string{fixtureCrossingList, fixtureKits} {
		t.Run(missing, func(t *testing.T) {
			root, commit := committedBase(t, crossingRepo(map[string]string{tables.EnvoyTree + "/cmd/listener/main_test.go": "internal/dispatch/asks"}, map[string]string{fixtureCrossingList: line}), func(root string) {
				removeFiles(t, root, missing)
			})
			putFiles(t, root, map[string]string{
				fixtureCrossingList: line + "cmd/listener/added_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n",
				fixtureKits:         "internal/bus\ninternal/clock\n",
				tables.EnvoyTree + "/cmd/listener/added_test.go": "package main\n\nimport _ \"" + fixtureMod + "/internal/dispatch/asks\"\n",
				tables.EnvoyTree + "/cmd/listener/bus.go":        "package main\n\nimport _ \"" + fixtureMod + "/internal/bus\"\n",
				dispatchDir + "/asks/bus_test.go":                "package asks\n\nimport _ \"" + fixtureMod + "/internal/bus\"\n",
			})
			mustWrite(t, root)
			for _, result := range checkAgainst(t, root, commit) {
				if missing == fixtureCrossingList {
					requireFailure(t, result, "does not name the kit internal/bus")
					if strings.Contains(result.stderr, "holds no line") {
						t.Errorf("missing crossing list was not bootstrapped: %s", result.stderr)
					}
				} else {
					requireFailure(t, result, "holds no line cmd/listener/added_test.go")
					if strings.Contains(result.stderr, "does not name the kit") {
						t.Errorf("missing kit list was not bootstrapped: %s", result.stderr)
					}
				}
			}
		})
	}
}

func TestCheckBaseRejectsRestoringOneOfTwoFiles(t *testing.T) {
	t.Parallel()
	line := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n"
	root, commit := committedBase(t, crossingRepo(map[string]string{tables.EnvoyTree + "/cmd/listener/main_test.go": "internal/dispatch/asks"}, map[string]string{fixtureCrossingList: line}), nil)
	putFiles(t, root, map[string]string{
		tables.EnvoyTree + "/cmd/listener/restored_test.go": "package main\n\nimport _ \"" + fixtureMod + "/internal/dispatch/asks\"\n",
		fixtureCrossingList: line + strings.Replace(line, "main_test.go", "restored_test.go", 1),
	})
	mustWrite(t, root)
	for _, result := range checkAgainst(t, root, commit) {
		requireFailure(t, result, "holds no line cmd/listener/restored_test.go", "only shrinks")
	}
	if err := os.Remove(filepath.Join(root, filepath.FromSlash(tables.EnvoyTree+"/cmd/listener/restored_test.go"))); err != nil {
		t.Fatal(err)
	}
	status, stdout, stderr := runCommandOutput(t, root, "check", "--crossing")
	requireFailure(t, checkResult{nil, status, stdout, stderr}, "restored_test.go", "no import needs it")
}
