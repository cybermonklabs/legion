# Empty-disk admission

`envoy-empty-disk` runs as the `envoy-empty-disk` init container before `nats-server` starts.
The NATS hub image carries `/usr/local/bin/envoy-empty-disk`; the Envoy application image does not.
It reads the disk and mounted ConfigMaps, and reads the other servers' monitoring ports.
It changes no disk, ConfigMap or Kubernetes object and needs no Kubernetes API rights.

## Hub image build

The hub image's build pins one full source commit of this repository that contains this command.
Fetch that exact commit into a build stage, set its work directory to `packages/envoy`, and compile with the Go toolchain version in that commit's `go.mod`.
The recipe for each image architecture is:

```sh
GOWORK=off CGO_ENABLED=0 GOOS=linux GOARCH="$TARGETARCH" \
  go build -trimpath -buildvcs=false -ldflags='-s -w' \
  -o /out/envoy-empty-disk ./cmd/envoy-empty-disk
```

Copy `/out/envoy-empty-disk` to `/usr/local/bin/envoy-empty-disk` in the NATS hub image.
`TARGETARCH` is the hub image's Docker target architecture, `amd64` or `arm64`.
The binary needs no C runtime and carries no source checkout or Kubernetes credential.
The image's Go-license collection includes `./cmd/envoy-empty-disk` at this same pinned source commit.
The init container uses the same pinned NATS hub image as `nats-server`.

## Disk identity

`--store-dir` is the configured `jetstream.store_dir` root, for example `/data`.
It is not `/data/jetstream` unless that is the actual configured root.
NATS appends `jetstream` to this root, then stores the metadata group's peer state at `<root>/jetstream/<system-account>/_js_/_meta_/peers.idx`.
The gate discovers the account directory and checks the peer-state header and length.
A disk with this state passes before any permission or lacking-server file is read.
Stream files alone do not make a disk whole.

## Deployment contract

```sh
envoy-empty-disk \
  --server=envoy-nats-2 \
  --servers=envoy-nats-0,envoy-nats-1,envoy-nats-2 \
  --namespace=example \
  --headless-service=envoy-nats-headless \
  --monitor-port=8222 \
  --store-dir=/data \
  --permission-file=/etc/envoy-empty-disks/permissions.json \
  --lacking-dir=/etc/envoy-lacking-servers
```

The monitoring address of a peer is `http://<server>.<headless-service>.<namespace>.svc.cluster.local:<monitor-port>`.
Two repeated `--peer=<server>=<http-or-https-origin>` arguments select explicit addresses instead of this DNS form.
They must name both other servers exactly once.
`--namespace` is required only for DNS-derived addresses.

Mount the ConfigMap `envoy-empty-disks` at `/etc/envoy-empty-disks` and `envoy-lacking-servers` at `/etc/envoy-lacking-servers`.
Both mounts can be optional so a missing external object never holds a whole disk.
The empty-disk path requires a readable lacking-server object unless an own permission admits it.
Kubernetes projects an absent optional ConfigMap as an empty directory, the same as one with no entries.
So `envoy-lacking-servers` carries the `data` key `topology.LackingPresenceKey` (`envoy-lacking-servers-present`) with `topology.LackingPresenceValue` (`v1`).
Without that file, or with other bytes in it, an empty disk waits and the log names the marker.
`topology.StopsRestarts` excludes only the exact marker key and value; an invalid value is an error.
The deploy adds the marker with a merge patch of that key in the same release that pins this reader, preserving every entry.
The compatible deploy alone initializes the marker; entry writers preserve it when present and never add it when absent.
Whole-object writes use the resource version read and reread on a conflict, or writers patch only their own entry keys, so a stale write cannot restore a removed marker.
Rollback stops or reverts the marker initializer before removing only the marker key, then returns to the older parser.
Mount the whole lacking-server ConfigMap, not selected keys, so the marker and later entries are visible.
Do not use `subPath` for the permission file: the process rereads projected updates while it waits.

The permission ConfigMap has one data key, `permissions.json`, holding one JSON object:

```json
{"servers":{"envoy-nats-2":"2026-12-29T09:00:00Z"}}
```

Writers import `github.com/sjawhar/envoy/emptydisk` and use `PermissionConfigMap`, `PermissionDataKey`, `Permissions`, and `EncodePermissions`.
Readers use `DecodePermissions`.
`InitContainerName` is the fixed init-container name.
Each map entry names one exact server and its expiry.
A permission admits that server only while its expiry is in the future and no more than one hour ahead.
An expired permission, an unrelated server, malformed input or an unreadable file grants nothing.
A recovery writes one server's permission immediately before its empty start, then removes it when the operation ends.
After the first replacement starts, a recovery must read the survivor's explicit `meta_cluster.snapshot.pending_entries` value as zero before permitting the second replacement.
A missing value is not zero.
Initial installation and a wholly lost hub need their own explicit permissions.

`RecoveryPermissions` operates through the recovery's `PermissionStore` adapter.
The adapter reads `PermissionConfigMap` and writes its data with the resource version it read; a conflict is an error.
`Permit(StartPermission)` replaces the prior ordered permission with exactly one server.
For a second empty start, it refuses without the survivor's enabled-JetStream reading and explicit zero `PendingEntries`.
The recovery calls `Remove` when that operation ends.
`hubcompare.Monitor.Read` supplies this snapshot value without interpreting a missing field as zero.

Without a permission, an empty server requires both other servers' full `/healthz` to answer 200, successful leader evidence for every three-replica stream and reader and the metadata group, and the shared local-store comparison.

An unmarked `envoy-lacking-servers` entry naming either other server makes that peer not whole.
The gate uses `topology.ReadLackingEntry`; malformed entries do not admit the server.
A one-replica watch is not a replicated reader and needs no follower evidence.
Every required follower must be current, online and at lag zero in its group's leader's own reading.
A peer restart cancels the accumulated passes.

While waiting, the JSON log message is `envoy_empty_disk_waiting`, with `server`, `unmet` and `waited` fields.
After ten minutes, the message is `envoy_empty_disk_alarm`, still naming the unmet stores or evidence.
The process keeps waiting and rereading every five seconds; the alarm is not a timeout or an admission permission.
Deployment alerts consume this fixed signal and distinguish this init container from other unready pods.

## Shared comparison

`github.com/sjawhar/envoy/hubcompare` owns the comparison used by admission and recovery.
`Monitor.Read` returns each server's local store state, not a leader's aggregate copy, with process identity reads before and after the monitoring calls.
`Comparison.Observe` retains passes per store and resets them when either process start changes.
`Current.Observe` retains the leader's replicated-group passes, also reset by a required process's new start.
`Pair.Observe` is the reusable two-server, one-store rule for a recovery that supplies its own monitoring evidence.
`Comparison.ObserveAtLeast(at, candidate, reference)` is directional for one-disk recovery: over at least one minute, the candidate's highest count must reach the reference's lowest and its lowest first sequence must not exceed the reference's highest.
Equal figures pass immediately; a damaged reference may have fewer messages or a shorter sequence range.
Candidate restarts cancel those passes; a reference restart clears unfinished ranges only.
The recovery resets every related comparison when either required surviving server restarts.
Unreadable or unclassified stores are named and do not pass.

For each store and pair, compare `first`, `last`, `messages` and `last-first+1-messages`.
Equal figures in a reading pass immediately.
Otherwise, at least one minute of readings is needed, each figure's observed ranges must overlap, and no reading may have equal ends but different counts.
For a store with `max_age` above zero, the reading with the nearest ends must also have a count difference no greater than the differences in the two ends added together.
Where equally near readings disagree about a hole, the comparison does not pass.

This compares aggregate figures, not message contents.
A production replay measured one false alarm in 2,343 three-minute store windows.
For planted holes of 10, 100 and 1,000 messages in 213 windows per store, the missed counts were 169/0/0 in `ci_state`, 6/0/0 in `sessions`, 119/29/0 in `webhook_redelivery`, and 100/44/11 in `merge_state`.
The same replay found all planted holes in ENVOY_NOTIFICATIONS, ENVOY_CI_EVENTS, `dpop_proofs`, `interests`, `known_sessions` and `roles`.
The servers were scraped at different instants; simultaneous reads were not measured.
Per-message expiry can remove messages from the middle at different times, so a healthy store with that setting can remain unmet and raise the ten-minute alarm.
