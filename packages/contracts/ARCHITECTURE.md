# Contracts architecture

`@legion/contracts` holds the shapes Legion's TypeScript and Go code share, each with one source; the other language's copy is generated from it, apart from the copies written by hand that this file names.
The web app, the proof editor, `@legion/envoy-client` and the agent plugins import it; the Envoy listener, the Dispatch server and the daemon read Go generated from it.
It has no release of its own and depends at run time on `zod` and `uuid` alone.
`AGENTS.md` says how to work in it, `README.md` has its commands, and `contracts/register/` names the files generated from it, with the step that writes each.

## Where each contract's source is

The side that defines a shape holds its source; the other side is generated from it or held to it by a fixture, apart from the delivery modes' hand-written checks (Invariants).

- Written here, in TypeScript or JSON Schema: the Envoy envelope and subjects, the shared limits, the Dispatch specs the `dispatch` command is built from, and the typed-block schema.
  `scripts/gen-go.ts` writes their Go into `packages/envoy` and `packages/daemon`.

- Dispatch's HTTP API is written in Go, in the server's route table.
  `bun run contracts` at the repository root runs `go run ./cmd/dispatch openapi` in `packages/envoy`, which reflects it into the whole `/api/v1` and `/api/v2` documents, `generated/dispatch-api-v1/openapi.json` and `generated/dispatch-api-v2/openapi.json`, from which `scripts/gen-api.ts` renders the TypeScript under `generated/`.

- The daemon's wire shapes are written in Go (`packages/daemon/internal/api`); `src/legion-api.ts` mirrors them by hand, held to them by fixtures the Go tests write (`fixtures/daemon-api/`).

- The Dispatch server's cut of a long body is written in Go (`model.EventBody`); `dispatchEventBody` in `src/agent-stream.ts` copies it by hand, held to it by the fixture the Go test writes (`fixtures/dispatch-event-body.json`).

The Go that `gen-go.ts` writes is committed, as [the commit rule](../../docs/contracts.md#the-commit-rule) says.
Every other generated file, the two documents and the TypeScript under `generated/` among them, is a build output that git ignores, so two branches that each add a route never edit one generated file; neither is `dist/`.

## Invariants

- A limit that both the server and a client enforce is one exported constant here, emitted into Go as `contracts.<Name>`; never write the number twice.

- A delivery mode goes into `DELIVERY_CAPABILITIES` before any server, adapter or UI accepts it.
  The shared schemas derive from it; the `dispatch_send_to_agent` spec, the listener's `isDeliveryMode`, the Dispatch server's `validDelivery` and the delivery checks of the server's tables spell the set by hand, so a new mode changes each of them too.

- Dispatch, its clients and the plugins ship separately: extend the envelope as `docs/contracts.md` says.

- A role's claim token comes only from `roleToken` (`src/legion-roles.ts`), which matches the daemon's `claim.NewToken` byte for byte.

## Import rules

- Import `@legion/contracts/legion-api`, never the barrel, so a bundle that does not speak to the daemon does not carry it.

- A Dispatch shape goes in its area's `src/dispatch-api-*.ts`, which `src/dispatch-api.ts` re-exports.
  Outside the package, import the public barrel `@legion/contracts/dispatch-api`, never an area module by a relative source path, and a generated module as `@legion/contracts/generated/<id>`.
  A page takes a plain value from a subpath that builds no schema (`dispatch-api-constants`, `dispatch-api-graph`, `dispatch-api-limits`, `dispatch-tools-constants`), since a bundler keeps a module's schemas with any value it uses.

- Build a spec's fields through `zodSchemaApi(hostZod)` and check a call with `dispatchToolSchema(spec, zodSchemaApi(hostZod))`: the host's Zod can be Oh My Pi's `pi.zod`, which differs from zod v4.

## Build and deploy

Bun and browser bundles read `src/` through `exports`; Node reads `dist/`, which `bun run build` writes.
`bun run contracts:check`, which CI's full contracts check runs, refuses a stale committed output ([the commands](../../docs/contracts.md#the-commands)).

## Where to start

- `docs/contracts.md` and `contracts/register/`: the rules, and what `bun run contracts` writes.

- `scripts/gen-go.ts`: what reaches Go.

- `src/dispatch-api.ts`: Dispatch's shapes.

## Component notes

- `.dispatch/architecture/contracts.md` at the repository root: this package, `contracts/` (the register and the replay recordings), `docs/contracts.md` and `scripts/contracts-replay.test.ts`.
  `packages/envoy/internal/contracts`, one of the Go packages `scripts/gen-go.ts` writes into, is no path of that note.
  It lies under `packages/envoy`, the path of `.dispatch/architecture/envoy.md`.
