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
rule: the count of findings, and for a file's length its ceiling in lines. The check fails on:

- a finding in a file and rule that the list does not hold, or above the listed count;
- a file longer than its ceiling;
- a listed count above today's count (the finding is gone: lower it);
- a suppression comment of a limit;
- a rule whose total count, or total of ceilings, is above the list's at the change base.

So the list only gets shorter. After a fix, run `bun run check:limits --write`, which rewrites
the list from today's findings, with each ceiling at the file's length today. If you move a whole
file, move its entries with it.
