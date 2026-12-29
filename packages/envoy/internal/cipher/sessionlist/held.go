package sessionlist

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// Held is a session's stored list. The label of each connection that was let in by it is made of ID.
// List.Member counts as unknown where an older release has stored the list last.
type Held struct {
	Session string
	ID      string
	List    List
}

// ReadHeld answers every stored list as tx sees it, one for each session, whatever its number of
// connections. It locks none.
func (s Store) ReadHeld(ctx context.Context, tx pgx.Tx) ([]Held, error) {
	rows, err := tx.Query(ctx, `select held.session, held.id, held.access, held.projects, held.identity, `+effectiveMember+` from `+s.table()+` held order by held.session`)
	if err != nil {
		return nil, fmt.Errorf("sessionlist: read the held lists: %w", err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Held, error) {
		var h Held
		err := row.Scan(&h.Session, &h.ID, &h.List.Access, &h.List.Projects, &h.List.Identity, &h.List.Member)
		return h, err
	})
	if err != nil {
		return nil, fmt.Errorf("sessionlist: read the held lists: %w", err)
	}
	return held, nil
}
