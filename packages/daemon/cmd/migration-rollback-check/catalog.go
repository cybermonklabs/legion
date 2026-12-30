//go:build cgo

package main

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// replayAccepted starts each line that names a trigger or foreign key the replay accepted.
const replayAccepted = "rollback replay accepted "

// replayCatalog is what the replay checks against the previous schema before it applies the
// candidate migrations.
type replayCatalog struct {
	Indexes     []indexCheck
	Triggers    []triggerCheck
	ForeignKeys []foreignKeyCheck
	Writes      []previousWrite
	Names       []previousName
}

// newTableFacts is what the previous schema and release say about a table a migration creates.
type newTableFacts struct {
	Exists  bool
	Shadows []string
	Named   []previousName
	Unknown []previousWrite
}

// cascadeSource is a table the parent references in the previous schema, directly or through
// other tables. Cascades says whether its deletes or key updates cascade into the parent; Keys
// are its columns whose updates cascade.
type cascadeSource struct {
	Schema   string
	Table    string
	Cascades bool
	Keys     []string
}

// parentFacts is what the previous schema says about the table a new foreign key references.
type parentFacts struct {
	Exists  bool
	Schema  string
	Table   string
	Columns []string
	Sources []cascadeSource
}

// judgeTrigger accepts a trigger only on a table the previous schema lacks, which the previous
// daemon never writes.
func judgeTrigger(trigger triggerCheck, table newTableFacts) (string, error) {
	if table.Exists {
		return "", trigger.refusal(fmt.Sprintf("the previous release has %s, and its writes there would fire the trigger", trigger.table()))
	}
	return fmt.Sprintf("%strigger %s on %s (%s): the previous release's schema has no %s",
		replayAccepted, trigger.Name, trigger.table(), trigger.Migration, trigger.table()), nil
}

// judgeForeignKey accepts a foreign key from a new table only when no write of the previous
// release reaches it: no DELETE, TRUNCATE or MERGE on the referenced table or on a table that
// cascades into it, and no UPDATE of a referenced or cascading key. The constraint then refuses
// no previous write, and nothing cascades into the new table to fire its triggers.
func judgeForeignKey(fk foreignKeyCheck, child newTableFacts, parent parentFacts, writes []previousWrite) (string, error) {
	if child.Exists {
		return "", fk.refusal(fmt.Sprintf("the previous release has %s", fk.child()))
	}
	if !parent.Exists {
		return fmt.Sprintf("%sthe foreign key from %s to %s (%s): the previous release's schema has neither table",
			replayAccepted, fk.child(), fk.parent(), fk.Migration), nil
	}
	target := column{relation: named(parent.Schema, parent.Table)}
	if len(parent.Columns) == 0 {
		return "", fk.refusal(fmt.Sprintf("cannot name the columns of %s it references in the previous release", target))
	}
	var problems []string
	for _, write := range writes {
		if write.relation() == target.relation {
			if write.Kind != "UPDATE" || slices.Contains(parent.Columns, write.Column) {
				problems = append(problems, fmt.Sprintf("the previous release runs %s at %s", write.description(), write.At))
			}
			continue
		}
		for _, source := range parent.Sources {
			if write.relation() != named(source.Schema, source.Table) {
				continue
			}
			// TRUNCATE ... CASCADE reaches the parent through any foreign key.
			if write.Kind == "TRUNCATE" || source.Cascades && write.Kind != "UPDATE" ||
				write.Kind == "UPDATE" && slices.Contains(source.Keys, write.Column) {
				problems = append(problems, fmt.Sprintf("the previous release runs %s at %s, which cascades into %s", write.description(), write.At, target))
			}
		}
	}
	if len(problems) > 0 {
		return "", fk.refusal(strings.Join(problems, "; "))
	}
	referenced := make([]string, len(parent.Columns))
	for i, name := range parent.Columns {
		referenced[i] = column{relation: target.relation, name: name}.String()
	}
	sources := fmt.Sprintf("no foreign key of %s cascades from another table", target)
	if len(parent.Sources) > 0 {
		names := make([]string, len(parent.Sources))
		for i, source := range parent.Sources {
			names[i] = column{relation: named(source.Schema, source.Table)}.String()
		}
		sources = fmt.Sprintf("nor writes that cascade into it from %s", strings.Join(names, ", "))
	}
	return fmt.Sprintf("%sthe foreign key from %s to %s (%s): the previous release's schema has no %s; "+
		"the previous release's SQL runs no DELETE, TRUNCATE or MERGE on %s and no UPDATE of %s; %s",
		replayAccepted, fk.child(), target, fk.Migration, fk.child(), target, strings.Join(referenced, ", "), sources), nil
}

type previousTable struct {
	oid    int64
	schema string
	table  string
}

// previousRelation resolves a table name in the previous schema as the migration would; oid is
// 0 when the schema has no such table.
func previousRelation(ctx context.Context, tx pg.Tx, schema, table string) (previousTable, error) {
	var found previousTable
	err := tx.QueryRow(ctx, pg.Read(`
		select coalesce(c.oid::bigint, 0), coalesce(n.nspname::text, ''), coalesce(c.relname::text, '')
		from (
			select pg_catalog.to_regclass(case when $1::text = ''
				then pg_catalog.format('%I', $2::text)
				else pg_catalog.format('%I.%I', $1::text, $2::text)
				end) as oid
		) target
		left join pg_catalog.pg_class c on c.oid = target.oid
		left join pg_catalog.pg_namespace n on n.oid = c.relnamespace
	`, schema, table)).Scan(&found.oid, &found.schema, &found.table)
	return found, err
}

func checkReplayTrigger(ctx context.Context, tx pg.Tx, trigger triggerCheck) (string, error) {
	table, err := previousRelation(ctx, tx, trigger.Schema, trigger.Table)
	if err != nil {
		return "", trigger.refusal(fmt.Sprintf("could not read the previous schema: %v", err))
	}
	return judgeTrigger(trigger, newTableFacts{Exists: table.oid != 0})
}

func checkReplayForeignKey(ctx context.Context, tx pg.Tx, fk foreignKeyCheck, writes []previousWrite) (string, error) {
	child, err := previousRelation(ctx, tx, fk.Schema, fk.Table)
	if err != nil {
		return "", fk.refusal(fmt.Sprintf("could not read the previous schema: %v", err))
	}
	parent, err := previousRelation(ctx, tx, fk.ParentSchema, fk.ParentTable)
	if err != nil {
		return "", fk.refusal(fmt.Sprintf("could not read the previous schema: %v", err))
	}
	facts := parentFacts{Exists: parent.oid != 0, Schema: parent.schema, Table: parent.table, Columns: fk.ParentColumns}
	if facts.Exists {
		if len(facts.Columns) == 0 {
			err := tx.QueryRow(ctx, pg.Read(`
				select coalesce(pg_catalog.array_agg(a.attname::text order by u.n), '{}')
				from pg_catalog.pg_constraint k
				cross join lateral unnest(k.conkey) with ordinality as u(attnum, n)
				join pg_catalog.pg_attribute a on a.attrelid = k.conrelid and a.attnum = u.attnum
				where k.conrelid = $1::bigint::oid and k.contype = 'p'
			`, parent.oid)).Scan(&facts.Columns)
			if err != nil {
				return "", fk.refusal(fmt.Sprintf("could not read the primary key of %s in the previous release: %v", fk.parent(), err))
			}
		}
		if facts.Sources, err = previousCascadeSources(ctx, tx, parent.oid); err != nil {
			return "", fk.refusal(fmt.Sprintf("could not read the foreign keys of %s in the previous release: %v", fk.parent(), err))
		}
	}
	return judgeForeignKey(fk, newTableFacts{Exists: child.oid != 0}, facts, writes)
}

// previousCascadeSources walks the previous schema's foreign keys up from the parent. A table is
// a cascading source when each step from it down to the parent cascades deletes or key updates.
func previousCascadeSources(ctx context.Context, tx pg.Tx, parent int64) ([]cascadeSource, error) {
	type step struct {
		oid       int64
		cascading bool
	}
	var sources []cascadeSource
	position := map[int64]int{}
	queue := []step{{oid: parent, cascading: true}}
	seen := map[step]bool{queue[0]: true}
	for len(queue) > 0 {
		current := queue[0]
		queue = queue[1:]
		rows, err := tx.Query(ctx, pg.Read(`
			select c.confrelid::bigint, n.nspname::text, p.relname::text,
			       c.confdeltype in ('c', 'n', 'd'), c.confupdtype in ('c', 'n', 'd'),
			       array(select a.attname::text from unnest(c.confkey) with ordinality as k(attnum, n)
			             join pg_catalog.pg_attribute a on a.attrelid = c.confrelid and a.attnum = k.attnum
			             order by k.n)
			from pg_catalog.pg_constraint c
			join pg_catalog.pg_class p on p.oid = c.confrelid
			join pg_catalog.pg_namespace n on n.oid = p.relnamespace
			where c.conrelid = $1::bigint::oid and c.contype = 'f' and c.confrelid <> c.conrelid
			order by c.conname
		`, current.oid))
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var oid int64
			var schema, table string
			var deletes, updates bool
			var keys []string
			if err := rows.Scan(&oid, &schema, &table, &deletes, &updates, &keys); err != nil {
				rows.Close()
				return nil, err
			}
			if oid == parent {
				continue
			}
			i, known := position[oid]
			if !known {
				i = len(sources)
				position[oid] = i
				sources = append(sources, cascadeSource{Schema: schema, Table: table})
			}
			cascading := current.cascading && (deletes || updates)
			sources[i].Cascades = sources[i].Cascades || cascading
			if current.cascading && updates {
				for _, key := range keys {
					if !slices.Contains(sources[i].Keys, key) {
						sources[i].Keys = append(sources[i].Keys, key)
					}
				}
			}
			if next := (step{oid: oid, cascading: cascading}); !seen[next] {
				seen[next] = true
				queue = append(queue, next)
			}
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return sources, nil
}
