# W1 source change — verification pending

Workspace: `/legion/scratch/tmp/i8446-r4-prodbus`

Change id: `xuslupkuzztl`, on merge `2d61dfcfe6ee`.

The source edits are complete. No compiler, vet, test, or formatter was started. Main's instruction to finish edits and start no further such commands arrived immediately after the table file was created, before the first check. Thus there is **no observed red run, green run, race result, single-path result, or mutation catch**. The initial assignment's verification acceptance is not yet met; the commands below are pending for Main.

## Changed files

- `packages/envoy/internal/bus/every_send_payload_test.go`: new table `TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext`, in its own file. Rows cover stored-envelope publish, core publish, stored forward, window send, window request, raw stored write, and relay frame. Stored publish and forward also have kept variants. Each header-writing path has a body-only overflow and a body that fits until headers are added. Stored/core/raw/forward cells use live, cancelled, and expired contexts; window cells cover a live deadline under the relevant pending-publish/handshake condition, a live-pinned window subsequently spent, and expiry while a real connection-lock hold delays the size read. Error assertions check both sentinels and the independently counted header/body size and limit.
- `packages/envoy/internal/bus/async.go`: both `window.send` and `window.request` retain the size verdict, check `w.expired()` after the size read, then return the size verdict. The send's stale ordering comment was replaced with the reason deadline precedence matters.
- `packages/envoy/docs/architecture.md`: records deadline precedence over the size verdict, including expiry during the size read.
- `packages/envoy/.changes/unreleased/INFRA-8446-Fixed-20261218-235000.yaml`: adds the changed window-deadline outcome to the existing fragment.

No existing single-path test was folded, weakened, removed, or edited. `internal/bus/BUILD.bazel` is untouched, as assigned; Main must regenerate it.

Before Main's review fixes, `jj diff --stat` printed:

```text
...unreleased/INFRA-8446-Fixed-20261218-235000.yaml |   2 +-
packages/envoy/docs/architecture.md                 |   2 +
packages/envoy/internal/bus/async.go                |  23 +-
...es/envoy/internal/bus/every_send_payload_test.go | 454 ++++++++++++++++++++++
4 files changed, 468 insertions(+), 13 deletions(-)
```

That stat predates the review edits below. The final table file is 396 lines (`wc -l`); no later repository diff command was run. Use change id `xuslupkuzztl`, not a mutable working-copy commit id.

## Review fixes and the W4 path list

Main's four findings have source fixes:

1. Each window-deadline cell now gets its own subject from a process-wide atomic sequence. This isolates its marker from every other path/state and from later `-count` repetitions on the same shared server.
2. The permanent AST/source census, its helper, the `caller`/`check` fields, and its five parser/filesystem/map imports were removed. The behavior table does not inspect source. Main directed W4's tool to own call-site derivation and comparison instead of a permanent runtime test.
3. The request's monitoring reads use one test-owned `http.Transport` and `http.Client`, with `CloseIdleConnections` registered for cleanup. No client or transport timeout competes with `testwait.Context(t)`. Neither `http.DefaultClient` nor `http.DefaultTransport` is used.
4. Every constructed message at a direct `checkEnvelopePayload` call was read, along with the window bridge and the upstream header-size encoding. The literal sizes match those callers' headers; details follow.

Row/caller pairs for W4 comparison:

```text
stored-envelope       Client.publishStoredEnvelope   checkEnvelopePayload
stored-envelope/kept  Client.publishStoredEnvelope   checkEnvelopePayload
core                  Client.PublishCoreContext      checkEnvelopePayload
stored-forward        Client.startStoredForward      checkEnvelopePayload
stored-forward/kept   Client.startStoredForward      checkEnvelopePayload
window-send           window.send                    checkPayload
window-request        window.request                 checkPayload
raw-stored-write      Client.publishStoredRaw         checkEnvelopePayload
relay-frame           SessionConsumers.Publish       PublishMsg (nats.go refusal)
bridge only           window.checkPayload            checkEnvelopePayload
```

The unkept non-window subtest repeats its path name, for example `stored-envelope/stored-envelope/live/body-over-limit`; the kept sibling is `stored-envelope/kept/live/body-over-limit`.

### Header-size inspection

The test's expectations are literal wire-header strings, not values computed by the bus helper. Reading nats.go's `Msg.Size`/`headerSize` confirms that the physical size excludes Subject and Reply, includes `NATS/1.0\r\n`, each `key: value\r\n`, and the final CRLF. Header-map iteration order changes no length. The literal strings were counted by `printf ... | wc -c`, without running Go:

| Path | Headers at the checked message | Header bytes |
| --- | --- | ---: |
| Stored envelope | `Nats-Msg-Id: every-send-id` only | 40 |
| Stored forward | `Nats-Msg-Id: every-send-id` only | 40 |
| Kept stored envelope / kept forward | The same message id, `Envoy-Keep-For: 3h0m0s`, `Envoy-Keep-Key: every-send-key` | 96 |
| Core publish | None | 0 |
| Window send / request | Message id plus `Nats-Expected-Stream: ENVOY_NOTIFICATIONS` | 83 |
| Raw cursor write | `Nats-Expected-Last-Subject-Sequence: 0` | 52 |
| Relay frame | `Envoy-Subject: notifications.agent.ses_every_send` | 63 |

`PublishStoredAck` passes nil headers to `publishStoredEnvelope`, which adds only the message id. It does **not** add `Nats-Expected-Stream`. The kept form passes the two `Keep.header` fields before that same message-id addition. `startStoredForward` builds precisely `keep.header` plus its message id; its Reply is added later and is not counted. `PublishCoreContext` creates a headerless message. `PublishCursorAt(..., 0)` sets only the expected-last-subject-sequence header. The window callers build both headers explicitly.

These are inspected source and byte-count facts, not executed Go results.

## Request's subscription count

The request cells start `testnats.Start(t)`, not the shared `testnats.URL(t)` server. A direct connection identifies its account with `testnats.ConnAccount`; the bus client connects through a `HandshakeHold` in front of that same server. Before and after the request, the cell flushes the bus connection and reads `/subsz?acc=<account>` through that server's `MonitorURL()`. It requires `num_inserts` to be present and unchanged. The monotonic count detects a subscribe even if its error path has already unsubscribed. No stored-forward cell uses this dedicated server. If `requestSubscribed` is reached, the seam starts a held reconnect and lets the request finish within its own pre-send bound; the cell then fails that observation as well.

These are source facts, not executed results. In particular, stability under `-race -count=20` has not been demonstrated.

## Red and plant overlays preserved for Main

Evidence directory: `/legion/scratch/tmp/i8446-prodbus-evidence.xSe0AU`

- `merge-head-async.go`: exact copy of the merge-head `async.go`, saved before the product edit.
- `red-overlay.json`: replaces only `async.go` with that merge-head source. Run this first with the table to obtain the missing red evidence. Expected behavioral failures, not yet observed: `window-send/expires-during-size-read` and `window-request/expires-during-size-read`, reporting ErrTooLarge where ErrWindowDeadline is required.
- `plant-sizefirst/async.go` and `plant-sizefirst/overlay.json`: rewritten from this worker's final product `async.go`. On a spent but already pinned request, reads and returns the size error before the deadline. Target cell: `window-request/pinned-then-spent`. There is no source-census subtest; only the behavior decides the catch.
- `plant-hdr/async.go` and `plant-hdr/overlay.json`: rewritten from this worker's final product file; request's size check weighs only Subject and Data. Target cell: `window-request/live-before-handshake-and-subscribe/headers-over-limit`.
- `plant-aftersub/async.go` and `plant-aftersub/overlay.json`: rewritten from this worker's final product file; moves the request size/deadline verdict block after `ChanSubscribe` and before `requestSubscribed`. Each moved refusal synchronously calls `_ = inboxSub.Unsubscribe()`, as W4 requires. Target cells: request body's and headers' `live-before-handshake-and-subscribe` cells, at `refused request subscribed before its size check: account num_inserts = ...`.

Each overlay maps both this workspace's source path and Main's original workspace source path to the retained file. If Main checks in a different workspace, rewrite only the overlay's source-path key. If Main changes `async.go`, regenerate each plant from that new head before counting a run; these retained plants are based on this worker's source, not on a future combined head.

No overlay was executed. No plant has a recorded outcome.

## Pending exact checks

Run from `/legion/scratch/tmp/i8446-r4-prodbus/packages/envoy` unless Main has copied the files into its own workspace. Replace the binary output directory only if desired. Main's stop instruction also prohibited a formatter, so formatting has **not** been checked or applied.

```sh
gofmt -l internal/bus/every_send_payload_test.go internal/bus/async.go
flock /legion/scratch/tmp/i8446/compile.lock env GOGC=20 GOMAXPROCS=2 go vet -p=1 ./internal/bus/ ./internal/dispatch/outbox/
```

Red first on the preserved merge-head source (not run):

```sh
flock /legion/scratch/tmp/i8446/compile.lock env GOGC=20 GOMAXPROCS=2 go test -race -p=1 -c -overlay=/legion/scratch/tmp/i8446-prodbus-evidence.xSe0AU/red-overlay.json -o /legion/scratch/tmp/i8446-prodbus-evidence.xSe0AU/bus-red.test ./internal/bus/
```

Run binaries from `internal/bus` as the repository's package execution convention:

```sh
flock /legion/scratch/tmp/i8446/compile.lock env GOGC=20 GOMAXPROCS=2 /legion/scratch/tmp/i8446-prodbus-evidence.xSe0AU/bus-red.test -test.run '^TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext$' -test.count=1 -test.v -test.parallel=2 -test.timeout=3m
```

Fixed-head race compile (not run):

```sh
flock /legion/scratch/tmp/i8446/compile.lock env GOGC=20 GOMAXPROCS=2 go test -race -p=1 -c -o /legion/scratch/tmp/i8446-prodbus-evidence.xSe0AU/bus.test ./internal/bus/
```

Then run the fixed binary by exact name, one command per name, replacing `<Name>` in this command:

```sh
flock /legion/scratch/tmp/i8446/compile.lock env GOGC=20 GOMAXPROCS=2 /legion/scratch/tmp/i8446-prodbus-evidence.xSe0AU/bus.test -test.run '^<Name>$' -test.count=1 -test.v -test.parallel=2 -test.timeout=3m
```

Names found in source (none run; `-test.list` itself is also pending):

```text
TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext
TestAWindowSendPastThePhysicalLimitIsRefusedBeforeItsPublishStalls
TestAWindowRequestPastThePhysicalLimitIsRefusedBeforeItsHandshakeWait
TestAWindowSendWhoseDeadlinePassesDuringItsSizeCheckWritesNothing
TestAForwardPastThePhysicalLimitIsRefusedWhateverItsWindow
TestARawStoredWritePastThePhysicalLimitIsRefusedWhateverItsContext
TestARetainedPublishRefusalNamesTheHeaderItsOptionWrote
TestEnvelopePayloadRefusalUsesThePhysicalLimitBeforeCancellation
TestAnOversizedStoredPublishIsRefusedWhileTheConnectedFlagLags
TestPublishNamesAFramePastTheMaxPayloadTooLarge
```

Each plant needs its own race compilation and one exact-name table run. For each of `plant-sizefirst`, `plant-aftersub`, and `plant-hdr`, replace `<plant>` in these commands; do not group test names:

```sh
flock /legion/scratch/tmp/i8446/compile.lock env GOGC=20 GOMAXPROCS=2 go test -race -p=1 -c -overlay=/legion/scratch/tmp/i8446-prodbus-evidence.xSe0AU/<plant>/overlay.json -o /legion/scratch/tmp/i8446-prodbus-evidence.xSe0AU/<plant>/bus.test ./internal/bus/
flock /legion/scratch/tmp/i8446/compile.lock env GOGC=20 GOMAXPROCS=2 /legion/scratch/tmp/i8446-prodbus-evidence.xSe0AU/<plant>/bus.test -test.run '^TestEverySendRefusesAMessagePastTheMaxPayloadBeforeItWaitsOrReadsItsContext$' -test.count=1 -test.v -test.parallel=2 -test.timeout=3m
```

The repeated `-race -count=20` table run is outside this worker's pod permission and is pending Main's heavy-run route. No Job was started.

## Two direct advertisedMaxPayload callers outside the table's derivation

No extra row was added for either.

- `Client.PublishCI` (`ci_publish.go`, its direct call to `advertisedMaxPayload`): validates the subject, then calls `publishAcknowledgementClock.WithTimeout(ctx, ciPublishBound)` before the direct size read. Thus a context read can precede that check through timeout construction. It takes `c.Connection()` before the read, and `advertisedMaxPayload` itself performs the bounded connection-lock read. It has no earlier reconnect wait; payload-only oversize is refused before JSON encoding, then it calls the table-covered `publishStoredEnvelope` for the full physical-message check.
- `Client.tooLargeUnder` (`nats.go`, reached by `TooLargeToPublish` and `TooLargeToPublishByKey`): reads the atomic diagnostic cache, counts JSON without retaining it, and asks `UsesCoreTransport` for the message-id header count before its direct advertised-limit read. Those operations do not read its caller context or wait for NATS. The first caller-context read and NATS-lock wait are inside `advertisedMaxPayload`/`readWithin` itself. A cache-fitting message returns without that read. This is an early size probe, not a send path.

## Final source and overlay hashes

After the review edits, all three plant source files were recreated by copying the current product `async.go` and reapplying each plant's single semantic mutation. Product `async.go` did not change in this review round, so the regenerated plant hashes match their earlier values. The table hash changed. Existing overlay JSON files still point to the recreated source files; no overlay was run.

SHA-256:

```text
2ee5e25e68ee169bfe1c8fc54a85d7afe987810ba6ef59fe53324cb14bd36acf  packages/envoy/internal/bus/async.go
1909f1406c0088319cbf4a7a165b04eada7bd9ba6d71af6720cf7ab83b27747a  packages/envoy/internal/bus/every_send_payload_test.go
030736cfe11e1d314e37dd92443c1ee40c478721458edd69891db778cbaa71b3  packages/envoy/docs/architecture.md
43e632fad2aba6a3cb7361a886a8ac7bbae17f009aad41c312950509f69ad68e  packages/envoy/.changes/unreleased/INFRA-8446-Fixed-20261218-235000.yaml
b483b98f25519e32fab803b4f431dc49b1e89d8c3a221980311616101844392c  merge-head-async.go
376545364b3298888158d6451b2098401acaf176ddb23d871582ea93582c61eb  red-overlay.json
134bb9a50b392cb29b6abdda17496d28c4be85eb5955ef8fba559496308995f5  plant-sizefirst/async.go
0b587e548a3577f7757ebae60c8f6c0b387e0dfde7ead9605ebbc19262e51afd  plant-sizefirst/overlay.json
14df736897a5c04bff392d31a6522ff7ccaff89a147f40c5d4a7a20f6e1b6fbe  plant-aftersub/async.go
eca32533cd214d11116243f8f2f784909fed8740ed3edd100c9ebd1f446ef736  plant-aftersub/overlay.json
e532268bf26f36616305fa08af90c51c72006145ef78f59c22562169ff3b76a4  plant-hdr/async.go
6a92e4f4274351b45817274171f1a34d9e1022a24a4b293ab899ae5012afa85f  plant-hdr/overlay.json
```

The scratch-relative paths above are under `/legion/scratch/tmp/i8446-prodbus-evidence.xSe0AU`.

## Executed commands and evidence

Only source/repository inspection, scratch setup, and file edits ran. No test output exists to paste.

- `jj -R /legion/scratch/tmp/i8446-r4-prodbus log -r '@ | @- | @--' --no-graph -T 'change_id.short() ++ " " ++ commit_id.short() ++ " " ++ description.first_line() ++ "\\n"'`: initial change `xuslupkuzztl`, empty on `2d61dfcfe6ee`.
- Initial `jj ... diff --stat`: `0 files changed, 0 insertions(+), 0 deletions(-)`.
- `dispatch search --query 'INFRA-8446 size precedence' --limit 5`: five results, including Round 4 planning context; no Dispatch write.
- `find /legion/scratch/tmp/i8446-r4-prodbus/.codegraph/legion-warm.lock -mmin -1 2>/dev/null`: no path. The workspace has no `.codegraph` index, so source search/read was used.
- `ctx rules && ctx search 'INFRA-8446 size precedence'`: search reported no document matching all three terms. No decision was inferred from this absence and no memory was written.
- `mktemp -d /legion/scratch/tmp/i8446-prodbus-evidence.XXXXXX`: created the retained evidence directory above.
- `cp` saved the pre-fix `async.go` and made each plant's initial source copy; surgical edits then produced the retained plants.
- Final observed `jj ... diff --stat`: the four-file stat pasted above.

## Departures and uncertainty

Main's later instruction transfers all execution to the parent. Consequently this handoff is not an acceptance pass. The red evidence requested before the production fix was not obtained; the original source has been retained in an overlay so Main can still execute the red arm without undoing the edits. Formatting, compilation, runtime behavior, account-count stability, race freedom, and all three negative controls remain unverified. Main's review directed removal of the permanent AST guard and transferred call-site completeness checking to W4's tool; the row/caller pairs above support that comparison. The existing single-path tests remain intact. No commits, bookmarks, pushes, Gazelle, Jobs, or GitHub/Dispatch writes were made.
