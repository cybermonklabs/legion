//go:build unix

package natscallout

import (
	"go/ast"
	"go/build"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/testcheckout"
)

const (
	modulePath    = "github.com/sjawhar/envoy"
	contractsPath = modulePath + "/internal/contracts"
)

// catchupPackages are catch-up's packages that the default build builds, by their directory
// under the module.
var catchupPackages = []string{"internal/catchup", "cmd/catchup"}

// otherFiveMinuteBounds are the constants of catch-up's packages that equal S's 5 minutes and are
// not S: the defaults of the read bound D and the queue's longest age Q, settings of their own.
var otherFiveMinuteBounds = []string{"defaultReadBound", "defaultMaxQueueAge"}

// typedPackage is one package of the module, its non-test files type-checked.
type typedPackage struct {
	path  string
	files []*ast.File
	info  *types.Info
	pkg   *types.Package
}

// boundsReader type-checks packages of the module from their source in the checkout: every import
// is an empty package but internal/contracts, checked from its source, and time, whose Duration
// and its unit constants are declared, so every constant duration of a package folds and each use
// of a generated constant resolves to its object.
type boundsReader struct {
	fset      *token.FileSet
	root      string
	time      *types.Package
	contracts *types.Package
}

func newBoundsReader(t *testing.T) *boundsReader {
	t.Helper()
	r := &boundsReader{fset: token.NewFileSet(), root: filepath.Join(testcheckout.Dir(t), "..", "..", ".."), time: declaredTime()}
	r.contracts = r.check(t, "internal/contracts").pkg
	for _, name := range []string{"CatchupSendingLife", "ClockSkewBound"} {
		require.NotNil(t, r.contracts.Scope().Lookup(name), "UNKNOWN: internal/contracts declares no %s", name)
	}
	return r
}

// declaredTime is the package time with Duration and its unit constants alone.
func declaredTime() *types.Package {
	pkg := types.NewPackage("time", "time")
	duration := types.NewNamed(types.NewTypeName(token.NoPos, pkg, "Duration", nil), types.Typ[types.Int64], nil)
	pkg.Scope().Insert(duration.Obj())
	for name, nanoseconds := range map[string]int64{
		"Nanosecond": 1, "Microsecond": 1e3, "Millisecond": 1e6, "Second": 1e9, "Minute": 60e9, "Hour": 3600e9,
	} {
		pkg.Scope().Insert(types.NewConst(token.NoPos, pkg, name, duration, constant.MakeInt64(nanoseconds)))
	}
	pkg.MarkComplete()
	return pkg
}

func (r *boundsReader) Import(path string) (*types.Package, error) {
	switch {
	case path == "time":
		return r.time, nil
	case path == contractsPath && r.contracts != nil:
		return r.contracts, nil
	}
	pkg := types.NewPackage(path, filepath.Base(path))
	pkg.MarkComplete()
	return pkg, nil
}

// check type-checks the package in dir, under the module, from the non-test files the default
// build builds, leaving aside the errors that the empty imports cause.
func (r *boundsReader) check(t *testing.T, dir string) typedPackage {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(r.root, dir))
	require.NoError(t, err)
	p := typedPackage{path: modulePath + "/" + dir, info: &types.Info{
		Types: map[ast.Expr]types.TypeAndValue{},
		Defs:  map[*ast.Ident]types.Object{},
		Uses:  map[*ast.Ident]types.Object{},
	}}
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		if ok, err := build.Default.MatchFile(filepath.Join(r.root, dir), name); err != nil || !ok {
			require.NoError(t, err)
			continue
		}
		file, err := parser.ParseFile(r.fset, filepath.Join(r.root, dir, name), nil, parser.SkipObjectResolution)
		require.NoError(t, err)
		p.files = append(p.files, file)
	}
	require.NotEmpty(t, p.files, "UNKNOWN: %s holds no Go file the default build builds", dir)
	conf := types.Config{Importer: r, Error: func(error) {}}
	p.pkg, _ = conf.Check(p.path, r.fset, p.files, p.info)
	return p
}

// generated is the constant of internal/contracts named name.
func (r *boundsReader) generated(name string) types.Object { return r.contracts.Scope().Lookup(name) }

// uses reports whether node holds an identifier whose object is object.
func uses(info *types.Info, node ast.Node, object types.Object) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && info.Uses[id] == object {
			found = true
		}
		return !found
	})
	return found
}

// literalDurations are the outermost expressions under node whose constant value is a
// time.Duration of value nanoseconds and that use no identifier of object, leaving out the
// declarations and the uses of the constants named skipped: each a spelling of that duration
// other than object.
func (r *boundsReader) literalDurations(info *types.Info, node ast.Node, value constant.Value, object types.Object, skipped []string) []string {
	var found []string
	ast.Inspect(node, func(n ast.Node) bool {
		if spec, ok := n.(*ast.ValueSpec); ok && slices.ContainsFunc(spec.Names, func(id *ast.Ident) bool { return slices.Contains(skipped, id.Name) }) {
			return false
		}
		expr, ok := n.(ast.Expr)
		if !ok {
			return true
		}
		tv := info.Types[expr]
		if tv.Value == nil || tv.Type == nil || tv.Type.String() != "time.Duration" || !constant.Compare(tv.Value, token.EQL, value) {
			return true
		}
		if !uses(info, expr, object) && !usesConstantNamed(info, expr, skipped) {
			found = append(found, r.fset.Position(expr.Pos()).String())
		}
		return false
	})
	return found
}

// usesConstantNamed reports whether node holds an identifier of a constant whose name is one of
// names.
func usesConstantNamed(info *types.Info, node ast.Node, names []string) bool {
	found := false
	ast.Inspect(node, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok {
			if named, ok := info.Uses[id].(*types.Const); ok && slices.Contains(names, named.Name()) {
				found = true
			}
		}
		return !found
	})
	return found
}

// function is the declaration of the function name, or of the method name of the type recv, in p.
func function(t *testing.T, p typedPackage, recv, name string) *ast.FuncDecl {
	t.Helper()
	for _, file := range p.files {
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != name || (fn.Recv == nil) != (recv == "") {
				continue
			}
			if recv == "" {
				return fn
			}
			receiver := fn.Recv.List[0].Type
			if star, ok := receiver.(*ast.StarExpr); ok {
				receiver = star.X
			}
			if id, ok := receiver.(*ast.Ident); ok && id.Name == recv {
				return fn
			}
		}
	}
	t.Fatalf("UNKNOWN: %s declares no %s %s", p.path, recv, name)
	return nil
}

// Cipher's cap of a catchup-answer user (catchupAnswerExpiry) and catch-up's writer wait (the L
// that confirmationBounds gives the confirmation record) each take the generated
// contracts.CatchupSendingLife, and neither spells its 10 minutes another way, found by
// type-checking each function's package and resolving each identifier to its object.
func TestTheCapAndTheWriterWaitTakeTheGeneratedSendingLife(t *testing.T) {
	t.Parallel()
	r := newBoundsReader(t)
	life := r.generated("CatchupSendingLife")
	value := life.(*types.Const).Val()
	for _, row := range []struct {
		dir, recv, name string
	}{
		{"internal/cipher/natscallout", "", "catchupAnswerExpiry"},
		{"internal/catchup", "Service", "confirmationBounds"},
	} {
		p := r.check(t, row.dir)
		fn := function(t, p, row.recv, row.name)
		require.True(t, uses(p.info, fn.Body, life), "%s's %s takes no contracts.CatchupSendingLife", row.dir, row.name)
		require.Empty(t, r.literalDurations(p.info, fn.Body, value, life, nil), "%s's %s spells L other than contracts.CatchupSendingLife", row.dir, row.name)
	}
}

// Every use of S, the clock-skew bound, in catch-up's packages is the generated
// contracts.ClockSkewBound, found by type-checking those packages: they use it; no constant
// duration of its 5 minutes is spelled another way but the defaults of D and Q
// (otherFiveMinuteBounds); every value stored in the service's own S (Service.clockSkew) comes
// from contracts.ClockSkewBound, or from the hook a test sets; and no constant names a setting
// for it.
func TestEveryUseOfSInCatchupsPackagesIsTheGeneratedClockSkewBound(t *testing.T) {
	t.Parallel()
	r := newBoundsReader(t)
	bound := r.generated("ClockSkewBound")
	value := bound.(*types.Const).Val()
	used := false
	var literals, settings []string
	var stores int
	for _, dir := range catchupPackages {
		p := r.check(t, dir)
		for _, file := range p.files {
			used = used || uses(p.info, file, bound)
			literals = append(literals, r.literalDurations(p.info, file, value, bound, otherFiveMinuteBounds)...)
			ast.Inspect(file, func(n ast.Node) bool {
				if expr, ok := n.(ast.Expr); ok {
					if tv := p.info.Types[expr]; tv.Value != nil && tv.Value.Kind() == constant.String && strings.Contains(constant.StringVal(tv.Value), "CLOCK_SKEW") {
						settings = append(settings, r.fset.Position(expr.Pos()).String())
						return false
					}
				}
				return true
			})
		}
		if dir == "internal/catchup" {
			stores = r.requireSkewFromTheBound(t, p, bound)
		}
	}
	require.True(t, used, "UNKNOWN: catch-up's packages use no contracts.ClockSkewBound")
	require.NotZero(t, stores, "UNKNOWN: no value is stored in catch-up's Service.clockSkew")
	require.Empty(t, literals, "catch-up's packages spell S's 5 minutes other than contracts.ClockSkewBound")
	require.Empty(t, settings, "catch-up's packages name a setting for S")
}

// requireSkewFromTheBound requires every value p stores in the clockSkew field of its Service to
// come from bound, through local variables, or from the clockSkew hook a test sets, and returns how
// many stores it judged.
func (r *boundsReader) requireSkewFromTheBound(t *testing.T, p typedPackage, bound types.Object) int {
	t.Helper()
	service, ok := p.pkg.Scope().Lookup("Service").(*types.TypeName)
	require.True(t, ok, "UNKNOWN: %s declares no Service", p.path)
	fields, ok := service.Type().Underlying().(*types.Struct)
	require.True(t, ok, "UNKNOWN: %s's Service is no struct", p.path)
	var field types.Object
	for i := range fields.NumFields() {
		if fields.Field(i).Name() == "clockSkew" {
			field = fields.Field(i)
		}
	}
	require.NotNil(t, field, "UNKNOWN: %s's Service holds no clockSkew", p.path)
	assigned := map[types.Object][]ast.Expr{}
	var stored []ast.Expr
	for _, file := range p.files {
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.KeyValueExpr:
				if key, ok := n.Key.(*ast.Ident); ok && p.info.Uses[key] == field {
					stored = append(stored, n.Value)
				}
			case *ast.AssignStmt:
				for i, lhs := range n.Lhs {
					if i >= len(n.Rhs) {
						break
					}
					switch lhs := lhs.(type) {
					case *ast.SelectorExpr:
						if p.info.Uses[lhs.Sel] == field {
							stored = append(stored, n.Rhs[i])
						}
					case *ast.Ident:
						object := p.info.Defs[lhs]
						if object == nil {
							object = p.info.Uses[lhs]
						}
						if object != nil {
							assigned[object] = append(assigned[object], n.Rhs[i])
						}
					}
				}
			}
			return true
		})
	}
	var fromBound func(expr ast.Expr, seen map[types.Object]bool) bool
	fromBound = func(expr ast.Expr, seen map[types.Object]bool) bool {
		switch e := ast.Unparen(expr).(type) {
		case *ast.Ident:
			object := p.info.Uses[e]
			if object == bound {
				return true
			}
			if _, local := object.(*types.Var); !local || seen[object] || len(assigned[object]) == 0 {
				return false
			}
			seen[object] = true
			return !slices.ContainsFunc(assigned[object], func(rhs ast.Expr) bool { return !fromBound(rhs, seen) })
		case *ast.SelectorExpr:
			return p.info.Uses[e.Sel] == bound
		case *ast.StarExpr:
			hook, ok := ast.Unparen(e.X).(*ast.SelectorExpr)
			return ok && hook.Sel.Name == "clockSkew" && p.info.Uses[hook.Sel] != field
		}
		return false
	}
	for _, expr := range stored {
		require.True(t, fromBound(expr, map[types.Object]bool{}), "%s stores in Service.clockSkew a value that is not contracts.ClockSkewBound",
			r.fset.Position(expr.Pos()))
	}
	return len(stored)
}
