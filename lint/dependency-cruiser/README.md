# dependency-cruiser

Dependency-cruiser checks imports and cycles against the rules in
[`.dependency-cruiser.json`](../../.dependency-cruiser.json), with version 18.9.0 from the
root `package.json` and `bun.lock`.

## The module check of the Dispatch web app

`//packages/dispatch:check_modules` runs
[`check-modules.ts`](../../packages/dispatch/web/scripts/check-modules.ts) over
`packages/dispatch/web/src` and `packages/proof-editor/src`. Run it locally with
`bun run check:modules` in `packages/dispatch`. It fails on:

- an import that breaks a rule of `.dependency-cruiser.json` and that
  [`.dependency-cruiser-known-violations.json`](../../.dependency-cruiser-known-violations.json)
  does not list;
- an import between two folders of `web/src/features` that lies on a cycle of those folders
  and that
  [`.dependency-cruiser-known-feature-cycles.json`](../../.dependency-cruiser-known-feature-cycles.json)
  does not list;
- a listed entry that matches no import any more, or that names no owner issue;
- a rule with more entries than the same list holds at the change base.

So a list only gets shorter. When a change removes a breach, delete its entry, or run
`bun run check:modules --write`, which rewrites both lists from the imports and keeps each
entry's owner. A feature makes one of its files public to other features with one line in the
`feature-private` rule's `to.pathNot`.
