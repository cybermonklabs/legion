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
<bin>/fanout-pastday logs -project <project> -out <dir>
```

The read runs `gcloud logging read`, one call for each `-split` (1 hour) of each kind of line, from `-from` (2026-11-24T00:00:00Z) to `-to` (2026-12-24T00:05:00Z), in the pods whose names start with one of `-services` (`envoy-listener`, `envoy-nats-listener`), on the listener's standard error:

- `listener subscribe`: a registration answered 200 on its full path; an unchanged heartbeat writes its line at DEBUG, which the log does not keep;
- `listener unsubscribe`: a removal of topics, every topic where it names none;
- `session reaper deleted the record of a session that reached the gone horizon with no clean stop`.

It keeps, of each entry, its `timestamp`, `pod`, `container`, `session_id` and `topics`, in `<kind>-<span start>.jsonl`.
A span whose file exists is read already, so a read started again goes on from the first span it lacks; a failed call is made again after `-retry-pause`, doubled each time, up to `-attempts`.
`-dry-run` prints each read's filter and first call and reads nothing.
`-credential-file` sets the credential gcloud uses in place of its active account.

Cloud Logging answers at most 60 `entries.list` calls a minute for a project, each of at most 1,000 entries, so a read of a million entries takes at least about 17 minutes.
