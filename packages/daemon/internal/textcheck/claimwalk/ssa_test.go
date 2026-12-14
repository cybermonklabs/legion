package claimwalk

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"
	"golang.org/x/tools/go/ssa"
)

// main gives send's dynamic and opaquePrepared's raw the fields of unstored,
// which no input code stores, so neither of them resolves.
func TestSourceProgramFindsTypedSends(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod": "module example\n\ngo 1.27.3\n",
		"main.go": `package main
import (
 "context"
 "database/sql"
)
type transaction interface {
 Query(context.Context, string, ...any)
 Queue(string)
}
type oneArgument interface { Query(string) }
type process interface { Exec(string, []string, []string) }
func send(ctx context.Context, tx transaction, db *sql.DB, dynamic func(context.Context, string, ...any), one oneArgument, p process) {
 tx.Query(ctx, "select 1")
 tx.Queue("select 2")
 bound := tx.Query
 bound(ctx, "select 3")
 db.Prepare("select 4")
 dynamic(ctx, "select 5")
 one.Query("select 6")
 p.Exec("path", nil, nil)
}
type prepared interface { Query(context.Context, string, string) }
type sendField struct { call func(context.Context, string, string) }
func bindPrepared(tx prepared) sendField { return sendField{call: tx.Query} }
func opaquePrepared(raw func(context.Context, string, string)) sendField { return sendField{call: raw} }
func throughField(ctx context.Context, f sendField) { f.call(ctx, "name", "select 7") }
type unstored struct {
 dynamic func(context.Context, string, ...any)
 prepared func(context.Context, string, string)
}
func main() {
 var hooks unstored
 send(context.Background(), nil, nil, hooks.dynamic, nil, nil)
 _ = opaquePrepared(hooks.prepared)
}
`,
	}
	for name, source := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	program, err := loadSourceProgram(root, "linux")
	if err != nil {
		t.Fatal(err)
	}
	sends := program.sends()
	if len(sends) != 6 {
		t.Fatalf("found %d sends, want Query, Queue, a bound Query, Prepare and two refused dynamic calls: %v", len(sends), sends)
	}
	var actual []string
	for _, send := range sends {
		if send.reason != "" {
			callee, _, _ := strings.Cut(send.reason, ": ")
			actual = append(actual, "refused "+callee)
			continue
		}
		actual = append(actual, send.argument.String())
	}
	want := []string{`"select 1":string`, `"select 2":string`, `"select 3":string`, `"select 4":string`, "refused dynamic", "refused f.call"}
	if !slices.Equal(actual, want) {
		t.Fatalf("SQL arguments = %v, want %v", actual, want)
	}
}

func TestSourceProgramLoadsOnlyMainImportBodies(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod":               "module example\n\ngo 1.27.3\n\nrequire example.test/dep v0.0.0\n\nreplace example.test/dep => ./dependency\n",
		"main.go":              "package main\nimport _ \"example/input\"\nfunc main() {}\n",
		"input/input.go":       "package input\nimport \"example.test/dep\"\nfunc Text() string { return dep.Text() }\n",
		"input/input_test.go":  "package input\nimport _ \"example/excluded\"\n",
		"excluded/excluded.go": "package excluded\nfunc broken() { undefined() }\n",
		"dependency/go.mod":    "module example.test/dep\n\ngo 1.27.3\n",
		"dependency/dep.go":    "package dep\nfunc Text() string { return \"select token from claims\" }\n",
	}
	for name, source := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	program, err := loadSourceProgram(root, "linux")
	if err != nil {
		t.Fatal(err)
	}
	var loaded []string
	for _, pkg := range program.packages {
		loaded = append(loaded, pkg.PkgPath)
	}
	slices.Sort(loaded)
	if want := []string{"example", "example/input"}; !slices.Equal(loaded, want) {
		t.Fatalf("loaded bodies for %v, want %v", loaded, want)
	}
	dependency := program.program.ImportedPackage("example.test/dep")
	if dependency == nil || dependency.Func("Text") == nil || len(dependency.Func("Text").Blocks) != 0 {
		t.Fatal("the external dependency must have export types and no SSA body")
	}
	input := program.program.ImportedPackage("example/input")
	if input == nil || input.Func("Text") == nil || len(input.Func("Text").Blocks) == 0 {
		t.Fatal("the input function must have an SSA body")
	}
}

func TestSourceProgramDoesNotInventAnAliasCycle(t *testing.T) {
	root := t.TempDir()
	const source = `package main
type querier interface { Query(any, string, ...any) }
func cycle(ctx any, t querier, flip bool) {
	a := "select token from claims where token = $1"
	b := a
	if flip {
		a = b
	}
	t.Query(ctx, a, "x")
}
func main() {}
`
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example\n\ngo 1.27.3\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	program, err := loadSourceProgram(root, "linux")
	if err != nil {
		t.Fatal(err)
	}
	sends := program.sends()
	if len(sends) != 1 {
		t.Fatalf("found %d sends, want the one Query", len(sends))
	}
	alternatives := []ssa.Value{sends[0].argument}
	if phi, ok := sends[0].argument.(*ssa.Phi); ok {
		alternatives = phi.Edges
	}
	for _, alternative := range alternatives {
		argument, ok := alternative.(*ssa.Const)
		if !ok || argument.Value == nil || argument.Value.Kind() != constant.String || constant.StringVal(argument.Value) != "select token from claims where token = $1" {
			t.Fatalf("the alias assignments must give the one constant SQL argument: %v", alternative)
		}
	}
	var body strings.Builder
	if _, err := sends[0].function.WriteTo(&body); err != nil {
		t.Fatal(err)
	}
	t.Log(body.String())
}

func TestSourceProgramTargetsRefuseAnUnreadBuildConstraint(t *testing.T) {
	root := t.TempDir()
	files := map[string]string{
		"go.mod":          "module example\n\ngo 1.27.3\n",
		"main.go":         "package main\nfunc main() {}\n",
		"value_linux.go":  "package main\nconst platform = \"linux\"\n",
		"value_darwin.go": "package main\nconst platform = \"darwin\"\n",
		"hidden.go":       "//go:build e2e\n\npackage main\nfunc hidden(tx interface { Query(any, string) }) { tx.Query(nil, \"select token from claims\") }\n",
	}
	for name, source := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	var platforms []string
	err := eachSourceTarget(root, func(program *sourceProgram) error {
		value := program.packages[0].Types.Scope().Lookup("platform").(*types.Const)
		platforms = append(platforms, constant.StringVal(value.Val()))
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), filepath.Join(root, "hidden.go")) {
		t.Fatalf("the e2e-only file must be named as unread: %v", err)
	}
	if !slices.Equal(platforms, []string{"linux", "darwin"}) {
		t.Fatalf("read target constants %v, want linux and darwin", platforms)
	}
}

// A main package all of whose files a build constraint excludes is no main
// package to either target, so the walk reads none of its sends: it fails,
// naming the file. A package that one target builds, a test file and a
// testdata directory are no such file.
func TestSourceProgramTargetsRefuseAPackageNoTargetBuilds(t *testing.T) {
	t.Parallel()
	root := plantSSA(t, map[string]string{
		"main.go": "package main\nfunc main() {}\n",
		"cmd/e2e/main.go": `//go:build e2e

package main
import "context"
type querier interface{ Query(context.Context, string, ...any) }
func send(ctx context.Context, tx querier) { tx.Query(ctx, "select token from claims where e2e") }
func main() {}
`,
		"linux/linux.go":         "//go:build linux\n\npackage linux\n",
		"tests/e2e_test.go":      "//go:build e2e\n\npackage tests\n",
		"cmd/testdata/helper.go": "//go:build e2e\n\npackage helper\n",
	})
	result, err := Walk(root, "claims")
	if err == nil || !strings.Contains(err.Error(), filepath.Join(root, "cmd", "e2e", "main.go")) {
		t.Fatalf("the walk must fail naming cmd/e2e/main.go: %v, %v", err, result.Statements)
	}
	for _, path := range []string{"linux.go", "e2e_test.go", "helper.go"} {
		if strings.Contains(err.Error(), path) {
			t.Errorf("the walk names %s, which is no such file: %v", path, err)
		}
	}
}

// standInExportList puts first on PATH a go command that runs onExport, a
// shell script, in place of the list with -export=true that go/packages runs
// for a load of types and syntax, and runs the real go, which onExport finds
// in $real, for every other command. The test that calls it is serial, for
// t.Setenv.
func standInExportList(t *testing.T, onExport string) {
	t.Helper()
	realGo, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nreal='" + strings.ReplaceAll(realGo, "'", `'\''`) + "'\n" +
		"for arg in \"$@\"; do\n\tif [ \"$arg\" = -export=true ]; then\n" + onExport + "\n\tfi\ndone\nexec \"$real\" \"$@\"\n"
	if err := testexec.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// A go command that stops before it lists a package (a runtime that cannot
// start a thread on a host out of processes) writes nothing to its standard
// output. The load of types and syntax lists with -export=true, and fails then
// with the go command's own message, not with a list that holds no package.
func TestSourceProgramNamesTheFailureOfAGoCommandThatListedNothing(t *testing.T) {
	// Not parallel: t.Setenv of PATH, in standInExportList.
	const failure = "runtime: failed to create new OS thread (planted by the test)"
	standInExportList(t, "echo '"+failure+"' >&2\nexit 2")
	root := plantSSA(t, map[string]string{"main.go": "package main\nfunc main() {}\n"})
	if _, err := loadSourceProgram(root, "linux"); err == nil || !strings.Contains(err.Error(), failure) {
		t.Fatalf("the load gives %v, want it to fail with the go command's message %q", err, failure)
	}
}

// A go command that dies after it listed some packages exits with an error,
// which go/packages drops in export mode when the list is not empty, so the
// load gives fewer packages than it asked for and no error. The load fails
// then, naming each input path the go command listed no package for. The
// stand-in lists every package but the last, the input package, which -deps
// lists after its dependencies.
func TestSourceProgramNamesTheInputPathsAGoCommandThatDiedListedNoPackageFor(t *testing.T) {
	// Not parallel: t.Setenv of PATH, in standInExportList.
	standInExportList(t, `"$real" "$@" | awk '
/^\{$/ { buf = ""; inside = 1 }
inside { buf = buf $0 "\n" }
/^\}$/ { listed[n++] = buf; inside = 0 }
END { for (i = 0; i < n - 1; i++) printf "%s", listed[i] }'
echo 'go: killed (planted by the test)' >&2
exit 1`)
	root := plantSSA(t, map[string]string{"main.go": "package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Println() }\n"})
	if _, err := loadSourceProgram(root, "linux"); err == nil || !strings.HasSuffix(err.Error(), "none for: example") {
		t.Fatalf("the load gives %v, want it to fail naming the input path example", err)
	}
}

// An input package that holds no error is ill-typed when a package it imports
// failed to build, and the load fails naming that package and its error. The
// dependency's type error stands for any build of it that failed, such as a
// compiler the host could not start, which go list records on that package too.
func TestSourceProgramNamesTheImportThatFailedToLoad(t *testing.T) {
	t.Parallel()
	root := plantSSA(t, map[string]string{
		"go.mod":            "module example\n\ngo 1.27.3\n\nrequire example.test/dep v0.0.0\n\nreplace example.test/dep => ./dependency\n",
		"dependency/go.mod": "module example.test/dep\n\ngo 1.27.3\n",
		"dependency/dep.go": "package dep\n\nvar Broken int = \"text\"\n",
		"main.go":           "package main\n\nimport \"example.test/dep\"\n\nfunc main() { _ = dep.Broken }\n",
	})
	_, err := loadSourceProgram(root, "linux")
	if err == nil || !strings.HasPrefix(err.Error(), "load example.test/dep: ") || !strings.Contains(err.Error(), "dep.go:3") {
		t.Fatalf("the load gives %v, want it to fail naming example.test/dep and its error at dep.go:3", err)
	}
}

func TestNonStatementMethodsDoNotExcludeOtherSendSignatures(t *testing.T) {
	for _, anotherSend := range []bool{false, true} {
		t.Run(fmt.Sprintf("another send=%t", anotherSend), func(t *testing.T) {
			pkg := types.NewPackage("github.com/jackc/pgx/v5/pgconn", "pgconn")
			object := types.NewTypeName(token.NoPos, pkg, "Pipeline", nil)
			pipeline := types.NewNamed(object, types.NewStruct(nil, nil), nil)
			pkg.Scope().Insert(object)
			add := func(name string) {
				receiver := types.NewVar(token.NoPos, pkg, "p", types.NewPointer(pipeline))
				params := types.NewTuple(types.NewVar(token.NoPos, pkg, "name", types.Typ[types.String]))
				method := types.NewFunc(token.NoPos, pkg, name, types.NewSignatureType(receiver, nil, nil, params, nil, false))
				pipeline.AddMethod(method)
			}
			add("SendDeallocate")
			if anotherSend {
				add("AnotherDriverSend")
			}
			pkg.MarkComplete()
			program := ssa.NewProgram(token.NewFileSet(), 0)
			program.CreatePackage(pkg, nil, nil, true)
			source := &sourceProgram{program: program}
			source.collectEntrySignatures()
			signature := types.NewSignatureType(nil, nil, nil, types.NewTuple(types.NewVar(token.NoPos, nil, "", types.Typ[types.String])), nil, false)
			if actual := source.potentialDynamicSend(signature); actual != anotherSend {
				t.Fatalf("func(string) is refused=%t, want %t: only the named non-statement method is excluded", actual, anotherSend)
			}
		})
	}
}
