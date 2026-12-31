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

// PostgreSQL parses the queries of a PL/pgSQL or SQL function body each time the function runs, so a
// new column can change what a name that the body writes without a table name reads. Views, defaults,
// constraints and SQL-standard bodies (BEGIN ATOMIC, RETURN) hold queries that PostgreSQL resolved
// when it created them, and a new column does not change those.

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
	// variables holds the names the body can read as a parameter or a PL/pgSQL variable.
	variables map[string]bool
	// queries are the SQL statements and expressions the body runs.
	queries []*pgquery.Node
	// unread says why the check cannot read the body, or is "".
	unread string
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

// addedName is a column name that a candidate migration gives a table: a column it adds, or the new
// name of a column it renames.
type addedName struct {
	migration int
	column    column
}

// functionNameChanges returns, for each candidate migration in sqls, in version order, with its path in
// paths, the refusals of the column names that it or an earlier candidate migration gives a table that
// a function of the schema after it writes without a table name where PostgreSQL then reads them
// differently. PostgreSQL commits each migration on its own, so a previous release can run a function
// between two of them. The schema's functions are those that the previous release's migrations create
// and do not drop, as the candidate's migrations through that one then change them. A refusal comes
// once, in the first migration after which the schema holds both the column and the function's body.
func functionNameChanges(previous string, paths, sqls []string) ([][]columnChange, error) {
	parsed := make([]*pgquery.ParseResult, len(sqls))
	added := make([][]column, len(sqls))
	adds := false
	for i, sql := range sqls {
		tree, err := pgquery.Parse(sql)
		if err != nil {
			// The migration's own classification refuses a migration that does not parse.
			continue
		}
		parsed[i] = tree
		for _, statement := range tree.GetStmts() {
			added[i] = append(added[i], addedNames(statement.GetStmt())...)
		}
		adds = adds || len(added[i]) > 0
	}
	changes := make([][]columnChange, len(sqls))
	if !adds {
		return changes, nil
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
	type pair struct {
		function *schemaFunction
		column   column
	}
	refused := map[pair]bool{}
	var columns []addedName
	for i, tree := range parsed {
		if tree != nil {
			functions.read(tree, sqls[i])
		}
		for _, c := range added[i] {
			columns = append(columns, addedName{migration: i, column: c})
		}
		keys := slices.Sorted(maps.Keys(functions.functions))
		for _, a := range columns {
			by := ""
			if a.migration != i {
				by = paths[a.migration]
			}
			for _, key := range keys {
				f := functions.functions[key]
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
	f := &schemaFunction{resolved: true, variables: map[string]bool{}}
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
		f.variables = parameters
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
		f.unread = unparsed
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
				switch key {
				case "PLpgSQL_var", "PLpgSQL_rec", "PLpgSQL_row":
					if datum, ok := item.(map[string]any); ok {
						if name, ok := datum["refname"].(string); ok {
							f.variables[name] = true
						}
					}
				case "PLpgSQL_stmt_dynexecute", "PLpgSQL_stmt_dynfors":
					execute = true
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
// it: a statement, an expression it selects, or the value an assignment selects. It returns why the
// check cannot read the SQL, or "".
func (f *schemaFunction) readExpression(expr map[string]any) string {
	query, _ := expr["query"].(string)
	mode, _ := expr["parseMode"].(float64)
	var sql string
	switch mode {
	case 0: // RAW_PARSE_DEFAULT: a statement
		sql = query
	case 1: // RAW_PARSE_TYPE_NAME
		return ""
	case 2: // RAW_PARSE_PLPGSQL_EXPR
		sql = "SELECT " + query
	case 3, 4, 5: // RAW_PARSE_PLPGSQL_ASSIGN1 to 3: target := expression
		_, value, found := strings.Cut(query, ":=")
		if !found {
			_, value, found = strings.Cut(query, "=")
		}
		if !found {
			return unparsed
		}
		sql = "SELECT " + value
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

// change returns the refusal of column c when the function writes its name without a table name where
// PostgreSQL then reads it differently, or when the check cannot read the function's body. by is the
// path of the earlier migration that gives a table the column, where the migration at hand creates or
// replaces the function, or "" where the migration at hand gives the column.
func (f *schemaFunction) change(c column, by string) (columnChange, bool) {
	if f.unread != "" {
		risk := fmt.Sprintf("adds %s, and the rollback check cannot read whether function %s writes that name without a table name, since %s", c, f.name, f.unread)
		if by != "" {
			risk = fmt.Sprintf("creates or replaces function %s, and the rollback check cannot read whether it writes the name of %s, a column that %s adds, without a table name, since %s", f.name, c, by, f.unread)
		}
		return columnChange{column: c, risk: risk, finding: fmt.Sprintf("FUNCTION %s UNREAD FOR %s", f.name, c)}, true
	}
	writes, reads := fmt.Sprintf("adds %s, a name that function %s writes without a table name", c, f.name), "the new column"
	if by != "" {
		writes, reads = fmt.Sprintf("creates or replaces function %s, which writes the name of %s, a column that %s adds, without a table name", f.name, c, by), "that column"
	}
	for _, query := range f.queries {
		if usesName(query, c.relation, c.name, f.variables[c.name]) {
			return columnChange{column: c, risk: fmt.Sprintf("%s in a query that reads %s.%s, so the function reads %s or fails on an ambiguous name, and no record can accept it",
				writes, c.schema, c.table, reads)}, true
		}
	}
	return columnChange{}, false
}

// nameUse finds where a query writes a name without a table name that PostgreSQL reads differently
// once a table has a column of that name. In a query level whose FROM, or whose UPDATE, DELETE or
// MERGE target, reads the table, the new column is found first there, or makes the name ambiguous with
// another table's column or a PL/pgSQL variable. In a level inside one that reads the table, a
// parameter or variable of that name becomes ambiguous, or gives way to the column. An INSERT's SELECT
// or VALUES cannot see the target's columns, and its ON CONFLICT and RETURNING clauses can.
type nameUse struct {
	table    relation
	name     string
	variable bool
	// ctes holds the names of the common table expressions whose query reads each column of the table
	// with *, so a query that reads one of them reads the new column too.
	ctes  map[string]bool
	found bool
}

func usesName(query *pgquery.Node, table relation, name string, variable bool) bool {
	use := &nameUse{table: table, name: name, variable: variable, ctes: map[string]bool{}}
	walkSQL(query.ProtoReflect(), func(message protoreflect.ProtoMessage) {
		if cte, ok := message.(*pgquery.CommonTableExpr); ok && readsEachColumn(cte.GetCtequery(), table) {
			use.ctes[cte.GetCtename()] = true
		}
	})
	use.walk(query.ProtoReflect(), false, false)
	return use.found
}

// walk visits a message. here says that the query level holding it reads the table, and outer that a
// level around that one does.
func (use *nameUse) walk(message protoreflect.Message, here, outer bool) {
	if use.found || !message.IsValid() {
		return
	}
	switch node := message.Interface().(type) {
	case *pgquery.ColumnRef:
		fields := node.GetFields()
		if len(fields) == 1 && fields[0].GetString_().GetSval() == use.name && (here || outer && use.variable) {
			use.found = true
		}
		return
	case *pgquery.SelectStmt:
		use.level(message, use.reads(node.GetFromClause()), here || outer)
		return
	case *pgquery.UpdateStmt:
		use.level(message, use.isTable(node.GetRelation()) || use.reads(node.GetFromClause()), here || outer)
		return
	case *pgquery.DeleteStmt:
		use.level(message, use.isTable(node.GetRelation()) || use.reads(node.GetUsingClause()), here || outer)
		return
	case *pgquery.MergeStmt:
		use.level(message, use.isTable(node.GetRelation()) || use.reads([]*pgquery.Node{node.GetSourceRelation()}), here || outer)
		return
	case *pgquery.InsertStmt:
		target := use.isTable(node.GetRelation())
		use.walk(node.GetWithClause().ProtoReflect(), false, here || outer)
		use.walk(node.GetSelectStmt().ProtoReflect(), here, outer)
		use.walk(node.GetOnConflictClause().ProtoReflect(), target, here || outer)
		for _, item := range node.GetReturningList() {
			use.walk(item.ProtoReflect(), target, here || outer)
		}
		return
	}
	use.fields(message, here, outer, false)
}

// level visits the fields of a query level. Its WITH queries cannot see its FROM.
func (use *nameUse) level(message protoreflect.Message, here, outer bool) {
	use.fields(message, here, outer, true)
}

func (use *nameUse) fields(message protoreflect.Message, here, outer, level bool) {
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Kind() != protoreflect.MessageKind {
			return true
		}
		fieldHere := here
		if level && field.Name() == "with_clause" {
			fieldHere = false
		}
		if field.IsList() {
			list := value.List()
			for i := range list.Len() {
				use.walk(list.Get(i).Message(), fieldHere, outer)
			}
		} else {
			use.walk(value.Message(), fieldHere, outer)
		}
		return !use.found
	})
}

// reads reports whether FROM items read the table: by its name, through a join, or through a subquery
// or common table expression that reads each of its columns with *.
func (use *nameUse) reads(items []*pgquery.Node) bool {
	for _, item := range items {
		switch {
		case item.GetRangeVar() != nil:
			if use.isTable(item.GetRangeVar()) {
				return true
			}
		case item.GetJoinExpr() != nil:
			if use.reads([]*pgquery.Node{item.GetJoinExpr().GetLarg(), item.GetJoinExpr().GetRarg()}) {
				return true
			}
		case item.GetRangeSubselect() != nil:
			if readsEachColumn(item.GetRangeSubselect().GetSubquery(), use.table) {
				return true
			}
		}
	}
	return false
}

// isTable reports whether a relation name can be the table: its name, written without a schema or
// with the table's schema, or a common table expression that reads each of its columns.
func (use *nameUse) isTable(name *pgquery.RangeVar) bool {
	if name == nil {
		return false
	}
	if name.GetSchemaname() == "" && use.ctes[name.GetRelname()] {
		return true
	}
	return namesTable(name, use.table)
}

func namesTable(name *pgquery.RangeVar, table relation) bool {
	return name.GetRelname() == table.table && (name.GetSchemaname() == "" || name.GetSchemaname() == table.schema)
}

// readsEachColumn reports whether a query reads the table and selects with *, so that its result can
// hold each column of the table, a new one too.
func readsEachColumn(query *pgquery.Node, table relation) bool {
	star, reads := false, false
	walkSQL(query.ProtoReflect(), func(message protoreflect.ProtoMessage) {
		switch item := message.(type) {
		case *pgquery.ColumnRef:
			fields := item.GetFields()
			star = star || len(fields) > 0 && fields[len(fields)-1].GetAStar() != nil
		case *pgquery.RangeVar:
			reads = reads || namesTable(item, table)
		}
	})
	return star && reads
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
