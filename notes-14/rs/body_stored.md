**Outcome:** An older version of a document comes back as the text that was stored, and every reader of a stored version asks the one interface for Markdown that `DISPATCH_EDITOR_CODE` will switch.

**Why:** Dispatch reads Markdown twice, once in Go and once in the document editor, and the two can disagree. INFRA-8402 puts the editor's code behind a switch. After the switch a document has texts from both writers, so a stored version must be read by the chosen copy, and other bytes must not count as another document.

**Change:**

- `GET /api/v2/artifacts/{id}?version=…&include=blocks`, `GET /api/v2/artifacts/{id}/versions/{number}?include=blocks` and the v1 read with `blocks` answer the stored text with line feeds, and the ranges of the blocks point into it. They answered a fresh rendering by the running build.
- A document whose text only spells the same content in another way gets no new version, and its blocks keep their dates, whoever wrote either text. An approval carries over such a difference.
- A reader of a stored version can now tell "this text is refused" from "nothing answered". The first stands for its one text. The second ends the request with 503 and stores nothing. The Go code always answers, so nobody meets the 503 at this head.
- `doctext/callers` lists each call in Go that still reads or writes Markdown directly, with the task that moves it. A new one fails its test.
- `dispatch-seed`, `load-card-corpus` and the evaluation's seed and grader take one `doctext.Codec` too. `load-card-corpus` follows `DISPATCH_EDITOR_CODE`, and exits 2 where the build does not hold the editor's code.
- A stored piece that names a footnote outside itself keeps the reference and the right `Open`. This was the known fault of #22611.

**Proven by:** `docs_test`, `TestAnOlderVersionsTextComesBackByteForByte`: a version that another writer spelled otherwise comes back byte for byte, its ranges cut its blocks, and an edit puts the text back. `refs_test`, `TestABlockInAnotherSpellingKeepsItsDate`. `docs_test`, `TestATextInBothSpellingsIsTheSameDocument` and `TestAnApprovalCarriesOverTheOtherWritersSpelling`. `docs_test`, `TestACodecWithoutAnAnswerStoresNothing`, goes through the reads, the approval, the admission and the counts with a codec that gives no answer. `callers_test` bounds "each call in Go": it reads the source of every package of the module.

**Not proven:** the same paths with text that the editor's code wrote. No build holds it yet, so the tests stand in for it with other spellings of the same blocks (`doctexttest.Respelled`), and with stored stamps of the other writer.

**Chain:** the base is `legion/INFRA-8402.reading-seam` (#22611) at `94aab37d26598d662c71c41470e2f9e88e617d95`, which has to merge first. This branch also holds a merge of `main`, so until then the diff against that base shows `main`'s newer commits too. This shows the change of this task alone: `git diff $(git merge-tree --write-tree 94aab37d26 0e626e1a1f) HEADSHA`.

## Contract change census

- **The version read with blocks.** Producers: `docs.VersionBlocks`, `docs.VersionRenderingBlocks` and `Service.VersionAskedText`.
  - In the server, these read it: the routes above, the reads of an issue at an earlier time (`documentkit`), the plan (`api/issues/plan_document.go`, `timeline_descendants.go`, `timeline_estimates.go`) and the two readers of a task's authority (`legionkit`, `sightkit`). Each uses the text and the ranges of one answer together, so none has to change.
  - In the daemon, `versionBlocks` (`internal/dispatch/client.go`) cuts each block out of the same answer. One caller compares the blocks of two versions by their bytes: `importedPlanTextChanged` (`internal/api/task_plan.go`), for a converted plan alone. If a renderer change lies between the two versions, a `plan_role` block that only got another spelling counts as changed there, and `register_plan` refuses that version. I left it, and told the architect of this issue.
  - In the plugins, `goal-context.ts` cuts requirements out of the same answer. The web app reads no version with blocks.
  - Searches: `git grep -n 'VersionBlocks\|VersionRenderingBlocks\|VersionAskedText' -- packages/envoy`, `git grep -n 'include=blocks\|blocks=true\|/versions/' -- packages/dispatch/src packages/pi-envoy/src packages/claude-envoy/src packages/pi-shared/src packages/daemon/internal packages/contracts/src`.
- **The published descriptions** of the three routes said "the version as this build renders it". They now say that the text is the stored one. Three files under `packages/contracts/schemas` change with them.
- **The answer when nothing reads a text:** 503 `DOC_SERVICE_UNAVAILABLE`, which these routes already give where a room or the store cannot serve a document.
- **The Go interface.** `versions.Stored` gets `TreeWith`, `ReadWith` and `AdmitWith`. `refs.KeptVersions`, `docs.ReadStoredVersion`, and the readers in `checkkit`, `graphkit`, `specform` and `decisionread` take a codec as a parameter, so a caller cannot leave it out.
- **Programs and test hooks.** `WriteSeed` and `GradeEnd` in `going/eval`, `BuildLegacySourceView`, `ReadLegacySourceView` and `DocumentReadWeightForTest` in `docs` take a codec, and `GradeEnd` returns an error too. Only tests call them. Search: `git grep -n 'WriteSeed(\|GradeEnd(\|LegacySourceView(\|DocumentReadWeightForTest(' -- packages/envoy`.
- **No stored row changes its form.** Servers of this build and of the one before can run side by side, and a rollback needs nothing.

## Verification

- **On built servers.** The server of the commit before this change and the server of this one ran on one seeded database, where SQL had given version 1 of a document the spelling of another writer (a setext title, `*` lists, `_Weak_`). `GET /api/v2/artifacts/{id}/versions/1?include=blocks` answered `# Title\n\n- **Strong** words…`, 101 bytes that nobody stored, before the change. It answers the 105 stored bytes now, and the range 47-96 of the callout starts and ends with its `:::`. Without `include=blocks` both answer the stored text.
- **Bazel, each label whole, at `HEADSHA`:** BAZEL
- **Go tests with `testhooks`, at the commits of this branch:** `api/core/...`, `api/issues/...`, `mergewindow/...`, `mergebot/...`, `textversions`, `going/eval`, `cmd/dispatch-seed`, `cmd/architecture-check`, and the tests of `cmd/dispatch` that load a corpus or choose a codec. `go vet -tags testhooks ./internal/dispatch/... ./cmd/... ./going/...` is clean.
- **Failing controls.** Each rule was taken out alone, and its test then failed: a missing answer ends as an error (`TestACodecWithoutAnAnswerStoresNothing`, `TestAVersionWithoutAnAnswerIsReadAgain`, and the rows for the corpus loader and the grader); a version is not rendered again (`TestAnOlderVersionsTextComesBackByteForByte`); blocks are dated by `pmdoc.BlockSum` (`TestABlockInAnotherSpellingKeepsItsDate`); empty paragraphs that the writer leaves out are not listed (`TestStoredOffsetsAreThoseOfTheWriter`); a refused text still has its tasks counted (`TestTheTasksOfARefusedTextAreCounted`); a text that cannot be the same document is not read for the comparison (`TestAWriteReadsAnOlderRenderersTextAgainOnlyWhereTheTwoCanBeOneDocument`).
- **Three tests of `main` changed what they measure.** They took a render of a version as the sign that its text was read, and a stored text is now read without one. `TestAPassReadsAndRendersBeforeItTakesTheLock` and `TestAWriteReadsAnOlderRenderersTextAgainOnlyWhereTheTwoCanBeOneDocument` count readings instead. In the second one a changed document of this renderer is now read too, its first changed block alone, because a text with this writer's number can still hold another spelling. `TestAVersionThatNamesTheServedSchemaKeepsItsExcerptMismatch` has two rows now: a version that holds the same document in another spelling records its excerpts, which it did not before, and one that holds another document is still a mismatch.

INFRA-8402's Verification document has no `before_merge` check for this pull request: its checks are about the editor's code, the commit that turns it on, and the deletion of the Go code.

Checks: `dispatch results --issue INFRA-8402`, head `HEADSHA`.
