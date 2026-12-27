package main

import (
	"bytes"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/tables"
)

func stagedGitBase(t *testing.T, root, commit string) string {
	t.Helper()
	return stagedGitBaseMode(t, root, commit, "head")
}

func stagedGitBaseMode(t *testing.T, root, commit, mode string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"state":               "base\n",
		"paths":               strings.Join(crossingBasePaths, "\n") + "\n",
		"names":               "manifest.json\n",
		"named":               "",
		"registry-mode":       mode + "\n",
		"selection-validated": "validated\n",
		"lists-present":       "",
	}
	for _, file := range crossingBasePaths {
		if listed := gitIn(t, root, "ls-tree", "--name-only", commit, "--", file); strings.TrimSpace(listed) == file {
			files["files/"+file] = gitIn(t, root, "show", commit+":"+file)
			files["lists-present"] += file + "\n"
		}
	}
	for _, file := range strings.Split(gitIn(t, root, "ls-tree", "-rz", "--name-only", commit), "\x00") {
		if path.Base(file) == "manifest.json" {
			files["named"] += file + "\x00"
		}
	}
	c := &checker{repo: repository{root: root}, fsys: os.DirFS(root)}
	base, err := c.loadCrossingBase(checkOptions{base: commit})
	if err == nil && base.present {
		added, err := c.addedMaps(base)
		if err == nil && (len(added) > 0 || mode == "merged-range") {
			ensureProvenanceFixture(t)
			data, err := produceCrossingOriginsMode(root, commit, mode, "")
			if err != nil {
				t.Fatal(err)
			}
			files["origins.json"] = string(data)
		}
	}
	putFiles(t, dir, files)
	return filepath.Join(dir, "state")
}

func runStagedCheck(t *testing.T, root, state string, exact bool) (int, string, string) {
	t.Helper()
	repo, err := findRepository(filepath.Join(root, tables.EnvoyTree))
	if err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	_, err = checkWithOptions(repo, checkOptions{mode: checkCrossing, exact: exact, baseState: state}, &stdout)
	if err != nil {
		return 1, stdout.String(), err.Error()
	}
	return 0, stdout.String(), ""
}

func TestCheckBaseRejectsMissingOrMismatchedSnapshots(t *testing.T) {
	t.Parallel()
	root, commit := committedBase(t, crossingRepo(nil, nil), func(root string) {
		removeFiles(t, root, fixtureCrossingList, fixtureKits)
	})
	putFiles(t, root, map[string]string{fixtureCrossingList: "", fixtureKits: "internal/clock\n"})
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
			putFiles(t, dir, map[string]string{"paths": crossingListPath + "\n"})
		}, "paths mismatch"},
		{"wrong names", func(t *testing.T, dir string) { putFiles(t, dir, map[string]string{"names": "*.json\n"}) }, "names mismatch"},
		{"missing membership", func(t *testing.T, dir string) { removeFiles(t, dir, "named") }, "read crossing change_base named"},
		{"truncated membership", func(t *testing.T, dir string) {
			putFiles(t, dir, map[string]string{"named": "tools/moves/registry/x/manifest.json"})
		}, "NUL-terminated"},
		{"unsafe membership", func(t *testing.T, dir string) { putFiles(t, dir, map[string]string{"named": "../manifest.json\x00"}) }, "invalid, duplicate or unsorted"},
		{"unrecorded base lists", func(t *testing.T, dir string) {
			putFiles(t, dir, map[string]string{
				"files/" + crossingListPath: "",
				"files/" + kitsListPath:     "internal/clock\n",
			})
		}, "base list presence"},
		{"missing selection validation", func(t *testing.T, dir string) {
			removeFiles(t, dir, "selection-validated")
		}, "selection-validated"},
		{"missing presence record", func(t *testing.T, dir string) {
			removeFiles(t, dir, "lists-present")
		}, "list presence"},
		{"malformed base list", func(t *testing.T, dir string) {
			putFiles(t, dir, map[string]string{
				"lists-present":             strings.Join(crossingBasePaths, "\n") + "\n",
				"files/" + crossingListPath: "bad\n",
				"files/" + kitsListPath:     "internal/clock\n",
			})
		}, "at staged dispatch_crossing_base:1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state := stagedGitBase(t, root, commit)
			tc.edit(t, filepath.Dir(state))
			args := []string{"staged crossing", state}
			status, stdout, stderr := runStagedCheck(t, root, state, true)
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
		{"Envoy owned", "internal/bus", "is product-owned"},
		{"one product", "internal/oneproduct", "fewer than two products"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := crossingRepo(map[string]string{dispatchDir + "/asks/asks_test.go": tc.kit}, map[string]string{fixtureKits: tc.kit + "\ninternal/clock\n"})
			repo[tables.EnvoyTree+"/internal/oneproduct/oneproduct.go"] = "package oneproduct\n"
			root := writeRepo(t, repo)
			status, stdout, stderr := runCommandOutput(t, root, "check", "--crossing")
			requireFailure(t, checkResult{nil, status, stdout, stderr}, tc.kit, tc.want)
		})
	}
}
func TestCheckBaseRejectsPartialLists(t *testing.T) {
	t.Parallel()
	line := "cmd/listener/main_test.go internal/dispatch/asks " + stayRule + " rm-cut-listener\n"
	for _, tc := range []struct {
		name     string
		missing  string
		crossing string
		kits     string
	}{
		{"missing crossing list", fixtureCrossingList, line, "internal/clock\n"},
		{"missing kit list", fixtureKits, line, "internal/clock\n"},
		{"only empty crossing list", fixtureKits, "", "internal/clock\n"},
		{"only empty kit list", fixtureCrossingList, line, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			imports := map[string]string{}
			if tc.crossing != "" {
				imports[tables.EnvoyTree+"/cmd/listener/main_test.go"] = "internal/dispatch/asks"
			}
			repo := crossingRepo(imports, map[string]string{fixtureCrossingList: tc.crossing, fixtureKits: tc.kits})
			if tc.kits == "" {
				repo[dispatchDir+"/asks/clock.go"] = "package asks\n"
				repo[tables.EnvoyTree+"/cmd/listener/clock.go"] = "package main\n"
			}
			root, commit := committedBase(t, repo, func(root string) {
				removeFiles(t, root, tc.missing)
			})
			putFiles(t, root, map[string]string{fixtureCrossingList: tc.crossing, fixtureKits: tc.kits})
			mustWrite(t, root)
			for _, result := range checkAgainst(t, root, commit) {
				requireFailure(t, result, "base "+commit+" is partial", "both "+crossingListFile+" and "+kitsFile, "or neither list")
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

func TestNativeBaseUsesTheSingleMergeBase(t *testing.T) {
	t.Parallel()
	root, common := committedBase(t, crossingRepo(nil, nil), nil)
	gitIn(t, root, "branch", "comparison")
	putFiles(t, root, map[string]string{"head-only": "head\n"})
	commitMoveHead(t, root)
	head := strings.TrimSpace(gitIn(t, root, "rev-parse", "HEAD"))
	gitIn(t, root, "checkout", "-q", "comparison")
	putFiles(t, root, map[string]string{fixtureCrossingList: "", fixtureKits: "", "comparison-only": "comparison\n"})
	const manifest = movesRegistry + "/20261227000000-comparison/manifest.json"
	putFiles(t, root, map[string]string{manifest: "{}"})
	commitMoveHead(t, root)
	comparison := strings.TrimSpace(gitIn(t, root, "rev-parse", "HEAD"))
	gitIn(t, root, "checkout", "-q", "--detach", head)
	c := &checker{repo: repository{root: root}, fsys: os.DirFS(root)}
	base, err := c.loadCrossingBase(checkOptions{base: comparison})
	if err != nil {
		t.Fatal(err)
	}
	if base.name != common || string(base.kits) != "internal/clock\n" || base.manifests[manifest] {
		t.Fatalf("comparison base = %+v; want common ancestor %s, its kit bytes and no comparison-branch manifest", base, common)
	}
	for _, args := range [][]string{
		{"check", "--crossing", "--base", comparison},
		{"check", "--crossing", "--exact", "--base", comparison},
	} {
		status, stdout, stderr := runCommandOutput(t, root, args...)
		requirePasses(t, checkResult{args, status, stdout, stderr})
		if !strings.Contains(stdout, "crossing comparison: "+common) {
			t.Fatalf("comparison stdout = %q; want normalized base %s", stdout, common)
		}
	}
}

func TestNativeBaseRefusesMultipleMergeBases(t *testing.T) {
	t.Parallel()
	root, common := committedBase(t, crossingRepo(nil, nil), nil)
	tree := strings.TrimSpace(gitIn(t, root, "rev-parse", common+"^{tree}"))
	left := strings.TrimSpace(gitIn(t, root, "commit-tree", tree, "-p", common, "-m", "left"))
	right := strings.TrimSpace(gitIn(t, root, "commit-tree", tree, "-p", common, "-m", "right"))
	head := strings.TrimSpace(gitIn(t, root, "commit-tree", tree, "-p", left, "-p", right, "-m", "head"))
	other := strings.TrimSpace(gitIn(t, root, "commit-tree", tree, "-p", right, "-p", left, "-m", "other"))
	gitIn(t, root, "checkout", "-q", "--detach", head)
	c := &checker{repo: repository{root: root}, fsys: os.DirFS(root)}
	if _, err := c.loadCrossingBase(checkOptions{base: other}); err == nil || !strings.Contains(err.Error(), "exactly one merge base") {
		t.Fatalf("multiple merge bases = %v; want a refusal requiring exactly one merge base", err)
	}
}
