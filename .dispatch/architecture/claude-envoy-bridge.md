---
title: Claude Code plugin
parent: legion
depends_on: [envoy-client, contracts]
paths: [packages/claude-envoy]
---
The Claude Code plugin that delivers Envoy and Dispatch traffic into Claude Code sessions and carries the session's own conversation to Dispatch's live view. Its `dist/` bundles the envoy-client `dispatch` command, so a change there, such as `dispatch search` printing each ask hit's answer state, reaches Claude Code only with `dist/` rebuilt. It takes the session's messages from the listener's relay of the session's own durable consumer, asked for at every registration and acknowledged once the plugin has put the message into the session's conversation: the row the plugin's mod added in a terminal session, or the user message Claude Code re-emitted in a Legion pane (`packages/envoy/docs/architecture.md`, "Session consumers"); every Envoy message reaches it on that relay subject, and the one other subscription it holds, the live view's control subject (`agentstream.<session_id>.control`), carries a viewer's replay request and watch pings rather than Envoy traffic; a registration the listener can give no consumer is refused by name, which leaves the session with Envoy inbound unavailable until a later heartbeat gets one. It reaches the session through a Claude Code mod of its own (`hooks/mod.ts`) over a Unix socket, which is also where the live view's frames and a person's model and thinking picks go, and it advertises the delivery modes that link can carry. It dials NATS with the client's shared connection options (a ping every 10 s, so a frozen path is left within 30 s), and registers as `plugin` `@sjawhar/claude-envoy` with the install's commit (the version directory Claude Code's plugin cache holds it under) as `plugin_version`, or `source` outside the plugin cache. Its session hooks add context at every session start, resume, compaction and subagent start: the session's open asks, the `dispatch-first` skill, and what people wrote to the session in the last 72 hours, read from Dispatch's `GET /api/v1/agents/{session_id}/answers` through `@legion/envoy-client/session-answers` within 800 ms of the hook's start, a subagent reading its parent's. A test runs the Claude Code release `.claude-code-pin` pins against a stand-in model and Dispatch.

The channel-server process mints one client instance id when it starts and sends it on every registration, on every claim and release, and on each deregistration, so a `/clear` handoff removes the old session's registry entry only while that entry is still this process's. Its role claims are soft and name the session they continue, and the listener grants one only when that predecessor has no live entry, when its live entry carries this process's instance id, or when either side carries no instance id. A claim of a role already held under this session's own id is decided on the standing claim: granted to the process that claim names, granted once nobody renewed it inside the live window, and otherwise refused. The role record on disk names the process that wrote it, so a record another process wrote is pressed only while this process holds no role, and the heartbeat's re-assertion confirms the role only when the lookup names this session and this process and the claim carries no hand-back mark. Those two readings are the client contract's own rather than this bridge's: `mayActOnRoleRecord` and `roleHeldBy` in `@legion/envoy-client/transport`, which `packages/pi-envoy` calls too and which read an empty instance id as none, since the lookup leaves `client_instance_id` out where the claim names no process. A lookup that answers `handed_back` is a role this process does not hold, so a hold an older client's hand-back marked is claimed again on the next heartbeat and the grant, a fresh record, clears the mark. A refusal that names the predecessor itself keeps that session's role record, because the record belongs to the live holder, and a refusal naming this session under another process keeps the role, refreshes the record and asks again on the next heartbeat. A refusal naming any other session ends the role and removes the record. This process hands no role lane back — it releases a role only by deregistering the whole session — so the release the listener may have to fail against its own holder's renewal is not a path it takes, and the hand-back mark an older client's release leaves is not one it writes either; the registration that renews its claims is what keeps them, whatever topics that registration carries, and only a claim the listener has marked handed back goes unrenewed.

The live view keeps the mod's prompts, response snapshots, and tool results.
The mod stamps each append before queueing it and keeps the first snapshot's time for each step.
Older mods use the receiver's clock.
Step identity is separate from the timestamp, so two steps can share a time without overwriting each other.

The view also reads task notifications and guarded context from the main Claude transcript.
The file reader keeps only a bounded tail of projected events during its initial scan.
The reader also keeps recent UUIDs and positions, without retaining the contents of ordinary transcript rows.
The view uses a mod row's UUID or a step's first matching response UUID to place it in the transcript.
Matching rows follow file order even when timestamps repeat or go backwards.
A position learned later updates the same row in live view and replay, without changing its displayed timestamp.
Rows without a match use the mod's timestamp or the old mod's receiver time.
The mod observer continues to route input during discovery and journal reads.
Task notifications show only the source and summary from the persisted conversation row.
The view reads attachment words from `rendered[].content`, including context with `renderedRole: "system"`.
Older model and token records can supply their words in `attachment.text`.
An attachment without words, such as an empty session context, shows only its source.
One compaction event uses the boundary's position and the words of its linked `isCompactSummary` user row.
The view excludes system prompt snapshots, image bytes, tool bookkeeping, hook commands and stdio, and sidechain rows.

Mod notes, notices, deliveries, and plugin prompts show their sender and their typed words as events.
Plain Envoy cards show the sender's words and notes, without the native prompt wrapper or the suggested reply tool call.
A person's input, including plugin input marked `asUser`, remains an ordinary user message.
A claimed append with a matching Dispatch message keeps its Dispatch ID so the view shows it once.
In a Legion pane, an unclassified ordinary prompt with one text block appears under `Legion`.
A matching Dispatch ID or Envoy card claim takes precedence.
The event uses the native row UUID and the exact prompt text. Browser replay reads that event
from the running publisher's history.
A direct inbox prompt with a picture keeps its separate text and `[image]` parts.

In a Legion pane, Envoy cards and Envoy's own notices use the same inbox path.
The plugin splits the text at a newline into two text blocks. The bridge still acknowledges the same text.
Outside a pane, Envoy notices still go through the mod. Ordinary input and phase-hook notices keep their original blocks.
The plugin matches the two blocks against a bounded set of pending card digests.
The match works before or after the bridge acknowledges the row.
The native row ID and position are the same in live view and replay.
The view labels Envoy's own notices `Envoy message` and keeps their text.
A refusal or a session change clears the corresponding expectations.

Daemon tasks, the phase reminder sent through the inbox, and the recreated-workspace notice have the same one-block SDK shape.
In `packages/claude-envoy/src/legion-phase-hook.ts`, `sendReminder` and `sendRecreatedNotice` both send through `writeToSession`.
The view cannot distinguish the daemon from the phase hook without an explicit origin from the bridge.

The Send router can assign a person's Dispatch ID to a Legion prompt that reaches it before the pending Send and matches its words.
This match comes from `packages/claude-envoy/src/user-turn-router.ts` (`createUserTurnRouter`, `observe`).
A saved UUID match survives a restart, even if it is wrong.
Without a match, the native journal cannot distinguish a one-block Dispatch Send from these Legion prompts after a restart.
The plugin does not restore ordinary prompt history from the journal after a restart.

On `/clear`, the view stops the old transcript reader and starts a reader for the new session.
If Envoy keeps a fixed ID, the publisher also clears the browser conversation on the same subject.

Its bundles inline `@legion/cipher-client` with the rest of the workspace, so the bundled `dispatch` command, `envoy-send` and the channel server all take a Dispatch or listener credential from the secrets broker when no bearer is configured; `scripts/build-inputs.txt` lists that package, since a change there changes this build.

Its Dispatch requests name it in their `User-Agent`. They still call `/api/v1`, which Dispatch deprecates from the first `legion-envoy` release that carries pull request #4274, the release that first serves `/api/v2`.
