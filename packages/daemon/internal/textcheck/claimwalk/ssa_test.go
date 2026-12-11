package claimwalk

import (
	"fmt"
	"go/constant"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"golang.org/x/tools/go/ssa"
)

// main gives send's dynamic and opaquePrepared's raw the fields of unstored,
// which no input code stores, so neither of them resolves.
func TestSourceProgramFindsTypedSends(t *testing.T) {
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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
	t.Parallel()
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

func TestNonStatementMethodsDoNotExcludeOtherSendSignatures(t *testing.T) {
	t.Parallel()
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
