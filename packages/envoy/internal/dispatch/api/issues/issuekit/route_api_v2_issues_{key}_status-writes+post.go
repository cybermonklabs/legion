package issuekit

import (
	"slices"

	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

var writeIDKeys = []string{"event_write_ids_pkey", "events_write_id"}

func queueWriteID(ledger *docs.Ledger, writeID, key string) error {
	return core.QueueExec(ledger, `
		insert into event_write_ids (write_id, event_id, issue_key) values ($1, `+store.LatestEventID+`, $2)
	`, writeID, key)
}

func writeIDTaken(err error, writeID string) error {
	state := store.ReadSQLState(err)
	if state.Is(pgerrcode.UniqueViolation) && slices.Contains(writeIDKeys, state.PgError().ConstraintName) {
		return core.Errorf(apicode.WriteIDTaken, "write_id %s is carried by an event already, on this issue or another: "+
			"Dispatch stores a UUID on at most one event, so this write wrote nothing", writeID)
	}
	return err
}
