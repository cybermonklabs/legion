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
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	pgparser "github.com/pganalyze/pg_query_go/v6/parser"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// sqlStatements splits text into the statements PostgreSQL would run and gives each one, nil for
// one the check cannot parse. Text that parses whole gives its statements. Otherwise each line that
// starts with a backslash is a psql meta-command, which ends at the end of its line, and the text
// between them is split at each semicolon outside parentheses and each piece parsed alone. A
// piece whose parse fails at its first token is not SQL, since every statement that writes starts
// with a keyword the parser accepts there; one whose parse fails later is nil, and so is a
// meta-command that runs other SQL.
func sqlStatements(text string) []*pgquery.Node {
	if parsed, err := pgquery.Parse(text); err == nil {
		return parsedStatements(parsed)
	}
	var statements []*pgquery.Node
	for _, part := range psqlParts(text) {
		if part.meta {
			if part.runsSQL() {
				statements = append(statements, nil)
			}
			continue
		}
		for _, piece := range splitStatements(part.text) {
			parsed, err := pgquery.Parse(piece)
			if err == nil {
				statements = append(statements, parsedStatements(parsed)...)
			} else if !failsAtFirstToken(piece, err) {
				statements = append(statements, nil)
			}
		}
	}
	return statements
}

// splitStatements splits text at each semicolon PostgreSQL's scanner reads outside parentheses,
// keeping every piece. Past a token the scanner rejects, such as an unterminated quote, the rest of
// the text is one piece.
func splitStatements(text string) []string {
	scanned, err := pgquery.Scan(text)
	if err != nil {
		var failure *pgparser.Error
		if !errors.As(err, &failure) || failure.Cursorpos <= 1 {
			return []string{text}
		}
		end := len(text)
		for i := range text {
			if failure.Cursorpos--; failure.Cursorpos == 0 {
				end = i
				break
			}
		}
		if scanned, err = pgquery.Scan(text[:end]); err != nil {
			return []string{text}
		}
	}
	var pieces []string
	start, depth := 0, 0
	for _, scannedToken := range scanned.GetTokens() {
		switch scannedToken.GetToken() {
		case pgquery.Token_ASCII_40:
			depth++
		case pgquery.Token_ASCII_41:
			depth = max(depth-1, 0)
		case pgquery.Token_ASCII_59:
			if depth == 0 {
				pieces = append(pieces, text[start:scannedToken.GetStart()])
				start = int(scannedToken.GetEnd())
			}
		}
	}
	return append(pieces, text[start:])
}

func parsedStatements(parsed *pgquery.ParseResult) []*pgquery.Node {
	statements := make([]*pgquery.Node, 0, len(parsed.GetStmts()))
	for _, statement := range parsed.GetStmts() {
		statements = append(statements, statement.GetStmt())
	}
	return statements
}

// psqlPart is a psql meta-command line of a script, or the text between two of them.
type psqlPart struct {
	text string
	meta bool
}

// runsSQL says whether a meta-command runs SQL the script does not hold: a file it includes, the
// rows of a query it runs as statements, a COPY of a query, or a shell command.
func (part psqlPart) runsSQL() bool {
	command, _, _ := strings.Cut(strings.TrimSpace(part.text)[1:], " ")
	command, _, _ = strings.Cut(command, "\t")
	switch command {
	case "i", "ir", "include", "include_relative", "gexec", "copy", "!":
		return true
	}
	return strings.HasPrefix(command, "!")
}

// psqlParts splits a script at each line that starts with a backslash, which psql reads as a
// meta-command up to the end of the line.
func psqlParts(text string) []psqlPart {
	var parts []psqlPart
	var sql strings.Builder
	for line := range strings.SplitAfterSeq(text, "\n") {
		if !strings.HasPrefix(strings.TrimLeft(line, " \t"), `\`) {
			sql.WriteString(line)
			continue
		}
		if sql.Len() > 0 {
			parts = append(parts, psqlPart{text: sql.String()})
			sql.Reset()
		}
		parts = append(parts, psqlPart{text: line, meta: true})
	}
	if sql.Len() > 0 || len(parts) == 0 {
		parts = append(parts, psqlPart{text: sql.String()})
	}
	return parts
}

// failsAtFirstToken says whether PostgreSQL's parse of piece failed at its first token, after
// whitespace and comments: there the piece starts like no statement at all.
func failsAtFirstToken(piece string, err error) bool {
	var failure *pgparser.Error
	if !errors.As(err, &failure) || failure.Cursorpos <= 0 {
		return false
	}
	return failure.Cursorpos == firstTokenPosition(piece)
}

// firstTokenPosition is the 1-based character position of the first token of text, as
// PostgreSQL's scanner counts it: after whitespace, -- comments and nested /* */ comments. An
// unterminated /* comment is a token, which the scanner rejects where it starts.
func firstTokenPosition(text string) int {
	i := 0
	for i < len(text) {
		switch {
		case strings.ContainsRune(" \t\n\r\f\v", rune(text[i])):
			i++
		case strings.HasPrefix(text[i:], "--"):
			end := strings.IndexAny(text[i:], "\n\r")
			if end < 0 {
				return utf8.RuneCountInString(text) + 1
			}
			i += end
		case strings.HasPrefix(text[i:], "/*"):
			depth, j := 0, i
			for j < len(text) {
				if strings.HasPrefix(text[j:], "/*") {
					depth, j = depth+1, j+2
				} else if strings.HasPrefix(text[j:], "*/") {
					depth, j = depth-1, j+2
					if depth == 0 {
						break
					}
				} else {
					j++
				}
			}
			if depth > 0 {
				return utf8.RuneCountInString(text[:i]) + 1
			}
			i = j
		default:
			return utf8.RuneCountInString(text[:i]) + 1
		}
	}
	return utf8.RuneCountInString(text) + 1
}

// cannotResolve is what the check records for a string expression that joins SQL with a constant
// the check cannot resolve, such as one of a package outside the previous release's source.
const cannotResolve = "SQL joined with a constant the check cannot resolve"

// previousSQL visits each statement of each string constant in the previous release's Go source
// that holds SQL, with the file:line:column of the constant. It reads every string constant,
// whatever its first word, and visits a statement of one that PostgreSQL cannot parse as nil. It
// type-checks each package with the packages of modules it imports, so a constant built from
// another package's constants is read whole. A string expression that joins SQL with a name the
// type checker cannot resolve goes to unknown, since that name can be a constant that completes
// a write.
func previousSQL(sources map[string]string, modules goModules, visit func(statement *pgquery.Node, at string), unknown func(what, at string)) error {
	fileset := token.NewFileSet()
	type goSource struct {
		name  string
		files []*ast.File
	}
	packages := map[string]*goSource{}
	byDir := map[string][]string{}
	for _, filename := range slices.Sorted(maps.Keys(sources)) {
		if !strings.HasSuffix(filename, ".go") || strings.HasSuffix(filename, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(fileset, filename, sources[filename], parser.SkipObjectResolution)
		if err != nil {
			return fmt.Errorf("parse previous daemon source: %w", err)
		}
		dir := path.Dir(filename)
		key := path.Join(dir, file.Name.Name)
		if packages[key] == nil {
			packages[key] = &goSource{name: file.Name.Name}
			byDir[dir] = append(byDir[dir], key)
		}
		packages[key].files = append(packages[key].files, file)
	}
	infos := map[string]*types.Info{}
	checked := map[string]*types.Package{}
	var check func(key string) *types.Package
	importer := importerFunc(func(importPath string) (*types.Package, error) {
		dir, ok := modules.dirOf(importPath)
		if !ok {
			return nil, fmt.Errorf("%s is in no module of the previous release's source", importPath)
		}
		for _, key := range byDir[dir] {
			if packages[key].name == "main" {
				continue
			}
			if pkg := check(key); pkg != nil {
				return pkg, nil
			}
		}
		return nil, fmt.Errorf("the previous release's source has no package %s", importPath)
	})
	check = func(key string) *types.Package {
		if pkg, done := checked[key]; done {
			return pkg
		}
		checked[key] = nil // an import cycle finds no package
		info := &types.Info{Types: map[ast.Expr]types.TypeAndValue{}}
		config := types.Config{Importer: importer, Error: func(error) {}}
		pkg, _ := config.Check(key, fileset, packages[key].files, info)
		checked[key], infos[key] = pkg, info
		return pkg
	}
	seen := map[string]bool{}
	read := 0
	for _, key := range slices.Sorted(maps.Keys(packages)) {
		check(key)
		info := infos[key]
		for _, file := range packages[key].files {
			ast.Inspect(file, func(node ast.Node) bool {
				expr, ok := node.(ast.Expr)
				if !ok {
					return true
				}
				at := fileset.Position(expr.Pos()).String()
				sql := staticString(expr, info)
				if sql == "" {
					if joinsUnresolvedSQL(expr, info) {
						read++
						unknown(cannotResolve, at)
					}
					return true
				}
				if seen[sql] {
					return true
				}
				seen[sql] = true
				statements := sqlStatements(sql)
				read += len(statements)
				for _, statement := range statements {
					visit(statement, at)
				}
				return true
			})
		}
	}
	if read == 0 {
		return fmt.Errorf("found no SQL in the previous daemon's Go source")
	}
	return nil
}

type importerFunc func(importPath string) (*types.Package, error)

func (f importerFunc) Import(importPath string) (*types.Package, error) { return f(importPath) }

// joinsUnresolvedSQL says whether expr is a string sum of literals and names, none a call, that
// the type checker could not fold because it cannot resolve one of the names, and one of whose
// strings is SQL.
func joinsUnresolvedSQL(expr ast.Expr, info *types.Info) bool {
	sum, ok := expr.(*ast.BinaryExpr)
	if !ok || sum.Op != token.ADD {
		return false
	}
	var leaves []ast.Expr
	var collect func(ast.Expr) bool
	collect = func(expr ast.Expr) bool {
		switch item := expr.(type) {
		case *ast.ParenExpr:
			return collect(item.X)
		case *ast.BinaryExpr:
			return item.Op == token.ADD && collect(item.X) && collect(item.Y)
		case *ast.BasicLit, *ast.Ident, *ast.SelectorExpr:
			leaves = append(leaves, item)
			return true
		}
		return false
	}
	if !collect(sum) {
		return false
	}
	unresolved, sql := false, false
	for _, leaf := range leaves {
		if text := staticString(leaf, info); text != "" {
			sql = sql || len(sqlStatements(text)) > 0
			continue
		}
		if _, literal := leaf.(*ast.BasicLit); literal {
			continue
		}
		if typed, found := info.Types[leaf]; !found || typed.Type == nil || typed.Type == types.Typ[types.Invalid] {
			unresolved = true
		}
	}
	return unresolved && sql
}

func previousReads(sources map[string]string, targets []columnChange) (map[column]string, error) {
	reads := map[column]string{}
	modules, _ := readGoModules(sources)
	err := previousSQL(sources, modules, func(statement *pgquery.Node, at string) {
		if statement == nil {
			return
		}
		for _, c := range queryReads(statement, targets) {
			if reads[c] == "" {
				reads[c] = at
			}
		}
	}, func(string, string) {})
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
// DO block or of the body of a function or procedure it defines.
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
		case *pgquery.CreateFunctionStmt:
			reader.functionBody(item, at)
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

// functionBody reads the string body of a function or procedure as the replay reads one of the
// previous schema: PL/pgSQL with PostgreSQL's PL/pgSQL parser, and SQL statement by statement. A
// body in any other language can write any table. walkSQL reads the statements of a BEGIN ATOMIC
// body, which is no string.
func (reader *sqlReader) functionBody(create *pgquery.CreateFunctionStmt, at string) {
	language, bodies := "", []string(nil)
	for _, option := range create.GetOptions() {
		switch definition := option.GetDefElem(); definition.GetDefname() {
		case "language":
			language = definition.GetArg().GetString_().GetSval()
		case "as":
			for _, item := range definition.GetArg().GetList().GetItems() {
				bodies = append(bodies, item.GetString_().GetSval())
			}
		}
	}
	if len(bodies) == 0 {
		return
	}
	switch strings.ToLower(language) {
	case "sql":
		for _, body := range bodies {
			parsed, err := pgquery.Parse(body)
			if err != nil {
				reader.unknown("a SQL function body the check cannot parse", at)
				continue
			}
			for _, statement := range parsed.GetStmts() {
				reader.statement(statement.GetStmt().ProtoReflect(), at)
			}
		}
	case "plpgsql":
		definition, err := pgquery.Deparse(&pgquery.ParseResult{Stmts: []*pgquery.RawStmt{
			{Stmt: &pgquery.Node{Node: &pgquery.Node_CreateFunctionStmt{CreateFunctionStmt: create}}},
		}})
		if err != nil {
			reader.unknown("PL/pgSQL the check cannot parse", at)
			return
		}
		reader.plpgsql(definition, at)
	default:
		reader.unknown(fmt.Sprintf("a function in language %s", language), at)
	}
}

// previousUse lists each distinct write in the Go SQL of the given previous release's source, at its
// first place, and each table that SQL names.
func previousUse(sources map[string]string) (sqlUse, error) {
	reader := newSQLReader(false)
	modules, _ := readGoModules(sources)
	if err := previousSQL(sources, modules, reader.read, reader.unknown); err != nil {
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
