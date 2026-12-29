// Package delivery holds the intake's own files, which write their tables, and a write of a
// table the intake's file may not write, which is reported.
package delivery

func settle(exec func(string, ...any)) {
	exec("delete from ci_event_held where delivery_id = $1 and effect = $2") // allowed: the intake's held claims
	exec("update ci_event_gaps set closed_at = now()")                       // want `^cirecordwriters: a write of ci_event_gaps, a table of Dispatch's CI record, in internal/dispatch/delivery/ci_event_intake\.go`
}
