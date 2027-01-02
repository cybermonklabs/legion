- **Outcome:** A change to one of Dispatch's readers of comments, questions and messages now fails a test when its answer leaves the editor's, unless one row of a table says so and gives the reason.
- **Why:** INFRA-8402 moves these readers from Go to the editor's own parser. First we need to know where the two agree today, and the tests have to hold for either one. (Dispatch: INFRA-8402, task `small-texts`.)
- **Change:**
  - `text/testdata/cases/small-texts.json` holds 66 texts with the editor's reading of each: its blocks, the issue keys that stand in code, its links, its questions, the values of its answer attributes, and the first ask block.
  - Each of the four Go readers is held to the table. In 35 rows a Go reader answers something else, and the row gives that answer with the reason.
  - The editor is held to the same table, and to the three tables that the Go readers had already: `ask-block-scanner.json`, `cases/fences.json` and `dispatch-code-ranges.json`.
  - Two columns are Go's alone: `refused`, and the blocks of a text that Go refuses. The editor's reader refuses nothing yet.
  - The server answers as before. Only tests, their build files and the import rules for the new test package change.
- **Proven by:** the five tests under "Verification". Each one passes, and fails when its reader is broken.
- **Not proven:** nothing here counts how many stored texts have one of the differing forms.

## Verification

| Test | At `1a891fde3811ec2b67c108bcd65b278678a5613a` | Broken on purpose, at an earlier head |
| --- | --- | --- |
| `TestCodeRangesHoldTheKeysInCodeOfTheSmallTexts` | passes | fails in 6 rows when indented code is no code |
| `TestLinkRangesReadTheLinksOfTheSmallTexts` | passes | fails in 17 rows when the last link is left out |
| `TestTheBlockScanReadsTheAsksOfTheSmallTexts` | passes | fails when asks in quotes are not read, and when answers are not read |
| `TestSplitAndCheckReadTheSmallTexts` | passes | fails in 34 rows when a text splits only at blank lines, and when `Check` lets an ask block through |
| `tests/small-text-readers.test.ts` | passes | fails without the editor's Markdown plugins |

```
go -C packages/envoy test -tags testhooks -count=1 ./internal/dispatch/text ./internal/dispatch/text/mentions ./internal/dispatch/pmdoc ./internal/dispatch/itemblocks -run 'SmallTexts$'
(cd packages/proof-editor && bun test tests/small-text-readers.test.ts)
```

The Go readers were broken with `go test -overlay`, and the editor's test in a copy of its file.

`ci` runs the editor's test, `//:gazelle_test` and the import rules, and passed at `9b5f9bed51` (https://github.com/cybermonklabs/legion/actions/runs/53265416572). It leaves the Go tests of these packages out, so they ran in Jobs:

- At this head: `text_test`, `mentions_test` and `itemblocks_test` passed.
- At `9b5f9bed51`: the whole of `pmdoc_test` passed. The one commit after it corrects what three rows say that `Split` and `Check` read, which no test in `pmdoc` compares.

Checks: `dispatch results --issue INFRA-8402` at `1a891fde3811ec2b67c108bcd65b278678a5613a`.
