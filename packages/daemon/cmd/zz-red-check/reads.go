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
	"slices"
	"strconv"
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// sqlStatements splits text into the statements PostgreSQL would run. Text that parses whole gives
// its statements. Otherwise each statement PostgreSQL's scanner splits off is parsed alone, and one
// that does not parse is nil. Text none of whose statements parses is not SQL and gives none.
func sqlStatements(text string) []*pgquery.Node {
	if parsed, err := pgquery.Parse(text); err == nil {
		statements := make([]*pgquery.Node, 0, len(parsed.GetStmts()))
		for _, statement := range parsed.GetStmts() {
			statements = append(statements, statement.GetStmt())
		}
		return statements
	}
	pieces, err := pgquery.SplitWithScanner(text, true)
	if err != nil || len(pieces) < 2 {
		return nil
	}
	var statements []*pgquery.Node
	sql := false
	for _, piece := range pieces {
		parsed, err := pgquery.Parse(piece)
		if err != nil {
			statements = append(statements, nil)
			continue
		}
		sql = true
		for _, statement := range parsed.GetStmts() {
			statements = append(statements, statement.GetStmt())
		}
	}
	if !sql {
		return nil
	}
	return statements
}

// previousSQL visits each statement of each string constant in the previous release's Go source
// that holds SQL, with the file:line:column of the constant. It reads every string constant,
// whatever its first word, and visits a statement of one that PostgreSQL cannot parse as nil.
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
				if sql == "" || seen[sql] {
					return true
				}
				seen[sql] = true
				statements := sqlStatements(sql)
				parsedStatements += len(statements)
				at := fileset.Position(expr.Pos()).String()
				for _, statement := range statements {
					visit(statement, at)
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
		if statement == nil {
			return
		}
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
// schema, so it reaches a table of that name in whichever schema the search path finds first.
// Unknown, when set, names SQL whose writes the check cannot read, such as dynamic SQL, which can
// write any table. Catalog says the write is in a function or rule of the previous schema.
// Migration names the embedded migration the write is in, which the replay leaves out when its
// database records that migration as applied.
type previousWrite struct {
	Schema      string
	Table       string
	Kind        string
	Column      string
	Unqualified bool
	Unknown     string
	Catalog     bool
	At          string
	Migration   migrationFile
}

// previousName is a table the previous release's SQL names, at the first place it does. Schema is
// empty when the SQL names the table without one. Migration is as for previousWrite.
type previousName struct {
	Schema    string
	Table     string
	At        string
	Migration migrationFile
}

func (name previousName) String() string {
	if name.Schema == "" {
		return name.Table
	}
	return name.Schema + "." + name.Table
}

// reaches says whether the name can mean target: a qualified name means its own table, and an
// unqualified one a table of its name in any schema.
func (name previousName) reaches(target relation) bool {
	return name.Table == target.table && (name.Schema == "" || name.Schema == target.schema)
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
	if write.Unknown != "" {
		return write.Unknown
	}
	if write.Kind == "UPDATE" {
		return fmt.Sprintf("UPDATE of %s", column{relation: write.relation(), name: write.Column})
	}
	return fmt.Sprintf("%s on %s", write.Kind, column{relation: write.relation()})
}

// reaches says whether the write can change target: a qualified write changes its own table, and
// an unqualified one a table of its name in any schema, since the check cannot know the previous
// daemon's search path.
func (write previousWrite) reaches(target relation) bool {
	if write.Unknown != "" {
		return false
	}
	if write.Unqualified {
		return write.Table == target.table
	}
	return write.relation() == target
}

// place is the write and where the previous release runs it, naming the table it reaches when
// that table is not the one its unqualified name means under the default search path.
func (write previousWrite) place(target relation) string {
	text := fmt.Sprintf("%s at %s", write.description(), write.At)
	if write.relation() != target {
		text += fmt.Sprintf(", whose unqualified name can reach %s", column{relation: target})
	}
	return text
}

// dynamicSQL is the write the check records for SQL it cannot read before the previous release
// runs it.
const dynamicSQL = "dynamic SQL (EXECUTE)"

// sqlReader collects each distinct write in the statements it reads, at its first place, and each
// table they name. Catalog marks the writes as those of the previous schema's functions and rules,
// and migration the embedded migration it reads.
type sqlReader struct {
	use       sqlUse
	catalog   bool
	migration migrationFile
	writes    map[previousWrite]bool
	names     map[previousName]bool
}

func newSQLReader(catalog bool) *sqlReader {
	return &sqlReader{catalog: catalog, writes: map[previousWrite]bool{}, names: map[previousName]bool{}}
}

func (reader *sqlReader) write(write previousWrite, at string) {
	write.Catalog, write.Migration = reader.catalog, reader.migration
	if reader.writes[write] {
		return
	}
	reader.writes[write] = true
	write.At = at
	reader.use.Writes = append(reader.use.Writes, write)
}

// unknown records SQL whose writes the check cannot read.
func (reader *sqlReader) unknown(what, at string) {
	reader.write(previousWrite{Unknown: what}, at)
}

// read reads one statement of the previous release's SQL; nil is one PostgreSQL cannot parse.
func (reader *sqlReader) read(statement *pgquery.Node, at string) {
	if statement == nil {
		reader.unknown("a statement the check cannot parse", at)
		return
	}
	reader.statement(statement.ProtoReflect(), at)
}

// statement reads one parsed statement: its writes, the tables it names, and the statements of a
// DO block in it.
func (reader *sqlReader) statement(statement protoreflect.Message, at string) {
	add := func(table *pgquery.RangeVar, kind, name string) {
		if table == nil {
			return
		}
		target := tableOf(table)
		reader.write(previousWrite{Schema: target.schema, Table: target.table, Kind: kind, Column: name, Unqualified: table.GetSchemaname() == ""}, at)
	}
	walkSQL(statement, func(message protoreflect.ProtoMessage) {
		switch item := message.(type) {
		case *pgquery.RangeVar:
			name := previousName{Schema: item.GetSchemaname(), Table: item.GetRelname(), Migration: reader.migration}
			if !reader.names[name] {
				reader.names[name] = true
				name.At = at
				reader.use.Names = append(reader.use.Names, name)
			}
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
		case *pgquery.DoStmt:
			reader.doBlock(item, at)
		}
	})
}

// doBlock reads the statements of a DO block, which runs as PL/pgSQL unless it names another
// language.
func (reader *sqlReader) doBlock(block *pgquery.DoStmt, at string) {
	language, body := "plpgsql", ""
	for _, arg := range block.GetArgs() {
		option := arg.GetDefElem()
		switch option.GetDefname() {
		case "language":
			language = option.GetArg().GetString_().GetSval()
		case "as":
			body = option.GetArg().GetString_().GetSval()
		}
	}
	if !strings.EqualFold(language, "plpgsql") {
		reader.unknown(fmt.Sprintf("a DO block in language %s", language), at)
		return
	}
	tag := "$rollback_check$"
	for strings.Contains(body, tag) {
		tag = "$rollback_check" + strconv.Itoa(len(tag)) + "$"
	}
	reader.plpgsql("do "+tag+body+tag, at)
}

// previousUse lists each distinct write in the Go SQL of the given previous release's source, at its
// first place, and each table that SQL names.
func previousUse(sources map[string]string) (sqlUse, error) {
	reader := newSQLReader(false)
	if err := previousSQL(sources, reader.read); err != nil {
		return sqlUse{}, err
	}
	return reader.use, nil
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

// The names below are seams for the tests of the round-4b change; the fix gives them their behaviour.

const pgxModule = "github.com/jackc/pgx/v5"

var modeledPgx = map[string]bool{}

func goStatements(text string) []*pgquery.Node { return sqlStatements(text) }

func sanitizeIdentifier(parts []string) string { return "" }

func goRequires(gomod string) map[string]string { return map[string]string{} }
