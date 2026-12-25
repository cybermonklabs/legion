# The audit reader

`envoy-audit-reader` records each write of a stream on the Envoy hub.
nats-server publishes an audit event on `$JS.EVENT.ADVISORY.API` for each answer of its JetStream API, a success or an error, in the account of the client that asked.
The reader subscribes to that subject and writes one JSON object for each line of its standard output.
A deployment's alert policies read those lines.
The reader's own log goes to standard error, and none of its lines holds the `schema` key.

It runs as two replicas or more, each of which reads every event.
A reader that is away misses what the hub publishes then, because the hub keeps no audit event.

## Run it

```sh
envoy-audit-reader \
  --servers nats://hub.example:4222 \
  --service-token-file /var/run/secrets/envoy-nats/token \
  --replica "$POD_NAME" \
  --listen :8080 \
  --maker dispatch/dispatch \
  --maker UAEXAMPLEPUBLICKEYOFASTATICUSER
```

- `--servers`: the hub's URLs, separated by commas.
  The reader tries them in the order given at each connect.

- `--service-token-file`: the platform token that the hub's auth callout admits the reader by, as the service `audit-read` (`packages/envoy/infra/docs/nats-permissions.md`, "Audit reader and drills").
  The reader reads the file again at each connect, and waits for a file that is missing or empty.

- `--replica`: the name that each line gives this reader.

- `--maker`: an identity that may write a stream, exactly as the hub names it in `client.user`: `<kind>/<machine id>` or `<kind>/<account>` for a service of the callout, or the public key of a static user.
  Repeat it for each one.
  A reader with no maker does not start.

- `--listen`: the address of `GET /readyz`, `:8080` by default.

- `--digest`: print the digest of the makers given and exit, without a connection.
  The digest is `sha256:` and the SHA-256 of the makers, each once, sorted by their bytes, each followed by a line feed.

`/readyz` answers 200 while the reader reads and its latest heartbeat counts a whole minute since its start or its latest gap, and 503 with the reason otherwise.
A reader whose output takes no line answers 503 too.

## The lines

This is the one description of the lines' form.
Every line holds `"schema":"envoy.audit-reader.v1"`, its `kind`, and `replica`, the `--replica` of the reader that wrote it.
A change of any line's keys changes the schema name, so a policy that matches the old name sees no heartbeat and its alert opens.
`TestAChangeOfALinesKeysChangesTheSchemaName` in `internal/auditreader` holds each schema name to its keys.
Times are RFC 3339 in UTC.
No line reaches 16 KiB, at which containerd splits one.

### `write`

One for each audit event that answers a stream's create, update, delete or restore, from any client.
One request can give several events: a cluster answers a restore at its start and at its end, and more than one server can answer a create that is sent twice.

| Key | Value |
| --- | --- |
| `event_id` | the event's id; two replicas that read one event write the same id |
| `event_time` | when the server published the event |
| `subject` | the request's subject; empty where the event has none, as in the first answer to a restore |
| `server` | the name of the server that answered |
| `verb` | `create`, `update`, `delete` or `restore` |
| `stream_name` | the stream; empty where neither the subject nor the answer names it |
| `answer` | `success` or `error` |
| `error_code`, `error_description` | JetStream's error code and its words; absent on a success |
| `client.user` | who asked, as the hub admitted it: the callout's name for a service, or a static user's public key |
| `client.host`, `client.name` | the client's address, and the name that the client chose for its connection |
| `client.name_cut` | `true` where `client.name` is over 8 KiB of JSON and is cut there; absent otherwise |
| `client.start` | when the client's connection started; absent where the event gives none |
| `maker` | whether `client.user` is one of the makers, by an exact match; always `false` for a delete by an account's purge, whose event names the stream's last writer instead of the client that asked |

The line holds no request and no answer.
Each of the other texts is cut at 1 KiB of JSON.

### `heartbeat`

One for each clock minute, from the first that the reader reads whole, also for a minute without a connection.

| Key | Value |
| --- | --- |
| `start`, `end` | the minute |
| `events_read` | how many audit events of every kind the reader read in it |
| `events_dropped` | how many events reached the reader and were lost there: those that a full buffer dropped and those that it could not decode |
| `makers_digest` | the digest of the reader's makers |

A minute counts as read when `events_read` is above 0 and `events_dropped` is 0.

### `gap`

One for each disconnect, and one for each minute and cause in which events were lost.

| Key | Value |
| --- | --- |
| `cause` | `disconnect`: no connection read; `drop`: the reader was slower than the events came; `undecoded`: an event had a form that the reader does not know |
| `start`, `end` | the span |
| `events_dropped` | how many events were lost; absent on a disconnect, whose count nobody knows |

A disconnect's gap starts when the connection closed.
Where the connection had gone silent, or the last event read was sent more than 5 seconds before the close, the gap starts at that event's time.
It ends at the first event read 2 seconds or more after the hub confirmed the new subscription: by then each server of the hub knows of it.
A connection that the reader replaces before its user ends, or because its server shuts down for an update, gives no gap.

## Test it against a hub

The harness runs two readers on a hub of three servers in one process, which are the nats-server release that `go.mod` pins, with the broker's own auth callout.
Run it in `packages/envoy` of the release whose reader you want to test; the Envoy image does not hold it.

```sh
go run ./internal/auditreader/cmd/harness keys
go run ./internal/auditreader/cmd/harness run --out "$dir" -- --maker listener/envoy-hub --maker "$key"
```

`keys` prints the test key that stands for each static user of a deployment's hub, so a set of makers can hold it.
The keys are the same in each run.

`run` passes the arguments after `--` to the readers, but gives each reader its own `--servers`, `--service-token-file`, `--replica` and `--listen`.
It waits until both readers are ready.
Then it creates, updates, snapshots, deletes, restores and deletes a stream as each identity that writes streams, sends each drill's delete, stops one server and starts it again, and stops all three for `--outage` and runs on for `--after` (3 minutes each).
`--services` takes a deployment's `BROKER_NATS_SERVICES`, so the callout names each service as that deployment does; the default is example entries.

It writes these files to `--out`:

- `a.jsonl` and `b.jsonl`: each reader's lines, as `{"received":"<time>","instance":"a","line":"<the line>"}`.

- `steps.jsonl`, also printed: the nats-server version, the keys, and each connect, request, server stop and server start, stamped with the moment it began.
  Each scratch stream's description is the text of the `marker` step, so a line that holds the text holds a body.

- `a.log` and `b.log`: each reader's own log.
