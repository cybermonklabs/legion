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
- `state.json`: the day's range, the first sequence no written chunk holds and the written chunks' kept, deleted and undecoded totals, written after each chunk;
- `progress.jsonl`: the stream's information, the range and the day's sequence count, the latency baseline, each change of rate with the p99s that caused it, each minute's rate, gets, p50 and p99, and the closing check's `done` or `check_failed`.

A copy started again with the same `-out` resumes at the state's next sequence; one started with other flags refuses the directory.

When the copy reaches the day's end, and when it starts on a copy that has, it checks `-out` before it logs `done`.
The chunks' names must cover the range from its first sequence to the one before its end, with no gap, no overlap and none outside it.
Each chunk's lines must hold sequences of its range, in order, each once.
The chunks' lines (kept) and the sequences of their ranges with no line (deleted) must equal the state's totals, so a chunk that lost a whole line fails too.
`done` then gives the range, `kept` (each message a chunk holds a line for, the undecoded among them), `deleted`, `undecoded` (the kept messages whose body was no envelope), and this run's own `process_timeouts` and `process_errors`.
A state without totals is held to the first two checks, and its `done` names `deleted` and `undecoded` in `unverified` and gives no `undecoded` count.
A failed check logs `check_failed` with the first failure and no `done`, and the command exits 1.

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
The read calls Cloud Logging's `entries:list` REST method on their standard error, one span of `-split` (1 hour) of each read at a time, from `-from` (2026-11-24T00:00:00Z) to `-to` (2026-12-24T00:05:00Z); `relay-gone`, `role-send` and `role-claims` read the day alone, `-day-from` to `-day-to`.
Each call asks for 1,000 entries, oldest first, and for a partial response of each entry's time, resource labels and payload: the API selects no single key inside a map or a payload, so the read drops the rest itself.

Each read names its lines' whole messages, since a filter's `=` on `jsonPayload.msg` matches the whole of it:

- `subscribe`: `listener subscribe`, a registration answered 200 on its full path; an unchanged heartbeat writes its line at DEBUG, which the log does not keep;
- `unsubscribe`: `listener unsubscribe`, written before the topics it names are removed;
- `reaped`: `session reaper deleted the record of a session that reached the gone horizon with no clean stop`, and `kept`: `session reaper kept a record it could not delete`;
- `refused-principal` and `refused-store`: the two refusals the registration route logs after it stored the session's record, `listener known-session record not written; the record may name another principal` and `listener known-session record not written; the registration is refused with the store's answer`;
- `lifetime`: `session record lifetime resolved; a session record is dropped this long after its last write`, which a listener process writes at its start, so it dates each pod and names its `live_window`, `gone_horizon` and `reap_interval`;
- `relay-gone`: the relay's stop of a session that has no record;
- `role-send`: `listener publish role send` with `delivery_status` `delivered`, a role message forwarded to the session that holds the role;
- `role-claims`: the six role-claim lines that name the claimant, `listener role claim refused: the grant guard cannot vouch that the process holding the role under this session id stopped renewing it`, `listener role taken from a live predecessor because one side carries no client instance id`, `listener role claim refused: the role is held under this session id by another process`, `listener role claim landed, but the handover of the session it replaces was not judged or its record did not store; the claim is answered 503 so its client claims again`, `listener role claim refused: the takeover record of the claim did not store, so the role stays with its holder` and `listener role claim hands over no message of the session it replaces: the rule that holds a handover to one principal refused it, for the reason logged`; a claim or renewal answered 200 writes no line.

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

The read asks Cloud Monitoring's `timeSeries.list` for the raw points of `prometheus.googleapis.com/<gauge>/gauge` for each of `-gauges` (`envoy_active_sessions`) in `-namespaces`, from `-from` (2026-12-19T22:59:00Z: the day's 72 hours and the S window before them) to `-to` (2026-12-24T00:00:00Z), with `gcloud auth print-access-token`'s token.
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
<bin>/fanout-pastday prepare -stream <stream> -logs <logs> -gauge <gauge> -out <prepared>
<bin>/fanout-pastday query -stream <stream> -logs <logs> -gauge <gauge> -prepared <prepared> -duckdb <duckdb> [-live-window <duration>]
```

`prepare` gives each session its topics, the union of all its subscribe lines in the log read (`store.Merge`), which an unsubscribe does not narrow, and a session with a refusal line and no subscribe line the most recipient-heavy topic set of the sessions with a subscribe line in the day or no reaper line after their newest one before it.
It keeps each subscribe, refusal and reaper line from 72 hours before the day on, and each session's newest older ones, which the queries read candidacy from: a session is a candidate at a time when its newest subscribe or refusal line is at or after S, the earliest start of the pods then running, or a kept line follows it, and no reaper line after it has come.
So a session can be a candidate in the day only when its line that is newest at a time of the day is at or after the least S of the day's minutes, or a kept line follows it.
`prepare` reads S as `pastday_fanout.sql` does, from the start lines, the pods' first lines and the minutes the gauge and entries reads in `-gauge` show each pod ran, and a minute with no S bounds nothing.
For each session that can be a candidate in the day, it builds the filter the listener builds (`bus.SessionTopicFilter`, then `bus.SessionConsumerReduction`), keeping each controller notice lane named, since no copy holds role claims, and matches it to each subject of the day's stream copy with nats-server's own subject list, each distinct filter once for every session that carries it.
It writes each file as it goes, so it holds no line and no match in memory.
For each such session with a subscribe line, it also writes its topics from each of its unsubscribe lines before the day's end on, removed as the listener removes them (`store.Remove`), with the day's subjects their filter matches (`versions.jsonl`), and it writes the heaviest topic set, the first session that holds it, that session's epoch and the messages and bytes its filters match (`heavy.jsonl`).

`query` runs `docs/queries/pastday_fanout.sql` (κ_f and β_f, and beside them the copies the union of a session's topics adds after an unsubscribe line names them, the copies of the refusal-only candidates and the heaviest topic set), `pastday_absent.sql` (A and its diagnostic, the largest pod's live count at A's minute and in the 72 hours before it, the refusal-only candidates, the mask, the candidates against the live count, the share the proven window proves live, the role-claim shortfall, the relay's stops, the spacing of the pod starts behind S, the pods' starts, and the session starts and ends a minute: the mean over the day, the busiest minute and the busiest clock hour) and `pastday_registrations.sql`, and prints, for each, its SQL, its variables, among them each input's files, its rows (the `inputs` part counts each input's rows) and what it cannot see.
A session starts at a subscribe or refusal line when it has no such line in the 61 minutes before (the gone horizon and a reap interval), and ends at a reaper delete line.
A subscribe or refusal line proves its session live for `proven_window` seconds: the `live_window` the listener's start lines before the day's end name (5m0s on 2026-12-23), less 4.75 s, the most a line can lag its record's stamp (the registration's 3.5 s budget, the record's 1 s write and the bucket's 250 ms read).
The run stops when those lines name no live window, or several; `-live-window` then names it.
An input with no file is read as empty, which the run says on stderr.
