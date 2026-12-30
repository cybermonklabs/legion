# Codex upgrade: two attempts of one message

These are the two scratch tests as run against `dec5ec719e74cee2dbc16d58b82b62f3326f426a` with Bun 1.4.4. They construct the files that would survive a kill. They do not kill a live host, send to Dispatch or start a relay.

## Layout for both cases

Put each `.test.ts` at the root of a private, writable scratch copy, **beside** `packages/` and `node_modules/`, not under `packages/claude-envoy/tests/`. Run from that root. Each test writes a fresh UUID directory below `import.meta.dir`. The prior run used copies of `packages/{claude-envoy,envoy-client,pi-shared,contracts,cipher-client}` from `/legion/scratch/tmp/revD/head/`, not the workspace checkout. No build was needed.

At the scratch root, `node_modules/@legion/<name>` linked to the scratch copy's `packages/<name>` for each of those five names, including `claude-envoy`. The other links in the root `node_modules` pointed to the following installed dependencies in the workspace, with symlinks resolved:

| Link in scratch `node_modules` | Installed target relative to the workspace root |
| --- | --- |
| `uuid` | `packages/contracts/node_modules/uuid` |
| `zod` | `packages/contracts/node_modules/zod` |
| `@toon-format` | `packages/envoy-client/node_modules/@toon-format` |
| `entities` | `packages/envoy-client/node_modules/entities` |
| `jose` | `packages/cipher-client/node_modules/jose` |
| `openid-client` | `packages/cipher-client/node_modules/openid-client` |

Both tests use session and journal `01a2b5d3-56bd-7681-b489-339810d0ce49`, Dispatch message `019c0000-0000-7000-8000-000000000001`, and the words `Please do it.`. The hook row and the message-wide `.taken` marker are 73 hours old. The rollout row ID `msg_a` is not a Dispatch event ID. Both retries use mode `steer`.

## `attempt.test.ts` — the old release recorded attempt 2 but did not show it

Command as run:

```sh
TMPDIR=$PWD BUN_RUNTIME_TRANSPILER_CACHE_PATH=0 BUN_INSTALL_CACHE_DIR=$PWD/.cache bun test attempt.test.ts -t 'attempt two was not shown'
```

Before the simulated kill, the old release had shown attempt 1, saved the hook context labelled `attempt 1`, written the `.taken` marker and recorded both `message#1` and `message#2` in the old turn file's `handled` array. It had not written any hook or conversation line for attempt 2. The old file has empty `commands` and `rows` arrays. The first event has no event ID in this fixture. The returning attempt 2 has event ID `attempt2`.

Expected: after takeover, `decideDelivery()` returns `unseen` for attempt 2 so that it can show. Observed: `handled`, with a `legacy-unknown` completion naming attempt 2 and using the first take's time. The assertion failed (one test in one file).

## `handoff.test.ts` — a confirmed old handoff claims the new Retry

Command as run:

```sh
TMPDIR=$PWD BUN_RUNTIME_TRANSPILER_CACHE_PATH=0 BUN_INSTALL_CACHE_DIR=$PWD/.cache bun test handoff.test.ts -t 'old managed handoff must not take new retry'
```

Before the simulated kill, the old worker had shown attempt 1 (`evt-1`), saved its numbered hook context, written the `.taken` marker, and recorded **only** `message#1` in the old turn file. The SQLite handoff for `evt-1` was confirmed and settled. The test recreates the old schema by dropping `managed_handoff.attempt` and setting `phase_input.host_confirmed=1, settled=1`. There was no attempt 2 on the old release.

After takeover, the test checks that attempt 2 (`evt-2`) is `unseen`, then appends its `acceptance-attempt` record, without writing a second conversation row. This models the point at which the worker has recorded an attempt and must decide whether an existing handoff owns the returning card. It uses the real migrated handoff reader, `acceptedIdentity()` and `isKeptHandoffOf()`; it does not simulate a network answer. The migrated handoff has `attempt=NULL`.

Expected: `isKeptHandoffOf(kept,retry)` is `false`. Observed: `true`. The printed fields were `keptEvent: "evt-1"`, `stage: false`, `confirmed: 1`, `attributedEvent: "evt-2"`, and `retryRow: {kind: "absent"}`.

The command above also matched `packages/claude-envoy/tests/envoy-channel-handoff.test.ts` by basename. That file failed to load `@legion/test-fixtures/fake-clock` in the limited scratch copy, separately from the reproduction's failed assertion. To select just the reproduction, use `./handoff.test.ts` instead of `handoff.test.ts` in the command above. That explicit-path variant was not run.
