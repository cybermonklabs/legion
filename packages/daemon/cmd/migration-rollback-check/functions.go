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

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

type schemaFunction struct {
	schema, routine string
	args            []string
	resolved        bool
	name            string
	variables       map[string]bool
	columnFirst     bool
	queries         []*pgquery.Node
	unread          string
	labels          map[string]bool
	wayBack         string
}

func (f *schemaFunction) key() string {
	return f.schema + "." + f.routine + "(" + strings.Join(f.args, ", ") + ")"
}

type catalog struct {
	functions map[string]*schemaFunction
	lost      int
}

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

type addedName struct {
	migration int
	column    column
}

type tableColumn struct {
	table int
	name  string
}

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

func (c *columnCatalog) move(from, to relation) {
	id := c.table(from)
	delete(c.tables, from)
	c.tables[to] = id
}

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
					c.columns[tableColumn{id, def.GetColname()}] = true
				case cmd.GetSubtype() == pgquery.AlterTableType_AT_DropColumn:
					delete(c.columns, tableColumn{id, cmd.GetName()})
				}
			}
		case rename != nil && rename.GetRenameType() == pgquery.ObjectType_OBJECT_COLUMN:
			id := c.table(tableOf(rename.GetRelation()))
			delete(c.columns, tableColumn{id, rename.GetSubname()})
			c.columns[tableColumn{id, rename.GetNewname()}] = true
		case rename != nil && (rename.GetRenameType() == pgquery.ObjectType_OBJECT_TABLE || rename.GetRenameType() == pgquery.ObjectType_OBJECT_FOREIGN_TABLE):
			from := tableOf(rename.GetRelation())
			c.move(from, relation{schema: from.schema, table: rename.GetNewname()})
		case move != nil && (move.GetObjectType() == pgquery.ObjectType_OBJECT_TABLE || move.GetObjectType() == pgquery.ObjectType_OBJECT_FOREIGN_TABLE):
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

func functionNameChanges(previous string, paths, sqls []string) ([][]columnChange, error) {
	parsed := make([]*pgquery.ParseResult, len(sqls))
	adds := false
	for i, sql := range sqls {
		tree, err := pgquery.Parse(sql)
		if err != nil {
			continue
		}
		parsed[i] = tree
		for _, statement := range tree.GetStmts() {
			adds = adds || len(addedNames(statement.GetStmt())) > 0 || statement.GetStmt().GetCreateStmt() != nil
		}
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
	tables := &columnCatalog{tables: map[relation]int{}, columns: map[tableColumn]bool{}}
	var backs []*schemaFunction
	for _, name := range migrationOrder(slices.Collect(maps.Keys(files))) {
		tree, err := pgquery.Parse(files[name])
		if err != nil {
			return nil, fmt.Errorf("parse the previous release's migration %s: %w", name, err)
		}
		functions.read(tree, files[name])
		tables.read(tree)
		back, err := migrations.WayBackOf(migrations.Migration{Name: path.Base(name), SQL: files[name]})
		if err != nil {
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
		f.unread = dynamic(create.GetSqlBody())
	case language == "sql" && len(body) == 1:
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

const unparsed = "its body does not parse"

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

func (f *schemaFunction) readExpression(expr map[string]any) string {
	query, ok := expr["query"].(string)
	mode, known := expr["parseMode"].(float64)
	if !ok || !known {
		return unparsed
	}
	var sql string
	switch mode {
	case 0:
		sql = query
	case 1:
		return ""
	case 2:
		sql = "SELECT " + query
	case 3, 4, 5:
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

func (f *schemaFunction) readAssignment(query string) string {
	for i := range len(query) {
		width := 0
		switch {
		case strings.HasPrefix(query[i:], ":="):
			width = 2
		case query[i] == '=':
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

func (f *schemaFunction) change(c column, by string) (columnChange, bool) {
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
	qualifiers := map[string]bool{f.routine: true}
	maps.Copy(qualifiers, f.variables)
	maps.Copy(qualifiers, f.labels)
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

type binding int

const (
	bindingStable binding = iota
	bindingUnresolved
	bindingChanged
)

type frame struct {
	outer *frame
	reads bool
	items bool
	names map[string]bool
}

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

type nameUse struct {
	table       relation
	name        string
	variable    bool
	columnFirst bool
	qualifiers  map[string]bool
	result      binding
}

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

func (use *nameUse) selectStmt(stmt *pgquery.SelectStmt, outer *frame, scope *withScope) bool {
	if stmt == nil {
		return false
	}
	scope = use.with(stmt.GetWithClause(), outer, scope)
	if stmt.GetLarg() != nil || stmt.GetRarg() != nil {
		reads := use.selectStmt(stmt.GetLarg(), outer, scope)
		use.selectStmt(stmt.GetRarg(), outer, scope)
		use.exprs([]*pgquery.Node{stmt.GetLimitOffset(), stmt.GetLimitCount()}, &frame{outer: outer}, scope)
		return reads
	}
	names := map[string]bool{}
	base := &frame{outer: outer}
	reads := use.fromList(stmt.GetFromClause(), outer, base, base, scope, names)
	level := &frame{outer: outer, reads: reads, items: len(stmt.GetFromClause()) > 0, names: names}
	for _, list := range [][]*pgquery.Node{stmt.GetTargetList(), stmt.GetDistinctClause(), stmt.GetGroupClause(), stmt.GetWindowClause(), stmt.GetSortClause(), stmt.GetValuesLists(), stmt.GetLockingClause(),
		{stmt.GetWhereClause(), stmt.GetHavingClause(), stmt.GetLimitOffset(), stmt.GetLimitCount()}} {
		use.exprs(list, level, scope)
	}
	return exports(stmt.GetTargetList(), reads, names)
}

func (use *nameUse) fromList(items []*pgquery.Node, outer, base, left *frame, scope *withScope, names map[string]bool) bool {
	reads := false
	for _, item := range items {
		reads = use.item(item, outer, base, left, scope, names) || reads
		left = &frame{outer: outer, reads: left.reads || reads, items: true, names: names}
	}
	return reads
}

func (use *nameUse) item(node *pgquery.Node, outer, base, left *frame, scope *withScope, names map[string]bool) bool {
	switch {
	case node.GetRangeVar() != nil:
		name := node.GetRangeVar()
		reads := use.readsRelation(name, scope)
		names[cmp.Or(name.GetAlias().GetAliasname(), name.GetRelname())] = reads
		return reads
	case node.GetRangeTableSample() != nil:
		sample := node.GetRangeTableSample()
		use.exprs(append(slices.Clone(sample.GetArgs()), sample.GetRepeatable()), base, scope)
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
		use.expr(join.GetQuals().ProtoReflect(), &frame{outer: outer, reads: l || r, items: true, names: inner}, scope)
		if alias := join.GetAlias().GetAliasname(); alias != "" {
			names[alias] = l || r
		} else {
			maps.Copy(names, inner)
		}
		return l || r
	}
	use.expr(node.ProtoReflect(), left, scope)
	if alias := node.GetRangeFunction().GetAlias().GetAliasname(); alias != "" {
		names[alias] = false
	}
	return false
}

func (use *nameUse) readsRelation(name *pgquery.RangeVar, scope *withScope) bool {
	if name.GetSchemaname() == "" {
		if reads, found := scope.lookup(name.GetRelname()); found {
			return reads
		}
	}
	return namesTable(name, use.table)
}

func (use *nameUse) updateStmt(stmt *pgquery.UpdateStmt, outer *frame, scope *withScope) bool {
	scope = use.with(stmt.GetWithClause(), outer, scope)
	return use.modify(stmt.GetRelation(), stmt.GetFromClause(), outer, scope, append(slices.Clone(stmt.GetTargetList()), stmt.GetWhereClause()), stmt.GetReturningList())
}

func (use *nameUse) deleteStmt(stmt *pgquery.DeleteStmt, outer *frame, scope *withScope) bool {
	scope = use.with(stmt.GetWithClause(), outer, scope)
	return use.modify(stmt.GetRelation(), stmt.GetUsingClause(), outer, scope, []*pgquery.Node{stmt.GetWhereClause()}, stmt.GetReturningList())
}

func (use *nameUse) modify(target *pgquery.RangeVar, from []*pgquery.Node, outer *frame, scope *withScope, clauses, returning []*pgquery.Node) bool {
	reads := namesTable(target, use.table)
	name := cmp.Or(target.GetAlias().GetAliasname(), target.GetRelname())
	names := map[string]bool{name: reads}
	lateral := &frame{outer: outer, reads: reads, items: true, names: map[string]bool{name: reads}}
	reads = use.fromList(from, outer, &frame{outer: outer}, lateral, scope, names) || reads
	level := &frame{outer: outer, reads: reads, items: true, names: names}
	use.exprs(clauses, level, scope)
	use.exprs(returning, level, scope)
	return exports(returning, reads, names)
}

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

func qualifiedName(names []*pgquery.Node) (string, string) {
	if len(names) > 1 {
		return names[len(names)-2].GetString_().GetSval(), lastName(names)
	}
	return "public", lastName(names)
}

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
