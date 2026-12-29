# Contracts

`@legion/contracts` holds the shapes Legion's TypeScript and Go code share:
the Envoy envelope and subjects, the Dispatch specs the `dispatch` command is built from, Dispatch's HTTP shapes, the Legion daemon's wire shapes, and the limits both languages enforce.
`ARCHITECTURE.md` holds where each contract's source is and why, the invariants and import rules a caller keeps, and how the generated files are built and checked.
`README.md` has the commands, the files generated from this package, and the GitHub and Slack subject hierarchy.

## Rules

- Never edit a generated file: change its source and regenerate it.

- Declare a new wire field in every nested `z.object` that reads it: a zod object drops the keys it does not declare.

- See [Import rules](ARCHITECTURE.md#import-rules) for Zod and lazy schemas and [Envoy client architecture](../envoy-client/ARCHITECTURE.md#decisions) for the Dispatch helper import boundary.

- When adding a module that acts on import, list it in `sideEffects` in `package.json`.

- Change a Dispatch spec's `example` with its argument shape: the command's help and every refusal of its input print it.
