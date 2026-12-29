package api

import (
	"github.com/jackc/pgx/v5"
)

type checkStateWritesKey struct{}

type checkStateWrites struct {
	steps []func(pgx.Tx) error
}
