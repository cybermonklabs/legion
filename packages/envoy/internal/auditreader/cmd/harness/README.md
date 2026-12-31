# The audit reader's harness

The harness runs two audit readers (`packages/envoy/cmd/audit-reader/README.md`) on a hub of three servers in one process.
The servers are the nats-server release that `go.mod` pins, and the broker's own auth callout admits the clients.
Run it in `packages/envoy` of the release whose reader you want to test; the Envoy image does not hold it.
It starts and stops only servers of its own process.

```sh
go run $(scripts/nats-server-stamp.sh) ./internal/auditreader/cmd/harness keys
go run $(scripts/nats-server-stamp.sh) ./internal/auditreader/cmd/harness run --out "$dir" -- --maker listener/envoy-hub --maker "$key"
```

## `keys`

`keys` prints one JSON object for each static user of a deployment's hub (`gke`, `dispatch` and `envoy-hub`): a `key` step, as the table of steps below gives it.
Its `key` is the test key that stands for that user, so a set of makers can hold it.
The keys are the same in each run.

```json
{"at":"2026-12-25T12:00:00Z","step":"key","production_user":"gke","key":"UAEXAMPLEPUBLICKEY"}
```

## `run`

`run` passes the arguments after `--` to both readers.
It gives each reader its own `--servers`, `--service-token-file` and `--listen`, and the names `--replica a` and `--replica b`.
Each reader connects to a server of its own first, and can read on through the others.
Before the measured requests, and after each server restart, the hub waits for its reply wildcards on every peer's system-account route.
A restricted internal identity initializes those wildcards with `$SYS.REQ.USER.INFO`, which produces no JetStream audit event.
It also waits for the JetStream leader's statistics-backed online peer view to match the running servers exactly.

1. It waits until both readers are ready.

2. As each of six identities it creates, updates, snapshots, deletes, restores and deletes a stream of that identity's own.
   Three are the callout's services `webhook-listener`, `dispatch` and `listener`, and three are the static users of `keys`.
   For the restore, each identity also opens a connection to each of the other two servers.
   The `dispatch` service also asks for a consumer that its stream lacks, and deletes its stream once more after the last delete.

3. As each drill, the control first, it sends that drill's delete.

4. As five of the six identities, all but the static user `envoy-hub`, it asks for the info of one stream that the hub lacks, and the `dispatch` service asks twice.
   That service also asks for a consumer's create, a message and a consumer's info on that stream, and the `listener` service for the info of `missing-store-drill`, `missing-store-drill-x`, `x-missing-store-drill` and `MISSING-STORE-DRILL`.
   Before the first stop, both reader files must contain each write event, and each answer "stream not found" but the one to the message, that the hub's independent observer read.
   A client receiving its answer is not proof that either reader received the event.

5. It stops the server of the reader `a`, creates a stream as the `dispatch` service, and starts the server again.
   Before that create, it waits for that peer view to exclude the stopped server and confirms the observer's subscription on a surviving server.
   It restarts the server only after reader `b` writes the successful create event that the independent observer read, matched by event ID.

6. Once both readers are ready again, it stops all three servers for `--outage`, starts them, and runs on for `--after` (3 minutes each by default).

A stop shuts a server down with no lame-duck notice, since a reader leaves a server that gives one with no gap.
One client sends the hub a JetStream request every 50 milliseconds throughout, but a server transition can interrupt its replies and leave a zero-read heartbeat.

`--services` takes a deployment's `BROKER_NATS_SERVICES` or a part of it, one entry of each kind that the harness connects as: `webhook-listener`, `dispatch`, `listener`, `audit-read`, `audit-drill` and `audit-drill-control`.
The callout then names each service as that deployment does.
The default is example entries.
The reader and the drills hold their release's grants.
Each other identity may write only the harness's own streams, send the requests of its `missing` steps, and ask for one consumer of its own stream, which only the `dispatch` service does.

## What it writes to `--out`

- `a.jsonl` and `b.jsonl`: each reader's lines, one object for each: `{"received":"<time>","instance":"a","line":"<the line, as the reader wrote it>"}`.

- `a.log` and `b.log`: each reader's own log.

- `steps.jsonl`, also printed: one object for each step of the harness.

Every step holds `at`, the RFC 3339 time in UTC at which the harness began it, and `step`.
A stop is stamped before its server goes down, so a reader's gap starts after it.

| `step` | Its other keys |
| --- | --- |
| `version` | `nats_server`, the release of the hub's servers |
| `marker` | `text`, the description of every stream the harness creates, so a line that holds it holds a body |
| `key` | `production_user`, a static user of a deployment's hub; `key`, the test key that stands for it |
| `connect` | `identity`, `client_name` (the name of the connection), `client_server` (the server it is on) |
| `request` | `identity`, `verb` (`create`, `update`, `snapshot`, `delete` or `restore`), `stream`, `client_server`, `answer` (`success`, `error`, or `none` where no initial API answer came), `error` on a failure, and `error_code` where the server supplied an API error code |
| `missing` | `identity`, `request` (its subject), `stream` (the one asked for), `client_server`, `answer` as in a `request` step, and `error_code` where it has one: 10059 where the hub lacks the stream, 10014 for the consumer that a present stream lacks, and 10008 from a server that sees no JetStream leader |
| `ready` | `instances`, the reader that is ready; `server`, the server it reads on |
| `stop` | `server`; `instances`, the readers on it, absent where there are none |
| `start` | `server` |

`identity` is the client's `client.user` as the hub gives it: the callout's name for a service, and the test key for a static user.
So a write line and its request agree on `client.user` and `identity`, on `verb`, and on `stream_name` and `stream`.
A `missing_stream` line and its `missing` step agree on `client.user` and `identity`, on `subject` and `request`, and on `stream_name` and `stream`.
The harness asks again after an error or no answer to a snapshot or a restore, and after no answer to any other request, with a step for each time.
An unsuccessful restore is followed by a cleanup delete before another attempt.
Snapshot and restore failures after initial admission remain `error`, with their transfer phase and cause in `error`, not `none`.
Initial, restore data-chunk and final API refusals retain their supplied error code.
Failed snapshot terminal statuses remain admitted errors with their status and description, without an invented API error code.
The test hub explicitly refuses session credentials; it admits only its configured services and static users.
Each operation and readiness wait has a deadline; a failure names the request or reader that did not finish.
A hub server's fatal error ends the run at once and names the server.
