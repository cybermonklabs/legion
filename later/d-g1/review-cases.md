# Rows for the review's cases of part D

These rows drive a real packed Codex 0.171.0. They are written for the product at `a4de762f7048e7dbe75f596426b2956a81f5b22b` and the driver at `30cb831d0a8f316223c2942ec2ea4e527e7540fa`. The requirements are `dispatch://INFRA-8612/spec@v50`, and the checks are `dispatch://INFRA-8612/artifact/verification-md@v44`.

No row was run, built or type-checked here. "Red at `a4de762f`" below is a reading of the source.

## Files

Put these files into `scripts/e2e/lib/` of the driver.

| File | What it is |
| --- | --- |
| `host-records-codex-review-cases.ts` | New. The rows. |
| `host-records-codex-schedules.ts` | The copy from `d-moved-mail/`, with one line more for each row. |
| `host-records-codex-scenarios.ts` | The copy from `d-moved-mail/`, with one import and one `case` more for each row. |

The rows also need `host-records-codex-moved-mail.ts` from `d-moved-mail/`, because the two registration files name both sets. No helper file was changed.

## How to run one row

```
bash scripts/e2e/host-records-relay.sh --host codex --case <case> --schedule <name> --evidence-dir <new directory>
```

`HOST_RECORDS_CODEX_LAYOUT_FILE` must be unset. A row that says "needs the base" also takes `--base a42a01bc43a6fd2a63a8c226335e6c8e3605a841`.

A run that does not reach its case ends as a refusal, which says nothing about the product. Each row writes what it saw to a `.jsonl` file before it judges it. It counts the message's own words over all rollouts, so two copies in one line are two.

## 1. `handled/worker-plugin-restart`

A Legion worker's card waits in Codex's own queue while the whole Codex app server is killed. After the resume the relay brings the card again before Codex has run it. The card must show once.

### Why the whole app server, and not the plugin alone

Codex 0.171.0 does not start a dead MCP server again by itself. It replaces a closed MCP client only while it publishes a new MCP runtime (`reusable_client` in `codex-mcp/src/connection_manager.rs`). It publishes one only for a named reason (`core/src/session/mcp.rs`, `mcp_refresh.rs`), and a server's death is not one. One reason is raised at each turn's start, but only with the feature `executor_capability_discovery_v2`, which is off by default (`features/src/lib.rs`). So a plugin killed alone stays dead in a real session, and this sequence is the row. This is a reading of Codex's source; no run confirms it yet.

### Steps

1. The real `legion codex-bridge` starts the packed Codex as an implementer. One turn runs, the plugin registers, and one ordinary card shows once.
2. A turn is held at the model. Two cards come: `ahead`, then `card`. Both stand in Codex's own queue, in that order.
3. Everything of the worker is killed: bridge, app server, plugin and role program.
4. The bridge resumes the thread as launch 2. Codex runs `ahead` by itself, and the model's answer to it is held. The plugin registers, because its session record is written at that first turn.
5. The relay brings `card` again. The listener's own copy is used if the plugin takes one within 45 seconds. Otherwise the row sends the same frame again, at its own place in the stream. The row waits until the plugin has answered `received`, and then until the repeat is queued or settled, or 20 seconds have passed.
6. The held answer is released. The row waits for the card's line and a quiet time of 20 seconds, and counts.

### Sentences, in the order of judgment

| Sentence | Meaning |
| --- | --- |
| `A Legion worker's card that waited in Codex's own queue over a kill was lost: no conversation shows it after the resume` | Lost. |
| `A Legion worker's card that waited in Codex's own queue over a kill showed <n> times after the resume` | **Red at `a4de762f`**, with `<n>` = 2. |
| `The card that Codex ran first after the resume showed <n> times` | The other card repeated. |
| `The resumed worker showed the card and settled no copy of it` | The relay would bring it again for ever. |

### Why it is red at `a4de762f`

A worker's card carries a delivery key (`codex-server.ts`, `codexCardNotifier`). With a delivery key, `codex-delivery.ts` never asks `isWithCodex`, and hands the card to Codex at once, also during a turn. `codex-takes.ts` records what it gives to Codex only without a relay binding: `const shown = relay === undefined ? named : undefined`. So nothing says that Codex already has the card. The repeat is submitted under a new random client id, Codex does not compare the two, and both queue items run.

### It refuses when

- `HOST_RECORDS_CODEX_LAYOUT_FILE` is set, or the stack built no `legion`.
- The bridge does not start, refuses a prompt or resumes another thread, or the plugin does not register.
- The worker does not show an ordinary card once from Codex's own queue.
- Codex's queue does not hold exactly `ahead`, `card` before and after the kill, or one of them already stands in a conversation.
- The plugin has answered `done` for a waiting card.
- Codex does not run `ahead` by itself after the resume, or `card` no longer waits when the plugin has registered.
- The plugin does not take the repeat, or the card's line stands before it did.

### The control

The repair does not exist yet. The rule that a control must break: a worker's card leaves a durable trace before Codex gets it, and a repeat looks at that trace. Two one-line controls follow from it. Either one must turn the repaired product red with the second sentence:

- In `codex-takes.ts`, bring back `const shown = relay === undefined ? named : undefined`.
- In `codex-delivery.ts`, bring back `deliveryKey === undefined &&` before the call of `isWithCodex`.

### What is not real

- **The daemon.** A small HTTP server in the row answers the claim routes. The real daemon needs an issue store and a workflow. It gives the role program a live claim that owes work, and says nothing about cards.
- **What the launch script makes.** The row writes the Codex home, `config.toml`, the marketplace directory, the receipt directory, the role's key and the boot token. In a pod a shell script (`codexStartup` in `packages/daemon/internal/runtime/codex.go`) and the launcher make them, and no `legion` command does that alone.
- **The worker's shell guard and its `legion` tool server.** Both are left out. The proof's model calls neither.
- **The role program** runs from the source tree of the product, not from a bundle. A run for Codex builds only the Codex plugin, and the bundled role program is part of the Claude plugin.

The bridge, Codex, its queue, the installed plugin and its hooks, the listener, NATS and Dispatch are the real ones. The bridge writes the thread marker, and the role program writes the claim and the role receipt.
