//go:build cgo

package main

import (
	"errors"
	"fmt"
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
	schema := node.GetSchemaname()
	if schema == "" {
		schema = "public"
	}
	return relation{schema: schema, table: node.GetRelname()}
}

func changesInMigration(sql string) ([]columnChange, error) {
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return nil, fmt.Errorf("cannot parse migration SQL: %w\n%s", err, strings.TrimSpace(sql))
	}
	var changes []columnChange
	var problems []error
	for _, statement := range parsed.GetStmts() {
		part, known := classifyDDL(statement.GetStmt())
		changes = append(changes, part...)
		if !known {
			start := int(statement.GetStmtLocation())
			end := start + int(statement.GetStmtLen())
			if end <= start || end > len(sql) {
				end = len(sql)
			}
			if end < len(sql) && sql[end] == ';' {
				end++
			}
			problems = append(problems, fmt.Errorf("cannot classify migration statement: %s", strings.TrimSpace(sql[start:end])))
		}
	}
	return changes, errors.Join(problems...)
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
	case *pgquery.Node_IndexStmt:
		index := typed.IndexStmt
		if index.GetUnique() {
			c := column{relation: tableOf(index.GetRelation())}
			return []columnChange{{column: c, risk: "adds a UNIQUE index to " + c.String()}}, true
		}
		return nil, true
	case *pgquery.Node_CreateStmt:
		return classifyCreatedTable(typed.CreateStmt)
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

func classifyCreatedTable(create *pgquery.CreateStmt) ([]columnChange, bool) {
	if create.GetPartbound() != nil || len(create.GetInhRelations()) != 0 {
		return nil, false
	}
	var changes []columnChange
	table := column{relation: tableOf(create.GetRelation())}
	walkSQL(create.ProtoReflect(), func(node protoreflect.ProtoMessage) {
		constraint, ok := node.(*pgquery.Constraint)
		if !ok || constraint.GetContype() != pgquery.ConstrType_CONSTR_FOREIGN {
			return
		}
		parent := column{relation: tableOf(constraint.GetPktable())}
		if parent != table {
			changes = append(changes, columnChange{column: parent, risk: fmt.Sprintf("%s adds a FOREIGN KEY referencing %s", table, parent)})
		}
	})
	return changes, true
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
