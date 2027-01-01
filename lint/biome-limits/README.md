# Biome limits

Biome is pinned to 2.5.15 in the root [`package.json`](../../package.json) and
[`bun.lock`](../../bun.lock), which also selects the repository's patch. The limits check uses
that same dependency and its own configuration,
[`biome.limits.jsonc`](../../biome.limits.jsonc). The root Biome check keeps its existing rules.

## The limits check of the Dispatch web app

`//packages/dispatch:check_limits` runs
[`check-limits.ts`](../../packages/dispatch/web/scripts/check-limits.ts) over
`packages/dispatch/web/src`. Run it locally with `bun run check:limits` in `packages/dispatch`.
The limits are cognitive complexity 15 and 60 lines per function outside test files, and 400
lines per file, 1,000 for a test file. Biome counts no comment line.

[`dispatch-web.json`](dispatch-web.json) lists each file over a limit, keyed by path and then
rule: the count of findings, and for a file's length its ceiling in lines. In each file that the
change touches, the check fails on:

- a finding that the list does not hold, or more findings than the list holds;
- a file longer than its ceiling;
- a listed count above today's count (the finding is gone: lower it);
- a suppression comment of a limit, in any form that Biome obeys: the check lints a copy of those
  files with each `biome-ignore` renamed and fails on a finding that only the copy reports.

It also fails when the files that the change touches list more than at the change base, in a file
or in a rule's total, so the list only gets shorter. A file moved whole keeps its totals. Biome
must lint every file: a parse error or a skipped file fails.

CI's change base is main. A file that the change does not touch is the same as on main, so a
difference between the list and that file came from main (drift). The check prints it and does not
fail; the list may record main's value for such a file. A local run has no base, so it checks every
file.

After a fix, run `bun run check:limits --write`, which rewrites the list from today's findings,
with each ceiling at the file's length today.
