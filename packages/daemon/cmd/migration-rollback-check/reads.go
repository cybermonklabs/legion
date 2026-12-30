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
	"google.golang.org/protobuf/reflect/protoreflect"
)

var queryPrefix = regexp.MustCompile(`(?is)^(?:[\s(]+|--[^\n]*\n|/\*.*?\*/)*(?:select|with|update|insert|delete|merge|copy|table|truncate)\b`)

// previousSQL visits each statement of each SQL string constant in the previous release's Go
// source, with the file:line:column of the constant.
func previousSQL(sources map[string]string, visit func(statement *pgquery.Node, at string)) error {
	fileset := token.NewFileSet()
	packages := map[string][]*ast.File{}
	for _, filename := range slices.Sorted(maps.Keys(sources)) {
		if !strings.HasSuffix(filename, ".go") || strings.HasSuffix(filename, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fileset, filename, sources[filename], parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("parse previous daemon source: %w", err)
		}
		key := path.Join(path.Dir(filename), file.Name.Name)
		packages[key] = append(packages[key], file)
	}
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
				at := fileset.Position(expr.Pos()).String()
				for _, statement := range parsed.GetStmts() {
					visit(statement.GetStmt(), at)
				}
				return true
			})
		}
	}
	if parsedStatements == 0 {
		return fmt.Errorf("found no SQL in the previous daemon's Go source")
	}
	return nil
}

func previousReads(sources map[string]string, targets []columnChange) (map[column]string, error) {
	reads := map[column]string{}
	err := previousSQL(sources, func(statement *pgquery.Node, at string) {
		for _, c := range queryReads(statement, targets) {
			if reads[c] == "" {
				reads[c] = at
			}
		}
	})
	if err != nil {
		return nil, err
	}
	return reads, nil
}

// previousWrite is a change the previous release's SQL makes to a table: a DELETE, TRUNCATE or
// MERGE, or an UPDATE of one column. Unqualified says the statement names the table without a
// schema. Unknown, when set, names SQL whose writes the check cannot read.
type previousWrite struct {
	Schema      string
	Table       string
	Kind        string
	Column      string
	Unqualified bool
	Unknown     string
	At          string
}

// previousName is a table the previous release's SQL names, at the first place it does. Schema is
// empty when the SQL names the table without one.
type previousName struct {
	Schema string
	Table  string
	At     string
}

func (name previousName) String() string {
	if name.Schema == "" {
		return name.Table
	}
	return name.Schema + "." + name.Table
}

// sqlUse is what the previous release's SQL writes and which tables it names.
type sqlUse struct {
	Writes []previousWrite
	Names  []previousName
}

func (write previousWrite) relation() relation {
	return named(write.Schema, write.Table)
}

func (write previousWrite) description() string {
	if write.Kind == "UPDATE" {
		return fmt.Sprintf("UPDATE of %s", column{relation: write.relation(), name: write.Column})
	}
	return fmt.Sprintf("%s on %s", write.Kind, column{relation: write.relation()})
}

// previousUse lists each distinct write in the previous release's SQL, at its first place.
func previousUse(sources map[string]string) (sqlUse, error) {
	var writes []previousWrite
	seen := map[previousWrite]bool{}
	err := previousSQL(sources, func(statement *pgquery.Node, at string) {
		add := func(table *pgquery.RangeVar, kind, name string) {
			if table == nil {
				return
			}
			target := tableOf(table)
			write := previousWrite{Schema: target.schema, Table: target.table, Kind: kind, Column: name}
			if !seen[write] {
				seen[write] = true
				write.At = at
				writes = append(writes, write)
			}
		}
		walkSQL(statement.ProtoReflect(), func(message protoreflect.ProtoMessage) {
			switch item := message.(type) {
			case *pgquery.DeleteStmt:
				add(item.GetRelation(), "DELETE", "")
			case *pgquery.TruncateStmt:
				for _, table := range item.GetRelations() {
					add(table.GetRangeVar(), "TRUNCATE", "")
				}
			case *pgquery.MergeStmt:
				add(item.GetRelation(), "MERGE", "")
			case *pgquery.UpdateStmt:
				for _, target := range item.GetTargetList() {
					add(item.GetRelation(), "UPDATE", target.GetResTarget().GetName())
				}
			case *pgquery.InsertStmt:
				for _, target := range item.GetOnConflictClause().GetTargetList() {
					add(item.GetRelation(), "UPDATE", target.GetResTarget().GetName())
				}
			}
		})
	})
	if err != nil {
		return sqlUse{}, err
	}
	return sqlUse{Writes: writes}, nil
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
