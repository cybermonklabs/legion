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
		checks := addedColumnChecks(stmt)
		for _, c := range checks {
			result.checked[c.column] = ""
		}
		part, refusal := classifyStatement(stmt, existing, atRunTime, temporaryTables)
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
		// settled names the added columns with a CHECK that, after an earlier refused statement, take
		// this statement's finding: each one but a column with a CHECK the evaluator decides is false.
		// Their undecided CHECKs need no refusal of their own.
		var settled []string
		settledColumns := make(map[column]bool)
		if refusal == nil && unsettled != "" {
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
			if domains != "" {
				risk += "; the statement also " + domains
			}
			result.changes = append(result.changes, columnChange{column: column{relation: checks[0].column.relation}, finding: finding, risk: risk})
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
// the schema can be the session's own; createdIn refuses such a type, since it can be another's.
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

// classifyStatement classifies one statement of a migration. The daemon's store sets no search_path,
// so its sessions use PostgreSQL's default, "$user", public, and a deployment's connection string can
// put other schemas before public. A schema there that has a relation or type a new migration creates
// hides a relation or type of public that the previous release names without a schema. The check
// cannot know the role or the connection string, so a statement that creates a relation or type in a
// schema it names other than public refuses (createdIn), with a finding that a record can accept
// after an audit, and keeps its other refusals. So does a CREATE TABLE, VIEW or TYPE that names no
// schema and creates a name that the previous release has in public, existing (previousNames and
// runtimeNames): in public it fails, or with IF NOT EXISTS does nothing, so it takes effect only where
// PostgreSQL finds a schema before public, such as the role's own, made outside the migrations. A
// statement in any form that gives a relation or type in public a name that the previous daemon gives
// at run time, atRunTime, refuses with a finding too (givesRunTimeName), with that reason after any
// other of the schema, such as that of a CREATE with no schema of one of existing, where temporary
// holds the temporary tables that the migration has created before it. A statement that creates or
// renames a schema, or lets a role search or create in one, refuses with no finding in
// classifyMigrationAfter (schemaChange).
func classifyStatement(node *pgquery.Node, existing, atRunTime, temporary map[string]bool) (migration, error) {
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
	var shadow error
	switch schema, object, relation := createdIn(node); {
	case schema == "":
		if name := unqualifiedCreate(node); name != "" && existing[name] {
			shadow = fmt.Errorf("creates %s with no schema, a name that the previous release has in public, where the statement fails or does nothing, so it takes effect only in a schema before public on the search path \"$user\", public, where it hides the previous release's %s", name, name)
		}
	case schema == "public", schema == "pg_temp", temporarySchema(schema) && relation:
	case temporarySchema(schema):
		shadow = fmt.Errorf("creates %s in %s, a temporary schema that can be another session's, which that session searches first for a type named with no schema", object, schema)
	default:
		shadow = fmt.Errorf("creates %s in a schema other than public, which can come before public on the search path \"$user\", public and take a name that the previous release writes without a schema", object)
	}
	switch runTime := givesRunTimeName(node, atRunTime, temporary); {
	case runTime == nil:
	case shadow == nil:
		shadow = runTime
	default:
		shadow = fmt.Errorf("%w; %w", shadow, runTime)
	}
	switch {
	case shadow == nil:
		return result, err
	case err != nil:
		return result, fmt.Errorf("%w; %w", shadow, err)
	}
	return result, shadow
}

// givesRunTimeName refuses a statement that gives a relation or type in public a name of atRunTime,
// the names that the previous daemon's Go source gives at run time (runtimeNames), in any form that
// publicNames reads from the statement alone: a CREATE of a relation or type in public or with no
// schema, such as a table or an index, or a RENAME TO or SET SCHEMA public. On a database where that
// daemon has not run yet, such as a fresh one, the name is free, so the statement succeeds, and the
// daemon then cannot create what it names there, such as an index of claims, and runs without it. An
// index on one of temporary, the temporary tables that the migration has created before it, is in
// pg_temp.
func givesRunTimeName(node *pgquery.Node, atRunTime, temporary map[string]bool) error {
	given := map[string]bool{}
	publicNames(node, given, map[[2]string]string{}, maps.Clone(temporary))
	for _, name := range slices.Sorted(maps.Keys(given)) {
		if atRunTime[name] {
			return fmt.Errorf("takes the name %s in public, a name that the previous daemon gives at run time: on a database where that daemon has not run yet, such as a fresh one, the statement succeeds, and the previous daemon then runs without its own %s", name, name)
		}
	}
	return nil
}

// unqualifiedCreate returns the name of the table, view or type that a CREATE TABLE, CREATE VIEW, or
// CREATE TYPE of an enum or a composite type creates where the statement names no schema, or "". A
// temporary table or view is in the session's own temporary schema, so it gives "".
func unqualifiedCreate(node *pgquery.Node) string {
	relation := func(rel *pgquery.RangeVar) string {
		if rel.GetSchemaname() != "" || rel.GetRelpersistence() == "t" {
			return ""
		}
		return rel.GetRelname()
	}
	switch typed := node.GetNode().(type) {
	case *pgquery.Node_CreateStmt:
		return relation(typed.CreateStmt.GetRelation())
	case *pgquery.Node_ViewStmt:
		return relation(typed.ViewStmt.GetView())
	case *pgquery.Node_CompositeTypeStmt:
		return relation(typed.CompositeTypeStmt.GetTypevar())
	case *pgquery.Node_CreateEnumStmt:
		if names := typed.CreateEnumStmt.GetTypeName(); len(names) == 1 {
			return names[0].GetString_().GetSval()
		}
	}
	return ""
}

// previousNames are the names of the relations and types that the store migrations of the previous
// release, by path, leave in public, read in the order Migrate applies them: each that a statement
// creates, or renames or moves a relation or type to, with no schema or in public, and that no later
// statement drops, renames or moves away. A temporary relation is in pg_temp, and lasts only to the end
// of its migration, whose session ends with DISCARD ALL. A DO block or a function body can create one
// that the check cannot read.
func previousNames(files map[string]string) (map[string]bool, error) {
	names := make(map[string]bool)
	indexes := make(map[[2]string]string)
	for _, filename := range migrationOrder(slices.Collect(maps.Keys(files))) {
		parsed, err := pgquery.Parse(files[filename])
		if err != nil {
			return nil, fmt.Errorf("cannot parse previous migration %s: %w", filename, err)
		}
		temporary := make(map[string]bool)
		for _, statement := range parsed.GetStmts() {
			publicNames(statement.GetStmt(), names, indexes, temporary)
		}
	}
	return names, nil
}

// publicNames applies one statement of a previous migration to names, the relations and types in
// public, and to indexes, the table of each index that a CREATE INDEX names, by the schema and the name
// of the index. It adds each name that the statement creates, or renames or moves a relation or type
// to, with no schema or in public, and removes each that it drops, renames or moves away. An index goes
// with its table, as in PostgreSQL: a DROP of the table removes it, a rename of the table keeps it, and
// a SET SCHEMA of the table moves it. A DROP ... CASCADE removes nothing else that depends on what it
// drops, such as a view. It adds each relation that the statement creates in the session's temporary
// schema, pg_temp, to temporary in place of names, with each index on a table there, which PostgreSQL
// creates in pg_temp too. PostgreSQL searches pg_temp first for a relation named with no schema, so a
// relation that a statement names with no schema, the table of a CREATE INDEX or what a DROP, a rename
// or a SET SCHEMA acts on, is in pg_temp where it is one of temporary.
func publicNames(stmt *pgquery.Node, names map[string]bool, indexes map[[2]string]string, temporary map[string]bool) {
	schemaOf := func(schema string) string {
		switch {
		case schema == "":
			return "public"
		case temporarySchema(schema):
			return "pg_temp"
		}
		return schema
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
		if name != "" && schemaOf(schema) == "public" {
			names[name] = true
		}
	}
	remove := func(schema, name string) {
		switch schemaOf(schema) {
		case "public":
			delete(names, name)
		case "pg_temp":
			delete(temporary, name)
		}
	}
	put := func(schema, name string) {
		if schemaOf(schema) == "pg_temp" {
			temporary[name] = true
			return
		}
		add(schema, name)
	}
	resolve := func(schema, name string) string {
		if schema == "" && temporary[name] {
			return "pg_temp"
		}
		return schema
	}
	// on lists the indexes that a CREATE INDEX made on the table schema.table.
	on := func(schema, table string) [][2]string {
		var found [][2]string
		for index, of := range indexes {
			if index[0] == schemaOf(schema) && of == table {
				found = append(found, index)
			}
		}
		return found
	}
	// relocate renames or moves the relation schema.name to toSchema.toName, with each index on it,
	// and keeps the table of an index that it renames.
	relocate := func(schema, name, toSchema, toName string) {
		remove(schema, name)
		put(toSchema, toName)
		if table, ok := indexes[[2]string{schemaOf(schema), name}]; ok {
			delete(indexes, [2]string{schemaOf(schema), name})
			indexes[[2]string{schemaOf(toSchema), toName}] = table
		}
		for _, index := range on(schema, name) {
			delete(indexes, index)
			remove(schema, index[1])
			indexes[[2]string{schemaOf(toSchema), index[1]}] = toName
			put(toSchema, index[1])
		}
	}
	// drop removes the relation schema.name and each index on it.
	drop := func(schema, name string) {
		remove(schema, name)
		delete(indexes, [2]string{schemaOf(schema), name})
		for _, index := range on(schema, name) {
			delete(indexes, index)
			remove(schema, index[1])
		}
	}
	relation := func(rel *pgquery.RangeVar) {
		if rel.GetRelpersistence() == "t" {
			put("pg_temp", rel.GetRelname())
			return
		}
		put(rel.GetSchemaname(), rel.GetRelname())
	}
	relations := map[pgquery.ObjectType]bool{pgquery.ObjectType_OBJECT_TABLE: true, pgquery.ObjectType_OBJECT_VIEW: true, pgquery.ObjectType_OBJECT_MATVIEW: true,
		pgquery.ObjectType_OBJECT_FOREIGN_TABLE: true, pgquery.ObjectType_OBJECT_INDEX: true, pgquery.ObjectType_OBJECT_SEQUENCE: true}
	types := map[pgquery.ObjectType]bool{pgquery.ObjectType_OBJECT_TYPE: true, pgquery.ObjectType_OBJECT_DOMAIN: true}
	switch typed := stmt.GetNode().(type) {
	case *pgquery.Node_CreateStmt:
		relation(typed.CreateStmt.GetRelation())
	case *pgquery.Node_CreateForeignTableStmt:
		relation(typed.CreateForeignTableStmt.GetBaseStmt().GetRelation())
	case *pgquery.Node_CreateTableAsStmt:
		relation(typed.CreateTableAsStmt.GetInto().GetRel())
	case *pgquery.Node_ViewStmt:
		relation(typed.ViewStmt.GetView())
	case *pgquery.Node_CreateSeqStmt:
		relation(typed.CreateSeqStmt.GetSequence())
	case *pgquery.Node_IndexStmt:
		table, index := typed.IndexStmt.GetRelation(), typed.IndexStmt.GetIdxname()
		if schema := resolve(table.GetSchemaname(), table.GetRelname()); index != "" {
			// An index of a name that exists already fails, or with IF NOT EXISTS does nothing.
			if _, ok := indexes[[2]string{schemaOf(schema), index}]; !ok {
				indexes[[2]string{schemaOf(schema), index}] = table.GetRelname()
			}
			put(schema, index)
		}
	case *pgquery.Node_CompositeTypeStmt:
		relation(typed.CompositeTypeStmt.GetTypevar())
	case *pgquery.Node_CreateEnumStmt:
		add(split(typed.CreateEnumStmt.GetTypeName()))
	case *pgquery.Node_CreateDomainStmt:
		add(split(typed.CreateDomainStmt.GetDomainname()))
	case *pgquery.Node_CreateRangeStmt:
		add(split(typed.CreateRangeStmt.GetTypeName()))
	case *pgquery.Node_DefineStmt:
		if typed.DefineStmt.GetKind() == pgquery.ObjectType_OBJECT_TYPE {
			add(split(typed.DefineStmt.GetDefnames()))
		}
	case *pgquery.Node_RenameStmt:
		rename := typed.RenameStmt
		switch {
		case relations[rename.GetRenameType()]:
			schema := resolve(rename.GetRelation().GetSchemaname(), rename.GetRelation().GetRelname())
			relocate(schema, rename.GetRelation().GetRelname(), schema, rename.GetNewname())
		case types[rename.GetRenameType()]:
			schema, name := split(rename.GetObject().GetList().GetItems())
			remove(schema, name)
			add(schema, rename.GetNewname())
		}
	case *pgquery.Node_AlterObjectSchemaStmt:
		move := typed.AlterObjectSchemaStmt
		switch {
		case relations[move.GetObjectType()]:
			schema := resolve(move.GetRelation().GetSchemaname(), move.GetRelation().GetRelname())
			relocate(schema, move.GetRelation().GetRelname(), move.GetNewschema(), move.GetRelation().GetRelname())
		case types[move.GetObjectType()]:
			schema, name := split(move.GetObject().GetList().GetItems())
			remove(schema, name)
			add(move.GetNewschema(), name)
		}
	case *pgquery.Node_DropStmt:
		dropped := typed.DropStmt
		switch {
		case relations[dropped.GetRemoveType()]:
			for _, object := range dropped.GetObjects() {
				schema, name := split(object.GetList().GetItems())
				drop(resolve(schema, name), name)
			}
		case types[dropped.GetRemoveType()]:
			for _, object := range dropped.GetObjects() {
				remove(split(object.GetTypeName().GetNames()))
			}
		}
	}
}

// createdIn returns the schema that a statement names for the relation or type it creates, what it
// creates there, and whether that is a relation, or "" for the schema where the statement names none:
// a table, view or type that CREATE TABLE, CREATE VIEW or CREATE TYPE creates, an index that CREATE
// INDEX creates, or the sequence of a serial or identity column that ALTER TABLE adds, which
// PostgreSQL creates in its table's schema. An enum is the one type here that is not a relation. A
// quoted name that holds a dot names no schema.
func createdIn(node *pgquery.Node) (schema, object string, relation bool) {
	named := func(rel *pgquery.RangeVar) (string, string) {
		if rel.GetSchemaname() == "" {
			return "", ""
		}
		return rel.GetSchemaname(), rel.GetSchemaname() + "." + rel.GetRelname()
	}
	switch typed := node.GetNode().(type) {
	case *pgquery.Node_CreateStmt:
		schema, object = named(typed.CreateStmt.GetRelation())
		return schema, object, true
	case *pgquery.Node_ViewStmt:
		schema, object = named(typed.ViewStmt.GetView())
		return schema, object, true
	case *pgquery.Node_CompositeTypeStmt:
		schema, object = named(typed.CompositeTypeStmt.GetTypevar())
		return schema, object, true
	case *pgquery.Node_CreateEnumStmt:
		names := typed.CreateEnumStmt.GetTypeName()
		if len(names) >= 2 {
			schema = names[len(names)-2].GetString_().GetSval()
			return schema, schema + "." + names[len(names)-1].GetString_().GetSval(), false
		}
	case *pgquery.Node_IndexStmt:
		var table string
		if schema, table = named(typed.IndexStmt.GetRelation()); schema == "" {
			return "", "", false
		}
		if name := typed.IndexStmt.GetIdxname(); name != "" {
			return schema, fmt.Sprintf("index %s on %s", name, table), true
		}
		return schema, "an index on " + table, true
	case *pgquery.Node_AlterTableStmt:
		alter := typed.AlterTableStmt
		var table string
		if schema, table = named(alter.GetRelation()); schema == "" || alter.GetObjtype() == pgquery.ObjectType_OBJECT_TYPE {
			return "", "", false
		}
		var sequences []string
		for _, command := range alter.GetCmds() {
			cmd := command.GetAlterTableCmd()
			name := cmd.GetName()
			filled := cmd.GetSubtype() == pgquery.AlterTableType_AT_AddIdentity
			if def := cmd.GetDef().GetColumnDef(); cmd.GetSubtype() == pgquery.AlterTableType_AT_AddColumn && def != nil {
				name = def.GetColname()
				names := def.GetTypeName().GetNames()
				filled = len(names) == 1 && serialTypes[names[0].GetString_().GetSval()]
				for _, constraint := range def.GetConstraints() {
					filled = filled || constraint.GetConstraint().GetContype() == pgquery.ConstrType_CONSTR_IDENTITY
				}
			}
			if filled {
				sequences = append(sequences, "the sequence of "+table+"."+name)
			}
		}
		if len(sequences) > 0 {
			return schema, strings.Join(sequences, ", "), true
		}
	}
	return "", "", false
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
