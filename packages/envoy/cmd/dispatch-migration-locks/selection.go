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

type releaseSource struct {
	GoFiles, SQLFiles       int
	Migrations              int
	Words                   map[string]bool
	Texts                   []string
	Dynamic                 []string
	Functions               []pgmigrate.FunctionChange
	UnreadableFunctionFiles []string
}

func testSupportDir(dir string) bool {
	for element := range strings.SplitSeq(dir, "/") {
		if strings.HasPrefix(element, "test") || strings.HasSuffix(element, "test") {
			return true
		}
	}
	return false
}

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

func (s *releaseSource) add(text string) {
	addWords(s.Words, text)
	s.Texts = append(s.Texts, text)
}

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

func (s *releaseSource) addConstant(files *token.FileSet, at token.Pos, text string) {
	s.add(text)
	if dynamicRelation(text, false) {
		s.dynamic(files, at, text)
	}
}

func (s *releaseSource) dynamic(files *token.FileSet, at token.Pos, prefix string) {
	tail := strings.Join(strings.Fields(prefix), " ")
	if len(tail) > 80 {
		tail = "..." + tail[len(tail)-80:]
	}
	s.unresolved(fmt.Sprintf("%s: SQL builds a relation's name at run time after %q", files.Position(at), tail))
}

func (s *releaseSource) unresolvedConstant(files *token.FileSet, at token.Pos) {
	s.unresolved(fmt.Sprintf("%s: a constant string expression has more values than the reader lists (%d, or %d constant names deep), so a relation it names cannot be resolved",
		files.Position(at), maxFoldedValues, maxFoldedNames))
}

func (s *releaseSource) unresolved(reason string) {
	if !slices.Contains(s.Dynamic, reason) {
		s.Dynamic = append(s.Dynamic, reason)
	}
}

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

type foldedConstant struct {
	value ast.Expr
	dir   string
	file  *ast.File
}

type folder struct {
	local   map[string]map[string][]foldedConstant
	bound   map[*ast.Object][]foldedConstant
	imports map[*ast.File]map[string]string
	dir     string
	file    *ast.File
}

const (
	maxFoldedValues = 64
	maxFoldedNames  = 32
)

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

type formatHole struct {
	argument  int
	prefix    string
	continues bool
}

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

var relationKeywords = map[string]bool{"from": true, "join": true, "into": true, "update": true, "table": true, "only": true, "truncate": true, "using": true}

var sqlVerbs = []string{"select", "insert", "update", "delete", "merge", "truncate", "lock", "copy", "alter", "with"}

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

func sqlName(t *pg_query.ScanToken) bool {
	return t.GetToken() == pg_query.Token_IDENT || t.GetKeywordKind() != pg_query.KeywordKind_NO_KEYWORD
}

func wordByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '$'
}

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

func plainName(name string) bool {
	for i := range len(name) {
		c := name[i]
		if !(c >= 'a' && c <= 'z' || c == '_' || i > 0 && (c >= '0' && c <= '9' || c == '$')) {
			return false
		}
	}
	return name != ""
}

func (s releaseSource) names(name string) bool {
	if plainName(name) {
		return s.Words[name]
	}
	quoted := pgx.Identifier{name}.Sanitize()
	return slices.ContainsFunc(s.Texts, func(text string) bool { return strings.Contains(text, quoted) })
}

type releaseUse struct {
	Named     []string
	Functions []string
	Reached   map[string]bool
	Reasons   []string
}

func (u releaseUse) all() bool { return len(u.Reasons) > 0 }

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

type keptRelation struct {
	Info relationInfo
}

type selection struct {
	Kept    []keptRelation
	Unused  []string
	Created []string
	Touched []relationInfo
	Lines   []string
}

func (s selection) keptNames() map[string]bool {
	names := map[string]bool{}
	for _, k := range s.Kept {
		names[k.Info.Name] = true
	}
	return names
}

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
