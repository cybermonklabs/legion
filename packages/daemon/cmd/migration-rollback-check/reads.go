//go:build cgo

package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"maps"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

var queryPrefix = regexp.MustCompile(`(?is)^(?:[\s(]+|--[^\n]*\n|/\*.*?\*/)*(?:select|with|update|insert|delete|merge|copy|table)\b`)

func previousReads(sources map[string]string, targets []columnChange) (map[column]string, error) {
	fileset := token.NewFileSet()
	packages := map[string][]*ast.File{}
	for _, filename := range slices.Sorted(maps.Keys(sources)) {
		if !strings.HasSuffix(filename, ".go") || strings.HasSuffix(filename, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fileset, filename, sources[filename], parser.SkipObjectResolution)
		if err != nil {
			return nil, fmt.Errorf("parse previous daemon source: %w", err)
		}
		key := path.Join(path.Dir(filename), file.Name.Name)
		packages[key] = append(packages[key], file)
	}
	reads := map[column]string{}
	seen := map[string]bool{}
	parsedStatements := 0
	for _, key := range slices.Sorted(maps.Keys(packages)) {
		files := packages[key]
		info := types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
		config := types.Config{Error: func(error) {}}
		_, _ = config.Check(key, fileset, files, &info)
		for _, file := range files {
			ast.Inspect(file, func(node ast.Node) bool {
				expr, ok := node.(ast.Expr)
				if !ok {
					return true
				}
				sql := staticString(expr, &info)
				if seen[sql] || !queryPrefix.MatchString(sql) {
					return true
				}
				seen[sql] = true
				parsed, err := pgquery.Parse(sql)
				if err != nil {
					return true
				}
				parsedStatements += len(parsed.GetStmts())
				for _, statement := range parsed.GetStmts() {
					for _, c := range queryReads(statement.GetStmt(), targets) {
						if reads[c] == "" {
							reads[c] = fileset.Position(expr.Pos()).String()
						}
					}
				}
				return true
			})
		}
	}
	if parsedStatements == 0 {
		return nil, fmt.Errorf("found no SQL in the previous daemon's Go source")
	}
	return reads, nil
}

func staticString(expr ast.Expr, info *types.Info) string {
	if value := info.Types[expr].Value; value != nil && value.Kind() == constant.String {
		return constant.StringVal(value)
	}
	if literal, ok := expr.(*ast.BasicLit); ok && literal.Kind == token.STRING {
		text, _ := strconv.Unquote(literal.Value)
		return text
	}
	return ""
}
