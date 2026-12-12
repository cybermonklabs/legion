package engine

import (
	"time"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
)

// This file builds every statement the engine sends.

// lockStatement takes k's lock until the transaction ends: the fact lock for Global, so a site
// that still takes that lock directly waits for the global key's task, and the engine lock of k's
// text form for any other key.
func lockStatement(k Key) pg.Statement {
	if k.kind == kindGlobal {
		return pg.Lock(pg.KeyApplyFact)
	}
	return pg.Lock(pg.KeyEngine, k.String())
}

// consumeStatement deletes the message a delivery runs for; a delivery whose delete touches no row
// runs nothing, since another delivery consumed it.
func consumeStatement(id int64, project string) pg.Statement {
	return pg.Write(`delete from messages where id = $1 and project = $2`, id, project)
}

// markStatement marks a fact's event id; it touches a row only for the delivery that made the mark.
func markStatement(f *FactMark) pg.Statement {
	return pg.Write(`insert into processed_events (source, event_id) values ($1, $2) on conflict (source, event_id) do nothing`,
		f.Source, f.EventID)
}

// forgetStatement deletes the mark a delivery made, so the event id applies again.
func forgetStatement(f *FactMark) pg.Statement {
	return pg.Write(`delete from processed_events where source = $1 and event_id = $2`, f.Source, f.EventID)
}

// sendStatement queues a message to key, due at once.
func sendStatement(project string, key Key, kind MessageKind, payload []byte) pg.Statement {
	return pg.Write(`insert into messages (project, key, kind, payload) values ($1, $2, $3, $4::jsonb)`,
		project, key.String(), string(kind), string(payload))
}

// sendAtStatement queues a message to key, due at due.
func sendAtStatement(project string, key Key, kind MessageKind, payload []byte, due time.Time) pg.Statement {
	return pg.Write(`insert into messages (project, key, kind, payload, due_at) values ($1, $2, $3, $4::jsonb, $5)`,
		project, key.String(), string(kind), string(payload), due)
}

// dueStatement reads the project's due messages of the given kinds, in due order, at most
// PumpBatch of them.
func dueStatement(project string, kinds []string) pg.Statement {
	return pg.Read(`select id, key, kind, payload from messages
		where project = $1 and due_at <= now() and kind = any($2)
		order by due_at, id limit $3`, project, kinds, PumpBatch)
}

// nextDueStatement reads when the project's next message of the given kinds falls due, null for
// none.
func nextDueStatement(project string, kinds []string) pg.Statement {
	return pg.Read(`select min(due_at) from messages where project = $1 and kind = any($2)`, project, kinds)
}

// unknownKindsStatement reads the kinds of the project's messages that no handler takes, with how
// many of each, at most PumpBatch kinds.
func unknownKindsStatement(project string, kinds []string) pg.Statement {
	return pg.Read(`select kind, count(*) from messages where project = $1 and kind <> all($2)
		group by kind order by kind limit $3`, project, kinds, PumpBatch)
}

// backoffStatement counts a failed delivery and moves the message's due time later: one second,
// doubling with each attempt, at most PumpRetryMax.
func backoffStatement(id int64, project string) pg.Statement {
	return pg.Write(`update messages set attempts = attempts + 1,
		due_at = now() + least(interval '1 second' * 2 ^ least(attempts, 9), make_interval(secs => $3))
		where id = $1 and project = $2`, id, project, PumpRetryMax.Seconds())
}
