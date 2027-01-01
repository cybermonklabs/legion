package wirekit

import (
	"github.com/jackc/pgx/v5"
)

func MissingRowV1(string) error { return pgx.ErrNoRows }
