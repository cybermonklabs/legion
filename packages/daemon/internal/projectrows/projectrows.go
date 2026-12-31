// Package projectrows moves the rows of a project to its new key when Dispatch renames the project.
package projectrows

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// projectTables lists each table of the store's schema with a project column that a statement can
// set, so that a rename reaches every table that keys rows by project, also one added later.
const projectTables = `select c.table_name::text
	from information_schema.columns c
	join information_schema.tables t on t.table_schema = c.table_schema and t.table_name = c.table_name
	where c.table_schema = current_schema() and c.column_name = 'project' and c.data_type = 'text'
	  and c.is_generated = 'NEVER' and t.table_type = 'BASE TABLE'
	order by 1`

// Rename moves every row of project from to project to, in each table with a project column, and
// returns how many rows it moved in each table that had one. The caller holds the project's tree
// keys, as each write of the project's issues does.
func Rename(ctx context.Context, tx pgx.Tx, from, to string) (map[string]int64, error) {
	rows, err := tx.Query(ctx, projectTables)
	if err != nil {
		return nil, fmt.Errorf("list the tables with a project column: %w", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the tables with a project column: %w", err)
	}
	moved := map[string]int64{}
	for _, table := range tables {
		tag, err := tx.Exec(ctx, "update "+pgx.Identifier{table}.Sanitize()+" set project = $2 where project = $1", from, to)
		if err != nil {
			return moved, fmt.Errorf("move the rows of project %s in %s: %w", from, table, err)
		}
		if n := tag.RowsAffected(); n > 0 {
			moved[table] = n
		}
	}
	return moved, nil
}
