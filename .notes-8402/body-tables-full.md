**Outcome:** a long table in a document opens, pastes and is read in a time that grows with its rows, and no longer with the square of them.

**Why:** the editor reads Markdown tables with `micromark-extension-gfm-table` 2.1.1, which looks through its whole list of edits for each new edit. INFRA-8402 found it while it measured the editor's own code in Dispatch's server.

**Change:**

- A table of 2,000 rows is read in 256 ms in place of 1,612 ms.
- The text that a table gives is the same as before, and so is the Markdown that is written from it.
- `micromark-extension-gfm-table` is 2.1.2, whose list of edits is a map. `markdownlint` had that version already, so `bun.lock` loses its second copy.

**Proven by:**

- `packages/proof-editor/tests/parser-patches-cost.test.ts`, "a table of twice the rows takes about twice the steps". It counts the steps of the loops in the package, because the clock bound of its neighbours would let this growth pass. With 2.1.1 it fails: twice the rows take 3.9 times the steps. With 2.1.2 they take 1.99 times.
- Both versions of the package give the same events and the same syntax tree for 20,000 generated texts that hold 97,971 tables with 999,370 rows, some of them malformed on purpose: 0 differ.
- The editor's read-only engine (`createHeadlessProof`) gives the same documents and writes the same Markdown from them for 4,000 generated texts that hold 13,657 tables with 95,876 rows. The SHA-256 of all of it is the same on `main` and with this change.
- Both comparisons and the times: [run 53289447976](https://github.com/cybermonklabs/legion/actions/runs/53289447976), a scratch branch on this commit.

**Not proven:** the time in a browser. The times above are from Bun on a GitHub runner.

Checks: none of its own. `dispatch results --issue INFRA-8402` holds the issue's checks, and none of them names this pull request.

## Verification

- `(cd packages/proof-editor && bun test tests/parser-patches-cost.test.ts -t 'gfm-table')`: 1 pass with this change, 1 fail with `bun.lock` and `packages/dispatch/package.json` of `main`. Both are in the run above.
- `bunx biome check` on the two changed files that Biome reads, and `bun run typecheck` in `packages/proof-editor`: no finding, in the same run.
- Times to read a table of four columns, on the same runner, best of four:

  | Rows | 2.1.1 | 2.1.2 |
  | --- | --- | --- |
  | 250 | 39 ms | 24 ms |
  | 500 | 134 ms | 56 ms |
  | 1,000 | 447 ms | 114 ms |
  | 2,000 | 1,612 ms | 256 ms |
  | 4,000 | 6,304 ms | 526 ms |
