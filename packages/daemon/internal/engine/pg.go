package engine

import (
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func lockStatement(keys []Key) pg.Statement {
	if keys[0].kind == kindGlobal {
		return pg.Lock(pg.KeyEngine, keys[0].String())
	}
	texts := make([]string, len(keys))
	for i, key := range keys {
		texts[i] = key.String()
	}
	return pg.LockEngineKeys(texts)
}

func consumeStatement(id int64, project string) pg.Statement {
	return pg.Write(`delete from messages where id = $1 and project = $2`, id, project)
}

func markStatement(f *FactMark) pg.Statement {
	return record.MarkProcessedStatement(f.Source, f.EventID)
}

func forgetStatement(f *FactMark) pg.Statement {
	return record.ForgetProcessedStatement(f.Source, f.EventID)
}

func sendStatement(project string, key Key, kind MessageKind, payload []byte) pg.Statement {
	return pg.Write(`insert into messages (project, key, kind, payload) values ($1, $2, $3, $4)`,
		project, key.String(), string(kind), string(payload))
}

func sendAtStatement(project string, key Key, kind MessageKind, payload []byte, due time.Time) pg.Statement {
	return pg.Write(`insert into messages (project, key, kind, payload, due_at) values ($1, $2, $3, $4, $5)`,
		project, key.String(), string(kind), string(payload), due)
}

func dueStatement(project string, kinds []string) pg.Statement {
	return pg.Read(`select m.id, m.key, m.kind, m.payload from messages m
		where m.project = $1 and m.due_at <= now() and m.kind = any($2)
		  and not exists (select 1 from messages earlier where earlier.project = m.project
		                  and earlier.key = m.key and earlier.id < m.id and earlier.attempts > 0)
		order by m.due_at, m.id limit $3`, project, kinds, PumpBatch)
}

func nextDueStatement(project string, kinds []string) pg.Statement {
	return pg.Read(`select min(m.due_at) from messages m where m.project = $1 and m.kind = any($2)
		and not exists (select 1 from messages earlier where earlier.project = m.project
		                and earlier.key = m.key and earlier.id < m.id and earlier.attempts > 0)`, project, kinds)
}

func unknownKindsStatement(project string, kinds []string) pg.Statement {
	return pg.Read(`select kind, count(*) from messages where project = $1 and kind <> all($2)
		group by kind order by kind limit $3`, project, kinds, PumpBatch)
}

func backoffStatement(ids []int64, project string) pg.Statement {
	return pg.Write(`update messages set attempts = attempts + 1,
		due_at = now() + least(interval '1 second' * 2 ^ least(attempts, 9), make_interval(secs => $3))
		where id = any($1) and project = $2`, ids, project, PumpRetryMax.Seconds())
}
