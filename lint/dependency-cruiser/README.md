# dependency-cruiser

Dependency-cruiser checks imports and cycles against the rules in
[`.dependency-cruiser.json`](../../.dependency-cruiser.json), with version 18.9.0 from the
root `package.json` and `bun.lock`.

## The module check of the Dispatch web app

`//packages/dispatch:check_modules` runs
[`check-modules.ts`](../../packages/dispatch/web/scripts/check-modules.ts) over
`packages/dispatch/web/src`, `packages/dispatch/e2e` and `packages/proof-editor/src`. Run it
locally with `bun run check:modules` in `packages/dispatch`. The layer, feature and test rules
read `web/src` and the proof editor; `no-relative-package-exit` and `no-circular` also read the
e2e code. For the imports of each file that the change touches, and for each import that now
resolves to a file that the change adds, it fails on:

- an import that breaks a rule of `.dependency-cruiser.json` and that
  [`.dependency-cruiser-known-violations.json`](../../.dependency-cruiser-known-violations.json)
  does not list;
- an import between two folders of `web/src/features` that lies on a cycle of those folders
  and that
  [`.dependency-cruiser-known-feature-cycles.json`](../../.dependency-cruiser-known-feature-cycles.json)
  does not list (a cycle entry belongs to the files of its first folder);
- a listed entry that matches no import any more.

It also fails on an entry that names no owner issue, on a public file of the `feature-private`
rule that matches no tracked file under `web/src/features`, and on a rule with more entries for
the files that the change touches than the same list holds at the change base. So a list only gets
shorter. A file moved whole keeps its rule's count. It fails as well where the base holds the check
but not one of the lists, and where dependency-cruiser reads fewer than 1,000 files or no file of
one of the three directories.

CI's change base is main. A file that the change does not touch is the same as on main, so a
difference between a list and that file came from main (drift). The check prints it and does not
fail; a list may record such a breach. A local run has no base, so it checks every file.

A change that adds a directory under `tools/moves/registry/` is a move. A move rewrites paths by
its path map and cannot also delete entries, so under a move the check prints a stale entry and a
public file that matches no tracked file, and passes; the next change of the wave deletes them.
The Bazel target reads the base's registry from `@dispatch_ratchets_base`, and the files that git
tracks from `@dispatch_tracked_files`: a file that git does not track grants no move and is no
public file, though a glob of the target takes it. A local run reads the base's registry at
`--base <ref>`, else at the merge base of `HEAD` with `origin/main`, and grants no move without
either.

`bun run check:modules --report owners` also prints each entry with its rule and owner, the count
of each owner, and the count of feature-folder edges that lie on a cycle.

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

When a change removes a breach, delete its entry, or run `bun run check:modules --prune`, which
deletes each stale entry and keeps every other entry as it is, its owner included.
`bun run check:modules --write` rewrites both lists from the imports and keeps each entry's owner.
A feature makes one of its files public to other features with one line in the `feature-private`
rule's `to.pathNot`.
