# Contracts

`@legion/contracts` holds the shapes Legion's TypeScript and Go code share:
the Envoy envelope and subjects, the Dispatch specs the `dispatch` command is built from, Dispatch's HTTP shapes, the Legion daemon's wire shapes, and the limits both languages enforce.
It has no release of its own; its consumers bundle it.
`README.md` has the commands, the files generated from this package, and the GitHub and Slack subject hierarchy.

## Rules

- Never edit a generated file: change its source and regenerate it.

- A limit that both the server and a client enforce is one exported constant here, which `scripts/gen-go.ts` emits into Go as `contracts.<Name>`.
  Never write the number a second time.

- A Dispatch shape goes in the `src/dispatch-api-*.ts` module of its area.
  Callers import `src/dispatch-api.ts`, which re-exports every module, and never name a module by path.

- `src/legion-api.ts` mirrors the daemon's Go wire shapes by hand.
  Import it as `@legion/contracts/legion-api`, never from the barrel, so a bundle that does not speak to the daemon does not carry it.

- A delivery mode goes into `DELIVERY_CAPABILITIES` before any server, adapter or UI accepts it.

- Declare a new wire field in every nested `z.object` that reads it: a zod object drops the keys it does not declare.

- Dispatch, its clients and the plugins ship separately: prefer backward-compatible additions when you extend the envelope.

- Build each Dispatch spec's fields through `zodSchemaApi(hostZod)`, and validate a call with `dispatchToolSchema(spec, zodSchemaApi(hostZod))`:
  the host's Zod can be Oh My Pi's `pi.zod` facade, which differs from zod v4.

- In code bundled by either Oh My Pi plugin (`pi-envoy` or `pi-legion`), pass zod's builders by name, as `realZodSchemaApi` does (`packages/envoy-client/src/zod-schema-api.ts`), never the `z` namespace:
  a namespace that escapes as a value keeps all of zod in the bundle.

- In code bundled by either Oh My Pi plugin (`pi-envoy` or `pi-legion`), define a new module-level schema as `/* @__PURE__ */ lazySchema("Name", () => …)` (`src/lazy-schema.ts`) unless a role's start builds it.
  The start-path tests hold that: `packages/pi-envoy/extensions/lazy-schemas-at-start.test.ts`, and the describe "the lazy schemas a Legion pane's start uses" in `packages/pi-legion/extensions/legion.test.ts`.

- Keep every library module here free of effects at load, so a bundle leaves out each module whose exports it does not read.
  `package.json`'s `sideEffects` lists the two exceptions, whose load acts: the test preload `src/held-secrets-test-preload.ts`, which registers its cleanup hook, and the export checker `src/export-surface.ts`, which runs as a script.
  A new module whose import must act joins that list.

- In code bundled by either Oh My Pi plugin (`pi-envoy` or `pi-legion`), import a Dispatch helper from the module that defines it, never from `dispatch-execute` (`packages/envoy-client/src/dispatch-execute.ts`):
  that module carries the CLI's command table.

- Change a Dispatch spec's `example` with its argument shape: the command's help and every refusal of its input print it.
