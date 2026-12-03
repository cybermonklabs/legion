---
title: Claude Code plugin
parent: legion
depends_on: [envoy-client, contracts]
paths: [packages/claude-envoy]
---
The Claude Code plugin that delivers Envoy and Dispatch traffic into Claude Code sessions and carries the session's own conversation to Dispatch's live view. Its `dist/` bundles the envoy-client `dispatch` command, so a change there, such as `dispatch search` printing each ask hit's answer state, reaches Claude Code only with `dist/` rebuilt. It takes the session's messages from the listener's relay of the session's own durable consumer, asked for at every registration and acknowledged once the plugin has put the message into the session's conversation: the row the plugin's mod added in a terminal session, or the user message Claude Code re-emitted in a Legion pane (`packages/envoy/docs/architecture.md`, "Session consumers"); every Envoy message reaches it on that relay subject, and the one other subscription it holds, the live view's control subject (`agentstream.<session_id>.control`), carries a viewer's replay request and watch pings rather than Envoy traffic; a registration the listener can give no consumer is refused by name, which leaves the session with Envoy inbound unavailable until a later heartbeat gets one. It reaches the session through a Claude Code mod of its own (`hooks/mod.ts`) over a Unix socket, which is also where the live view's frames and a person's model and thinking picks go, and it advertises the delivery modes that link can carry. It dials NATS with the client's shared connection options (a ping every 10 s, so a frozen path is left within 30 s), and registers as `plugin` `@sjawhar/claude-envoy` with the install's commit (the version directory Claude Code's plugin cache holds it under) as `plugin_version`, or `source` outside the plugin cache. Its session hooks add context at every session start, resume, compaction and subagent start: the session's open asks, the `dispatch-first` skill, and what people wrote to the session in the last 72 hours, read from Dispatch's `GET /api/v1/agents/{session_id}/answers` through `@legion/envoy-client/session-answers` within 800 ms of the hook's start, a subagent reading its parent's. A test runs the Claude Code release `.claude-code-pin` pins against a stand-in model and Dispatch.

The channel-server process mints one client instance id when it starts and sends it on every registration, on every claim and release, and on each deregistration, so a `/clear` handoff removes the old session's registry entry only while that entry is still this process's. Its role claims are soft and name the session they continue, and the listener grants one only when that predecessor has no live entry, when its live entry carries this process's instance id, or when either side carries no instance id. A claim of a role already held under this session's own id is decided on the standing claim: granted to the process that claim names, granted once nobody renewed it inside the live window, and otherwise refused. The role record on disk names the process that wrote it, so a record another process wrote is pressed only while this process holds no role, and the heartbeat's re-assertion confirms the role only when the lookup names this session and this process and the claim carries no hand-back mark. Those two readings are the client contract's own rather than this bridge's: `mayActOnRoleRecord` and `roleHeldBy` in `@legion/envoy-client/transport`, which `packages/pi-envoy` calls too and which read an empty instance id as none, since the lookup leaves `client_instance_id` out where the claim names no process. A lookup that answers `handed_back` is a role this process does not hold, so a hold an older client's hand-back marked is claimed again on the next heartbeat and the grant, a fresh record, clears the mark. A refusal that names the predecessor itself keeps that session's role record, because the record belongs to the live holder, and a refusal naming this session under another process keeps the role, refreshes the record and asks again on the next heartbeat. A refusal naming any other session ends the role and removes the record. This process hands no role lane back — it releases a role only by deregistering the whole session — so the release the listener may have to fail against its own holder's renewal is not a path it takes, and the hand-back mark an older client's release leaves is not one it writes either; the registration that renews its claims is what keeps them, whatever topics that registration carries, and only a claim the listener has marked handed back goes unrenewed.

Its bundles inline `@legion/cipher-client` with the rest of the workspace, so the bundled `dispatch` command, `envoy-send` and the channel server all take a Dispatch or listener credential from the secrets broker when no bearer is configured; `scripts/build-inputs.txt` lists that package, since a change there changes this build.

Its Dispatch requests name it in their `User-Agent`. They still call `/api/v1`, which Dispatch deprecates from the first `legion-envoy` release that carries pull request #4274, the release that first serves `/api/v2`.

## Stop in an interactive tmux pane

The Legion bridge takes precedence, even when its process has `TMUX` set.
Outside the bridge, the channel server reads the mod's interactive flag and main-loop turn ID, including on reconnect.
It checks the tmux server PID and the pane's initial PID against its own ancestry, and verifies the pane mode and foreground before sending one bounded Esc.
The direct Claude Code launch reports `claude`; a bunx launch reports `bunx`, the leader of the process group the native Claude process shares.
The channel server checks the group rather than requiring the foreground command name to equal Claude's executable name.
The pane and turn checks are separate: tmux has no turn-aware key API, so physical terminal input can start a different turn in the gap between the mod's final check and the key.
On Claude Code 2.1.310, one Esc aborted an AskUserQuestion turn and stopped a foreground Bash tool, but did not abort a permission prompt or a turn in Vim insert mode.
An early Esc aborted the mod's submitted prompt with an empty composer in the measured run.
The channel server uses the matching `turn.complete`, not tmux's exit code, to settle Stop and reports a stop that did not take within three seconds.

The existing channel queue reserves room before asking Dispatch to accept a person's message.
Together with unread rows the mod already owns, including across a channel server restart, it allows at most 100 distinct Dispatch messages that Stop can withdraw.
A model request releases the slot for a row it reads; a refusal or confirmed withdrawal also releases it.
When the target turn ends aborted, the mod leaves the unread person rows out of its pointer prompt and appends one withdrawal note during `turn.complete`.
A natural end or an unsuccessful stop does not withdraw those rows.
New Dispatch messages wait until the note append has finished.

On Claude Code 2.1.310, a turn already queued by a person at the physical terminal could start before the completion hook's append and send its first request without the note.
Neither delaying `turn.start` nor delaying `turn.step` prevented that.
Appending before Esc did not solve it: when the old turn ended naturally, the next request could carry a premature withdrawal note before a correction could be appended.
The ordering guarantee applies to the next Send from Dispatch, not to physical terminal input already queued by Claude Code.

After Esc, Claude Code 2.1.310 refuses mod prompts and commands with its stopped-session reason until it receives composer input.
Only that exact refusal on a person's Dispatch Send can trigger guarded Enter in an idle mod and verified pane.
For a prompt, the mod saves the draft and cursor, fills a unique marker, and rewrites only its exact composer submission to the Dispatch body.
The marker is not a conversation row; the channel acknowledges the Send only after the exact Claude row is attributed to the Dispatch message.
This preserves literal file references, leading `!` and `#`, and multiline text without invoking composer expansion.
Slash messages stay on the command route: after the exact stopped refusal the mod fills the command itself and returns the composer command hook's output.
The mod restores the saved draft and cursor without overwriting a changed composer.
An agent card never uses the keyboard: a stopped refusal of its pointer prompt leaves the card unread until the person's next request in tmux.
Behind the Legion bridge, an agent's message can start the next turn.
