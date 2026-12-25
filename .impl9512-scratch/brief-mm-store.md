# Brief: block mm-store (INFRA-9512)

Read `/legion/scratch/tmp/impl9512/brief-common.md` first, then your block `blocks/mm-store.md` (plan v55), `blocks/_global-constraints.md`, `blocks/_decisions.md`, `blocks/_how-confirm.md`, `blocks/rows-header.md` and `blocks/rows-mm-store.md`. Read `docs/testing/a-go-test-that-opens-a-nats-client.md`.

Goal: the marks store: `bus.Client.ListSubjects` (paged listing, new `internal/bus/subject_listing.go`), the owner's own mark keys in `internal/fanout/store/owner_marks.go` (`WriteOwnKey`, `PurgeOwnKey`, `RecordGate` and the rest the block names, with `refreshStores`' gate merge in `owner.go`), and the adapter `internal/fanout/store/marks.go` (`OpenMarks`, `MarksConfig`, every method the block names, on the partition's pinned connection, leader reads, the four write outcomes), with every test, row and control the block names written first and failing. The rig's stand-ins (`fanouttest`, block mm-rig, with `Options.Marks` making both mark stores, the end durables and the owner lane) and the mark core (`internal/fanout/marks`, block mm-rules) exist in your tree; use them, do not edit them.

Writable paths:
- `packages/envoy/internal/bus/subject_listing.go` and `subject_listing_test.go` / `subject_listing_live_test.go` (new). Read `internal/bus/stream_status.go` and use its pager; do not edit it: another worker (block mm-core) edits `stream_status.go` at the same time (it adds `StreamStatus.MaxAge`). If your listing needs a change inside `stream_status.go`, write it in your own file, or message that worker (`write agent://MmCore`) with the exact change and wait for its answer.
- `packages/envoy/internal/fanout/store/`: the new files the block names (`owner_marks.go`, `marks.go` and their tests), the block's tests in `stored_headers_live_test.go` and `fence_room_live_test.go`, and in `owner.go` only `refreshStores`' gate merge. Not `readers.go` or its tests: the other worker edits the presence reader there.
- The re-cut of existing controls whose context your `owner.go` edit changes (the block says how), and new control patches the block names.
Touch nothing else, no BUILD files.

Checks: each new test by name, one at a time, `-tags natslive -parallel 1 -count=1` (the store package's natslive tests start in-process NATS servers: never two at once from you); `go -C /legion/workspaces/cybermonklabs/legion/infra-9512/packages/envoy vet -tags natslive ./internal/fanout/store/ ./internal/bus/`; `gofmt -l` on your files; each control applied, failing its named test, reversed. INFRA-8633's owner tests that your `owner.go` edit reaches, by name.

Report path: `/legion/scratch/tmp/impl9512/report-mm-store.md` (keep it current).
