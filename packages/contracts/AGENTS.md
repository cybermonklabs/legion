# Contracts

`@legion/contracts` holds the shapes Legion's TypeScript and Go code share:
the Envoy envelope and subjects, the Dispatch specs the `dispatch` command is built from, Dispatch's HTTP shapes, the Legion daemon's wire shapes, and the limits both languages enforce.
`ARCHITECTURE.md` holds where each contract's source is and why, the invariants and import rules a caller keeps, and how the generated files are built and checked.
`README.md` has the commands and the GitHub and Slack subject hierarchy, and `contracts/register/` names each file `bun run contracts` writes, with the step that writes it.
`src/dashboard-pages.json` is no such file: `bun web/src/features/refs/dashboard-pages-file.ts --write` in `packages/dispatch` writes it.

## Rules

- The contract rules, among them the one for a limit both a server and a client enforce, the generated files and the commands that write them are in `docs/contracts.md` at the repository root.

- Declare a new wire field in every nested `z.object` that reads it: a zod object drops the keys it does not declare.

- Change a Dispatch spec's `example` with its argument shape: the command's help and every refusal of its input print it.
