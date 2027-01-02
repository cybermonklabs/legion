**Outcome:** a long table in a document opens, pastes and is read in a time that grows with its rows, and no longer with the square of them.

**Why:** the editor reads Markdown tables with `micromark-extension-gfm-table` 2.1.1, which looks through its whole list of edits for each new edit. INFRA-8402 found it while it measured the editor's own code in Dispatch's server.

**Change:**

- A table of @ROWS@ rows is read in @NEW@ in place of @OLD@.
- The text that a table gives is the same as before, and so is the Markdown that is written from it.
- `micromark-extension-gfm-table` is 2.1.2, whose list of edits is a map. `markdownlint` had that version already, so `bun.lock` loses its second copy.

**Proven by:**

- `packages/proof-editor/tests/parser-patches-cost.test.ts`, "a table of twice the rows takes about twice the steps". It counts the steps of the loops in the package, because the clock bound of its neighbours would let this growth pass. With 2.1.1 it fails: twice the rows take @OLDRATIO@ times the steps. With 2.1.2 they take @NEWRATIO@ times.
- @COMPARE@

**Not proven:** the time in a browser. The times above are from Bun on a GitHub runner.

Checks: none of its own. `dispatch results --issue INFRA-8402` holds the issue's checks, and none of them names this pull request.

## Verification

@VERIFICATION@
