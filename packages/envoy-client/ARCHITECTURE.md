# Envoy client architecture

`@legion/envoy-client` is the TypeScript layer that every agent host shares to reach the Envoy listener and Dispatch.
pi-envoy, pi-legion, pi-shared and claude-envoy build on it, and pi-envoy and claude-envoy read envelopes through it rather than keep parsers of their own.
It has no release of its own: the plugins inline it in their bundles.
`README.md` says how each part behaves and has the commands; this package has no `AGENTS.md`.

## Modules

- `src/transport.ts`: the listener client (`createEnvoyClient`), which sends and reads the listener's `/v1` JSON contracts, and the role reads every host shares (`roleHeldBy`, `mayActOnRoleRecord`).

- `src/delivery.ts`: `renderInbound`, the shared renderer of an inbound Envoy envelope, with named steps for the envelope read, Dispatch frame, event card, card record and bounded encoding.

- `src/consumer-delivery.ts`: the relay protocol of consumer delivery, `received` at decode and `done` once the host wrote the frame; `src/delivery-ledger.ts`: the ledger that keeps a session from being shown a frame twice.

- `src/nats-connection.ts`: the NATS connection options every session plugin dials with (`connectNats`).

- `src/native.ts`: the native session API, whose implementation in `src/native/` connects directly to NATS in the session account.
  `session.ts` drives frame acceptance, catch-up, host delivery and position writes; `frame-acceptance.ts` decides which frames the context may read, and `activation.ts` binds activation to its registration.
  `positions.ts` confirms reads at the stream's leader before using them and writes receipts by compare-and-set; role reads use the declared NATS wire, and `receipts.ts` sends held-role receipts through the role service.
  `inbox.ts` and `catchup-client.ts` keep attempts on the context's permitted reply subjects.
  Canonical granted role claims bind the holder to the session and process, with each project's handled position separate from its traversal position and expiry floor.
  `publish.ts`, `session-end.ts` and `scope.ts` implement sends, session retirement and context changes.
  Native periods and clocks are injected, and wire forms come only from `@legion/contracts`.

- `src/dispatch-http.ts`: the Dispatch HTTP client (`DispatchClient`).

- `src/dispatch-command.ts`: the `dispatch` command's surface, with flags and one-word command names derived from each Dispatch tool spec's JSON schema, and multiword names from `MULTI_WORD_COMMANDS`.
  `bin/dispatch.ts` is the command's entry.

- `src/session-answers.ts`: the list of what people wrote to a session in the last 72 hours, which every host carries on each model request.

- `src/broker-credential.ts`: the credential a machine makes from the identities it holds, through `@legion/cipher-client`'s token exchange.

- `src/tool-contract.ts` holds the Envoy tools' descriptions, including the topic guide and session states; the Envoy skill supplies the working guidance those descriptions leave out.

## Dependencies

- It depends on `@legion/contracts`, whose Dispatch tool specs the `dispatch` command is built from, and on `@legion/cipher-client`.

- NATS connections use nats.js v3's `@nats-io/transport-node` and `@nats-io/nats-core`; JetStream operations use `@nats-io/jetstream`.
  `@nats-io/kv` is a test-only dependency: a native session writes its permitted keys through their subjects rather than opening the store account's bucket.

- A new field or one-word Dispatch command needs no edit to `src/dispatch-command.ts`: its shape is a change to `packages/contracts`.
  A command whose name has more than one word takes its words from `MULTI_WORD_COMMANDS` in `src/dispatch-command.ts`.

## Component notes

- `.dispatch/architecture/envoy-client.md` at the repository root: the Envoy client.
