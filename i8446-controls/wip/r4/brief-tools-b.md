# Round 4, worker ToolsB: W3, the carried-item index, the ledger generator and its checker, with its negative control at `3bd920b6`

Read `/legion/scratch/tmp/i8446/r4/common.md` first: its limits, paths and rules are part of this brief.

## Requirements (read whole, raw)
- W3: `/legion/scratch/tmp/i8446/r4/l18.txt` (the requirement in full: the item rules, `carried-items.tsv`, the ledger generator, `rows.tsv`, `findings.tsv`, every checker condition, the body's 65,536-character limit).
- Its small case: `l28.txt` ("W3's checker, with the table filled from the ledger as it stands there ...").
- The ends R3 defines: spec v19 (`/legion/scratch/tmp/i8446/r4/spec-v19.md`, requirement `r-prs-carried`), and Verification v24's `c-prs-carried` and `c-rows-done` checks (`/legion/scratch/tmp/i8446/r4/ver-v24.md`).
- The ledger as it stands at `3bd920b6`: `/legion/scratch/tmp/i8446/r4/pr-body-3bd920b6.md` (sections "Ledger", "Rows", "Hunk groups", "Review findings", "Controls", "State cells"). The tester's round-3 findings on it: `/legion/scratch/tmp/i8446/r4/tester-r3/findings-r3.md` and the ledger-citation table it names under `/legion/scratch/tmp/i8446/r4/tester-r3/`.
- The controls' manifest: `manifest.tsv` and `inputs.tsv` in the controls tree.

## Writable paths
`tools/w3items/`, `tools/w3ledger/`, `tools/w3check/`, `tools/internal/w3/` (your shared package) and data files `data/carried-items.tsv`, `data/rows.tsv`, `data/findings.tsv`, `data/ledger.md` (the generated ledger) in the controls tree. Nothing else; no repository edits; no Dispatch writes.

## What to build
1. **w3items**: reads each closed pull request at its named head (#5701 `940ad3a2b1fb`, #5734 `26bc6a24f5f9`, #5052 `9f9fed491c1e`, #5200 `d6289a6f2de7`), takes `git diff <its merge base with main> <head>` (compute the merge base with `git merge-base <head> origin/main`'s history as `l18.txt` says), and writes one item per unit by the tester's method (`l18.txt`), each with a stable id (pull request, file, enclosing declaration, kind, ordinal). `go/parser` and `go/ast`, git objects only, no build.
2. **carried-items.tsv**: one row per item with the columns `l18.txt` names. For the negative control, fill it from the ledger as it stands at `3bd920b6` (each hunk group's end applied to every item it covers, as that ledger states it), not from what the end should be.
3. **rows.tsv** and **findings.tsv**: from the ledger at `3bd920b6` (rows: end, evidence link, State-cell document, pinned key, cell text, removed-assertion list; findings: each `CHANGES_REQUESTED` review item and unresolved thread of #5701 and #5734 with its fixing commit or reason).
4. **w3ledger**: writes the ledger's row, hunk-group, finding and control lines from those three tables and the manifest, citing a symbol for each head reference and a `file:line` only when pinned to a named commit.
5. **w3check**: every failure condition `l18.txt` lists, including the body length limit (it takes the body file as an input).

## Negative control at `3bd920b6` (REQUIRED)
With the tables filled from the ledger as it stands at `3bd920b6`, the checker must report: hunk 57's header sub-row and spent-window row (no end); the four renamed helpers the #5052 line does not name; `refilling_test.go`'s rewritten comment with no reason; the old merge base `b53a7a8dc628` on the control lines of rows 132, 274 and 584; and each line number carried from `eb2934fa` that moved. List every other failure it reports too, each with the input that causes it. Then fix one of those inputs in a scratch copy and show that failure goes away while the others stay.

## Report
`/legion/scratch/tmp/i8446/r4/toolsB-report.md`, with the item count per pull request, the checker's full output at `3bd920b6`, the scratch-copy control, and each part of `l18.txt` you could not build as written. Skills: `skill://legion-fast-feedback`, `skill://verification-before-completion`.
