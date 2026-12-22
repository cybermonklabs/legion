# Contracts architecture

`@legion/contracts` holds the shapes Legion's TypeScript and Go code share, each with one source; the other language's copy is generated from it, apart from the copies written by hand that this file names.
The web app, the proof editor, `@legion/envoy-client` and the agent plugins import it; the Envoy listener, the Dispatch server and the daemon read Go generated from it.
It has no release of its own and depends at run time on `zod` and `uuid` alone.
`AGENTS.md` says how to work in it; `README.md` has the commands and the generated files.

## Where each contract's source is

<<<<<<< a91fd6e5a7acee5d22580fa28f24e6e1b84ef092
- The Envoy envelope and subjects, a role claim's request and answer (`src/role-claim.ts`), the limits both languages enforce, the Dispatch specs the `dispatch` command is built from and the typed-block schema (`schemas/block-schema.schema.json`) are written here.
  `scripts/gen-go.ts` writes the envelope's TypeScript schema and format-first decoder from `schemas/envelope.schema.json`, and its independent Go types and decoders into `packages/envoy/listenerwire` and `listenerwire/native`.
  It also writes shared Go contracts into `packages/envoy/internal/contracts` and `packages/envoy/internal/dispatch/pmdoc`, and the constants of Dispatch's keyed-write layer into `packages/daemon/internal/dispatch/keyed_generated.go`.
||||||| 2c843cd0ac79b744dff6d68f94af34223fb7e93f
- The Envoy envelope and subjects, the limits both languages enforce, the Dispatch specs the `dispatch` command is built from and the typed-block schema (`schemas/block-schema.schema.json`) are written here.
  `scripts/gen-go.ts` writes the envelope's TypeScript schema and format-first decoder from `schemas/envelope.schema.json`, and its independent Go types and decoders into `packages/envoy/listenerwire` and `listenerwire/native`.
  It also writes shared Go contracts into `packages/envoy/internal/contracts` and `packages/envoy/internal/dispatch/pmdoc`, and the constants of Dispatch's keyed-write layer into `packages/daemon/internal/dispatch/keyed_generated.go`.
=======
The side that defines a shape holds its source; the other side is generated from it or held to it by a fixture, apart from the delivery modes' hand-written checks (Invariants).
>>>>>>> 46ca9037265a3fb1cbaba03c7eb8cc18a52c332f

- Written here, in TypeScript or JSON Schema: the Envoy envelope and subjects, the shared limits, the words and bounds of native delivery (`src/envoy-native-*.ts`), the Dispatch specs the `dispatch` command is built from, and the typed-block schema.
  `scripts/gen-go.ts` writes their Go into `packages/envoy` and `packages/daemon`: the native words and bounds, with the envelope's raw-field reading that `StatedSender` uses, go into `listenerwire/native`, and `LegionProjectToken` into `listenerwire`.

- Dispatch's HTTP API is written in Go, in the server's route table.
  `go run ./cmd/dispatch openapi` in `packages/envoy` reflects it into `schemas/dispatch-openapi*/`, from which `scripts/gen-api.ts` renders the TypeScript on install and before each typecheck.

- The daemon's wire shapes are written in Go (`packages/daemon/internal/api`); `src/legion-api.ts` mirrors them by hand, held to them by fixtures the Go tests write (`fixtures/daemon-api/`).

- The Dispatch server's cut of a long body is written in Go (`model.EventBody`); `dispatchEventBody` in `src/agent-stream.ts` copies it by hand, held to it by the fixture the Go test writes (`fixtures/dispatch-event-body.json`).

The Go that `gen-go.ts` writes, `src/block-schema.generated.ts` and the `schemas/dispatch-openapi*/` trees are committed.
The assembled OpenAPI documents and `src/dispatch-api*.generated.ts` are not, so two branches that each add a route never edit one generated file; neither is `dist/`.

## Invariants

- A limit that both the server and a client enforce is one exported constant here, emitted into Go as `contracts.<Name>`, or as `native.<Name>` for a word or bound of native delivery; never write the number twice.
  `listenerwire/native` imports the standard library alone, so it gets its own generated copy of a bound it shares with `contracts`, such as `SubjectMaxBytes`.

- A delivery mode goes into `DELIVERY_CAPABILITIES` before any server, adapter or UI accepts it.
  The shared schemas derive from it; the `dispatch_send_to_agent` spec, the listener's `isDeliveryMode`, the Dispatch server's `validDelivery` and the delivery checks of the server's tables spell the set by hand, so a new mode changes each of them too.

- Dispatch, its clients and the plugins ship separately, so extend the envelope with backward-compatible additions.

- A role's claim token comes only from `roleToken` (`src/legion-roles.ts`), which matches the daemon's `claim.NewToken` byte for byte.

## Import rules

- Import `@legion/contracts/legion-api`, never the barrel, so a bundle that does not speak to the daemon does not carry it.

- Import `@legion/contracts/envoy-native`, never the barrel, so a bundle that does not speak native delivery carries none of its codecs; the barrel reaches native delivery only through the subject constants and `legionTokenProject` that `src/subject-project.ts` reads.

- A Dispatch shape goes in its area's `src/dispatch-api-*.ts`, which `src/dispatch-api.ts` re-exports.
  A page takes a plain value from a subpath that builds no schema (`dispatch-api-constants`, `dispatch-api-graph`, `dispatch-api-limits`, `dispatch-tools-constants`), since a bundler keeps a module's schemas with any value it uses.

- Build a spec's fields through `zodSchemaApi(hostZod)` and check a call with `dispatchToolSchema(spec, zodSchemaApi(hostZod))`: the host's Zod can be Oh My Pi's `pi.zod`, which differs from zod v4.

## Build and deploy

Bun and browser bundles read `src/` through `exports`; Node reads `dist/`, which `bun run build` writes.
In CI, `bun run check:go` and `go run ./cmd/dispatch openapi --check` refuse a stale generated file.

## Where to start

- `scripts/gen-go.ts`: what reaches Go.

- `src/dispatch-api.ts`: Dispatch's shapes.

## Component notes

- `.dispatch/architecture/contracts.md` at the repository root: this package and its Go package, `packages/envoy/internal/contracts`.
