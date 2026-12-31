//go:build cgo

package main

import (
	"crypto/sha256"
	"encoding/hex"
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
	// undecided marks a refusal of a CHECK on an added column that the CHECK evaluator cannot decide
	// for the column's default with PostgreSQL's built-in types and operators. After a refused
	// statement that can change how PostgreSQL reads the CHECK, a record's audit decides it instead.
	undecided bool
	// falseFor is the added column whose CHECK the evaluator decides is false for its default. No
	// record can accept that refusal, whatever statement comes before it.
	falseFor column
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
	schema := node.GetSchemaname()
	if schema == "" {
		schema = "public"
	}
	return relation{schema: schema, table: node.GetRelname()}
}

// classifyMigration classifies each statement of a migration. earlier names a refused statement of
// an earlier migration in the candidate whose effect can last past that migration, or is "".
func classifyMigration(sql, earlier string) (migration, error) {
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return migration{}, fmt.Errorf("cannot parse migration SQL: %w\n%s", err, strings.TrimSpace(sql))
	}
	var result migration
	var problems []error
	temporaryTables := make(map[string]bool)
	// created holds the names of relations and types the migration has created where an
	// unqualified type name can find them before pg_catalog's: in pg_temp, which PostgreSQL searches
	// first for types, or in a schema the search path can name.
	created := make(map[string]bool)
	// The CHECK evaluator reads types and operators as PostgreSQL's built-in ones. A refused
	// statement that a record accepts, other than CREATE TRIGGER, can change that: a DO block, a
	// CREATE OPERATOR or CAST. A SET lasts only to the end of its migration, since the migration's
	// session ends with DISCARD ALL; any other such statement can last into later migrations. A CHECK
	// on an added column after one then refuses on its own, and an audit of its statement's finding
	// decides it in place of the evaluator, unless the evaluator decides it is false for the column's
	// default: that refusal stays, and no record can accept it. A change of the search path refuses
	// with no finding.
	unsettled := earlier
	for _, statement := range parsed.GetStmts() {
		stmt := statement.GetStmt()
		if table := stmt.GetCreateStmt().GetRelation(); table != nil {
			schema := table.GetSchemaname()
			if schema == "pg_temp" || (schema == "" && table.GetRelpersistence() == "t") {
				temporaryTables[table.GetRelname()] = true
			}
		}
		part, refusal := classifyStatement(stmt)
		unrecordable := unrecordableChange(stmt)
		if unrecordable != "" {
			refusal = errors.New(unrecordable)
		}
		checks := addedColumnChecks(stmt)
		changes := part.changes
		for _, c := range checks {
			if c.typeName != "" && created[c.typeName] {
				changes = append(changes, columnChange{column: column{relation: c.column.relation},
					risk: fmt.Sprintf("adds a CHECK constraint to %s whose type %s names a relation or type the migration creates, which PostgreSQL can find before pg_catalog's", c.column, c.typeName)})
			}
		}
		// settled names the added columns with a CHECK that, after an earlier refused statement, take
		// this statement's finding: each one but a column with a CHECK the evaluator decides is false.
		var settled []string
		if refusal == nil && unsettled != "" {
			falseFor := make(map[column]bool)
			for _, change := range changes {
				if change.falseFor != (column{}) {
					falseFor[change.falseFor] = true
				}
			}
			for _, c := range checks {
				if !falseFor[c.column] {
					settled = append(settled, c.column.String())
				}
			}
		}
		settle := len(settled) > 0
		if settle {
			changes = slices.DeleteFunc(changes, func(change columnChange) bool { return change.undecided })
		}
		result.changes = append(result.changes, changes...)
		if name := createdName(stmt); name != "" {
			created[name] = true
		}
		if refusal == nil && len(part.indexes) == 0 && !settle {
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
		// PostgreSQL's scanner skips these bytes alone; other white space can be part of a token.
		text := strings.Trim(sql[start:end], " \t\n\r\f\v")
		finding := statementFinding(stmt, text)
		if settle {
			result.changes = append(result.changes, columnChange{column: column{relation: checks[0].column.relation}, finding: finding,
				risk: fmt.Sprintf("adds a CHECK constraint to %s after %s, which can change how PostgreSQL reads the CHECK", strings.Join(settled, ", "), unsettled)})
		}
		if refusal != nil {
			problem := fmt.Errorf("%w: %s\nrecord finding: %s", refusal, text, finding)
			refused := statementRefusal{finding: finding, err: problem}
			if unrecordable != "" {
				problem = fmt.Errorf("%s, so no record can accept it: %s", unrecordable, text)
				refused = statementRefusal{err: problem}
			}
			problems = append(problems, problem)
			result.refusals = append(result.refusals, refused)
			if stmt.GetCreateTrigStmt() == nil && unsettled == "" {
				unsettled = "the refused statement " + finding
			}
			if stmt.GetCreateTrigStmt() == nil && stmt.GetVariableSetStmt() == nil && result.lasting == "" {
				result.lasting = "the refused statement " + finding
			}
		}
		for _, index := range part.indexes {
			index.SQL = text
			index.EarlierTempTable = index.Schema == "" && temporaryTables[index.Table]
			result.indexes = append(result.indexes, index)
		}
	}
	return result, errors.Join(problems...)
}

// addedCheck is a column that an ALTER TABLE adds with a CHECK constraint, and the column's type
// name where the statement writes it without a schema.
type addedCheck struct {
	column   column
	typeName string
}

func addedColumnChecks(stmt *pgquery.Node) []addedCheck {
	alter := stmt.GetAlterTableStmt()
	var checks []addedCheck
	for _, command := range alter.GetCmds() {
		cmd := command.GetAlterTableCmd()
		def := cmd.GetDef().GetColumnDef()
		if cmd.GetSubtype() != pgquery.AlterTableType_AT_AddColumn || def == nil {
			continue
		}
		for _, node := range def.GetConstraints() {
			if node.GetConstraint().GetContype() != pgquery.ConstrType_CONSTR_CHECK {
				continue
			}
			check := addedCheck{column: column{relation: tableOf(alter.GetRelation()), name: def.GetColname()}}
			if names := def.GetTypeName().GetNames(); len(names) == 1 {
				check.typeName = names[0].GetString_().GetSval()
			}
			checks = append(checks, check)
			break
		}
	}
	return checks
}

// createdName is the name of the relation or type a statement creates or renames a relation to
// without a schema, or in the session's temporary schema, which PostgreSQL searches for types before
// pg_catalog: by the alias pg_temp or by its own name pg_temp_N. Otherwise it is "".
func createdName(stmt *pgquery.Node) string {
	var schema, name string
	switch {
	case stmt.GetCreateStmt() != nil:
		schema, name = stmt.GetCreateStmt().GetRelation().GetSchemaname(), stmt.GetCreateStmt().GetRelation().GetRelname()
	case stmt.GetViewStmt() != nil:
		schema, name = stmt.GetViewStmt().GetView().GetSchemaname(), stmt.GetViewStmt().GetView().GetRelname()
	case stmt.GetCompositeTypeStmt() != nil:
		schema, name = stmt.GetCompositeTypeStmt().GetTypevar().GetSchemaname(), stmt.GetCompositeTypeStmt().GetTypevar().GetRelname()
	case stmt.GetCreateEnumStmt() != nil:
		names := stmt.GetCreateEnumStmt().GetTypeName()
		if len(names) == 2 {
			schema = names[0].GetString_().GetSval()
		}
		if len(names) > 0 {
			name = names[len(names)-1].GetString_().GetSval()
		}
	case stmt.GetRenameStmt() != nil:
		// A relation keeps its schema when renamed, and its row type takes the new name.
		switch rename := stmt.GetRenameStmt(); rename.GetRenameType() {
		case pgquery.ObjectType_OBJECT_TABLE, pgquery.ObjectType_OBJECT_VIEW, pgquery.ObjectType_OBJECT_MATVIEW:
			schema, name = rename.GetRelation().GetSchemaname(), rename.GetNewname()
		}
	}
	if schema != "" && schema != "pg_temp" && !strings.HasPrefix(schema, "pg_temp_") {
		return ""
	}
	return name
}

// unrecordableChange says why no record can accept a statement, or is "": it can change how
// PostgreSQL reads a CHECK (checkReadChange), or it adds an inheritance child or a partition
// (inheritanceChange), which the rule for a CHECK on an added column assumes no table has.
func unrecordableChange(stmt *pgquery.Node) string {
	if change := inheritanceChange(stmt); change != "" {
		return change + ", which the rule for a CHECK on an added column assumes no table has"
	}
	if change := checkReadChange(stmt); change != "" {
		return change + ", which can change how PostgreSQL reads a CHECK"
	}
	return ""
}

// inheritanceChange says how a statement creates an inheritance child or a partition, or makes a
// table one, or is "". The rule for a CHECK on an added column reads the default of the table the
// column is added to, but PostgreSQL also adds the CHECK to each child of that table, and a child
// that already has a column of that name keeps its own default. No table of the previous release
// has a child, so the rule holds while no new migration adds one. A procedural statement that adds
// one stays a refusal that a record's audit decides.
func inheritanceChange(stmt *pgquery.Node) string {
	tables := func(nodes []*pgquery.Node) string {
		var names []string
		for _, node := range nodes {
			names = append(names, column{relation: tableOf(node.GetRangeVar())}.String())
		}
		return strings.Join(names, ", ")
	}
	var change string
	walkSQL(stmt.ProtoReflect(), func(message protoreflect.ProtoMessage) {
		if change != "" {
			return
		}
		switch node := message.(type) {
		case *pgquery.CreateStmt:
			table := column{relation: tableOf(node.GetRelation())}
			switch {
			case node.GetPartbound() != nil:
				change = fmt.Sprintf("creates %s as a partition of %s", table, tables(node.GetInhRelations()))
			case len(node.GetInhRelations()) > 0:
				change = fmt.Sprintf("creates %s as an inheritance child of %s", table, tables(node.GetInhRelations()))
			}
		case *pgquery.AlterTableStmt:
			table := column{relation: tableOf(node.GetRelation())}
			for _, command := range node.GetCmds() {
				if change != "" {
					break
				}
				cmd := command.GetAlterTableCmd()
				switch cmd.GetSubtype() {
				case pgquery.AlterTableType_AT_AddInherit:
					change = fmt.Sprintf("makes %s an inheritance child of %s", table, column{relation: tableOf(cmd.GetDef().GetRangeVar())})
				case pgquery.AlterTableType_AT_AttachPartition:
					change = fmt.Sprintf("attaches %s as a partition of %s", column{relation: tableOf(cmd.GetDef().GetPartitionCmd().GetName())}, table)
				}
			}
		}
	})
	return change
}

// checkReadChange says how a statement can change what the CHECK evaluator assumes, or is "": it
// sets the search path, for its session or for sessions that start later, or it names a system
// catalog as the target of a write, since the catalogs hold the settings sessions start with and the
// operators, casts and types a CHECK uses. A function's own SET search_path clause applies only
// while the function runs, so it is no such change. Of a DO block or function body, which is
// procedural text, only the name search_path is read. A write that reaches a catalog through a view,
// rule or trigger, and a procedural statement that does not name search_path, stay refusals that a
// record's audit decides.
func checkReadChange(stmt *pgquery.Node) string {
	setsPath := func(set *pgquery.VariableSetStmt) bool {
		return set != nil && (strings.EqualFold(set.GetName(), "search_path") || set.GetKind() == pgquery.VariableSetKind_VAR_RESET_ALL)
	}
	switch {
	case setsPath(stmt.GetVariableSetStmt()):
		return "sets or resets search_path"
	case setsPath(stmt.GetAlterRoleSetStmt().GetSetstmt()), setsPath(stmt.GetAlterDatabaseSetStmt().GetSetstmt()), setsPath(stmt.GetAlterSystemStmt().GetSetstmt()):
		return "sets or resets the search_path that later sessions start with"
	case bodyNamesSearchPath(stmt.GetDoStmt().GetArgs()), bodyNamesSearchPath(stmt.GetCreateFunctionStmt().GetOptions()):
		return "has a body that names search_path, whose effect the rollback check cannot read"
	}
	var change string
	writes := func(target *pgquery.RangeVar) {
		schema, name := target.GetSchemaname(), target.GetRelname()
		switch {
		case change != "":
		case schema == "pg_catalog":
			change = "writes the system catalog pg_catalog." + name
		case schema == "" && strings.HasPrefix(name, "pg_"):
			// Where a catalog has the name, PostgreSQL finds it in pg_catalog unless a temporary table
			// has it too; where none has, an ordinary table can.
			change = "writes " + name + ", a name without a schema that can be a system catalog's (write the schema of a table that is not one)"
		}
	}
	walkSQL(stmt.ProtoReflect(), func(message protoreflect.ProtoMessage) {
		switch node := message.(type) {
		case *pgquery.FuncCall:
			names := node.GetFuncname()
			if change != "" || len(names) == 0 || names[len(names)-1].GetString_().GetSval() != "set_config" {
				return
			}
			var setting *pgquery.String
			if args := node.GetArgs(); len(args) > 0 {
				setting = args[0].GetAConst().GetSval()
			}
			if setting == nil {
				change = "calls set_config with a setting name that is not a literal"
			} else if strings.EqualFold(setting.GetSval(), "search_path") {
				change = "calls set_config on search_path"
			}
		case *pgquery.InsertStmt:
			writes(node.GetRelation())
		case *pgquery.UpdateStmt:
			writes(node.GetRelation())
		case *pgquery.DeleteStmt:
			writes(node.GetRelation())
		case *pgquery.MergeStmt:
			writes(node.GetRelation())
		case *pgquery.CopyStmt:
			if node.GetIsFrom() {
				writes(node.GetRelation())
			}
		case *pgquery.TruncateStmt:
			for _, relation := range node.GetRelations() {
				writes(relation.GetRangeVar())
			}
		}
	})
	return change
}

// bodyNamesSearchPath says whether the AS option of a DO block or function names search_path.
func bodyNamesSearchPath(options []*pgquery.Node) bool {
	for _, option := range options {
		elem := option.GetDefElem()
		if elem.GetDefname() != "as" {
			continue
		}
		texts := []*pgquery.Node{elem.GetArg()}
		if list := elem.GetArg().GetList(); list != nil {
			texts = list.GetItems()
		}
		for _, text := range texts {
			if strings.Contains(strings.ToLower(text.GetString_().GetSval()), "search_path") {
				return true
			}
		}
	}
	return false
}

// statementFinding names a refused statement for a record: a trigger by its name and table, and any
// other statement by its kind and the SHA-256 of its exact text, so that a record accepts only that
// statement, and only once.
func statementFinding(stmt *pgquery.Node, text string) string {
	if trigger := stmt.GetCreateTrigStmt(); trigger != nil {
		return fmt.Sprintf("CREATE TRIGGER %s ON %s", trigger.GetTrigname(), column{relation: tableOf(trigger.GetRelation())})
	}
	sum := sha256.Sum256([]byte(text))
	return fmt.Sprintf("%s sha256:%s", statementKind(stmt), hex.EncodeToString(sum[:]))
}

// statementKind is the syntax kind of a statement, from the parse tree's node name: SET for
// variable_set_stmt (SET and RESET), DO for do_stmt, ALTER TABLE for alter_table_stmt.
func statementKind(stmt *pgquery.Node) string {
	message := stmt.ProtoReflect()
	field := message.WhichOneof(message.Descriptor().Oneofs().ByName("node"))
	if field == nil {
		return "STATEMENT"
	}
	name := strings.TrimSuffix(string(field.Name()), "_stmt")
	if name == "variable_set" {
		return "SET"
	}
	return strings.ToUpper(strings.ReplaceAll(name, "_", " "))
}

func classifyStatement(node *pgquery.Node) (migration, error) {
	if index := node.GetIndexStmt(); index != nil {
		return classifyIndex(index)
	}
	changes, known := classifyDDL(node)
	result := migration{changes: changes}
	if !known {
		return result, errors.New("cannot classify migration statement")
	}
	return result, nil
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
			var columns []string
			for _, attribute := range constraint.GetPkAttrs() {
				columns = append(columns, attribute.GetString_().GetSval())
			}
			changes = append(changes, columnChange{column: parent, risk: fmt.Sprintf("%s adds a FOREIGN KEY referencing %s", table, parent),
				finding: fmt.Sprintf("FOREIGN KEY %s REFERENCES %s (%s)", table, parent, strings.Join(columns, ", "))})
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
	defaultExpr := def.GetRawDefault()
	hasDefault, known := literalDefault(defaultExpr)
	var checks []*pgquery.Constraint
	var changes []columnChange
	for _, node := range def.GetConstraints() {
		constraint := node.GetConstraint()
		switch constraint.GetContype() {
		case pgquery.ConstrType_CONSTR_NOTNULL:
			required = true
		case pgquery.ConstrType_CONSTR_DEFAULT:
			defaultExpr = constraint.GetRawExpr()
			nonNull, classified := literalDefault(defaultExpr)
			hasDefault = nonNull
			known = known && classified
		case pgquery.ConstrType_CONSTR_NULL:
		case pgquery.ConstrType_CONSTR_CHECK:
			checks = append(checks, constraint)
		default:
			part, classified := classifyConstraint(table, constraint)
			changes = append(changes, part...)
			known = known && classified
		}
	}
	// A column constraint may come before the DEFAULT, so the checks wait for the whole definition.
	for _, check := range checks {
		problem, falseForDefault, undecided := checkOnAddedColumn(c, def, defaultExpr, check.GetRawExpr())
		if problem == "" {
			continue
		}
		change := columnChange{column: column{relation: table}, undecided: undecided, risk: "adds a CHECK constraint to " + c.String() + " " + problem}
		if falseForDefault {
			change.falseFor = c
		}
		changes = append(changes, change)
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
