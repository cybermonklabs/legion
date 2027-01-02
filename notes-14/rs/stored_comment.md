**`reading-stored` is built.** The branch is `legion/INFRA-8402.reading-stored` at HEADSHA, with `main` at `0e626e1a1f`. The same commit is `infra-8402/reading-stored`. `infra-8402/splice` stands at `979062bfb6`.

**Departures from version 70**

1. An approval carries where the approved text has `size="30m"` and the served schema writes `size="30"`. The two blocks are the same block to `pmdoc.BlockSum`.
2. Three small additions stand in reserved files: `pmdoc/parse.go`, `lines.go` and `footnotes.go`. Against `legion/INFRA-7430` at `7f07d78f5b` only `parse.go` conflicts, in two places: the field `outside` of `markdownReader`, and the line `labels := reader.outside.with(footnoteLabels(root))`. Keep both sides.
3. A sent piece with `[^a\_b]` now names the footnote `a_b`, as the whole document does.
4. An empty paragraph has a place in `Writing.Offsets`, with no bytes, also inside a typed block. `StoredOffsets` leaves out the same ones that the writer leaves out.
5. A version's blocks are dated and compared by `pmdoc.BlockSum`, and served as the stored bytes.
6. `growth.count` with `storedSize` has no caller in production until `reading-open` or `uploads` uses it.
7. An excerpt pass now records a version that holds the document in another spelling, also where its row names the served schema. `main` counted that as a mismatch. A version with other words is still one.

**The programs and test hooks** of the second added group are on the codec of their caller, and their rows in `switch.json` are gone:

- `dispatch-seed` takes the Go code once, in `seed`. `load-card-corpus` takes the one that `DISPATCH_EDITOR_CODE` chooses, as `stored-order` does, and exits 2 where the build does not hold the editor's code.
- `WriteSeed` and `GradeEnd` of `going/eval` take a codec. `GradeEnd` now also returns an error, for a grade without an answer.
- The hooks in `docs/testhooks.go` use the service's codec, and those in `node_version_source_testhooks.go` take one.
- Two small helpers came with them, `doctext.ReadSent` and `doctext.WriteDocument`, for a whole document that somebody sent and a whole document to write. `uploads` can use both.

**For `reading-checks` and `reading-words`**

- `refs.KeptVersions` takes a codec. The two `doctext.Go()` in `api/core/checkkit/results_settled_check.go` are gone. `decisionread` calls `refs.DecisionWords`.
- `main` brought `checkWordsAtTheCut` (#22770), which writes the blocks of a stored version with `checkTextsOfTree`. It is one more caller of that function, so it moves with it.
- The readers that I left alone in `graphkit`, `checkkit` and `documents/artifact_changes.go` have rows in `words.json` and `display.json`. `words.json` has a new one, `checkWords.of` in `docs/ci_check.go`, for the call that `main` brought.
- `readOptionalTimeline` turns a missing answer into `signs_incomplete: true`. I left it so.

**For `reading-open`**

- `moveApprovalAskWith`, `versionHolds` and `KeepRespelledWith` wait for it.
- Set `refs.VersionBlocks.Codec` at `reference_excerpts.go:458`. `PlanQuestionCitations` (`settlement_version.go:311`) needs a codec.
- These rows stay in the inventory: in `document_reads.go` `TextWithBlocks`, `TextWithTokenAndBlocks`, `indexedDocument`, `latestTextUnder` and `documentBlocks`; `askedFrom` in `ask_text.go`; `renderingOf` in `growth.go`; `renderLocked` in `shadow.go`; `versions.Stored.Admit` and `Tree`; and the reserved files.

**One reader outside Dispatch to decide on.** The daemon's `importedPlanTextChanged` (`packages/daemon/internal/api/task_plan.go`) compares each block of two plan versions by its bytes, for a converted plan alone. A `plan_role` block that an edit wrote again in another spelling then counts as changed, and `register_plan` refuses the version. Until now both versions came from one writer, so this could not happen. Today it needs a renderer change between the two versions. After the switch the first edit of such a plan can do it. I suggest to settle it in `switch`, if a converted plan still runs then.
