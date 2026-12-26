package main

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

const versionTable = "schema_migrations"

type relationInfo struct {
	OID       uint32
	Name      string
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
	select c.oid, c.oid::pg_catalog.regclass::pg_catalog.text, c.relname::pg_catalog.text, c.relkind::pg_catalog.text,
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
		err := row.Scan(&r.OID, &r.Name, &r.Relname, &r.Kind, &r.Parent, &r.OwnerRole)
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

func (c catalog) ownerByName(name string) (relationInfo, bool) {
	r, ok := c.byName[name]
	if !ok {
		r, ok = c.byName[strings.TrimPrefix(name, "public.")]
	}
	if !ok && !strings.Contains(name, ".") {
		r, ok = c.byName["public."+name]
	}
	if !ok {
		return relationInfo{}, false
	}
	return c.owner(r.OID)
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
