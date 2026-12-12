package pg

import (
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// The driver's names that a daemon file outside this package uses, under this package, so that a
// file moved onto the typed transaction (INFRA-8411) names no driver package. Each is pgx's own
// type, value or function: errors.Is and errors.As keep their answers, and a value of one passes
// where the driver's is asked for.

// Rows, Row and the other types are pgx's and pgconn's own.
type (
	Rows             = pgx.Rows
	Row              = pgx.Row
	CommandTag       = pgconn.CommandTag
	PgError          = pgconn.PgError
	ConnectError     = pgconn.ConnectError
	ParseConfigError = pgconn.ParseConfigError
	FieldDescription = pgconn.FieldDescription
	BatchResults     = pgx.BatchResults
	CollectableRow   = pgx.CollectableRow
	RowToFunc[T any] = pgx.RowToFunc[T]
	Identifier       = pgx.Identifier
	CopyFromSource   = pgx.CopyFromSource
	QueryRewriter    = pgx.QueryRewriter
	NamedArgs        = pgx.NamedArgs
	StrictNamedArgs  = pgx.StrictNamedArgs
	QueuedQuery      = pgx.QueuedQuery
)

var (
	// ErrNoRows is pgx's: a query that expected a row found none.
	ErrNoRows = pgx.ErrNoRows
	// ErrTxCommitRollback is pgx's: a COMMIT the server answered with ROLLBACK.
	ErrTxCommitRollback = pgx.ErrTxCommitRollback
)

// CollectRows is pgx.CollectRows.
func CollectRows[T any](rows Rows, fn RowToFunc[T]) ([]T, error) { return pgx.CollectRows(rows, fn) }

// CollectOneRow is pgx.CollectOneRow.
func CollectOneRow[T any](rows Rows, fn RowToFunc[T]) (T, error) { return pgx.CollectOneRow(rows, fn) }

// AppendRows is pgx.AppendRows.
func AppendRows[T any, S ~[]T](slice S, rows Rows, fn RowToFunc[T]) (S, error) {
	return pgx.AppendRows(slice, rows, fn)
}

// RowTo is pgx.RowTo.
func RowTo[T any](row CollectableRow) (T, error) { return pgx.RowTo[T](row) }

// RowToStructByPos is pgx.RowToStructByPos.
func RowToStructByPos[T any](row CollectableRow) (T, error) { return pgx.RowToStructByPos[T](row) }

// ForEachRow is pgx.ForEachRow.
func ForEachRow(rows Rows, scans []any, fn func() error) (CommandTag, error) {
	return pgx.ForEachRow(rows, scans, fn)
}

// CopyFromRows is pgx.CopyFromRows.
func CopyFromRows(rows [][]any) CopyFromSource { return pgx.CopyFromRows(rows) }

// StructArgs is pgx.StructArgs.
func StructArgs(sa any) QueryRewriter { return pgx.StructArgs(sa) }

// SafeToRetry is pgconn.SafeToRetry: err came before anything was sent to the server.
func SafeToRetry(err error) bool { return pgconn.SafeToRetry(err) }

// Timeout is pgconn.Timeout: err is a context's end or a network timeout.
func Timeout(err error) bool { return pgconn.Timeout(err) }
