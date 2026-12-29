// Package queries holds the measurement's DuckDB query files and the native-context head read's
// request, native_context_head_request.json. A test runs each query file and sends the request as
// they are here (internal/linequery).
//
// # Running a file
//
// A file takes its parameters as DuckDB variables that the run sets before it. window_start and
// window_end bound the window [window_start, window_end) as TIMESTAMPTZ. entries, stream,
// consumers, registry and native_reads each name the files of one input, as a list of paths or as
// one glob. A file fails where the variable of an input that it reads is not set. DuckDB reads each
// path as a glob, so a path that holds *, ? or [ can match other files.
//
//	duckdb -no-init -no-agent -bail -jsonlines \
//	  -cmd "SET VARIABLE window_start = TIMESTAMPTZ '2026-12-23T00:00:00Z'; SET VARIABLE window_end = TIMESTAMPTZ '2026-12-24T00:00:00Z'; SET VARIABLE entries = ['copy/*.json'];" \
//	  -f webhooks.sql
//
// Each input is JSON lines, one object a line. A file reads the keys that its read_json calls name,
// with the types they give, and no other key. A time is an RFC 3339 string, read to the
// microsecond; a finer digit is dropped.
//
// # The measured day
//
// Every number comes from one complete UTC day. The planned day is the first that starts at least
// 72 hours after both the build serves in production and the window's reads start. A day that
// native_day_flags.sql flags, or that the ClickHouse count's conditions flag, is not measured.
// Then every number takes the next day that is not flagged, up to six days after the planned one,
// and the report names each skipped day and why. If none of these seven days passes, the report
// says that the numbers were not measured, with each day's flags. The reads of each minute go on
// until the stream read of the day that is measured, since they cannot be made again.
//
// # entries: the copy of the log store
//
// One Cloud Logging entry for each line or census record, as `gcloud logging copy` writes it, from
// 5 minutes before the day to 5 minutes after it, or, for absent_population.sql, from 72 hours and
// 5 minutes before it. timestamp is the time that the program wrote in the line, and the window is
// applied to it; receiveTimestamp, the time that Logging received it, is not read. severity is the
// entry's, and jsonPayload holds the line's own keys.
//
// # stream: the read of one day of the stream
//
// One row for each stored message.
//   - seq: number, the message's stream sequence.
//   - time: string, the time that the stream stored the message.
//   - subject: string, the full subject. It serves the consumer join and the ClickHouse count, stays
//     inside the production project and is dropped after both.
//   - family: string, the subject's family (eventline.SubjectFamily), after a private project's
//     leading private.<KEY>. is taken off.
//   - data_bytes: number, the size of the message's data without its headers and subject.
//   - sender_notice: string, dead_letter where the envelope's source is envoy and its dedupe_key
//     starts with envoy.dead-letter., receipt where that source's key starts with envoy.receipt., and
//     empty otherwise. Without it a dead letter counts as an ordinary message.
//
// The read keeps no part of a message's body.
//
// # consumers: the consumer-list reads
//
// The stream's consumer list, read every minute from before the window to after it: one row for each
// consumer of each read.
//   - read_time: string, the time of the read.
//   - name: string, the consumer's name.
//   - created: string, its creation time, created in its information.
//   - filters: array of strings, its filter_subject or filter_subjects; empty where it has none,
//     which matches every subject.
//   - metadata: object of strings, its configuration's metadata; empty where it has none.
//   - delivered_stream_seq: number, delivered.stream_seq.
//   - ack_floor_stream_seq: number, ack_floor.stream_seq, the sequence up to which every message is
//     acknowledged. The ClickHouse count reads it, and no file here does.
//
// # registry: the session-registry reads
//
// The session registry, read every minute from at least 72 hours before the planned day through the
// measured day, since the bucket keeps an entry for 2 hours: one row for each entry of each read.
//   - read_time: string, the time of the read.
//   - session_id: string, the session's id.
//   - updated_at: string, the entry's own last registration time, not the time of the read. A role
//     claim or a refused edge heartbeat moves it too.
//
// # native_reads: the native-context head reads
//
// The window's operator sends native_context_head_request.json, unchanged, every 60 seconds, and once
// more for each candidate day at or after its end: that terminal read must complete within 60
// seconds of the day's end. The request needs the jsread grant alone (natsgrant.JSRead).
//
// The account comes from the topology or the layout declaration, never from a live read, and a
// placement that is not declared is recorded as none. Before the first account hold the one jsread
// connection sits in $G, the only store account. After it, that connection sits in CLIENTS and
// reaches JETSTREAM, then the only store account. Once the declaration names JETSTREAM and STORE,
// each with its reader account, the same request goes through both readers.
//
// One row for each request:
//   - read_id: string, one id for the requests of one observation, unique across observations.
//   - kind: string, ordinary or terminal.
//   - day: string, the UTC day YYYY-MM-DD of a terminal read; empty for an ordinary one.
//   - started_at, completed_at: strings, the request's start, rounded down to the microsecond, and
//     its end, rounded up, so that no request reads as shorter than it was.
//   - mode: string, static before the first hold, single while one connection serves after it, paired
//     once both readers are declared.
//   - account, store_account: strings, the connection's account and the store account that it reaches.
//   - store_accounts: array of strings, every store account of that step.
//   - reader_accounts: object of strings, the declared reader of each store account; {} before there
//     is one.
//   - bucket_store: string, the store account where the declaration places KV_envoy_context_records;
//     empty where it places it nowhere.
//   - result: string, response where the API's JSON arrived, else no_responders, timeout, refused or
//     malformed.
//   - response: object, the API's own answer, unchanged; null where none was decoded. The query reads
//     config.name and cluster.leader as strings, state and state.subjects as objects, and
//     error.err_code as a number, and takes an answer with another type as unread.
//
// The flags only remove days. A head that registers just after midnight can flag the day before, and
// a retired head or its delete marker can flag later ones.
package queries

import "embed"

// Files holds each query file and native_context_head_request.json under its name.
//
//go:embed *.sql *.json
var Files embed.FS
