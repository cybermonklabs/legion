package issuekit

import (
	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func writeIDTaken(err error, writeID string) error {
	state := store.ReadSQLState(err)
	if state.Is(pgerrcode.UniqueViolation) && state.PgError().ConstraintName == "events_write_id" {
		return core.Errorf(apicode.WriteIDTaken, "write_id %s is carried by an event already, on this issue or another: "+
			"Dispatch stores a UUID on at most one event, so this write wrote nothing", writeID)
	}
	return err
}
