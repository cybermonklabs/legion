package core

import "github.com/jackc/pgx/v5"

type totalledRow struct {
	pgx.CollectableRow
	total *int
}

func (row totalledRow) Scan(columns ...any) error {
	return row.CollectableRow.Scan(append([]any{row.total}, columns...)...)
}

// CollectPage reads a page that its statement joined to the total of the list: the total is the first column, and scan
// takes the others, an id that is never null first. A page past the end of the list is one row that holds the total alone.
func CollectPage[T any](rows pgx.Rows, scan func(pgx.CollectableRow) (T, error)) ([]T, int, error) {
	defer rows.Close()
	items, total := []T{}, 0
	for rows.Next() {
		if values := rows.RawValues(); values[1] == nil {
			if err := rows.Scan(append([]any{&total}, make([]any, len(values)-1)...)...); err != nil {
				return nil, 0, err
			}
			continue
		}
		item, err := scan(totalledRow{rows, &total})
		if err != nil {
			return nil, 0, err
		}
		items = append(items, item)
	}
	return items, total, rows.Err()
}
