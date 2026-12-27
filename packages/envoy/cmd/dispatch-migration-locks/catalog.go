package main

import (
	"cmp"
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
)

type savedCatalog struct {
	relations   map[uint32]savedRelation
	bookkeeping map[uint32]bool
	foreignKeys map[uint32]foreignKey
}

const catalogRelations = `
	select c.oid, n.nspname, c.relname, c.relkind::text, pg_get_userbyid(c.relowner),
		coalesce(i.indrelid, s.refobjid, t.oid, 0),
		coalesce(r.oid, c.oid), coalesce(rn.nspname || '.' || r.relname, n.nspname || '.' || c.relname)
	from pg_class c
	join pg_namespace n on n.oid = c.relnamespace
	left join pg_index i on i.indexrelid = c.oid
	left join lateral (
		select d.refobjid from pg_depend d
		where c.relkind = 'S' and d.classid = 'pg_class'::regclass and d.objid = c.oid
			and d.refclassid = 'pg_class'::regclass and d.deptype in ('a', 'i') and d.refobjsubid > 0
		order by d.refobjid limit 1
	) s on true
	left join pg_class t on c.relkind = 't' and t.reltoastrelid = c.oid
	left join pg_class r on c.relispartition and r.oid = pg_partition_root(c.oid)
	left join pg_namespace rn on rn.oid = r.relnamespace`

type foreignKey struct {
	OID           uint32
	TableOID      uint32
	ReferencedOID uint32
}

type foreignKeyChanges struct {
	Before []foreignKey
	After  []foreignKey
}

func readForeignKeys(ctx context.Context, q pgmigrate.Querier) (map[uint32]foreignKey, error) {
	rows, err := q.Query(ctx, `select c.oid, c.conrelid, c.confrelid
		from pg_catalog.pg_constraint c where c.contype = 'f' order by c.oid`)
	if err != nil {
		return nil, fmt.Errorf("read the schema's foreign keys: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowToStructByPos[foreignKey])
	if err != nil {
		return nil, fmt.Errorf("read the schema's foreign keys: %w", err)
	}
	catalog := make(map[uint32]foreignKey, len(keys))
	for _, key := range keys {
		catalog[key.OID] = key
	}
	return catalog, nil
}

func changedForeignKeys(before, after map[uint32]foreignKey) *foreignKeyChanges {
	if before == nil || after == nil {
		return nil
	}
	changes := new(foreignKeyChanges)
	for oid, key := range before {
		if _, remains := after[oid]; !remains {
			changes.Before = append(changes.Before, key)
		}
	}
	for oid, key := range after {
		if _, existed := before[oid]; !existed {
			changes.After = append(changes.After, key)
		}
	}
	slices.SortFunc(changes.Before, func(a, b foreignKey) int { return cmp.Compare(a.OID, b.OID) })
	slices.SortFunc(changes.After, func(a, b foreignKey) int { return cmp.Compare(a.OID, b.OID) })
	return changes
}

func (changes *foreignKeyChanges) pair() (first, second uint32, ok bool) {
	if changes == nil {
		return 0, 0, false
	}
	for _, keys := range [][]foreignKey{changes.Before, changes.After} {
		for _, key := range keys {
			a, b := min(key.TableOID, key.ReferencedOID), max(key.TableOID, key.ReferencedOID)
			if a == 0 || b == 0 || a == b || (first != 0 && (first != a || second != b)) {
				return 0, 0, false
			}
			first, second = a, b
		}
	}
	return first, second, first != 0
}

func readCatalog(ctx context.Context, q pgmigrate.Querier) (savedCatalog, error) {
	rows, err := q.Query(ctx, catalogRelations)
	if err != nil {
		return savedCatalog{}, fmt.Errorf("save the prefix's relations: %w", err)
	}
	saved, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (savedRelation, error) {
		var r savedRelation
		err := row.Scan(&r.OID, &r.Schema, &r.Name, &r.Kind, &r.Owner, &r.TableOID, &r.RootOID, &r.RootName)
		return r, err
	})
	if err != nil {
		return savedCatalog{}, fmt.Errorf("save the prefix's relations: %w", err)
	}
	catalog := savedCatalog{relations: make(map[uint32]savedRelation, len(saved)), bookkeeping: map[uint32]bool{}}
	for _, r := range saved {
		catalog.relations[r.OID] = r
		if r.name() == "public."+versionTable {
			catalog.bookkeeping[r.OID] = true
		}
	}
	if len(catalog.bookkeeping) != 1 {
		return savedCatalog{}, fmt.Errorf("the prefix's schema holds no %s, so nothing tells the runner's own locks apart", versionTable)
	}
	for oid, r := range catalog.relations {
		if owner, ok := catalog.relations[r.TableOID]; ok {
			r.Table = owner.relationIdentity
		}
		for current := r; ; {
			if current.holdable() {
				r.Workload = current.relationIdentity
				break
			}
			if current.TableOID == 0 {
				break
			}
			next, ok := catalog.relations[current.TableOID]
			if !ok || next.OID == current.OID {
				break
			}
			current = next
		}
		catalog.relations[oid] = r
	}
	for _, r := range saved {
		for owner := r.TableOID; owner != 0; owner = catalog.relations[owner].TableOID {
			if catalog.bookkeeping[owner] {
				catalog.bookkeeping[r.OID] = true
			}
		}
	}
	if catalog.foreignKeys, err = readForeignKeys(ctx, q); err != nil {
		return savedCatalog{}, err
	}
	return catalog, nil
}

func (c savedCatalog) existing(raw []relationLock) []existingLock {
	locks := []existingLock{}
	for _, lock := range raw {
		if relation, saved := c.relations[lock.OID]; saved && !c.bookkeeping[lock.OID] {
			locks = append(locks, existingLock{Relation: relation, Mode: lock.Mode})
		}
	}
	return locks
}
