package main

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// privateStep is one step of how a table's row reaches the project it belongs to: a column of the
// row (or of the row the step before reached) and the table and column it names.
type privateStep struct {
	Column, Table, Ref string
}

// privatePathSteps bounds how far a row's path to its project may run.
const privatePathSteps = 3

// privatePaths reads, for each table that reaches projects, the shortest path to it through
// single-column foreign keys and through project_key columns that name a project without one.
// projects itself has the empty path.
func privatePaths(ctx context.Context, pool *pgxpool.Pool) (map[string][]privateStep, error) {
	rows, err := pool.Query(ctx, `
		select c.relname, a.attname::text, r.relname, ra.attname::text
		from pg_constraint k
		join pg_class c on c.oid = k.conrelid
		join pg_namespace n on n.oid = c.relnamespace
		join pg_attribute a on a.attrelid = k.conrelid and a.attnum = k.conkey[1]
		join pg_class r on r.oid = k.confrelid
		join pg_attribute ra on ra.attrelid = k.confrelid and ra.attnum = k.confkey[1]
		where k.contype = 'f' and cardinality(k.conkey) = 1 and n.nspname = 'public'
		union
		select c.relname, a.attname::text, 'projects', 'key'
		from pg_attribute a
		join pg_class c on c.oid = a.attrelid
		join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p') and c.relname <> 'projects'
		  and a.attname = 'project_key' and a.attnum > 0 and not a.attisdropped
		order by 1, 2`)
	if err != nil {
		return nil, fmt.Errorf("read the foreign keys: %w", err)
	}
	steps := map[string][]privateStep{}
	for rows.Next() {
		var table string
		var step privateStep
		if err := rows.Scan(&table, &step.Column, &step.Table, &step.Ref); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read the foreign keys: %w", err)
		}
		steps[table] = append(steps[table], step)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the foreign keys: %w", err)
	}
	paths := map[string][]privateStep{"projects": {}}
	for range privatePathSteps {
		reached := maps.Clone(paths)
		for table, out := range steps {
			if _, known := reached[table]; known {
				continue
			}
			for _, step := range out {
				if rest, ok := reached[step.Table]; ok {
					paths[table] = append([]privateStep{step}, rest...)
					break
				}
			}
		}
	}
	return paths, nil
}

// privateJoin is the joins and the condition that hold a row of the first step's column to a
// private project along path, each table named t<n>.
func privateJoin(path []privateStep) (from, where string) {
	var joins []string
	for k, step := range path[1:] {
		joins = append(joins, fmt.Sprintf("join public.%s t%d on t%d.%s = t%d.%s",
			pgx.Identifier{step.Table}.Sanitize(), k+2, k+2, pgx.Identifier{step.Ref}.Sanitize(), k+1, pgx.Identifier{step.Column}.Sanitize()))
	}
	from = fmt.Sprintf("public.%s t1 %s", pgx.Identifier{path[0].Table}.Sanitize(), strings.Join(joins, " "))
	return from, fmt.Sprintf("t%d.visibility = 'private'", len(path))
}

// privateRows counts the rows of table in a private project, by its path to projects.
func privateRows(ctx context.Context, pool *pgxpool.Pool, table string, path []privateStep) (int, error) {
	query := `select count(*) from public.projects where visibility = 'private'`
	if len(path) > 0 {
		from, where := privateJoin(path)
		query = fmt.Sprintf(`select count(*) from public.%s t0 where exists (select 1 from %s where t1.%s = t0.%s and %s)`,
			pgx.Identifier{table}.Sanitize(), from, pgx.Identifier{path[0].Ref}.Sanitize(), pgx.Identifier{path[0].Column}.Sanitize(), where)
	}
	var count int
	if err := pool.QueryRow(ctx, query).Scan(&count); err != nil {
		return 0, fmt.Errorf("count the rows of %s in a private project: %w", table, err)
	}
	return count, nil
}

// privateRow reports whether a row with values is in a private project, by its table's path.
func privateRow(ctx context.Context, pool *pgxpool.Pool, path []privateStep, values map[string]any) (bool, error) {
	if len(path) == 0 {
		return values["visibility"] == "private", nil
	}
	value, ok := values[path[0].Column]
	if !ok || value == nil {
		return false, nil
	}
	from, where := privateJoin(path)
	var private bool
	query := fmt.Sprintf(`select exists (select 1 from %s where t1.%s::text = $1 and %s)`, from, pgx.Identifier{path[0].Ref}.Sanitize(), where)
	if err := pool.QueryRow(ctx, query, fmt.Sprint(value)).Scan(&private); err != nil {
		return false, fmt.Errorf("read whether a row of %s is in a private project: %w", path[0].Table, err)
	}
	return private, nil
}

// privateSeeds reads each side's paths to projects, marks each table that holds a row in a private
// project in the seed of a world on each side, and each table whose rows reach no project.
func (b *both) privateSeeds(ctx context.Context, log *runLog) ([2]map[string][]privateStep, error) {
	var paths [2]map[string][]privateStep
	log.Private, log.NoPath = map[string][2]bool{}, map[string]bool{}
	for which, s := range b.sides {
		for _, world := range slices.Sorted(maps.Keys(s.pools)) {
			pool := s.pools[world]
			if paths[which] == nil {
				read, err := privatePaths(ctx, pool)
				if err != nil {
					return paths, fmt.Errorf("the %s: %w", side(which), err)
				}
				paths[which] = read
			}
			for _, table := range b.tables {
				path, ok := paths[which][table]
				if !ok {
					log.NoPath[table] = true
					continue
				}
				private := log.Private[table]
				if private[which] {
					continue
				}
				count, err := privateRows(ctx, pool, table, path)
				if err != nil {
					return paths, fmt.Errorf("the %s's world %s: %w", side(which), world, err)
				}
				private[which] = count > 0
				log.Private[table] = private
			}
		}
	}
	return paths, nil
}

// notePrivate marks each table that a Setup's row put in a private project on one side.
func (r *runner) notePrivate(ctx context.Context, which side, pool *pgxpool.Pool, written []change) error {
	for _, row := range written {
		path, ok := r.private[which][row.Table]
		if !ok || row.New == nil || r.log.Private[row.Table][which] {
			continue
		}
		private, err := privateRow(ctx, pool, path, row.New)
		if err != nil {
			return err
		}
		if private {
			marked := r.log.Private[row.Table]
			marked[which] = true
			r.log.Private[row.Table] = marked
		}
	}
	return nil
}
