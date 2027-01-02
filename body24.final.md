- **Outcome:** A comment or a message that nobody edits keeps its blocks and their links, also when a later release of Dispatch divides the same text into other blocks.
- **Why:** INFRA-8402 moves the server from its parser in Go to the editor's. The two divide some texts differently, for example a table directly under a paragraph. Without this change, such a comment would list no blocks after the move, and its next index would replace its blocks with new ones under new ids. (Dispatch: INFRA-8402, task `small-texts`.)
- **Change:**
  - The routes that list the blocks of a comment or a message find them by the hashes that the server stored with them. They read no Markdown.
  - The job that writes the search windows does the same. It no longer orders a new index only because the parser changed.
  - An index of a text that did not change, for example after a change of the reference rules, keeps the blocks and the ids that the server stored. Only a new or an edited text is divided.
  - An item that owes an index, or whose text is not the one that was indexed, reads as before.
  - Questions need no change: their blocks are their own fields (`AskParts`), not Markdown.
- **Proven by:** the runs under "Verification".
- **Not proven:** the move to the editor's parser is not in this change. The tests stand in for it: they store the blocks as the editor divides the text.

Finding the blocks has a limit on its work, for a text with very many link definitions above its first block. That limit holds only for texts that the editor divided, so for none that is stored today: for every text that the Go parser divides, the first try finds the blocks, and that try has no limit.

This pull request takes the commits of #22732 in.

## Verification

The results are of `2f89709f1c2ea9b09242cde52d50d923af4b7b21`. The head `053fd35fd13aabe020a398c0a491bed83d570ea1` changes only doc comments in `itemblocks/place.go` since then (`git diff 2f89709f1c2e..053fd35fd13a`).

|What|Commit|Result|
|---|---|---|
|`TestACommentKeepsTheBlocksItWasStoredWith`: a comment through the writer of its windows, an index for another question of its document and an index for another grammar, each time read through the route|`2f89709f1c2ea9b09242cde52d50d923af4b7b21`|passes|
|`TestACopiedMessageKeepsTheBlocksItWasStoredWith`: a message that the migrate step stores as a comment|`2f89709f1c2ea9b09242cde52d50d923af4b7b21`|passes|
|The test before main stored a message as a comment (`TestAnItemKeepsTheBlocksItWasStoredWith`), with the three files of `refs` as they were|`f2a231f8d17a0cf4184ab1fdd2b55f46ee2a8827`, a control|fails as meant: after the second index the blocks `b1` and `b3` are gone ("want those it was stored with")|
|The same test, with the text divided again in place of the stored hashes|`6dfc4eab7d4c6600aaf7141aa5f548425e9b4fe3`, a control|fails as meant: no blocks listed, no windows written|
|`FuzzPlaceFindsWhatSplitReadsAtItsFirstTry`: for any text, the first try finds the places that the Go parser gave|`2f89709f1c2ea9b09242cde52d50d923af4b7b21`|2 minutes, 1,012,072 texts, no difference (run `20270102T083644Z-2f89709f1c2e-a6bc`)|
|`docs_test`, `refs_test`, `itemblocks_test`, `conversations_test` and `documents_test` in one remote run, `20270102T082433Z-2f89709f1c2e-1108`|`2f89709f1c2ea9b09242cde52d50d923af4b7b21`|pass, but for `edit_time_test` and `kept_document_test` of `api/tests/documents`: their waits ran out against the 60 s of a small test while about 90 labels ran on that machine|
|These two alone, run `20270102T090311Z-2f89709f1c2e-34fd`|`2f89709f1c2ea9b09242cde52d50d923af4b7b21`|pass, in 28.9 s and 27.9 s|

Checks: `dispatch results --issue INFRA-8402` at `053fd35fd13aabe020a398c0a491bed83d570ea1`.

No changelog fragment: no one sees a difference before the move.
