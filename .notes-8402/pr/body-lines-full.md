**Outcome:** a long paragraph of many lines, links, bold words or other marks is read in a time that grows with its length, and no longer with the square of it.

**Why:** the editor's link reader makes micromark stop at the start of each word, so a line of text comes as several pieces. micromark joined the pieces with a splice for each join, and each splice moved every later part of the block. Bold, italic and struck words had the same splice for each pair. INFRA-8402 found it while it measured the editor's own code in Dispatch's server.

**Change:**

- Our patch of micromark joins the pieces of a text in one pass (`resolveAllText`), and adds the blanks at the ends of lines in one (`resolveAllLineSuffixes`).
- Our patch of `micromark-core-commonmark` pairs bold and italic words in one pass (`attention.js`). A closing sign with no opener no longer looks back to the start of the block. `micromark-extension-gfm-strikethrough` gets its first patch, with the same repair for struck words.
- The document that a text gives is the same as before, and so is the Markdown that is written from it.
- micromark stays at 4.0.2. Version 4.0.3 repairs the blanks at the ends of lines as well, but it copies every event at the end of each quote and list item: 1,000 quotes move 3.8 times the events of 500. `packages/proof-editor/docs/upstream.md` says so.

**Proven by:**

- `packages/proof-editor/tests/parser-patches-cost.test.ts`, "micromark: twice the text or the containers move about twice the events". It counts moved events and uses no clock. On `main` it fails: @MAINRATIO@ With this change each of its eleven shapes moves about twice as many.
- micromark gives the same events, with the same places, for @EVENTS@ generated texts on `main` and with this change. @SIGNS@ of them are random mixes of `*`, `_`, `~`, brackets and letters.
- The editor's read-only engine (`createHeadlessProof`) gives the same documents for @HEADLESS@ more generated texts, and writes the same Markdown from them.
- The comparisons and the times: [run @RUN@](https://github.com/cybermonklabs/legion/actions/runs/@RUN@), a scratch branch on this commit.

**Not proven:** the time in a browser. The times below are from Node on a GitHub runner. Writing a paragraph of many marks back to Markdown still costs more than its length: this change does not touch the writer.

Checks: none of its own. `dispatch results --issue INFRA-8402` holds the issue's checks, and none of them names this pull request (head @HEAD@).

## Verification

- `(cd packages/proof-editor && bun test tests/parser-patches-cost.test.ts tests/patched-dependencies.test.ts tests/heavy-bodies.test.ts)`: @TESTS@
- `bunx biome check` on the changed tests and `package.json`, and `bun run typecheck` in `packages/proof-editor`: no finding.
- Times of micromark in Node on the same runner, at 1,000 / 5,000 / 20,000 pieces:

@TABLE@
