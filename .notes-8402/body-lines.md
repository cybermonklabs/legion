**Outcome:** a long paragraph of many lines, links, line breaks, escapes or code spans is read in a time that grows with its length, and no longer with the square of it.

**Why:** the editor's link reader makes micromark stop at the start of each word, so a line of text comes as several pieces. micromark joined the pieces with a splice for each join, and each splice moved every later part of the block. INFRA-8402 found it while it measured the editor's own code in Dispatch's server.

**Change:**

- @TIMES@
- The document that a text gives is the same as before, and so is the Markdown that is written from it.
- The patch of micromark joins the pieces in one pass (`resolveAllText` in `initialize/text.js`).
- micromark is 4.0.3, which repairs the same growth for lines that end in a blank. Our other patch of it, for lazy lines, is carried over unchanged. `markdownlint` had 4.0.3 already, so `bun.lock` loses its second copy, and `markdownlint` now runs with our patch too.

**Proven by:**

- `packages/proof-editor/tests/parser-patches-cost.test.ts`, "micromark: twice the text in one block makes its splices move about twice the events". It counts moved events and uses no clock. @RED@
- @COMPARE@

**Not proven:** the time in a browser. The times above are from Node on a GitHub runner. Many bold words in one paragraph still cost the square of their number: that has a cause of its own in `micromark-core-commonmark`, and this change does not touch it.

Checks: none of its own. `dispatch results --issue INFRA-8402` holds the issue's checks, and none of them names this pull request.

## Verification

@VERIFICATION@
