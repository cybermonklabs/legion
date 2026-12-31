package core

import (
	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
)

func IsWriteID(value string) bool {
	parsed, err := uuid.Parse(value)
	return err == nil && len(value) == 36 && parsed.Version() >= 1 && parsed.Version() <= 8 &&
		parsed.Variant() == uuid.RFC4122
}

const writeIDsKey = "event_write_ids_pkey"

func queueWriteID(ledger *docs.Ledger, writeID, key string) error {
	return QueueExec(ledger, `
		insert into event_write_ids (write_id, event_id, issue_key) values ($1, `+store.LatestEventID+`, $2)
	`, writeID, key)
}

func writeIDTaken(err error, writeID string) error {
	state := store.ReadSQLState(err)
	if state.Is(pgerrcode.UniqueViolation) && state.PgError().ConstraintName == writeIDsKey {
		return Errorf(apicode.WriteIDTaken, "write_id %s is carried by an event already, on this issue or another: "+
			"Dispatch stores a UUID on at most one event, so this write wrote nothing", writeID)
	}
	return err
}
