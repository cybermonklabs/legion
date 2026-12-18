package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// versionTable is the table Dispatch's runner records each applied migration in. The runner's own
// reads and writes of it are bookkeeping, not the migration's (bookkeeping).
const versionTable = "schema_migrations"

// relationInfo is one relation of a database's catalog: its name as regclass prints it on
// Dispatch's search_path (public's relations unqualified, as pgmigrate names them), its own name
// as pg_class holds it (relname, unquoted), its relkind, and the relation it belongs to: an
// index's table, a toast table's owner, an owned sequence's table. A view and an unowned sequence
// belong to none.
type relationInfo struct {
	OID       uint32
	Name      string
	Relname   string
	Kind      string
	Parent    uint32
	OwnerRole string
}

// catalog is the relations of one database before a migration runs. Every scenario's database is
// a file copy of the database it was read from, so their relations keep these OIDs; a relation
// the catalog does not hold was made after it was read.
type catalog struct {
	byOID  map[uint32]relationInfo
	byName map[string]relationInfo
}

// catalogQuery reads every relation of the database's own schemas with what it belongs to.
const catalogQuery = `
	select c.oid, c.oid::regclass::text, c.relname::text, c.relkind::text,
		coalesce(case
			when c.relkind in ('i', 'I') then (select i.indrelid from pg_index i where i.indexrelid = c.oid)
			when c.relkind = 'S' then (select d.refobjid from pg_depend d
				where d.classid = 'pg_class'::regclass and d.objid = c.oid and d.refclassid = 'pg_class'::regclass
					and d.deptype in ('a', 'i') order by d.refobjid limit 1)
			when c.relkind = 't' then (select o.oid from pg_class o where o.reltoastrelid = c.oid limit 1)
		end, 0),
		case when c.relkind = 'S' then pg_get_userbyid(c.relowner) else '' end
	from pg_class c join pg_namespace n on n.oid = c.relnamespace
	where n.nspname not in ('pg_catalog', 'information_schema') and n.nspname !~ '^pg_temp' and n.nspname !~ '^pg_toast_temp'`

func readCatalog(ctx context.Context, q pgmigrate.Querier) (catalog, error) {
	rows, err := q.Query(ctx, catalogQuery)
	if err != nil {
		return catalog{}, fmt.Errorf("read the catalog's relations: %w", err)
	}
	relations, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (relationInfo, error) {
		var r relationInfo
		err := row.Scan(&r.OID, &r.Name, &r.Relname, &r.Kind, &r.Parent, &r.OwnerRole)
		r.Name = strings.TrimPrefix(r.Name, "public.")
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

// owner is the relation that oid stands for in the rules: an index's, toast table's or owned
// sequence's table, followed to the end, and the relation itself otherwise. ok is false for an
// OID the catalog does not hold, a relation made after the catalog was read.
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

// ownerByName is owner for a relation named as the catalog names it.
func (c catalog) ownerByName(name string) (relationInfo, bool) {
	r, ok := c.byName[strings.TrimPrefix(name, "public.")]
	if !ok {
		return relationInfo{}, false
	}
	return c.owner(r.OID)
}

// holdable is a relation a session can hold a release's locks on: a table, a view or a sequence.
func (r relationInfo) holdable() bool {
	switch r.Kind {
	case "r", "p", "f", "v", "m", "S":
		return true
	}
	return false
}

// kindName names a relation's kind for the log.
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
