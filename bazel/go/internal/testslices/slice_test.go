package main

import (
	"bytes"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

const rigFile = `package shop

import (
	"fmt"
	"net/http"

	corev1 "k8s.io/api/core/v1"
)

// startRig starts a rig.
func startRig() *rig { return &rig{pod: corev1.Pod{}} }

type rig struct{ pod corev1.Pod }

func (r *rig) serve() http.Handler { return answer() }

func answer() http.Handler { return nil }

func unused() { fmt.Println("nobody calls it") }
`

func shop(extra ...source) []source {
	return append([]source{
		{"main_test.go", []byte("package shop\n\nimport \"testing\"\n\nfunc TestMain(m *testing.M) { setUp(); m.Run() }\n\nfunc setUp() {}\n")},
		{"rig_test.go", []byte(rigFile)},
		{"order_test.go", []byte("package shop\n\nimport \"testing\"\n\nfunc TestOrder(t *testing.T) { startRig() }\n")},
		{"price_test.go", []byte("package shop\n\nimport \"testing\"\n\nfunc TestPrice(t *testing.T) { total() }\n\nfunc TestTax(t *testing.T) {}\n\nfunc total() {}\n")},
		{"server_test.go", []byte("package shop\n\nimport (\n\t\"testing\"\n\n\t\"example.com/testbuild\"\n)\n\nfunc TestServer(t *testing.T) { testbuild.EnvoyBinary(t) }\n\nfunc TestPlain(t *testing.T) {}\n")},
	}, extra...)
}

var shopFamilies = []family{{slices: 3}, {slices: 2, needs: []string{"testbuild.EnvoyBinary"}}}

func cutAll(t *testing.T, sources []source, want request) []map[string]string {
	t.Helper()
	total := 0
	for _, family := range want.families {
		total += family.slices
	}
	var all []map[string]string
	for at := range total {
		want.slice = at
		cut, err := sliceSources(sources, want)
		if err != nil {
			t.Fatalf("slice %d: %v", at, err)
		}
		files := map[string]string{}
		for _, file := range cut {
			files[file.name] = string(file.text)
			if _, err := parser.ParseFile(token.NewFileSet(), file.name, file.text, parser.ParseComments); err != nil {
				t.Errorf("slice %d does not parse: %v\n%s", at, err, file.text)
			}
		}
		if len(files) != len(sources) {
			t.Errorf("slice %d holds %d files of %d", at, len(files), len(sources))
		}
		all = append(all, files)
	}
	return all
}

var declaredTest = regexp.MustCompile(`(?m)^func ((?:Test|Fuzz|Example)\w*)\(`)

func testsOf(files map[string]string) []string {
	var tests []string
	for _, text := range files {
		for _, match := range declaredTest.FindAllStringSubmatch(text, -1) {
			if match[1] != "TestMain" {
				tests = append(tests, match[1])
			}
		}
	}
	slices.Sort(tests)
	return tests
}

func sliceOf(t *testing.T, all []map[string]string, test string) int {
	t.Helper()
	found := -1
	for at, files := range all {
		if slices.Contains(testsOf(files), test) {
			if found >= 0 {
				t.Fatalf("%s is in slices %d and %d", test, found, at)
			}
			found = at
		}
	}
	if found < 0 {
		t.Fatalf("%s is in no slice", test)
	}
	return found
}

func TestEachTestIsInOneSlice(t *testing.T) {
	t.Parallel()
	sources := shop()
	for i := range 40 {
		sources = append(sources, source{fmt.Sprintf("made_%d_test.go", i), fmt.Appendf(nil, "package shop\n\nimport \"testing\"\n\nfunc TestMade%d(t *testing.T) { startRig() }\n\nfunc FuzzMade%d(f *testing.F) {}\n\nfunc ExampleMade%d() {}\n", i, i, i)})
	}
	whole := map[string]string{}
	for _, src := range sources {
		whole[src.name] = string(src.text)
	}
	var cut []string
	for _, files := range cutAll(t, sources, request{families: shopFamilies}) {
		cut = append(cut, testsOf(files)...)
	}
	slices.Sort(cut)
	if want := testsOf(whole); !slices.Equal(cut, want) {
		t.Errorf("the slices hold\n%v\nand the package\n%v", cut, want)
	}
}

func TestASliceHoldsWhatItsTestsReachAndNoMore(t *testing.T) {
	t.Parallel()
	all := cutAll(t, shop(), request{families: shopFamilies})
	order := all[sliceOf(t, all, "TestOrder")]
	for _, want := range []string{"// startRig starts a rig.\nfunc startRig()", "type rig struct", "func (r *rig) serve()", "func answer()", `"net/http"`, `corev1 "k8s.io/api/core/v1"`} {
		if !strings.Contains(order["rig_test.go"], want) {
			t.Errorf("TestOrder's slice lacks %q:\n%s", want, order["rig_test.go"])
		}
	}
	for _, left := range []string{"func unused()", `"fmt"`} {
		if strings.Contains(order["rig_test.go"], left) {
			t.Errorf("TestOrder's slice holds %q:\n%s", left, order["rig_test.go"])
		}
	}
	for at, files := range all {
		if !strings.Contains(files["main_test.go"], "func TestMain(") || !strings.Contains(files["main_test.go"], "func setUp()") {
			t.Errorf("slice %d lacks TestMain or what it calls:\n%s", at, files["main_test.go"])
		}
		if tests := testsOf(files); !slices.Contains(tests, "TestOrder") && files["rig_test.go"] != "package shop\n" {
			t.Errorf("slice %d, with %v, holds of the rig:\n%s", at, tests, files["rig_test.go"])
		}
	}
}

func TestAFileWithATestOfTheSliceKeepsItsLines(t *testing.T) {
	t.Parallel()
	sources := shop()
	whole := map[string]string{}
	for _, src := range sources {
		whole[src.name] = string(src.text)
	}
	all := cutAll(t, sources, request{families: shopFamilies})
	for test, name := range map[string]string{"TestPlain": "server_test.go", "TestServer": "server_test.go", "TestPrice": "price_test.go"} {
		cut := strings.Split(all[sliceOf(t, all, test)][name], "\n")
		want := slices.IndexFunc(strings.Split(whole[name], "\n"), func(line string) bool { return strings.HasPrefix(line, "func "+test) })
		if got := slices.IndexFunc(cut, func(line string) bool { return strings.HasPrefix(line, "func "+test) }); got != want {
			t.Errorf("%s is on line %d of its slice's %s, and on line %d of the package's:\n%s", test, got+1, name, want+1, strings.Join(cut, "\n"))
		}
	}
}

func TestAHelperOfAnotherFileCountsItsOwnLines(t *testing.T) {
	t.Parallel()
	all := cutAll(t, shop(), request{families: shopFamilies})
	text := all[sliceOf(t, all, "TestOrder")]["rig_test.go"]
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "rig_test.go", text, parser.ParseComments)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, decl := range file.Decls {
		if function, ok := decl.(*ast.FuncDecl); ok {
			got[function.Name.Name] = fset.Position(function.Name.Pos()).String()
		}
	}
	want := map[string]string{"startRig": "startRig@rig_test.go:2", "serve": "rig.serve@rig_test.go:1", "answer": "answer@rig_test.go:1"}
	if !maps.Equal(got, want) {
		t.Errorf("the functions stand at %v, want %v, in\n%s", got, want, text)
	}
}

func TestATestThatStartsAServerProgramIsInItsFamily(t *testing.T) {
	t.Parallel()
	all := cutAll(t, shop(), request{families: shopFamilies})
	if at := sliceOf(t, all, "TestServer"); at < 3 {
		t.Errorf("TestServer, which calls testbuild.EnvoyBinary, is in slice %d of the other family", at)
	}
	if at := sliceOf(t, all, "TestPlain"); at > 2 {
		t.Errorf("TestPlain, which starts no server program, is in slice %d", at)
	}
}

func TestAnEditChangesTheSlicesThatUseIt(t *testing.T) {
	t.Parallel()
	want := request{families: []family{{slices: 7}}}
	sources := shop()
	for i := range 40 {
		sources = append(sources, source{fmt.Sprintf("made_%d_test.go", i), fmt.Appendf(nil, "package shop\n\nimport \"testing\"\n\nfunc TestMade%d(t *testing.T) { total() }\n", i)})
	}
	before := cutAll(t, sources, want)
	changed := func(name, from, to string) []int {
		edited := slices.Clone(sources)
		for i, src := range edited {
			if src.name == name {
				edited[i].text = bytes.Replace(src.text, []byte(from), []byte(to), 1)
			}
		}
		var at []int
		for i, files := range cutAll(t, edited, want) {
			for file, text := range files {
				if before[i][file] != text {
					at = append(at, i)
					break
				}
			}
		}
		return at
	}
	if got, own := changed("made_7_test.go", "total()", "total(); total()"), sliceOf(t, before, "TestMade7"); !slices.Equal(got, []int{own}) {
		t.Errorf("an edit of TestMade7 in slice %d changed the slices %v", own, got)
	}
	if got := changed("rig_test.go", "nobody calls it", "nobody at all"); len(got) != 0 {
		t.Errorf("an edit of a function nothing calls changed the slices %v", got)
	}
	if got := changed("rig_test.go", "// startRig", "\n\n// startRig"); len(got) != 0 {
		t.Errorf("a move of a helper in a file without tests changed the slices %v", got)
	}
	if got, own := changed("price_test.go", "func TestPrice", "\n\nfunc TestPrice"), sliceOf(t, before, "TestPrice"); !slices.Equal(got, []int{own}) {
		t.Errorf("a move of TestPrice in slice %d, and of a helper below it that tests of every slice call, changed the slices %v", own, got)
	}
	if got := changed("price_test.go", "func total() {}", "func total() { _ = 1 }"); len(got) != 7 {
		t.Errorf("an edit of a helper that tests of every slice call changed the slices %v", got)
	}
}

func TestAnotherSeedGivesTheFilesOtherSlices(t *testing.T) {
	t.Parallel()
	var sources []source
	for i := range 40 {
		sources = append(sources, source{fmt.Sprintf("made_%d_test.go", i), fmt.Appendf(nil, "package shop\n\nimport \"testing\"\n\nfunc TestMade%d(t *testing.T) {}\n", i)})
	}
	first := cutAll(t, sources, request{families: shopFamilies})
	second := cutAll(t, sources, request{families: shopFamilies, seed: "7"})
	moved := 0
	for i := range 40 {
		if test := fmt.Sprintf("TestMade%d", i); sliceOf(t, first, test) != sliceOf(t, second, test) {
			moved++
		}
	}
	if moved == 0 {
		t.Error("another seed moved none of 40 tests to another slice")
	}
}

func TestATestStandsWithTheTestItStartsByName(t *testing.T) {
	t.Parallel()
	sources := shop(
		source{"child_test.go", []byte("package shop\n\nimport \"testing\"\n\nfunc TestChildProcess(t *testing.T) {}\n\nfunc TestBesideTheChild(t *testing.T) {}\n")},
		source{"spawn_test.go", []byte("package shop\n\nfunc spawn() string { return \"-test.run=^TestChildProcess$\" }\n")})
	for i := range 12 {
		sources = append(sources, source{fmt.Sprintf("parent_%d_test.go", i), fmt.Appendf(nil, "package shop\n\nimport \"testing\"\n\nfunc TestParent%d(t *testing.T) { spawn() }\n", i)})
	}
	sources = append(sources, source{"parent_server_test.go", []byte("package shop\n\nimport (\n\t\"testing\"\n\n\t\"example.com/testbuild\"\n)\n\nfunc TestParentServer(t *testing.T) { spawn(); testbuild.EnvoyBinary(t) }\n")})
	all := cutAll(t, sources, request{families: shopFamilies})
	child := sliceOf(t, all, "TestChildProcess")
	if child < 3 {
		t.Errorf("TestChildProcess, which TestParentServer starts, is in slice %d of the other family", child)
	}
	for _, test := range []string{"TestBesideTheChild", "TestParent0", "TestParent11", "TestParentServer"} {
		if at := sliceOf(t, all, test); at != child {
			t.Errorf("%s is in slice %d, and TestChildProcess in slice %d", test, at, child)
		}
	}
}

func TestASkippedTestIsInNoSlice(t *testing.T) {
	t.Parallel()
	for at, files := range cutAll(t, shop(), request{families: shopFamilies, skip: []string{"TestPrice", "TestOfNoFile"}}) {
		if tests := testsOf(files); slices.Contains(tests, "TestPrice") {
			t.Errorf("slice %d holds the skipped test: %v", at, tests)
		}
	}
}

func TestASkippedTestThatAnotherCallsIsRefused(t *testing.T) {
	t.Parallel()
	sources := shop(source{"call_test.go", []byte("package shop\n\nimport \"testing\"\n\nfunc TestCall(t *testing.T) { TestPrice(t) }\n")})
	_, err := sliceSources(sources, request{families: []family{{slices: 1}}, skip: []string{"TestPrice"}})
	if err == nil || !strings.Contains(err.Error(), "TestPrice, which another target runs") {
		t.Errorf("the slice of a test that calls a test of another target gave %v", err)
	}
}

func TestABuildConstraintLeavesAFileToTheCompiler(t *testing.T) {
	t.Parallel()
	for constraint, held := range map[string]bool{
		"e2e": false, "linux": true, "!linux": true, "!race": true, "linux && e2e": false, "!e2e": true,
		"given": true, "!given": false, "e2e || go1.27": true,
	} {
		sources := shop(source{"tagged_test.go", []byte("//go:build " + constraint + "\n\npackage shop\n\nimport \"testing\"\n\nfunc TestTagged(t *testing.T) {}\n")})
		count := 0
		for _, files := range cutAll(t, sources, request{families: shopFamilies, tags: []string{"given"}}) {
			if text := files["tagged_test.go"]; strings.Contains(text, "TestTagged") {
				count++
				if !strings.HasPrefix(text, "//go:build "+constraint+"\n\npackage shop\n") {
					t.Errorf("%s: the slice's file lost its constraint:\n%s", constraint, text)
				}
			}
		}
		if count != map[bool]int{true: 1}[held] {
			t.Errorf("%s: %d slices hold the file's test, want it held: %v", constraint, count, held)
		}
	}
}

func TestGroupedDeclarationsAreCutOneByOne(t *testing.T) {
	t.Parallel()
	sources := []source{{"group_test.go", []byte(`package shop

import (
	"testing"
	_ "time/tzdata"
)

const (
	red = iota
	green
)

const (
	near = 1
	far  = 2
)

var (
	one = first()
	two = second()
)

var _ = register()

var _ error = (*fault)(nil)

func TestGroup(t *testing.T) { _, _, _ = green, far, two }

func first() int { return 1 }

func second() int { return 2 }

func register() int { return 0 }

type fault struct{}

func (*fault) Error() string { return "" }
`)}}
	text := cutAll(t, sources, request{families: []family{{slices: 1}}})[0]["group_test.go"]
	for _, want := range []string{"red = iota\n\tgreen\n", "\tfar  = 2\n", "\ttwo = second()\n", "func second()", "var _ = register()", "func register()", `_ "time/tzdata"`} {
		if !strings.Contains(text, want) {
			t.Errorf("the slice lacks %q:\n%s", want, text)
		}
	}
	for _, left := range []string{"near", "one", "func first()", "fault"} {
		if strings.Contains(text, left) {
			t.Errorf("the slice holds %q:\n%s", left, text)
		}
	}
}

func TestAKeyOfAMapIsReached(t *testing.T) {
	t.Parallel()
	sources := shop(
		source{"aisles_test.go", []byte("package shop\n\nconst dairy = 4\n\nconst bakery = 5\n")},
		source{"stock_test.go", []byte("package shop\n\nimport \"testing\"\n\nvar stocked = map[int]bool{dairy: true}\n\nfunc TestStock(t *testing.T) { _ = stocked }\n")})
	all := cutAll(t, sources, request{families: shopFamilies})
	text := all[sliceOf(t, all, "TestStock")]["aisles_test.go"]
	if !strings.Contains(text, "const dairy = 4") || strings.Contains(text, "bakery") {
		t.Errorf("the slice of a test whose map has the key dairy holds\n%s", text)
	}
}

func TestAMethodOfATypeOutsideTheTestFilesFollowsItsName(t *testing.T) {
	t.Parallel()
	sources := shop(
		source{"method_test.go", []byte("package shop\n\nfunc (s *Store) fill() {}\n\nfunc (s *Store) drain() {}\n")},
		source{"fill_test.go", []byte("package shop\n\nimport \"testing\"\n\nfunc TestFill(t *testing.T) { new(Store).fill() }\n")})
	all := cutAll(t, sources, request{families: shopFamilies})
	text := all[sliceOf(t, all, "TestFill")]["method_test.go"]
	if !strings.Contains(text, "fill()") || strings.Contains(text, "drain()") {
		t.Errorf("the slice of a test that calls fill alone holds\n%s", text)
	}
}

func TestAnImportIsKeptUnderThePackageNameTheFileUses(t *testing.T) {
	t.Parallel()
	for path, name := range map[string]string{
		"github.com/nats-io/nats.go": "nats", "gopkg.in/yaml.v3": "yaml", "github.com/jackc/pgx/v5": "pgx",
		"github.com/go-jose/go-jose/v4": "jose", "k8s.io/api/core/v1": "v1", "net/http": "http",
	} {
		sources := []source{{"use_test.go", fmt.Appendf(nil, "package shop\n\nimport (\n\t\"testing\"\n\n\t%q\n)\n\nfunc TestUse(t *testing.T) { %s.Call() }\n", path, name)}}
		if text := cutAll(t, sources, request{families: []family{{slices: 1}}})[0]["use_test.go"]; text != string(sources[0].text) {
			t.Errorf("%s: the slice of the whole file is\n%s", path, text)
		}
	}
}

func TestABinaryOfChosenTestsHoldsThemAndWhatTheyReach(t *testing.T) {
	t.Parallel()
	sources := shop(
		source{"live_test.go", []byte("//go:build e2e\n\npackage shop\n\nimport \"testing\"\n\nfunc TestLive(t *testing.T) { startRig() }\n")},
		source{"other_test.go", []byte("//go:build other\n\npackage shop\n\nimport \"testing\"\n\nfunc TestOther(t *testing.T) {}\n")},
		source{"call_test.go", []byte("package shop\n\nimport \"testing\"\n\nfunc TestCall(t *testing.T) { TestPrice(t) }\n")})
	for _, test := range []struct {
		name string
		want request
		held []string
	}{
		{"named", request{only: []string{"TestOrder", "TestTax"}}, []string{"TestOrder", "TestTax"}},
		{"named under a tag that is not given", request{only: []string{"TestTax", "TestLive"}}, []string{"TestTax"}},
		{"with the test that it calls", request{only: []string{"TestCall"}}, []string{"TestCall", "TestPrice"}},
		{"tagged", request{tagged: "e2e"}, []string{"TestLive"}},
		{"tagged and named", request{tagged: "e2e", only: []string{"TestTax"}}, []string{"TestLive", "TestTax"}},
	} {
		cut, err := sliceSources(sources, test.want)
		if err != nil {
			t.Errorf("%s: %v", test.name, err)
			continue
		}
		files := map[string]string{}
		for _, file := range cut {
			files[file.name] = string(file.text)
		}
		if got := testsOf(files); !slices.Equal(got, test.held) {
			t.Errorf("%s: the binary holds %v, want %v", test.name, got, test.held)
		}
		if got, want := strings.Contains(files["rig_test.go"], "func startRig()"), slices.Contains(test.held, "TestOrder") || slices.Contains(test.held, "TestLive"); got != want {
			t.Errorf("%s: it holds startRig: %v, want %v", test.name, got, want)
		}
	}
	if _, err := sliceSources(sources, request{only: []string{"TestGone"}}); err == nil || !strings.Contains(err.Error(), "no test file declares TestGone") {
		t.Errorf("a name that no test has gave %v", err)
	}
}

func TestWhatTheCutCannotReadIsRefused(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ name, text, want string }{
		{"unnamed", "package shop\n\nimport (\n\t\"testing\"\n\n\t\"example.com/odd\"\n)\n\nfunc TestOdd(t *testing.T) { even.Call() }\n", `the import of "example.com/odd" gives no name`},
		{"dot", "package shop\n\nimport . \"testing\"\n\nfunc TestDot(t *T) {}\n", "a dot import"},
		{"external", "package shop_test\n", "slices take the tests of one package"},
		{"twice", "package shop\n\nimport \"testing\"\n\nfunc TestOrder(t *testing.T) {}\n", "both declare TestOrder"},
		{"broken", "package shop\n\nfunc {\n", "expected"},
	} {
		_, err := sliceSources(shop(source{test.name + "_test.go", []byte(test.text)}), request{families: []family{{slices: 1}}})
		if err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: %v, want %q", test.name, err, test.want)
		}
	}
}

func TestTheCommandWritesEachFileAndTheTestsOfItsSlice(t *testing.T) {
	t.Parallel()
	in, out := t.TempDir(), t.TempDir()
	lines := []string{"-out", out, "-tests", filepath.Join(out, "tests.txt"), "-slice", "0", "-slices", "1", "-slices", "1=testbuild.EnvoyBinary,testbuild.Runfile", "-skip", "TestTax", "-tag", "given"}
	for _, src := range shop() {
		name := filepath.Join(in, src.name)
		if err := os.WriteFile(name, src.text, 0o600); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, name)
	}
	arguments := filepath.Join(in, "arguments")
	if err := os.WriteFile(arguments, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	var stderr bytes.Buffer
	if code := run([]string{arguments}, &stderr); code != 0 {
		t.Fatalf("the command ended with %d: %s", code, stderr.String())
	}
	tests, err := os.ReadFile(filepath.Join(out, "tests.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := string(tests), "TestOrder\nTestPlain\nTestPrice\n"; got != want {
		t.Errorf("the command names the tests %q, want %q", got, want)
	}
	server, err := os.ReadFile(filepath.Join(out, "server_test.go"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(server), "testbuild") {
		t.Errorf("slice 0 holds the import of the other family:\n%s", server)
	}
	stderr.Reset()
	if err := os.WriteFile(arguments, []byte(strings.Join([]string{"-out", out, "-tests", filepath.Join(out, "tests.txt")}, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if code := run([]string{arguments}, &stderr); code != 1 || !strings.Contains(stderr.String(), "either a -slices for each family") {
		t.Errorf("the command without a choice of tests ended with %d: %s", code, stderr.String())
	}
	stderr.Reset()
	if code := run(nil, &stderr); code != 2 {
		t.Errorf("the command without arguments ended with %d: %s", code, stderr.String())
	}
}
