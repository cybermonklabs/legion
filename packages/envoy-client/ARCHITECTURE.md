# Envoy client architecture

`@legion/envoy-client` is the TypeScript layer that every agent host shares to reach the Envoy listener and Dispatch.
pi-envoy, pi-legion, pi-shared and claude-envoy build on it, and pi-envoy and claude-envoy read envelopes through it rather than keep parsers of their own.
It has no release of its own: the plugins inline it in their bundles.
`README.md` says how each part behaves and has the commands; this package has no `AGENTS.md`.

## Modules

- `src/transport.ts`: the listener client (`createEnvoyClient`), which sends and reads the listener's `/v1` JSON contracts, and the role reads every host shares (`roleHeldBy`, `mayActOnRoleRecord`).

- `src/delivery.ts`: `renderInbound`, the one renderer of an inbound Envoy envelope.

- `src/consumer-delivery.ts`: the relay protocol of consumer delivery, `received` at decode and `done` once the host wrote the frame; `src/delivery-ledger.ts`: the ledger that keeps a session from being shown a frame twice.

- `src/nats-connection.ts`: the NATS connection options every session plugin dials with (`connectNats`).

- `src/dispatch-http.ts`: the Dispatch HTTP client (`DispatchClient`).

- `src/dispatch-command.ts`: the `dispatch` command's surface, one command per Dispatch tool spec and one flag per field, all derived from each spec's JSON schema; `bin/dispatch.ts` is the command's entry.

- `src/writing-rules.ts`: the shared CLI's optional written-rules refusal, which shows the reader's rules before a qualifying agent write.
  `docs/site/src/content/docs/dispatch/for-agents.md` at the repository root, "The written rules", describes its settings and behavior.

- `src/dispatch-session-state.ts`: the shared CLI state, including the written-rules settings cache and append-only compaction log.
  Atomic claims prevent concurrent CLI processes from showing the rules twice for one compaction count.

- `src/session-answers.ts`: the list of what people wrote to a session in the last 72 hours, which every host carries on each model request.

- `src/broker-credential.ts`: the credential a machine makes from the identities it holds, through `@legion/cipher-client`'s token exchange.

- `src/tool-contract.ts` holds the Envoy tools' descriptions, including the topic guide and session states; the Envoy skill supplies the working guidance those descriptions leave out.

## Dependencies

- It depends on `@legion/contracts`, whose Dispatch tool specs the `dispatch` command is built from, and on `@legion/cipher-client`.

- Since every surface of the `dispatch` command comes from a spec, a new Dispatch tool or field needs no edit to `src/dispatch-command.ts`: its shape is a change to `packages/contracts`.

## Component notes

- `.dispatch/architecture/envoy-client.md` at the repository root: the Envoy client.
