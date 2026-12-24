# TypeScript compiler checks

The TypeScript compiler (`tsc`) checks each program described by a `tsconfig`
file. The repository's root [`bun.lock`](../../bun.lock) resolves TypeScript
5.9.3. Existing `typecheck` targets continue to use their programs' own
settings and fail on any error.

## When the strict Bazel checks are added

Each program will also have a strict check and a `<program>.json` list. To add
a program, declare its inputs and add one entry in `targets.bzl` with its
`program` set to the `tsconfig` path and its `baseline` set to the list. To
remove a program, remove its entry and list when the program is gone. A
solution such as `packages/dispatch/tsconfig.json` points to programs; check
those programs, not the solution itself.

Run `bazel run //lint/tsc:<name>.update`, where `<name>` is the entry's `name`,
to rewrite that program's list. Review the diff. If the same change adds the
program's source, the list may include only findings in paths present at the
base of that change.

## Configurations that are not checked as programs

- `docs/site/tsconfig.json` includes `.astro/types.d.ts`, which `astro sync`
  generates. That file is not tracked, so this program cannot compile from
  the tracked tree alone.
- `packages/dispatch/tsconfig.base.json` supplies shared options without a
  file list. Its default include would open the entire Dispatch package as
  one program.
- `tools/moves/internal/transform/testdata/specifiers/tsconfig.json` is a
  fixture for the specifier pass. Its imports intentionally name missing or
  ambiguous files.
- `tools/moves/internal/transform/testdata/specifiers/suffixes/tsconfig.json`
  is a fixture for the same pass and also intentionally uses missing or
  ambiguous imports.
