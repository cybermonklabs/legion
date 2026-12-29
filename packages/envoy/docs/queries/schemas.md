# The inputs of the query files

The DuckDB files in this directory read Envoy's log lines, the listener's census records, the stream read and the repeated consumer-list and session-registry reads.
Each reads its inputs as JSON lines, one JSON object per line, with the columns that this page fixes, never with a schema that DuckDB works out from a sample of the first records and files.
An entry's column, or a key of a read's row, that this page does not name is not read.

## How a file runs

A file takes its parameters as DuckDB variables, which the run sets before the file:

| Variable | Value |
| --- | --- |
| `window_start`, `window_end` | The window `[window_start, window_end)` as `TIMESTAMPTZ`: the measured UTC day. |
| `entries` | The copy's files: a list of paths, or one glob. |
| `stream` | The stream read's files. |
| `consumers` | The consumer-list reads' files. |
| `registry` | The repeated session-registry reads' files. |
| `native_reads` | The native-context head read's files, ordinary observations and each candidate day's terminal observation. |

A file that reads an input fails where its variable is not set.
A file that does not read an input leaves its variable unread.
DuckDB reads each path as a glob pattern, so a path that holds `*`, `?` or `[` can match other files.

```sh
duckdb -no-init -no-agent -bail -jsonlines \
  -cmd "SET VARIABLE window_start = TIMESTAMPTZ '2026-12-23T00:00:00Z'; SET VARIABLE window_end = TIMESTAMPTZ '2026-12-24T00:00:00Z'; SET VARIABLE entries = ['copy/*.json']; SET VARIABLE stream = ['stream.json']; SET VARIABLE consumers = ['consumers.json'];" \
  -f recipients.sql
```

Each file prints one JSON object per row of its answer, in a fixed order.
Each file sets DuckDB's time zone to UTC, so a minute, a 5-minute window and a printed time are UTC's.
Each file reads an RFC 3339 time as a `TIMESTAMPTZ`, to the microsecond, and drops any finer digit.

## The copy's entries

The copy is what `gcloud logging copy` writes to Cloud Storage: one Cloud Logging entry for each line or record, one entry per line of a file.
For most queries it spans from 5 minutes before the measured day to 5 minutes after it.
The copy of R10's records that `absent_population.sql` reads spans from 72 hours and 5 minutes before the day to 5 minutes after it.
The queries keep the measured day as `[window_start, window_end)` even where their inputs extend beyond it.
The files read three columns of an entry:

| Column | Type | Value |
| --- | --- | --- |
| `timestamp` | `TIMESTAMPTZ` | The time the program wrote in the line, which the window is applied to; never `receiveTimestamp`, the time Logging received it. |
| `severity` | `VARCHAR` | The entry's severity. |
| `jsonPayload` | `JSON` | The line's keys, each taken out by its name. |

Each line that `eventline` writes, a mark line among them, carries `event`, `program`, `replica`, `lifetime_id`, `lifetime_start` and `line` under `jsonPayload`; the listener's census records carry `msg` `envoy census record`, `kind`, `record_seq`, `replica`, `lifetime_id`, `lifetime_start` and `ts`, the record's own time, which no file here reads: each file reads an entry's time from the entry's `timestamp`.
A copy that runs again over the same hours repeats entries, so a file that counts entries counts each pair of `lifetime_id` and `line`, or of `lifetime_id` and `record_seq`, once.

## The stream read

The read of one day of the stream: one row for each stored message that the read holds.

| Key | JSON type | Value |
| --- | --- | --- |
| `seq` | number | The message's stream sequence. |
| `time` | string, RFC 3339 | The time the stream stored the message. |
| `subject` | string | The message's full subject. |
| `family` | string | The subject's family, by Envoy's table of subject families (`eventline.SubjectFamily`), after a private project's leading `private.<KEY>.` is taken off. |
| `data_bytes` | number | The size of the message's data, without its headers or subject. |
| `sender_notice` | string | `dead_letter` when the envelope's `source` is `envoy` and its `dedupe_key` starts with `envoy.dead-letter.`, `receipt` when that source is `envoy` and the key starts with `envoy.receipt.`, and the empty string otherwise. |

The read takes `source` and `dedupe_key` from the envelope to classify `sender_notice` and keeps no part of the message's body.
Without this key in the stream read, `recipients.sql` and `fanout_bytes.sql` count a dead letter as an ordinary message.
`recipients.sql`'s `histogram` part and every part of `fanout_bytes.sql` exclude `dead_letter` sequences and keep receipts.
The histogram and the byte products count recipients of kind `session` alone, not `role` or `durable`.
The `recipients` and `left_out` parts keep every stored message and every recipient kind.
The full subject serves the consumer join and the ClickHouse count: it stays inside the production project and is dropped after both.

## The repeated session-registry read

The registry is read every minute, starting at least 72 hours before the planned day and continuing through the measured day.
Each read writes one row for each session entry it holds:

| Key | JSON type | Value |
| --- | --- | --- |
| `read_time` | string, RFC 3339 | The time of the registry read. |
| `session_id` | string | The session's id. |
| `updated_at` | string, RFC 3339 | The entry's last registration time, `UpdatedAt` in the session bucket, not the time of the read. |

The session bucket keeps an entry for 2 hours, so a read of the day alone cannot recover the preceding 72 hours.
`absent_population.sql` uses `updated_at` as an accepted registration time only where it lies in an unproven span.
It applies the reading of `record_gaps_tails.sql` to the day and its 72-hour history, with the extra 5 minutes on each side.
The span includes both endpoints.
A role claim or a refused edge heartbeat also moves `updated_at`, so a session whose entry they moved can read as present there.
A registry entry supplies both seen and present evidence, never presence alone.

A session is seen by an accepted registration or a relay-socket record within the 72 hours before a minute.
It is present with a registration at most 300 seconds old, or an open relay socket whose lifetime has a kept record of any kind at or after the minute, the socket's own closed record included.
The query pairs socket records by `lifetime_id` and `pairing`, not by a registration.
It answers one row per minute of the measured day, `minute` and `absent`, including zero counts.
A is the largest `absent` count of the day.

## The consumer-list reads

The consumer list of the stream, read each minute through the window, from before its start to after its end: one row for each consumer that each read lists.

| Key | JSON type | Value |
| --- | --- | --- |
| `read_time` | string, RFC 3339 | The time of the read. |
| `name` | string | The consumer's name. |
| `created` | string, RFC 3339 | The consumer's creation time, `created` in its information. |
| `filters` | array of strings | Its filter subjects: `filter_subject`, or `filter_subjects`; an empty array where it has none, which matches every subject. |
| `metadata` | object of strings | Its configuration's metadata; an empty object where it has none. |
| `delivered_stream_seq` | number | `delivered.stream_seq`. |
| `ack_floor_stream_seq` | number | `ack_floor.stream_seq`. |

A session's consumer is one whose `metadata` holds `envoy.session_id`, as a fresh-mode consumer's does, or whose name is `s-` followed by the session id, as a fixed-name consumer's is.
Any other consumer is a durable, named in the `envoy.durable_ack` lines by its logical name: its `metadata`'s `envoy.logical`, or else its name.

## The native-context head reads

The window's operator sends `native_context_head_request.json` every 60 seconds with the other per-minute reads.
The JSON file names the request subject, the unchanged request body and the connection's inbox prefix:

```json
{
  "subject": "$JS.API.STREAM.INFO.KV_envoy_context_records",
  "body": {"subjects_filter": "$KV.envoy_context_records.h.*.*"},
  "inbox_prefix": "_INBOX_legion_jsread"
}
```

The connection uses the existing `natsgrant.JSRead()` grant and `natsgrant.JSReadInbox`, with no additional permission.
The filter matches `h.<session>.<context>`, including its retained KV deletion marker, but not `h.sync`.
A KV key listing cannot replace stream information: it omits deleted keys.
The read knows a native session only by its head in `KV_envoy_context_records`.
Where a native delivery without such heads runs, or ran in the 72 hours before a day, no row shows it, and the day must not be measured.

### Account choice

Before the first account hold, the existing static `legion-jsread` connection sits in the sole store account, `$G`.
The topology supplies `$G` as both the reached store and the only store account, without a declaration.
After the first hold and before the containment cut, the `jsread` kind in `CLIENTS` reaches `JETSTREAM` through the same-name `$JS.API.>` import.
`JETSTREAM` is then the only store account.
The layout declaration supplies the reached store, the step's store accounts and any declared placement of `KV_envoy_context_records`.
A missing placement is recorded as an empty `bucket_store`, never as an inferred `STORE` placement.

Once the declaration has both `JETSTREAM` and `STORE` and their reader accounts, the operator sends the same request through both configured diagnostic connections: `READER_JETSTREAM` reaches `JETSTREAM`, and the declared reader of `STORE` reaches `STORE`.
The query knows the two store accounts by these names, those of the layout declaration (`natslayout.JetStreamAccount`, `natslayout.StoreAccount`), and reads each reader's name from `reader_accounts`.
Each reader imports the seven `jsread` request patterns from its own store alone, including `STREAM.INFO.*`, without aliases or another exporter.
A declaration with only `READER_JETSTREAM` remains single-connection mode; the existence of the first reader does not start paired mode.
No Kubernetes, census or system-account read chooses placement.
A hold can leave a read missing or refused; neither result proves absence.

### Recorded JSON lines

Each line records one candidate request and its raw response, or the failure that prevented a response.
The operator fixes this schema before the window starts.
Requests in one observation share `read_id`, `kind` and `day`.
A paired observation has one row per reader, including a row for a reader that did not answer.
Read ids are unique across observations.

| Key | JSON type | Value |
| --- | --- | --- |
| `read_id` | string | The observation's unique id, shared by both candidates in paired mode. |
| `kind` | string | `ordinary` or `terminal`. |
| `day` | string | A terminal observation's candidate UTC day, `YYYY-MM-DD`; empty for an ordinary observation. |
| `started_at` | string, RFC 3339 | The request's UTC start time, rounded down to the microsecond. |
| `completed_at` | string, RFC 3339 | The UTC time the response or recorded failure completed, rounded up to the microsecond; not earlier than `started_at`. |
| `mode` | string | `static` before the first hold; `single` while one configured connection serves; `paired` after both reader/store pairs are declared, and in no other row. |
| `account` | string | The connection's actual account: `$G`, `CLIENTS`, `READER_JETSTREAM` or the declared reader account of `STORE`. |
| `store_account` | string | The store account this connection reaches. |
| `store_accounts` | array of strings | All store accounts in this topology or declaration step. |
| `reader_accounts` | object of strings | The declaration's store-to-reader mapping, for example `{"JETSTREAM":"READER_JETSTREAM","STORE":"READER_STORE"}`; `{}` before readers exist. |
| `bucket_store` | string | The declaration's placement of `KV_envoy_context_records`, or empty where it declares none. |
| `result` | string | `response` when raw API JSON arrived; otherwise `no_responders`, `timeout`, `refused` or `malformed`. |
| `response` | object or null | The original API response object, unmodified; null without a decoded response. |

The recorded times carry microseconds, rounded so that the query never reads a request as shorter than it was, or a late terminal observation as on time.

The query uses the raw response to classify an answer, rather than trusting a recorded zero to mean absence.
It reads only these response fields, each of the JSON type given; a response whose field has another type is malformed and unread, never an answer with no head:

| Response path | JSON type | Meaning |
| --- | --- | --- |
| `config.name` | string | Must be `KV_envoy_context_records` for a success. |
| `cluster.leader` | string | Must be nonempty for a success; a leaderless success is unread. |
| `state` | object | Must be present for a success. |
| `state.subjects` | object, or omitted | The requested subject listing, where each key is one matching head subject and an omitted or empty map has zero heads. |
| `error.err_code` | number with no fraction or exponent | `10059` means stream-not-found, with no `cluster` object and no leader required; other errors are unread. |

For example, an accepted empty success can omit its subjects map:

```json
{"config":{"name":"KV_envoy_context_records"},"cluster":{"leader":"example-server"},"state":{}}
```

A missing stream instead returns an error, without a cluster:

```json
{"error":{"code":404,"err_code":10059,"description":"stream not found"}}
```

These examples show the fields the query reads, not a replacement for keeping each complete raw response.
A standalone server also supplies a leader name in a successful stream-information response.

### Accepted observations and day flags

A single connection's successful response shows its matching heads.
Its 10059 response shows no head only if the connection reaches the step's sole store account, or the declaration places the bucket in that reached store.
Thus a sole-store `$G` or `JETSTREAM` 10059 can show no head without a declared bucket placement.
With two store accounts and no declared placement, a single connection's 10059 is incomplete.
A 10059 from the wrong store is incomplete even when another store holds the bucket.

In paired mode, one success naming the stream and the other candidate's 10059 identify the stream's store.
Both candidates returning 10059 mean not provisioned and no head.
Two successes, one missing candidate, a refused request, no responders, a timeout, an API error or a malformed or leaderless success leave the observation unread.
A 10059 alone never replaces the other candidate's answer in paired mode.
In either mode, a row leaves its observation unread where it lacks `started_at` or `completed_at`, or where its `mode` disagrees with the reader accounts that its declaration gives `JETSTREAM` and `STORE`.
So does a row whose `account` is a declared reader's while its `store_account` is not that reader's store.

For UTC candidate day D, ordinary observations have request start times in `[D - 72 hours, D + 24 hours)`.
Each day also needs its own terminal observation, whose requests all start at or after D + 24 hours and complete no later than 60 seconds afterward.
The observation uses its earliest candidate request start and latest candidate completion.
The query flags a day with any head in an accepted observation, without exactly one accepted terminal observation, or with a gap of at least 72 hours between accepted observations, terminal included.
The first gap begins at D - 72 hours.
Every gap ends at the later observation's completion and begins at the earlier observation's request start, so request duration cannot shorten it.
An unread ordinary observation counts as missing and flags nothing by itself.
A day with no ordinary observations has a gap of at least 96 hours before its terminal observation and is flagged.
A final ordinary observation just before midnight cannot replace the terminal observation or see a head registered after it.
A head remains at least 72 hours after its context retires, and its deletion marker remains for 72 more hours, so a shorter gap cannot hide a native session that registered and retired between reads.

`native_day_flags.sql` takes candidate days from `[window_start, window_end)` and prints one JSON-exportable `day` (`YYYY-MM-DD`) and boolean `native` per candidate, ordered by day.
The measurement runs the request and query unchanged and exports these rows for the `-day-flags` input of `envoy-profiles from-queries`, the program of the delivery benchmark, which this repository does not hold.
Flags only remove candidates: a head first seen after midnight can flag the preceding day, and retained heads and deletion markers can flag later days.
The first candidate whose row has `native: false` remains available for the measurement.
