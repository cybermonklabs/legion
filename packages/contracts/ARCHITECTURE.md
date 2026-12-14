# Contracts architecture

`@legion/contracts` holds the shapes Legion's TypeScript and Go code share.
It has no release of its own; its consumers bundle it.
At run time it depends on `zod` and `uuid`, and it imports no other workspace package.
`AGENTS.md` says how to work in it, and `README.md` lists the files generated from it.

## Where each contract's source is

- The Envoy envelope and subjects, the limits both languages enforce, the Dispatch specs the `dispatch` command is built from and the typed-block schema (`schemas/block-schema.schema.json`) are written here.
  `scripts/gen-go.ts` writes the envelope's TypeScript schema and format-first decoder from `schemas/envelope.schema.json`, its Go types and decoder into `packages/envoy/listenerwire`, and into `listenerwire/native` the schema's raw-field reading that `StatedSender` uses.
  It writes the words and bounds of `src/envoy-native-*.ts` into `listenerwire/native` too, and `LegionProjectToken` into `listenerwire`.
  It also writes shared Go contracts into `packages/envoy/internal/contracts` and `packages/envoy/internal/dispatch/pmdoc`, and the constants of Dispatch's keyed-write layer into `packages/daemon/internal/dispatch/keyed_generated.go`.

- Dispatch's HTTP API is written in Go, in the Dispatch server's route table.
  `go run ./cmd/dispatch openapi` in `packages/envoy` reflects that table into the committed `schemas/dispatch-openapi/` (`/api/v1`) and `schemas/dispatch-openapi-v2/` (`/api/v2`) trees.
  `scripts/gen-api.ts` assembles the two ignored JSON documents and renders `src/dispatch-api.generated.ts` and `src/dispatch-api-v2.generated.ts` at each `bun install`; no commit holds those four files.

- The Legion daemon's wire shapes are written in Go, in `packages/daemon/internal/api`.
  `src/legion-api.ts` mirrors them by hand, and the golden fixture in `fixtures/daemon-api/` holds the two together.

## Modules a caller imports

- A Dispatch shape goes in the `src/dispatch-api-*.ts` module of its area.
  Callers import `src/dispatch-api.ts`, which re-exports every area module.
  Three modules that build no schema also have a subpath of their own, which the dashboard imports so that a value does not bring the schemas with it: `@legion/contracts/dispatch-api-constants`, `@legion/contracts/dispatch-api-graph` and `@legion/contracts/dispatch-api-limits`.

- `src/legion-api.ts` mirrors the daemon's Go wire shapes by hand.
  Import it as `@legion/contracts/legion-api`, never from the barrel, so a bundle that does not speak to the daemon does not carry it.

- Each Dispatch spec's fields are built through `zodSchemaApi(hostZod)`, and a call is validated with `dispatchToolSchema(spec, zodSchemaApi(hostZod))`:
  the host's Zod can be Oh My Pi's `pi.zod` facade, which differs from zod v4.

- `roleToken` in `src/legion-roles.ts` builds a role's claim token from the project token, issue key and role, matching the daemon's `claim.NewToken` byte for byte.
  Callers use that helper rather than assemble the token string themselves.

## Principles

- A limit that both the server and a client enforce is one exported constant here, which `scripts/gen-go.ts` emits into Go as `contracts.<Name>`, or as `native.<Name>` for a word or bound of native delivery.
  `listenerwire/native` imports the standard library alone, so it gets its own generated copy of a bound it shares with `contracts`, such as `SubjectMaxBytes`.
  Never write the number a second time.

- A delivery mode goes into `DELIVERY_CAPABILITIES` before any server, adapter or UI accepts it.

- Dispatch, its clients and the plugins ship separately: prefer backward-compatible additions when you extend the envelope.

## Component notes

- `.dispatch/architecture/contracts.md` at the repository root: this package and its Go package, `packages/envoy/internal/contracts`.
