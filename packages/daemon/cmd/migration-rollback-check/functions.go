//go:build cgo

package main

import (
	"archive/tar"
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"path"
	"slices"
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

// PostgreSQL analyzes the queries of a PL/pgSQL or SQL function body when it runs them, and keeps no
// analysis past a change of a table that they read, so a new column can change what a name that the
// body writes without a table name reads. Views, defaults, constraints and SQL-standard bodies (BEGIN
// ATOMIC, RETURN) hold queries that PostgreSQL resolved when it created them, and a new column does
// not change those.

// schemaFunction is a function or procedure of the schema after the migrations the check has read.
type schemaFunction struct {
	// schema, routine and args are the identity by which PostgreSQL matches the function: its schema,
	// its name, and the types of its input arguments. resolved says the check read each of them; a
	// %TYPE argument names the type of a column, which it does not read.
	schema, routine string
	args            []string
	resolved        bool
	// name is the function's name, after its schema where that is not public, with its argument types.
	name string
	// variables holds the names the body can read as a parameter or a PL/pgSQL variable, and
	// columnFirst says that a column of a name comes before a parameter of that name, as in an SQL
	// function.
	variables   map[string]bool
	columnFirst bool
	// queries are the SQL statements and expressions the body runs.
	queries []*pgquery.Node
	// unread says why the check cannot read the body, or is "".
	unread string
	// labels holds the labels of a PL/pgSQL body's blocks and loops, which can qualify its variables.
	labels map[string]bool
	// wayBack is the name of the previous release's migration whose way back creates the function
	// again, or "" for a function of the schema.
	wayBack string
}

func (f *schemaFunction) key() string {
	return f.schema + "." + f.routine + "(" + strings.Join(f.args, ", ") + ")"
}

// catalog holds the functions of the schema by identity. A function whose identity the check cannot
// read, or that a DROP, RENAME or SET SCHEMA can name without the check telling which function it
// names, stays under a key that no statement names, so that its body stays read.
type catalog struct {
	functions map[string]*schemaFunction
	lost      int
}

// put adds a function, in place of any function of its identity.
func (c *catalog) put(f *schemaFunction) {
	f.name = f.routine + "(" + strings.Join(f.args, ", ") + ")"
	if f.schema != "public" {
		f.name = f.schema + "." + f.name
	}
	if !f.resolved {
		c.lost++
		c.functions[fmt.Sprintf("?%d %s", c.lost, f.name)] = f
		return
	}
	c.functions[f.key()] = f
}

// named returns the keys of the functions that a DROP, RENAME or SET SCHEMA of object can name, and
// whether it names exactly one of them: the one of its schema, name and argument types, or, where it
// names no argument types, the one function of its name in its schema. A name without a schema is in
// public, the schema that the migrations' search path finds first.
func (c *catalog) named(object *pgquery.ObjectWithArgs) ([]string, bool) {
	schema, routine := qualifiedName(object.GetObjname())
	if !object.GetArgsUnspecified() {
		target := &schemaFunction{schema: schema, routine: routine, resolved: true}
		for _, argument := range object.GetObjargs() {
			name, ok := typeName(argument.GetTypeName())
			target.args = append(target.args, name)
			target.resolved = target.resolved && ok
		}
		if _, ok := c.functions[target.key()]; ok && target.resolved {
			return []string{target.key()}, true
		}
	}
	var keys []string
	for key, f := range c.functions {
		if f.schema == schema && f.routine == routine {
			keys = append(keys, key)
		}
	}
	return keys, object.GetArgsUnspecified() && len(keys) == 1
}

// move gives the function under key a new schema and name. Where the check cannot tell which function
// a statement names, it keeps each one it can name, under a key that no statement names.
func (c *catalog) move(keys []string, one bool, schema, routine string) {
	for _, key := range keys {
		f := c.functions[key]
		delete(c.functions, key)
		if one {
			f.schema, f.routine = cmp.Or(schema, f.schema), cmp.Or(routine, f.routine)
		} else {
			f.resolved = false
		}
		c.put(f)
	}
}

// addedName is a column name that the candidate's migrations give a table, with the first of them
// after which the table has it: a column they add, or the new name of a column they rename.
type addedName struct {
	migration int
	column    column
}

// tableColumn is a column name of a table, by the identity of the table, which a rename keeps.
type tableColumn struct {
	table int
	name  string
}

// columnCatalog holds the tables of the schema by name, each under an identity that a rename keeps,
// and the names of their columns. A table that a statement names before the check has read its CREATE
// TABLE gets an identity without columns. A temporary table is held under pg_temp, where PostgreSQL
// creates it, so it does not take the name of a table in another schema.
type columnCatalog struct {
	tables  map[relation]int
	columns map[tableColumn]bool
	next    int
}

func (c *columnCatalog) table(r relation) int {
	if id, ok := c.tables[r]; ok {
		return id
	}
	c.next++
	c.tables[r] = c.next
	return c.next
}

// move gives the table of name from the name to.
func (c *columnCatalog) move(from, to relation) {
	id := c.table(from)
	delete(c.tables, from)
	c.tables[to] = id
}

// read applies a migration's CREATE TABLE, ADD COLUMN, DROP COLUMN, RENAME, SET SCHEMA and DROP TABLE
// statements to the catalog, and returns the identities of the tables it creates. A CREATE TABLE IF
// NOT EXISTS of a table that the catalog holds changes nothing, as in PostgreSQL. The check cannot tell
// whether a table that the catalog does not hold exists, so the identity of a table that CREATE TABLE
// IF NOT EXISTS creates is not returned, and its columns count as new.
func (c *columnCatalog) read(tree *pgquery.ParseResult) []int {
	var created []int
	for _, statement := range tree.GetStmts() {
		stmt := statement.GetStmt()
		create, alter, rename, move, drop := stmt.GetCreateStmt(), stmt.GetAlterTableStmt(), stmt.GetRenameStmt(), stmt.GetAlterObjectSchemaStmt(), stmt.GetDropStmt()
		switch {
		case create != nil:
			r := tableOf(create.GetRelation())
			if create.GetRelation().GetRelpersistence() == "t" {
				r.schema = "pg_temp"
			}
			if _, ok := c.tables[r]; ok && create.GetIfNotExists() {
				break
			}
			c.next++
			c.tables[r] = c.next
			if !create.GetIfNotExists() {
				created = append(created, c.next)
			}
			for _, element := range create.GetTableElts() {
				if def := element.GetColumnDef(); def != nil {
					c.columns[tableColumn{c.next, def.GetColname()}] = true
				}
			}
		case alter != nil && alter.GetObjtype() != pgquery.ObjectType_OBJECT_TYPE:
			id := c.table(tableOf(alter.GetRelation()))
			for _, command := range alter.GetCmds() {
				cmd := command.GetAlterTableCmd()
				switch def := cmd.GetDef().GetColumnDef(); {
				case cmd.GetSubtype() == pgquery.AlterTableType_AT_AddColumn && def != nil:
					if !(tester19465("F13") && cmd.GetMissingOk()) {
						c.columns[tableColumn{id, def.GetColname()}] = true
					}
				case cmd.GetSubtype() == pgquery.AlterTableType_AT_DropColumn:
					if !tester19465("F14") {
						delete(c.columns, tableColumn{id, cmd.GetName()})
					}
				}
			}
		case rename != nil && rename.GetRenameType() == pgquery.ObjectType_OBJECT_COLUMN:
			id := c.table(tableOf(rename.GetRelation()))
			if !tester19465("F10") {
				delete(c.columns, tableColumn{id, rename.GetSubname()})
			}
			if !tester19465("F11") {
				c.columns[tableColumn{id, rename.GetNewname()}] = true
			}
		case rename != nil && (rename.GetRenameType() == pgquery.ObjectType_OBJECT_TABLE || rename.GetRenameType() == pgquery.ObjectType_OBJECT_FOREIGN_TABLE):
			from := tableOf(rename.GetRelation())
			c.move(from, relation{schema: from.schema, table: rename.GetNewname()})
		case move != nil && (move.GetObjectType() == pgquery.ObjectType_OBJECT_TABLE || move.GetObjectType() == pgquery.ObjectType_OBJECT_FOREIGN_TABLE) && !tester19465("F12"):
			from := tableOf(move.GetRelation())
			c.move(from, relation{schema: move.GetNewschema(), table: from.table})
		case drop != nil && drop.GetRemoveType() == pgquery.ObjectType_OBJECT_TABLE:
			for _, object := range drop.GetObjects() {
				schema, table := qualifiedName(object.GetList().GetItems())
				delete(c.tables, relation{schema: schema, table: table})
			}
		}
	}
	return created
}

// added returns the columns of the catalog that base lacks, under their tables' names now. A table
// that created holds counts only under a name that a table had in before, by the columns that table
// lacked: a function that reads the name then reads the new table.
func (c *columnCatalog) added(base map[tableColumn]bool, before map[relation]int, created map[int]bool) map[tableColumn]column {
	names := map[int]relation{}
	for r, id := range c.tables {
		names[id] = r
	}
	added := map[tableColumn]column{}
	for key := range c.columns {
		r, ok := names[key.table]
		if !ok || base[key] {
			continue
		}
		if created[key.table] {
			if was, named := before[r]; !named || base[tableColumn{was, key.name}] {
				continue
			}
		}
		added[key] = column{relation: r, name: key.name}
	}
	return added
}

// functionNameChanges returns, for each candidate migration in sqls, in version order, with its path in
// paths, the refusals of the column names that it or an earlier candidate migration gives a table that
// a function of the schema after it writes without a table name where PostgreSQL then reads them
// differently. PostgreSQL commits each migration on its own, so a previous release can run a function
// between two of them. The schema's functions are those that the previous release's migrations create
// and do not drop, as the candidate's migrations through that one then change them. A column name is
// one that a table has after that migration, under the table's name then, and not after the previous
// release's migrations. A table that the candidate's migrations create counts only under the name of a
// table of the previous release, which a DROP, RENAME or SET SCHEMA of that table frees, by the columns
// that table lacked; a CREATE TABLE IF NOT EXISTS does not count as creating the table. A refusal comes
// once, in the first migration after which the schema holds both the column and the function's body.
func functionNameChanges(previous string, paths, sqls []string) ([][]columnChange, error) {
	parsed := make([]*pgquery.ParseResult, len(sqls))
	adds := false
	for i, sql := range sqls {
		tree, err := pgquery.Parse(sql)
		if err != nil {
			// The migration's own classification refuses a migration that does not parse.
			continue
		}
		parsed[i] = tree
		for _, statement := range tree.GetStmts() {
			// A CREATE TABLE can give a name that a function reads to a table with other columns.
			adds = adds || len(addedNames(statement.GetStmt())) > 0 || statement.GetStmt().GetCreateStmt() != nil
		}
	}
	changes := make([][]columnChange, len(sqls))
	if !adds || tester19465("OFF") {
		return changes, nil
	}
	files, err := previousMigrations(previous)
	if err != nil {
		return nil, fmt.Errorf("read the previous release's migrations at %s: %w", previous, err)
	}
	functions := &catalog{functions: map[string]*schemaFunction{}}
	tables := &columnCatalog{tables: map[relation]int{}, columns: map[tableColumn]bool{}}
	// A previous release's daemon runs the way back of its own migrations with the candidate's columns in
	// place, so each function that a way back creates again counts too, under that way back.
	var backs []*schemaFunction
	for _, name := range migrationOrder(slices.Collect(maps.Keys(files))) {
		tree, err := pgquery.Parse(files[name])
		if err != nil {
			if tester19465("F15") {
				continue
			}
			return nil, fmt.Errorf("parse the previous release's migration %s: %w", name, err)
		}
		functions.read(tree, files[name])
		tables.read(tree)
		back := wayBackOf(files[name])
		if back == "" {
			continue
		}
		tree, err = pgquery.Parse(back)
		if err != nil {
			if lower := strings.ToLower(back); strings.Contains(lower, "function") || strings.Contains(lower, "procedure") {
				return nil, fmt.Errorf("parse the way back of the previous release's migration %s: %w", name, err)
			}
			continue
		}
		again := &catalog{functions: map[string]*schemaFunction{}}
		again.read(tree, back)
		for _, key := range slices.Sorted(maps.Keys(again.functions)) {
			f := again.functions[key]
			f.wayBack = path.Base(name)
			backs = append(backs, f)
		}
	}
	base, before := maps.Clone(tables.columns), maps.Clone(tables.tables)
	if tester19465("BASE0") {
		base = map[tableColumn]bool{}
	}
	type pair struct {
		function *schemaFunction
		column   column
	}
	refused := map[pair]bool{}
	first := map[tableColumn]int{}
	created := map[int]bool{}
	for i, tree := range parsed {
		if tree != nil {
			functions.read(tree, sqls[i])
			for _, id := range tables.read(tree) {
				created[id] = true
			}
		}
		added := tables.added(base, before, created)
		var columns []addedName
		for _, key := range slices.SortedFunc(maps.Keys(added), func(a, b tableColumn) int { return strings.Compare(added[a].String(), added[b].String()) }) {
			if _, ok := first[key]; !ok {
				first[key] = i
			}
			columns = append(columns, addedName{migration: first[key], column: added[key]})
		}
		live := make([]*schemaFunction, 0, len(functions.functions))
		for _, key := range slices.Sorted(maps.Keys(functions.functions)) {
			live = append(live, functions.functions[key])
		}
		for _, a := range columns {
			by := ""
			if a.migration != i {
				by = paths[a.migration]
			}
			for _, f := range slices.Concat(live, backs) {
				if refused[pair{f, a.column}] {
					continue
				}
				if change, ok := f.change(a.column, by); ok {
					refused[pair{f, a.column}] = true
					changes[i] = append(changes[i], change)
				}
			}
		}
	}
	return changes, nil
}

// wayBackOf returns the way back of a migration: the last paragraph of the comment lines that start its
// text, without the comment marks, where that paragraph's last line ends with ";". It returns "" for a
// migration without a way back. It reads a header as wayBackOf in the store's migrations package does.
func wayBackOf(sql string) string {
	var paragraph []string
	for line := range strings.SplitSeq(sql, "\n") {
		comment, isComment := strings.CutPrefix(line, "--")
		if !isComment {
			break
		}
		if strings.TrimSpace(comment) == "" {
			paragraph = paragraph[:0]
			continue
		}
		paragraph = append(paragraph, strings.TrimPrefix(comment, " "))
	}
	if len(paragraph) == 0 || !strings.HasSuffix(strings.TrimSpace(paragraph[len(paragraph)-1]), ";") {
		return ""
	}
	return strings.Join(paragraph, "\n")
}

// addedNames returns the columns that a statement adds to a table or renames to a new name.
func addedNames(stmt *pgquery.Node) []column {
	var names []column
	if alter := stmt.GetAlterTableStmt(); alter != nil && alter.GetObjtype() != pgquery.ObjectType_OBJECT_TYPE {
		for _, command := range alter.GetCmds() {
			cmd := command.GetAlterTableCmd()
			if def := cmd.GetDef().GetColumnDef(); cmd.GetSubtype() == pgquery.AlterTableType_AT_AddColumn && def != nil {
				names = append(names, column{relation: tableOf(alter.GetRelation()), name: def.GetColname()})
			}
		}
	}
	if rename := stmt.GetRenameStmt(); rename != nil && rename.GetRenameType() == pgquery.ObjectType_OBJECT_COLUMN {
		names = append(names, column{relation: tableOf(rename.GetRelation()), name: rename.GetNewname()})
	}
	return names
}

// previousMigrations returns the text of each migration file of the release at ref, by its path.
func previousMigrations(ref string) (map[string]string, error) {
	const dir = daemon + "/internal/store/migrations"
	files := map[string]string{}
	listed, err := git("ls-tree", "-z", "--name-only", ref, "--", dir+"/")
	if err != nil || len(listed) == 0 {
		return files, err
	}
	archive, err := git("archive", "--format=tar", ref, dir)
	if err != nil {
		return nil, err
	}
	reader := tar.NewReader(bytes.NewReader(archive))
	for {
		file, err := reader.Next()
		if err == io.EOF {
			return files, nil
		}
		if err != nil {
			return nil, err
		}
		if file.Typeflag != tar.TypeReg || path.Dir(file.Name) != dir || !strings.HasSuffix(file.Name, ".up.sql") {
			continue
		}
		content, err := io.ReadAll(reader)
		if err != nil {
			return nil, err
		}
		files[file.Name] = string(content)
	}
}

// read applies a migration's CREATE FUNCTION and CREATE PROCEDURE statements, its DROP, RENAME and SET
// SCHEMA of a function, procedure or routine, and its RENAME and DROP CASCADE of a schema to the
// catalog. A DROP that the check cannot match to one function drops none.
func (c *catalog) read(tree *pgquery.ParseResult, sql string) {
	routine := func(kind pgquery.ObjectType) bool {
		return kind == pgquery.ObjectType_OBJECT_FUNCTION || kind == pgquery.ObjectType_OBJECT_PROCEDURE || kind == pgquery.ObjectType_OBJECT_ROUTINE
	}
	inSchema := func(schema string) []string {
		var keys []string
		for key, f := range c.functions {
			if f.schema == schema {
				keys = append(keys, key)
			}
		}
		return keys
	}
	for _, statement := range tree.GetStmts() {
		stmt := statement.GetStmt()
		drop, rename, move := stmt.GetDropStmt(), stmt.GetRenameStmt(), stmt.GetAlterObjectSchemaStmt()
		switch {
		case stmt.GetCreateFunctionStmt() != nil:
			c.put(readFunction(stmt.GetCreateFunctionStmt(), statementText(sql, statement)))
		case drop != nil && routine(drop.GetRemoveType()):
			for _, object := range drop.GetObjects() {
				if keys, one := c.named(object.GetObjectWithArgs()); one {
					delete(c.functions, keys[0])
				}
			}
		case drop != nil && drop.GetRemoveType() == pgquery.ObjectType_OBJECT_SCHEMA && drop.GetBehavior() == pgquery.DropBehavior_DROP_CASCADE:
			for _, object := range drop.GetObjects() {
				for _, key := range inSchema(object.GetString_().GetSval()) {
					delete(c.functions, key)
				}
			}
		case rename != nil && routine(rename.GetRenameType()):
			keys, one := c.named(rename.GetObject().GetObjectWithArgs())
			c.move(keys, one, "", rename.GetNewname())
		case rename != nil && rename.GetRenameType() == pgquery.ObjectType_OBJECT_SCHEMA:
			for _, key := range inSchema(rename.GetSubname()) {
				f := c.functions[key]
				delete(c.functions, key)
				f.schema = rename.GetNewname()
				c.put(f)
			}
		case move != nil && routine(move.GetObjectType()):
			keys, one := c.named(move.GetObject().GetObjectWithArgs())
			c.move(keys, one, move.GetNewschema(), "")
		}
	}
}

func readFunction(create *pgquery.CreateFunctionStmt, text string) *schemaFunction {
	f := &schemaFunction{resolved: true, variables: map[string]bool{}, labels: map[string]bool{}}
	f.schema, f.routine = qualifiedName(create.GetFuncname())
	parameters := map[string]bool{}
	for _, node := range create.GetParameters() {
		parameter := node.GetFunctionParameter()
		switch parameter.GetMode() {
		case pgquery.FunctionParameterMode_FUNC_PARAM_OUT, pgquery.FunctionParameterMode_FUNC_PARAM_TABLE:
			continue
		}
		name, ok := typeName(parameter.GetArgType())
		f.args = append(f.args, name)
		f.resolved = f.resolved && ok
		if parameter.GetName() != "" {
			parameters[parameter.GetName()] = true
		}
	}
	var language string
	var body []string
	for _, option := range create.GetOptions() {
		def := option.GetDefElem()
		switch def.GetDefname() {
		case "language":
			language = strings.ToLower(def.GetArg().GetString_().GetSval())
		case "as":
			for _, item := range def.GetArg().GetList().GetItems() {
				body = append(body, item.GetString_().GetSval())
			}
		}
	}
	switch {
	case create.GetSqlBody() != nil:
		// PostgreSQL resolved an SQL-standard body's names when it created the function, but not the
		// SQL that an EXECUTE or a DO block in it runs.
		f.unread = dynamic(create.GetSqlBody())
	case language == "sql" && len(body) == 1:
		// An SQL function reads its input parameters by name, and a column of the same name comes first.
		f.variables, f.columnFirst = parameters, true
		tree, err := pgquery.Parse(body[0])
		if err != nil {
			f.unread = unparsed
			break
		}
		for _, statement := range tree.GetStmts() {
			if why := dynamic(statement.GetStmt()); why != "" {
				f.queries, f.unread = nil, why
				break
			}
			f.queries = append(f.queries, statement.GetStmt())
		}
	case language == "plpgsql" && len(body) == 1:
		f.readPlpgsql(text)
	default:
		f.unread = "it is in language " + language
	}
	return f
}

// unparsed is why the check cannot read a body that it cannot parse.
const unparsed = "its body does not parse"

// dynamic returns why the check cannot read what a statement runs, when it runs an EXECUTE of a
// prepared statement or a DO block, whose SQL PostgreSQL reads only when it runs it, or "".
func dynamic(stmt *pgquery.Node) string {
	why := ""
	walkSQL(stmt.ProtoReflect(), func(message protoreflect.ProtoMessage) {
		if why != "" {
			return
		}
		switch message.(type) {
		case *pgquery.ExecuteStmt:
			why = "its body runs EXECUTE"
		case *pgquery.DoStmt:
			why = "its body runs a DO block"
		}
	})
	return why
}

// readPlpgsql reads a PL/pgSQL function's variables, its parameters among them, and the SQL of each
// statement and expression of its body.
func (f *schemaFunction) readPlpgsql(text string) {
	output, err := pgquery.ParsePlPgSqlToJSON(text)
	var tree any
	if err == nil {
		err = json.Unmarshal([]byte(output), &tree)
	}
	if err != nil {
		if !tester19465("F18") {
			f.unread = unparsed
		}
		return
	}
	execute := false
	unread := ""
	var visit func(node any)
	visit = func(node any) {
		switch value := node.(type) {
		case []any:
			for _, item := range value {
				visit(item)
			}
		case map[string]any:
			for key, item := range value {
				// A block's or a loop's label qualifies its variables. An EXIT or CONTINUE names a
				// label that a block or loop has.
				if statement, ok := item.(map[string]any); ok && strings.HasPrefix(key, "PLpgSQL_stmt_") {
					if label, ok := statement["label"].(string); ok {
						f.labels[label] = true
					}
				}
				switch key {
				case "PLpgSQL_var", "PLpgSQL_rec", "PLpgSQL_row":
					if datum, ok := item.(map[string]any); ok {
						if name, ok := datum["refname"].(string); ok {
							f.variables[name] = true
						}
					}
				case "PLpgSQL_stmt_dynexecute", "PLpgSQL_stmt_dynfors":
					if key == "PLpgSQL_stmt_dynfors" || !tester19465("F17") {
						execute = true
					}
				case "dynquery":
					execute = execute || item != nil
				case "PLpgSQL_expr":
					if expr, ok := item.(map[string]any); ok {
						if why := f.readExpression(expr); why != "" && unread == "" {
							unread = why
						}
					}
				}
				visit(item)
			}
		}
	}
	visit(tree)
	switch {
	case execute:
		f.queries, f.unread = nil, "its body runs EXECUTE"
	case unread != "":
		f.queries, f.unread = nil, unread
	}
}

// readExpression adds the SQL of a PL/pgSQL expression to the function's queries, as PostgreSQL runs
// it: a statement, an expression it selects, or an assignment. It returns why the check cannot read
// the SQL, or "": an expression without its text or its parse mode is one it cannot read.
func (f *schemaFunction) readExpression(expr map[string]any) string {
	query, ok := expr["query"].(string)
	mode, known := expr["parseMode"].(float64)
	if !ok || !known {
		return unparsed
	}
	var sql string
	switch mode {
	case 0: // RAW_PARSE_DEFAULT: a statement
		sql = query
	case 1: // RAW_PARSE_TYPE_NAME
		return ""
	case 2: // RAW_PARSE_PLPGSQL_EXPR
		sql = "SELECT " + query
	case 3, 4, 5: // RAW_PARSE_PLPGSQL_ASSIGN1 to 3: target := expression
		return f.readAssignment(query)
	default:
		return unparsed
	}
	tree, err := pgquery.Parse(sql)
	if err != nil {
		return unparsed
	}
	for _, statement := range tree.GetStmts() {
		if why := dynamic(statement.GetStmt()); why != "" {
			return why
		}
		f.queries = append(f.queries, statement.GetStmt())
	}
	return ""
}

// readAssignment adds the SQL of a PL/pgSQL assignment to the function's queries: the subscripts of
// its target and its value. PostgreSQL parses the target as it parses the target of an UPDATE's SET,
// so the check reads the assignment as one, split at the first := or = before which the text is such
// a target. It returns why the check cannot read the SQL, or "".
func (f *schemaFunction) readAssignment(query string) string {
	only := -1
	if tester19465("F03") {
		if only = strings.Index(query, ":="); only < 0 {
			only = strings.Index(query, "=")
		}
	}
	for i := range len(query) {
		if only >= 0 && i != only {
			continue
		}
		width := 0
		switch {
		case strings.HasPrefix(query[i:], ":="):
			width = 2
		case query[i] == '=' && !tester19465("F02"):
			width = 1
		default:
			continue
		}
		tree, err := pgquery.Parse("UPDATE plpgsql_assignment SET " + query[:i] + " = " + query[i+width:])
		if err != nil || len(tree.GetStmts()) != 1 {
			continue
		}
		update := tree.GetStmts()[0].GetStmt().GetUpdateStmt()
		if update == nil || len(update.GetTargetList()) != 1 || update.GetWhereClause() != nil || len(update.GetFromClause()) > 0 || len(update.GetReturningList()) > 0 {
			continue
		}
		target := update.GetTargetList()[0].GetResTarget()
		parts := append(slices.Clone(target.GetIndirection()), target.GetVal())
		if tester19465("F01") {
			parts = slices.Clone(target.GetIndirection())
		}
		for _, part := range parts {
			if why := dynamic(part); why != "" {
				return why
			}
		}
		f.queries = append(f.queries, parts...)
		return ""
	}
	return unparsed
}

// change returns the refusal of column c when the function writes its name without a table name where
// PostgreSQL then reads it differently, or where the check cannot tell whether it does, or when the
// check cannot read the function's body. by is the path of the earlier migration that gives a table the
// column, where the migration at hand creates or replaces the function, or "" where the migration at
// hand gives the column.
func (f *schemaFunction) change(c column, by string) (columnChange, bool) {
	// A way back does not change with the candidate's migrations. The candidate cannot change a previous
	// release's way back either, so a record can accept each refusal of a function that it creates.
	name, finding := f.name, "FUNCTION "+f.name
	if f.wayBack != "" {
		name, finding, by = fmt.Sprintf("%s, which the way back of %s creates again,", f.name, f.wayBack), fmt.Sprintf("FUNCTION %s WAY BACK %s", f.name, f.wayBack), ""
	}
	if f.unread != "" {
		risk := fmt.Sprintf("adds %s, and the rollback check cannot read whether function %s writes that name without a table name, since %s", c, name, f.unread)
		if by != "" {
			risk = fmt.Sprintf("creates or replaces function %s, and the rollback check cannot read whether it writes the name of %s, a column that %s adds, without a table name, since %s", f.name, c, by, f.unread)
		}
		return columnChange{column: c, risk: risk, finding: fmt.Sprintf("%s UNREAD FOR %s", finding, c)}, true
	}
	result := bindingStable
	// The function's name, a block's or a loop's label or a variable can qualify a parameter or a variable.
	routine := f.routine
	if tester19465("F05") {
		routine = f.name
	}
	qualifiers := map[string]bool{routine: true}
	maps.Copy(qualifiers, f.variables)
	if !tester19465("F04") {
		maps.Copy(qualifiers, f.labels)
	}
	for _, query := range f.queries {
		use := &nameUse{table: c.relation, name: c.name, variable: f.variables[c.name], columnFirst: f.columnFirst, qualifiers: qualifiers}
		use.statement(query, nil, nil)
		if result = max(result, use.result); result == bindingChanged {
			break
		}
	}
	writes, reads := fmt.Sprintf("adds %s, a name that function %s writes without a table name", c, name), "the new column"
	if by != "" {
		writes, reads = fmt.Sprintf("creates or replaces function %s, which writes the name of %s, a column that %s adds, without a table name", f.name, c, by), "that column"
	}
	switch {
	case result == bindingChanged && f.wayBack != "":
		return columnChange{column: c, risk: fmt.Sprintf("%s in a query that reads %s.%s, so the function reads the new column or fails on an ambiguous name once an operator runs that way back",
			writes, c.schema, c.table), finding: fmt.Sprintf("%s FOR %s", finding, c)}, true
	case result == bindingChanged:
		return columnChange{column: c, risk: fmt.Sprintf("%s in a query that reads %s.%s, so the function reads %s or fails on an ambiguous name, and no record can accept it",
			writes, c.schema, c.table, reads)}, true
	case result == bindingUnresolved:
		return columnChange{column: c, risk: fmt.Sprintf("%s in a query inside one that reads %s.%s, where the rollback check cannot tell whether a nearer FROM item has a column of that name",
			writes, c.schema, c.table), finding: fmt.Sprintf("%s UNRESOLVED FOR %s", finding, c)}, true
	}
	return columnChange{}, false
}

// binding is what a query does with a name that it writes without a table name once a table has a
// column of that name.
type binding int

const (
	bindingStable binding = iota
	// bindingUnresolved: the name is in a query level inside one that can see the table, below a
	// level with a FROM item that can have a column of that name, which the check does not know.
	bindingUnresolved
	// bindingChanged: PostgreSQL reads the new column there, or fails on an ambiguous name.
	bindingChanged
)

// frame is a query level as a name written in one place of it sees the level. reads says that a FROM
// item it sees there holds each column of the table, a new one too, and items that it sees a FROM item
// there. names maps the name of each FROM item it sees there to whether that item holds each column of
// the table. outer is the level around it.
type frame struct {
	outer *frame
	reads bool
	items bool
	names map[string]bool
}

// withScope holds the names of the WITH queries that a query can read, each with whether its result
// holds each column of the table, inside the scope around them.
type withScope struct {
	outer *withScope
	names map[string]bool
}

func (s *withScope) lookup(name string) (reads, found bool) {
	for ; s != nil; s = s.outer {
		if reads, found := s.names[name]; found {
			return reads, true
		}
	}
	return false, false
}

// nameUse finds where a query writes a name without a table name that PostgreSQL reads differently
// once a table has a column of that name. PostgreSQL looks for a column of that name first among the
// FROM items that the place of the name sees in its own query level, then in each level around it, and
// only then at a parameter or PL/pgSQL variable of that name. A column of the table that the place sees
// in its own level then comes first or makes the name ambiguous. One that it sees only in a level
// around it does so where no level between has a FROM item, or where the name is a PL/pgSQL variable,
// which a column of a level between would already make ambiguous; elsewhere a FROM item of a level
// between can have a column of that name.
type nameUse struct {
	table    relation
	name     string
	variable bool
	// columnFirst says that a column of a level between comes before a parameter of the name, as in an
	// SQL function.
	columnFirst bool
	// qualifiers holds the names that can qualify a parameter or variable of the function: its name,
	// a PL/pgSQL block's or loop's label, or a variable of a row type.
	qualifiers map[string]bool
	result     binding
}

// ref reads a column reference that frame f sees. A name qualified by a name of qualifiers reads the
// new column of a FROM item of that name, which PostgreSQL looks for first in the nearest level that
// has one; the function then reads the column, or fails on an ambiguous name.
func (use *nameUse) ref(ref *pgquery.ColumnRef, f *frame) {
	fields := ref.GetFields()
	if f == nil {
		return
	}
	if len(fields) == 2 && fields[1].GetString_().GetSval() == use.name && use.qualifiers[fields[0].GetString_().GetSval()] {
		for level := f; level != nil; level = level.outer {
			if reads, found := level.names[fields[0].GetString_().GetSval()]; found {
				if reads {
					use.result = bindingChanged
				}
				if !reads && tester19465("F07") {
					continue
				}
				return
			}
			if tester19465("F06") {
				return
			}
		}
		return
	}
	if len(fields) != 1 || fields[0].GetString_().GetSval() != use.name {
		return
	}
	if f.reads {
		use.result = bindingChanged
		return
	}
	between := f.items
	for outer := f.outer; outer != nil; outer = outer.outer {
		if outer.reads {
			if !between || use.variable && !use.columnFirst {
				use.result = bindingChanged
			} else {
				use.result = max(use.result, bindingUnresolved)
			}
			return
		}
		between = between || outer.items
	}
}

// statement visits a statement whose query level is inside frame outer and that can read the WITH
// queries of scope, and reports whether its result, the columns of a SELECT or a RETURNING list, holds
// each column of the table.
func (use *nameUse) statement(node *pgquery.Node, outer *frame, scope *withScope) bool {
	switch {
	case node.GetSelectStmt() != nil:
		return use.selectStmt(node.GetSelectStmt(), outer, scope)
	case node.GetInsertStmt() != nil:
		return use.insertStmt(node.GetInsertStmt(), outer, scope)
	case node.GetUpdateStmt() != nil:
		return use.updateStmt(node.GetUpdateStmt(), outer, scope)
	case node.GetDeleteStmt() != nil:
		return use.deleteStmt(node.GetDeleteStmt(), outer, scope)
	case node.GetMergeStmt() != nil:
		return use.mergeStmt(node.GetMergeStmt(), outer, scope)
	}
	use.expr(node.ProtoReflect(), outer, scope)
	return false
}

// expr visits a message that frame f sees: each name in it that it writes without a table name, and
// each statement in it, as a query level inside f.
func (use *nameUse) expr(message protoreflect.Message, f *frame, scope *withScope) {
	if use.result == bindingChanged || !message.IsValid() {
		return
	}
	switch node := message.Interface().(type) {
	case *pgquery.ColumnRef:
		use.ref(node, f)
		return
	case *pgquery.SelectStmt:
		use.selectStmt(node, f, scope)
		return
	case *pgquery.InsertStmt:
		use.insertStmt(node, f, scope)
		return
	case *pgquery.UpdateStmt:
		use.updateStmt(node, f, scope)
		return
	case *pgquery.DeleteStmt:
		use.deleteStmt(node, f, scope)
		return
	case *pgquery.MergeStmt:
		use.mergeStmt(node, f, scope)
		return
	}
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Kind() != protoreflect.MessageKind {
			return true
		}
		if field.IsList() {
			list := value.List()
			for i := range list.Len() {
				use.expr(list.Get(i).Message(), f, scope)
			}
		} else {
			use.expr(value.Message(), f, scope)
		}
		return use.result != bindingChanged
	})
}

func (use *nameUse) exprs(nodes []*pgquery.Node, f *frame, scope *withScope) {
	for _, node := range nodes {
		use.expr(node.ProtoReflect(), f, scope)
	}
}

// with visits the WITH clause of a query level inside frame outer, and returns the scope of its names
// inside scope. A WITH query sees the ones before it, or under RECURSIVE each of them, and no FROM item
// of the level that it belongs to.
func (use *nameUse) with(clause *pgquery.WithClause, outer *frame, scope *withScope) *withScope {
	if clause == nil {
		return scope
	}
	inner := &withScope{outer: scope, names: map[string]bool{}}
	queries := clause.GetCtes()
	if !clause.GetRecursive() {
		for _, node := range queries {
			cte := node.GetCommonTableExpr()
			inner.names[cte.GetCtename()] = use.statement(cte.GetCtequery(), &frame{outer: outer}, inner)
		}
		return inner
	}
	for _, node := range queries {
		inner.names[node.GetCommonTableExpr().GetCtename()] = false
	}
	// A recursive WITH query can read itself or a later one, so the names settle when a pass changes none.
	for changed := true; changed; {
		changed = false
		for _, node := range queries {
			cte := node.GetCommonTableExpr()
			if use.statement(cte.GetCtequery(), &frame{outer: outer}, inner) && !inner.names[cte.GetCtename()] {
				inner.names[cte.GetCtename()] = true
				changed = true
			}
		}
	}
	return inner
}

// selectStmt visits a SELECT whose query level is inside frame outer, and reports whether its result
// holds each column of the table.
func (use *nameUse) selectStmt(stmt *pgquery.SelectStmt, outer *frame, scope *withScope) bool {
	if stmt == nil {
		return false
	}
	scope = use.with(stmt.GetWithClause(), outer, scope)
	if stmt.GetLarg() != nil || stmt.GetRarg() != nil {
		// Each side of a UNION, INTERSECT or EXCEPT is a query level of its own, and the result has the
		// names of the first side's columns, which alone its ORDER BY can name.
		reads := use.selectStmt(stmt.GetLarg(), outer, scope)
		use.selectStmt(stmt.GetRarg(), outer, scope)
		use.exprs([]*pgquery.Node{stmt.GetLimitOffset(), stmt.GetLimitCount()}, &frame{outer: outer}, scope)
		return reads
	}
	names := map[string]bool{}
	reads := use.fromList(stmt.GetFromClause(), outer, &frame{outer: outer}, scope, names)
	level := &frame{outer: outer, reads: reads, items: len(stmt.GetFromClause()) > 0, names: names}
	for _, list := range [][]*pgquery.Node{stmt.GetTargetList(), stmt.GetDistinctClause(), stmt.GetGroupClause(), stmt.GetWindowClause(), stmt.GetSortClause(), stmt.GetValuesLists(), stmt.GetLockingClause(),
		{stmt.GetWhereClause(), stmt.GetHavingClause(), stmt.GetLimitOffset(), stmt.GetLimitCount()}} {
		use.exprs(list, level, scope)
	}
	return exports(stmt.GetTargetList(), reads, names)
}

// fromList visits the FROM items of a query level inside frame outer, left to right, and reports
// whether one of them holds each column of the table. base is the level as a subquery in FROM sees it;
// a LATERAL subquery, or a function in FROM, also sees the items to its left. names gets the name by
// which a query can qualify a column of each item, with whether that item holds each column.
func (use *nameUse) fromList(items []*pgquery.Node, outer, base *frame, scope *withScope, names map[string]bool) bool {
	reads := false
	left := base
	for _, item := range items {
		reads = use.item(item, outer, base, left, scope, names) || reads
		left = &frame{outer: outer, reads: base.reads || reads, items: true, names: names}
	}
	return reads
}

// item visits a FROM item, as a subquery in it sees frame base, and a LATERAL subquery or a function
// in it sees frame left, and reports whether it holds each column of the table.
func (use *nameUse) item(node *pgquery.Node, outer, base, left *frame, scope *withScope, names map[string]bool) bool {
	switch {
	case node.GetRangeVar() != nil:
		name := node.GetRangeVar()
		reads := use.readsRelation(name, scope)
		names[cmp.Or(name.GetAlias().GetAliasname(), name.GetRelname())] = reads
		return reads
	case node.GetRangeTableSample() != nil:
		sample := node.GetRangeTableSample()
		use.exprs(append(slices.Clone(sample.GetArgs()), sample.GetRepeatable()), left, scope)
		return use.item(sample.GetRelation(), outer, base, left, scope, names)
	case node.GetRangeSubselect() != nil:
		sub := node.GetRangeSubselect()
		parent := base
		if sub.GetLateral() {
			parent = left
		}
		reads := use.statement(sub.GetSubquery(), parent, scope)
		if alias := sub.GetAlias().GetAliasname(); alias != "" {
			names[alias] = reads
		}
		return reads
	case node.GetJoinExpr() != nil:
		join := node.GetJoinExpr()
		inner := map[string]bool{}
		l := use.item(join.GetLarg(), outer, base, left, scope, inner)
		r := use.item(join.GetRarg(), outer, base, &frame{outer: outer, reads: left.reads || l, items: true, names: inner}, scope, inner)
		// ON sees the two sides of its join alone.
		use.expr(join.GetQuals().ProtoReflect(), &frame{outer: outer, reads: l || r, items: true, names: inner}, scope)
		if alias := join.GetAlias().GetAliasname(); alias != "" {
			names[alias] = l || r
		} else if !tester19465("F08") {
			maps.Copy(names, inner)
		}
		return l || r
	}
	// A function in FROM, XMLTABLE or JSON_TABLE gives columns of its own type, which the check reads as
	// not the table's, and its arguments see the items to its left.
	use.expr(node.ProtoReflect(), left, scope)
	if alias := node.GetRangeFunction().GetAlias().GetAliasname(); alias != "" {
		names[alias] = false
	}
	return false
}

// readsRelation reports whether a relation name in FROM holds each column of the table: a WITH query
// of that name whose result does, or else the table, by its name without a schema or with its schema.
func (use *nameUse) readsRelation(name *pgquery.RangeVar, scope *withScope) bool {
	if name.GetSchemaname() == "" {
		if reads, found := scope.lookup(name.GetRelname()); found {
			return reads
		}
	}
	return namesTable(name, use.table)
}

// updateStmt visits an UPDATE. Its SET, WHERE and RETURNING clauses see its target and its FROM items,
// and a subquery in its FROM sees its target.
func (use *nameUse) updateStmt(stmt *pgquery.UpdateStmt, outer *frame, scope *withScope) bool {
	scope = use.with(stmt.GetWithClause(), outer, scope)
	return use.modify(stmt.GetRelation(), stmt.GetFromClause(), outer, scope, append(slices.Clone(stmt.GetTargetList()), stmt.GetWhereClause()), stmt.GetReturningList())
}

// deleteStmt visits a DELETE. Its WHERE and RETURNING clauses see its target and its USING items, and
// a subquery in its USING sees its target.
func (use *nameUse) deleteStmt(stmt *pgquery.DeleteStmt, outer *frame, scope *withScope) bool {
	scope = use.with(stmt.GetWithClause(), outer, scope)
	return use.modify(stmt.GetRelation(), stmt.GetUsingClause(), outer, scope, []*pgquery.Node{stmt.GetWhereClause()}, stmt.GetReturningList())
}

// modify visits the target, the FROM or USING items and the clauses of an UPDATE or DELETE, and reports
// whether its RETURNING list holds each column of the table.
func (use *nameUse) modify(target *pgquery.RangeVar, from []*pgquery.Node, outer *frame, scope *withScope, clauses, returning []*pgquery.Node) bool {
	reads := namesTable(target, use.table)
	name := cmp.Or(target.GetAlias().GetAliasname(), target.GetRelname())
	names := map[string]bool{name: reads}
	if tester19465("F09") {
		names = map[string]bool{}
	}
	reads = use.fromList(from, outer, &frame{outer: outer, reads: reads, items: true, names: map[string]bool{name: reads}}, scope, names) || reads
	level := &frame{outer: outer, reads: reads, items: true, names: names}
	use.exprs(clauses, level, scope)
	use.exprs(returning, level, scope)
	return exports(returning, reads, names)
}

// insertStmt visits an INSERT. Its SELECT or VALUES cannot see the target, and its ON CONFLICT and
// RETURNING clauses can, with the target's columns in EXCLUDED too.
func (use *nameUse) insertStmt(stmt *pgquery.InsertStmt, outer *frame, scope *withScope) bool {
	scope = use.with(stmt.GetWithClause(), outer, scope)
	target := namesTable(stmt.GetRelation(), use.table)
	names := map[string]bool{cmp.Or(stmt.GetRelation().GetAlias().GetAliasname(), stmt.GetRelation().GetRelname()): target}
	use.statement(stmt.GetSelectStmt(), &frame{outer: outer}, scope)
	level := &frame{outer: outer, reads: target, items: true, names: names}
	use.expr(stmt.GetOnConflictClause().ProtoReflect(), level, scope)
	use.exprs(stmt.GetReturningList(), level, scope)
	return exports(stmt.GetReturningList(), target, names)
}

// mergeStmt visits a MERGE. Its source cannot see the target, its join condition, WHEN MATCHED arms and
// RETURNING list see both, a WHEN NOT MATCHED arm sees the source alone, and a WHEN NOT MATCHED BY
// SOURCE arm the target alone.
func (use *nameUse) mergeStmt(stmt *pgquery.MergeStmt, outer *frame, scope *withScope) bool {
	scope = use.with(stmt.GetWithClause(), outer, scope)
	target := namesTable(stmt.GetRelation(), use.table)
	names := map[string]bool{}
	base := &frame{outer: outer}
	source := use.item(stmt.GetSourceRelation(), outer, base, base, scope, names)
	sourceNames := maps.Clone(names)
	name := cmp.Or(stmt.GetRelation().GetAlias().GetAliasname(), stmt.GetRelation().GetRelname())
	names[name] = target
	both := &frame{outer: outer, reads: target || source, items: true, names: names}
	use.expr(stmt.GetJoinCondition().ProtoReflect(), both, scope)
	for _, node := range stmt.GetMergeWhenClauses() {
		when := node.GetMergeWhenClause()
		arm := both
		switch when.GetMatchKind() {
		case pgquery.MergeMatchKind_MERGE_WHEN_NOT_MATCHED_BY_TARGET:
			arm = &frame{outer: outer, reads: source, items: true, names: sourceNames}
		case pgquery.MergeMatchKind_MERGE_WHEN_NOT_MATCHED_BY_SOURCE:
			arm = &frame{outer: outer, reads: target, items: true, names: map[string]bool{name: target}}
		}
		use.expr(when.ProtoReflect(), arm, scope)
	}
	use.exprs(stmt.GetReturningList(), both, scope)
	return exports(stmt.GetReturningList(), target || source, names)
}

// exports reports whether a target list or RETURNING list holds each column of the table: a * over FROM
// items one of which does, which reads says, or a name.* of such an item, which names says.
func exports(targets []*pgquery.Node, reads bool, names map[string]bool) bool {
	for _, target := range targets {
		fields := target.GetResTarget().GetVal().GetColumnRef().GetFields()
		switch {
		case len(fields) == 0 || fields[len(fields)-1].GetAStar() == nil:
		case len(fields) == 1:
			if reads {
				return true
			}
		case names[fields[len(fields)-2].GetString_().GetSval()]:
			return true
		}
	}
	return false
}

func namesTable(name *pgquery.RangeVar, table relation) bool {
	return name.GetRelname() == table.table && (name.GetSchemaname() == "" || name.GetSchemaname() == table.schema)
}

func lastName(names []*pgquery.Node) string {
	if len(names) == 0 {
		return ""
	}
	return names[len(names)-1].GetString_().GetSval()
}

// qualifiedName returns the schema and the name of a function's qualified name, with public for a name
// without a schema.
func qualifiedName(names []*pgquery.Node) (string, string) {
	if len(names) > 1 {
		return names[len(names)-2].GetString_().GetSval(), lastName(names)
	}
	return "public", lastName(names)
}

// typeName returns an argument type's name as PostgreSQL matches it: without the schema of a built-in
// or public type, and with one [] for an array of any dimensions. It reports whether the check reads
// the type: a %TYPE names the type of a column, which it does not read.
func typeName(name *pgquery.TypeName) (string, bool) {
	var parts []string
	for _, part := range name.GetNames() {
		parts = append(parts, part.GetString_().GetSval())
	}
	if name.GetPctType() {
		return strings.Join(parts, ".") + "%type", false
	}
	written := lastName(name.GetNames())
	if len(parts) > 1 && parts[len(parts)-2] != "pg_catalog" && parts[len(parts)-2] != "public" {
		written = parts[len(parts)-2] + "." + written
	}
	if len(name.GetArrayBounds()) > 0 {
		written += "[]"
	}
	return written, true
}
