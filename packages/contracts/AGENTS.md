# Contracts

`@legion/contracts` holds the shapes Legion's TypeScript and Go code share:
the Envoy envelope and subjects, the Dispatch specs the `dispatch` command is built from, Dispatch's HTTP shapes, the Legion daemon's wire shapes, and the limits both languages enforce.
It has no release of its own; its consumers bundle it.
`README.md` has the commands and the GitHub and Slack subject hierarchy, and `contracts/register/` names each file `bun run contracts` writes, with the step that writes it.
`src/dashboard-pages.json` is no such file: `bun web/src/features/refs/dashboard-pages-file.ts --write` in `packages/dispatch` writes it.

## Rules

- The contract rules, among them the one for a limit both a server and a client enforce, the generated files and the commands that write them are in `docs/contracts.md` at the repository root.

- A Dispatch shape goes in the `src/dispatch-api-*.ts` module of its area.
  Callers import area shapes through the public barrel, `@legion/contracts/dispatch-api`.
  The existing documented schema-free public subpaths `@legion/contracts/dispatch-api-constants`, `@legion/contracts/dispatch-api-graph` and `@legion/contracts/dispatch-api-limits` may be imported on their own.
  Outside the package, never import an area module by a relative source path.

- `src/legion-api.ts` mirrors the daemon's Go wire shapes by hand.
  Import it as `@legion/contracts/legion-api`, never from the barrel, so a bundle that does not speak to the daemon does not carry it.

- A delivery mode goes into `DELIVERY_CAPABILITIES` before any server, adapter or UI accepts it.

- Declare a new wire field in every nested `z.object` that reads it: a zod object drops the keys it does not declare.

- Dispatch, its clients and the plugins ship separately: extend the envelope as `docs/contracts.md` says.

- Build each Dispatch spec's fields through `zodSchemaApi(hostZod)`, and validate a call with `dispatchToolSchema(spec, zodSchemaApi(hostZod))`:
  the host's Zod can be Oh My Pi's `pi.zod` facade, which differs from zod v4.

- Change a Dispatch spec's `example` with its argument shape: the command's help and every refusal of its input print it.
