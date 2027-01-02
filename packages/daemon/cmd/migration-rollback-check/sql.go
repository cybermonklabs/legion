//go:build cgo

package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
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
	column           column
	renameTo         string
	risk             string
	finding          string
	evaluated        column
	undecided        bool
	statementFinding bool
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

func classifyMigration(sql, earlier string) (migration, error) {
	return classifyMigrationAfter(sql, earlier, nil)
}

func classifyMigrationAfter(sql, earlier string, checked map[column]string) (migration, error) {
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return migration{}, fmt.Errorf("cannot parse migration SQL: %w\n%s", err, strings.TrimSpace(sql))
	}
	result := migration{checked: maps.Clone(checked)}
	if result.checked == nil {
		result.checked = make(map[column]string)
	}
	var problems []error
	temporaryTables := make(map[string]bool)
	created := make(map[string]bool)
	unsettled := earlier
	for _, statement := range parsed.GetStmts() {
		stmt := statement.GetStmt()
		if table := stmt.GetCreateStmt().GetRelation(); table != nil {
			schema := table.GetSchemaname()
			if schema == "pg_temp" || (schema == "" && table.GetRelpersistence() == "t") {
				temporaryTables[table.GetRelname()] = true
			}
		}
		checks := addedColumnChecks(stmt)
		for _, c := range checks {
			result.checked[c.column] = ""
		}
		part, refusal := classifyStatement(stmt)
		unrecordable := unrecordableChange(stmt)
		if unrecordable == "" {
			unrecordable = checkedDefaultChange(stmt, result.checked)
		}
		if unrecordable != "" {
			refusal = errors.New(unrecordable)
		}
		changes := part.changes
		for _, c := range checks {
			switch {
			case c.typeName != "" && created[c.typeName]:
				changes = append(changes, columnChange{column: column{relation: c.column.relation},
					risk: fmt.Sprintf("adds a CHECK constraint to %s whose type %s names a relation or type the migration creates, which PostgreSQL can find before pg_catalog's", c.column, c.typeName)})
			case c.typeName != "" && created["*"]:
				changes = append(changes, columnChange{column: column{relation: c.column.relation},
					risk: fmt.Sprintf("adds a CHECK constraint to %s whose type %s a relation that IMPORT FOREIGN SCHEMA of the migration creates in pg_temp can name, which PostgreSQL can find before pg_catalog's", c.column, c.typeName)})
			}
		}
		var settled []string
		settledColumns := make(map[column]bool)
		if unsettled != "" {
			falseFor := make(map[column]bool)
			for _, change := range changes {
				if change.evaluated != (column{}) && !change.undecided {
					falseFor[change.evaluated] = true
				}
			}
			for _, c := range checks {
				if !falseFor[c.column] {
					settled = append(settled, c.column.String())
					settledColumns[c.column] = true
				}
			}
		}
		named := len(settled) > 0 && unrecordable == ""
		settle := named && refusal == nil
		if named && refusal == nil {
			changes = slices.DeleteFunc(changes, func(change columnChange) bool { return change.undecided && settledColumns[change.evaluated] })
		}
		domains := domainTypes(stmt)
		ownFinding := domains != "" && refusal == nil && !settle
		if ownFinding {
			changes = append(changes, columnChange{column: column{relation: tableOf(stmt.GetAlterTableStmt().GetRelation())}, risk: domains, statementFinding: true})
		}
		first := len(result.changes)
		result.changes = append(result.changes, changes...)
		for _, name := range createdNames(stmt) {
			created[name] = true
		}
		renameChecked(stmt, result.checked)
		if refusal == nil && len(part.indexes) == 0 && !settle && !ownFinding {
			continue
		}
		text := statementText(sql, statement)
		finding := statementFinding(stmt, text)
		for i := first; i < len(result.changes); i++ {
			if result.changes[i].statementFinding {
				result.changes[i].finding = finding
			}
		}
		if ownFinding {
			if unsettled == "" {
				unsettled = "the refused statement " + finding
			}
			if result.lasting == "" {
				result.lasting = "the refused statement " + finding
			}
		}
		if settle {
			risk := fmt.Sprintf("adds a CHECK constraint to %s after %s, which can change how PostgreSQL reads the CHECK", strings.Join(settled, ", "), unsettled)
			if domains != "" {
				risk += "; the statement also " + domains
			}
			result.changes = append(result.changes, columnChange{column: column{relation: checks[0].column.relation}, finding: finding, risk: risk})
		}
		if refusal != nil {
			if domains != "" && unrecordable == "" {
				refusal = fmt.Errorf("%w; the statement also %s", refusal, domains)
			}
			if named {
				refusal = fmt.Errorf("%w; the statement also adds a CHECK constraint to %s after %s, which can change how PostgreSQL reads the CHECK", refusal, strings.Join(settled, ", "), unsettled)
			}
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

func statementText(sql string, statement *pgquery.RawStmt) string {
	start := int(statement.GetStmtLocation())
	end := start + int(statement.GetStmtLen())
	if end <= start || end > len(sql) {
		end = len(sql)
	}
	if end < len(sql) && sql[end] == ';' {
		end++
	}
	return strings.Trim(sql[start:end], " \t\n\r\f\v")
}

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

func domainTypes(stmt *pgquery.Node) string {
	alter := stmt.GetAlterTableStmt()
	if alter.GetObjtype() == pgquery.ObjectType_OBJECT_TYPE {
		return ""
	}
	var columns []string
	for _, command := range alter.GetCmds() {
		cmd := command.GetAlterTableCmd()
		def := cmd.GetDef().GetColumnDef()
		if cmd.GetSubtype() != pgquery.AlterTableType_AT_AddColumn || def == nil {
			continue
		}
		typ := def.GetTypeName()
		var names []string
		for _, name := range typ.GetNames() {
			names = append(names, name.GetString_().GetSval())
		}
		name := strings.Join(names, ".")
		switch {
		case len(typ.GetArrayBounds()) != 0:
		case len(names) == 2 && names[0] == "pg_catalog":
		case len(names) == 1 && serialTypes[name]:
		case len(names) == 1 && builtinTypes[name]:
		default:
			columns = append(columns, fmt.Sprintf("%s of type %s", column{relation: tableOf(alter.GetRelation()), name: def.GetColname()}, name))
		}
	}
	if len(columns) == 0 {
		return ""
	}
	return "adds " + strings.Join(columns, ", ") + ", and the rollback check does not read whether such a type is a domain whose constraints fail the value that an insert leaving the column out gives it"
}

var builtinTypes = func() map[string]bool {
	names := map[string]bool{}
	for _, name := range strings.Fields(`bool bytea char name int2 int4 int8 text oid tid xid xid8 cid json jsonb jsonpath xml
		point lseg path box polygon line circle float4 float8 money macaddr macaddr8 inet cidr bpchar varchar
		date time timetz timestamp timestamptz interval bit varbit numeric uuid pg_lsn tsvector tsquery
		regproc regprocedure regoper regoperator regclass regcollation regtype regrole regnamespace regconfig
		regdictionary refcursor txid_snapshot pg_snapshot int4range int8range numrange tsrange tstzrange daterange
		int4multirange int8multirange nummultirange tsmultirange tstzmultirange datemultirange`) {
		names[name] = true
	}
	return names
}()

var serialTypes = map[string]bool{"smallserial": true, "serial2": true, "serial": true, "serial4": true, "bigserial": true, "serial8": true}

func createdNames(stmt *pgquery.Node) []string {
	if explain := stmt.GetExplainStmt(); explain != nil && !explainRuns(explain) {
		return nil
	}
	temporary := func(schema string) bool { return schema == "pg_temp" || strings.HasPrefix(schema, "pg_temp_") }
	var names []string
	add := func(schema, name string) {
		if name != "" && (schema == "" || temporary(schema)) {
			names = append(names, name)
		}
	}
	addRelation := func(rel *pgquery.RangeVar) { add(rel.GetSchemaname(), rel.GetRelname()) }
	split := func(list []*pgquery.Node) (schema, name string) {
		if len(list) > 1 {
			schema = list[len(list)-2].GetString_().GetSval()
		}
		if len(list) > 0 {
			name = list[len(list)-1].GetString_().GetSval()
		}
		return schema, name
	}
	walkSQL(stmt.ProtoReflect(), func(message protoreflect.ProtoMessage) {
		switch node := message.(type) {
		case *pgquery.CreateStmt:
			addRelation(node.GetRelation())
		case *pgquery.IntoClause:
			addRelation(node.GetRel())
		case *pgquery.ViewStmt:
			addRelation(node.GetView())
		case *pgquery.CompositeTypeStmt:
			addRelation(node.GetTypevar())
		case *pgquery.CreateEnumStmt:
			add(split(node.GetTypeName()))
		case *pgquery.CreateDomainStmt:
			add(split(node.GetDomainname()))
		case *pgquery.DefineStmt:
			if node.GetKind() == pgquery.ObjectType_OBJECT_TYPE {
				add(split(node.GetDefnames()))
			}
		case *pgquery.CreateRangeStmt:
			add(split(node.GetTypeName()))
			for _, param := range node.GetParams() {
				if def := param.GetDefElem(); strings.EqualFold(def.GetDefname(), "multirange_type_name") {
					if typ := def.GetArg().GetTypeName(); typ != nil {
						add(split(typ.GetNames()))
					} else {
						add("", def.GetArg().GetString_().GetSval())
					}
				}
			}
		case *pgquery.RenameStmt:
			switch node.GetRenameType() {
			case pgquery.ObjectType_OBJECT_TABLE, pgquery.ObjectType_OBJECT_VIEW, pgquery.ObjectType_OBJECT_MATVIEW, pgquery.ObjectType_OBJECT_FOREIGN_TABLE:
				add(node.GetRelation().GetSchemaname(), node.GetNewname())
			case pgquery.ObjectType_OBJECT_TYPE, pgquery.ObjectType_OBJECT_DOMAIN:
				schema, _ := split(node.GetObject().GetList().GetItems())
				add(schema, node.GetNewname())
			}
		case *pgquery.AlterObjectSchemaStmt:
			if !temporary(node.GetNewschema()) {
				break
			}
			switch node.GetObjectType() {
			case pgquery.ObjectType_OBJECT_TABLE, pgquery.ObjectType_OBJECT_VIEW, pgquery.ObjectType_OBJECT_MATVIEW, pgquery.ObjectType_OBJECT_FOREIGN_TABLE:
				add(node.GetNewschema(), node.GetRelation().GetRelname())
			case pgquery.ObjectType_OBJECT_TYPE, pgquery.ObjectType_OBJECT_DOMAIN:
				_, name := split(node.GetObject().GetList().GetItems())
				add(node.GetNewschema(), name)
			}
		case *pgquery.ImportForeignSchemaStmt:
			if temporary(node.GetLocalSchema()) {
				names = append(names, "*")
			}
		}
	})
	return names
}

func explainRuns(explain *pgquery.ExplainStmt) bool {
	runs := false
	for _, option := range explain.GetOptions() {
		def := option.GetDefElem()
		if !strings.EqualFold(def.GetDefname(), "analyze") {
			continue
		}
		switch arg := def.GetArg(); {
		case arg.GetInteger() != nil:
			runs = arg.GetInteger().GetIval() != 0
		case arg.GetString_() != nil:
			runs = !slices.Contains([]string{"false", "off"}, strings.ToLower(arg.GetString_().GetSval()))
		default:
			runs = true
		}
	}
	return runs
}

func checkedOrigin(checked map[column]string, c column) (string, bool) {
	var origins []string
	for tracked, origin := range checked {
		if tracked.table == c.table && tracked.name == c.name {
			origins = append(origins, origin)
		}
	}
	if len(origins) == 0 {
		return "", false
	}
	return slices.Min(origins), true
}

func checkedDefaultChange(stmt *pgquery.Node, checked map[column]string) string {
	if seq := stmt.GetAlterSeqStmt(); seq != nil && len(checked) > 0 {
		name := seq.GetSequence().GetRelname()
		if schema := seq.GetSequence().GetSchemaname(); schema != "" {
			name = schema + "." + name
		}
		var columns []string
		for c := range checked {
			columns = append(columns, c.String())
		}
		slices.Sort(columns)
		return fmt.Sprintf("changes the options of sequence %s, which can be the identity sequence of %s, a column that a new migration adds with a CHECK", name, strings.Join(slices.Compact(columns), ", "))
	}
	alter := stmt.GetAlterTableStmt()
	for _, command := range alter.GetCmds() {
		cmd := command.GetAlterTableCmd()
		c := column{relation: tableOf(alter.GetRelation()), name: cmd.GetName()}
		origin, ok := checkedOrigin(checked, c)
		if !ok {
			continue
		}
		if origin == "" {
			origin = "this migration"
		}
		switch cmd.GetSubtype() {
		case pgquery.AlterTableType_AT_ColumnDefault:
			return fmt.Sprintf("changes the default of %s, and the rollback check read the CHECK that %s adds to that column against the default it was added with", c, origin)
		case pgquery.AlterTableType_AT_AlterColumnType:
			return fmt.Sprintf("changes the type of %s, and the rollback check read the CHECK that %s adds to that column for the type it was added with", c, origin)
		case pgquery.AlterTableType_AT_SetIdentity:
			for _, option := range cmd.GetDef().GetList().GetItems() {
				if option.GetDefElem().GetDefname() != "generated" {
					return fills(c, origin)
				}
			}
		case pgquery.AlterTableType_AT_AddIdentity, pgquery.AlterTableType_AT_DropIdentity,
			pgquery.AlterTableType_AT_SetExpression, pgquery.AlterTableType_AT_DropExpression:
			return fills(c, origin)
		}
	}
	return ""
}

func fills(c column, origin string) string {
	return fmt.Sprintf("changes how PostgreSQL fills %s in a row whose insert leaves it out, and the CHECK that %s adds to that column was read for how PostgreSQL filled it when it was added", c, origin)
}

func renameChecked(stmt *pgquery.Node, checked map[column]string) {
	rename := stmt.GetRenameStmt()
	if rename == nil {
		return
	}
	from := tableOf(rename.GetRelation())
	for tracked, origin := range maps.Clone(checked) {
		if tracked.table != from.table {
			continue
		}
		switch rename.GetRenameType() {
		case pgquery.ObjectType_OBJECT_COLUMN:
			if tracked.name == rename.GetSubname() {
				checked[column{relation: tracked.relation, name: rename.GetNewname()}] = origin
			}
		case pgquery.ObjectType_OBJECT_TABLE, pgquery.ObjectType_OBJECT_FOREIGN_TABLE:
			checked[column{relation: relation{schema: tracked.schema, table: rename.GetNewname()}, name: tracked.name}] = origin
		}
	}
}

func unrecordableChange(stmt *pgquery.Node) string {
	if change := inheritanceChange(stmt); change != "" {
		return change + ", which the rule for a CHECK on an added column assumes no table has"
	}
	if change := checkReadChange(stmt); change != "" {
		return change + ", which can change how PostgreSQL reads a CHECK"
	}
	return ""
}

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
			if node.GetObjtype() == pgquery.ObjectType_OBJECT_INDEX {
				break
			}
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

func statementFinding(stmt *pgquery.Node, text string) string {
	if trigger := stmt.GetCreateTrigStmt(); trigger != nil {
		return fmt.Sprintf("CREATE TRIGGER %s ON %s", trigger.GetTrigname(), column{relation: tableOf(trigger.GetRelation())})
	}
	sum := sha256.Sum256([]byte(text))
	return fmt.Sprintf("%s sha256:%s", statementKind(stmt), hex.EncodeToString(sum[:]))
}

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
		if alter.GetObjtype() == pgquery.ObjectType_OBJECT_TYPE {
			return nil, false
		}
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
	filled := false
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
		case pgquery.ConstrType_CONSTR_IDENTITY, pgquery.ConstrType_CONSTR_GENERATED:
			filled = true
			hasDefault = hasDefault || constraint.GetContype() == pgquery.ConstrType_CONSTR_IDENTITY
			known = false
		case pgquery.ConstrType_CONSTR_CHECK:
			checks = append(checks, constraint)
		default:
			part, classified := classifyConstraint(table, constraint)
			changes = append(changes, part...)
			known = known && classified
		}
	}
	for _, check := range checks {
		problem, falseForDefault, undecided := checkOnAddedColumn(c, def, defaultExpr, check.GetRawExpr())
		if problem == "" || filled && (falseForDefault || undecided) {
			continue
		}
		change := columnChange{column: column{relation: table}, undecided: undecided, risk: "adds a CHECK constraint to " + c.String() + " " + problem}
		if falseForDefault || undecided {
			change.evaluated = c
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
