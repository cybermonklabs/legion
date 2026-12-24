package record

import "github.com/sjawhar/legion/daemon/internal/platform/pg"

const (
	// markProcessed touches a row only in the transaction that makes the mark, so its tag tells an
	// event's first delivery from a repeat.
	markProcessed   = `insert into processed_events (source, event_id) values ($1, $2) on conflict (source, event_id) do nothing`
	forgetProcessed = `delete from processed_events where source = $1 and event_id = $2`
)

// MarkProcessedStatement marks source's event eventID processed (MarkProcessed), as a statement a
// transaction's opening batch can carry.
func MarkProcessedStatement(source, eventID string) pg.Statement {
	return pg.Write(markProcessed, source, eventID)
}

// ForgetProcessedStatement deletes source's mark of eventID, so the event applies again
// (ForgetProcessed).
func ForgetProcessedStatement(source, eventID string) pg.Statement {
	return pg.Write(forgetProcessed, source, eventID)
}
