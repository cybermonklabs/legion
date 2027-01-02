//go:build cgo

package main

import (
	"errors"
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

var nameWord = regexp.MustCompile(`(?i)\b(?:create|alter)\b`)

type daemonString struct{ text, at string }

func daemonStrings(sources map[string]string) ([]daemonString, error) {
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
	if len(packages) == 0 {
		return nil, errors.New("found no non-test Go source that the check reads in the previous daemon")
	}
	var found []daemonString
	seen := map[string]bool{}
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
				if text := staticString(expr, &info); text != "" && !seen[text] {
					seen[text] = true
					found = append(found, daemonString{text, fileset.Position(expr.Pos()).String()})
				}
				return true
			})
		}
	}
	return found, nil
}

func previousReads(found []daemonString, targets []columnChange) (map[column]string, error) {
	reads := map[column]string{}
	parsedStatements := 0
	for _, s := range found {
		if !queryPrefix.MatchString(s.text) {
			continue
		}
		parsed, err := pgquery.Parse(s.text)
		if err != nil {
			continue
		}
		parsedStatements += len(parsed.GetStmts())
		for _, statement := range parsed.GetStmts() {
			for _, c := range queryReads(statement.GetStmt(), targets) {
				if reads[c] == "" {
					reads[c] = s.at
				}
			}
		}
	}
	if parsedStatements == 0 {
		return nil, fmt.Errorf("found no SQL in the previous daemon's Go source")
	}
	return reads, nil
}

func runtimeNames(found []daemonString) map[string]bool {
	var parsed [][]*pgquery.RawStmt
	seeds := []map[[2]string]indexOwner{{}}
	for _, s := range found {
		if !nameWord.MatchString(s.text) {
			continue
		}
		result, err := pgquery.Parse(s.text)
		if err != nil {
			continue
		}
		parsed = append(parsed, result.GetStmts())
		indexes, temporary := map[[2]string]indexOwner{}, map[string]bool{}
		for _, statement := range result.GetStmts() {
			before := maps.Clone(indexes)
			publicNames(statement.GetStmt(), map[string]bool{}, indexes, temporary)
			if len(indexes) > 0 && !maps.Equal(before, indexes) {
				seeds = append(seeds, maps.Clone(indexes))
			}
		}
	}
	names := map[string]bool{}
	for _, statements := range parsed {
		for _, seed := range seeds {
			given, indexes, temporary := map[string]bool{}, maps.Clone(seed), map[string]bool{}
			for _, statement := range statements {
				publicNames(statement.GetStmt(), given, indexes, temporary)
				maps.Copy(names, given)
			}
		}
	}
	return names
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
