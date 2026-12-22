package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
)

// leakguardtestPath is the import path of leakguardtest, whose NoNetworkLinked a test's build of
// legion links. testcheckoutPath is the import path of testcheckout, whose Dir and Find resolve
// the running package's own checkout directory under Bazel. testgoPath is the import path of
// testgo, whose Output runs the command it is given and leaves its Dir as it is.
const (
	leakguardtestPath = "github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	testcheckoutPath  = "github.com/sjawhar/envoy/testcheckout"
	testgoPath        = "github.com/sjawhar/envoy/testgo"
)

// These predicates keep the verb and package comparisons in separate declarations, so the walk
// does not mistake its own matching logic for a build.
func legionBuildVerb(s string) bool { return s == "build" }

func legionBuildPackage(s string) bool {
	return s == "./cmd/legion" || strings.HasSuffix(s, "/daemon/cmd/legion")
}

func legionBuildCandidate(src []byte) bool {
	// An escape can spell the verb without its bytes appearing in the source.
	return bytes.Contains(src, []byte("build")) || bytes.ContainsRune(src, '\\')
}

// legionBuildsReachingNoGuardRead are the places a test of this module builds `legion` from
// ./cmd/legion that link no leakguardtest.NoNetworkLinked in the declaration that makes the build,
// each with why the legion it builds needs no such link there. Three commands build a leak
// guard that the link reaches and that reads GitHub: `legion gh` (runGh, answerVisibilityRead),
// `legion leak-check` (runLeakCheckPrePush) and `legion git-credential` (readForkUpstream). The
// daemon builds two more. One only resolves the shared check (internal/runtime/tmux's
// resolveLeakCheck) and reads nothing over the network. The other is the GhCall guard of each call
// of its answer loop's gh tool (internal/ghtool's Answer.leakGuard), which reads GitHub. This census
// does not cover that guard: it holds the `legion` binaries that tests build, and that guard runs in
// the daemon and in tests that run the daemon's code in their own process, where no -X link reaches
// it. The shim only reads the check's install (internal/shim, leakguard.Installed).
var legionBuildsReachingNoGuardRead = map[string]string{
	"cmd/legion/cli_test.go#legionBuildCommand": "it links the ldflags its caller names: legionBuild and " +
		"startLegionBuild name legionLinkFlags, which composes leakguardtest.LegionLinkFlags and which the " +
		"built-legion cases of TestNoGuardOfTheseTestsReachesTheNetwork hold, and goBuildLegion's callers, " +
		"releaseBuild and TestVersionContractsPrintsTheBuildsEntriesAndItsOrder, name a release's stamps and run " +
		"the legion they build as `legion version` alone",
	"internal/runtime/sandbox/boundary_test.go#buildLegion": "it runs an issue pod's one init container alone, `legion " +
		"workspace-init provision` (initRig.initialize), and the rig's PATH holds no `legion` for the clone's `!legion " +
		"git-credential` helper to start",
	"internal/stream/integration_test.go#buildLegion": "it runs `legion worker-shim` alone, over the fake OMP (fakeOMP), " +
		"which starts no program",
	"internal/daemon/look_names_its_check_live_test.go#TestLookNamesItsCheckLive": "it runs `legion state --json` alone",
	"internal/daemon/delivery_rank_live_test.go#TestDeliveryRankLive": "it runs `legion state`, `legion state --json` " +
		"and `legion rank-readers` alone",
	"internal/daemon/delivery_rank_base_live_test.go#deliveryRankProof.buildBaseAt": "it builds the legion of an older " +
		"tree, which `startBase` runs as `legion start` alone, and whose panes run the OMP stand-in " +
		"(internal/runtime/tmux/testdata/omp-standin.go), which starts no program; a tree from before " +
		"NoNetworkLinked has no variable for the link to set",
	"internal/daemon/delivery_rank_fleet_live_test.go#deliveryRankProof.earlierDaemon": "it builds the legion of the " +
		"reader release's merge (rankEarlierDaemonCommit), which `startLegion` runs as `legion start`, as it runs " +
		"buildBaseAt's, and the no-setting steps run as `legion state --json` (cliLineOf); neither reaches a guard " +
		"read. In that tree only `legion gh`, `legion leak-check` and `legion git-credential` build a guard that " +
		"reads, and none of them runs: its panes run the OMP stand-in, which starts no program, and loopbackGitHub " +
		"serves its Git fetches with no credential challenge. That tree has no variable for the origin to set",
	"internal/daemon/live_agent_proof_test.go#buildProofLegion": "it builds the legion of the e2e build's live " +
		"proofs, whose panes and operator commands run the product's own binary, with no test seam linked into it. " +
		"Each proof whose entry point calls fixtureenv.Live reaches the network on purpose. TestStepModelsLive and " +
		"TestRigDaemonLive call none and reach no guard read: their panes run under localRuntime, which names no " +
		"LEGION_GH_OWNERS_DIR, so `legion gh` and `legion git-credential` stop before their guards, and their " +
		"workspaces, whose one remote is a local bare repository, carry no pre-push hook to run `legion leak-check`",
}

// Every place a test of this module builds `legion` from ./cmd/legion either links
// leakguardtest.NoNetworkLinked, alone or through leakguardtest.LegionLinkFlags, in the declaration
// that makes the build, or says in legionBuildsReachingNoGuardRead why the legion it builds needs
// no link there. A legion a test builds has no other way to learn of an origin a test names
// (NoGitHub), so a build that runs `legion gh` without the link asks github.com from the test
// whenever its guard reads with ls-remote, and the network decides the test. The module's test
// files are walked, the e2e build's included (legionBuildSites), and the check fails for a build
// that does neither, for a listed build that links, and for a listed build the walk no longer
// finds.
func TestEveryLegionATestBuildsLinksNoNetworkOrReachesNoGuardRead(t *testing.T) {
	t.Parallel()
	root := testcheckout.In(t, filepath.Join("..", ".."))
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
		switch {
		case site.links && says:
			t.Errorf("%s links leakguardtest.NoNetworkLinked, and legionBuildsReachingNoGuardRead says why it needs no link: remove it from legionBuildsReachingNoGuardRead", site.at)
		case !site.links && !says:
			t.Errorf("%s builds legion and links no leakguardtest.NoNetworkLinked: link it into the build, or add to legionBuildsReachingNoGuardRead why the legion it builds reaches no read of the leak guard", site.at)
		}
	}
	for _, at := range slices.Sorted(maps.Keys(legionBuildsReachingNoGuardRead)) {
		if !found[at] {
			t.Errorf("%s is in legionBuildsReachingNoGuardRead, and the walk finds no build of legion there: remove it, or name the place the build moved to", at)
		}
	}
}

// The walk finds builds written with interpreted, raw, escaped and constant verbs, including
// aliases and repeated const expressions in their own scopes. It also covers the package's own
// directory built as ".", an import path in gathered arguments, a method's call and an e2e file.
// In cmd/legion, a "." build of another directory is left out only where its command's own
// receiver takes that directory, so neither an unrelated command's Dir nor a shadowed receiver
// hides a build of legion, also one that a function literal the go/types check never reached, as a
// map value after a key it cannot resolve, declares for itself, while a name such a literal does
// not declare is still the enclosing function's. A "." that the walk cannot tie to one receiver
// keeps the build in: a receiver passed to a call or returned is one, as an alias is, but for the
// command testgo.Output takes, since it runs that command and leaves its Dir as it is. A variable
// that a var declaration binds to the package's own checkout, in a function or the file, names
// that checkout as one an assignment binds does. A CommandContext build of another directory is left
// out as a Command build is, its context argument read as no argument of the command.
// Noncandidate files need not parse, but a malformed candidate must refuse the walk.
func TestTheLegionBuildWalkFindsEachShapeOfABuild(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for name, src := range map[string]string{
		"go.mod": "module github.com/sjawhar/legion/daemon\n",
		"cmd/legion/built_test.go": "package main\n\nimport (\n\t\"" + leakguardtestPath + "\"\n\t\"" + testcheckoutPath + "\"\n)\n\n" +
			"var built = sync.OnceValues(func() (string, error) {\n" +
			"\tdir, _ := testcheckout.Find()\n" +
			"\tbuild := exec.Command(\"go\", \"build\", \"-ldflags\", leakguardtest.NoNetworkLinked, \"-o\", \"legion\", \".\")\n" +
			"\tbuild.Dir = dir\n" +
			"\treturn \"\", build.Run()\n})\n\n" +
			"func versionBuild(t *testing.T) {\n\tbuild := exec.Command(\"go\", \"build\", \"-o\", \"legion\", \".\")\n\tbuild.Dir = testcheckout.Dir(t)\n\tbuild.Run()\n}\n\n" +
			"func otherModule(src string) {\n\tbuild := exec.Command(\"go\", \"build\", \"-o\", \"git\", \".\")\n\tbuild.Dir = src\n}\n",
		"cmd/legion/receivers_test.go": "package main\n\nimport (\n\t\"" + leakguardtestPath + "\"\n\t\"" + testcheckoutPath + "\"\n)\n" + `
func foreignBeside(src string) {
	tool := exec.Command("git", "status")
	tool.Dir = src
	build := exec.Command("go", "build", "-o", "legion", ".")
	build.Run()
}
func ownDirBeside(t *testing.T, src string) {
	tool := exec.Command("git", "status")
	tool.Dir = src
	build := exec.Command("go", "build", "-o", "legion", ".")
	build.Dir = testcheckout.Dir(t)
}
func ownFindBeside(src string) {
	dir, _ := testcheckout.Find()
	tool := exec.Command("git", "status")
	tool.Dir = src
	build := exec.Command("go", "build", "-o", "legion", ".")
	build.Dir = dir
}
func localFirst(src string) {
	local := exec.Command("go", "build", "-o", "legion", ".")
	foreign := exec.Command("go", "build", "-o", "git", ".")
	foreign.Dir = src
	local.Run()
}
func foreignFirst(src string) {
	foreign := exec.Command("go", "build", "-o", "git", ".")
	foreign.Dir = src
	local := exec.Command("go", "build", "-o", "legion", ".")
	local.Run()
}
func shadowed(src string) {
	build := exec.Command("go", "build", "-o", "legion", ".")
	{
		build := exec.Command("go", "build", "-o", "git", ".")
		build.Dir = src
	}
	build.Run()
}
var mixedInit = func(src string) error {
	tool := exec.Command("git", "status")
	tool.Dir = src
	build := exec.Command("go", "build", "-o", "legion", ".")
	return build.Run()
}
func linkedBeside(src string) {
	tool := exec.Command("git", "status")
	tool.Dir = src
	build := exec.Command("go", "build", "-ldflags", leakguardtest.NoNetworkLinked, "-o", "legion", ".")
	build.Run()
}
func foreignBesideOwn(t *testing.T, src string) {
	tool := exec.Command("git", "status")
	tool.Dir = testcheckout.Dir(t)
	build := exec.Command("go", "build", "-o", "git", ".")
	build.Dir = src
}
func explicitBeside(src string) {
	tool := exec.Command("git", "status")
	tool.Dir = src
	exec.Command("go", "build", "-o", "legion", "./cmd/legion").Run()
}
func gathered(src string) {
	args := []string{"build", "-o", "git", "."}
	build := exec.Command("go", args...)
	build.Dir = src
}
func aliased(t *testing.T, src string) {
	build := exec.Command("go", "build", "-o", "legion", ".")
	alias := build
	build.Dir = src
	alias.Dir = testcheckout.Dir(t)
}
func reassigned(src string) {
	build := exec.Command("go", "build", "-o", "legion", ".")
	build.Run()
	build = exec.Command("go", "build", "-o", "git", ".")
	build.Dir = src
}
func findTuple(src string) (err error) {
	tool := exec.Command("git", "status")
	tool.Dir = src
	build := exec.Command("go", "build", "-o", "legion", ".")
	build.Dir, err = testcheckout.Find()
	return err
}
func contextBesideCommand(ctx context.Context, src string) {
	tool := exec.Command("git", "status")
	tool.Dir = src
	build := exec.CommandContext(ctx, "go", "build", "-o", "legion", ".")
	build.Run()
}
func commandBesideContext(ctx context.Context, src string) {
	tool := exec.CommandContext(ctx, "git", "status")
	tool.Dir = src
	build := exec.Command("go", "build", "-o", "legion", ".")
	build.Run()
}
func (c *runner) selectorReceiver(src string) {
	c.cmd = exec.Command("go", "build", "-o", "legion", ".")
	c.cmd.Dir = src
}
func helperBuilt(src string) {
	build := goCommand("build", "-o", "git", ".")
	build.Dir = src
}
func conditionalDir(src string, foreign bool) {
	build := exec.Command("go", "build", "-o", "legion", ".")
	if foreign {
		build.Dir = src
	}
	build.Run()
}
func appended(src string, builds []*exec.Cmd) []*exec.Cmd {
	build := exec.Command("go", "build", "-o", "legion", ".")
	build.Dir = src
	return append(builds, build)
}
func handedOn(t *testing.T, src string) {
	build := exec.Command("go", "build", "-o", "legion", ".")
	build.Dir = src
	inCheckout(t, build)
	build.Run()
}
func returned(src string) *exec.Cmd {
	build := exec.Command("go", "build", "-o", "legion", ".")
	build.Dir = src
	return build
}
func ownVarDir(t *testing.T) {
	var dir = testcheckout.Dir(t)
	build := exec.Command("go", "build", "-o", "legion", ".")
	build.Dir = dir
}
var (
	checkoutDir, _ = testcheckout.Find()
)
func ownPackageVar() {
	build := exec.Command("go", "build", "-o", "legion", ".")
	build.Dir = checkoutDir
}
func contextForeign(ctx context.Context, src string) {
	build := exec.CommandContext(ctx, "go", "build", "-o", "git", ".")
	build.Dir = src
	build.Run()
}
`,
		"cmd/legion/skipped_test.go": "package main\n\nimport \"os/exec\"\n" + `
func mapShadow(src string) {
	build := exec.Command("go", "build", "-o", "legion", ".")
	steps := map[string]func(){
		exec.ErrNotFound.Error(): func() {
			build := exec.Command("git", "status")
			build.Dir = src
			build.Run()
		},
	}
	_ = steps
	build.Run()
}
func mapForeign(src string) {
	build := exec.Command("go", "build", "-o", "git", ".")
	steps := map[string]func(){
		exec.ErrNotFound.Error(): func() {
			build.Dir = src
		},
	}
	_ = steps
	build.Run()
}
`,
		"cmd/legion/testgo_test.go": "package main\n\nimport \"" + testgoPath + "\"\n" + `
func testgoForeign(src string) error {
	build := exec.Command("go", "build", "-o", "git", ".")
	build.Dir = src
	_, err := testgo.Output(build)
	return err
}
func testgoNoDir() error {
	build := exec.Command("go", "build", "-o", "legion", ".")
	_, err := testgo.Output(build)
	return err
}
func Output(cmd *exec.Cmd) ([]byte, error) { return nil, cmd.Run() }
func localOutput(src string) error {
	build := exec.Command("go", "build", "-o", "git", ".")
	build.Dir = src
	_, err := Output(build)
	return err
}
`,
		"cmd/legion/testgofake_test.go": "package main\n\nimport \"example.com/other/testgo\"\n" + `
func fakeTestgo(src string) error {
	build := exec.Command("go", "build", "-o", "git", ".")
	build.Dir = src
	_, err := testgo.Output(build)
	return err
}
`,
		"cmd/legion/testgorenamed_test.go": "package main\n\nimport tg \"" + testgoPath + "\"\n" + `
func renamedTestgo(src string) error {
	build := exec.Command("go", "build", "-o", "git", ".")
	build.Dir = src
	_, err := tg.Output(build)
	return err
}
`,
		"internal/rig/rig_test.go": "package rig\n\n" +
			"func standins() {\n\targs := []string{\"build\", \"-o\", \"legion\"}\n" +
			"\tfor _, source := range []string{\"github.com/sjawhar/legion/daemon/cmd/legion\"} {\n\t\texec.Command(\"go\", append(args, source)...).Run()\n\t}\n}\n\n" +
			"func (r *rig) buildBase() { r.run(\"go\", \"build\", \"-o\", \"legion\", \"./cmd/legion\") }\n\n" +
			"func ownPackage() { exec.Command(\"go\", \"build\", \".\").Run() }\n",
		"internal/rig/encoded_test.go": `package rig
const verb = "\x62\x75\x69\x6c\x64"
func encoded() { exec.Command("go", "\x62\x75\x69\x6c\x64", "./cmd/legion") }
func constant() { exec.Command("go", verb, "./cmd/legion") }
`,
		"internal/rig/verbs_test.go": `package rig
const (
	fileVerb = "build"
	repeatedFileVerb
	fileAlias = repeatedFileVerb
	otherVerb = "version"
)
const forwardAlias = laterVerb
const laterVerb = "build"
const (
	first, second = "version", "build"
	third, fourth
)
func interpreted() { exec.Command("go", "build", "./cmd/legion") }
func backquoted() { exec.Command("go", ` + "`build`" + `, "./cmd/legion") }
func escaped() { exec.Command("go", "\x62\x75\x69\x6c\x64", "./cmd/legion") }
func fileConst() { exec.Command("go", fileVerb, "./cmd/legion") }
func fileRepeatedConst() { exec.Command("go", repeatedFileVerb, "./cmd/legion") }
func fileAliasedConst() { exec.Command("go", fileAlias, "./cmd/legion") }
func fileForwardConst() { exec.Command("go", forwardAlias, "./cmd/legion") }
func fileRepeatedPair() { exec.Command("go", fourth, "./cmd/legion") }
func localConst() { const verb = "build"; exec.Command("go", verb, "./cmd/legion") }
func localRepeatedConst() { const (verb = "build"; repeated); exec.Command("go", repeated, "./cmd/legion") }
func localAliasedConst() { const verb = fileAlias; const alias = verb; exec.Command("go", alias, "./cmd/legion") }
func localShadow() { const otherVerb = fileVerb; exec.Command("go", otherVerb, "./cmd/legion") }
func nestedShadow() { { const otherVerb = fileAlias; exec.Command("go", otherVerb, "./cmd/legion") } }
func notBuild() { const fileVerb = "version"; exec.Command("go", fileVerb, "./cmd/legion") }
func siblingScope() { exec.Command("go", otherVerb, "./cmd/legion") }
func cyclicConst() { const (a = b; b = a); exec.Command("go", a, "./cmd/legion") }
`,
		"internal/rig/live_test.go": "//go:build e2e\n\npackage rig\n\n" +
			"func buildProofLegion() { exec.Command(\"go\", \"build\", \"./cmd/legion\").Run() }\n",
		"internal/rig/malformed_test.go":         "package rig\nfunc malformed(\n",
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
	}
	for _, name := range []string{
		"foreignBeside", "ownDirBeside", "ownFindBeside", "localFirst", "foreignFirst", "shadowed", "mixedInit",
	} {
		want = append(want, legionBuildSite{at: "cmd/legion/receivers_test.go#" + name})
	}
	want = append(want, legionBuildSite{at: "cmd/legion/receivers_test.go#linkedBeside", links: true})
	for _, name := range []string{
		"explicitBeside", "gathered", "aliased", "reassigned", "findTuple", "contextBesideCommand", "commandBesideContext",
		"runner.selectorReceiver", "helperBuilt", "conditionalDir",
		"appended", "handedOn", "returned", "ownVarDir", "ownPackageVar",
	} {
		want = append(want, legionBuildSite{at: "cmd/legion/receivers_test.go#" + name})
	}
	want = append(want, []legionBuildSite{
		{at: "cmd/legion/skipped_test.go#mapShadow"},
		{at: "cmd/legion/testgo_test.go#testgoNoDir"},
		{at: "cmd/legion/testgo_test.go#localOutput"},
		{at: "cmd/legion/testgofake_test.go#fakeTestgo"},
		{at: "internal/rig/encoded_test.go#encoded"},
		{at: "internal/rig/encoded_test.go#constant"},
		{at: "internal/rig/live_test.go#buildProofLegion"},
		{at: "internal/rig/rig_test.go#standins"},
		{at: "internal/rig/rig_test.go#rig.buildBase"},
	}...)
	for _, name := range []string{
		"interpreted", "backquoted", "escaped", "fileConst", "fileRepeatedConst", "fileAliasedConst", "fileForwardConst", "fileRepeatedPair",
		"localConst", "localRepeatedConst", "localAliasedConst", "localShadow", "nestedShadow",
	} {
		want = append(want, legionBuildSite{at: "internal/rig/verbs_test.go#" + name})
	}
	if !slices.Equal(sites, want) {
		t.Fatalf("the walk found %+v, want %+v", sites, want)
	}
	for _, tc := range []struct{ name, src string }{
		{"a literal verb", "package rig\nfunc malformed() { exec.Command(\"go\", \"build\", "},
		{"an escaped verb", `package rig
func malformed() { exec.Command("go", "\x62uild", `},
		{"an invalid escape", `package rig
func malformed() { exec.Command("go", "bu\ild", "./cmd/legion") }`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidateRoot := t.TempDir()
			if err := os.WriteFile(filepath.Join(candidateRoot, "candidate_test.go"), []byte(tc.src), 0o644); err != nil {
				t.Fatal(err)
			}
			if _, err := legionBuildSites(candidateRoot); err == nil || !strings.Contains(err.Error(), "candidate_test.go does not parse") {
				t.Fatalf("walk a malformed candidate: %v, want its parse error", err)
			}
		})
	}
}

// legionBuildSite is a declaration of a test file that builds legion from ./cmd/legion: at is the
// file's path from the module root, "#", and the declaration's name (a method's as
// <type>.<method>); links is whether it names leakguardtest.NoNetworkLinked or
// leakguardtest.LegionLinkFlags, which composes it.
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
		src, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		if !legionBuildCandidate(src) {
			return nil
		}
		parsed, err := parser.ParseFile(fset, file, src, parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("%s does not parse: %w", rel, err)
		}
		sites = append(sites, legionBuildsIn(parsed, legionObjects(fset, parsed), filepath.ToSlash(rel))...)
		return nil
	})
	return sites, err
}

// legionObjects resolves each identifier of file to the object it denotes, by a go/types check of
// file alone in which each import is a package that declares nothing (legionNoImports), since the
// walk runs no go command and builds nothing a file imports. So a name that another file of the
// package or an import declares resolves to no object. The check takes an error handler that drops
// each error, because without one it stops at its first, and each such name is one. It evaluates
// no expression past one it gives up on, such as a map literal's value after a key it cannot
// resolve, so a function literal there gets no scope: legionSkippedNames resolves the names such a
// literal declares within the literal. Any other name the check did not reach is looked up in the
// scope it stands in where it is a use. Where it declares something, as a definition, a spec, a
// parameter, a field or a label does, or is a selector's name, it resolves to nothing: the object
// it would denote is unknown.
func legionObjects(fset *token.FileSet, file *ast.File) func(*ast.Ident) types.Object {
	info := &types.Info{
		Defs:   map[*ast.Ident]types.Object{},
		Uses:   map[*ast.Ident]types.Object{},
		Scopes: map[ast.Node]*types.Scope{},
	}
	config := types.Config{Importer: legionNoImports{}, Error: func(error) {}}
	pkg, _ := config.Check(file.Name.Name, fset, []*ast.File{file}, info)
	notUses := map[*ast.Ident]bool{}
	mark := func(exprs ...ast.Expr) {
		for _, expr := range exprs {
			if id, ok := expr.(*ast.Ident); ok && id != nil {
				notUses[id] = true
			}
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch n := node.(type) {
		case *ast.SelectorExpr:
			mark(n.Sel)
		case *ast.AssignStmt:
			if n.Tok == token.DEFINE {
				mark(n.Lhs...)
			}
		case *ast.RangeStmt:
			if n.Tok == token.DEFINE {
				mark(n.Key, n.Value)
			}
		case *ast.ValueSpec:
			for _, name := range n.Names {
				mark(name)
			}
		case *ast.Field:
			for _, name := range n.Names {
				mark(name)
			}
		case *ast.TypeSpec:
			mark(n.Name)
		case *ast.LabeledStmt:
			mark(n.Label)
		case *ast.BranchStmt:
			mark(n.Label)
		}
		return true
	})
	skipped := legionSkippedNames(file, info.Scopes, pkg, notUses)
	return func(id *ast.Ident) types.Object {
		if obj, declared := info.Defs[id]; declared {
			return obj
		}
		if obj, ok := skipped[id]; ok {
			return obj
		}
		if obj := info.Uses[id]; obj != nil || notUses[id] {
			return obj
		}
		_, obj := pkg.Scope().Innermost(id.Pos()).LookupParent(id.Name, id.Pos())
		return obj
	}
}

// legionSkippedNames resolves the names that each function literal the check never reached, one
// with no scope in scopes, declares for itself: its parameters and results, and each name a
// statement of its body declares. Each such declaration is an object of its own in the block that
// holds it, from the end of its declaration on, as Go scopes it, so within the literal it shadows
// the enclosing function's name, and a := of a name its block already declares assigns that one.
// The result maps each identifier that names one of these declarations, the declaring one
// included; a name the literal does not declare is the enclosing scope's to resolve. notUses are
// the identifiers that name no declaration in scope, such as a selector's name or a label.
func legionSkippedNames(file *ast.File, scopes map[ast.Node]*types.Scope, pkg *types.Package, notUses map[*ast.Ident]bool) map[*ast.Ident]types.Object {
	type declared struct {
		block ast.Node
		from  token.Pos
		obj   types.Object
	}
	decls := map[string][]declared{}
	names := map[*ast.Ident]types.Object{}
	var stack []ast.Node
	block := func() ast.Node {
		for i := len(stack) - 1; i >= 0; i-- {
			switch stack[i].(type) {
			case *ast.BlockStmt, *ast.IfStmt, *ast.ForStmt, *ast.RangeStmt, *ast.SwitchStmt,
				*ast.TypeSwitchStmt, *ast.SelectStmt, *ast.CaseClause, *ast.CommClause:
				return stack[i]
			}
		}
		return nil
	}
	declare := func(expr ast.Expr, in ast.Node, from token.Pos) {
		id, ok := expr.(*ast.Ident)
		if !ok || id == nil || id.Name == "_" {
			return
		}
		for _, d := range decls[id.Name] {
			if d.block == in {
				names[id] = d.obj
				return
			}
		}
		obj := types.NewVar(id.Pos(), pkg, id.Name, nil)
		decls[id.Name] = append(decls[id.Name], declared{block: in, from: from, obj: obj})
		names[id] = obj
	}
	unchecked := func(node ast.Node) bool {
		lit, ok := node.(*ast.FuncLit)
		return ok && scopes[lit.Type] == nil
	}
	depth := 0
	ast.Inspect(file, func(node ast.Node) bool {
		if node == nil {
			if unchecked(stack[len(stack)-1]) {
				depth--
			}
			stack = stack[:len(stack)-1]
			return true
		}
		if unchecked(node) {
			depth++
			lit := node.(*ast.FuncLit)
			for _, list := range []*ast.FieldList{lit.Type.Params, lit.Type.Results} {
				if list == nil {
					continue
				}
				for _, field := range list.List {
					for _, name := range field.Names {
						declare(name, lit.Body, lit.Body.Lbrace)
					}
				}
			}
		}
		if depth > 0 {
			switch n := node.(type) {
			case *ast.AssignStmt:
				if n.Tok == token.DEFINE {
					for _, lhs := range n.Lhs {
						declare(lhs, block(), n.End())
					}
				}
			case *ast.RangeStmt:
				if n.Tok == token.DEFINE {
					declare(n.Key, n, n.X.End())
					declare(n.Value, n, n.X.End())
				}
			case *ast.ValueSpec:
				for _, name := range n.Names {
					declare(name, block(), n.End())
				}
			case *ast.TypeSpec:
				declare(n.Name, block(), n.Name.Pos())
			case *ast.Ident:
				if _, done := names[n]; done || notUses[n] {
					break
				}
				innermost := -1
				for _, d := range decls[n.Name] {
					if at := slices.Index(stack, d.block); at >= 0 && at >= innermost && d.from <= n.Pos() {
						innermost, names[n] = at, d.obj
					}
				}
			}
		}
		stack = append(stack, node)
		return true
	})
	return names
}

// legionNoImports imports each path as a complete package that declares nothing, named for the
// path's last element.
type legionNoImports struct{}

func (legionNoImports) Import(importPath string) (*types.Package, error) {
	imported := types.NewPackage(importPath, path.Base(importPath))
	imported.MarkComplete()
	return imported, nil
}

// legionBuildsIn are the declarations of file, at rel from the module root, that hold the string
// "build" and the package, as ./cmd/legion or an import path ending in /daemon/cmd/legion, or, in
// cmd/legion itself, as "." unless every "." builds another directory (legionDotBuildsAreForeign).
// It reads literals and scoped const references wherever they stand, since arguments can be
// gathered before the call (standins). The package's own checkout is a call of testcheckout's Dir
// or Find, or a variable of the file that such a call binds, by an assignment or a var
// declaration, in a function or at the file's top. A name is the object objectOf resolves it to
// (legionObjects).
func legionBuildsIn(file *ast.File, objectOf func(*ast.Ident) types.Object, rel string) []legionBuildSite {
	ofLegion := path.Dir(rel) == "cmd/legion"
	leakguardtest := importName(file, leakguardtestPath)
	testcheckout := importName(file, testcheckoutPath)
	isOwnCheckoutCall := func(expr ast.Expr) bool {
		if testcheckout == "" {
			return false
		}
		call, ok := expr.(*ast.CallExpr)
		if !ok {
			return false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return false
		}
		x, ok := sel.X.(*ast.Ident)
		return ok && x.Name == testcheckout && (sel.Sel.Name == "Dir" || sel.Sel.Name == "Find")
	}
	ownDirs := map[types.Object]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		var bound ast.Expr
		switch n := node.(type) {
		case *ast.AssignStmt:
			if len(n.Rhs) == 1 && isOwnCheckoutCall(n.Rhs[0]) {
				bound = n.Lhs[0]
			}
		case *ast.ValueSpec:
			if len(n.Values) == 1 && isOwnCheckoutCall(n.Values[0]) {
				bound = n.Names[0]
			}
		}
		if id, ok := bound.(*ast.Ident); ok {
			if obj := objectOf(id); obj != nil {
				ownDirs[obj] = true
			}
		}
		return true
	})
	isOwnCheckout := func(expr ast.Expr) bool {
		id, named := expr.(*ast.Ident)
		return isOwnCheckoutCall(expr) || named && ownDirs[objectOf(id)]
	}
	stringValue := legionConstStrings(file, objectOf)
	var sites []legionBuildSite
	read := func(name string, decl ast.Node) {
		var build, legion, dot, links bool
		ast.Inspect(decl, func(node ast.Node) bool {
			if expr, ok := node.(ast.Expr); ok {
				if s, ok := stringValue(expr); ok {
					build = build || legionBuildVerb(s)
					legion = legion || legionBuildPackage(s)
					dot = dot || s == "."
				}
			}
			if n, ok := node.(*ast.SelectorExpr); ok {
				if x, ok := n.X.(*ast.Ident); ok && leakguardtest != "" && x.Name == leakguardtest && (n.Sel.Name == "NoNetworkLinked" || n.Sel.Name == "LegionLinkFlags") {
					links = true
				}
			}
			return true
		})
		if build && (legion || ofLegion && dot && !legionDotBuildsAreForeign(decl, objectOf, stringValue, isOwnCheckout)) {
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

// legionReceiver is what a declaration does with one identifier: how often it is assigned and how
// often its Dir is, whether that Dir names the package's own checkout, whether its value is bound
// to another name, and whether an assignment of it or of its Dir sits in a branch.
type legionReceiver struct {
	assigned, dirs          int
	ownDir, aliased, branch bool
}

// legionDotBuildsAreForeign reports whether every "." of decl builds another directory. Such a "."
// is a direct argument of an exec.Command, or of an exec.CommandContext after its context, whose
// other arguments name the build verb; one identifier receives the call's command by a plain
// assignment or declaration, and is assigned nothing else; and that identifier's Dir, assigned
// once, names a directory other than the package's own checkout (ownCheckout). The identifier is
// the object objectOf resolves it to, so a shadowed receiver is another one. Any other "." keeps
// the declaration, and so does one with no such call: a gathered argument list, a helper's
// command, a selector receiver, an alias, a reassigned receiver or a command or Dir that a branch
// assigns leaves the build's directory unknown. An alias is a receiver bound to another name, put
// in a composite literal, taken by &, passed to a call or returned, since the code it reaches can
// set its Dir; the command argument of testgo.Output (testgoOutput) is none, since testgo.Output
// leaves its Dir as it is. A branch is the body of an if, else, for, range, switch or select; a
// call of the command in an if's condition is none.
func legionDotBuildsAreForeign(decl ast.Node, objectOf func(*ast.Ident) types.Object, stringValue func(ast.Expr) (string, bool), ownCheckout func(ast.Expr) bool) bool {
	candidate := func(expr ast.Expr) (*ast.CallExpr, bool) {
		for paren, ok := expr.(*ast.ParenExpr); ok; paren, ok = expr.(*ast.ParenExpr) {
			expr = paren.X
		}
		call, ok := expr.(*ast.CallExpr)
		if !ok {
			return nil, false
		}
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok {
			return nil, false
		}
		pkg, ok := sel.X.(*ast.Ident)
		if !ok || pkg.Name != "exec" {
			return nil, false
		}
		args := call.Args
		switch sel.Sel.Name {
		case "CommandContext":
			args = args[min(1, len(args)):]
		case "Command":
		default:
			return nil, false
		}
		var verb, here bool
		for _, arg := range args[min(1, len(args)):] {
			if s, ok := stringValue(arg); ok {
				verb = verb || legionBuildVerb(s)
				here = here || s == "."
			}
		}
		return call, verb && here
	}
	receivers := map[types.Object]*legionReceiver{}
	receiver := func(obj types.Object) *legionReceiver {
		if receivers[obj] == nil {
			receivers[obj] = &legionReceiver{}
		}
		return receivers[obj]
	}
	alias := func(expr ast.Expr) {
		if id, ok := expr.(*ast.Ident); ok {
			if obj := objectOf(id); obj != nil {
				receiver(obj).aliased = true
			}
		}
	}
	// testgoOutput reports whether call is testgo.Output, its package resolved by import path
	// (testgoPath), so a local Output or another package named testgo is not it.
	testgoOutput := func(call *ast.CallExpr) bool {
		sel, ok := call.Fun.(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Output" {
			return false
		}
		x, ok := sel.X.(*ast.Ident)
		if !ok {
			return false
		}
		pkg, ok := objectOf(x).(*types.PkgName)
		return ok && pkg.Imported().Path() == testgoPath
	}
	builds := map[*ast.CallExpr]types.Object{}
	bind := func(lhs, rhs []ast.Expr, branch bool) {
		for i, l := range lhs {
			var r ast.Expr
			if len(rhs) == len(lhs) {
				r = rhs[i]
			} else if len(rhs) == 1 {
				r = rhs[0]
			}
			switch l := l.(type) {
			case *ast.Ident:
				obj := objectOf(l)
				if obj == nil {
					continue
				}
				got := receiver(obj)
				got.assigned++
				got.branch = got.branch || branch
				if call, ok := candidate(r); ok && len(rhs) == len(lhs) {
					builds[call] = obj
				}
			case *ast.SelectorExpr:
				x, ok := l.X.(*ast.Ident)
				if !ok || l.Sel.Name != "Dir" {
					continue
				}
				obj := objectOf(x)
				if obj == nil {
					continue
				}
				got := receiver(obj)
				got.dirs++
				got.branch = got.branch || branch
				got.ownDir = ownCheckout(r)
			}
		}
		if len(rhs) == len(lhs) {
			for _, r := range rhs {
				alias(r)
			}
		}
	}
	var walk func(branch bool, nodes ...ast.Node)
	walk = func(branch bool, nodes ...ast.Node) {
		for _, node := range nodes {
			if node == nil {
				continue
			}
			ast.Inspect(node, func(node ast.Node) bool {
				switch n := node.(type) {
				case *ast.IfStmt:
					walk(branch, n.Init, n.Cond)
					walk(true, n.Body, n.Else)
					return false
				case *ast.ForStmt:
					walk(branch, n.Init, n.Cond)
					walk(true, n.Post, n.Body)
					return false
				case *ast.RangeStmt:
					walk(branch, n.X)
					walk(true, n.Key, n.Value, n.Body)
					return false
				case *ast.SwitchStmt:
					walk(branch, n.Init, n.Tag)
					walk(true, n.Body)
					return false
				case *ast.TypeSwitchStmt:
					walk(branch, n.Init, n.Assign)
					walk(true, n.Body)
					return false
				case *ast.SelectStmt:
					walk(true, n.Body)
					return false
				case *ast.CallExpr:
					if call, ok := candidate(n); ok {
						if _, bound := builds[call]; !bound {
							builds[call] = nil
						}
					}
					if !testgoOutput(n) {
						for _, arg := range n.Args {
							alias(arg)
						}
					}
				case *ast.ReturnStmt:
					for _, result := range n.Results {
						alias(result)
					}
				case *ast.AssignStmt:
					bind(n.Lhs, n.Rhs, branch)
				case *ast.ValueSpec:
					names := make([]ast.Expr, len(n.Names))
					for i, name := range n.Names {
						names[i] = name
					}
					bind(names, n.Values, branch)
				case *ast.CompositeLit:
					for _, elt := range n.Elts {
						if pair, ok := elt.(*ast.KeyValueExpr); ok {
							elt = pair.Value
						}
						alias(elt)
					}
				case *ast.UnaryExpr:
					if n.Op == token.AND {
						alias(n.X)
					}
				}
				return true
			})
		}
	}
	walk(false, decl)
	if len(builds) == 0 {
		return false
	}
	covered := map[ast.Node]bool{}
	for call, obj := range builds {
		if obj == nil {
			return false
		}
		if got := receivers[obj]; got.assigned != 1 || got.dirs != 1 || got.ownDir || got.aliased || got.branch {
			return false
		}
		for _, arg := range call.Args {
			ast.Inspect(arg, func(node ast.Node) bool {
				covered[node] = true
				return true
			})
		}
	}
	foreign := true
	ast.Inspect(decl, func(node ast.Node) bool {
		if expr, ok := node.(ast.Expr); ok && !covered[expr] {
			if s, ok := stringValue(expr); ok && s == "." {
				foreign = false
			}
		}
		return foreign
	})
	return foreign
}

// legionConstStrings resolves a string literal, or a file or local const reference, to its string,
// following each name to the object objectOf resolves it to. An omitted const initializer repeats
// the preceding expression list, not just its first value. Cycles in syntactically valid but
// ill-typed fixture code resolve to no string.
func legionConstStrings(file *ast.File, objectOf func(*ast.Ident) types.Object) func(ast.Expr) (string, bool) {
	initializers := map[types.Object]ast.Expr{}
	ast.Inspect(file, func(node ast.Node) bool {
		decl, ok := node.(*ast.GenDecl)
		if !ok || decl.Tok != token.CONST {
			return true
		}
		var values []ast.Expr
		for _, spec := range decl.Specs {
			value := spec.(*ast.ValueSpec)
			if len(value.Values) != 0 {
				values = value.Values
			}
			for i, name := range value.Names {
				if obj := objectOf(name); obj != nil && i < len(values) {
					initializers[obj] = values[i]
				}
			}
		}
		return false
	})
	resolving := map[types.Object]bool{}
	var resolve func(ast.Expr) (string, bool)
	resolve = func(expr ast.Expr) (string, bool) {
		switch e := expr.(type) {
		case *ast.BasicLit:
			if e.Kind == token.STRING {
				s, err := strconv.Unquote(e.Value)
				return s, err == nil
			}
		case *ast.ParenExpr:
			return resolve(e.X)
		case *ast.Ident:
			obj := objectOf(e)
			if init, ok := initializers[obj]; ok && !resolving[obj] {
				resolving[obj] = true
				s, ok := resolve(init)
				delete(resolving, obj)
				return s, ok
			}
		}
		return "", false
	}
	return resolve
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
