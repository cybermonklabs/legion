//go:build testhooks

package advisorystore

import "github.com/jackc/pgx/v5"

// LockTestHook tries the test-hook key of conn's backend for its session, which marks the backend
// as listening to the test hooks' fanout until the connection closes.
func LockTestHook(conn *pgx.Conn) Take {
	return take(&TestHook, Tried, Session, "", TestHookNamespace, int32(conn.PgConn().PID()))
}
