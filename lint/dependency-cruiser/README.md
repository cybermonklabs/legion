# dependency-cruiser

Dependency-cruiser checks imports and cycles against the rules in
[`.dependency-cruiser.json`](../../.dependency-cruiser.json), with version 18.9.0 from the
root `package.json` and `bun.lock`.

## The module check of the Dispatch web app

`//packages/dispatch:check_modules` runs
[`check-modules.ts`](../../packages/dispatch/web/scripts/check-modules.ts) over
`packages/dispatch/web/src` and `packages/proof-editor/src`. Run it locally with
`bun run check:modules` in `packages/dispatch`. For the imports of each file that the change
touches, and for each import that now resolves to a file that the change adds, it fails on:

- an import that breaks a rule of `.dependency-cruiser.json` and that
  [`.dependency-cruiser-known-violations.json`](../../.dependency-cruiser-known-violations.json)
  does not list;
- an import between two folders of `web/src/features` that lies on a cycle of those folders
  and that
  [`.dependency-cruiser-known-feature-cycles.json`](../../.dependency-cruiser-known-feature-cycles.json)
  does not list (a cycle entry belongs to the files of its first folder);
- a listed entry that matches no import any more.

It also fails on an entry that names no owner issue, and on a rule with more entries for the files
that the change touches than the same list holds at the change base. So a list only gets shorter.
A file moved whole keeps its rule's count.

CI's change base is main. A file that the change does not touch is the same as on main, so a
difference between a list and that file came from main (drift). The check prints it and does not
fail; a list may record such a breach. A local run has no base, so it checks every file.

When a change removes a breach, delete its entry, or run `bun run check:modules --write`, which
rewrites both lists from the imports and keeps each entry's owner. A feature makes one of its files
public to other features with one line in the `feature-private` rule's `to.pathNot`.
