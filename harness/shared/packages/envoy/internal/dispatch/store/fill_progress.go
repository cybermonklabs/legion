package store

import (
	"errors"
	"fmt"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
)

func progressRowGone(sentinel, err error) error {
	if errors.Is(err, pgx.ErrNoRows) || ReadSQLState(err).Is(pgerrcode.UndefinedTable, pgerrcode.UndefinedFunction) {
		return fmt.Errorf("%w: %w", sentinel, err)
	}
	return err
}
