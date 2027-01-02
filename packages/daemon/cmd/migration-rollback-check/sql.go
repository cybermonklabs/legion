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
	column   column
	renameTo string
	risk     string
	finding  string
	// evaluated is the added column of a CHECK that the CHECK evaluator decides is false for the
	// column's default, or cannot decide (undecided), with PostgreSQL's built-in types and operators.
	// No record can accept a false one, whatever statement comes before it. After a refused statement
	// that can change how PostgreSQL reads a CHECK, a record's audit decides an undecided one instead,
	// unless its column also has a false one.
	evaluated column
	undecided bool
	// statementFinding says the change takes its statement's finding, which a record can accept.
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

// classifyMigration classifies each statement of a migration. earlier names a refused statement of
// an earlier migration in the candidate whose effect can last past that migration, or is "".
func classifyMigration(sql, earlier string) (migration, error) {
	return classifyMigrationAfter(sql, earlier, nil, nil, nil)
}

// classifyMigrationAfter classifies a migration after the earlier new migrations of the candidate.
// checked maps each column that one of them adds with a CHECK to the path of that migration. The
// result's checked maps each such column after this migration, under its name then, and each column
// this migration adds with a CHECK to "". existing holds the names of the relations and types that the
// previous release has in public: those its migrations leave there (previousNames) and those its
// daemon's Go source gives at run time (runtimeNames), and atRunTime holds the latter.
func classifyMigrationAfter(sql, earlier string, checked map[column]string, existing, atRunTime map[string]bool) (migration, error) {
	parsed, err := pgquery.Parse(sql)
	if err != nil {
		return migration{}, fmt.Errorf("cannot parse migration SQL: %w\n%s", err, strings.TrimSpace(sql))
	}
	result := migration{checked: maps.Clone(checked)}
	if result.checked == nil {
		result.checked = make(map[column]string)
	}
	var problems []error
	// temporaryTables holds the tables that the migration's earlier statements made in pg_temp and did
	// not end, which PostgreSQL finds first for a table named with no schema. It follows them as
	// publicNames follows a previous migration's: a DROP TABLE that names one with no schema or in
	// pg_temp ends it, and so do DISCARD TEMP and DISCARD ALL; a rename keeps it in pg_temp under its
	// new name. PostgreSQL moves no table into or out of pg_temp, so a SET SCHEMA changes nothing here.
	// A later statement that names an ended table with no schema names a table of another schema on the
	// search path, as shadowOf and the index checks then read it.
	temporaryTables := make(map[string]bool)
	// created holds the names of relations and types the migration has created where an
	// unqualified type name can find them before pg_catalog's: in pg_temp, which PostgreSQL searches
	// first for types, or in a schema the search path can name. "*" stands for the tables of an
	// IMPORT FOREIGN SCHEMA into pg_temp.
	created := make(map[string]bool)
	// The CHECK evaluator reads types and operators as PostgreSQL's built-in ones. A refused
	// statement that a record accepts, other than CREATE TRIGGER, can change that: a DO block, a
	// CREATE OPERATOR or CAST. A SET lasts only to the end of its migration, since the migration's
	// session ends with DISCARD ALL; any other such statement can last into later migrations. A CHECK
	// on an added column after one then refuses on its own, and an audit of its statement's finding
	// decides it in place of the evaluator, unless the evaluator decides it is false for the column's
	// default: that refusal stays, and no record can accept it. Where the statement refuses only for a
	// relation it creates elsewhere than public or a name it takes (shadowOf), its refusal names the
	// CHECK too, since a record takes the statement's finding once. A change of the search path refuses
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
		if drop := stmt.GetDropStmt(); drop.GetRemoveType() == pgquery.ObjectType_OBJECT_TABLE {
			for _, object := range drop.GetObjects() {
				names := object.GetList().GetItems()
				if len(names) == 1 || len(names) == 2 && names[0].GetString_().GetSval() == "pg_temp" {
					delete(temporaryTables, names[len(names)-1].GetString_().GetSval())
				}
			}
		}
		if rename := stmt.GetRenameStmt(); rename.GetRenameType() == pgquery.ObjectType_OBJECT_TABLE {
			rel := rename.GetRelation()
			if schema := rel.GetSchemaname(); (schema == "" || schema == "pg_temp") && temporaryTables[rel.GetRelname()] {
				delete(temporaryTables, rel.GetRelname())
				temporaryTables[rename.GetNewname()] = true
			}
		}
		if target := stmt.GetDiscardStmt().GetTarget(); target == pgquery.DiscardMode_DISCARD_TEMP || target == pgquery.DiscardMode_DISCARD_ALL {
			clear(temporaryTables)
		}
		checks := addedColumnChecks(stmt)
		for _, c := range checks {
			result.checked[c.column] = ""
		}
		part, classified, shadow := classifyStatement(stmt, existing, atRunTime, temporaryTables)
		refusal := classified
		if shadow != nil {
			refusal = shadow
			if classified != nil {
				refusal = fmt.Errorf("%w; %w", shadow, classified)
			}
		}
		unrecordable := unrecordableChange(stmt)
		if unrecordable == "" {
			unrecordable = checkedDefaultChange(stmt, result.checked)
		}
		if unrecordable != "" {
			refusal = errors.New(unrecordable)
		}
		// onlyShadow says the statement refuses only for what shadowOf finds, with its finding.
		onlyShadow := shadow != nil && classified == nil && unrecordable == ""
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
		// settled names the added columns with a CHECK that, after an earlier refused statement, take
		// this statement's finding: each one but a column with a CHECK the evaluator decides is false.
		// Their undecided CHECKs need no refusal of their own.
		var settled []string
		settledColumns := make(map[column]bool)
		if (refusal == nil || onlyShadow) && unsettled != "" {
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
		settle := len(settled) > 0
		if settle {
			changes = slices.DeleteFunc(changes, func(change columnChange) bool { return change.undecided && settledColumns[change.evaluated] })
		}
		domains := domainTypes(stmt)
		// A refused or settled statement names these columns in its own refusal instead, since a
		// record takes a finding once.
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
		for i := first; i < len(result.changes); i++ {
			if result.changes[i].statementFinding {
				result.changes[i].finding = finding
			}
		}
		// A column of a type that can be a domain refuses with this finding, and a record that accepts it
		// lets the domain's CHECK run, which can change how PostgreSQL reads a later CHECK.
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
			if onlyShadow {
				refusal = fmt.Errorf("%w; the statement also %s", refusal, risk)
			} else {
				if domains != "" {
					risk += "; the statement also " + domains
				}
				result.changes = append(result.changes, columnChange{column: column{relation: checks[0].column.relation}, finding: finding, risk: risk})
			}
		}
		if refusal != nil {
			if domains != "" && unrecordable == "" {
				refusal = fmt.Errorf("%w; the statement also %s", refusal, domains)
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

// domainTypes names the columns an ALTER TABLE adds whose type the check cannot show is free of
// domain constraints, or is "". When PostgreSQL adds a column, it checks the column's default, or
// NULL, against the column's type, except a domain's constraints, which it checks only against the
// rows the table holds, and an empty table holds none; a previous daemon's insert that leaves the
// column out then fails them. A type is free of them when it is an array, whose elements PostgreSQL
// checks when it adds the column, a type in pg_catalog, which holds no domain, a serial type, which
// PostgreSQL makes an integer type with a sequence's default before it looks up any type, or a
// built-in type named without a schema: PostgreSQL finds such a name in pg_catalog before any schema
// but pg_temp, and when the migration's session ends with DISCARD ALL, it drops each type in pg_temp
// with every column of that type, so no previous daemon inserts into a column of a domain in pg_temp.
// A composite or enum type the migration creates is not free of them: a statement the check accepts
// can run code, such as a domain's CHECK or an index's operator class, that renames the type and
// creates a domain under its name.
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

// builtinTypes are the names of PostgreSQL's built-in base, range and multirange types in pg_catalog
// that a column can have, as a statement writes them without a schema; the parser qualifies the
// SQL-standard names, such as bigint or boolean, with pg_catalog itself.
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

// serialTypes are the names that PostgreSQL reads as an integer type with a sequence's default when
// a column's type is written as one of them without a schema.
var serialTypes = map[string]bool{"smallserial": true, "serial2": true, "serial": true, "serial4": true, "bigserial": true, "serial8": true}

// createdNames are the names of the relations and types a statement creates, or renames or moves a
// relation or type to, without a schema or in a temporary schema (temporarySchema), which PostgreSQL
// searches for types before pg_catalog where it is the session's own. A relation has a row type of
// its own name: a table, also one that CREATE TABLE AS or SELECT INTO makes, a view, a materialized
// view, a foreign table or a composite type. The names of the tables that IMPORT FOREIGN SCHEMA into
// that schema makes are not in the text, so it gives "*". An EXPLAIN creates nothing unless it runs
// its statement.
func createdNames(stmt *pgquery.Node) []string {
	if explain := stmt.GetExplainStmt(); explain != nil && !explainRuns(explain) {
		return nil
	}
	var names []string
	add := func(schema, name string) {
		if name != "" && (schema == "" || temporarySchema(schema)) {
			names = append(names, name)
		}
	}
	addRelation := func(rel *pgquery.RangeVar) { add(rel.GetSchemaname(), rel.GetRelname()) }
	// split is the schema and name of a qualified name, a list of strings.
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
			// A relation or type keeps its schema when renamed, and a relation's row type takes the
			// new name.
			switch node.GetRenameType() {
			case pgquery.ObjectType_OBJECT_TABLE, pgquery.ObjectType_OBJECT_VIEW, pgquery.ObjectType_OBJECT_MATVIEW, pgquery.ObjectType_OBJECT_FOREIGN_TABLE:
				add(node.GetRelation().GetSchemaname(), node.GetNewname())
			case pgquery.ObjectType_OBJECT_TYPE, pgquery.ObjectType_OBJECT_DOMAIN:
				schema, _ := split(node.GetObject().GetList().GetItems())
				add(schema, node.GetNewname())
			}
		case *pgquery.AlterObjectSchemaStmt:
			if !temporarySchema(node.GetNewschema()) {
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
			if temporarySchema(node.GetLocalSchema()) {
				names = append(names, "*")
			}
		}
	})
	return names
}

// temporarySchema says whether schema names a temporary schema: pg_temp, which is the session's own,
// or a temporary schema by its own name pg_temp_N. PostgreSQL creates a relation in a pg_temp_N only
// for the session whose schema it is and fails the statement otherwise, so a relation there is in
// the session's own. A type that is not a relation, such as an enum, it creates in any schema where
// the role may create, and a superuser may create in another session's pg_temp_N, which that session
// searches first for a type named with no schema. createdNames keeps each name in a pg_temp_N, since
// the schema can be the session's own; shadowOf refuses such a type, since it can be another's.
func temporarySchema(schema string) bool {
	return schema == "pg_temp" || strings.HasPrefix(schema, "pg_temp_")
}

// explainRuns says whether an EXPLAIN runs its statement: whether its last ANALYZE option has no
// value or a value other than one PostgreSQL reads as false.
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

// checkedOrigin is the migration that adds a column in checked with the table and column names of c,
// in any schema, or "" for this one, and whether there is one. A table without a schema resolves by
// the search path, and a table keeps its name when it moves to another schema, so the schema is not
// compared.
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

// checkedDefaultChange says how a statement changes the default, type, identity or generated
// expression of a column in checked, a column that the candidate adds with a CHECK, or is "". The
// rule for a CHECK on an added column reads the CHECK for the type and default the column is added
// with, and a record's audit reads it for the values PostgreSQL fills in then, so a later change can
// fail it.
func checkedDefaultChange(stmt *pgquery.Node, checked map[column]string) string {
	// An identity column's sequence has a name PostgreSQL picks, which the check cannot tell from the
	// text, so a change of any sequence's options can be a change of how PostgreSQL fills such a column.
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
				// SET GENERATED changes which explicit values PostgreSQL takes; the same sequence fills the column.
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

// renameChecked adds the new name of a column in checked, or of its table, that a statement renames.
// It keeps the old name too, since the schema is not compared: a rename of another schema's table
// of that name must not drop the column.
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

// unrecordableChange says why no record can accept a statement, or is "": it adds an inheritance
// child or a partition (inheritanceChange), which the rule for a CHECK on an added column assumes no
// table has, it lets a schema come before public (schemaChange), or it can change how PostgreSQL
// reads a CHECK (checkReadChange).
func unrecordableChange(stmt *pgquery.Node) string {
	if change := inheritanceChange(stmt); change != "" {
		return change + ", which the rule for a CHECK on an added column assumes no table has"
	}
	if change := schemaChange(stmt); change != "" {
		return change + ", after which it can come before public on the search path \"$user\", public, where each later statement that names no schema, also in a later migration, creates its relation or type, which no audit of this migration can check"
	}
	if change := checkReadChange(stmt); change != "" {
		return change + ", which can change how PostgreSQL reads a CHECK"
	}
	return ""
}

// schemaChange says how a statement creates or renames a schema, or makes a role the owner of a
// schema other than public or grants a role a privilege on one, or is "". A schema other than public
// can come before public on the daemon's search path "$user", public: PostgreSQL searches only the
// schemas that the session's role may use, and creates a relation or type whose statement names no
// schema in the first of them. The store's migrations name no schema, and CREATE TABLE IF NOT EXISTS
// with no schema then creates an empty table in that schema with no error. An audit of one migration
// cannot check the later ones, so no record accepts such a statement. A REVOKE lets no role search a
// schema it did not search before.
func schemaChange(stmt *pgquery.Node) string {
	switch {
	case stmt.GetCreateSchemaStmt() != nil:
		return "creates a schema"
	case stmt.GetRenameStmt().GetRenameType() == pgquery.ObjectType_OBJECT_SCHEMA:
		return "renames schema " + stmt.GetRenameStmt().GetSubname()
	}
	if owner := stmt.GetAlterOwnerStmt(); owner.GetObjectType() == pgquery.ObjectType_OBJECT_SCHEMA {
		if name := owner.GetObject().GetString_().GetSval(); name != "public" {
			return "changes the owner of schema " + name
		}
	}
	if grant := stmt.GetGrantStmt(); grant.GetIsGrant() && grant.GetObjtype() == pgquery.ObjectType_OBJECT_SCHEMA {
		for _, object := range grant.GetObjects() {
			if name := object.GetString_().GetSval(); name != "public" {
				return "grants a privilege on schema " + name
			}
		}
	}
	return ""
}

// inheritanceChange says how a statement creates an inheritance child or a partition, or makes a
// table one, or is "". The rule for a CHECK on an added column reads the default of the table the
// column is added to, but PostgreSQL also adds the CHECK to each child of that table, and a child
// that already has a column of that name keeps its own default. No table of the previous release
// has a child, so the rule holds while no new migration adds one. ALTER INDEX ... ATTACH PARTITION
// attaches an index to a partitioned index and adds no table. A procedural statement that adds one
// stays a refusal that a record's audit decides.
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

// classifyStatement classifies one statement of a migration, and gives apart from that classification
// why the statement can hide a relation or type of the previous release (shadowOf), or gives in public
// a name that the previous daemon gives at run time, atRunTime (givesRunTimeName), which a record can
// accept with the statement's finding. The second reason follows the first where the statement has
// both, such as a CREATE with no schema of a name that the previous daemon gives at run time, which
// existing holds too. temporary holds the tables that the migration's earlier statements created as
// temporary.
func classifyStatement(node *pgquery.Node, existing, atRunTime, temporary map[string]bool) (migration, error, error) {
	var result migration
	var err error
	if index := node.GetIndexStmt(); index != nil {
		result, err = classifyIndex(index)
	} else {
		changes, known := classifyDDL(node)
		result = migration{changes: changes}
		if !known {
			err = errors.New("cannot classify migration statement")
		}
	}
	shadow := shadowOf(node, existing, temporary)
	switch runTime := givesRunTimeName(node, atRunTime, temporary); {
	case runTime == nil:
	case shadow == nil:
		shadow = runTime
	default:
		shadow = fmt.Errorf("%w; %w", shadow, runTime)
	}
	return result, err, shadow
}

// givesRunTimeName refuses a statement that gives a relation or type in public a name of atRunTime, the
// names that the previous daemon's Go source gives at run time (runtimeNames), in any form that
// publicNames reads from the statement alone: a CREATE of a relation or type in public or with no
// schema, such as a table or an index, the index of a named PRIMARY KEY, UNIQUE or EXCLUDE constraint
// or the sequence that SEQUENCE NAME names in a CREATE TABLE or an ALTER TABLE, or a RENAME TO, RENAME
// CONSTRAINT or SET SCHEMA public. On a database where that daemon has not run yet, such as a fresh
// one, the name is free, so the statement succeeds, and the daemon then cannot create what it names
// there, such as an index of claims, and runs without it. The reason names each such name, in order. An
// index on one of temporary, the temporary tables that the migration has created before it, is in
// pg_temp.
func givesRunTimeName(node *pgquery.Node, atRunTime, temporary map[string]bool) error {
	given := map[string]bool{}
	publicNames(node, given, map[[2]string]indexOwner{}, maps.Clone(temporary))
	var reasons []string
	for _, name := range slices.Sorted(maps.Keys(given)) {
		if atRunTime[name] {
			reasons = append(reasons, fmt.Sprintf("takes the name %s in public, a name that the previous daemon gives at run time: on a database where that daemon has not run yet, such as a fresh one, the statement succeeds, and the previous daemon then runs without its own %s", name, name))
		}
	}
	if len(reasons) == 0 {
		return nil
	}
	return errors.New(strings.Join(reasons, "; "))
}

// shadowOf says why a statement can hide a relation or type that the previous release names without a
// schema, or gives nil. The daemon's store sets no search_path, so its sessions use PostgreSQL's
// default, "$user", public, and a deployment's connection string can put other schemas before public.
// A schema there that has a relation or type a new migration creates hides a relation or type of
// public that the previous release names without a schema. The check cannot know the role or the
// connection string, so each relation or type that the statement creates in a schema it names other
// than public refuses (createdRelations). So does each that it creates with no schema, unless that is
// temporary, where the previous release has its name in public, existing (previousNames): in public
// the statement fails, or with IF NOT EXISTS does nothing, so it takes effect only where PostgreSQL
// finds a schema before public, such as the role's own, made outside the migrations. A statement that
// creates or renames a schema, or lets a role search or create in one, refuses with no finding in
// classifyMigrationAfter (schemaChange).
func shadowOf(node *pgquery.Node, existing, temporary map[string]bool) error {
	var elsewhere, reasons []string
	for _, created := range createdRelations(node, temporary) {
		switch schema := created.schema; {
		case schema == "":
			if created.name != "" && !created.temporary && existing[created.name] {
				reasons = append(reasons, fmt.Sprintf("creates %s with no schema, a name that the previous release has in public, where the statement fails or does nothing, so it takes effect only in a schema before public on the search path \"$user\", public, where it hides the previous release's %s", created.name, created.name))
			}
		case schema == "public", schema == "pg_temp", temporarySchema(schema) && created.relation:
		case temporarySchema(schema):
			reasons = append(reasons, fmt.Sprintf("creates %s in %s, a temporary schema that can be another session's, which that session searches first for a type named with no schema", created.object, schema))
		default:
			elsewhere = append(elsewhere, created.object)
		}
	}
	if len(elsewhere) > 0 {
		reasons = append([]string{fmt.Sprintf("creates %s in a schema other than public, which can come before public on the search path \"$user\", public and take a name that the previous release writes without a schema", strings.Join(elsewhere, ", "))}, reasons...)
	}
	if len(reasons) == 0 {
		return nil
	}
	return errors.New(strings.Join(reasons, "; "))
}

// createdRelation is a relation or type that a statement creates. schema is the schema that the
// statement names for it, or "" where it names none: for an index, and for a sequence whose name has
// no schema, the schema that the statement names for its table, where PostgreSQL puts it. name is its
// name, or "" where PostgreSQL chooses one that the schema does not have yet. object names it in a
// refusal. relation says it is a relation, which an enum is not. temporary says it is in the session's
// own temporary schema, as a temporary table or view is, and an index or a sequence of one.
type createdRelation struct {
	schema, name, object string
	relation, temporary  bool
}

// createdRelations lists the relations and types that a statement creates in a schema it can name:
// the table, view or type that a CREATE TABLE, a CREATE VIEW or a CREATE TYPE of an enum or a composite
// type creates, the index that a CREATE INDEX creates, and, in a CREATE TABLE or an ALTER TABLE, the
// index of each PRIMARY KEY, UNIQUE or EXCLUDE constraint and the sequence that an identity column
// names with SEQUENCE NAME. An ALTER TABLE also lists such an index and the sequence of a serial or
// identity column where PostgreSQL chooses the name, since it creates them in the table's schema; a
// CREATE TABLE lists the table, in that schema, instead. temporary holds the tables that the
// migration's earlier statements created as temporary, which PostgreSQL finds first for a table named
// with no schema. A quoted name that holds a dot names no schema.
func createdRelations(node *pgquery.Node, temporary map[string]bool) []createdRelation {
	var created []createdRelation
	qualified := func(schema, name string) string {
		if schema == "" {
			return name
		}
		return schema + "." + name
	}
	// table describes the table rel, a temporary one where temp says so or rel is.
	table := func(rel *pgquery.RangeVar, temp bool) createdRelation {
		schema := rel.GetSchemaname()
		return createdRelation{schema, rel.GetRelname(), qualified(schema, rel.GetRelname()), true, temp || rel.GetRelpersistence() == "t"}
	}
	// owned adds what constraint creates with table, in its schema: the index of a PRIMARY KEY, UNIQUE
	// or EXCLUDE constraint, and the sequence of an identity constraint on the column colname. unnamed
	// says to add one whose name PostgreSQL chooses too.
	owned := func(table createdRelation, constraint *pgquery.Constraint, colname string, unnamed bool) {
		switch constraint.GetContype() {
		case pgquery.ConstrType_CONSTR_PRIMARY, pgquery.ConstrType_CONSTR_UNIQUE, pgquery.ConstrType_CONSTR_EXCLUSION:
			switch name := constraint.GetConname(); {
			case name != "":
				created = append(created, createdRelation{table.schema, name, fmt.Sprintf("index %s on %s", name, table.object), true, table.temporary})
			case unnamed:
				created = append(created, createdRelation{table.schema, "", "an index on " + table.object, true, table.temporary})
			}
		case pgquery.ConstrType_CONSTR_IDENTITY:
			var names []*pgquery.Node
			for _, option := range constraint.GetOptions() {
				if def := option.GetDefElem(); def.GetDefname() == "sequence_name" {
					names = def.GetArg().GetList().GetItems()
				}
			}
			switch {
			case len(names) > 1:
				schema, name := names[len(names)-2].GetString_().GetSval(), names[len(names)-1].GetString_().GetSval()
				created = append(created, createdRelation{schema, name, "sequence " + qualified(schema, name), true, false})
			case len(names) == 1:
				name := names[0].GetString_().GetSval()
				created = append(created, createdRelation{table.schema, name, "sequence " + qualified(table.schema, name), true, table.temporary})
			case unnamed:
				created = append(created, createdRelation{table.schema, "", "the sequence of " + table.object + "." + colname, true, table.temporary})
			}
		}
	}
	// columnDef adds what the column def creates with table: the sequence of a serial column, whose name
	// PostgreSQL chooses, where unnamed says so, and what each of its constraints creates.
	columnDef := func(table createdRelation, def *pgquery.ColumnDef, unnamed bool) {
		names := def.GetTypeName().GetNames()
		if unnamed && len(names) == 1 && serialTypes[names[0].GetString_().GetSval()] {
			created = append(created, createdRelation{table.schema, "", "the sequence of " + table.object + "." + def.GetColname(), true, table.temporary})
		}
		for _, constraint := range def.GetConstraints() {
			owned(table, constraint.GetConstraint(), def.GetColname(), unnamed)
		}
	}
	switch typed := node.GetNode().(type) {
	case *pgquery.Node_CreateStmt:
		create := table(typed.CreateStmt.GetRelation(), false)
		created = append(created, create)
		for _, element := range typed.CreateStmt.GetTableElts() {
			if def := element.GetColumnDef(); def != nil {
				columnDef(create, def, false)
			} else if constraint := element.GetConstraint(); constraint != nil {
				owned(create, constraint, "", false)
			}
		}
	case *pgquery.Node_ViewStmt:
		created = append(created, table(typed.ViewStmt.GetView(), false))
	case *pgquery.Node_CompositeTypeStmt:
		created = append(created, table(typed.CompositeTypeStmt.GetTypevar(), false))
	case *pgquery.Node_CreateEnumStmt:
		names := typed.CreateEnumStmt.GetTypeName()
		var schema string
		if len(names) > 1 {
			schema = names[len(names)-2].GetString_().GetSval()
		}
		if len(names) > 0 {
			name := names[len(names)-1].GetString_().GetSval()
			created = append(created, createdRelation{schema, name, qualified(schema, name), false, false})
		}
	case *pgquery.Node_IndexStmt:
		rel := typed.IndexStmt.GetRelation()
		index := table(rel, rel.GetSchemaname() == "" && temporary[rel.GetRelname()])
		index.name, index.object = typed.IndexStmt.GetIdxname(), "an index on "+index.object
		if index.name != "" {
			index.object = fmt.Sprintf("index %s on %s", index.name, qualified(rel.GetSchemaname(), rel.GetRelname()))
		}
		created = append(created, index)
	case *pgquery.Node_AlterTableStmt:
		alter := typed.AlterTableStmt
		if alter.GetObjtype() == pgquery.ObjectType_OBJECT_TYPE {
			break
		}
		rel := alter.GetRelation()
		altered := table(rel, rel.GetSchemaname() == "" && temporary[rel.GetRelname()])
		for _, command := range alter.GetCmds() {
			cmd := command.GetAlterTableCmd()
			switch cmd.GetSubtype() {
			case pgquery.AlterTableType_AT_AddColumn:
				if def := cmd.GetDef().GetColumnDef(); def != nil {
					columnDef(altered, def, true)
				}
			case pgquery.AlterTableType_AT_AddIdentity:
				owned(altered, cmd.GetDef().GetConstraint(), cmd.GetName(), true)
			case pgquery.AlterTableType_AT_AddConstraint:
				owned(altered, cmd.GetDef().GetConstraint(), "", true)
			}
		}
	}
	return created
}

// previousNames are the names of the relations and types that the store migrations of the previous
// release, by path, leave in public, read in the order Migrate applies them: each that a statement
// creates, or renames or moves a relation or type to, with no schema or in public, and that no later
// statement drops, renames or moves away. A temporary relation is in pg_temp until its migration's
// session ends with DISCARD ALL. A DO block or a function body can create one that the check cannot
// read.
func previousNames(files map[string]string) (map[string]bool, error) {
	names := make(map[string]bool)
	indexes := make(map[[2]string]indexOwner)
	for _, filename := range migrationOrder(slices.Collect(maps.Keys(files))) {
		parsed, err := pgquery.Parse(files[filename])
		if err != nil {
			return nil, fmt.Errorf("cannot parse previous migration %s: %w", filename, err)
		}
		temporary := make(map[string]bool)
		for _, statement := range parsed.GetStmts() {
			publicNames(statement.GetStmt(), names, indexes, temporary)
		}
		for index := range indexes {
			if index[0] == "pg_temp" {
				delete(indexes, index)
			}
		}
	}
	return names, nil
}

// indexOwner is the table, by its schema and its name, of an index or a sequence that publicNames
// records, and whether the index is that of a PRIMARY KEY, UNIQUE or EXCLUDE constraint.
type indexOwner struct {
	schema, table string
	constraint    bool
}

// publicNames applies one statement of a previous migration to names, the relations and types in
// public; to indexes, the owner of each index that a CREATE INDEX made, and of each index of a named
// PRIMARY KEY, UNIQUE or EXCLUDE constraint and each sequence that an identity column named with
// SEQUENCE NAME that a CREATE TABLE or an ALTER TABLE made with its table (createdRelations), by the
// schema and the name of the index or the sequence; and to temporary, the relations and types that the
// migration made in pg_temp. It adds each name that the statement creates, or renames or moves a
// relation or type to, with no schema or in public, and removes each that it drops, renames or moves
// away. A name with no schema that temporary holds is the one in pg_temp, which PostgreSQL searches
// first, so a DROP, rename or move of it, or an index on it, leaves public as it is. Such an index or
// sequence goes with its table, also a sequence in another schema than the table's, as in PostgreSQL: a
// DROP of the table removes it, a rename of the table keeps it, and a SET SCHEMA of the table moves it.
// A DROP CONSTRAINT drops the index of the constraint, and a RENAME CONSTRAINT renames it, but an index
// that a CREATE INDEX made and a sequence stay, since a foreign key or CHECK constraint on the table
// can have the same name; the new name of a RENAME CONSTRAINT of a constraint with no index here counts
// too, since a constraint that a statement made elsewhere can have an index, but not on a temporary
// table, where a name in temporary would hide a table of public from a later statement. An index or a
// sequence of a name that its schema has already fails, or with IF NOT EXISTS does nothing, so it
// changes nothing here; names does not tell a type from a relation, so a type's name in public counts
// too, although an index can take it. A DROP ... CASCADE removes nothing else that depends on what it
// drops, such as a view, and an ALTER TABLE that drops a column or an identity keeps the index or the
// sequence of the column.
func publicNames(stmt *pgquery.Node, names map[string]bool, indexes map[[2]string]indexOwner, temporary map[string]bool) {
	// made is the schema where the statement creates what it names in schema: public where it names
	// none, and pg_temp for a temporary relation or in a temporary schema.
	made := func(schema string, temp bool) string {
		switch {
		case temp || temporarySchema(schema):
			return "pg_temp"
		case schema == "":
			return "public"
		}
		return schema
	}
	// found is the schema of the relation or type that the statement names as schema.name.
	found := func(schema, name string) string {
		if schema == "" && temporary[name] {
			return "pg_temp"
		}
		return made(schema, false)
	}
	split := func(list []*pgquery.Node) (schema, name string) {
		if len(list) > 1 {
			schema = list[len(list)-2].GetString_().GetSval()
		}
		if len(list) > 0 {
			name = list[len(list)-1].GetString_().GetSval()
		}
		return schema, name
	}
	add := func(schema, name string) {
		switch {
		case name == "":
		case schema == "public":
			names[name] = true
		case schema == "pg_temp":
			temporary[name] = true
		}
	}
	remove := func(schema, name string) {
		switch schema {
		case "public":
			delete(names, name)
		case "pg_temp":
			delete(temporary, name)
		}
	}
	// on lists the indexes that a CREATE INDEX made on the table schema.table.
	on := func(schema, table string) [][2]string {
		var of [][2]string
		for index, owner := range indexes {
			if owner.schema == schema && owner.table == table {
				of = append(of, index)
			}
		}
		return of
	}
	// relocate renames or moves the relation schema.name to toSchema.toName, with each index on it,
	// and keeps the table of an index that it renames.
	relocate := func(schema, name, toSchema, toName string) {
		remove(schema, name)
		add(toSchema, toName)
		if owner, ok := indexes[[2]string{schema, name}]; ok {
			delete(indexes, [2]string{schema, name})
			indexes[[2]string{toSchema, toName}] = owner
		}
		for _, index := range on(schema, name) {
			owner, at := indexes[index], index[0]
			if toSchema != schema {
				at = toSchema
			}
			delete(indexes, index)
			remove(index[0], index[1])
			indexes[[2]string{at, index[1]}] = indexOwner{toSchema, toName, owner.constraint}
			add(at, index[1])
		}
	}
	// drop removes the relation schema.name and each index on it.
	drop := func(schema, name string) {
		remove(schema, name)
		delete(indexes, [2]string{schema, name})
		for _, index := range on(schema, name) {
			delete(indexes, index)
			remove(index[0], index[1])
		}
	}
	own := func(schema, name string, owner indexOwner) {
		_, indexed := indexes[[2]string{schema, name}]
		taken := indexed || schema == "public" && names[name] || schema == "pg_temp" && temporary[name]
		if name != "" && !taken {
			indexes[[2]string{schema, name}] = owner
			add(schema, name)
		}
	}
	owned := func(rel *pgquery.RangeVar, schema string) {
		for _, created := range createdRelations(stmt, temporary) {
			if created.name != rel.GetRelname() || created.schema != rel.GetSchemaname() {
				own(made(created.schema, created.temporary), created.name, indexOwner{schema, rel.GetRelname(), strings.HasPrefix(created.object, "index ")})
			}
		}
	}
	relation := func(rel *pgquery.RangeVar) {
		add(made(rel.GetSchemaname(), rel.GetRelpersistence() == "t"), rel.GetRelname())
	}
	typeNamed := func(list []*pgquery.Node) {
		schema, name := split(list)
		add(made(schema, false), name)
	}
	relations := map[pgquery.ObjectType]bool{pgquery.ObjectType_OBJECT_TABLE: true, pgquery.ObjectType_OBJECT_VIEW: true, pgquery.ObjectType_OBJECT_MATVIEW: true,
		pgquery.ObjectType_OBJECT_FOREIGN_TABLE: true, pgquery.ObjectType_OBJECT_INDEX: true, pgquery.ObjectType_OBJECT_SEQUENCE: true}
	types := map[pgquery.ObjectType]bool{pgquery.ObjectType_OBJECT_TYPE: true, pgquery.ObjectType_OBJECT_DOMAIN: true}
	switch typed := stmt.GetNode().(type) {
	case *pgquery.Node_CreateStmt:
		rel := typed.CreateStmt.GetRelation()
		relation(rel)
		owned(rel, made(rel.GetSchemaname(), rel.GetRelpersistence() == "t"))
	case *pgquery.Node_CreateForeignTableStmt:
		relation(typed.CreateForeignTableStmt.GetBaseStmt().GetRelation())
	case *pgquery.Node_CreateTableAsStmt:
		relation(typed.CreateTableAsStmt.GetInto().GetRel())
	case *pgquery.Node_ViewStmt:
		relation(typed.ViewStmt.GetView())
	case *pgquery.Node_CreateSeqStmt:
		relation(typed.CreateSeqStmt.GetSequence())
	case *pgquery.Node_IndexStmt:
		table := typed.IndexStmt.GetRelation()
		schema := found(table.GetSchemaname(), table.GetRelname())
		own(schema, typed.IndexStmt.GetIdxname(), indexOwner{schema, table.GetRelname(), false})
	case *pgquery.Node_AlterTableStmt:
		table := typed.AlterTableStmt.GetRelation()
		schema := found(table.GetSchemaname(), table.GetRelname())
		for _, command := range typed.AlterTableStmt.GetCmds() {
			cmd := command.GetAlterTableCmd()
			if cmd.GetSubtype() == pgquery.AlterTableType_AT_DropConstraint && indexes[[2]string{schema, cmd.GetName()}] == (indexOwner{schema, table.GetRelname(), true}) {
				drop(schema, cmd.GetName())
			}
		}
		owned(table, schema)
	case *pgquery.Node_CompositeTypeStmt:
		relation(typed.CompositeTypeStmt.GetTypevar())
	case *pgquery.Node_CreateEnumStmt:
		typeNamed(typed.CreateEnumStmt.GetTypeName())
	case *pgquery.Node_CreateDomainStmt:
		typeNamed(typed.CreateDomainStmt.GetDomainname())
	case *pgquery.Node_CreateRangeStmt:
		typeNamed(typed.CreateRangeStmt.GetTypeName())
	case *pgquery.Node_DefineStmt:
		if typed.DefineStmt.GetKind() == pgquery.ObjectType_OBJECT_TYPE {
			typeNamed(typed.DefineStmt.GetDefnames())
		}
	case *pgquery.Node_RenameStmt:
		rename := typed.RenameStmt
		switch {
		case relations[rename.GetRenameType()]:
			schema := found(rename.GetRelation().GetSchemaname(), rename.GetRelation().GetRelname())
			relocate(schema, rename.GetRelation().GetRelname(), schema, rename.GetNewname())
		case rename.GetRenameType() == pgquery.ObjectType_OBJECT_TABCONSTRAINT:
			table := rename.GetRelation()
			schema := found(table.GetSchemaname(), table.GetRelname())
			if indexes[[2]string{schema, rename.GetSubname()}] == (indexOwner{schema, table.GetRelname(), true}) {
				relocate(schema, rename.GetSubname(), schema, rename.GetNewname())
			} else if schema != "pg_temp" {
				add(schema, rename.GetNewname())
			}
		case types[rename.GetRenameType()]:
			schema, name := split(rename.GetObject().GetList().GetItems())
			schema = found(schema, name)
			remove(schema, name)
			add(schema, rename.GetNewname())
		}
	case *pgquery.Node_AlterObjectSchemaStmt:
		// PostgreSQL moves nothing into or out of a temporary schema.
		move := typed.AlterObjectSchemaStmt
		to := made(move.GetNewschema(), false)
		switch {
		case relations[move.GetObjectType()]:
			name := move.GetRelation().GetRelname()
			if from := found(move.GetRelation().GetSchemaname(), name); from != "pg_temp" && to != "pg_temp" {
				relocate(from, name, to, name)
			}
		case types[move.GetObjectType()]:
			schema, name := split(move.GetObject().GetList().GetItems())
			if from := found(schema, name); from != "pg_temp" && to != "pg_temp" {
				remove(from, name)
				add(to, name)
			}
		}
	case *pgquery.Node_DropStmt:
		dropped := typed.DropStmt
		switch {
		case relations[dropped.GetRemoveType()]:
			for _, object := range dropped.GetObjects() {
				schema, name := split(object.GetList().GetItems())
				drop(found(schema, name), name)
			}
		case types[dropped.GetRemoveType()]:
			for _, object := range dropped.GetObjects() {
				schema, name := split(object.GetTypeName().GetNames())
				remove(found(schema, name), name)
			}
		}
	}
}

func classifyDDL(node *pgquery.Node) ([]columnChange, bool) {
	switch typed := node.GetNode().(type) {
	case *pgquery.Node_AlterTableStmt:
		alter := typed.AlterTableStmt
		// ALTER TYPE ... ADD, DROP or ALTER ATTRIBUTE parses as an ALTER TABLE of the type. A previous
		// release that casts a row to the type then fails, so it refuses for a record's audit.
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
			// PostgreSQL fills an identity or generated column itself, in place of a default, so the
			// statement refuses, and a record's audit of the values it fills in can accept it. Only an
			// identity's sequence gives a value that is never NULL; a generated expression can give NULL.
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
	// A column constraint may come before the DEFAULT, so the checks wait for the whole definition.
	for _, check := range checks {
		problem, falseForDefault, undecided := checkOnAddedColumn(c, def, defaultExpr, check.GetRawExpr())
		// The evaluator's verdict on the default of a filled column reads no value an insert takes; the
		// statement's own refusal covers its CHECK. What the CHECK reads still refuses on its own.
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
