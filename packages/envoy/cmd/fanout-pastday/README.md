# fanout-pastday

`fanout-pastday` copies one past day of the notification stream and the listener's registration lines, for the fan-out queries.
Every input that names a deployment, a credential or a place to write is a required flag.
Build it from `packages/envoy`:

```sh
go build -o <bin>/fanout-pastday ./cmd/fanout-pastday
```

## The stream copy

```sh
<bin>/fanout-pastday stream \
  -nats-url <nats-url> \
  -nats-user <user> \
  -token-file <token-file> \
  -inbox-prefix <inbox-prefix> \
  -out <dir>
```

The copy sends two kinds of request and no other: one `$JS.API.STREAM.INFO.<stream>`, then `$JS.API.STREAM.MSG.GET.<stream>`.
It makes no consumer and no direct get, and it reads its answers under `-inbox-prefix`, the reply prefix the user's grant allows.

It finds the day by two gets by stored time: the first message at or after `-from` (2026-12-23T00:00:00Z) and the first at or after `-to` (2026-12-24T00:00:00Z).
It then gets each sequence between them with `{"seq": N, "next_by_subj": ">"}`, which answers the message at N or the first one after it, so a deleted sequence is passed over and the next get starts after the answer.

It keeps, of each message, its sequence, stored time, subject, data size and header names, and from the envelope its `source`, whether its `dedupe_key` starts `envoy.dead-letter.` (`dead_letter`) and its role-forward class (`role_forward`).
The class is how the listener's durable reads a stored copy: `role` for a copy on an agent subject whose envelope keeps a role's topic, `other` for one that keeps any other topic than its subject, and the empty string for no forward.
The body is decoded in memory for those three envelope keys and never written.

`-out` holds:

- `stream-<first>-<last>.jsonl`: one chunk of `-chunk` sequences, one JSON object for each message the stream still holds;
- `state.json`: the day's range and the first sequence no written chunk holds, written after each chunk;
- `progress.jsonl`: the stream's information, the range and the day's sequence count, the latency baseline, each change of rate with the p99s that caused it, and each minute's rate, gets, p50 and p99.

A copy started again with the same `-out` resumes at the state's next sequence; one started with other flags refuses the directory.

At most `-in-flight` (4) gets wait at once, and `-rate` (200 a second) is the ceiling.
The p99 of the first minute's gets is the baseline; whenever the p99 of a 10-second window passes twice the baseline, or a get times out, the rate halves, and the rate it halved from becomes the ceiling.
While the p99 stays under twice the baseline, the rate steps a tenth of the ceiling back up.

The password is read from `-token-file` at each connect, so a reconnect presents the file's newest token.
The file is read again each `-token-check` (1 minute), and the connection is made again when the token changed or the connection is older than `-token-refresh` (50 minutes).

The run time is the day's sequence count over the rate: at 200 a second, 720,000 sequences an hour.
The day's messages are deleted from the stream 72 hours after they were stored, so the copy must end before then.

## The log read

```sh
<bin>/fanout-pastday logs -project <project> -containers <namespace>/<container>,... -out <logs>
```

`-containers` names each listener workload that serves the shared session registry by its namespace and container, since a container elsewhere (a test's) writes the same lines.
The read calls Cloud Logging's `entries:list` REST method on their standard error, one span of `-split` (1 hour) of each read at a time, from `-from` (2026-11-24T00:00:00Z) to `-to` (2026-12-24T00:05:00Z); `relay-gone` reads the day alone, `-day-from` to `-day-to`.
Each call asks for 1,000 entries, oldest first, and for a partial response of the fields the read keeps and the message, so each page stays small.

Each read names its line's whole message, since a filter's `=` on `jsonPayload.msg` matches the whole of it:

- `subscribe`: `listener subscribe`, a registration answered 200 on its full path; an unchanged heartbeat writes its line at DEBUG, which the log does not keep;
- `unsubscribe`: `listener unsubscribe`, written before the topics it names are removed;
- `reaped`: `session reaper deleted the record of a session that reached the gone horizon with no clean stop`, and `kept`: `session reaper kept a record it could not delete`;
- `refused-principal` and `refused-store`: the two refusals the registration route logs after it stored the session's record, `listener known-session record not written; the record may name another principal` and `listener known-session record not written; the registration is refused with the store's answer`;
- `lifetime`: `session record lifetime resolved; a session record is dropped this long after its last write`, which a listener process writes at its start, so it dates each pod and names its `live_window`, `gone_horizon` and `reap_interval`;
- `relay-gone`: the relay's stop of a session that has no record.

Each keeps an entry's `timestamp`, `namespace`, `pod` and `container`, the `session_id` of a session line, the topics of a subscribe or unsubscribe line and the settings of a lifetime line, in `<read>-<span start>.jsonl`.
A span whose file exists is read already, so a read started again goes on from the first span it lacks.
Cloud Logging answers at most 60 `entries.list` calls a minute for a project, so calls are at least `-page-pace` (1.1 seconds) apart.
A call answered 429 or 5xx, or not answered, is made again after its `Retry-After`, or after `-retry-pause` (10 seconds) doubled each time, up to `-attempts` (6) for one page; a 401 is made again at once with a new token.
The token is `gcloud auth print-access-token`'s, printed again once it is `-token-every` (30 minutes) old; `-credential-file` sets the credential gcloud uses in place of its active account.
`-dry-run` prints each read's filter and first request and reads nothing.

## The gauge read

```sh
<bin>/fanout-pastday gauge -project <project> -namespaces <namespace>,... -out <gauge>
```

The read asks Cloud Monitoring's `timeSeries.list` for the raw points of `prometheus.googleapis.com/<gauge>/gauge` for each of `-gauges` (`envoy_active_sessions`, `envoy_active_interests`) in `-namespaces`, from `-from` (2026-12-20T00:00:00Z) to `-to` (2026-12-24T00:00:00Z), with `gcloud auth print-access-token`'s token.
It keeps each point's gauge, time, value, namespace and pod (the series' `pod` label, or its instance without the port), in `gauge-<gauge>-<day>.jsonl`; a file that exists is read already.

## The entries read

```sh
<bin>/fanout-pastday entries -project <project> -namespaces <namespace>,... -containers <container>,... -out <gauge>
```

The mask needs the minutes each running pod wrote no line, and a read of every line is too large for `entries.list`.
So this read asks `timeSeries.list` for Cloud Logging's own count, `logging.googleapis.com/log_entry_count`, of the `k8s_container` entries of `-containers` in `-namespaces`, summed over each minute (`ALIGN_SUM`) and over each pod's series (`REDUCE_SUM` by pod, namespace and container), over the day (`-from`, `-to`).
It keeps each pod's lines in each minute, the 60 seconds that end at the point's end time, in `entries-<day>.jsonl`, beside the gauge files; a pod-minute with no point, or 0, is one in which that pod wrote no line.

## The queries

```sh
<bin>/fanout-pastday prepare -stream <stream> -logs <logs> -out <prepared>
<bin>/fanout-pastday query -stream <stream> -logs <logs> -gauge <gauge> -prepared <prepared> -duckdb <duckdb>
```

`prepare` gives each session its topics, the union of all its subscribe lines in the log read (`store.Merge`), which an unsubscribe does not narrow, and a session with a refusal line and no subscribe line the day's most recipient-heavy topic set.
For each session that can be a candidate in the day, it builds the filter the listener builds (`bus.SessionTopicFilter`, then `bus.SessionConsumerReduction`), keeping each controller notice lane named, since no copy holds role claims, and matches it to each subject of the day's stream copy with nats-server's own subject list.
It keeps each subscribe, refusal and reaper line from 72 hours before the day on, and each session's newest older ones, which the queries read candidacy from: a session is a candidate at a time when its newest subscribe or refusal line is at or after S, the earliest start of the pods then running, and no reaper line after it has come.

`query` runs `docs/queries/pastday_fanout.sql` (κ_f and β_f), `pastday_absent.sql` (A and its diagnostic, the mask, the candidates against the live count, the shortfall, the spacing of the pod starts behind S, and the pods' starts) and `pastday_registrations.sql`, and prints, for each, its SQL, the files of each input, its rows (the `inputs` part counts each input's rows) and what it cannot see.
An input with no file is read as empty, which the run says on stderr.
