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

func stagedGitBase(t *testing.T, root, commit string) *crossingBase {
	t.Helper()
	return stagedGitBaseMode(t, root, commit, "head")
}

func stagedGitBaseMode(t *testing.T, root, commit, mode string) *crossingBase {
	t.Helper()
	base := &crossingBase{name: "staged dispatch_crossing_base", manifests: map[string]bool{}, mode: mode}
	for _, file := range crossingBasePaths {
		if listed := gitIn(t, root, "ls-tree", "--name-only", commit, "--", file); strings.TrimSpace(listed) == file {
			data := []byte(gitIn(t, root, "show", commit+":"+file))
			if file == crossingListPath {
				base.crossing = data
			} else {
				base.kits = data
			}
		}
	}
	for _, file := range strings.Split(gitIn(t, root, "ls-tree", "-rz", "--name-only", commit), "\x00") {
		if path.Base(file) == "manifest.json" {
			base.manifests[file] = true
		}
	}
	c := &checker{repo: repository{root: root}, fsys: os.DirFS(root)}
	if base.crossing != nil && base.kits != nil {
		if added, err := c.addedMaps(base); err == nil && (len(added) > 0 || mode == "merged-range") {
			ensureProvenanceFixture(t)
			origins, err := produceCrossingOriginsMode(root, commit, mode, "")
			if err != nil {
				t.Fatal(err)
			}
			base.origins = origins
		}
	}
	return base
}

func runStagedCheck(t *testing.T, root string, base *crossingBase, exact bool) (int, string, string) {
	t.Helper()
	repo, err := findRepository(filepath.Join(root, tables.EnvoyTree))
	if err != nil {
		t.Fatal(err)
	}
	var stdout bytes.Buffer
	_, err = checkWithOptions(repo, checkOptions{mode: checkCrossing, exact: exact, baseObj: base}, &stdout)
	if err != nil {
		return 1, stdout.String(), err.Error()
	}
	return 0, stdout.String(), ""
}

func TestStagedBaseListsMustParse(t *testing.T) {
	t.Parallel()
	root, commit := committedBase(t, crossingRepo(nil, nil), nil)
	base := stagedGitBase(t, root, commit)
	base.crossing = []byte("bad\n")
	status, stdout, stderr := runStagedCheck(t, root, base, true)
	requireFailure(t, checkResult{[]string{"staged crossing"}, status, stdout, stderr}, "at staged dispatch_crossing_base:1")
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

func TestNativeMergedRangeRefusesNonFirstParentBasesBeforeBootstrap(t *testing.T) {
	t.Parallel()
	for _, bootstrap := range []bool{false, true} {
		name := "with lists"
		if bootstrap {
			name = "bootstrap"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var edit func(string)
			if bootstrap {
				edit = func(root string) { removeFiles(t, root, crossingBasePaths...) }
			}
			root, common := committedBase(t, crossingRepo(nil, nil), edit)
			tree := strings.TrimSpace(gitIn(t, root, "rev-parse", common+"^{tree}"))
			left := strings.TrimSpace(gitIn(t, root, "commit-tree", tree, "-p", common, "-m", "left"))
			right := strings.TrimSpace(gitIn(t, root, "commit-tree", tree, "-p", common, "-m", "right"))
			head := strings.TrimSpace(gitIn(t, root, "commit-tree", tree, "-p", left, "-p", right, "-m", "head"))
			for _, tip := range []string{left, head} {
				gitIn(t, root, "checkout", "-q", "--detach", tip)
				status, stdout, stderr := runRegistryModeCommand(t, root, "merged-range", "check", "--crossing", "--base", right)
				requireFailure(t, checkResult{[]string{"check", "--crossing", "--base", right}, status, stdout, stderr}, right, "not on the first-parent history")
			}
		})
	}
}
