# Codex adapter reproductions at dec5ec719e74cee2dbc16d58b82b62f3326f426a

## Location and dependencies for every case

The original runs used Bun 1.4.4. Both `.test.ts` files were at the root of a private copy of `/legion/scratch/tmp/revD/head`, beside `packages/`, not inside `packages/claude-envoy`. Run each command from that copy's root. Use a fresh private directory for `TMPDIR`; the commands below use `$scratch` for its absolute path. The original copy was `$scratch/subject`.

These were the links under the copy's root `node_modules/`:

- `@legion/envoy-client`, `@legion/contracts`, `@legion/pi-shared`, `@legion/test-fixtures`, `@legion/cipher-client`: each linked to `../../packages/<package>` relative to `node_modules/@legion/`, so the source was the assigned head, not the workspace checkout.
- `zod`, `@toon-format`, `entities`: each linked to the same name under `/legion/workspaces/cybermonklabs/legion/infra-8612/packages/envoy-client/node_modules/`.
- `uuid`: linked to `/legion/workspaces/cybermonklabs/legion/infra-8612/packages/contracts/node_modules/uuid`.
- `jose`, `openid-client`: each linked to the same name under `/legion/workspaces/cybermonklabs/legion/infra-8612/packages/cipher-client/node_modules/`.

Run only one named test per Bun invocation. The row tests share a store that `afterEach` closes. The order test requires a fresh `after-restart/` location beside the test file. Each row invocation creates a new `rows-…` directory beside the file. These are adapter probes. They construct the state at the relevant boundary, not a full live Codex session or a real process kill. The original thread is `01a2b5d3-56bd-7681-b489-339810d0ce49`.

## Queue order after restart — `review-order.test.ts`

```sh
TMPDIR="$scratch" BUN_RUNTIME_TRANSPILER_CACHE_PATH=0 bun test review-order.test.ts -t 'earlier unqueued card A after recovery reaches queue before card B'
```

Agent cards have event IDs `A` and `B`, sender `ses_peer`, and no Dispatch attempt. The simulated stop is immediately after `recordHeld` for A commits and before the first `codex queue` invocation. The test backdates that record 60 seconds, leaves the queue empty and writes only the rollout header. It calls `deliver(A)` and `deliver(B)` in that order without awaiting A first. The repository's `codex-queue-standin` answers queue reads; the adapter's queue callback records the event IDs. Expected `['A','B']`; got `['B','A']`.

## Slow second save — `review-row.test.ts`

```sh
TMPDIR="$scratch" BUN_RUNTIME_TRANSPILER_CACHE_PATH=0 bun test review-row.test.ts -t 'second held save delays queue submission past timestamp window'
```

The test records Dispatch message IDs `first` and `second`, both attempt 1, mode `steer`, with no separate event ID. Only `first` is queued. It advances `Date.now()` by 31 seconds at entry to `recordHeld`, after `recordRun` and before starting the queue command. The stand-in exits successfully. The test writes both input rows using a UUIDv7 from the advanced clock and checks `findRow` before any completion record. There is no kill or real 31-second wait. Expected `found`; got `absent`.

## Two posts in one hook — `review-row.test.ts`

```sh
TMPDIR="$scratch" BUN_RUNTIME_TRANSPILER_CACHE_PATH=0 bun test review-row.test.ts -t 'two posts saved in one hook with failed context index'
```

Dispatch message IDs are `first` and `second`, both attempt 1, mode `steer`. A regular file occupies the `contexts` path, so the write of the context index fails with `EEXIST`. The take must fail, with both messages back in `waiting/`. Once the path is free, a second take must give both in order, and after their one hook row both must be found.

Observed: at `dec5ec71` the take gave both messages although the index was not saved (red). At `efafa944` the test passes. The first form of this test expected the take to give both items; it is kept as `review-row.test.ts.v1` and shows `['found','absent']` at `dec5ec71`.

## Malformed older rollout — `review-row.test.ts`

```sh
TMPDIR="$scratch" BUN_RUNTIME_TRANSPILER_CACHE_PATH=0 bun test review-row.test.ts -t 'complete malformed second row of older thread'
```

No message event ID or attempt is written in this probe. The old store names the original thread in `pod-session` and closes. The test appends the complete, newline-terminated text `{broken row}` after the valid header, with no completion reference. It opens `01a2b5eb-c405-7902-98a7-2a8fe916f19d` under the same pod session. `nameThread` returned both IDs. Expected `listLegacyRows()` to return `unavailable`; got `found`. The test ends at the history check before registration, not after a live delivery.

## Additional case retained verbatim — `review-row.test.ts`

```sh
TMPDIR="$scratch" BUN_RUNTIME_TRANSPILER_CACHE_PATH=0 bun test review-row.test.ts -t 'unrelated terminal negation with old marker'
```

This case was in the original file but was not run. No observed result is available. It uses no event ID or attempt. It writes both terminal rows for `Do not deploy yet` eight seconds before the simulated old marker and supplies the marker interval directly to `mayHoldTaken` for `deploy`. The modeled stop is after the marker but before any delivery context row. Expected `false`. The test does not create the old marker file or kill the old hook.
