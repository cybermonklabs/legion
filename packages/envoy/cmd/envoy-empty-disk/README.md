# Empty-disk admission

`envoy-empty-disk` runs as the `envoy-empty-disk` init container before `nats-server` starts.
Deployment must put `/usr/local/bin/envoy-empty-disk` in the NATS hub image and run it before `nats-server`; those external changes are not implemented by this source package.
It reads the disk and mounted ConfigMaps, and reads the other servers' monitoring ports.
It changes no disk, ConfigMap or Kubernetes object and needs no Kubernetes API rights.

## Hub image build

The hub image's build must pin one full source commit of this repository that contains this command.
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
NATS appends `jetstream` to this root, then stores the metadata group under `<root>/jetstream/<system-account>/_js_/_meta_`.
The gate discovers the account directory and requires a nonempty `<n>.blk` file in its `msgs` directory or a nonempty `snap.<term>.<index>` file in its `snapshots` directory.
A peer identity file (`peers.idx`), empty log blocks, staged temporary files and stream files alone do not make a disk whole.
A disk with a metadata log or snapshot passes before any permission or lacking-server file is read.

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
`--other-servers` is optional and takes the comma-separated server names of another hub, for example while accounts move from one hub to the other.
An `envoy-lacking-servers` entry that names one of them does not hold this server.
Without the flag such an entry holds it, like an entry with any other name that is not in `--servers`.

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

Writers import `github.com/cybermonklabs/legion/packages/envoy/emptydisk` and use `PermissionConfigMap`, `PermissionDataKey`, `Permissions`, and `EncodePermissions`.
Readers use `DecodePermissions`.
`InitContainerName` is the fixed init-container name.
Each map entry names one exact server and its expiry.
A permission admits that server only while its expiry is in the future and no more than one hour ahead.
An expired permission, an unrelated server, malformed input or an unreadable file grants nothing.
While the gate waits, each log line gives this server's name and the reason why a permission file was rejected, without the file's contents.
An absent file has no such reason, and nothing is logged where both peers pass in the first reading.
Rejection does not replace or weaken the peer checks.
A recovery writes one server's permission immediately before its empty start, then removes it when the operation ends.
Where two servers are lost, the person first waits until the survivor names no metadata leader, then stops it and starts it again, as in steps 2 and 3 of the recovery.
Only then does the first empty server start.
This order applies to permissions written by hand as well as recovery.
After the first replacement starts, a recovery must read the survivor's explicit `meta_cluster.snapshot.pending_entries` value as zero before permitting the second replacement.
A missing value is not zero.
Initial installation and a wholly lost hub need their own explicit permissions.

### Compare the two servers

Two servers count as still running only while every group with three copies has a leader.
Then neither is restarted.
While one of the two still fills, the empty server waits, and it joins by itself once that one is whole.
A person permits the empty server here only where both others are whole and the gate cannot see it, for example where messages end by an age of their own.
The comparison by content of the store that the alarm names shows whether they are whole.
Another example is a store that was deleted while one of the two was down and is still on that server's disk.
The gate can wait on it for good, and its line names the store with `store is missing from one server` or `stream_raft_group is missing`.
Where `nats stream info <store>` finds no such store, neither server lacks anything by it, and a person can permit the empty server if the line gives no other reason.

The server that still fills counts as lost as well in two cases:

- A group has had no leader for ten minutes although both servers run.
  The order for two lost servers starts from the alarm, `envoy_empty_disk_alarm`, and only where the lines of the ten minutes before it name the same group.
  It never starts from one line of the log, since each election shows such a line for some seconds.
  One alarm line alone does not show it either: the alarm counts how long the empty server has waited, not how long the group has had no leader.
  The log of the server that still fills can then hold the only copy of a confirmed message.
  A server confirms a message once it is in its log of the group, which can be before its store has it.
- Its filling has stopped: it still lacks messages of at least one store that the survivor has, and in ten minutes it has made up none of them in any such store.
  New messages that both servers take do not count as made up, and neither does a gap that shrinks only because messages end by their age.

**Write no permission in this state, empty nothing, and ask the hub's operator.**
A permission for the empty server alone is wrong here: the two servers without all messages could elect each other.

The operator takes the order for two lost servers, with these steps before the half-filled server stops:

1. Hold the writers.
2. Check that each group that has a leader, the metadata group included, shows the survivor current with lag 0.
   In no store may the survivor's last sequence be below the half-filled server's.
3. For each group without a leader, compare the last place in the group's log on both servers: first `pterm`, and where it is equal `pindex`.
   The survivor's place must not be behind the half-filled server's.
   - `/raftz?acc=<account>` on each server's monitoring port shows both fields for the groups of one account, so ask it for each account.
     `/raftz` without `acc` shows the metadata group.
   - Do not use the field `term`: it was equal on both servers in every test run that read it, also where a confirmed message was at stake.
   - Read twice, a few seconds apart, and use the places only where both readings agree.
   - A missing value, or a group that cannot be read on one of the two, counts as not passed, also where that server does not start.
4. Compare the first sequence, the last sequence and the count of messages of each store on both servers, over two minutes where messages end by age.
   Where they differ, compare that store by content: the survivor lacks nothing that the half-filled server has.
5. Where step 2, 3 or 4 does not pass, empty nothing and leave the alarm raised.
   Where step 3 does not pass, name the group and both places, and let a person decide.
6. Keep the half-filled server's old disk, or a snapshot of it, in every case, at least until the comparison at the end of the recovery is green.
   Where step 3 did not pass and a person lets the recovery go on, keep it until that person has decided about those messages.
   A green comparison does not settle them: in three test runs it was green, and a confirmed message was gone from all three servers.

`/jsz?accounts=true&streams=true&consumers=true&raft=true` names the group of each store (`stream_raft_group`) and of each reader (`consumer_raft_groups`).
Step 3 can also stop for a message that nobody confirmed, since the two servers do not show the difference.

Neither this repository nor `nats-server` 2.15.4 has a command that reads such a message from the kept disk.
The message stands there in the group's log, `<root>/jetstream/<system-account>/_js_/<group>`.
In the test runs a small program read it back: it gave a copy of that folder to a separate `nats-server` as a stream's store, and decoded the log entries in it.

### Recovery, admission and log lines

`RecoveryPermissions` operates through the recovery's `PermissionStore` adapter.
The adapter reads `PermissionConfigMap` and writes its data with the resource version it read; a conflict is an error.
`Permit(StartPermission)` replaces the prior ordered permission with exactly one server.
`PermitSecond(ctx, start, survivorName, snapshot)` refuses a second empty start without that survivor's process identity and explicit zero `PendingEntries` from a successful JetStream reading.
The recovery calls `Remove` when that operation ends.
`hubcompare.Monitor.Read` supplies this snapshot value without interpreting a missing field as zero.

Without a permission, an empty server requires both other servers' full `/healthz` to answer 200, successful leader evidence for every three-replica stream and reader and the metadata group, and the shared local-store comparison.

An unmarked `envoy-lacking-servers` entry naming either other server makes that peer not whole.
The gate compares the two peers in such a reading as well, so that it sees a hole, and its log names the stores beside the entry.
The gate uses `topology.ReadLackingEntry`; malformed entries do not admit the server.
It lists the entries of one projected version, and reads the `..data` link again after the last one: where the link has changed, that reading does not count.
A one-replica watch is not a replicated reader and needs no follower evidence.
Every required follower must be current, online and at lag zero in its group's leader's own reading.
A peer restart cancels the accumulated passes.
A group keeps its pass only while both servers list it and name the same leader, and else has to show it again.
A follower that is not current for a short time does not end the pass.
NATS can answer 200 on both peers' full `/healthz` again a minute after the leader has gone.

While waiting, the JSON log message is `envoy_empty_disk_waiting`, with `server`, `permission`, `unmet` and `waited` fields.
After ten minutes, the message is `envoy_empty_disk_alarm`, naming unmet stores and both servers' latest first, last, messages and gap figures, or the unavailable evidence.
Both messages also name each store whose comparison has passed but whose figures differ in that reading, whatever holds the gate.
So a server that still fills shows whether it goes on: in the lines of ten minutes, compare how many messages it lacks of each store.
A store that is not named held the same figures on both servers in that reading, unless the line says that items were omitted or that the servers could not be read.
A group without a leader has a text of its own, `<group>: no leader although <server> and <server> run; <server> still fills`.
The server that still fills is the one that is behind in at least one store while the other is behind in none.
The gate reads the two servers one after the other, so it compares each with the other's reading before, about five seconds earlier.
A server is behind in a store in these cases only:

- It does not have the store, and the other had it in the reading before.
- Its last sequence is lower than the other's was in the reading before.
- The last sequence is the same on both servers in both readings, and it held fewer messages in the reading before than the other holds now.

In every other case the text names none.
That is also so in a first reading, after a restart, after more than a minute without a reading, and after the clock was set back.
It is so too where a store cannot be read, where its settings differ between the servers, and where it was deleted or made again since the reading before.
It then ends with `the stores don't show which server lacks messages: compare the two as the README says before you stop one (README section: Compare the two servers)`.
Steps 2 to 4 under [Compare the two servers](#compare-the-two-servers) are that comparison.
The full `/healthz` never decides the name, since the server with every message can fail it too while a group has no leader; an unhealthy server is still a reason to wait.
Each line limits its unmet text to 8 KiB and its reader reasons to 32, with an omitted-item count when needed, and keeps groups without a leader first.
The process keeps waiting and rereading every five seconds; the alarm is not a timeout or an admission permission.
Deployment alerts consume this fixed signal and distinguish this init container from other unready pods.

## Shared comparison

`github.com/cybermonklabs/legion/packages/envoy/hubcompare` owns the comparison used by admission and recovery.
`Monitor.ReadAll` returns each server's local store state, not a leader's aggregate copy, with all process identities read before and after both inventories.
`Comparison.Observe` judges each store on its own by the last minute, and starts anew when either process start changes.
A store keeps its pass while each later minute agrees, and loses it once one does not.
The gate opens in the first reading in which both servers are healthy and every store and group has its pass.
It asks for no second such reading.

What the gate remembers from an earlier reading ends when a later reading does not confirm it:

- A store begins anew where a server does not list it, where it cannot be read, where its settings differ, and where its last sequence went back.
- A group has to show its pass again where the two servers no longer list it and name the same leader.
- After more than a minute without a reading, and after the clock was set back, both do, and the alarm names no server.
- A hole that was seen stays through all of these, until a later reading of the same store has equal figures.

A monitoring read that fails as a whole admits nobody, but keeps the readings before it for up to a minute.
A store is the same one only while both servers give the same `stream_raft_group` for it as before, since NATS gives a new one each time a store is made.
Nothing that was seen of the old store counts for a new one, a hole included, and the same holds for a reader and its `raft_group`.
A store for which a server gives no `stream_raft_group` is not known: it holds the gate, and no server is named.
A hole in such a reading belongs to the store that the other server names, or to the next one that is named where neither names one.
The group of a store or of a reader without a `raft_group` holds the gate as well; the metadata group never has one.
The time at which a store was created is no such mark, since after a restore it can differ between whole servers.

`Pair.Observe` is the reusable two-server, one-store rule for a recovery that supplies its own monitoring evidence.
`Comparison.ObserveAtLeast(at, candidate, reference)` is directional for one-disk recovery, by the same readings.
Once they span a minute, the candidate's highest count must reach the reference's lowest and its lowest first sequence must not exceed the reference's highest.
Equal figures pass immediately; a damaged reference may have fewer messages or a shorter sequence range.
There a store keeps its pass over a pause: a candidate restart, a store that was made again, a last sequence that went back and a reading that is refused cancel it, and a reference restart clears unfinished ranges only.
The recovery resets every related comparison when either required surviving server restarts.
Unreadable or unclassified stores are named and do not pass.

For each store and pair, compare `first`, `last`, `messages` and `last-first+1-messages`.
The readings that count are those of the last minute and the newest one that is at least a minute old, and none from before a pause of more than a minute.
Equal figures in one of them pass the store.
Otherwise they must span a minute, and each figure's ranges must overlap.
For a store with `max_age` above zero, the reading with the nearest ends must also have a count difference no greater than the differences in the two ends added together.
Among equally near readings, the smallest count difference is taken.
A reading with equal ends but different counts holds the store until a later reading has equal figures, also once it is older than a minute and where that reading was refused.

This compares aggregate figures, not message contents.
The last minute's rule was replayed on production's figures of 29 December, 00:35Z to 20:00Z, with one reading every 30 seconds.
The replay had 20 of the 21 stores, without `KV_envoy_presence`.
In each of its 1,156 runs of ten minutes, all stores of two servers agreed in at least one reading.
The first such reading came after 60 seconds in the median, and after 210 seconds at the latest.
Of the later readings, 91 to 98 % agreed.
The hub was whole, so this does not show how a gate waits beside a server that fills.

An earlier replay used every reading of its window, and not the last minute alone.
It measured one false alarm in 2,343 three-minute store windows.
For planted holes of 10, 100 and 1,000 messages in 213 windows per store, the missed counts were 169/0/0 in `ci_state`, 6/0/0 in `sessions`, 119/29/0 in `webhook_redelivery`, and 100/44/11 in `merge_state`.
The same replay found all holes planted in the middle of ENVOY_NOTIFICATIONS, ENVOY_CI_EVENTS, `dpop_proofs`, `interests`, `known_sessions` and `roles`.

A small loss at the old end of a store whose messages end by age is mostly not found, since it looks like messages that ended a little earlier.
Of 233 runs, a loss of the 10 oldest messages of ENVOY_NOTIFICATIONS passed in 231, of the 100 oldest in 220 and of the 1,000 oldest in 19.
ENVOY_CI_EVENTS is much the same for 10 and 100.

The servers were scraped at different instants; simultaneous reads were not measured.
Per-message expiry can remove messages from the middle at different times, so a healthy store with that setting can remain unmet and raise the ten-minute alarm.
