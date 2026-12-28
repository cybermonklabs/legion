package pg

import (
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

type (
	Rows             = pgx.Rows
	Row              = pgx.Row
	CommandTag       = pgconn.CommandTag
	FieldDescription = pgconn.FieldDescription
	BatchResults     = pgx.BatchResults
	Identifier       = pgx.Identifier
	CopyFromSource   = pgx.CopyFromSource
)
