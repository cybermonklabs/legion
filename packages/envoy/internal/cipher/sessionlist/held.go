package sessionlist

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type Held struct {
	Session string
	ID string
	List List
}

func (s Store) ReadHeld(ctx context.Context, tx pgx.Tx) ([]Held, error) {
	return nil, nil
}
