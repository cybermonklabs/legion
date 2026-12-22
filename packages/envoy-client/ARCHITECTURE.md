# Envoy client architecture

`@legion/envoy-client` is the TypeScript layer through which every agent host reaches the Envoy listener and Dispatch.
pi-envoy, pi-legion, pi-shared and claude-envoy (the Claude Code and Codex hosts) build on it, so no host keeps its own envelope parser, delivery protocol or Dispatch client.
`README.md` says how each part behaves; this package has no `AGENTS.md`.

## Parts

- Listener access: the client of the listener's `/v1` contracts, the role reads, and the NATS connection options every session plugin dials with.

<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092
- `src/delivery.ts`: `renderInbound`, the shared renderer of an inbound Envoy envelope, with named steps for the envelope read, Dispatch frame, event card, card record and bounded encoding.
||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
- `src/delivery.ts`: `renderInbound`, the one renderer of an inbound Envoy envelope.
=======
- Inbound delivery: the envelope renderer, the session end of the listener's consumer relay ("Session consumers" in `packages/envoy/docs/architecture.md`), the delivery ledger, and the topic policy the hosts share.
  A host keeps only how it shows a card, warns and persists.
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f

- Dispatch access: the HTTP client, the `dispatch` command, and what a host adds to a session's context.

- Credentials: a machine trades the identities it holds through `@legion/cipher-client`'s token exchange; this package does not speak the exchange itself.

<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092
- `src/native.ts`: the native session API, whose implementation in `src/native/` connects directly to NATS in the session account.
  `session.ts` drives frame acceptance, catch-up, host delivery and position writes; `frame-acceptance.ts` decides which frames the context may read, and `activation.ts` binds activation to its registration.
  `positions.ts` confirms reads at the stream's leader before using them and writes receipts by compare-and-set; role reads use the declared NATS wire, and `receipts.ts` sends held-role receipts through the role service.
  `inbox.ts` and `catchup-client.ts` keep attempts on the context's permitted reply subjects.
  Canonical granted role claims bind the holder to the session and process, with each project's handled position separate from its traversal position and expiry floor.
  `publish.ts`, `session-end.ts` and `scope.ts` implement sends, session retirement and context changes.
  Native periods and clocks are injected, and wire forms come only from `@legion/contracts`.

- `src/dispatch-http.ts`: the Dispatch HTTP client (`DispatchClient`).
||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
- `src/dispatch-http.ts`: the Dispatch HTTP client (`DispatchClient`).
=======
- The Envoy tools' descriptions, one wording for every host; the Envoy skill (`skills/envoy/` at the repository root) supplies the working guidance they leave out.
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f

It depends on `@legion/contracts` and `@legion/cipher-client`, and on no host package.

## Invariants

- Every inbound envelope renders through `renderInbound`, which never throws on a frame: a throw would fail every delivery of it.

- A host answers the relay `done` only once it wrote, skipped or refused a frame, or told someone it failed; otherwise it answers `nak` and the frame stays on the stream.
  The consumer redelivers what is not acknowledged, so the delivery ledger records what the host wrote and keeps a frame from showing twice.

- A refusal's class (`refused:<class>`) goes just before the `nak` it explains, and a refusal episode's summary goes on a frame's reply subject while the relay still awaits that frame: at the frame's placement, or before the first `nak` of the close, since the listener forgets a reply subject once its frame is answered.
  Neither is an answer: the client's answers, their order and its give-up after a frame's third failure are the same without them.
  The class goes with each `nak` because an episode the client closes with no frame held reaches the listener as no summary, and the listener still records each refusal of a stored message.
  The episode ends at the placement rather than at a later `done` because a host that writes a frame long after it placed it was able to take frames all that while.
  The client measures the episode because only it knows why the host refused, and only it sees past that give-up, which ends what the listener can time of one frame.

- `roleHeldBy` and `mayActOnRoleRecord` are the one role rule of every client: a lookup confirms a hold only for this session and for this process, or for a claim that names no process, and a record another process wrote is acted on only while this process holds no role.
  The listener frees on a release only the claims of the process that sent it, so a second client on a live session's id can neither renew nor release the first one's claim.

<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092
- NATS connections use nats.js v3's `@nats-io/transport-node` and `@nats-io/nats-core`; JetStream operations use `@nats-io/jetstream`.
  `@nats-io/kv` is a test-only dependency: a native session writes its permitted keys through their subjects rather than opening the store account's bucket.

- A new field or one-word Dispatch command needs no edit to `src/dispatch-command.ts`: its shape is a change to `packages/contracts`.
  A command whose name has more than one word takes its words from `MULTI_WORD_COMMANDS` in `src/dispatch-command.ts`.
||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
- A new field or one-word Dispatch command needs no edit to `src/dispatch-command.ts`: its shape is a change to `packages/contracts`.
  A command whose name has more than one word takes its words from `MULTI_WORD_COMMANDS` in `src/dispatch-command.ts`.
=======
## Decisions

- The `dispatch` command derives its commands and flags from the Dispatch tool specs in `@legion/contracts`.
  A new field or one-word command is a contracts change, not an edit here; multiword names come from `MULTI_WORD_COMMANDS` in `src/dispatch-command.ts`.

- A client never leaves a topic out of a registration for being outside the stream subjects it was built with; the listener judges each topic against the deployed stream.
  During a roll that stream can capture subjects a newer build added, and a topic left out would drop out of the session's consumer filter.

## Build and deploy

It has no release of its own: the plugins inline it in their bundles (`README.md`).
`scripts/build-dispatch-cli.sh` bundles the `dispatch` command for pi-envoy and Envoy's Dispatch builds; claude-envoy bundles it in its own build.
Run the suite through the package's `test` script, which sets the guard; the package's `bunfig.toml` loads the row-deadline preload for every `bun test` here.

## Where to start

- `src/delivery.ts` and `src/consumer-delivery.ts`: how a frame reaches a session.

- `src/transport.ts`: the listener client and the role reads.

- `src/dispatch-command.ts`: how the `dispatch` command is derived.
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f

## Component notes

- `.dispatch/architecture/envoy-client.md` at the repository root: the Envoy client.
