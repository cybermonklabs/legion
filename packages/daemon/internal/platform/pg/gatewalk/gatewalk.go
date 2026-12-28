package gatewalk

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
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
		"PrepareTaskWorkflowRollback calls (*Pool).TakeEpoch",
		"PrepareTaskWorkflowRollback calls store.OpenGated",
		"run calls (*Pool).TakeEpoch",
		"run calls store.OpenGated",
	},
	"internal/store": {
		"concurrently calls (*Conn).Exec",
		"Open calls store.OpenGated",
		"OpenGated calls pg.Open",
	},
	"internal/agentsession/sessionlog": {
		"Open calls pg.Open",
	},
}

func RequiredPackages() []string { return slices.Sorted(maps.Keys(expected)) }

func Receipt() string {
	var receipt strings.Builder
	receipt.WriteString(Analyzer.Name + " validated\n")
	for _, dir := range RequiredPackages() {
		receipt.WriteString("packages/daemon/" + dir + "\n")
	}
	return receipt.String()
}

func run(pass *analysis.Pass) (any, error) {
	dir, ok := strings.CutPrefix(pass.Pkg.Path(), Module+"/")
	if !ok {
		return nil, nil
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
		if strings.HasSuffix(fset.File(file.FileStart).Name(), "_test.go") {
			continue
		}
		packagePos = file.Package
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			name := funcName(fn)
			ast.Inspect(fn, func(node ast.Node) bool {
				ident, ok := node.(*ast.Ident)
				if !ok {
					return true
				}
				called, ok := info.Uses[ident].(*types.Func)
				if !ok || called.Pkg() == nil {
					return true
				}
				if use := gateUse(called); use != "" {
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

func gateUse(called *types.Func) string {
	switch called.Pkg().Path() {
	case pgPath:
		use := "(*" + strings.TrimPrefix(called.FullName(), "(*"+pgPath+".")
		switch use {
		case "(*Session).Migrate", "(*Pool).TakeEpoch", "(*Conn).Exec", "(*Pool).Acquire":
			return use
		}
		if called.Name() == "Open" {
			return "pg." + called.Name()
		}
	case storePath:
		switch called.Name() {
		case "Open", "NewPool", "OpenGated":
			return "store." + called.Name()
		}
	}
	return ""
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
