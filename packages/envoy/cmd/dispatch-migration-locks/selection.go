package main

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path"
	"slices"
	"strconv"
	"strings"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// releaseSource is what the newest release's code names, read from its commit, never from the
// head. Words are the identifier-like words, lower-cased, of every string its non-test Go holds or
// folds from constants ("wi" + "dgets" included) and of its SQL files outside the migrations; Texts
// are those strings whole, where a quoted name with a dot, a space or a quote stays one name.
// Dynamic is each place its Go builds SQL around a relation it cannot resolve, or folds a constant
// whose values the reader cannot list (folder), each of which selects every existing table.
// Functions are the definitions its migrations leave in place, each by its name and argument
// types, all overloads and schemas kept.
type releaseSource struct {
	GoFiles, SQLFiles       int
	Migrations              int
	Words                   map[string]bool
	Texts                   []string
	Dynamic                 []string
	Functions               []pgmigrate.FunctionChange
	UnreadableFunctionFiles []string
}

// testSupportDir is a directory of test code: testdata, or a test-support package, whose name
// begins or ends with test (docs/testing/a-file-a-test-runs.md names the convention).
func testSupportDir(dir string) bool {
	for element := range strings.SplitSeq(dir, "/") {
		if strings.HasPrefix(element, "test") || strings.HasSuffix(element, "test") {
			return true
		}
	}
	return false
}

// readReleaseSource reads the release's code at commit.
func readReleaseSource(ctx context.Context, root, commit string) (releaseSource, error) {
	r := repository{root}
	listing, err := r.git(ctx, append([]string{"ls-tree", "-r", "-z", "--name-only", commit, "--"}, releaseTrees...)...)
	if err != nil {
		return releaseSource{}, fmt.Errorf("list the release's code at %s: %w", commit, err)
	}
	var goPaths, sqlPaths []string
	for _, p := range strings.Split(strings.TrimRight(string(listing), "\x00"), "\x00") {
		if p == "" || testSupportDir(path.Dir(p)) || strings.HasPrefix(p, migrationsDir+"/") {
			continue
		}
		switch {
		case strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go"):
			goPaths = append(goPaths, p)
		case strings.HasSuffix(p, ".sql"):
			sqlPaths = append(sqlPaths, p)
		}
	}
	if len(goPaths) == 0 {
		return releaseSource{}, fmt.Errorf("the release %s holds no non-test Go under %s", commit, strings.Join(releaseTrees, " and "))
	}
	texts, err := r.blobs(ctx, commit, append(slices.Clone(goPaths), sqlPaths...))
	if err != nil {
		return releaseSource{}, err
	}
	source := releaseSource{GoFiles: len(goPaths), SQLFiles: len(sqlPaths), Words: map[string]bool{}}
	source.readGo(goPaths, texts[:len(goPaths)])
	for _, text := range texts[len(goPaths):] {
		source.add(string(text))
	}
	files, err := r.readTree(ctx, commit, migrationsDir)
	if err != nil {
		return releaseSource{}, err
	}
	set := fstest.MapFS{}
	for name, text := range files {
		set["migrations/"+name] = &fstest.MapFile{Data: text}
	}
	migrations, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		return releaseSource{}, fmt.Errorf("load the release's migrations at %s: %w", commit, err)
	}
	// Each definition in the runner's order replaces the one of its name and argument types; a
	// drop removes that overload, or every overload of its name where it names no argument types.
	var defined []pgmigrate.FunctionChange
	for _, m := range migrations {
		source.Migrations++
		changes, err := pgmigrate.FunctionChanges(m.SQL)
		if err != nil {
			source.UnreadableFunctionFiles = append(source.UnreadableFunctionFiles, m.Name+": "+err.Error())
			continue
		}
		for _, change := range changes {
			defined = slices.DeleteFunc(defined, func(f pgmigrate.FunctionChange) bool {
				return functionKey(f.Name) == functionKey(change.Name) && (!change.ArgumentsGiven || slices.Equal(f.Arguments, change.Arguments))
			})
			if change.Definition != "" {
				defined = append(defined, change)
			}
		}
	}
	source.Functions = defined
	return source, nil
}

// functionKey is a function's name as one string, with public dropped, since an unqualified
// definition resolves there: each part as the parser reads it, bare where it is a plain name and
// quoted otherwise, so a quoted name with a dot ("s.f") never reads as a schema's function (s.f).
func functionKey(name pgx.Identifier) string {
	if len(name) == 2 && name[0] == "public" {
		name = name[1:]
	}
	parts := make([]string, len(name))
	for i, part := range name {
		parts[i] = part
		if !plainName(part) {
			parts[i] = pgx.Identifier{part}.Sanitize()
		}
	}
	return strings.Join(parts, ".")
}

// add takes one string of the release's code: its words and the string whole.
func (s *releaseSource) add(text string) {
	addWords(s.Words, text)
	s.Texts = append(s.Texts, text)
}

// readGo reads the strings of each Go file: every string literal and every constant expression of
// string literals and constants, folded whole, and each place SQL text is built around a relation
// the code cannot resolve: a constant string that ends where a relation's name goes, which the
// name must then come from elsewhere (dynamicRelation), a sum whose run-time text follows a
// constant that ends at or inside a relation's name (readAppend), and a format string whose verb
// there reads no constant or completes a name the format begins (readFormat). A file that does
// not parse adds its whole text, which holds its strings and more.
func (s *releaseSource) readGo(paths []string, texts [][]byte) {
	files := token.NewFileSet()
	parsed := make([]*ast.File, len(paths))
	f := folder{
		local: map[string]map[string][]foldedConstant{}, bound: map[*ast.Object][]foldedConstant{},
		imports: map[*ast.File]map[string]string{},
	}
	for i, p := range paths {
		file, err := parser.ParseFile(files, p, texts[i], 0)
		if err != nil {
			s.add(string(texts[i]))
			continue
		}
		parsed[i] = file
		dir := path.Dir(p)
		if f.local[dir] == nil {
			f.local[dir] = map[string][]foldedConstant{}
		}
		ast.Inspect(file, func(node ast.Node) bool {
			declaration, ok := node.(*ast.GenDecl)
			if !ok || declaration.Tok != token.CONST {
				return true
			}
			var values []ast.Expr
			for _, spec := range declaration.Specs {
				value := spec.(*ast.ValueSpec)
				if len(value.Values) > 0 {
					values = value.Values
				}
				for j, name := range value.Names {
					if j < len(values) {
						definition := foldedConstant{value: values[j], dir: dir, file: file}
						if file.Scope.Lookup(name.Name) == name.Obj {
							f.local[dir][name.Name] = append(f.local[dir][name.Name], definition)
						} else {
							f.bound[name.Obj] = []foldedConstant{definition}
						}
					}
				}
			}
			return true
		})
	}
	// Imports are file-scoped. Only a real import qualifier can name another package's
	// constants; a parameter or local variable with that spelling cannot.
	packageNames := map[string]string{}
	for i, file := range parsed {
		if file != nil {
			packageNames[path.Dir(paths[i])] = file.Name.Name
		}
	}
	for i, file := range parsed {
		if file == nil {
			continue
		}
		// A build-specific variable or other nonconstant declaration is an unresolved
		// alternative, not permission to borrow a namesake constant from another file.
		definitions := f.local[path.Dir(paths[i])]
		for name, object := range file.Scope.Objects {
			if object.Kind != ast.Con && len(definitions[name]) > 0 {
				definitions[name] = append(definitions[name], foldedConstant{})
			}
		}
		f.imports[file] = map[string]string{}
		for _, imported := range file.Imports {
			name, err := strconv.Unquote(imported.Path.Value)
			if err != nil {
				continue
			}
			relative, ok := strings.CutPrefix(name, "github.com/sjawhar/envoy/")
			if !ok {
				continue
			}
			dir := path.Join("packages/envoy", relative)
			alias := packageNames[dir]
			if imported.Name != nil {
				alias = imported.Name.Name
			}
			if alias != "" && alias != "_" && alias != "." {
				f.imports[file][alias] = dir
			}
		}
	}
	for i, file := range parsed {
		if file == nil {
			continue
		}
		f.dir = path.Dir(paths[i])
		f.file = file
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.BinaryExpr:
				values, constant, overflow := f.values(node, 0)
				if overflow {
					s.unresolvedConstant(files, node.Pos())
					return false
				}
				if !constant {
					s.readAppend(files, f, node)
					return true
				}
				// A constant sum is read whole: its operands alone are not the text it sends.
				for _, value := range values {
					s.addConstant(files, node.Pos(), value)
				}
				return false
			case *ast.BasicLit:
				if values, constant, _ := f.values(node, 0); constant {
					s.addConstant(files, node.Pos(), values[0])
				}
			case *ast.CallExpr:
				s.readFormat(files, f, node)
			}
			return true
		})
	}
}

// addConstant takes one constant string of the release's Go, and records it as dynamic where it
// ends where a relation's name goes.
func (s *releaseSource) addConstant(files *token.FileSet, at token.Pos, text string) {
	s.add(text)
	if dynamicRelation(text, false) {
		s.dynamic(files, at, text)
	}
}

// dynamic records a place SQL is built around a relation the code cannot resolve, by the SQL text
// before the relation's name.
func (s *releaseSource) dynamic(files *token.FileSet, at token.Pos, prefix string) {
	tail := strings.Join(strings.Fields(prefix), " ")
	if len(tail) > 80 {
		tail = "..." + tail[len(tail)-80:]
	}
	s.unresolved(fmt.Sprintf("%s: SQL builds a relation's name at run time after %q", files.Position(at), tail))
}

// unresolvedConstant records a constant string expression whose values the reader cannot list
// (folder): any of them can name a relation, and none is dropped.
func (s *releaseSource) unresolvedConstant(files *token.FileSet, at token.Pos) {
	s.unresolved(fmt.Sprintf("%s: a constant string expression has more values than the reader lists (%d, or %d constant names deep), so a relation it names cannot be resolved",
		files.Position(at), maxFoldedValues, maxFoldedNames))
}

func (s *releaseSource) unresolved(reason string) {
	if !slices.Contains(s.Dynamic, reason) {
		s.Dynamic = append(s.Dynamic, reason)
	}
}

// readAppend reads a sum of a constant string and text the code makes at run time, which follows
// the constant directly: a relation's name the constant ends at or inside ("from public.o" +
// suffix) is built at run time.
func (s *releaseSource) readAppend(files *token.FileSet, f folder, sum *ast.BinaryExpr) {
	if sum.Op != token.ADD {
		return
	}
	prefixes, constant, _ := f.values(sum.X, 0)
	if !constant {
		return
	}
	for _, prefix := range prefixes {
		if dynamicRelation(prefix, true) {
			s.dynamic(files, sum.Pos(), prefix)
		}
	}
}

// readFormat reads a call whose argument is a constant format string with verbs (fmt.Sprintf and
// its kin): a verb where a relation's name goes in SQL text whose argument is no constant builds
// the relation's name at run time, as does one whose argument's values the reader cannot list. A
// constant argument there is the whole name only right after a relation's keyword or qualifier
// with no name text after it; inside a name the format begins (from public.o%s) or goes on with
// (from public.%s_archive, %s%s), it gives only part of the name. An argument whose values the
// reader cannot list may be the format itself, so it leaves the call unresolved.
func (s *releaseSource) readFormat(files *token.FileSet, f folder, call *ast.CallExpr) {
	for i, argument := range call.Args {
		formats, constant, overflow := f.values(argument, 0)
		if overflow {
			s.unresolvedConstant(files, argument.Pos())
			return
		}
		if !constant || !slices.ContainsFunc(formats, func(format string) bool { return strings.Contains(format, "%") }) {
			continue
		}
		for _, format := range formats {
			for _, hole := range formatHoles(format) {
				index := i + 1 + hole.argument
				if index >= len(call.Args) || !dynamicRelation(hole.prefix, true) {
					continue
				}
				if _, constant, overflow := f.values(call.Args[index], 0); !constant || overflow || hole.continues || !dynamicRelation(hole.prefix, false) {
					s.dynamic(files, call.Pos(), hole.prefix)
				}
			}
		}
		return
	}
}

// foldedConstant keeps a declaration's lexical context when another file or package follows it.
type foldedConstant struct {
	value ast.Expr
	dir   string
	file  *ast.File
}

// folder folds Go string constant expressions through AST bindings. Package constants can have
// alternatives across build-specific files; function-local constants stay with their objects.
// Qualified constants are read only through the current file's unshadowed package imports.
type folder struct {
	local   map[string]map[string][]foldedConstant
	bound   map[*ast.Object][]foldedConstant
	imports map[*ast.File]map[string]string
	dir     string
	file    *ast.File
}

// The most values the folder lists for one expression, and the most constant names it follows
// from one expression. Past either bound, including a cyclic declaration chain, the expression
// overflows: its values are not listed, and never cut short.
const (
	maxFoldedValues = 64
	maxFoldedNames  = 32
)

// values is each value e can have. constant is false where e is no constant string expression;
// overflow is true where it is one whose values the folder does not list (maxFoldedValues,
// maxFoldedNames), which can name any relation. names counts the constant names followed so far.
func (f folder) values(e ast.Expr, names int) (values []string, constant, overflow bool) {
	switch e := e.(type) {
	case *ast.BasicLit:
		if e.Kind != token.STRING {
			return nil, false, false
		}
		text, err := strconv.Unquote(e.Value)
		if err != nil {
			return nil, false, false
		}
		return []string{text}, true, false
	case *ast.ParenExpr:
		return f.values(e.X, names)
	case *ast.Ident:
		if e.Obj != nil {
			if e.Obj.Kind != ast.Con {
				return nil, false, false
			}
			if f.file.Scope.Lookup(e.Name) != e.Obj {
				return f.constant(f.bound[e.Obj], names)
			}
		}
		return f.constant(f.local[f.dir][e.Name], names)
	case *ast.SelectorExpr:
		qualifier, ok := ast.Unparen(e.X).(*ast.Ident)
		if !ok || qualifier.Obj != nil {
			return nil, false, false
		}
		dir, imported := f.imports[f.file][qualifier.Name]
		if !imported {
			return nil, false, false
		}
		return f.constant(f.local[dir][e.Sel.Name], names)
	case *ast.BinaryExpr:
		if e.Op != token.ADD {
			return nil, false, false
		}
		left, constant, overflow := f.values(e.X, names)
		if !constant || overflow {
			return nil, constant, overflow
		}
		right, constant, overflow := f.values(e.Y, names)
		if !constant || overflow {
			return nil, constant, overflow
		}
		if len(left)*len(right) > maxFoldedValues {
			return nil, true, true
		}
		sums := make([]string, 0, len(left)*len(right))
		for _, l := range left {
			for _, r := range right {
				sums = append(sums, l+r)
			}
		}
		return sums, true, false
	}
	return nil, false, false
}

// constant is each value of the constants definitions, by values.
func (f folder) constant(definitions []foldedConstant, names int) ([]string, bool, bool) {
	if len(definitions) == 0 {
		return nil, false, false
	}
	if names >= maxFoldedNames {
		return nil, true, true
	}
	var values []string
	for _, definition := range definitions {
		f.dir, f.file = definition.dir, definition.file
		v, constant, overflow := f.values(definition.value, names+1)
		if !constant || overflow {
			return nil, constant, overflow
		}
		values = append(values, v...)
	}
	if len(values) > maxFoldedValues {
		return nil, true, true
	}
	return values, true, false
}

// formatHole is one verb of a format string: the argument it reads, counted from the first after
// the format; the format's text before it, with each earlier verb read as a name (_), since its
// value can be part of one (from %s.%s); and whether a name goes on right after it (%s_archive,
// %s%s), so that its argument is not the whole name.
type formatHole struct {
	argument  int
	prefix    string
	continues bool
}

// formatHoles lists the verbs of format with their arguments, an explicit [n] index included.
func formatHoles(format string) []formatHole {
	var holes []formatHole
	var text strings.Builder
	next := 0
	for i := 0; i < len(format); i++ {
		if format[i] != '%' {
			text.WriteByte(format[i])
			continue
		}
		i++
		if i < len(format) && format[i] == '%' {
			text.WriteByte('%')
			continue
		}
		for i < len(format) && strings.IndexByte("+-# 0123456789.*[]", format[i]) >= 0 {
			if format[i] == '[' {
				if end := strings.IndexByte(format[i:], ']'); end > 0 {
					if n, err := strconv.Atoi(format[i+1 : i+end]); err == nil && n > 0 {
						next = n - 1
					}
				}
			}
			i++
		}
		after := format[min(i+1, len(format)):]
		continues := after != "" && (wordByte(after[0]) || after[0] == '%' && !strings.HasPrefix(after, "%%"))
		holes = append(holes, formatHole{argument: next, prefix: text.String(), continues: continues})
		text.WriteByte('_')
		next++
	}
	return holes
}

// relationKeywords are the SQL words a relation's name follows.
var relationKeywords = map[string]bool{"from": true, "join": true, "into": true, "update": true, "table": true, "only": true, "truncate": true, "using": true}

// sqlVerbs mark text as SQL, so that "read from " + path in a message is not read as a relation.
var sqlVerbs = []string{"select", "insert", "update", "delete", "merge", "truncate", "lock", "copy", "alter", "with"}

// dynamicRelation says SQL text ends where a relation's name goes: after its keyword or a schema
// qualifier (from public.), in text that holds an SQL verb. Where run-time text follows directly
// (appended), a name the text ends inside (from public.o, from "o) is built at run time too; a
// constant that ends in a name alone is complete SQL. PostgreSQL's scanner reads the qualifiers
// and the name, quoted ones included, only after the cheap checks pass.
func dynamicRelation(prefix string, appended bool) bool {
	lower := strings.ToLower(prefix)
	trimmed := strings.TrimRight(lower, " \t\r\n\"")
	last := trimmed[strings.LastIndexAny(trimmed, " \t\r\n(,")+1:]
	qualified := strings.HasSuffix(trimmed, ".")
	partial := appended && lower != "" && wordByte(lower[len(lower)-1])
	if !relationKeywords[last] && !qualified && !partial {
		return false
	}
	words := map[string]bool{}
	addWords(words, lower)
	if !slices.ContainsFunc(sqlVerbs, func(verb string) bool { return words[verb] }) {
		return false
	}
	if relationKeywords[last] {
		return true
	}
	text := trimmed
	if partial {
		text = lower
	}
	scan, err := pgquery.Scan(text)
	if err != nil && partial {
		// The run-time text continues a quoted name, and closes it.
		text += `"`
		scan, err = pgquery.Scan(text)
	}
	if err != nil {
		return false
	}
	tokens := scan.GetTokens()
	i := len(tokens) - 1
	if partial {
		if i < 0 || int(tokens[i].GetEnd()) != len(text) || !sqlName(tokens[i]) {
			return false
		}
		i--
	}
	for i >= 1 && tokens[i].GetToken() == pg_query.Token_ASCII_46 {
		if !sqlName(tokens[i-1]) {
			return false
		}
		i -= 2
	}
	return i >= 0 && relationKeywords[text[tokens[i].GetStart():tokens[i].GetEnd()]]
}

// sqlName says a scanned token can be part of a relation's name: an identifier, quoted or not, or
// a keyword, which a qualified name's parts can be.
func sqlName(t *pg_query.ScanToken) bool {
	return t.GetToken() == pg_query.Token_IDENT || t.GetKeywordKind() != pg_query.KeywordKind_NO_KEYWORD
}

// wordByte is a byte of an unquoted SQL name: a letter, a digit, an underscore or a dollar sign.
func wordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '$'
}

// addWords adds each run of letters, digits, underscores and dollar signs of text, lower-cased:
// the spelling of an unquoted SQL name. It names relations, never decides a lock: a word that is
// no relation's name selects nothing.
func addWords(words map[string]bool, text string) {
	start := -1
	for i := range len(text) + 1 {
		if i < len(text) {
			if wordByte(text[i]) {
				if start < 0 {
					start = i
				}
				continue
			}
		}
		if start >= 0 {
			words[strings.ToLower(text[start:i])] = true
			start = -1
		}
	}
}

// plainName says SQL can write name unquoted: lower-case letters, underscores and, after the
// first, digits and dollar signs. Such a name holds no dot and no quote.
func plainName(name string) bool {
	for i := range len(name) {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c == '_' || i > 0 && (c >= '0' && c <= '9' || c == '$')) {
			return false
		}
	}
	return name != ""
}

// names says the release's code names a relation or function of this own name: by its word, where
// SQL writes it unquoted, and otherwise by its quoted form in one of the code's strings.
func (s releaseSource) names(name string) bool {
	if plainName(name) {
		return s.Words[name]
	}
	quoted := pgx.Identifier{name}.Sanitize()
	return slices.ContainsFunc(s.Texts, func(text string) bool { return strings.Contains(text, quoted) })
}

// releaseUse is every relation the newest release reads or writes, as far as its code names them:
// the relations it names, and what they and the functions it names reach through views, called
// functions, triggers and foreign keys, by the typed reader of internal/pgmigrate. Reasons are its
// fallbacks: each selects every existing table.
type releaseUse struct {
	Named     []string
	Functions []string
	Reached   map[string]bool
	Reasons   []string
}

// all says the release's reach could not be resolved, so it uses every existing table.
func (u releaseUse) all() bool { return len(u.Reasons) > 0 }

// readReleaseUse resolves what source reaches in the database conn is connected to, the schema the
// migration runs on. Each relation the release names is read and written, so its views, triggers
// and foreign keys are followed. Each function the source names, including a selected relation's
// trigger function, is followed through the base catalog's bodies and the release's definitions
// of that qualified name, with every overload kept.
func readReleaseUse(ctx context.Context, conn *pgx.Conn, cat catalog, source releaseSource) (releaseUse, error) {
	u := releaseUse{Reached: map[string]bool{}}
	for _, reason := range source.UnreadableFunctionFiles {
		u.Reasons = append(u.Reasons, "a function definition of the release cannot be read: "+reason)
	}
	u.Reasons = append(u.Reasons, source.Dynamic...)
	var sql strings.Builder
	for _, f := range source.Functions {
		sql.WriteString(f.Definition)
		sql.WriteString(";\n")
	}
	var named []uint32
	for _, name := range slices.Sorted(maps.Keys(cat.byName)) {
		r := cat.byName[name]
		if !source.names(r.Relname) {
			continue
		}
		switch r.Kind {
		case "r", "p", "f", "v":
			fmt.Fprintf(&sql, "select from %[1]s;\ninsert into %[1]s default values;\nupdate %[1]s set dispatch_migration_locks_column = null;\ndelete from %[1]s;\n", name)
		case "m":
			fmt.Fprintf(&sql, "select from %s;\n", name)
		case "S":
			if owner, ok := cat.owner(r.OID); ok {
				u.Reached[owner.Name] = true
			}
		default:
			continue
		}
		u.Named = append(u.Named, name)
		named = append(named, r.OID)
	}
	rows, err := conn.Query(ctx, `
		select distinct n.nspname, p.proname, p.pronargs::int, false
		from pg_proc p join pg_namespace n on n.oid = p.pronamespace
		where n.nspname not in ('pg_catalog', 'information_schema') and n.nspname !~ '^pg_' and p.prokind in ('f', 'p')
		union
		select distinct n.nspname, p.proname, p.pronargs::int, true
		from pg_trigger t join pg_proc p on p.oid = t.tgfoid join pg_namespace n on n.oid = p.pronamespace
		where not t.tgisinternal and t.tgrelid = any($1::oid[])
		order by 1, 2, 3, 4`, named)
	if err != nil {
		return releaseUse{}, fmt.Errorf("read the functions the release can call: %w", err)
	}
	type function struct {
		schema, name string
		args         int
		trigger      bool
	}
	functions, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (function, error) {
		var f function
		err := row.Scan(&f.schema, &f.name, &f.args, &f.trigger)
		return f, err
	})
	if err != nil {
		return releaseUse{}, fmt.Errorf("read the functions the release can call: %w", err)
	}
	called := map[string]bool{}
	call := func(identifier pgx.Identifier, args int) {
		text := identifier.Sanitize() + "(" + strings.TrimSuffix(strings.Repeat("null, ", args), ", ") + ")"
		if called[text] {
			return
		}
		called[text] = true
		u.Functions = append(u.Functions, text)
		fmt.Fprintf(&sql, "select %s;\n", text)
	}
	triggers := map[string]bool{}
	for _, f := range functions {
		if f.trigger {
			triggers[functionKey(pgx.Identifier{f.schema, f.name})] = true
		}
		if f.trigger || source.names(f.name) {
			call(pgx.Identifier{f.schema, f.name}, f.args)
		}
	}
	for _, f := range source.Functions {
		if len(f.Name) > 0 && (source.names(f.Name[len(f.Name)-1]) || triggers[functionKey(f.Name)]) {
			call(f.Name, len(f.Arguments))
		}
	}
	reading, err := pgmigrate.RelationsRead(ctx, conn, sql.String())
	if err != nil {
		return releaseUse{}, fmt.Errorf("resolve what the release's code reaches: %w", err)
	}
	for _, name := range reading.Relations {
		if owner, ok := cat.ownerByName(name); ok {
			u.Reached[owner.Name] = true
		}
		u.Reached[strings.TrimPrefix(name, "public.")] = true
	}
	u.Reasons = append(u.Reasons, reading.Reasons...)
	return u, nil
}

// keptRelation is one existing relation the migration touches and the release uses, which gets a
// holder run and an unheld run.
type keptRelation struct {
	Info relationInfo
}

// selection is the selector's answer for one migration: what it kept, what it left and why.
// Touched is every existing relation the migration touches that a session can hold, the kept ones
// first.
type selection struct {
	Kept    []keptRelation
	Unused  []string
	Created []string
	Touched []relationInfo
	Lines   []string
}

// keptNames is the kept relations by name.
func (s selection) keptNames() map[string]bool {
	names := map[string]bool{}
	for _, k := range s.Kept {
		names[k.Info.Name] = true
	}
	return names
}

// selectRelations keeps each existing relation the migration touches that the release uses. The
// touched set is the typed reader's (its requests, reads, writes and row locks, through views,
// called functions, triggers and foreign keys), the census's CensusTables, and the relations the
// discovery run locked (observed). Keep this potential inventory, not just the narrower RowEffects
// used by the one-table verdict. A relation the migration creates has no old build's holder and
// is never kept; an index, toast table or owned sequence stands for its table.
func selectRelations(statements []pgmigrate.StatementLock, census []pgmigrate.TouchedTable, observed map[string]bool, cat catalog, use releaseUse) selection {
	touched := map[string][]string{}
	created := map[string]bool{}
	outside := map[string]bool{}
	add := func(name, source string) {
		name = strings.TrimPrefix(name, "public.")
		if created[name] {
			return
		}
		owner, ok := cat.ownerByName(name)
		if !ok {
			outside[name] = true
			return
		}
		if !slices.Contains(touched[owner.Name], source) {
			touched[owner.Name] = append(touched[owner.Name], source)
		}
	}
	for _, s := range statements {
		for _, name := range s.CreatedRelations {
			created[strings.TrimPrefix(name, "public.")] = true
		}
		for _, r := range s.Requests {
			if r.Created {
				created[strings.TrimPrefix(r.Relation, "public.")] = true
			}
		}
	}
	for _, s := range statements {
		for _, r := range s.Requests {
			if !r.Created {
				add(r.Relation, "typed reader")
			}
		}
		for _, name := range slices.Concat(s.Reads, s.Writes, s.RowLocks) {
			add(name, "typed reader")
		}
	}
	for _, t := range census {
		source := "census"
		if t.Through != "" {
			source = "census, through a foreign key from " + t.Through
		}
		add(t.Name, source)
	}
	for _, name := range slices.Sorted(maps.Keys(observed)) {
		add(name, "observed lock")
	}
	var s selection
	s.Created = slices.Sorted(maps.Keys(created))
	for _, name := range slices.Sorted(maps.Keys(outside)) {
		s.Lines = append(s.Lines, fmt.Sprintf("not kept %s: no relation of the schema's own before the migration (a system catalog, or one the migration makes)", name))
	}
	var unused []relationInfo
	for _, name := range slices.Sorted(maps.Keys(touched)) {
		info := cat.byName[name]
		sources := strings.Join(touched[name], ", ")
		switch {
		case !info.holdable():
			s.Unused = append(s.Unused, name)
			s.Lines = append(s.Lines, fmt.Sprintf("not kept %s: a %s no session holds (touched: %s)", name, info.kindName(), sources))
		case use.all() || use.Reached[name]:
			s.Kept = append(s.Kept, keptRelation{Info: info})
			s.Touched = append(s.Touched, info)
			why := "the release's code reaches it"
			if !use.Reached[name] {
				why = "the release's reach could not be resolved, so every existing table is kept"
			}
			s.Lines = append(s.Lines, fmt.Sprintf("kept %s: a %s (touched: %s; %s)", name, info.kindName(), sources, why))
		default:
			s.Unused = append(s.Unused, name)
			unused = append(unused, info)
			s.Lines = append(s.Lines, fmt.Sprintf("not kept %s: the release's code does not reach it (touched: %s)", name, sources))
		}
	}
	s.Touched = append(s.Touched, unused...)
	for _, name := range s.Created {
		s.Lines = append(s.Lines, fmt.Sprintf("not kept %s: the migration creates it, so no old build holds it", name))
	}
	return s
}
