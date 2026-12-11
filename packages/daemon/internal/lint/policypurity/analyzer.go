// Package policypurity checks the dependencies and operations of domain policies.
package policypurity

import (
	"go/ast"
	"go/build"
	"go/types"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/lint/layers"
	"golang.org/x/tools/go/analysis"
)

const daemonRoot = "github.com/sjawhar/legion/daemon/internal/"

var Analyzer = &analysis.Analyzer{Name: "policypurity", Doc: "check policy purity", Run: run}

func policy(path string) (string, bool) {
	parts := strings.Split(path, "/")
	for _, part := range parts {
		if part == "policy" {
			if rest, ok := strings.CutPrefix(path, layers.DomainRoot); ok {
				module, _, _ := strings.Cut(rest, "/")
				return module, true
			}
			return "", true
		}
	}
	return "", false
}

func forbiddenImport(path, module string) bool {
	for _, p := range []string{"context", "crypto/rand", "database/sql", "math/rand", "math/rand/v2", "net", "os", "sync", "sync/atomic", "syscall", "unsafe"} {
		if path == p || strings.HasPrefix(path, p+"/") {
			return true
		}
	}
	if strings.HasPrefix(path, daemonRoot+"kernel/") {
		return false
	}
	if other, ok := policy(path); ok {
		ownLayer, ownKnown := layers.Modules[module]
		otherLayer, otherKnown := layers.Modules[other]
		return !ownKnown || !otherKnown || otherLayer >= ownLayer
	}
	pkg, err := build.Default.Import(path, "", build.FindOnly)
	return err != nil || !pkg.Goroot
}

func run(pass *analysis.Pass) (any, error) {
	module, ok := policy(pass.Pkg.Path())
	if !ok {
		return nil, nil
	}
	for _, file := range pass.Files {
		for _, imp := range file.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err == nil && forbiddenImport(path, module) {
				pass.Reportf(imp.Pos(), "policy imports forbidden package %s", path)
			}
		}
		ast.Inspect(file, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.GoStmt:
				pass.Reportf(n.Pos(), "policy starts a goroutine")
			case *ast.CallExpr:
				sel, ok := n.Fun.(*ast.SelectorExpr)
				if !ok {
					break
				}
				fn, ok := pass.TypesInfo.Uses[sel.Sel].(*types.Func)
				if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "time" {
					break
				}
				switch fn.Name() {
				case "Now", "Since", "Until", "Sleep", "After", "Tick", "NewTimer", "NewTicker":
					pass.Reportf(n.Pos(), "policy calls time.%s", fn.Name())
				}
			}
			return true
		})
	}
	return nil, nil
}
