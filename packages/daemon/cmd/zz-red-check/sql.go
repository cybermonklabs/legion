//go:build cgo

package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
	"google.golang.org/protobuf/reflect/protoreflect"
)

type relation struct {
	schema string
	table  string
}

type column struct {
	relation
	name string
}

func (c column) String() string {
	if c.name == "" {
		return fmt.Sprintf("%s.%s", c.schema, c.table)
	}
	return fmt.Sprintf("%s.%s.%s", c.schema, c.table, c.name)
}

type columnChange struct {
	column   column
	renameTo string
	risk     string
	finding  string
}

type statementRefusal struct {
	finding string
	err     error
}

type indexCheck struct {
	Migration        string
	SQL              string
	Schema           string
	Table            string
	Name             string
	Method           string
	Columns          []string
	EarlierTempTable bool
}

// triggerCheck is a trigger the replay judges; Record is the reason of the accepted-migration
// record that takes it, if one does.
type triggerCheck struct {
	Migration string
	SQL       string
	Name      string
	Schema    string
	Table     string
	Record    string
}

// foreignKeyCheck is a foreign key the replay judges; Record is the reason of the
// accepted-migration record that takes it, if one does.
type foreignKeyCheck struct {
	Migration     string
	SQL           string
	Schema        string
	Table         string
	ParentSchema  string
	ParentTable   string
	ParentColumns []string
	Record        string
}

// named is the relation an unqualified name means under the default search path.
func named(schema, table string) relation {
	if schema == "" {
		schema = "public"
	}
	return relation{schema: schema, table: table}
}

func (trigger triggerCheck) table() column {
	return column{relation: named(trigger.Schema, trigger.Table)}
}

func (trigger triggerCheck) refusal(problem string) error {
	return fmt.Errorf("migration %s: trigger %s on %s: %s: %s", trigger.Migration, trigger.Name, trigger.table(), problem, trigger.SQL)
}

// finding is how an accepted-migration record names the trigger.
func (trigger triggerCheck) finding() string {
	return fmt.Sprintf("CREATE TRIGGER %s ON %s", trigger.Name, trigger.table())
}

func (fk foreignKeyCheck) child() column {
	return column{relation: named(fk.Schema, fk.Table)}
}

func (fk foreignKeyCheck) parent() column {
	return column{relation: named(fk.ParentSchema, fk.ParentTable)}
}

func (fk foreignKeyCheck) refusal(problem string) error {
	return fmt.Errorf("migration %s: %s adds a FOREIGN KEY referencing %s: %s: %s", fk.Migration, fk.child(), fk.parent(), problem, fk.SQL)
}

// finding is how an accepted-migration record names the foreign key.
func (fk foreignKeyCheck) finding() string {
	return fmt.Sprintf("FOREIGN KEY %s REFERENCES %s (%s)", fk.child(), fk.parent(), strings.Join(fk.ParentColumns, ", "))
}

func (index indexCheck) table() column {
	schema := index.Schema
	if schema == "" {
		schema = "public"
	}
	return column{relation: relation{schema: schema, table: index.Table}}
}

func (index indexCheck) label() string {
	if index.Name == "" {
		return fmt.Sprintf("index on %s", index.table())
	}
	return fmt.Sprintf("index %s on %s", index.Name, index.table())
}

func (index indexCheck) refusal(problem string) error {
	method := strings.ToUpper(index.Method)
	if index.Method == "btree" {
		method = "B-tree"
	}
	return fmt.Errorf("migration %s: %s %s %s: %s", index.Migration, method, index.label(), problem, index.SQL)
}

func (change columnChange) description() string {
	if change.risk != "" {
		return change.risk
	}
	if change.renameTo != "" {
		return fmt.Sprintf("renames %s to %q", change.column, change.renameTo)
	}
	return fmt.Sprintf("drops %s", change.column)
}

func tableOf(node *pgquery.RangeVar) relation {
	return named(node.GetSchemaname(), node.GetRelname())
}

func classifyMigration(sql string) (migration, error) {
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return migration{}, fmt.Errorf("cannot parse migration SQL: %w\n%s", err, strings.TrimSpace(sql))
	}
	var result migration
	var problems []error
	temporaryTables := make(map[string]bool)
	for _, statement := range parsed.GetStmts() {
		stmt := statement.GetStmt()
		if table := stmt.GetCreateStmt().GetRelation(); table != nil {
			schema := table.GetSchemaname()
			if schema == "pg_temp" || (schema == "" && table.GetRelpersistence() == "t") {
				temporaryTables[table.GetRelname()] = true
			}
		}
		part, refusal := classifyStatement(stmt)
		result.changes = append(result.changes, part.changes...)
		if refusal == nil && len(part.indexes) == 0 && len(part.triggers) == 0 && len(part.foreignKeys) == 0 {
			continue
		}
		start := int(statement.GetStmtLocation())
		end := start + int(statement.GetStmtLen())
		if end <= start || end > len(sql) {
			end = len(sql)
		}
		if end < len(sql) && sql[end] == ';' {
			end++
		}
		text := strings.TrimSpace(sql[start:end])
		if refusal != nil {
			problem := fmt.Errorf("%w: %s", refusal, text)
			problems = append(problems, problem)
			result.refusals = append(result.refusals, statementRefusal{err: problem})
		}
		for _, index := range part.indexes {
			index.SQL = text
			index.EarlierTempTable = index.Schema == "" && temporaryTables[index.Table]
			result.indexes = append(result.indexes, index)
		}
		for _, trigger := range part.triggers {
			trigger.SQL = text
			result.triggers = append(result.triggers, trigger)
		}
		for _, fk := range part.foreignKeys {
			fk.SQL = text
			result.foreignKeys = append(result.foreignKeys, fk)
		}
	}
	return result, errors.Join(problems...)
}

var errUnclassified = errors.New("cannot classify migration statement")

func classifyStatement(node *pgquery.Node) (migration, error) {
	switch typed := node.GetNode().(type) {
	case *pgquery.Node_IndexStmt:
		return classifyIndex(typed.IndexStmt)
	case *pgquery.Node_CreateStmt:
		return classifyCreatedTable(typed.CreateStmt)
	case *pgquery.Node_CreateTrigStmt:
		// The replay accepts the trigger only on a table the previous release's schema lacks.
		table := typed.CreateTrigStmt.GetRelation()
		return migration{triggers: []triggerCheck{{Name: typed.CreateTrigStmt.GetTrigname(), Schema: table.GetSchemaname(), Table: table.GetRelname()}}}, nil
	case *pgquery.Node_CreateFunctionStmt:
		if !createsTriggerFunction(typed.CreateFunctionStmt) {
			return migration{}, errUnclassified
		}
		return migration{}, nil
	}
	changes, known := classifyDDL(node)
	result := migration{changes: changes}
	if !known {
		return result, errUnclassified
	}
	return result, nil
}

// createsTriggerFunction accepts only a plain CREATE FUNCTION ... RETURNS trigger. PostgreSQL
// refuses it when the function exists, so it cannot change a function the previous release runs.
func createsTriggerFunction(function *pgquery.CreateFunctionStmt) bool {
	result := function.GetReturnType()
	names := result.GetNames()
	if function.GetReplace() || function.GetIsProcedure() || result.GetSetof() || len(result.GetArrayBounds()) != 0 ||
		len(names) == 0 || len(names) > 2 || len(names) == 2 && names[0].GetString_().GetSval() != "pg_catalog" {
		return false
	}
	return names[len(names)-1].GetString_().GetSval() == "trigger"
}

func classifyDDL(node *pgquery.Node) ([]columnChange, bool) {
	switch typed := node.GetNode().(type) {
	case *pgquery.Node_AlterTableStmt:
		alter := typed.AlterTableStmt
		var changes []columnChange
		known := true
		for _, command := range alter.GetCmds() {
			part, classified := classifyAlter(tableOf(alter.GetRelation()), command.GetAlterTableCmd())
			changes = append(changes, part...)
			known = known && classified
		}
		return changes, known
	case *pgquery.Node_DropStmt:
		drop := typed.DropStmt
		switch drop.GetRemoveType() {
		case pgquery.ObjectType_OBJECT_TABLE, pgquery.ObjectType_OBJECT_VIEW, pgquery.ObjectType_OBJECT_MATVIEW:
			var changes []columnChange
			for _, object := range drop.GetObjects() {
				names := object.GetList().GetItems()
				table := relation{schema: "public"}
				switch len(names) {
				case 1:
					table.table = names[0].GetString_().GetSval()
				case 2:
					table.schema = names[0].GetString_().GetSval()
					table.table = names[1].GetString_().GetSval()
				default:
					return changes, false
				}
				c := column{relation: table}
				changes = append(changes, columnChange{column: c, risk: "drops " + c.String()})
			}
			return changes, len(changes) > 0
		}
	case *pgquery.Node_RenameStmt:
		rename := typed.RenameStmt
		c := column{relation: tableOf(rename.GetRelation())}
		switch rename.GetRenameType() {
		case pgquery.ObjectType_OBJECT_COLUMN:
			c.name = rename.GetSubname()
			return []columnChange{{column: c, renameTo: rename.GetNewname()}}, true
		case pgquery.ObjectType_OBJECT_TABLE, pgquery.ObjectType_OBJECT_VIEW, pgquery.ObjectType_OBJECT_MATVIEW:
			return []columnChange{{column: c, risk: fmt.Sprintf("renames %s to %q", c, rename.GetNewname())}}, true
		}
	case *pgquery.Node_ViewStmt:
		return nil, !typed.ViewStmt.GetReplace()
	case *pgquery.Node_CreateSchemaStmt:
		return nil, len(typed.CreateSchemaStmt.GetSchemaElts()) == 0
	case *pgquery.Node_CreateEnumStmt, *pgquery.Node_CompositeTypeStmt, *pgquery.Node_CommentStmt:
		return nil, true
	}
	// The replay migrates before tests seed rows, so it cannot certify writes to retained data.
	return nil, false
}

func classifyIndex(index *pgquery.IndexStmt) (migration, error) {
	rel := index.GetRelation()
	info := indexCheck{Schema: rel.GetSchemaname(), Table: rel.GetRelname(), Name: index.GetIdxname(), Method: index.GetAccessMethod()}
	if index.GetWhereClause() != nil {
		return migration{}, fmt.Errorf("%s has a WHERE predicate", info.label())
	}
	for _, key := range slices.Concat(index.GetIndexParams(), index.GetIndexIncludingParams()) {
		elem := key.GetIndexElem()
		name := elem.GetName()
		if expr := elem.GetExpr(); expr != nil {
			fields := expr.GetColumnRef().GetFields()
			if len(fields) != 1 || fields[0].GetString_() == nil {
				return migration{}, fmt.Errorf("%s has an expression key", info.label())
			}
			name = fields[0].GetString_().GetSval()
			if name == info.Table {
				return migration{}, fmt.Errorf("%s has an expression key", info.label())
			}
		}
		info.Columns = append(info.Columns, name)
	}
	if index.GetUnique() {
		table := info.table()
		return migration{changes: []columnChange{{column: table, risk: "adds a UNIQUE index to " + table.String()}}}, nil
	}
	if info.Method == "hash" {
		return migration{}, nil
	}
	if info.Method == "" {
		info.Method = "btree"
	}
	return migration{indexes: []indexCheck{info}}, nil
}

// classifyCreatedTable hands each foreign key to the replay, which reads the previous schema and
// the previous release's writes of the referenced table. A self-referencing key goes there too:
// the replay accepts it only when the previous release cannot reach the new table.
func classifyCreatedTable(create *pgquery.CreateStmt) (migration, error) {
	if create.GetPartbound() != nil || len(create.GetInhRelations()) != 0 {
		return migration{}, errUnclassified
	}
	var result migration
	child := create.GetRelation()
	walkSQL(create.ProtoReflect(), func(node protoreflect.ProtoMessage) {
		constraint, ok := node.(*pgquery.Constraint)
		if !ok || constraint.GetContype() != pgquery.ConstrType_CONSTR_FOREIGN {
			return
		}
		parent := constraint.GetPktable()
		fk := foreignKeyCheck{Schema: child.GetSchemaname(), Table: child.GetRelname(), ParentSchema: parent.GetSchemaname(), ParentTable: parent.GetRelname()}
		for _, name := range constraint.GetPkAttrs() {
			fk.ParentColumns = append(fk.ParentColumns, name.GetString_().GetSval())
		}
		result.foreignKeys = append(result.foreignKeys, fk)
	})
	return result, nil
}

func classifyAlter(table relation, cmd *pgquery.AlterTableCmd) ([]columnChange, bool) {
	c := column{relation: table, name: cmd.GetName()}
	var risk string
	switch cmd.GetSubtype() {
	case pgquery.AlterTableType_AT_DropColumn:
		if cmd.GetBehavior() != pgquery.DropBehavior_DROP_CASCADE {
			return []columnChange{{column: c}}, true
		}
		risk = "drops " + c.String() + " and dependent objects"
	case pgquery.AlterTableType_AT_AlterColumnType:
		risk = "changes the type of " + c.String()
	case pgquery.AlterTableType_AT_SetNotNull:
		risk = "requires a non-null value for " + c.String()
	case pgquery.AlterTableType_AT_AddColumn:
		def := cmd.GetDef().GetColumnDef()
		if def == nil {
			return nil, false
		}
		return classifyAddedColumn(table, def)
	case pgquery.AlterTableType_AT_AddConstraint:
		return classifyConstraint(table, cmd.GetDef().GetConstraint())
	case pgquery.AlterTableType_AT_DropNotNull:
		return nil, true
	default:
		return nil, false
	}
	return []columnChange{{column: c, risk: risk}}, true
}

func classifyAddedColumn(table relation, def *pgquery.ColumnDef) ([]columnChange, bool) {
	c := column{relation: table, name: def.GetColname()}
	required := def.GetIsNotNull()
	hasDefault, known := literalDefault(def.GetRawDefault())
	var changes []columnChange
	for _, node := range def.GetConstraints() {
		constraint := node.GetConstraint()
		switch constraint.GetContype() {
		case pgquery.ConstrType_CONSTR_NOTNULL:
			required = true
		case pgquery.ConstrType_CONSTR_DEFAULT:
			nonNull, classified := literalDefault(constraint.GetRawExpr())
			hasDefault = nonNull
			known = known && classified
		case pgquery.ConstrType_CONSTR_NULL:
		default:
			part, classified := classifyConstraint(table, constraint)
			changes = append(changes, part...)
			known = known && classified
		}
	}
	if required && !hasDefault {
		changes = append(changes, columnChange{column: c, risk: "adds a required column " + c.String() + " without a non-null default"})
	}
	return changes, known
}

func literalDefault(node *pgquery.Node) (nonNull, known bool) {
	if node == nil {
		return false, true
	}
	// Executing an expression while adding a column can modify existing state.
	literal := node.GetAConst()
	return literal != nil && !literal.GetIsnull(), literal != nil
}

func classifyConstraint(table relation, constraint *pgquery.Constraint) ([]columnChange, bool) {
	kind, ok := map[pgquery.ConstrType]string{
		pgquery.ConstrType_CONSTR_CHECK:     "CHECK",
		pgquery.ConstrType_CONSTR_UNIQUE:    "UNIQUE",
		pgquery.ConstrType_CONSTR_PRIMARY:   "PRIMARY KEY",
		pgquery.ConstrType_CONSTR_EXCLUSION: "EXCLUSION",
		pgquery.ConstrType_CONSTR_FOREIGN:   "FOREIGN KEY",
	}[constraint.GetContype()]
	if !ok {
		return nil, false
	}
	c := column{relation: table}
	return []columnChange{{column: c, risk: "adds a " + kind + " constraint to " + c.String()}}, true
}

func walkSQL(message protoreflect.Message, visit func(protoreflect.ProtoMessage)) {
	visit(message.Interface())
	message.Range(func(field protoreflect.FieldDescriptor, value protoreflect.Value) bool {
		if field.Kind() != protoreflect.MessageKind {
			return true
		}
		if field.IsList() {
			list := value.List()
			for i := range list.Len() {
				walkSQL(list.Get(i).Message(), visit)
			}
		} else {
			walkSQL(value.Message(), visit)
		}
		return true
	})
}

func queryReads(node *pgquery.Node, targets []columnChange) []column {
	aliases := map[relation]map[string]bool{}
	writes := map[relation]map[string]bool{}
	recordWrite := func(target *pgquery.RangeVar, fields []*pgquery.Node, positional bool) {
		if target == nil {
			return
		}
		table := tableOf(target)
		if writes[table] == nil {
			writes[table] = map[string]bool{}
		}
		if positional && len(fields) == 0 {
			writes[table]["*"] = true
		}
		for _, field := range fields {
			if target := field.GetResTarget(); target != nil {
				writes[table][target.GetName()] = true
			} else if name := field.GetString_(); name != nil {
				writes[table][name.GetSval()] = true
			}
		}
	}
	var refs []*pgquery.ColumnRef
	walkSQL(node.ProtoReflect(), func(message protoreflect.ProtoMessage) {
		switch item := message.(type) {
		case *pgquery.RangeVar:
			table := tableOf(item)
			alias := item.GetAlias().GetAliasname()
			if alias == "" {
				alias = table.table
			}
			if aliases[table] == nil {
				aliases[table] = map[string]bool{}
			}
			aliases[table][alias] = true
		case *pgquery.ColumnRef:
			refs = append(refs, item)
		case *pgquery.InsertStmt:
			recordWrite(item.GetRelation(), item.GetCols(), true)
			recordWrite(item.GetRelation(), item.GetOnConflictClause().GetTargetList(), false)
		case *pgquery.UpdateStmt:
			recordWrite(item.GetRelation(), item.GetTargetList(), false)
		case *pgquery.CopyStmt:
			recordWrite(item.GetRelation(), item.GetAttlist(), true)
		case *pgquery.MergeStmt:
			for _, clause := range item.GetMergeWhenClauses() {
				when := clause.GetMergeWhenClause()
				recordWrite(item.GetRelation(), when.GetTargetList(), when.GetCommandType() == pgquery.CmdType_CMD_INSERT)
			}
		}
	})
	var reads []column
	for _, change := range targets {
		c := change.column
		if writes[c.relation][c.name] || writes[c.relation]["*"] || c.name == "" && len(aliases[c.relation]) != 0 {
			reads = append(reads, c)
			continue
		}
		for _, ref := range refs {
			if readsColumn(ref, c, aliases[c.relation]) {
				reads = append(reads, c)
				break
			}
		}
	}
	return reads
}

func readsColumn(ref *pgquery.ColumnRef, c column, aliases map[string]bool) bool {
	if len(aliases) == 0 {
		return false
	}
	fields := ref.GetFields()
	if len(fields) == 0 {
		return false
	}
	name := fields[len(fields)-1]
	if name.GetAStar() == nil && name.GetString_().GetSval() != c.name {
		return false
	}
	switch len(fields) {
	case 1:
		return true
	case 2:
		return aliases[fields[0].GetString_().GetSval()]
	case 3:
		return fields[0].GetString_().GetSval() == c.schema && aliases[fields[1].GetString_().GetSval()]
	}
	return false
}
