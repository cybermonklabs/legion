# Round 4, worker Claims: W4's test-claim rule over the candidate head

Read `/legion/scratch/tmp/i8446/r4/common.md` first. Its limits and the comment rule are part of this brief.

## Requirement (read raw and whole)
`/legion/scratch/tmp/i8446/r4/l20.txt`, from "The same rule reaches the test side" to "as R1 asks". A comment or failure message that the diff adds or rewrites in a test and that claims what the test catches gets a plant that must fail it, or is restated to what the test observes.

## Input
`/legion/scratch/tmp/i8446/r4/claims-head.tsv`, the `w4claims` listing at the candidate head that the parent names in your task message. Its columns are head, file, line, kind, test, claim and caught_plants. It lists every comment and failure message the diff adds or rewrites, and most of them claim nothing about what a test catches.

## What to do
1. Classify each row. `none` means a comment or message that describes setup, a helper or a value and makes no claim about what the test catches. `observes` means a failure message that states the failing observation (most `t.Fatalf` texts). `claim` means it says what the test detects or refuses, or what a regression would make it do, such as "a check moved after X fails this row" or "Control: ... the row fails naming ...".
2. For each `claim`, find what already plants it: a control of `r4ctl/i8446-controls/manifest.tsv` (with its patch under `/legion/scratch/tmp/i8446/controls/`), a W1 plant (`/legion/scratch/tmp/i8446-prodbus-evidence.xSe0AU/plant-*`), W6's plant (`/legion/scratch/tmp/i8446/r4/plants/`) or a W4 mutation in `r4ctl/i8446-controls/data/mutations.tsv`. Name it.
3. For a claim with no plant, decide which of two forms applies, and say why: write the plant as a unified diff against the head file under `/legion/scratch/tmp/i8446/r4/claim-plants/<id>.patch`, with the test that must fail and the text it must fail with; or restate the comment to what the test observes, as an exact replacement text (old and new). Do not edit repository files. The parent applies restatements and runs plants.
4. A claim in a `natslive` test (`relay_socket_live_test.go`) is carried by the live control that plants it. Name that control.

## Output
`/legion/scratch/tmp/i8446/r4/claims-report.md` and `/legion/scratch/tmp/i8446/r4/claims-classified.tsv`. The TSV has the input columns plus class, carried_by, action and detail. Every input row gets one output row. Report counts by class and action.

No compile, test, vet or formatter. No subagents, commits, Jobs or Dispatch writes. At most two lightweight subprocesses at once.
