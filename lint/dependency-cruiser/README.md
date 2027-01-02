# dependency-cruiser

Dependency-cruiser checks imports and cycles against the rules in
[`.dependency-cruiser.json`](../../.dependency-cruiser.json), with version 18.9.0 from the
root `package.json` and `bun.lock`.

## The module check of the Dispatch web app

`//packages/dispatch:check_modules` runs
[`check-modules.ts`](../../packages/dispatch/web/scripts/check-modules.ts) over
`packages/dispatch/web/src`, `packages/dispatch/e2e` and `packages/proof-editor/src`. Run it
locally with `bun run check:modules` in `packages/dispatch`. Of the rules, only the two on cycles
and on relative imports out of a package read the browser tests in `e2e`. For the imports of each
file that the change touches, and for each import that now resolves to a file that the change adds,
it fails on:

- an import that breaks a rule of `.dependency-cruiser.json` and that
  [`.dependency-cruiser-known-violations.json`](../../.dependency-cruiser-known-violations.json)
  does not list;
- an import between two folders of `web/src/features` that lies on a cycle of those folders
  and that
  [`.dependency-cruiser-known-feature-cycles.json`](../../.dependency-cruiser-known-feature-cycles.json)
  does not list (a cycle entry belongs to the files of its first folder);
- a listed entry that matches no import any more.

It also fails on a public file of the `feature-private` rule that is gone, on an entry that names
no owner issue, and on a rule with more entries for the files
that the change touches than the same list holds at the change base. So a list only gets shorter.
A file moved whole keeps its rule's count.

CI's change base is main. A file that the change does not touch is the same as on main, so a
difference between a list and that file came from main (drift). The check prints it and does not
fail; a list may record such a breach. A local run has no base, so it checks every file.

A change that adds a directory under `tools/moves/registry/` is a move, and a move cannot also
delete entries. There the check prints an entry that matches no import, and a public file that is
gone, and passes. The next change deletes them.

dependency-cruiser tests a rule's `to.path` against the path an import resolves to. `check-modules.ts`
also tests the path conditions of each rule against the name that a bare import writes (a package,
or a tsconfig `paths` alias of one), so an alias that resolves somewhere else does not pass a rule.

The rule `editor-stack-in-widget` keeps the editor stack (ProseMirror, Yjs, y-prosemirror,
y-protocols, Milkdown and Hocuspocus) in one file of the web app, `features/doc/editor.ts`, the
editor widget module. The rules `data-draws-nothing` and `shared-ui-reads-no-data` hold the layers
of `features/*/logic/` and `features/*/ui/`. Biome's `noRestrictedImports` in the root `biome.json`
keeps only the bans of single imported names, which dependency-cruiser cannot read.

The `ratchets` command (`bun run ratchets -- --base <ref>` in `packages/dispatch`, and the Bazel
target `//packages/dispatch:ratchets`) holds the count of each rule and owner in both lists to its
count at the base.

When a change removes a breach, run `bun run check:modules --prune`, which deletes the entries that
match no import. `--write` rewrites both lists from the imports and keeps each entry's owner.
`--report owners` also prints each entry with its owner. A feature makes one of its files
public to other features with one line in the `feature-private` rule's `to.pathNot`.
