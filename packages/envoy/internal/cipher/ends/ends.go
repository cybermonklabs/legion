// Package ends holds the records that have ended and whose connections at the NATS hub have to go, in the
// login's own database (internal/cipher/logindb), and the pods and accounts that the operator ended.
//
// A transaction that ends a record writes a row with Write, and a row is open until a look over the hub
// has found none of its connections, or until every login from before it is over. Nothing here asks the
// hub. A kind is spelled as natscallout spells it on a connection's label.
package ends

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Store holds the rows in the tables of Schema, which logindb makes.
type Store struct {
	Pool   *pgxpool.Pool
	Schema string
}

// Row is one open row. Age is the time since a look first found it, by the database's clock.
type Row struct {
	Number              int64
	Kind, Record, Cause string
	Age                 time.Duration
}

// Ended is one end that the operator asked for: when it counts from, by the database's clock, and the number
// of the row that has its connections cut.
type Ended struct {
	At     time.Time
	Number int64
}

var errUnbuilt = errors.New("ends: not built")

// Write writes the row of a record that ends in tx.
func (s Store) Write(ctx context.Context, tx pgx.Tx, kind, record, cause string) (number int64, err error) {
	return 0, errUnbuilt
}

// WasCut is the SQL condition that the row which number names, an SQL expression, was finished as cut.
func (s Store) WasCut(number string) string { return `false` }

// Open finds the new rows and answers each open one.
func (s Store) Open(ctx context.Context) ([]Row, error) { return nil, errUnbuilt }

// Finish closes the rows as cut.
func (s Store) Finish(ctx context.Context, numbers []int64) error { return errUnbuilt }

// LastLook answers when part of the looks was last done by any process, and how long ago.
func (s Store) LastLook(ctx context.Context, part string) (at time.Time, since time.Duration, err error) {
	return time.Time{}, 0, errUnbuilt
}

// Looked stores that part of the looks is done now.
func (s Store) Looked(ctx context.Context, part string) error { return errUnbuilt }

// Sweep deletes finished rows.
func (s Store) Sweep(ctx context.Context) error { return errUnbuilt }

// EndPod ends the pod uid.
func (s Store) EndPod(ctx context.Context, uid, reason, by string) (Ended, error) {
	return Ended{}, errUnbuilt
}

// EndAccount ends the tokens of account.
func (s Store) EndAccount(ctx context.Context, account, reason, by string) (Ended, error) {
	return Ended{}, errUnbuilt
}

// PrepareIsEnded prepares the statement of IsEnded on conn.
func (s Store) PrepareIsEnded(ctx context.Context, conn *pgx.Conn) error { return errUnbuilt }

// IsEnded says whether a token is refused.
func (s Store) IsEnded(ctx context.Context, pod, account string, issued time.Time) (bool, error) {
	return false, fmt.Errorf("read: %w", errUnbuilt)
}
