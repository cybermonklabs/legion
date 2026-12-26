package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const versionTable = "schema_migrations"

type relationInfo struct {
	OID       uint32
	Name      string
	Schema    string
	Relname   string
	Kind      string
	Parent    uint32
	OwnerRole string
}

type catalog struct {
	byOID  map[uint32]relationInfo
	byName map[string]relationInfo
}

const catalogQuery = `
	select c.oid, n.nspname::pg_catalog.text, c.relname::pg_catalog.text, c.relkind::pg_catalog.text,
		coalesce(case
			when c.relkind operator(pg_catalog.=) any(array['i', 'I']::pg_catalog."char"[]) then
				(select i.indrelid from pg_catalog.pg_index i where i.indexrelid operator(pg_catalog.=) c.oid)
			when c.relkind operator(pg_catalog.=) 'S' then (select d.refobjid from pg_catalog.pg_depend d
				where d.classid operator(pg_catalog.=) 'pg_catalog.pg_class'::pg_catalog.regclass
					and d.objid operator(pg_catalog.=) c.oid and d.refclassid operator(pg_catalog.=) 'pg_catalog.pg_class'::pg_catalog.regclass
					and d.deptype operator(pg_catalog.=) any(array['a', 'i']::pg_catalog."char"[]) order by d.refobjid limit 1)
			when c.relkind operator(pg_catalog.=) 't' then
				(select o.oid from pg_catalog.pg_class o where o.reltoastrelid operator(pg_catalog.=) c.oid limit 1)
		end, 0),
		case when c.relkind operator(pg_catalog.=) 'S' then pg_catalog.pg_get_userbyid(c.relowner) else '' end
	from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid operator(pg_catalog.=) c.relnamespace
	where not (n.nspname operator(pg_catalog.=) any(array['pg_catalog', 'information_schema']::pg_catalog.name[]))
		and n.nspname operator(pg_catalog.!~) '^pg_temp' and n.nspname operator(pg_catalog.!~) '^pg_toast_temp'`

func readCatalog(ctx context.Context, q pgmigrate.Querier) (catalog, error) {
	rows, err := q.Query(ctx, catalogQuery)
	if err != nil {
		return catalog{}, fmt.Errorf("read the catalog's relations: %w", err)
	}
	relations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (relationInfo, error) {
		var r relationInfo
		err := row.Scan(&r.OID, &r.Schema, &r.Relname, &r.Kind, &r.Parent, &r.OwnerRole)
		r.Name = canonicalRelationName(r.Schema, r.Relname)
		return r, err
	})
	if err != nil {
		return catalog{}, fmt.Errorf("read the catalog's relations: %w", err)
	}
	c := catalog{byOID: map[uint32]relationInfo{}, byName: map[string]relationInfo{}}
	for _, r := range relations {
		c.byOID[r.OID] = r
		c.byName[r.Name] = r
	}
	return c, nil
}

func (c catalog) owner(oid uint32) (relationInfo, bool) {
	r, ok := c.byOID[oid]
	if !ok {
		return relationInfo{}, false
	}
	for range 4 {
		parent, ok := c.byOID[r.Parent]
		if r.Parent == 0 || !ok {
			break
		}
		r = parent
	}
	return r, true
}

func (c catalog) relation(name string) (relationInfo, bool) {
	if r, ok := c.byName[name]; ok {
		return r, true
	}
	for _, r := range c.byOID {
		if r.Name == name {
			return r, true
		}
	}
	tree, err := pgquery.Parse("select from " + name)
	if err != nil || len(tree.GetStmts()) != 1 {
		return relationInfo{}, false
	}
	selectStmt := tree.GetStmts()[0].GetStmt().GetSelectStmt()
	if selectStmt == nil || len(selectStmt.GetFromClause()) != 1 {
		return relationInfo{}, false
	}
	relation := selectStmt.GetFromClause()[0].GetRangeVar()
	if relation == nil || relation.GetCatalogname() != "" {
		return relationInfo{}, false
	}
	schema := relation.GetSchemaname()
	if schema == "" {
		schema = "public"
	}
	canonical := canonicalRelationName(schema, relation.GetRelname())
	if r, ok := c.byName[canonical]; ok {
		return r, true
	}
	for _, r := range c.byOID {
		if r.Name == canonical {
			return r, true
		}
	}
	return relationInfo{}, false
}

func (c catalog) ownerByName(name string) (relationInfo, bool) {
	r, ok := c.relation(name)
	if !ok {
		return relationInfo{}, false
	}
	return c.owner(r.OID)
}

func canonicalRelationName(schema, relation string) string {
	parts := pgx.Identifier{relation}
	if schema != "public" {
		parts = pgx.Identifier{schema, relation}
	}
	for i, part := range parts {
		bare := len(part) > 0 && (part[0] >= 'a' && part[0] <= 'z' || part[0] == '_') &&
			strings.IndexFunc(part, func(c rune) bool {
				return !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_')
			}) < 0
		if bare {
			scan, err := pgquery.Scan(part)
			bare = err == nil && len(scan.GetTokens()) == 1
			if bare {
				kind := scan.GetTokens()[0].GetKeywordKind()
				bare = kind == pg_query.KeywordKind_NO_KEYWORD || kind == pg_query.KeywordKind_UNRESERVED_KEYWORD
			}
		}
		if !bare {
			parts[i] = pgx.Identifier{part}.Sanitize()
		}
	}
	return strings.Join(parts, ".")
}

func (r relationInfo) sqlName() string {
	if r.Schema == "" {
		return r.Name
	}
	return pgx.Identifier{r.Schema, r.Relname}.Sanitize()
}

func (r relationInfo) isVersionTable() bool {
	return r.Schema == "public" && r.Relname == versionTable ||
		r.Schema == "" && r.Name == versionTable
}

func (c catalog) pageEntry(name string, list everyPageList) (everyPageEntry, bool) {
	relation, ok := c.relation(name)
	if !ok {
		if len(c.byOID) == 0 && len(c.byName) == 0 {
			entry, listed := list[name]
			return entry, listed
		}
		return everyPageEntry{}, false
	}
	for _, entry := range list {
		listed, found := c.relation(entry.Relation)
		if found && listed.OID == relation.OID {
			return entry, true
		}
	}
	return everyPageEntry{}, false
}

type relationCompletion struct {
	planned bool
	drop    bool
	schema  string
	name    string
}

func (t *target) relationCompletion(relation relationInfo) relationCompletion {
	completion := relationCompletion{schema: relation.Schema, name: relation.Relname}
	matches := func(schema, name string, statement pgmigrate.StatementLock) bool {
		if schema == "" {
			if name != completion.name {
				return false
			}
			if completion.planned {
				return true
			}
			return slices.ContainsFunc(statement.Requests, func(request pgmigrate.RelationLockRequest) bool {
				resolved, ok := t.Catalog.relation(request.Relation)
				return ok && resolved.OID == relation.OID && !request.Inactive
			})
		}
		return schema == completion.schema && name == completion.name
	}
	for _, statement := range t.Statements {
		tree, err := pgquery.Parse(statement.Text)
		if err != nil || len(tree.GetStmts()) != 1 {
			continue
		}
		node := tree.GetStmts()[0].GetStmt()
		if rename := node.GetRenameStmt(); rename != nil && relationObject(rename.GetRenameType()) {
			from := rename.GetRelation()
			if from != nil && matches(from.GetSchemaname(), from.GetRelname(), statement) {
				completion.planned, completion.name = true, rename.GetNewname()
			}
		}
		if move := node.GetAlterObjectSchemaStmt(); move != nil && relationObject(move.GetObjectType()) {
			from := move.GetRelation()
			if from != nil && matches(from.GetSchemaname(), from.GetRelname(), statement) {
				completion.planned, completion.schema = true, move.GetNewschema()
			}
		}
		if drop := node.GetDropStmt(); drop != nil && relationObject(drop.GetRemoveType()) {
			for _, object := range drop.GetObjects() {
				var parts []string
				for _, part := range object.GetList().GetItems() {
					parts = append(parts, part.GetString_().GetSval())
				}
				if len(parts) == 1 && matches("", parts[0], statement) || len(parts) == 2 && matches(parts[0], parts[1], statement) {
					completion.planned, completion.drop = true, true
				}
			}
		}
	}
	return completion
}

func (t *target) renamesIndex(statement pgmigrate.StatementLock, oid uint32) bool {
	tree, err := pgquery.Parse(statement.Text)
	if err != nil || len(tree.GetStmts()) != 1 {
		return false
	}
	rename := tree.GetStmts()[0].GetStmt().GetRenameStmt()
	if rename == nil || rename.GetRenameType() != pg_query.ObjectType_OBJECT_INDEX || rename.GetRelation() == nil {
		return false
	}
	from := rename.GetRelation()
	index, ok := t.Catalog.byOID[oid]
	if !ok || index.Kind != "i" || index.Relname != from.GetRelname() {
		return false
	}
	if schema := from.GetSchemaname(); schema != "" {
		return schema == index.Schema
	}
	if !slices.ContainsFunc(statement.Requests, func(request pgmigrate.RelationLockRequest) bool {
		table, found := t.Catalog.relation(request.Relation)
		return found && table.OID == index.Parent && request.Mode == "ShareUpdateExclusiveLock" && !request.Inactive
	}) {
		return false
	}
	for _, other := range t.Catalog.byOID {
		if other.OID != oid && other.Kind == "i" && other.Relname == index.Relname && other.Parent == index.Parent {
			return false
		}
	}
	return true
}

func relationObject(kind pg_query.ObjectType) bool {
	switch kind {
	case pg_query.ObjectType_OBJECT_TABLE, pg_query.ObjectType_OBJECT_FOREIGN_TABLE,
		pg_query.ObjectType_OBJECT_VIEW, pg_query.ObjectType_OBJECT_MATVIEW, pg_query.ObjectType_OBJECT_SEQUENCE:
		return true
	}
	return false
}

func (r relationInfo) holdable() bool {
	switch r.Kind {
	case "r", "p", "f", "v", "m", "S":
		return true
	}
	return false
}

func (r relationInfo) kindName() string {
	switch r.Kind {
	case "r", "p":
		return "table"
	case "f":
		return "foreign table"
	case "v":
		return "view"
	case "m":
		return "materialized view"
	case "S":
		return "unowned sequence"
	}
	return "relation of kind " + r.Kind
}
