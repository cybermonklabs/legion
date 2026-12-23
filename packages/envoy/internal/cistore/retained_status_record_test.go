package cistore_test

// retainedStatusRecord is the record Dispatch's CI read wrote through cistore.Writer.RecordStatus
// for one commit status of acme/widgets#72, keyed by the lower-cased spelling Dispatch stores, on a
// clock fixed at 2026-12-01T09:05:00Z: a record of the status alone, with no run. The listener
// writes no such record itself (Store.RecordStatusHeld writes only into a record it holds), and
// this change deletes the writer, so a record like it is one the bucket kept from before, at most
// its MaxAge. W2-D's TestTheRetainedStatusRecordIsWhatTheWriterWrote, deleted here with the
// writer, held these bytes to the writer's own.
const retainedStatusRecord = `{"owner":"acme","repo":"widgets","number":"72","sha":"0000000000000000000000000000000000000072","checks":null,"suites":null,"statuses":{"ci/preview":{"context":"ci/preview","state":"success","created_at":"2026-12-01T09:00:00Z","url":"","description":"","observed_at":1796115900000}},"last_event_at":1796115900000,"generation":0,"emitted_count":0,"settled_emitted":false,"runs_whole":true,"schema":1}`

// retainedStatusHead is the head of retainedStatusRecord, under the spelling it is keyed by.
var retainedStatusHead = readerHead{"acme", "widgets", "72"}
