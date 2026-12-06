---
title: Oh My Pi Envoy plugin
parent: legion
depends_on: [envoy-client, contracts, pi-shared]
paths: [packages/pi-envoy]
---
The Oh My Pi plugin every session loads (`@sjawhar/pi-envoy`): Envoy subscriptions and delivery, the `dispatch` command on every shell's `PATH`, the per-request context (the `dispatch-first` skill at the head of every model request, and at the tail of each main-loop request, never of a side turn, the handoff prompt or a remote compaction's request, what people wrote to the session in the last 72 hours, read from Dispatch's `GET /api/v1/agents/{session_id}/answers` through `@legion/envoy-client/session-answers`, a subagent reading its parent's), and the eight skills every session with Dispatch reads (the Dispatch and Envoy skills, `asd-ste100`, `outside-message`, `plain-words`, and `agent-secrets`, the secrets broker's client).
A role that the daemon launched under `rebuilt` gets no injected `dispatch-first` text.
`withholdsDispatchFirst` in `packages/pi-shared/src/daemon-launched.ts` makes that decision for `extensions/envoy.ts`.
An operator-started controller keeps the injected text because it has no daemon boot token.
The plugin publishes the in-process interface in `pi-shared` that the Legion plugin claims its roles through.
It takes the session's messages from the listener's relay of the session's own durable consumer, asked for at every registration and acknowledged once the session wrote the message (`packages/envoy/docs/architecture.md`, "Session consumers"); that relay subject is the one subject it receives on, and a registration the listener can give no consumer is refused by name, which leaves the session with Envoy inbound unavailable until a later heartbeat gets one.
It dials NATS with the client's shared connection options (a ping every 10 s, so a frozen path is left within 30 s) and registers as `plugin` `@sjawhar/pi-envoy` with its package version as `plugin_version`.

The plugin's two serial task queues, each task's deadline and fence, and the registration and role state those tasks write live in one module, `packages/pi-envoy/src/registration-state.ts`. The extension entry declares none of it. A queued task acts through a handle that refuses every step — a state write, a listener request, a NATS subscribe or the acquisition of the NATS connection — past that task's deadline, or once its session is no longer the open session, and the first refusal latches. The module also mints this extension instance's client instance id and sends it on every registration, on every claim and release, and on the shutdown deregistration. That id is what lets the listener tell this instance's own predecessor from another process's live session: a soft claim naming a predecessor takes the role only when that predecessor has no live registry entry, when its live entry carries this instance's id, or when either side carries no instance id. A claim of a role already held under this session's own id is decided on the standing claim instead: the listener grants it to the process that claim names, grants it once nobody renewed that claim inside its live window, and otherwise refuses it 409 naming this very session. A refused session keeps running and stays registered, without the role; a refusal naming another live session stays latched until a session event lands on the session, while one naming this very session's id is never latched and nothing is written about it — it is another process's standing claim, which the listener grants the moment that process stops renewing it, so the next pass claims again. The heartbeat's re-assertion of a role this process already holds confirms it only when the lookup names this session and this process and the claim carries no hand-back mark, a holder naming no process being read as this one's, and the refusal it may get is weighed the same way: one naming this very session's id is another process's standing claim, so the role stays held here with nothing latched and the next heartbeat asks again, while one naming a different session ends the role here as any refusal does. A lookup that answers `handed_back` is read as a role this process does not hold, however exactly it names this session and this process, so a hold an older client's hand-back marked is claimed again on that same pass and the grant, which writes a fresh record, clears the mark. Both readings are the client contract's own rather than this plugin's: `roleHeldBy` and `mayActOnRoleRecord` in `@legion/envoy-client/transport`, which `packages/claude-envoy` calls too and which read an empty instance id as none. The `envoy-role-claim` transcript entry records the session claimed for and this process, so a release another process wrote on the same transcript ends no role here, and a claim another process wrote is pressed only while this process holds none. A hand-back the listener could not make — the release route fails rather than reporting a release its own holder's renewal beat under each of its conditional deletes — leaves the hold abandoned rather than forgotten: this process's next registration of that session takes it back and the pass behind it sends the release again, so a role given up here is not left standing while those registrations renew its claim.

`src/dispatch-session.ts` and the extension's listener client present the `credential` that `ActiveDispatchConfig` and `EnabledEnvoySettings` carry (`.dispatch/architecture/envoy-client.md`), traded under the session this process is acting as at that moment, so a pod with no Dispatch bearer gets its token from the secrets broker with nothing else of the session changed.

In a controller under `rebuilt` (the interface's `controllerProcess`), the relay shows daemon wakes, escalations and a person's input (`src/controller-inbound.ts`).
It drops the messages of other agents and of other controllers, and GitHub events, before any card, turn or inbox record.
A run of a watched workflow that the controller's registration names still passes (`watchedRun`).
A daemon notice reaches the controller as a hint that names an outbox key.
The relay shows only the notice that the daemon answers for that key (`readControllerNotice`), and never the hint.
A read that fails naks the delivery, so the listener sends it again.
While the daemon serves no read-back, an unmarked notice is shown as it came.
The relay checks a person's targeted Dispatch message or comment against the copy that Dispatch stored before it hands it on (`checkControllerRequest`).
On a resume, the controller session also removes every stored GitHub interest before it restores the rest.

The relay validates each frame and checks for repeats in receive order.
For an eligible direct Send or Aside, `acceptUserTurn` records the attempt in the addressed session's transcript before it asks Dispatch to accept it.
Once Dispatch answers, or if the frame needed no accept, the relay adds it to that relay's ordered host handoff and releases the consumer pump.
Earlier Open Asks, full-card-body and picture reads do not delay the next accept.
An accepted turn uses Dispatch's stored body; a human card still waits for its own Open Asks read before it can wake the host.
Releasing the pump is not settlement: each frame occupies a slot in the consumer's window until its own `done` or `nak`.
The relay checks that it still owns the frame and that the host still has the recipient open before the first accept POST.
Closing a relay releases claims for queued handoffs before the new relay can receive their copies.
An untargeted card already in preparation can still follow a host move.
If the relay closes or the host leaves before handoff, the relay returns an accepted Send or Aside to the listener.
Pi posts one first reply as the original session for an accepted plain Send or Aside.
Pi does not wait for handoff or redelivery to post it. At shutdown, this work shares the existing shutdown deadline.
If the session resumes, the message returns as a card without another accept.
If the relay closes before a live BTW starts its side turn, Pi records the event in the original session's private state and posts the moved refusal as that session, without waiting for an earlier card or a full-body read.
Closing the consumer returns unfinished frames. A returned copy waits for that refusal or retries a failed post, and Pi acknowledges it only after Dispatch confirms the refusal.
The same event never starts a side turn or becomes a card, even after a resume. A person's Retry has a new event ID. A BTW that first arrives late still shows the inert notice.
For a supported `!` or `/` command, the relay records a private receipt before it releases the accept queue.
The pending receipt names the session, message and attempt. It stores Dispatch's confirmed body and mode, and the host time when Dispatch answered.
Only the addressed session restores the receipt, even if a fork copied its history.
If the recipient check stops the first accept POST, Pi records only a refusal for a command candidate and replies on redelivery.
Closing the relay for a pending `!` starts a timer for the remainder of the 60 seconds after Dispatch confirmed it.
If the command has not returned at the deadline and Pi is still running, Pi replies as the original session that it did not run. The timer holds that session's credential until the reply starts or the command returns.
A frame that returns before the deadline cancels the timer and waits for any earlier shell without blocking handoff or aging out.
If that relay also closes before launch, Pi uses the original confirmation time again. Shutdown cancels the timers.
Before launch, Pi checks that the relay still belongs to the open recipient and that its shell slot is free.
Pi reads the working directory only after the relay check.
Closing the relay for a pending `/` posts one moved refusal as the original session, without waiting for the receipt flush, earlier host work, or redelivery.
If Dispatch confirms the `/` after the relay closes, Pi posts the same refusal as soon as the accept succeeds.
At shutdown, Pi waits for this reply within the existing deadline for in-flight accepts.
Pi writes a receipt before launching the shell so that a stop at launch cannot cause a repeat.
A second receipt records when the shell process starts.
On redelivery, Pi waits for any live reply for that attempt without blocking later handoffs.
If the result is unknown, Pi tells the person what the receipt proves and that it did not run the command again.
Dispatch returns the first stored reply rather than adding another.
Pi settles the shell frame or returned slash refusal only after Dispatch confirms its reply.
If a reply fails, Pi returns the frame to the listener so it can try again.
A shell accept that answers after the host leaves gets a “not run” reply.
Confirmed commands and commands refused by the recipient check do not return as raw lines. A host without typed input treats `!` as ordinary text.
Pi records a moved slash refusal or shell expiration in the recipient's private state before posting the reply. A failed post leaves the refusal available for retry, never for execution.
Once Dispatch confirms, the answered marker there lets a later return settle without posting again. Neither marker contains command text or requires the recipient's transcript to be open.
Pi also records spent and answered markers there if the recipient's transcript is closed.

AskGate's rules check (`extensions/askgate/rules-check.ts`) reads the new asks out of a gated write's own arguments and judges each opener against its two rules. For an upload it leaves out the openers the current version of that document already holds: one naming a block id that version holds, and one naming no id whose question is word for word a question that version holds, because the server gives such a block the live block's id (`pmdoc`'s `carryBlockIDs`) and the upload opens no ask for it, so judging it would refuse a re-upload of an unchanged document for its own ask block. Both sides are read with one scan (`askBlocks`) over the markdown the check already fetched, so it makes no second read and a match means the same text, trimmed, on each side. An opener whose question matches none of them is judged as before.

The ask gate's rules (`extensions/askgate/rules.md`) name the citations an ask may rest on, and one of them is a decision Dispatch already holds. That sentence is written as "a decision already recorded" rather than in the words Dispatch's related-item check once printed over an earlier answered ask: the check makes no such claim since dispatch://INFRA-2337, whose own check `k-claim-gone` greps the tree for those words at review time. No check of CI greps for them.

The Dispatch requests the plugin makes name it in their `User-Agent` as `pi-envoy/<version>`, from its own `package.json` (`PI_ENVOY_USER_AGENT`, `extensions/envoy.ts`), and the `dispatch` command it puts on `PATH` names itself `dispatch/<version> (@sjawhar/pi-envoy)`. They still call `/api/v1`, which Dispatch deprecates from the first `legion-envoy` release that carries pull request #4274, the release that first serves `/api/v2`.

The live stream in `extensions/envoy.ts` gives each running main-session turn its own id. It
keeps the id through retries and scheduled continuations. It clears the id when the turn ends
or the host becomes idle to wait for background work. The NATS control subscription accepts
an interrupt only for its own session and current turn. It calls the host's `abort()` once for
that turn and holds up to 16 replies for up to five seconds each. The plugin answers `stopped`
when the turn settles, with no withdrawn messages, because Oh My Pi still owns its queue.
A relay socket carries neither the control subscription nor live turn frames.
