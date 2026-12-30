# Dispatch HTTP server

See the [HTTP API](https://cybermonklabs.github.io/legion/dispatch/reference/api/), [HTTP API v1](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/), [configuration](https://cybermonklabs.github.io/legion/dispatch/reference/configuration/) and [operating limits](https://cybermonklabs.github.io/legion/dispatch/reference/limits/) references.

## Build and run

```sh
cd packages/envoy
go build -o envoy-dispatch ./cmd/dispatch
./envoy-dispatch settings
```

`bun run dispatch:local` empties and reseeds the local database `dispatch_local`.
Where `DATABASE_URL` names a loopback address or a Unix socket, it empties the database behind that URL instead, even a remote one through a tunnel.
Unset it unless you mean to erase that database.

```sh
bun run dispatch:local
```

## Measurements outside Bazel

The version-size measurement and the repack command's copy and source-timeout checks run in an external build Job with the `versionmeasure` build tag.
The Bazel vet targets compile these files, but no Bazel target runs them: the size measurement exceeds the 60-second case cap, and the repack checks start their own PostgreSQL 18 cluster with pgvector and pg_textsearch.
Run each by name from `packages/envoy`: `go test -tags versionmeasure -count=1 -timeout 90m -run '^<name>$' ./cmd/dispatch`, with `DISPATCH_TEST_DATABASE_URL` naming a test PostgreSQL server and `pg_config` on `PATH` naming a PostgreSQL 18 whose library holds pgvector and pg_textsearch.

## Two builds at once

Document edit-size enforcement rolls out in two builds.
The first build contains the complete accounting, marker-aware compaction and stale-append protection, with new-message size facts disabled by a code constant.
It preserves and updates size facts that another capable process wrote, including the ranges of a message whose sender still holds its end.
Messages without size facts retain the earlier release's behavior when their waiting content lands.
If loading an existing sender-held message enables staged replay, the first build still refuses a new message that would need sender-held ranges before applying its start, because it records no facts for that new message.

Finish that rollout and drain every process of an earlier build before deploying the second build, which enables new-message size facts.
Check the deployment's rollout completion and remaining pods; live rows in `server_processes` alone do not prove that an older process has stopped serving.
An older process can still serve after a missed heartbeat.

During the second rollout, both builds read and update the same message facts.
They share the original message identity, saved sizes, waiting deletions and consumed deletion credit across its stored parts and the ranges still held by its sender.
The sender's rest has no stored content or content digest; each resend is measured and judged with the saved sizes of the same message.
Before applying the start, and again while holding the append lock, the server checks the document's limit of 2^20 descriptor cells and 64 MiB.
For one message with R sender-held ranges and D waiting deletion ranges, the costs are `1+R+D` cells and `R*(80+64*D)` bytes.
A message can keep waiting although the document has all that it depends on, because its check failed.
When a connection sends such a message again, the server offers the waiting messages once more, for each queue-progress value or reduction in document text size, whether or not the queue has space.
An unsaved frame gets status 0 and a resync request when queue progress can change its answer.
After the second build has served, rollback is safe to the first capable build, but not to a build that predates its compaction and append protections.
The activation pull request records the capable build's commit and the completed rollout evidence.

## Tests

Run `bazel test //packages/envoy/cmd/dispatch:dispatch_test` from the repository root for the first shard of this package's untagged tests, and `:dispatch_test_shard_<n>` for each other one.
