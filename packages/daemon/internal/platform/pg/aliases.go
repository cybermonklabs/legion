package pg

import (
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The driver's types that the typed transaction's methods take and return (Tx), under this
// package, so that a caller of Tx names no driver package. Each is pgx's or pgconn's own type: a
// value of one passes where the driver's is asked for.
type (
	Rows             = pgx.Rows
	Row              = pgx.Row
	CommandTag       = pgconn.CommandTag
	FieldDescription = pgconn.FieldDescription
	BatchResults     = pgx.BatchResults
	Identifier       = pgx.Identifier
	CopyFromSource   = pgx.CopyFromSource
)
