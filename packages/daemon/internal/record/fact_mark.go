package record

import "github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"

const (
	markProcessed   = `insert into processed_events (source, event_id) values ($1, $2) on conflict (source, event_id) do nothing`
	forgetProcessed = `delete from processed_events where source = $1 and event_id = $2`
)

func MarkProcessedStatement(source, eventID string) pg.Statement {
	return pg.Write(markProcessed, source, eventID)
}

func ForgetProcessedStatement(source, eventID string) pg.Statement {
	return pg.Write(forgetProcessed, source, eventID)
}
