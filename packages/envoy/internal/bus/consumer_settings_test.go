package bus

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/topology"
)

// The durable settings the bus compares cross its boundary as Go values: no exported function or
// method of the package whose parameters or results name ConsumerSettings or ConsumerState names a
// type of a package under github.com/nats-io, so a caller hands the bus a durable's declaration
// (topology.Consumer), never an SDK configuration.
func TestTheDurableSettingsOperationsNameNoNatsType(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatalf("list the package's files: %v", err)
	}
	fset := token.NewFileSet()
	checked := 0
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		sdk := map[string]bool{}
		for _, spec := range file.Imports {
			imported, err := strconv.Unquote(spec.Path.Value)
			if err != nil || !strings.HasPrefix(imported, "github.com/nats-io/") {
				continue
			}
			local := strings.TrimSuffix(path.Base(imported), ".go")
			if spec.Name != nil {
				local = spec.Name.Name
			}
			sdk[local] = true
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || !fn.Name.IsExported() {
				continue
			}
			var names, sdkTypes []string
			for _, fields := range []*ast.FieldList{fn.Type.Params, fn.Type.Results} {
				if fields == nil {
					continue
				}
				for _, field := range fields.List {
					ast.Inspect(field.Type, func(n ast.Node) bool {
						switch n := n.(type) {
						case *ast.SelectorExpr:
							if pkg, ok := n.X.(*ast.Ident); ok && sdk[pkg.Name] {
								sdkTypes = append(sdkTypes, pkg.Name+"."+n.Sel.Name)
							}
							return false
						case *ast.Ident:
							names = append(names, n.Name)
						}
						return true
					})
				}
			}
			if !slices.Contains(names, "ConsumerSettings") && !slices.Contains(names, "ConsumerState") {
				continue
			}
			checked++
			if len(sdkTypes) > 0 {
				t.Errorf("%s: %s takes or answers durable settings beside %v, a type of a package under github.com/nats-io", fset.Position(fn.Pos()), fn.Name.Name, sdkTypes)
			}
		}
	}
	if checked == 0 {
		t.Fatal("no exported operation of the package names ConsumerSettings or ConsumerState, so the check read none")
	}
	t.Logf("%d operation(s) that name durable settings checked", checked)
}

// A durable's declaration converts to its settings inside the bus as a leader's answer does: the
// declared catchup-retirements durable is pulled, takes an explicit acknowledgement, delivers from
// the first request its one filter holds, one at a time, with a 30-second acknowledgement wait and
// unlimited redelivery.
func TestADeclaredDurableConvertsToItsSettingsInsideTheBus(t *testing.T) {
	t.Parallel()
	got := DeclaredConsumerSettings(topology.CatchupRetirementsFixedSettings())
	want := ConsumerSettings{AckWait: 30 * time.Second, MaxAckPending: 1, MaxDeliver: -1, Pull: true, AckExplicit: true, DeliverAll: true,
		FilterSubjects: []string{topology.CatchupRetirementsSubjects}}
	if !got.Equal(want) {
		t.Errorf("the declared catchup-retirements durable converts to %+v, want %+v", got, want)
	}
}
