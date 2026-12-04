---
title: Oh My Pi Envoy plugin
parent: legion
depends_on: [envoy-client, contracts, pi-shared]
paths: [packages/pi-envoy]
---
The Oh My Pi plugin every session loads (`@sjawhar/pi-envoy`): Envoy subscriptions and delivery, the `dispatch` command on every shell's `PATH`, the per-request context (the `dispatch-first` skill at the head of every model request, and at the tail of each main-loop request, never of a side turn, the handoff prompt or a remote compaction's request, what people wrote to the session in the last 72 hours, read from Dispatch's `GET /api/v1/agents/{session_id}/answers` through `@legion/envoy-client/session-answers`, a subagent reading its parent's), and the eight skills every session with Dispatch reads (the Dispatch and Envoy skills, `asd-ste100`, `outside-message`, `plain-words`, and `agent-secrets`, the secrets broker's client). It publishes the in-process interface in `pi-shared` that the Legion plugin claims its roles through. It takes the session's messages from the listener's relay of the session's own durable consumer, asked for at every registration and acknowledged once the session wrote the message (`packages/envoy/docs/architecture.md`, "Session consumers"); that relay subject is the one subject it receives on, and a registration the listener can give no consumer is refused by name, which leaves the session with Envoy inbound unavailable until a later heartbeat gets one. It dials NATS with the client's shared connection options (a ping every 10 s, so a frozen path is left within 30 s) and registers as `plugin` `@sjawhar/pi-envoy` with its package version as `plugin_version`.

For the agent live view, the plugin reads ordinary message notifications and the active branch's committed records.
Committed rows follow journal order even when wrapper and message timestamps disagree.
The view keeps the original display timestamp and the same message ID when a draft settles.
On restart or a branch move, it reads the context retained after the latest compaction or clear.
When the selected history changes under the same session ID, the plugin clears the old history and announces the bounded replacement.
A linear compaction adds the summary without repeating turns the viewer already saw.
Native event rows show the recorded conversation text and its source even when Oh My Pi hides the message in its terminal.
IRC rows name the sending agent and show its original words rather than the model's envelope.
For a Legion-managed RPC session, the view shows committed user turns as **Legion daemon** events.
The pi-legion controller start appears as a **Legion controller** event, whether sent to an idle terminal or queued behind a person's turn.
Terminal input stays a person’s turn.
A verified Dispatch Send keeps its Dispatch message ID, even when its text matches a daemon prompt.
A typed skill invocation shows the command that Oh My Pi recorded, not the expanded skill.

The plugin classifies actual message notifications using Oh My Pi’s `ctx.mode` and the verified Dispatch tag.
The host’s `input` hook runs before admission and has no message identity (`rpc-mode.ts`, `dispatchOrderedUserInput`).
A local command or cancelled input cannot leave an origin for the next turn.
The plugin joins a notification to the journal by message kind, timestamp and tag, then writes an `envoy-user-turn-origin` entry keyed by the journal entry ID.
That entry holds only the ID and origin. It adds no model message.
The controller start records its own tag on the admitted user message, so live projection and replay need neither a startup mark nor the current host mode to recognize it.
The tag is not a Dispatch message ID and stays out of the wire frame.
Replay reads origin entries from every branch and defaults an older unmarked managed turn to the daemon unless it matches a Dispatch Send.

When a managed session opens in a terminal, the plugin notes existing user entry IDs.
This keeps a new terminal turn ordinary even if its journal commit reaches a viewer before its notification.

The pinned host does not persist the `input` source or text before command and template expansion (`agent-session.ts`, `#dispatchPrompt`).
An untagged extension call that creates a user message in managed RPC mode has no distinct origin at that boundary.
The view shows the committed message text and does not attempt to recover words that the host replaced.

Shell and Python runs appear only when they enter model context, and the stream carries their command and output without tool metadata.
File mentions show the text sent to the model, with placeholders for pictures.
The first time the context hook inserts Dispatch-first instructions in the active conversation, it records those words on the branch.
The live view and replay show the instructions once, at the record's timestamp.
Compaction keeps this row, and a reset cuts it off.
The plugin never infers a past insertion from settings.
The view shows the recorded blocks of Dispatch answers.
It does not reconstruct transient answers used only during compaction or context notes before the retained cut.
It never publishes the system prompt, image bytes, or provider-specific compaction data.
This excludes Oh My Pi's `instruction-section-notice` messages, which copy changed sections of the base system prompt into the conversation.

The plugin's two serial task queues, each task's deadline and fence, and the registration and role state those tasks write live in one module, `packages/pi-envoy/src/registration-state.ts`. The extension entry declares none of it. A queued task acts through a handle that refuses every step — a state write, a listener request, a NATS subscribe or the acquisition of the NATS connection — past that task's deadline, or once its session is no longer the open session, and the first refusal latches. The module also mints this extension instance's client instance id and sends it on every registration, on every claim and release, and on the shutdown deregistration. That id is what lets the listener tell this instance's own predecessor from another process's live session: a soft claim naming a predecessor takes the role only when that predecessor has no live registry entry, when its live entry carries this instance's id, or when either side carries no instance id. A claim of a role already held under this session's own id is decided on the standing claim instead: the listener grants it to the process that claim names, grants it once nobody renewed that claim inside its live window, and otherwise refuses it 409 naming this very session. A refused session keeps running and stays registered, without the role; a refusal naming another live session stays latched until a session event lands on the session, while one naming this very session's id is never latched and nothing is written about it — it is another process's standing claim, which the listener grants the moment that process stops renewing it, so the next pass claims again. The heartbeat's re-assertion of a role this process already holds confirms it only when the lookup names this session and this process and the claim carries no hand-back mark, a holder naming no process being read as this one's, and the refusal it may get is weighed the same way: one naming this very session's id is another process's standing claim, so the role stays held here with nothing latched and the next heartbeat asks again, while one naming a different session ends the role here as any refusal does. A lookup that answers `handed_back` is read as a role this process does not hold, however exactly it names this session and this process, so a hold an older client's hand-back marked is claimed again on that same pass and the grant, which writes a fresh record, clears the mark. Both readings are the client contract's own rather than this plugin's: `roleHeldBy` and `mayActOnRoleRecord` in `@legion/envoy-client/transport`, which `packages/claude-envoy` calls too and which read an empty instance id as none. The `envoy-role-claim` transcript entry records the session claimed for and this process, so a release another process wrote on the same transcript ends no role here, and a claim another process wrote is pressed only while this process holds none. A hand-back the listener could not make — the release route fails rather than reporting a release its own holder's renewal beat under each of its conditional deletes — leaves the hold abandoned rather than forgotten: this process's next registration of that session takes it back and the pass behind it sends the release again, so a role given up here is not left standing while those registrations renew its claim.

`src/dispatch-session.ts` and the extension's listener client present the `credential` that `ActiveDispatchConfig` and `EnabledEnvoySettings` carry (`.dispatch/architecture/envoy-client.md`), traded under the session this process is acting as at that moment, so a pod with no Dispatch bearer gets its token from the secrets broker with nothing else of the session changed.

AskGate's rules check (`extensions/askgate/rules-check.ts`) reads the new asks out of a gated write's own arguments and judges each opener against its two rules. For an upload it leaves out the openers the current version of that document already holds: one naming a block id that version holds, and one naming no id whose question is word for word a question that version holds, because the server gives such a block the live block's id (`pmdoc`'s `carryBlockIDs`) and the upload opens no ask for it, so judging it would refuse a re-upload of an unchanged document for its own ask block. Both sides are read with one scan (`askBlocks`) over the markdown the check already fetched, so it makes no second read and a match means the same text, trimmed, on each side. An opener whose question matches none of them is judged as before.

The ask gate's rules (`extensions/askgate/rules.md`) name the citations an ask may rest on, and one of them is a decision Dispatch already holds. That sentence is written as "a decision already recorded" rather than in the words Dispatch's related-item check once printed over an earlier answered ask: the check makes no such claim since dispatch://INFRA-2337, whose own check `k-claim-gone` greps the tree for those words at review time. No check of CI greps for them.

The Dispatch requests the plugin makes name it in their `User-Agent` as `pi-envoy/<version>`, from its own `package.json` (`PI_ENVOY_USER_AGENT`, `extensions/envoy.ts`), and the `dispatch` command it puts on `PATH` names itself `dispatch/<version> (@sjawhar/pi-envoy)`. They still call `/api/v1`, which Dispatch deprecates from the first `legion-envoy` release that carries pull request #4274, the release that first serves `/api/v2`.
