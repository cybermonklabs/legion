# The inputs of the query files

The DuckDB files in this directory give the numbers of the measurement that read Envoy's log lines, the listener's census records, the read of one day of the stream and the consumer-list reads.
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

## The copy's entries

The copy is what `gcloud logging copy` writes to Cloud Storage for the window, from 5 minutes before its start to 5 minutes after its end: one Cloud Logging entry for each line or record, one entry per line of a file.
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

A row holds no part of the message's body.
The full subject serves the consumer join alone: it stays inside the production project and is dropped after the join.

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
