# envoy-floor-census

The census of one NATS hub's listener protocol floor.
At its start and every five minutes it reads the connections of each of the hub's servers from the server's monitoring port, `/connz?auth=true`, every page.
It logs each whole census, and serves the listener connections below the floor, the builds of the auth callout and the time of the last complete census on `/metrics`, for the alert rules of `packages/envoy/alerts`.

It holds no NATS credential.
The request that asks a hub for the same list, `$SYS.REQ.SERVER.PING.CONNZ`, needs the system account, which can also reconfigure the hub and close its connections.
The monitoring port asks for no credential and names every connection.
On a hub that serves no private project, a deployment admits this process to that port with a network policy.
On a hub that serves private projects no other pod may read the port, so a reader inside each server's pod reads it instead ([The reader](#the-reader)).

One process reads one hub.
The Envoy image carries it as `/usr/local/bin/envoy-floor-census`.

## Settings

Every setting is a variable of its environment; the census takes no command-line argument.

| Variable | Meaning |
| --- | --- |
| `ENVOY_FLOOR_CENSUS_HUB` | Required. The `hub` label of its series and the hub of its record: the host and port of the first server in Dispatch's `NATS_URLS`, as that setting writes them, with no scheme and no credential. The alert on an admitted floor probe joins the two programs' series on it, and the alert on a stopped census names the hub by it. |
| `ENVOY_FLOOR_CENSUS_SERVERS` | Required. The monitoring URL of each of the hub's servers, or of the reader in its pod, comma separated, such as `http://hub-0.example:8222,http://hub-1.example:8222`. Each names one server, never an address that reaches several, and has no credential, path, query or fragment. |
| `ENVOY_FLOOR_CENSUS_INTERVAL` | How often the census is taken, a Go duration. Default `5m`. |
| `ENVOY_FLOOR_CENSUS_METRICS_ADDR` | Required. The address `/metrics` and `/healthz` are served on, such as `:9090`; port 0 binds a port of the system's choosing, which the log's first line names. |
| `ENVOY_FLOOR_CENSUS_READER_ADDR` | Makes the process a reader, which serves on this address and takes no census. Refused beside `ENVOY_FLOOR_CENSUS_METRICS_ADDR`. `ENVOY_FLOOR_CENSUS_SERVERS` then names the one server of the reader's own pod, and the other settings are not read. |

A setting that is missing or that it cannot use ends the process at once, exit 2, with a log line that names it and repeats no credential.
An address it cannot bind exits 1.
It exits 0 at SIGTERM or an interrupt.

## The reader

A reader runs beside one of the hub's servers, in the same pod, and reads the monitoring port there, at `localhost`.
It answers `GET /connz` in the form of that port, one page for each request, so a census reads a server through its reader as it reads one directly, and judges completeness by the same rules.
It keeps no state and takes no census.

An answer has the server's id, its total and each connection's id.
It has the name and the user of a listener's connection and of the auth callout's, the connections that a record names.
Any other connection is an id with `"other": true`, and one that names no user yet is an id alone.
So a pod that reaches the reader learns no name, subject or address of any other client.

`gcp:ClusteredNatsHub` renders a reader in each hub pod with its input `floorCensus` (`packages/envoy/infra/docs/clustered-nats-hub.md`).

## A complete census

A census is complete only when it read every connection of every server its settings name.
Each of these makes it incomplete:

- a server that does not answer within 10 seconds, answers another status than 200, or answers something other than a list of connections;

- a page that does not begin with the last connection of the page before it, which shows that a connection closed between the two reads;

- a list that ends before the server's own total or passes it, or that takes more than 64 pages of 1,024 connections;

- a server that restarts between two pages, or two settings that reach one server;

- a connection that names no user, whose kind cannot be read, as one that has not finished connecting.

An incomplete census never counts as a clean one.
It leaves the time of the last complete census where it was, and clears nothing that an earlier census found.
What it did find on the servers it could read still counts.

The census reads the servers its settings name and no other, so a hub that gains a server needs that server's URL added.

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
| `servers` | For each server its settings name: `server`, the URL's host and port; `server_id`, the id it answered; `total`, the connections it counts; `pages`, how many were read; `complete`; and `error`, why it was not read whole |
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
