// gen <generate_test_main.go> <output main.go> <import path> <test>...: executes rules_go's real
// test-main template for one package, with testing/internal/testdeps swapped for a stand-in that
// the go command can import.
package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"strconv"
	"strings"
	"text/template"
)

func main() {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, os.Args[1], nil, 0)
	if err != nil {
		panic(err)
	}
	var tpl string
	ast.Inspect(f, func(n ast.Node) bool {
		if vs, ok := n.(*ast.ValueSpec); ok && len(vs.Names) == 1 && vs.Names[0].Name == "testMainTpl" {
			tpl, err = strconv.Unquote(vs.Values[0].(*ast.BasicLit).Value)
			if err != nil {
				panic(err)
			}
		}
		return true
	})
	if tpl == "" {
		panic("testMainTpl not found")
	}
	tests := []map[string]string{}
	for _, name := range os.Args[4:] {
		tests = append(tests, map[string]string{"Package": "pkg", "Name": name})
	}
	data := map[string]any{
		"Imports":     []map[string]string{{"Name": "pkg", "Path": os.Args[3]}},
		"Tests":       tests,
		"Benchmarks":  []map[string]string{},
		"FuzzTargets": []map[string]string{},
		"Examples":    []map[string]any{},
		"TestMain":    "pkg.TestMain",
		"CoverMode":   "",
		"CoverFormat": "",
		"Pkgname":     "pkg",
	}
	var out strings.Builder
	if err := template.Must(template.New("source").Parse(tpl)).Execute(&out, data); err != nil {
		panic(err)
	}
	src := strings.Replace(out.String(), `"testing/internal/testdeps"`, `"emu/testdeps"`, 1)
	if err := os.WriteFile(os.Args[2], []byte(src), 0o644); err != nil {
		panic(err)
	}
}
