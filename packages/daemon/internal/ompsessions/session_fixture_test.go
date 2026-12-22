package ompsessions

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

// raw is the pgx connection a Conn dialled with a tracer (tracedConn) holds now, for a test's own
// statements outside the client's transactions: the connection that tracer saw open last, which a
// reopen replaces.
func raw(conn *Conn) *pgx.Conn {
	trace, ok := conn.c.Config().Tracer.(*tracer)
	if !ok || trace.current() == nil {
		panic("raw: the Conn was not dialled with a tracer that saw it open")
	}
	return trace.current()
}

// backendPID is the backend process ID of the connection conn holds now.
func backendPID(conn *Conn) uint32 { return conn.c.PID() }

// fixtureConn opens a separate connection to the client's test database for fixture SQL.
func fixtureConn(t *testing.T, conn *Conn) *pgx.Conn {
	t.Helper()
	return connectFor(t, conn.c.Config().ConnString())
}
