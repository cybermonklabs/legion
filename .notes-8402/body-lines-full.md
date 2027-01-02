**Outcome:** a long paragraph of many lines, links, bold words or other marks is read in a time that grows with its length, and no longer with the square of it.

**Why:** the editor's link reader makes micromark stop at the start of each word, so a line of text comes as several pieces. micromark joined the pieces with a splice for each join, and each splice moved every later part of the block. Bold, italic and struck words had the same splice for each pair. INFRA-8402 found it while it measured the editor's own code in Dispatch's server.

**Change:**

- Our patch of micromark joins the pieces of a text in one pass (`resolveAllText`), and adds the blanks at the ends of lines in one (`resolveAllLineSuffixes`).
- Our patch of `micromark-core-commonmark` pairs bold and italic words in one pass (`attention.js`). A closing sign with no opener no longer looks back to the start of the block. `micromark-extension-gfm-strikethrough` gets its first patch, with the same repair for struck words.
- **Please look here:** both resolvers write their result back into the list that they were given. `micromark-util-subtokenize` keeps that list and ignores a new one, so a first version that returned a new list lost every bold, slanted and struck word. "micromark: a long paragraph keeps every mark of its words" fails on that version: it then finds no mark at all.
- The document that a text gives is the same as before, and so is the Markdown that is written from it.
- micromark stays at 4.0.2. Version 4.0.3 repairs the blanks at the ends of lines as well, but it copies every event at the end of each quote and list item: 1,000 quotes move 3.8 times the events of 500. `packages/proof-editor/docs/upstream.md` says so.

**Proven by:**

- `packages/proof-editor/tests/parser-patches-cost.test.ts`, "micromark: twice the text or the containers move about twice the events". It counts moved events and uses no clock. On `main` it fails: twice as many lines move 3.9 times the events, and the 640 KB paragraph with signs moves 4.0 times the events of the one of 320 KB. With this change each of its eleven shapes moves about twice as many.
- micromark gives the same events, with the same places, for 110,000 generated texts on `main` and with this change. 90,000 of them are random mixes of `*`, `_`, `~`, brackets and letters.
- The editor's read-only engine (`createHeadlessProof`) gives the same documents for 25,000 more generated texts, and writes the same Markdown from them.
- The comparisons, the controls and the times: [run 53300007415](https://github.com/cybermonklabs/legion/actions/runs/53300007415), on a scratch branch. This head differs from the commit measured there only in the line breaks of two statements in `parser-patches-cost.test.ts`.

**Not proven:** the time in a browser. The times below are from Node on a GitHub runner. Writing a paragraph of many marks back to Markdown still costs more than its length: this change does not touch the writer.

Checks: none of its own. `dispatch results --issue INFRA-8402` holds the issue's checks, and none of them names this pull request (head e641abc191583a0608daa21711de362225a87e54).

## Verification

- `(cd packages/proof-editor && bun test tests/parser-patches-cost.test.ts tests/patched-dependencies.test.ts tests/heavy-bodies.test.ts)`: every test passes, in the run above. On `main`, the two tests of moved events fail, and so does the row "signs that close nothing" of `heavy-bodies.test.ts` in the default mode.
- `bun run typecheck` in `packages/proof-editor`: no finding. `bunx biome check` on `parser-patches-cost.test.ts` and `package.json` named only the two line breaks that this head has.
- Times of micromark in Node on the same runner, at 1,000 / 5,000 / 20,000 pieces:

| One block of | `main` | This change |
|---|---|---|
| lines | 34 / 531 / 4785 ms | 30 / 104 / 434 ms |
| lines with a blank at the end | 19 / 157 / 5544 ms | 19 / 100 / 448 ms |
| links | 44 / 988 / 10184 ms | 34 / 163 / 683 ms |
| breaks | 19 / 92 / 3263 ms | 20 / 74 / 355 ms |
| escapes | 9 / 403 / 3872 ms | 10 / 41 / 182 ms |
| code spans | 15 / 71 / 5230 ms | 12 / 43 / 276 ms |
| bold words | 11 / 690 / 5939 ms | 12 / 69 / 323 ms |
| slanted words | 16 / 262 / 6389 ms | 15 / 90 / 430 ms |
| struck words | 16 / 240 / 6629 ms | 15 / 83 / 405 ms |
| groups of eight different signs | 561 / 14051 / 254266 ms | 70 / 407 / 1789 ms |
| stars that close nothing | 10 / 295 / 4903 ms | 7 / 20 / 101 ms |
| lines of one quote | 30 / 184 / 4610 ms | 24 / 132 / 585 ms |
| quotes | 51 / 231 / 985 ms | 50 / 240 / 1107 ms |
| nested items | 83 / 399 / 2006 ms | 89 / 441 / 1758 ms |
| paragraphs | 50 / 230 / 970 ms | 43 / 218 / 1025 ms |
