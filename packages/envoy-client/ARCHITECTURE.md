# Envoy client architecture

`@legion/envoy-client` is the TypeScript layer through which every agent host reaches the Envoy listener and Dispatch.
pi-envoy, pi-legion, pi-shared and claude-envoy (the Claude Code and Codex hosts) build on it, so no host keeps its own envelope parser, delivery protocol or Dispatch client.
`README.md` says how each part behaves; this package has no `AGENTS.md`.

## Parts

- Listener access: the client of the listener's `/v1` contracts, the role reads, and the NATS connection options every session plugin dials with.

- Inbound delivery: the envelope renderer, the session end of the listener's consumer relay ("Session consumers" in `packages/envoy/docs/architecture.md`), the delivery ledger, and the topic policy the hosts share.
  A host keeps only how it shows a card, warns and persists.

- Dispatch access: the HTTP client, the `dispatch` command, and what a host adds to a session's context.

- Credentials: a machine trades the identities it holds through `@legion/cipher-client`'s token exchange; this package does not speak the exchange itself.

- The Envoy tools' descriptions, one wording for every host; the Envoy skill (`skills/envoy/` at the repository root) supplies the working guidance they leave out.

It depends on `@legion/contracts` and `@legion/cipher-client`, and on no host package.

## Invariants

- Every inbound envelope renders through `renderInbound`, which never throws on a frame: a throw would fail every delivery of it.

- A session's frames reach its host in stream order, one at a time, and a frame below one the host placed never reaches it.
  While the host refuses frame N (its `deliver` throws, or it answers `nak` before it placed N), the client gives it no later frame, gives it N again on the listener's retry steps (1, 2, 4, 8, 16 s), and sends no `nak`.
  The hold is in the client because the relay sent the frames behind N before the refusal, and a `nak` would have the server send N again after them, which no agent can detect.
  Each wait is cut to the time left to `RELAY_REFUSAL_BOUND_MS` from N's first refusal, so N's last hand-off is at the bound and a refusal there makes N undeliverable: a host that never takes N stops its stream for the bound at most, and one that takes N at the bound gets it.
  N's key, and the host's answer to N's sender, go into the snapshot the host stores before any answer, so a process that restores it never hands N and asks the answer again; then the relay gets `undeliverable` and `done`, the host gets N+1, and only then, off the queue, the session's notice and the host's answer to the sender run, so neither holds N+1.
  The answer to the sender is owed until the host says it went or was refused for good, since it is the one word a sender gets of a message lost after its `done`.
  The snapshot keeps the latest 1,024 undeliverable keys, the session consumer's limit of unacked frames: a copy comes back only while its `done` has not reached the server.
  An edge listener holds a GitHub event and a gap-marked frame back on purpose, and GitHub keeps no order of its own, so those reach the host whenever they come.

- Each delivery event (a refusal episode's end, a frame made undeliverable, the answer to a late copy of a frame the session took) goes through one function in the client, which writes its log line and sends its reply bodies, so a recorder of delivery stages is added in one place (`ConsumerDeliveryOptions.record`).

- A host answers the relay `done` only once it wrote, skipped or refused a frame, or told someone it failed, and a host that leaves answers `nak` (`close`), so the frame stays on the stream for the session's next process.
  The consumer redelivers what is not acknowledged, so the delivery ledger records what the host wrote and keeps a frame from showing twice; a copy of a written frame is answered `done`, not `undeliverable`, so its sender is never told it was lost.

- A refusal's class (`refused:<class>`) goes at each refusal and before each `nak` it explains, and a refusal episode's summary goes on a frame's reply subject while the relay still awaits that frame: at the frame's placement, at its undeliverable end, or before the first `nak` of the close, since the listener forgets a reply subject once its frame is answered.
  Neither is an answer: the client's answers and their order are the same without them.
  The class goes with each refusal because the client retries a refused frame itself, so the listener sees no `nak` for it, and an episode the client closes with no frame held reaches the listener as no summary.
  The episode ends at the placement rather than at a later `done` because a host that writes a frame long after it placed it was able to take frames all that while.
  The client measures the episode because only it knows why the host refused, and only it sees the refusals it retries.

- `roleHeldBy` and `mayActOnRoleRecord` are the one role rule of every client: a lookup confirms a hold only for this session and for this process, or for a claim that names no process, and a record another process wrote is acted on only while this process holds no role.
  The listener frees on a release only the claims of the process that sent it, so a second client on a live session's id can neither renew nor release the first one's claim.

## Decisions

- The `dispatch` command derives its commands and flags from the Dispatch tool specs in `@legion/contracts`.
  A new field or one-word command is a contracts change, not an edit here; multiword names come from `MULTI_WORD_COMMANDS` in `src/dispatch-command.ts`.

- A client never leaves a topic out of a registration for being outside the stream subjects it was built with; the listener judges each topic against the deployed stream.
  During a roll that stream can capture subjects a newer build added, and a topic left out would drop out of the session's consumer filter.

## Build and deploy

It has no release of its own: the plugins inline it in their bundles (`README.md`).
`scripts/build-dispatch-cli.sh` bundles the `dispatch` command for pi-envoy and Envoy's Dispatch builds; claude-envoy bundles it in its own build.
Run the suite through the package's `test` script, which sets the guard and the row-deadline preload.

## Where to start

- `src/delivery.ts` and `src/consumer-delivery.ts`: how a frame reaches a session.

- `src/transport.ts`: the listener client and the role reads.

- `src/dispatch-command.ts`: how the `dispatch` command is derived.

## Component notes

- `.dispatch/architecture/envoy-client.md` at the repository root: the Envoy client.
