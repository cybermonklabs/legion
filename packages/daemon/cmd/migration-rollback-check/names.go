//go:build cgo

package main

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	pgquery "github.com/pganalyze/pg_query_go/v6"
)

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
		for index := range indexes {
			if index[0] == "pg_temp" {
				delete(indexes, index)
			}
		}
	}
	return names, nil
}

// publicNames applies one statement of a previous migration to names, the relations and types in
// public; to indexes, the table of each index that a CREATE INDEX made, by the schema and the name of
// the index; and to temporary, the relations and types that the migration made in pg_temp. It adds
// each name that the statement creates, or renames or moves a relation or type to, with no schema or
// in public, and removes each that it drops, renames or moves away. A name with no schema that
// temporary holds is the one in pg_temp, which PostgreSQL searches first, so a DROP, rename or move of
// it, or an index on it, leaves public as it is. An index goes with its table, as in PostgreSQL: a DROP
// of the table removes it, a rename of the table keeps it, and a SET SCHEMA of the table moves it. An
// index of a name that its schema has already fails, or with IF NOT EXISTS does nothing, so it changes
// nothing here; names does not tell a type from a relation, so a type's name in public counts too,
// although an index can take it. A DROP ... CASCADE removes nothing else that depends on what it
// drops, such as a view.
func publicNames(stmt *pgquery.Node, names map[string]bool, indexes map[[2]string]string, temporary map[string]bool) {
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
			if index[0] == schema && owner == table {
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
		if table, ok := indexes[[2]string{schema, name}]; ok {
			delete(indexes, [2]string{schema, name})
			indexes[[2]string{toSchema, toName}] = table
		}
		for _, index := range on(schema, name) {
			delete(indexes, index)
			remove(schema, index[1])
			indexes[[2]string{toSchema, index[1]}] = toName
			add(toSchema, index[1])
		}
	}
	// drop removes the relation schema.name and each index on it.
	drop := func(schema, name string) {
		remove(schema, name)
		delete(indexes, [2]string{schema, name})
		for _, index := range on(schema, name) {
			delete(indexes, index)
			remove(schema, index[1])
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
		schema := found(table.GetSchemaname(), table.GetRelname())
		_, indexed := indexes[[2]string{schema, index}]
		taken := indexed || schema == "public" && names[index] || schema == "pg_temp" && temporary[index]
		if index != "" && !taken {
			indexes[[2]string{schema, index}] = table.GetRelname()
			add(schema, index)
		}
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
