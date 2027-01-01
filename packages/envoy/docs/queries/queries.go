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
// The measurement runs each file unchanged, with the DuckDB release that bazel/tools/pins.yaml
// pins. Under Bazel the tests run that release and fail without it. A direct go test runs the program
// that DUCKDB names.
//
// Each input is JSON lines, one object a line. The read_json calls of a file name the top-level keys
// that it reads, with their types; the file reads no other top-level key, and its text shows which
// keys it takes out of jsonPayload and response. A time is an RFC 3339 string, read to the
// microsecond; a finer digit is dropped.
//
// # The measured day
//
// Every number comes from one complete UTC day, except the count of empty instances
// (empty_instance.sql), whose day is chosen by that count's own sources. The planned day is the
// first that starts at least 72 hours after both the new build serves in production and the window's
// reads start. If the planned day does not qualify, every number takes the first of the six days
// after it that does, and the report names each skipped day and why.
//
// A day qualifies where none of these holds:
//   - Its stored messages are not whole. Every read of the stream's information, from the
//     second-to-last consumer-list read before the day's start through the day's stream read, must
//     show the retention limits, and the stream read must miss no sequence but those that age took
//     from the stream's front.
//   - The durable clickhouse-notifications was created (created) after the second-to-last
//     consumer-list read before the day's start: it then writes the stream again from its first
//     message.
//   - The stream's first sequence at the stream read is above the lowest acknowledgement floor that
//     the ClickHouse count's subject list needs plus one.
//   - native_day_flags.sql flags it.
//   - A native delivery that writes no head in KV_envoy_context_records ran during the day or in the
//     72 hours before it. native_day_flags.sql cannot show that.
//
// If none of the seven days qualifies, the report says that the numbers were not measured, with each
// day's flags. The reads of each minute cannot be made again later, so they go on through the stream
// read of the day that is measured, or of the seventh day where none is.
//
// # entries: the copy of the log store
//
// One Cloud Logging entry for each line or census record, as `gcloud logging copy` writes it, from
// 5 minutes before the day to 5 minutes after it, or, for absent_population.sql, from 72 hours and
// 5 minutes before it. timestamp is the time that the program wrote in the line, and the window is
// applied to it; receiveTimestamp, the time that Logging received it, is not read. severity is the
// entry's, and jsonPayload holds the line's own keys.
//
// The programs write their lines and records to standard error. A program's marks and the
// listener's process records each come every 60 seconds, so the 5 minutes on each side hold some of
// both: an entry kept after the day bounds the tail of a lifetime that still runs, and one kept
// before the day shows a loss at its start. The log store is the _Default Cloud Logging bucket of
// the project that runs the envoy cluster. As read on 2026-12-21 it keeps an entry for 30 days, so
// the copy is made within that time. Where the day of empty_instance.sql is not the measured day,
// it has a copy of its own.
//
// # Event lines
//
// eventline/lines.go defines each line and the keys of its own. eventline/eventline.go defines the
// keys that every line carries: event, line, program, replica, lifetime_id and lifetime_start.
// These programs write the lines:
//   - envoy.delivery: the listener, at each outcome of a delivery to a session or a role.
//   - envoy.durable_ack: at each answer to the server for a message of a durable. The listener for
//     listener-<machine> and listener-ci-repairs, Dispatch for its own durables, and the daemon for
//     legion-go-<project>-*.
//   - envoy.webhook: the listener or the intake receiver, at its answer to a webhook.
//   - envoy.deregistration: the listener, at the answer of the session delete route.
//   - envoy.session_start: the listener, at a registration that starts a session.
//   - envoy.session_end: the listener, at a stop, where the reaper ends a session, and at the
//     delete of the consumer of a session that lapsed.
//   - envoy.role_send: the listener where a send enters, and Dispatch's outbox where it settles a
//     role route.
//   - envoy.jetstream_api_error: the listener, Dispatch, the intake receiver, the role service
//     and the daemon, at a call that a server answers with an error. jetstream_api_errors.sql names
//     the answers that get none.
//   - envoy.mark: each of these five programs, first at its start and then every 60 seconds. The
//     listener's first mark comes once its read of the role claims has ended.
//
// # Census records
//
// The listener writes a record for each registration that its route's handler answers, for each
// relay socket that opens or closes, every 60 seconds while its process runs, and at its stop. msg
// is "envoy census record". Every record has kind; record_seq, its number in its lifetime, which
// counts from 1 over every kind; replica, lifetime_id and lifetime_start, as a line has them; and
// ts, its time, which no file reads. The other keys follow the kind:
//   - registration: committed, false where the handler panicked before any status; status, only
//     where committed; refusal_code and refusal_fields, only where a refusal names them; and body,
//     decoded or undecoded. Only a decoded body gives session_id, plugin and plugin_version, each
//     with its known credentials masked and then cut to 256 bytes; topics, the number of topics that
//     the request names; resume, whether it carries a resume point; and client_instance_id_empty,
//     whether its trimmed client instance id is empty.
//   - relay_socket_opened: session_id and pairing, the socket's number in its lifetime.
//   - relay_socket_closed: the same two, and ended_by: listener, with the code and reason of its
//     close frame, or client_or_connection.
//   - process: none.
//   - stopping: shutdown_completed, whether every request had returned that was not hijacked;
//     serves_relay_sockets; and relay_sockets_open, their number, only where it serves them.
//
// No record joins a connection to a registration: session_id names only the session, and pairing
// joins only the two records of one socket in one lifetime.
//
// # Volume
//
// At the rates of December 2026, a day has about 6 to 7 million lines and 1.9 million registration
// records, about 8 GiB, which costs about $4. In a second, the lines are about 23 to 33
// acknowledgements on durables, 4 to 5 outcomes of deliveries to sessions, 24 webhook deliveries
// and 16 JetStream API errors. Cloud Logging bills about 1 KiB for each entry, at $0.50 a GiB after
// the free 50 GiB of a month. The lines of the durable dispatch-ci come on top: about 2 million, 2
// GiB and $1. Those of dispatch-ci-receipts and dispatch-ci-notifications are in neither figure.
// The GKE logging agent keeps up with 100 KiB a second on each node. At ten times the load, the
// cost is about $40 a day, and the listeners of one node can pass that rate, so that the agent can
// drop lines. line_gaps.sql and record_gaps_tails.sql show such a loss within their limits. The
// figure for JetStream API errors is older than the listener's expiry walk, which adds a line for each
// stream number that holds no message. Nobody has counted those lines.
//
// # stream: the read of the day's part of the stream
//
// The read holds the day's messages. Where the message at the lowest needed floor is older than the
// day, it starts there: that floor is the lowest ack_floor_stream_seq of clickhouse-notifications in
// the consumer-list reads from the second-to-last before the day's start through the second after
// its end. The stream is read after that second read and within 72 hours of the message at the
// floor. The messages from before the day serve only the ClickHouse count's subject list, and each
// file here leaves them out by the window.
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
// consumer of each read. The stream's own information is read with each of them, and no file here
// reads it: it says for the choice of the day which retention the stream had.
//   - read_time: string, the time of the read.
//   - name: string, the consumer's name.
//   - created: string, its creation time, created in its information.
//   - filters: array of strings, its filter_subject or filter_subjects; empty where it has none,
//     which matches every subject.
//   - metadata: object of strings, its configuration's metadata; empty where it has none.
//   - delivered_stream_seq: number, delivered.stream_seq.
//   - ack_floor_stream_seq: number, ack_floor.stream_seq, the sequence up to which every message is
//     acknowledged. The ClickHouse count reads that of clickhouse-notifications, and no file here does.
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
// One row for each request. In paired mode an observation has one row for each reader, also for one
// that did not answer.
//   - read_id: string, one id for the requests of one observation, unique across observations. A row
//     without one is unread.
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
//     config, state and state.subjects as objects, config.name and cluster.leader as strings,
//     error.err_code as an integer, so 10059.0 is none, and each subject's count as an integer that
//     is not negative, and takes an answer with another type as unread.
//
// The flags only remove days. A head that registers just after midnight can flag the day before, and
// a retired head or its delete marker can flag later ones.
//
// # Numbers that no file here reads
//
// The deliveries to ClickHouse are read from its table events.bus, one query for each subject,
// since a query with no subject in its filter can pass the reader's limits:
//
//	SELECT DISTINCT MD5(body) FROM events.bus
//	WHERE stream = 'ENVOY_NOTIFICATIONS' AND subject = {subject:String}
//	  AND written_at >= {from:DateTime64(3, 'UTC')} AND written_at < {to:DateTime64(3, 'UTC')}
//
// The table holds no stream sequence and keeps a redelivered message as a second row. So a pair of
// subject and body counts once in the day, and two messages with the same subject and body count
// once. The subjects are those of the stream read that match the filters of
// clickhouse-notifications.
//
// A subject with more than 50 MB or 25,000 messages is read in slices of written_at, and a body
// that repeats across slices counts once. A query that fails a limit is halved, down to one minute.
// A minute that still fails takes count() of its rows. Where that fails too, the minute takes the
// subject's messages in the stream read above the durable's acknowledgement floor one read before
// the last read before the minute, and up to its delivered sequence one read after the first read
// after the minute. The report flags each minute read in one of these two ways, and the day's count
// is then an upper bound.
//
// Two limits of this count. A pair whose earlier copy was written before the day can be missed: a
// message that the durable's floor had passed by then is neither in the list of subjects nor in a
// minute taken from the stream read. And the count holds only where the clocks of the reads and of
// ClickHouse differ by less than one read, and where the durable's floor does not fall, as it can
// after the stream loses data.
//
// Five numbers come from metrics and from the servers' own answers:
//   - Messages stored each minute: at each minute's end, max by
//     (stream_name)(nats_stream_last_seq{namespace="envoy",stream_name="ENVOY_NOTIFICATIONS"}),
//     less the highest value of every earlier minute, and never below 0. It is never a rate of one
//     series and never a sum across copies, since each copy of the stream has a series of its own.
//     A minute with no fresh sample is unread, and the next read minute's rise covers both. The
//     first minute takes the minute before the window as its baseline. A stream made again or
//     restored is missed, and so is a purge past its end.
//   - Connections an hour: the rise of each server's nats_varz_total_connections. A reconnect is a
//     new connection there, so the number holds both. nats_varz_connections gives the connections
//     that are open.
//   - Writes to each key-value bucket: the rise of the last sequence of the bucket's stream.
//   - JetStream calls and errors: the rise of api.total and api.errors in each server's /jsz.
//     jetstream_api_errors.sql says why they are no sum of its rows.
//   - Registrations refused, by cause: the rise of the listener's envoy_registrations_refused_total
//     by its label cause. registrations_accepted.sql says which refusals no scrape reads.
package queries

import "embed"

// Files holds each query file and native_context_head_request.json under its name.
//
//go:embed *.sql *.json
var Files embed.FS
