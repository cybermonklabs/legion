package api

import "github.com/sjawhar/envoy/internal/dispatch/store"

// localSettingSQL is the statement queueLocalSetting queues, named so a test that traces a batch
// can tell it from any other set_config call and from a SET.
const localSettingSQL = `select set_config($1, $2, true)`

// queueLocalSetting queues name = value for the rest of batch's transaction:
// set_config(name, value, true), whose is_local holds the value until the transaction ends, as SET
// LOCAL does. A batch sent on the pool outside an explicit transaction runs as one implicit
// transaction, so the value holds for the batch's later statements and is gone after it. SET LOCAL
// applies there too, but Postgres warns of each one sent outside a transaction block ("SET LOCAL
// can only be used in transaction blocks"); set_config does not, and costs no round trip more.
func queueLocalSetting(batch *store.Batch, name, value string) {
	batch.Queue(localSettingSQL, name, value)
}
