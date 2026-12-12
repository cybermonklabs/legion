# Contracts architecture

`@legion/contracts` holds the shapes Legion's TypeScript and Go code share.
It has no release of its own; its consumers bundle it.
At run time it depends on `zod` and `uuid`, and it imports no other workspace package.
`AGENTS.md` says how to work in it, `README.md` has its commands, and `contracts/register/` names the files generated from it.

## Where each contract's source is

- The Envoy envelope and subjects, the limits both languages enforce, the Dispatch specs the `dispatch` command is built from and the typed-block schema (`schemas/block-schema.schema.json`) are written here.
  `scripts/gen-go.ts` writes their Go into `packages/envoy/listenerwire`, `packages/envoy/internal/contracts` and `packages/envoy/internal/dispatch/pmdoc`, and the constants of Dispatch's keyed-write layer into `packages/daemon/internal/dispatch/keyed_generated.go`.

- Dispatch's HTTP API is written in Go, in the Dispatch server's route table.
  `bun run contracts` at the repository root runs `go run ./cmd/dispatch openapi` in `packages/envoy`, which reflects that table into the whole `/api/v1` and `/api/v2` documents, `generated/dispatch-api-v1/openapi.json` and `generated/dispatch-api-v2/openapi.json`, then renders each document's types beside it (`generated/<id>/types.ts` and `index.ts`).
  These are build outputs that git ignores: no commit holds them or any fragment of them, and `bun install` generates nothing.
  `contracts/register/` names each output with the step that writes it, and `docs/contracts.md` has the rules.

- The Legion daemon's wire shapes are written in Go, in `packages/daemon/internal/api`.
  `src/legion-api.ts` mirrors them by hand, and the golden fixture in `fixtures/daemon-api/` holds the two together.

## Modules a caller imports

- A Dispatch shape goes in the `src/dispatch-api-*.ts` module of its area.
  Callers import area shapes through the public barrel, `@legion/contracts/dispatch-api`, which re-exports every area module.
  Three modules that build no schema also have a subpath of their own, which the dashboard imports so that a value does not bring the schemas with it: `@legion/contracts/dispatch-api-constants`, `@legion/contracts/dispatch-api-graph` and `@legion/contracts/dispatch-api-limits`.
  Outside the package, never import an area module by a relative source path.

- `src/legion-api.ts` mirrors the daemon's Go wire shapes by hand.
  Import it as `@legion/contracts/legion-api`, never from the barrel, so a bundle that does not speak to the daemon does not carry it.

- Each Dispatch spec's fields are built through `zodSchemaApi(hostZod)`, and a call is validated with `dispatchToolSchema(spec, zodSchemaApi(hostZod))`:
  the host's Zod can be Oh My Pi's `pi.zod` facade, which differs from zod v4.

- `roleToken` in `src/legion-roles.ts` builds a role's claim token from the project token, issue key and role, matching the daemon's `claim.NewToken` byte for byte.
  Callers use that helper rather than assemble the token string themselves.

## Principles

- A limit that both the server and a client enforce is one exported constant here, which `scripts/gen-go.ts` emits into Go as `contracts.<Name>`.
  Never write the number a second time.

- A delivery mode goes into `DELIVERY_CAPABILITIES` before any server, adapter or UI accepts it.

- Dispatch, its clients and the plugins ship separately: extend the envelope as `docs/contracts.md` says.

## Component notes

- `.dispatch/architecture/contracts.md` at the repository root: this package, `contracts/` (the register and the replay recordings), `docs/contracts.md` and `scripts/contracts-replay.test.ts`.
  `packages/envoy/internal/contracts`, one of the Go packages `scripts/gen-go.ts` writes into, is no path of that note.
  It lies under `packages/envoy`, the path of `.dispatch/architecture/envoy.md`, and `.dispatch/architecture/dispatch-going.md` names its `dispatch_tool*.go` files.
