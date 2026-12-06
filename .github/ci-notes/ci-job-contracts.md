# Notes for the contracts job's steps

[References in passages copied from ci.md: “this file” / “this workflow” → ci.yaml](ci.md#notes-for-the-ci-router-and-its-filters)

The derivations and the history of the `contracts` job in `.github/workflows/ci.yaml` are recorded here.
Each `# why:` line that points here names the section explaining its job or step.
A value's own arithmetic stays beside the value.

## contracts: The Go copies its tests hold the TypeScript to

The Go copies its tests hold the TypeScript to: src/dispatch-href.test.ts's "the Go
reader's table is the same table" and src/dispatch-text-references.test.ts's "the Go
reader's text table is the same table" read the Go reader's JSON tables,
src/dispatch-block-ref.test.ts reads pmdoc's block pointer and typed block id
tables, scripts/gen-go.test.ts checks every file scripts/gen-go.ts writes - the
Go contract, the Go copy of the tool specs, pmdoc's generated block schema, the server's copy
of the dashboard's pages file and contracts' own generated TypeScript - is current, and
src/dispatch-tools.test.ts reads that Go copy of the tool specs for the rule and the bounds
each tool states. Not pmdoc/schema, the
block schema those generated types are the shape of: this job generates that Go from
packages/contracts/schemas, and reads no file of pmdoc/schema itself.

