package gatewalk

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"path"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"
)

const (
	Module    = "github.com/sjawhar/legion/daemon"
	pgPath    = Module + "/internal/platform/pg"
	storePath = Module + "/internal/store"
)

var Analyzer = &analysis.Analyzer{
	Name: "pggatewalk",
	Doc:  "check daemon database openers and writes that can bypass the leader gate",
	Run:  run,
}

var expected = map[string][]string{
	"internal/platform/pg": {
		"(*Pool).applyMigration calls (*Session).Migrate",
		"(*Pool).TakeEpoch calls (*Pool).Acquire",
		"(*Pool).rawText calls (*Pool).Acquire",
		"(*Pool).Ping calls (*Pool).Acquire",
	},
	"internal/daemon": {
		"run calls (*Pool).TakeEpoch",
		"run calls store.OpenGated",
	},
	"internal/store": {
		"concurrently calls (*Conn).Exec",
		"Open calls store.OpenGated",
		"OpenGated calls pg.Open",
	},
	"cmd/legion": {
		"openMergeHistoryStore calls store.OpenGated",
		"runMergeHistoryReport calls store.TransactWith READ ONLY",
	},
}

func RequiredPackages() []string { return slices.Sorted(maps.Keys(expected)) }

func run(pass *analysis.Pass) (any, error) {
	dir, ok := strings.CutPrefix(pass.Pkg.Path(), Module+"/")
	if pass.Pkg.Path() == Module {
		dir, ok = ".", true
	}
	if !ok {
		if pass.Pkg.Path() != "main" {
			return nil, nil
		}
		for _, f := range pass.Files {
			name := pass.Fset.Position(f.Package).Filename
			suffix, found := strings.CutPrefix(name, "packages/daemon/")
			if !found && path.IsAbs(name) {
				_, suffix, found = strings.Cut(name, "/packages/daemon/")
			}
			if found {
				dir, ok = path.Dir(suffix), true
				break
			}
		}
		if !ok {
			return nil, nil
		}
	}
	Check(dir, pass.Files, pass.TypesInfo, pass.Fset, pass.Report)
	return nil, nil
}

func Check(dir string, files []*ast.File, info *types.Info, fset *token.FileSet, report func(analysis.Diagnostic)) {
	if dir == "internal/testpg" || strings.HasPrefix(dir, "internal/testpg/") {
		return
	}
	got := map[string][]token.Pos{}
	var packagePos token.Pos
	for _, file := range files {
		if strings.HasSuffix(fset.Position(file.Package).Filename, "_test.go") {
			continue
		}
		packagePos = file.Package
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			name := funcName(fn)
			historyRead := dir == "cmd/legion" && (name == "runMergeHistoryReport" || name == "readMergeCandidates")
			var readOnlyOptions *ast.Ident
			ast.Inspect(fn, func(node ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok && historyRead {
					if sel := readOnlyStoreCall(call, info); sel != nil {
						readOnlyOptions = sel
					}
				}
				ident, ok := node.(*ast.Ident)
				if !ok {
					return true
				}
				called, ok := info.Uses[ident].(*types.Func)
				if !ok || called.Pkg() == nil {
					return true
				}
				if use := gateUse(called, historyRead, ident == readOnlyOptions); use != "" {
					key := name + " calls " + use
					got[key] = append(got[key], ident.Pos())
				}
				return true
			})
		}
	}
	for _, key := range expected[dir] {
		positions := got[key]
		if len(positions) == 0 {
			report(analysis.Diagnostic{Pos: packagePos, Message: dir + " " + key + " 0 times; want 1"})
			continue
		}
		for _, pos := range positions[1:] {
			report(analysis.Diagnostic{Pos: pos, Message: fmt.Sprintf("%s %s %d times; want 1", dir, key, len(positions))})
		}
		delete(got, key)
	}
	for _, key := range slices.Sorted(maps.Keys(got)) {
		positions := got[key]
		for _, pos := range positions {
			report(analysis.Diagnostic{Pos: pos, Message: fmt.Sprintf("%s %s %d times; want 0", dir, key, len(positions))})
		}
	}
}

func gateUse(called *types.Func, historyRead, readOnly bool) string {
	switch called.Pkg().Path() {
	case pgPath:
		use := "(*" + strings.TrimPrefix(called.FullName(), "(*"+pgPath+".")
		switch use {
		case "(*Session).Migrate", "(*Pool).TakeEpoch", "(*Conn).Exec", "(*Pool).Acquire":
			return use
		}
		if called.Name() == "Open" || historyRead && called.Name() == "TransactRaw" {
			return "pg." + called.Name()
		}
	case storePath:
		switch called.Name() {
		case "Open", "NewPool", "OpenGated":
			return "store." + called.Name()
		case "Transact", "TransactScoped", "TransactWith", "BeginTx", "Exec", "Query", "QueryRow":
			if historyRead {
				if readOnly {
					return "store." + called.Name() + " READ ONLY"
				}
				return "store." + called.Name()
			}
		}
	}
	return ""
}

func readOnlyStoreCall(call *ast.CallExpr, info *types.Info) *ast.Ident {
	sel, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || len(call.Args) != 4 {
		return nil
	}
	fn, ok := info.Uses[sel.Sel].(*types.Func)
	if !ok || fn.FullName() != storePath+".TransactWith" {
		return nil
	}
	options, ok := ast.Unparen(call.Args[2]).(*ast.CompositeLit)
	if !ok {
		return nil
	}
	for _, elem := range options.Elts {
		field, ok := elem.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key, ok := field.Key.(*ast.Ident)
		if !ok || key.Name != "AccessMode" {
			continue
		}
		mode, ok := ast.Unparen(field.Value).(*ast.SelectorExpr)
		if !ok {
			return nil
		}
		if value, ok := info.Uses[mode.Sel].(*types.Const); ok &&
			value.Pkg().Path() == "github.com/jackc/pgx/v5" && value.Name() == "ReadOnly" {
			return sel.Sel
		}
	}
	return nil
}

func funcName(fn *ast.FuncDecl) string {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return fn.Name.Name
	}
	recv := fn.Recv.List[0].Type
	if index, ok := recv.(*ast.IndexExpr); ok {
		recv = index.X
	}
	if star, ok := recv.(*ast.StarExpr); ok {
		if ident, ok := star.X.(*ast.Ident); ok {
			return "(*" + ident.Name + ")." + fn.Name.Name
		}
	}
	if ident, ok := recv.(*ast.Ident); ok {
		return "(" + ident.Name + ")." + fn.Name.Name
	}
	return fn.Name.Name
}
