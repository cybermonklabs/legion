# envoy-floor-census

The census of one NATS hub's listener protocol floor.
At its start and every five minutes it reads the connections of each of the hub's servers from the server's monitoring port, `/connz?auth=true`, every page.
It logs each whole census, and serves the listener connections below the floor, the builds of the auth callout and the time of the last complete census on `/metrics`, for the alert rules of `packages/envoy/alerts`.

It holds no NATS credential.
The request that asks a hub for the same list, `$SYS.REQ.SERVER.PING.CONNZ`, needs the system account, which can also reconfigure the hub and close its connections.
The monitoring port asks for no credential and names every connection.
On a hub that serves no private project, a deployment admits this process to that port with a network policy.
On a hub that serves private projects nothing outside the server may read the port.
A hub of one server then runs this process beside that server, and a hub of several runs a reader beside each ([Where it runs](#where-it-runs)).

One process reads one hub.
The Envoy image carries it as `/usr/local/bin/envoy-floor-census`.

## Settings

Every setting is a variable of its environment; the census takes no command-line argument.

| Variable | Meaning |
| --- | --- |
| `ENVOY_FLOOR_CENSUS_HUB` | Required. The `hub` label of its series and the hub of its record: the host and port of the first server in Dispatch's `NATS_URLS`, as that setting writes them, with no scheme and no credential. The alert on an admitted floor probe joins the two programs' series on it, and the alert on a stopped census names the hub by it. |
| `ENVOY_FLOOR_CENSUS_SERVERS` | The monitoring URL of each of the hub's servers, comma separated, such as `http://hub-0.example:8222,http://hub-1.example:8222`. Each names one server, never an address that reaches several, and has no credential, path, query or fragment. Required unless `ENVOY_FLOOR_CENSUS_READERS` is set, and refused beside it. |
| `ENVOY_FLOOR_CENSUS_READERS` | In place of `ENVOY_FLOOR_CENSUS_SERVERS`, the URL of the reader beside each of the hub's servers, in the same form, such as `http://hub-0.example:7778,http://hub-1.example:7778`. |
| `ENVOY_FLOOR_CENSUS_INTERVAL` | How often the census is taken, a Go duration. Default `5m`. |
| `ENVOY_FLOOR_CENSUS_METRICS_ADDR` | Required. The address `/metrics` and `/healthz` are served on, such as `:9090`; port 0 binds a port of the system's choosing, which the log's first line names. |
| `ENVOY_FLOOR_CENSUS_READER_ADDR` | Makes the process a reader, which serves on this address and takes no census. Refused beside `ENVOY_FLOOR_CENSUS_METRICS_ADDR`. `ENVOY_FLOOR_CENSUS_SERVERS` then names the one server beside it, `ENVOY_FLOOR_CENSUS_READERS` is refused, and the other settings are not read. |

A setting that is missing or that it cannot use ends the process at once, exit 2, with a log line that names it and repeats no credential.
An address it cannot bind exits 1.
It exits 0 at SIGTERM or an interrupt.

## Where it runs

| Hub | Where the census runs | What is opened |
| --- | --- | --- |
| `gcp:ClusteredNatsHub` with `monitorNamespaces` | In a pod of its own, reading each server's port 8222. | 8222, to those namespaces |
| `gcp:ClusteredNatsHub` with `floorCensus` | In a pod of its own, reading each server through the reader in its pod. | The readers' port, 7778, to `floorCensus.namespaces` |
| `gcp:NatsHub` with `floorCensus` | On the hub's VM, beside its one server. | The port of its series, 9090, to the tailnet |
| `aws:NatsService` with `floorCensus` | In the hub's task, beside its one server. | The port of its series, 9090, to `floorCensus.clients` |
| A hub that a compose file runs | Beside the server, on its host ([the guide](../../deploy/README.md#the-floor-census-of-a-hub-that-a-compose-file-runs)). | What its operator opens |

`packages/envoy/infra/docs` describes each `floorCensus` input.
None of them opens the monitoring port.

## The reader

A reader runs beside one of the hub's servers, in the same pod, and reads the monitoring port there, at `localhost`.
It answers `GET /connections` with what the census takes from a server:

| Field | What it holds |
| --- | --- |
| `server_id` | The id that the server gives itself, the one name that its monitoring port's list has for it |
| `total` | How many connections the server counts |
| `read` | How many of them the reader read |
| `error` | Why it did not read them all, absent where it did |
| `connections` | The connection of each listener and each one of the auth callout, the connections that a record names: `cid`, `name` and `authorized_user` |

Of any other connection it answers nothing: no id, name, user, address or subject.
A pod that reaches the reader learns how many there are.

The reader reads every page itself for each request, since a missing page shows only in the ids of the connections that it must not name.
It keeps no state and takes no census.

## A complete census

A census is complete only when it read every connection of every server its settings name.
The census, or the reader beside a server, reads that server's pages, and both judge them by the same rules.
Each of these makes a census incomplete:

- a server that does not answer within 10 seconds, answers another status than 200, or answers something other than a list of connections;

- a page that does not begin with the last connection of the page before it, which shows that a connection closed between the two reads;

- a list that ends before the server's own total or passes it, or that takes more than 64 pages of 1,024 connections;

- a server that restarts between two pages, or two settings that reach one server;

- a reader that does not answer within a minute, says that it did not read its server whole, or read fewer connections than its server counts;

- a connection that names no user, whose kind cannot be read, as one that has not finished connecting.

An incomplete census never counts as a clean one.
It leaves the time of the last complete census where it was, and clears nothing that an earlier census found.
What it did find on the servers it could read still counts.

The census reads the servers its settings name and no other, so a hub that gains a server needs its URL, or its reader's, added.

## What it reads of a connection

A connection is a listener's when its user begins `listener/`, `webhook-listener/` or `edge-listener/`, the name that the auth callout gives each listener it admits.
A listener that connects as a static user has its public key as its user, so the census leaves it out, as the callout never judges it.
Any other connection is the auth callout's when its name is `envoy-broker-callout`, alone or before a build.

The census reads a connection's marker and build with the functions of `internal/bus` that the callout uses (`AtListenerProtocolFloor`, `ParseListenerProtocol` and `NamedBuild`).
`TestTheCensusReadsAConnectionAsTheDeployGatesJudgeDoes` holds its reading equal to that of the deploy gate's judge, `scripts/lib/listener-floor-census-judge.jq`.
The judge alone also holds a deploy for a marker that stands behind its build, which no Envoy client writes and the callout admits.

## The record

Each census is one JSON line on standard error, whose `message` is `floor census`.
Its `severity` is `WARNING` when it is incomplete or a listener is below the floor, and `INFO` otherwise.

| Field | What it holds |
| --- | --- |
| `hub` | `ENVOY_FLOOR_CENSUS_HUB` |
| `taken_at` | When the census began, RFC 3339 |
| `complete` | Whether it read every connection of every server |
| `servers` | For each server its settings name: `server`, the URL's host and port; `server_id`, the id it answered; `total`, the connections it counts; `read`, how many of them were read; `complete`; and `error`, why it was not read whole |
| `listeners` | For each listener connection: `server`, `cid`, `kind`, `authorized_user`, `name`, `marker` (`listener-protocol@<n>`, `none` or `unreadable`), `build` (`none` for a name that names no build) and `below_floor` |
| `callouts` | For each connection of the auth callout: `server`, `cid`, `name` and `build` |

A connection of any other kind counts in its server's `total`, and the record names it nowhere, not in an `error` either.

A gate that needs a clean hub takes the newest record, and requires `complete` as well as no `below_floor`.

## Series

| Series | Type | Meaning |
| --- | --- | --- |
| `envoy_floor_census_listener_below_floor{hub,build}` | gauge | The listener connections of the build that name no readable marker at or above the floor; 0 for a build whose connections all name one. |
| `envoy_floor_census_callout_build{hub,build}` | gauge | 1 for each build that a connection of the auth callout names. |
| `envoy_floor_census_last_complete_timestamp_seconds{hub}` | gauge | When the last complete census began, Unix seconds; 0 before the first. |

`build` is `legion@<commit>`, or `none` where the connection names no build.
`testdata/served-series.txt` lists each series' `# TYPE` line, which `TestTheFloorCensusServesEverySeriesOfItsList` holds equal to what the census serves and writes with `-update`.
A reader serves no series.

`/healthz` answers 200 while the process runs.
It says nothing of the hub: a census that cannot read a server is an alert, and a restart of this process would not mend it.
