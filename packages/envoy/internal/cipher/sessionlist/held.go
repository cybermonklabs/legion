package sessionlist

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

type Held struct {
	Session string
	ID      string
	List    List
}

func (s Store) ReadHeld(ctx context.Context, tx pgx.Tx) ([]Held, error) {
	rows, err := tx.Query(ctx, `select held.session, held.id, held.access, held.projects, held.identity, `+effectiveMember+`
		from `+s.table()+` held where held.ends_at > now() order by held.session`)
	if err != nil {
		return nil, fmt.Errorf("sessionlist: read held authority: %w", err)
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Held, error) {
		var h Held
		err := row.Scan(&h.Session, &h.ID, &h.List.Access, &h.List.Projects, &h.List.Identity, &h.List.Member)
		return h, err
	})
	if err != nil {
		return nil, fmt.Errorf("sessionlist: read held authority: %w", err)
	}
	return held, nil
}
