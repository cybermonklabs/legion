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

// nameKind is the set of kinds of relation and type that a name stands for in one schema. PostgreSQL
// keeps the names of relations in pg_class and those of types in pg_type, and gives each relation but
// an index or a sequence a row type of its own name. So two names collide where both are relations
// or both are types, and an index or a sequence can have the name of an enum.
type nameKind uint8

const (
	// rowRelation is a relation with a row type: a table, a view, a materialized view, a foreign table
	// or a composite type.
	rowRelation nameKind = 1 << iota
	// plainRelation is a relation with no row type: an index or a sequence.
	plainRelation
	// plainType is a type that is no relation: an enum, a domain, or a range, base or shell type.
	plainType
)

const (
	relationKinds = rowRelation | plainRelation
	typeKinds     = rowRelation | plainType
)

// collides gives the kinds of name that a name of the kinds k cannot share a schema with.
func (k nameKind) collides() nameKind {
	var with nameKind
	if k&relationKinds != 0 {
		with |= relationKinds
	}
	if k&typeKinds != 0 {
		with |= typeKinds
	}
	return with
}

// relationKind is the kind of the relation that a statement names with the object type object.
func relationKind(object pgquery.ObjectType) nameKind {
	if object == pgquery.ObjectType_OBJECT_INDEX || object == pgquery.ObjectType_OBJECT_SEQUENCE {
		return plainRelation
	}
	return rowRelation
}

// releaseNames are the names that shadowOf compares a new migration's with. previous holds the kinds
// of each relation and type that the previous release's migrations leave in public (previousNames).
// public and indexes hold what is in public after the new migrations before, as publicNames follows
// them: the kinds of each relation and type, and the table of each index that a CREATE INDEX made, by
// the schema and the name of the index. A name that a new migration drops, renames or moves away
// leaves the names that it can take, and a name that one creates joins none.
type releaseNames struct {
	previous, public map[string]nameKind
	indexes          map[[2]string]string
}

// taken gives the kinds that name has in public, of those it had in the previous release.
func (names releaseNames) taken(name string) nameKind {
	return names.previous[name] & names.public[name]
}

// follow gives a copy of names for one migration to change.
func (names releaseNames) follow() releaseNames {
	followed := releaseNames{names.previous, maps.Clone(names.public), maps.Clone(names.indexes)}
	if followed.public == nil {
		followed.public = make(map[string]nameKind)
	}
	if followed.indexes == nil {
		followed.indexes = make(map[[2]string]string)
	}
	return followed
}

// shadowOf says why a statement can hide a relation or type that the previous release names without a
// schema, or gives nil. The daemon's store sets no search_path, so its sessions use PostgreSQL's
// default, "$user", public, and a deployment's connection string can put other schemas before public.
// A schema there that has a relation or type a new migration creates hides a relation or type of
// public that the previous release names without a schema. The check cannot know the role or the
// connection string, so each relation or type that the statement creates in a schema it names other
// than public refuses (createdRelations). So does each that it creates with no schema, unless that is
// temporary, where public has a name of the previous release that it collides with (releaseNames):
// in public the statement fails, or with IF NOT EXISTS does nothing, so it takes
// effect only where PostgreSQL finds a schema before public, such as the role's own, made outside the
// migrations. A statement that creates or renames a schema, or lets a role search or create in one,
// refuses with no finding in classifyMigrationAfter (schemaChange).
func shadowOf(node *pgquery.Node, names releaseNames, temporary map[string]nameKind) error {
	var elsewhere, reasons []string
	for _, created := range createdRelations(node, temporary) {
		switch schema := created.schema; {
		case schema == "":
			if created.name != "" && !created.temporary && names.taken(created.name)&created.kind.collides() != 0 {
				reasons = append(reasons, fmt.Sprintf("creates %s with no schema, a name that the previous release has in public, where the statement fails or does nothing, so it takes effect only in a schema before public on the search path \"$user\", public, where it hides the previous release's %s", created.name, created.name))
			}
		case schema == "public", schema == "pg_temp", temporarySchema(schema) && created.kind != plainType:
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
// refusal. kind is its kind of name. temporary says it is in the session's own temporary schema, as a
// temporary table or view is, and an index or a sequence of one.
type createdRelation struct {
	schema, name, object string
	kind                 nameKind
	temporary            bool
}

// createdRelations lists the relations and types that a statement creates in a schema it can name:
// the table, view or type that a CREATE TABLE, a CREATE VIEW or a CREATE TYPE of an enum or a composite
// type creates, the index that a CREATE INDEX creates, and, in a CREATE TABLE or an ALTER TABLE, the
// index of each PRIMARY KEY, UNIQUE or EXCLUDE constraint and the sequence that an identity column
// names with SEQUENCE NAME. An ALTER TABLE also lists such an index and the sequence of a serial or
// identity column where PostgreSQL chooses the name, since it creates them in the table's schema; a
// CREATE TABLE lists the table, in that schema, instead. temporary holds the kinds of the relations
// and types that the migration's earlier statements made in pg_temp and did not end (publicNames),
// which PostgreSQL finds first for a relation named with no schema. A quoted name that holds a dot
// names no schema.
func createdRelations(node *pgquery.Node, temporary map[string]nameKind) []createdRelation {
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
		return createdRelation{schema, rel.GetRelname(), qualified(schema, rel.GetRelname()), rowRelation, temp || rel.GetRelpersistence() == "t"}
	}
	// owned adds what constraint creates with table, in its schema: the index of a PRIMARY KEY, UNIQUE
	// or EXCLUDE constraint, and the sequence of an identity constraint on the column colname. unnamed
	// says to add one whose name PostgreSQL chooses too. A constraint USING INDEX creates no index: it
	// takes an index that exists, and gives it the constraint's name where it has one.
	owned := func(table createdRelation, constraint *pgquery.Constraint, colname string, unnamed bool) {
		switch constraint.GetContype() {
		case pgquery.ConstrType_CONSTR_PRIMARY, pgquery.ConstrType_CONSTR_UNIQUE, pgquery.ConstrType_CONSTR_EXCLUSION:
			switch name := constraint.GetConname(); {
			case name != "":
				created = append(created, createdRelation{table.schema, name, fmt.Sprintf("index %s on %s", name, table.object), plainRelation, table.temporary})
			case unnamed && constraint.GetIndexname() == "":
				created = append(created, createdRelation{table.schema, "", "an index on " + table.object, plainRelation, table.temporary})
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
				created = append(created, createdRelation{schema, name, "sequence " + qualified(schema, name), plainRelation, false})
			case len(names) == 1:
				name := names[0].GetString_().GetSval()
				created = append(created, createdRelation{table.schema, name, "sequence " + qualified(table.schema, name), plainRelation, table.temporary})
			case unnamed:
				created = append(created, createdRelation{table.schema, "", "the sequence of " + table.object + "." + colname, plainRelation, table.temporary})
			}
		}
	}
	// columnDef adds what the column def creates with table: the sequence of a serial column, whose name
	// PostgreSQL chooses, where unnamed says so, and what each of its constraints creates.
	columnDef := func(table createdRelation, def *pgquery.ColumnDef, unnamed bool) {
		names := def.GetTypeName().GetNames()
		if unnamed && len(names) == 1 && serialTypes[names[0].GetString_().GetSval()] {
			created = append(created, createdRelation{table.schema, "", "the sequence of " + table.object + "." + def.GetColname(), plainRelation, table.temporary})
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
			created = append(created, createdRelation{schema, name, qualified(schema, name), plainType, false})
		}
	case *pgquery.Node_IndexStmt:
		rel := typed.IndexStmt.GetRelation()
		index := table(rel, rel.GetSchemaname() == "" && temporary[rel.GetRelname()]&relationKinds != 0)
		index.name, index.object, index.kind = typed.IndexStmt.GetIdxname(), "an index on "+index.object, plainRelation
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
		altered := table(rel, rel.GetSchemaname() == "" && temporary[rel.GetRelname()]&relationKinds != 0)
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
// release, by path, leave in public, with their kinds and indexes (releaseNames), read in the order
// Migrate applies them: each that a statement names as what it creates, a table, view, sequence, type
// or domain or the index of a CREATE INDEX, or as what it renames or moves a relation or type to, with
// no schema or in public, and that no later statement drops, renames or moves away. They leave out
// what a statement creates besides what it names: the index of a PRIMARY KEY, UNIQUE or EXCLUDE
// constraint, also a named one, and the sequence of a serial or identity column, also one that
// SEQUENCE NAME names; and an index that CREATE INDEX creates with no name. So a new statement with
// no schema that takes one of those names passes. A temporary relation is in pg_temp until a DISCARD
// TEMP or DISCARD ALL of its migration ends it, or the migration's session ends with DISCARD ALL. A
// DO block or a function body can create one that the check cannot read.
func previousNames(files map[string]string) (releaseNames, error) {
	names := make(map[string]nameKind)
	indexes := make(map[[2]string]string)
	for _, filename := range migrationOrder(slices.Collect(maps.Keys(files))) {
		parsed, err := pgquery.Parse(files[filename])
		if err != nil {
			return releaseNames{}, fmt.Errorf("cannot parse previous migration %s: %w", filename, err)
		}
		temporary := make(map[string]nameKind)
		for _, statement := range parsed.GetStmts() {
			publicNames(statement.GetStmt(), names, indexes, temporary)
		}
		endTemporary(indexes)
	}
	return releaseNames{names, maps.Clone(names), indexes}, nil
}

// endTemporary removes from indexes each index in pg_temp, which ends with its migration's session.
func endTemporary(indexes map[[2]string]string) {
	maps.DeleteFunc(indexes, func(index [2]string, _ string) bool { return index[0] == "pg_temp" })
}

// publicNames applies one statement of a migration to names, the relations and types in
// public; to indexes, the table of each index that a CREATE INDEX made, by the schema and the name of
// the index; and to temporary, the relations and types that the migration made in pg_temp. Each map of
// names holds the kinds of each name (nameKind). It adds each name that the statement creates, or
// renames or moves a relation or type to, with no schema or in public, and removes each that it drops,
// renames or moves away, with the kinds that the statement names. A relation's name with no schema
// that temporary holds for a relation is the one in pg_temp, which PostgreSQL searches first, so a
// DROP, rename or move of it, or an index on it, leaves public as it is; so is a type's name that
// temporary holds for a type. A relation or type of a kind that the migrations do not show, such as
// one moved into public from another schema by ALTER TABLE or ALTER TYPE, counts as a relation with a
// row type, which collides with each name. An index goes with its table, as in PostgreSQL: a DROP of
// the table removes it, a rename of the table keeps it, and a SET SCHEMA of the table moves it. An
// index of a name that a relation in its schema has already fails, or with IF NOT EXISTS does nothing,
// so it changes nothing here. A DROP ... CASCADE removes nothing else that depends on what it drops,
// such as a view. DISCARD TEMP and DISCARD ALL end each relation and type in pg_temp, and DISCARD
// PLANS and DISCARD SEQUENCES none.
func publicNames(stmt *pgquery.Node, names map[string]nameKind, indexes map[[2]string]string, temporary map[string]nameKind) {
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
	// found is the schema of the relation or type of the kinds kinds that the statement names as
	// schema.name.
	found := func(schema, name string, kinds nameKind) string {
		if schema == "" && temporary[name]&kinds != 0 {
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
	// in is the map of the names of schema, or nil where the statements do not follow it.
	in := func(schema string) map[string]nameKind {
		switch schema {
		case "public":
			return names
		case "pg_temp":
			return temporary
		}
		return nil
	}
	add := func(schema, name string, kind nameKind) {
		if of := in(schema); of != nil && name != "" {
			of[name] |= kind
		}
	}
	remove := func(schema, name string, kinds nameKind) {
		if of := in(schema); of != nil {
			if of[name] &^= kinds; of[name] == 0 {
				delete(of, name)
			}
		}
	}
	// kindOf is the kind that schema.name has among kinds, or otherwise fallback.
	kindOf := func(schema, name string, kinds, fallback nameKind) nameKind {
		if kind := in(schema)[name] & kinds; kind != 0 {
			return kind
		}
		return fallback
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
	// relocate renames or moves the relation schema.name, which the statement names as a relation of
	// the object type object, to toSchema.toName, with each index on it, and keeps the table of an
	// index that it renames.
	relocate := func(schema, name, toSchema, toName string, object pgquery.ObjectType) {
		kind := kindOf(schema, name, relationKinds, relationKind(object))
		remove(schema, name, kind)
		add(toSchema, toName, kind)
		if table, ok := indexes[[2]string{schema, name}]; ok {
			delete(indexes, [2]string{schema, name})
			indexes[[2]string{toSchema, toName}] = table
		}
		for _, index := range on(schema, name) {
			delete(indexes, index)
			remove(schema, index[1], plainRelation)
			indexes[[2]string{toSchema, index[1]}] = toName
			add(toSchema, index[1], plainRelation)
		}
	}
	// drop removes the relation schema.name and each index on it.
	drop := func(schema, name string) {
		remove(schema, name, relationKinds)
		delete(indexes, [2]string{schema, name})
		for _, index := range on(schema, name) {
			delete(indexes, index)
			remove(schema, index[1], plainRelation)
		}
	}
	relation := func(rel *pgquery.RangeVar, kind nameKind) {
		add(made(rel.GetSchemaname(), rel.GetRelpersistence() == "t"), rel.GetRelname(), kind)
	}
	typeNamed := func(list []*pgquery.Node) {
		schema, name := split(list)
		add(made(schema, false), name, plainType)
	}
	relations := map[pgquery.ObjectType]bool{pgquery.ObjectType_OBJECT_TABLE: true, pgquery.ObjectType_OBJECT_VIEW: true, pgquery.ObjectType_OBJECT_MATVIEW: true,
		pgquery.ObjectType_OBJECT_FOREIGN_TABLE: true, pgquery.ObjectType_OBJECT_INDEX: true, pgquery.ObjectType_OBJECT_SEQUENCE: true}
	types := map[pgquery.ObjectType]bool{pgquery.ObjectType_OBJECT_TYPE: true, pgquery.ObjectType_OBJECT_DOMAIN: true}
	switch typed := stmt.GetNode().(type) {
	case *pgquery.Node_CreateStmt:
		relation(typed.CreateStmt.GetRelation(), rowRelation)
	case *pgquery.Node_CreateForeignTableStmt:
		relation(typed.CreateForeignTableStmt.GetBaseStmt().GetRelation(), rowRelation)
	case *pgquery.Node_CreateTableAsStmt:
		relation(typed.CreateTableAsStmt.GetInto().GetRel(), rowRelation)
	case *pgquery.Node_ViewStmt:
		relation(typed.ViewStmt.GetView(), rowRelation)
	case *pgquery.Node_CreateSeqStmt:
		relation(typed.CreateSeqStmt.GetSequence(), plainRelation)
	case *pgquery.Node_IndexStmt:
		table, index := typed.IndexStmt.GetRelation(), typed.IndexStmt.GetIdxname()
		schema := found(table.GetSchemaname(), table.GetRelname(), relationKinds)
		_, indexed := indexes[[2]string{schema, index}]
		if index != "" && !indexed && in(schema)[index]&relationKinds == 0 {
			indexes[[2]string{schema, index}] = table.GetRelname()
			add(schema, index, plainRelation)
		}
	case *pgquery.Node_CompositeTypeStmt:
		relation(typed.CompositeTypeStmt.GetTypevar(), rowRelation)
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
			schema := found(rename.GetRelation().GetSchemaname(), rename.GetRelation().GetRelname(), relationKinds)
			relocate(schema, rename.GetRelation().GetRelname(), schema, rename.GetNewname(), rename.GetRenameType())
		case types[rename.GetRenameType()]:
			schema, name := split(rename.GetObject().GetList().GetItems())
			schema = found(schema, name, typeKinds)
			kind := kindOf(schema, name, typeKinds, rowRelation)
			remove(schema, name, kind)
			add(schema, rename.GetNewname(), kind)
		}
	case *pgquery.Node_AlterObjectSchemaStmt:
		// PostgreSQL moves nothing into or out of a temporary schema.
		move := typed.AlterObjectSchemaStmt
		to := made(move.GetNewschema(), false)
		switch {
		case relations[move.GetObjectType()]:
			name := move.GetRelation().GetRelname()
			if from := found(move.GetRelation().GetSchemaname(), name, relationKinds); from != "pg_temp" && to != "pg_temp" {
				relocate(from, name, to, name, move.GetObjectType())
			}
		case types[move.GetObjectType()]:
			schema, name := split(move.GetObject().GetList().GetItems())
			if from := found(schema, name, typeKinds); from != "pg_temp" && to != "pg_temp" {
				kind := kindOf(from, name, typeKinds, rowRelation)
				remove(from, name, kind)
				add(to, name, kind)
			}
		}
	case *pgquery.Node_DropStmt:
		dropped := typed.DropStmt
		switch {
		case relations[dropped.GetRemoveType()]:
			for _, object := range dropped.GetObjects() {
				schema, name := split(object.GetList().GetItems())
				drop(found(schema, name, relationKinds), name)
			}
		case types[dropped.GetRemoveType()]:
			for _, object := range dropped.GetObjects() {
				schema, name := split(object.GetTypeName().GetNames())
				remove(found(schema, name, typeKinds), name, typeKinds)
			}
		}
	case *pgquery.Node_DiscardStmt:
		if target := typed.DiscardStmt.GetTarget(); target == pgquery.DiscardMode_DISCARD_TEMP || target == pgquery.DiscardMode_DISCARD_ALL {
			clear(temporary)
			endTemporary(indexes)
		}
	}
}
