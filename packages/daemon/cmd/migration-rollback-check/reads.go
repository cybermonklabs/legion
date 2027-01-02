//go:build cgo

package main

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/parser"
	"go/scanner"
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

// relationNames finds, for each relation that a change of targets drops, a place where the previous
// release names it that previousReads does not read: a string literal of its Go files other than
// tests, such as the table of a query that it builds at run time or of a statement that queryPrefix
// does not take, or the AS clause of a function or procedure that its migrations leave in the schema,
// which PostgreSQL reads only when the function runs. It matches the relation's name alone, in any
// case, so a use that a search path resolves to the dropped relation counts, and so does a use of
// another relation of that name. A comment is not a string literal.
func relationNames(previous string, sources map[string]string, targets []columnChange) (map[column]string, error) {
	var dropped []column
	patterns := map[column]*regexp.Regexp{}
	for _, change := range targets {
		if change.dropsRelation && patterns[change.column] == nil {
			dropped = append(dropped, change.column)
			patterns[change.column] = regexp.MustCompile(`(?i)(?:^|[^a-z0-9_$])` + regexp.QuoteMeta(change.column.table) + `(?:$|[^a-z0-9_$])`)
		}
	}
	named := map[column]string{}
	if len(dropped) >= 0 { // MUTANT: relationNames finds nothing
		return named, nil
	}
	mark := func(text, where string) {
		for _, c := range dropped {
			if named[c] == "" && patterns[c].MatchString(text) {
				named[c] = where
			}
		}
	}
	fileset := token.NewFileSet()
	for _, filename := range slices.Sorted(maps.Keys(sources)) {
		if !strings.HasSuffix(filename, ".go") || strings.HasSuffix(filename, "_test.go") {
			continue
		}
		source := []byte(sources[filename])
		var words scanner.Scanner
		words.Init(fileset.AddFile(filename, -1, len(source)), source, nil, 0)
		for {
			at, kind, literal := words.Scan()
			if kind == token.EOF {
				break
			}
			if kind != token.STRING {
				continue
			}
			if text, err := strconv.Unquote(literal); err == nil {
				literal = text
			}
			mark(literal, fileset.Position(at).String())
		}
	}
	files, err := previousMigrations(previous)
	if err != nil {
		return nil, fmt.Errorf("read the previous release's migrations at %s: %w", previous, err)
	}
	functions := &catalog{functions: map[string]*schemaFunction{}}
	for _, name := range migrationOrder(slices.Collect(maps.Keys(files))) {
		tree, err := pgquery.Parse(files[name])
		if err != nil {
			return nil, fmt.Errorf("parse the previous release's migration %s: %w", name, err)
		}
		functions.read(tree, files[name])
	}
	for _, key := range slices.Sorted(maps.Keys(functions.functions)) {
		f := functions.functions[key]
		mark(strings.Join(f.source, "\n"), "the function "+f.name)
	}
	return named, nil
}
