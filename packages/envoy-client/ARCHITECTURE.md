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

- `src/dispatch-command.ts`: the `dispatch` command's surface, with flags and one-word command names derived from each Dispatch tool spec's JSON schema, and multiword names from `MULTI_WORD_COMMANDS`.
  `bin/dispatch.ts` is the command's entry.

- `src/session-answers.ts`: the list of what people wrote to a session in the last 72 hours, which every host carries on each model request.

- `src/broker-credential.ts`: the credential a machine makes from the identities it holds, through `@legion/cipher-client`'s token exchange.

- `src/tool-contract.ts` holds the Envoy tools' descriptions, including the topic guide and session states; the Envoy skill supplies the working guidance those descriptions leave out.

- A refusal's class (`refused:<class>`) goes just before the `nak` it explains, and a refusal episode's summary goes on a frame's reply subject while the relay still awaits that frame: at the frame's placement, or before the first `nak` of the close, since the listener forgets a reply subject once its frame is answered.
  Neither is an answer: the client's answers, their order and its give-up after a frame's third failure are the same without them.
  The class goes with each `nak` because an episode the client closes with no frame held reaches the listener as no summary, and the listener still records each refusal of a stored message.
  The episode ends at the placement rather than at a later `done` because a host that writes a frame long after it placed it was able to take frames all that while.
  The client measures the episode because only it knows why the host refused, and only it sees past that give-up, which ends what the listener can time of one frame.

## Dependencies

- It depends on `@legion/contracts`, whose Dispatch tool specs the `dispatch` command is built from, and on `@legion/cipher-client`.

- A new field or one-word Dispatch command needs no edit to `src/dispatch-command.ts`: its shape is a change to `packages/contracts`.
  A command whose name has more than one word takes its words from `MULTI_WORD_COMMANDS` in `src/dispatch-command.ts`.

## Component notes

- `.dispatch/architecture/envoy-client.md` at the repository root: the Envoy client.
