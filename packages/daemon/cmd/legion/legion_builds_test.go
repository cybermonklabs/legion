package main

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// leakguardtestPath is the import path of leakguardtest, whose NoNetworkLinked a test's build of
// legion links.
const leakguardtestPath = "github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"

// The strings legionBuildsIn reads a build of legion by: go's verb, and the package as a path from
// the module root and as the end of its import path. They are consts, which the walk does not
// read, so that legionBuildsIn, which holds them, is no build of its own.
const (
	goBuildVerb        = "build"
	legionPackagePath  = "./cmd/legion"
	legionImportSuffix = "/daemon/cmd/legion"
)

// legionBuildsLinkingNoNetwork are the places a test of this module builds `legion` from
// ./cmd/legion and links leakguardtest.NoNetworkLinked, each as its test file's path from the
// module root, "#", and the function or package variable that makes the build. The guards of such
// a legion read through no curl and ask no github.com with ls-remote (leakguardtest.NoCurl and
// NoGitHub), as this package's test binary run as `legion` does (TestMain). Both builds here make
// a legion whose `legion gh` the tests run, whose guard would otherwise read GitHub wherever the
// read through a test's stand-in gh failed, so the network would decide the test (INFRA-3904).
var legionBuildsLinkingNoNetwork = []string{
	"cmd/legion/cli_test.go#legionBuild",
	"internal/runtime/tmux/tmux_real_test.go#standins",
}

// legionBuildsReachingNoGuardRead are the other places a test of this module builds `legion` from
// ./cmd/legion, each with why the legion it builds needs no such link. Only three commands build a
// leak guard that reads GitHub: `legion gh` (runGh, answerVisibilityRead), `legion leak-check`
// (runLeakCheckPrePush) and `legion git-credential` (readForkUpstream). The daemon builds one only
// to resolve the shared check (internal/runtime/tmux's resolveLeakCheck), and the shim only reads
// the check's install (internal/shim, leakguard.Installed).
var legionBuildsReachingNoGuardRead = map[string]string{
	"cmd/legion/main_test.go#TestVersionPrintsTheReleaseTheLinkerSets": "it runs `legion version` alone",
	"cmd/legion/main_test.go#TestVersionContractsPrintsTheBuildsEntriesAndItsOrder": "it runs `legion version` and `legion version " +
		"--contracts` alone",
	"internal/runtime/sandbox/boundary_test.go#buildLegion": "it runs an issue pod's one init container alone, `legion " +
		"workspace-init provision` (initRig.initialize), and the rig's PATH holds no `legion` for the clone's `!legion " +
		"git-credential` helper to start",
	"internal/stream/integration_test.go#buildLegion": "it runs `legion worker-shim` alone, over the fake OMP (fakeOMP), " +
		"which starts no program",
	"internal/daemon/look_names_its_check_live_test.go#TestLookNamesItsCheckLive": "it runs `legion state --json` alone",
	"internal/daemon/delivery_rank_live_test.go#TestDeliveryRankLive": "it runs `legion state`, `legion state --json` " +
		"and `legion rank-readers` alone",
	"internal/daemon/delivery_rank_base_live_test.go#deliveryRankProof.buildBase": "it builds the legion of an older " +
		"tree, which `startBase` runs as `legion start` alone, and whose panes run the OMP stand-in " +
		"(internal/runtime/tmux/testdata/omp-standin.go), which starts no program; a tree from before " +
		"NoNetworkLinked has no variable for the link to set",
	"internal/daemon/live_agent_proof_test.go#buildProofLegion": "it builds the legion of the e2e build's live " +
		"proofs, each of which runs under fixtureenv.Live and reaches the network on purpose: their panes and " +
		"operator commands run the product's own binary, with no test seam linked into it",
}

// Every place a test of this module builds `legion` from ./cmd/legion either links
// leakguardtest.NoNetworkLinked or says why the legion it builds needs no link: a legion a test
// builds has no other way to learn of an origin a test names (NoGitHub), so a build that runs
// `legion gh` without the link asks github.com from the test whenever its guard reads with
// ls-remote, and the network decides the test (INFRA-3904). The module's test files are walked,
// the e2e build's included (legionBuildSites), and the check fails for a build in neither list,
// for one listed as linking NoNetworkLinked that does not, and for a listed build the walk no
// longer finds.
func TestEveryLegionATestBuildsLinksNoNetworkOrReachesNoGuardRead(t *testing.T) {
	t.Parallel()
	root := filepath.Join("..", "..")
	if _, err := os.Stat(filepath.Join(root, "go.mod")); err != nil {
		t.Fatalf("the module root %s holds no go.mod: %v", root, err)
	}
	sites, err := legionBuildSites(root)
	if err != nil {
		t.Fatalf("walk the module's test files: %v", err)
	}
	found := map[string]bool{}
	for _, site := range sites {
		found[site.at] = true
		_, says := legionBuildsReachingNoGuardRead[site.at]
		switch links := slices.Contains(legionBuildsLinkingNoNetwork, site.at); {
		case links && says:
			t.Errorf("%s is in both legionBuildsLinkingNoNetwork and legionBuildsReachingNoGuardRead; keep it in the one that holds", site.at)
		case links && !site.links:
			t.Errorf("%s builds legion and links no leakguardtest.NoNetworkLinked, which legionBuildsLinkingNoNetwork says it links: a guard of that legion whose read through gh fails reads GitHub through curl or with ls-remote of github.com", site.at)
		case !links && !says:
			t.Errorf("%s builds legion: link leakguardtest.NoNetworkLinked into it and add it to legionBuildsLinkingNoNetwork, or add to legionBuildsReachingNoGuardRead why the legion it builds reaches no read of the leak guard", site.at)
		}
	}
	for _, at := range slices.Concat(legionBuildsLinkingNoNetwork, slices.Sorted(maps.Keys(legionBuildsReachingNoGuardRead))) {
		if !found[at] {
			t.Errorf("%s is listed as a build of legion, and the walk finds no build of legion there: remove it from its list, or name the place the build moved to", at)
		}
	}
}

// The walk finds a build of legion in each shape the module's tests write one: the package's own
// directory built as "." (legionBuild) unless the command runs in a directory of its own
// (goGitProgram), the package named by its import path in arguments the build appends to
// (standins), by ./cmd/legion in a method's call (deliveryRankProof.buildBase), and in a file of
// the e2e build. It tells a build that links leakguardtest.NoNetworkLinked, and reads no
// directory that holds no package of the module. The module is one of its own, so the check
// refuses nothing of the real one.
func TestTheLegionBuildWalkFindsEachShapeOfABuild(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for name, src := range map[string]string{
		"go.mod": "module github.com/sjawhar/legion/daemon\n",
		"cmd/legion/built_test.go": "package main\n\nimport \"" + leakguardtestPath + "\"\n\n" +
			"var built = sync.OnceValues(func() (string, error) {\n" +
			"\treturn \"\", exec.Command(\"go\", \"build\", \"-ldflags\", leakguardtest.NoNetworkLinked, \"-o\", \"legion\", \".\").Run()\n})\n\n" +
			"func versionBuild() { exec.Command(\"go\", \"build\", \"-o\", \"legion\", \".\").Run() }\n\n" +
			"func otherModule(src string) {\n\tbuild := exec.Command(\"go\", \"build\", \"-o\", \"git\", \".\")\n\tbuild.Dir = src\n}\n",
		"internal/rig/rig_test.go": "package rig\n\n" +
			"func standins() {\n\targs := []string{\"build\", \"-o\", \"legion\"}\n" +
			"\tfor _, source := range []string{\"github.com/sjawhar/legion/daemon/cmd/legion\"} {\n\t\texec.Command(\"go\", append(args, source)...).Run()\n\t}\n}\n\n" +
			"func (r *rig) buildBase() { r.run(\"go\", \"build\", \"-o\", \"legion\", \"./cmd/legion\") }\n\n" +
			"func ownPackage() { exec.Command(\"go\", \"build\", \".\").Run() }\n",
		"internal/rig/live_test.go": "//go:build e2e\n\npackage rig\n\n" +
			"func buildProofLegion() { exec.Command(\"go\", \"build\", \"./cmd/legion\").Run() }\n",
		"internal/rig/testdata/fixture_test.go":  "package fixture\n\nfunc build() { exec.Command(\"go\", \"build\", \"./cmd/legion\").Run() }\n",
		"vendor/example.com/other/other_test.go": "package other\n\nfunc build() { exec.Command(\"go\", \"build\", \"./cmd/legion\").Run() }\n",
	} {
		file := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(src), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	sites, err := legionBuildSites(root)
	if err != nil {
		t.Fatalf("walk the module: %v", err)
	}
	want := []legionBuildSite{
		{at: "cmd/legion/built_test.go#built", links: true},
		{at: "cmd/legion/built_test.go#versionBuild"},
		{at: "internal/rig/live_test.go#buildProofLegion"},
		{at: "internal/rig/rig_test.go#standins"},
		{at: "internal/rig/rig_test.go#rig.buildBase"},
	}
	if !slices.Equal(sites, want) {
		t.Fatalf("the walk found %+v, want %+v", sites, want)
	}
}

// legionBuildSite is a declaration of a test file that builds legion from ./cmd/legion: at is the
// file's path from the module root, "#", and the declaration's name (a method's as
// <type>.<method>); links is whether it names leakguardtest.NoNetworkLinked.
type legionBuildSite struct {
	at    string
	links bool
}

// legionBuildSites are the declarations that build legion in every test file under root, the
// module's root, in the order of the walk and of each file. Every directory is read but testdata,
// whose sources are a test's material and no package, a vendored tree, which holds other modules',
// and the ones the go command itself leaves out of a build, those whose name begins with "." or
// "_". A file's build constraint is not read: a build of the e2e build is a build too.
func legionBuildSites(root string) ([]legionBuildSite, error) {
	fset := token.NewFileSet()
	var sites []legionBuildSite
	err := filepath.WalkDir(root, func(file string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := entry.Name()
		if entry.IsDir() {
			if file != root && (name == "testdata" || name == "vendor" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_")) {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(name, "_test.go") {
			return nil
		}
		rel, err := filepath.Rel(root, file)
		if err != nil {
			return err
		}
		parsed, err := parser.ParseFile(fset, file, nil, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("%s does not parse: %w", rel, err)
		}
		sites = append(sites, legionBuildsIn(parsed, filepath.ToSlash(rel))...)
		return nil
	})
	return sites, err
}

// legionBuildsIn are the declarations of file, at rel from the module root, that build legion: a
// function, a method or a package variable that holds the string "build" and names the package,
// as ./cmd/legion or by an import path that ends in /daemon/cmd/legion, or, in a file of
// cmd/legion's own directory, as "." where it sets no command's Dir, so that go builds the
// directory the test runs in. It reads the declaration's strings wherever they stand, since a
// build's arguments can be gathered before the call (standins).
func legionBuildsIn(file *ast.File, rel string) []legionBuildSite {
	ofLegion := path.Dir(rel) == "cmd/legion"
	leakguardtest := importName(file, leakguardtestPath)
	var sites []legionBuildSite
	read := func(name string, decl ast.Node) {
		var build, legion, dot, dir, links bool
		ast.Inspect(decl, func(node ast.Node) bool {
			switch n := node.(type) {
			case *ast.BasicLit:
				if s, err := strconv.Unquote(n.Value); n.Kind == token.STRING && err == nil {
					build = build || s == goBuildVerb
					legion = legion || s == legionPackagePath || strings.HasSuffix(s, legionImportSuffix)
					dot = dot || s == "."
				}
			case *ast.AssignStmt:
				for _, lhs := range n.Lhs {
					if sel, ok := lhs.(*ast.SelectorExpr); ok && sel.Sel.Name == "Dir" {
						dir = true
					}
				}
			case *ast.SelectorExpr:
				if x, ok := n.X.(*ast.Ident); ok && leakguardtest != "" && x.Name == leakguardtest && n.Sel.Name == "NoNetworkLinked" {
					links = true
				}
			}
			return true
		})
		if build && (legion || ofLegion && dot && !dir) {
			sites = append(sites, legionBuildSite{at: rel + "#" + name, links: links})
		}
	}
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			name := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) == 1 {
				recv := d.Recv.List[0].Type
				if star, ok := recv.(*ast.StarExpr); ok {
					recv = star.X
				}
				if ident, ok := recv.(*ast.Ident); ok {
					name = ident.Name + "." + name
				}
			}
			read(name, d)
		case *ast.GenDecl:
			if d.Tok != token.VAR {
				continue
			}
			for _, spec := range d.Specs {
				if value, ok := spec.(*ast.ValueSpec); ok {
					read(value.Names[0].Name, value)
				}
			}
		}
	}
	return sites
}

// importName is the name file imports importPath under: its own name where it renames it, the
// path's last element otherwise, and "" where it does not import it at all.
func importName(file *ast.File, importPath string) string {
	for _, spec := range file.Imports {
		if p, err := strconv.Unquote(spec.Path.Value); err != nil || p != importPath {
			continue
		}
		if spec.Name != nil {
			return spec.Name.Name
		}
		return path.Base(importPath)
	}
	return ""
}
