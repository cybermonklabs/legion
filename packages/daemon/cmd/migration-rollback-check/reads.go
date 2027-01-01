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

// namePrefix matches a string whose first statement can give a relation or type a name: a CREATE, or
// an ALTER that renames or moves one.
var namePrefix = regexp.MustCompile(`(?is)^(?:[\s(]+|--[^\n]*\n|/\*.*?\*/)*(?:create|alter)\b`)

// daemonString is a distinct constant string of the previous daemon's Go source, with the position of
// its first use.
type daemonString struct{ text, at string }

// daemonStrings type-checks each package of sources, the previous daemon's Go source by path, less its
// tests, and returns each distinct constant string in it, in the order of the packages' paths and of
// their files.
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

func previousReads(sources map[string]string, targets []columnChange) (map[column]string, error) {
	found, err := daemonStrings(sources)
	if err != nil {
		return nil, err
	}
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

// runtimeNames are the names that the previous daemon's Go source, less its tests, gives relations and
// types in public at run time: each that a statement of a constant string of it creates, or renames or
// moves a relation or type to, with no schema or in public (publicNames), such as the indexes of claims
// that store.BuildClaimIndexes builds, which no migration creates. A DROP in the source takes no name
// away, since the daemon runs such a statement only in some cases, and the check cannot read a string
// that the daemon puts together at run time. It fails when sources hold no Go file, since then it
// cannot read any of these names.
func runtimeNames(sources map[string]string) (map[string]bool, error) {
	if !slices.ContainsFunc(slices.Collect(maps.Keys(sources)), func(filename string) bool {
		return strings.HasSuffix(filename, ".go") && !strings.HasSuffix(filename, "_test.go")
	}) {
		return nil, errors.New("found no Go source in the previous daemon")
	}
	found, err := daemonStrings(sources)
	if err != nil {
		return nil, err
	}
	names := map[string]bool{}
	for _, s := range found {
		if !namePrefix.MatchString(s.text) {
			continue
		}
		parsed, err := pgquery.Parse(s.text)
		if err != nil {
			continue
		}
		for _, statement := range parsed.GetStmts() {
			given := map[string]bool{}
			publicNames(statement.GetStmt(), given, map[[2]string]string{})
			maps.Copy(names, given)
		}
	}
	return names, nil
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
