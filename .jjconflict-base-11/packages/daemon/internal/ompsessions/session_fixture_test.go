package ompsessions

import "github.com/jackc/pgx/v5"

func raw(conn *Conn) *pgx.Conn {
	trace, ok := conn.c.Config().Tracer.(*tracer)
	if !ok || trace.current() == nil {
		panic("raw: the Conn was not dialled with a tracer that saw it open")
	}
	return trace.current()
}

func backendPID(conn *Conn) uint32 { return conn.c.PID() }
